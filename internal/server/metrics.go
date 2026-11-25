package server

import (
	"strconv"

	"github.com/prometheus/client_golang/prometheus"
)

type metrics struct {
	requests  *prometheus.CounterVec
	duration  *prometheus.HistogramVec
	records   *prometheus.CounterVec
	batchKeys prometheus.Histogram
}

func newMetrics(reg prometheus.Registerer, p packInfo) *metrics {
	m := &metrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "evesde_requests_total",
			Help: "HTTP requests by route and status code.",
		}, []string{"route", "code"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "evesde_request_duration_seconds",
			Help:    "Time to answer a request, by route.",
			Buckets: []float64{.0001, .00025, .0005, .001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5},
		}, []string{"route"}),
		records: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "evesde_records_served_total",
			Help: "Records sent to clients, by table.",
		}, []string{"table"}),
		batchKeys: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "evesde_batch_keys",
			Help:    "Keys asked for in one batch request.",
			Buckets: prometheus.ExponentialBuckets(1, 4, 8),
		}),
	}
	reg.MustRegister(m.requests, m.duration, m.records, m.batchKeys)
	info := prometheus.NewGauge(prometheus.GaugeOpts{
		Name:        "evesde_pack_info",
		Help:        "The SDE release served; the value is the number of records.",
		ConstLabels: prometheus.Labels{"sde_release": p.release, "sde_build": strconv.FormatInt(p.build, 10)},
	})
	info.Set(float64(p.records))
	size := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "evesde_pack_bytes",
		Help: "Size of the pack file.",
	})
	size.Set(float64(p.bytes))
	reg.MustRegister(info, size)
	return m
}

type packInfo struct {
	release string
	build   int64
	records int
	bytes   int64
}
