package server

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/dedo1911/eve-sde-server/internal/index"
	"github.com/dedo1911/eve-sde-server/internal/pack"
)

type metrics struct {
	requests  *prometheus.CounterVec
	duration  *prometheus.HistogramVec
	bytes     *prometheus.CounterVec
	inFlight  prometheus.Gauge
	tables    *prometheus.CounterVec
	clients   *prometheus.CounterVec
	records   *prometheus.CounterVec
	batchKeys *prometheus.HistogramVec
	warmup    prometheus.Gauge
	names     clientNames
}

func newMetrics(reg prometheus.Registerer, p *pack.Pack, ix *index.Index) *metrics {
	m := &metrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "evesde_requests_total",
			Help: "HTTP requests by route and status code.",
		}, []string{"route", "code"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "evesde_request_duration_seconds",
			Help:    "Time to answer a request, by route.",
			Buckets: []float64{.0001, .00025, .0005, .001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 10},
		}, []string{"route"}),
		bytes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "evesde_response_bytes_total",
			Help: "Response body bytes sent, by route.",
		}, []string{"route"}),
		inFlight: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "evesde_requests_in_flight",
			Help: "Requests being answered.",
		}),
		tables: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "evesde_table_requests_total",
			Help: "Requests to the /v1/tables endpoints, by table and route.",
		}, []string{"table", "route"}),
		clients: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "evesde_client_requests_total",
			Help: "Requests by client: the product name at the start of the User-Agent.",
		}, []string{"client"}),
		records: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "evesde_records_served_total",
			Help: "Records sent to clients, by table.",
		}, []string{"table"}),
		batchKeys: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "evesde_batch_keys",
			Help:    "Keys or names asked for in one batch or lookup request.",
			Buckets: prometheus.ExponentialBuckets(1, 4, 8),
		}, []string{"route"}),
		warmup: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "evesde_index_warmup_seconds",
			Help: "Time the startup warm-up took to build the default indexes; 0 while it runs.",
		}),
		names: clientNames{seen: map[string]bool{}},
	}
	reg.MustRegister(m.requests, m.duration, m.bytes, m.inFlight, m.tables, m.clients, m.records, m.batchKeys, m.warmup)
	info := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "evesde_pack_info",
		Help: "The SDE release served; the value is the number of records.",
		ConstLabels: prometheus.Labels{
			"sde_release":      p.Release.Release,
			"sde_build":        strconv.FormatInt(p.BuildNumber, 10),
			"sde_release_date": p.ReleaseDate,
		},
	})
	info.Set(float64(p.Records()))
	size := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "evesde_pack_bytes",
		Help: "Size of the pack file.",
	})
	size.Set(float64(p.FileSize()))
	tableRecords := prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "evesde_table_records",
		Help: "Records per table in the pack.",
	}, []string{"table"})
	for _, t := range p.Tables() {
		tableRecords.WithLabelValues(t.Name).Set(float64(t.Count))
	}
	reg.MustRegister(info, size, tableRecords, &stateCollector{p: p, ix: ix})
	return m
}

// observe records a finished request.
func (m *metrics) observe(route, table, userAgent string, code, bytes int, d time.Duration) {
	m.requests.WithLabelValues(route, strconv.Itoa(code)).Inc()
	m.duration.WithLabelValues(route).Observe(d.Seconds())
	m.bytes.WithLabelValues(route).Add(float64(bytes))
	if table != "" {
		m.tables.WithLabelValues(table, route).Inc()
	}
	m.clients.WithLabelValues(m.names.of(userAgent)).Inc()
}

// maxClients caps the client label: past it, new names count as "other".
const maxClients = 64

type clientNames struct {
	mu   sync.Mutex
	seen map[string]bool
}

// of turns a User-Agent into a client label: "vip-portal-be/1.2 (+url)"
// gives "vip-portal-be", Go's default "Go-http-client/1.1" gives
// "Go-http-client", no header gives "none".
func (c *clientNames) of(ua string) string {
	name := ua
	if i := strings.IndexAny(name, "/ ;("); i >= 0 {
		name = name[:i]
	}
	if len(name) > 40 {
		name = name[:40]
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return "other"
		}
	}
	if name == "" {
		return "none"
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.seen[name] {
		if len(c.seen) >= maxClients {
			return "other"
		}
		c.seen[name] = true
	}
	return name
}

// stateCollector reads the indexes and the page cache at scrape time.
type stateCollector struct {
	p  *pack.Pack
	ix *index.Index
}

var (
	descResident = prometheus.NewDesc("evesde_pack_resident_bytes",
		"Bytes of the mapped pack in memory (mincore), whichever cgroup the page cache is charged to.", nil, nil)
	descIndexes = prometheus.NewDesc("evesde_indexes",
		"Field and name indexes built or building.", nil, nil)
	descIndexLimit = prometheus.NewDesc("evesde_index_limit",
		"Most indexes one process builds; past it, requests needing a new one get a 503.", nil, nil)
	descIndexUses = prometheus.NewDesc("evesde_index_uses_total",
		"Requests that read an index. field is the path, or name.<lang> for a name index.", []string{"kind", "table", "field"}, nil)
	descIndexBuild = prometheus.NewDesc("evesde_index_build_seconds",
		"Time it took to build an index.", []string{"kind", "table", "field"}, nil)
	descIndexSize = prometheus.NewDesc("evesde_index_values",
		"Distinct values of a field index, or distinct names of a name index.", []string{"kind", "table", "field"}, nil)
)

func (c *stateCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- descResident
	ch <- descIndexes
	ch <- descIndexLimit
	ch <- descIndexUses
	ch <- descIndexBuild
	ch <- descIndexSize
}

func (c *stateCollector) Collect(ch chan<- prometheus.Metric) {
	if n, err := c.p.Resident(); err == nil {
		ch <- prometheus.MustNewConstMetric(descResident, prometheus.GaugeValue, float64(n))
	}
	stats := c.ix.Stats()
	ch <- prometheus.MustNewConstMetric(descIndexes, prometheus.GaugeValue, float64(len(stats)))
	ch <- prometheus.MustNewConstMetric(descIndexLimit, prometheus.GaugeValue, float64(c.ix.Limit))
	for _, st := range stats {
		field := st.Param
		if st.Kind == "names" {
			field = "name." + st.Param
		}
		ch <- prometheus.MustNewConstMetric(descIndexUses, prometheus.CounterValue, float64(st.Uses), st.Kind, st.Table, field)
		if st.Took > 0 {
			ch <- prometheus.MustNewConstMetric(descIndexBuild, prometheus.GaugeValue, st.Took.Seconds(), st.Kind, st.Table, field)
			ch <- prometheus.MustNewConstMetric(descIndexSize, prometheus.GaugeValue, float64(st.Size), st.Kind, st.Table, field)
		}
	}
}
