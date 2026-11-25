#!/usr/bin/env python3
"""Writes the Grafana dashboard of eve-sde-server as the ConfigMap the kube
repo keeps in clusters/ore/monitoring/dashboards/eve-sde-server.yaml.

Usage: scripts/dashboard.py > ../kube/clusters/ore/monitoring/dashboards/eve-sde-server.yaml
(or task dashboard). Edit this file, not the generated one.
"""

import json
import sys

PROM = {"type": "prometheus", "uid": "${datasource}"}
LOKI = {"type": "loki", "uid": "loki"}
SEL = 'namespace=~"$namespace",pod=~"$pod"'
CONTAINER = 'namespace=~"$namespace",pod=~"$pod",container="eve-sde-server"'

BLUE, ORANGE, GREEN, OCHRE = "#3987e5", "#d95926", "#199e70", "#c98500"
LIGHT_BLUE, PURPLE, GREY = "#86b6ef", "#9a5fd0", "#8e8d87"
OK, WARN, BAD = "#0ca30c", "#fab219", "#d03b3b"
NODES = {"node01": BLUE, "node02": ORANGE, "node03": GREEN}
STATUS = {"2xx": OK, "3xx": BLUE, "4xx": WARN, "5xx": BAD}
QUANTILES = {"p50": LIGHT_BLUE, "p95": BLUE, "p99": ORANGE}

panels = []
next_id = [1]
y = [0]


def pid():
    next_id[0] += 1
    return next_id[0]


def colors(mapping):
    return [
        {
            "matcher": {"id": "byName", "options": name},
            "properties": [{"id": "color", "value": {"mode": "fixed", "fixedColor": color}}],
        }
        for name, color in mapping.items()
    ]


def target(expr, legend="__auto", ref="A", instant=False, datasource=PROM):
    t = {"datasource": datasource, "expr": expr, "legendFormat": legend, "refId": ref}
    if instant:
        t.update({"range": False, "instant": True, "format": "table"})
    else:
        t.update({"range": True, "instant": False})
    return t


def row(title):
    panels.append({
        "type": "row", "title": title, "id": pid(), "collapsed": False,
        "gridPos": {"x": 0, "y": y[0], "w": 24, "h": 1}, "panels": [],
    })
    y[0] += 1


def stat(x, w, title, desc, expr, unit, decimals=None, steps=None, legend="__auto", text="value", graph="area"):
    color_mode = "value" if steps else "none"
    panels.append({
        "type": "stat", "title": title, "id": pid(), "description": desc, "datasource": PROM,
        "gridPos": {"x": x, "y": y[0], "w": w, "h": 4},
        "targets": [target(expr, legend)],
        "fieldConfig": {
            "defaults": {
                "unit": unit, "decimals": decimals, "color": {"mode": "thresholds"},
                "thresholds": {"mode": "absolute", "steps": steps or [{"color": "text", "value": None}]},
            },
            "overrides": [],
        },
        "options": {
            "reduceOptions": {"calcs": ["lastNotNull"], "fields": "", "values": False},
            "colorMode": color_mode, "graphMode": graph, "textMode": text, "justifyMode": "auto",
            "orientation": "auto", "showPercentChange": False, "wideLayout": True,
        },
    })


def ts(x, w, title, desc, targets, unit, stack=False, overrides=None, calcs=("mean", "max"), h=8):
    over = colors(overrides or {})
    panels.append({
        "type": "timeseries", "title": title, "id": pid(), "description": desc, "datasource": PROM,
        "gridPos": {"x": x, "y": y[0], "w": w, "h": h},
        "targets": targets,
        "fieldConfig": {
            "defaults": {
                "unit": unit, "decimals": None,
                "custom": {
                    "drawStyle": "line", "lineWidth": 2, "lineInterpolation": "linear",
                    "fillOpacity": 70 if stack else 0, "gradientMode": "none", "showPoints": "never",
                    "pointSize": 8, "spanNulls": False, "axisSoftMin": 0, "axisBorderShow": False,
                    "stacking": {"mode": "normal" if stack else "none", "group": "A"},
                    "barAlignment": 0, "barWidthFactor": 0.8,
                },
                "color": {"mode": "palette-classic"}, "min": 0,
            },
            "overrides": over,
        },
        "options": {
            "legend": {"displayMode": "table", "placement": "bottom", "calcs": list(calcs), "showLegend": True},
            "tooltip": {"mode": "multi", "sort": "desc"},
        },
    })


def table(x, w, h, title, desc, targets, organize, overrides=None, sort=None, datasource=PROM):
    panels.append({
        "type": "table", "title": title, "id": pid(), "description": desc, "datasource": datasource,
        "gridPos": {"x": x, "y": y[0], "w": w, "h": h},
        "targets": targets,
        "transformations": [{"id": "merge", "options": {}}, {"id": "organize", "options": organize}],
        "fieldConfig": {
            "defaults": {"custom": {"align": "auto", "cellOptions": {"type": "auto"}}},
            "overrides": overrides or [],
        },
        "options": {"showHeader": True, "sortBy": sort or [], "cellHeight": "sm"},
    })


def unit_override(name, unit, decimals=None):
    props = [{"id": "unit", "value": unit}]
    if decimals is not None:
        props.append({"id": "decimals", "value": decimals})
    return {"matcher": {"id": "byName", "options": name}, "properties": props}


def by_node(expr):
    """Sums a per-pod expression by the node the pod runs on."""
    return (f"sum by (node) (sum by (namespace, pod) ({expr}) "
            f'* on (namespace, pod) group_left(node) kube_pod_info{{namespace=~"$namespace"}})')


def rate(metric, extra="", window="$__rate_interval"):
    sel = SEL + ("," + extra if extra else "")
    return f"rate({metric}{{{sel}}}[{window}])"


def quantiles(metric):
    return [
        target(f"histogram_quantile({q}, sum by (le) ({rate(metric + '_bucket')}))", name, ref)
        for (q, name, ref) in ((0.5, "p50", "A"), (0.95, "p95", "B"), (0.99, "p99", "C"))
    ]


# Overview
row("Overview")
stat(0, 3, "Requests/s", "All requests to the API port.",
     f"sum({rate('evesde_requests_total')})", "reqps", 1)
stat(3, 3, "4xx", "Share of 4xx answers: unknown keys, tables or names, bad parameters. A client "
     "probing for records that may not exist makes some of these normal.",
     f"(sum({rate('evesde_requests_total', 'code=~\"4..\"')}) or vector(0)) / sum({rate('evesde_requests_total')})",
     "percentunit", 2, [{"color": OK, "value": None}, {"color": WARN, "value": 0.05}, {"color": BAD, "value": 0.2}])
stat(6, 3, "5xx", "Share of 5xx answers. 503 means the index limit was reached.",
     f"(sum({rate('evesde_requests_total', 'code=~\"5..\"')}) or vector(0)) / sum({rate('evesde_requests_total')})",
     "percentunit", 2, [{"color": OK, "value": None}, {"color": WARN, "value": 0.001}, {"color": BAD, "value": 0.01}])
stat(9, 3, "Latency p95", "Time to answer, all routes.",
     f"histogram_quantile(0.95, sum by (le) ({rate('evesde_request_duration_seconds_bucket')}))", "s", 2,
     [{"color": OK, "value": None}, {"color": WARN, "value": 0.01}, {"color": BAD, "value": 0.1}])
stat(12, 3, "Pods up", "Pods Prometheus scrapes.",
     'sum(up{namespace=~"$namespace",job=~".+/eve-sde-server"}) or vector(0)', "short", 0,
     [{"color": BAD, "value": None}, {"color": WARN, "value": 1}, {"color": OK, "value": 2}], graph="none")
stat(15, 3, "SDE release", "The release in the pack the pods serve. Two names here mean a rollout is "
     "under way, or two releases are running.",
     f"max by (sde_release) (evesde_pack_info{{{SEL}}})", "short", legend="{{sde_release}}", text="name", graph="none")
stat(18, 3, "Indexes", "Field and name indexes built, most in any pod. At the limit (512) a request "
     "needing a new index gets a 503.",
     f"max(evesde_indexes{{{SEL}}})", "short", 0,
     [{"color": OK, "value": None}, {"color": WARN, "value": 400}, {"color": BAD, "value": 480}])
stat(21, 3, "Pack in memory", "Share of the pack in the page cache, least in any pod (mincore).",
     f"min(evesde_pack_resident_bytes{{{SEL}}} / evesde_pack_bytes{{{SEL}}})", "percentunit", 0, graph="none")
y[0] += 4

# Traffic
row("Traffic")
ts(0, 12, "Requests by route", "By endpoint. other: paths no route matches, and wrong methods.",
   [target(f"sum by (route) ({rate('evesde_requests_total')})", "{{route}}")], "reqps", stack=True)
ts(12, 12, "Responses by status", "4xx are unknown keys, names or tables and bad parameters; "
   "3xx are 304 revalidations.",
   [target(f'sum by (class) (label_replace({rate("evesde_requests_total")}, "class", "${{1}}xx", "code", "([0-9])[0-9][0-9]"))',
           "{{class}}")], "reqps", stack=True, overrides=STATUS)
y[0] += 8
ts(0, 12, "Latency", "Time to answer, all routes.",
   quantiles("evesde_request_duration_seconds"), "s", overrides=QUANTILES)
ts(12, 12, "Latency p95 by route", "Whole-table dumps and searches are the slow ones.",
   [target(f"histogram_quantile(0.95, sum by (le, route) ({rate('evesde_request_duration_seconds_bucket')}))",
           "{{route}}")], "s")
y[0] += 8
ts(0, 12, "Requests by client", "The product name at the start of the User-Agent. "
   "Go-http-client is a Go client that does not set its own.",
   [target(f"sum by (client) ({rate('evesde_client_requests_total')})", "{{client}}")], "reqps", stack=True)
ts(12, 12, "Requests by node", "Pods are spread over different nodes by anti-affinity.",
   [target(by_node(rate("evesde_requests_total")), "{{node}}")], "reqps", stack=True, overrides=NODES)
y[0] += 8
ts(0, 12, "Response bytes by route", "Body bytes sent. Whole-table dumps dominate when a client loads a table.",
   [target(f"sum by (route) ({rate('evesde_response_bytes_total')})", "{{route}}")], "Bps", stack=True)
ts(12, 12, "Requests in flight", "Requests being answered, by pod.",
   [target(f"sum by (pod) (evesde_requests_in_flight{{{SEL}}})", "{{pod}}")], "short", calcs=("mean", "max"))
y[0] += 8

# Tables
row("Tables")
ts(0, 8, "Requests by table", "Requests to /v1/tables/*, the ten busiest tables.",
   [target(f"topk(10, sum by (table) ({rate('evesde_table_requests_total')}))", "{{table}}")], "reqps", stack=True)
ts(8, 8, "Records served by table", "Records sent, the ten busiest tables. A batch or a dump sends many per request.",
   [target(f"topk(10, sum by (table) ({rate('evesde_records_served_total')}))", "{{table}}")], "short", stack=True)
ts(16, 8, "Keys per batch", "Keys or names in one batch or lookup request, median and p95 by route. "
   "Clients should batch: one key per request is a loop that needs fixing.",
   [target(f"histogram_quantile({q}, sum by (le, route) ({rate('evesde_batch_keys_bucket')}))",
           "{{route}} " + name, ref)
    for (q, name, ref) in ((0.5, "p50", "A"), (0.95, "p95", "B"))], "short")
y[0] += 8
table(0, 24, 9, "Requests in range by table and route", "Every table and route asked for in the time range.",
      [target(f"sum by (table, route) (increase(evesde_table_requests_total{{{SEL}}}[$__range]))", ref="A", instant=True)],
      {"excludeByName": {"Time": True}, "indexByName": {"table": 0, "route": 1, "Value": 2},
       "renameByName": {"Value": "requests"}},
      overrides=[unit_override("requests", "short", 0)], sort=[{"displayName": "requests", "desc": True}])
y[0] += 9

# Indexes
row("Indexes")
ts(0, 12, "Index uses", "Client requests reading an index, the ten busiest. field is the path, "
   "or name.<lang> for name lookups and searches. The startup warm-up does not count.",
   [target(f'topk(10, sum by (table, field) ({rate("evesde_index_uses_total")}))', "{{table}} {{field}}")],
   "reqps", stack=True)
ts(12, 6, "Indexes per pod", "Indexes built since the pod started. They grow as clients filter on new fields.",
   [target(f"sum by (pod) (evesde_indexes{{{SEL}}})", "{{pod}}")], "short", calcs=("lastNotNull",))
ts(18, 6, "Warm-up time", "How long each pod took to build the default indexes after starting.",
   [target(f"max by (pod) (evesde_index_warmup_seconds{{{SEL}}})", "{{pod}}")], "s", calcs=("lastNotNull",))
y[0] += 8
table(0, 24, 10, "Indexes", "Every index, most in any pod: uses in the time range, build time and size. "
      "An index with no uses was built by the warm-up and nobody asked for it.",
      [target(f"max by (kind, table, field) (increase(evesde_index_uses_total{{{SEL}}}[$__range]))", ref="A", instant=True),
       target(f"max by (kind, table, field) (evesde_index_build_seconds{{{SEL}}})", ref="B", instant=True),
       target(f"max by (kind, table, field) (evesde_index_values{{{SEL}}})", ref="C", instant=True)],
      {"excludeByName": {"Time": True},
       "indexByName": {"table": 0, "field": 1, "kind": 2, "Value #A": 3, "Value #B": 4, "Value #C": 5},
       "renameByName": {"Value #A": "uses", "Value #B": "build time", "Value #C": "values"}},
      overrides=[unit_override("uses", "short", 0), unit_override("build time", "s", 3), unit_override("values", "short", 0)],
      sort=[{"displayName": "uses", "desc": True}])
y[0] += 10

# Logs
row("Logs")
panels.append({
    "type": "logs", "title": "Warnings and errors", "id": pid(), "datasource": LOKI,
    "description": "WARN and ERROR lines of the server.",
    "gridPos": {"x": 0, "y": y[0], "w": 24, "h": 10},
    "targets": [{
        "datasource": LOKI, "refId": "A", "queryType": "range",
        "expr": '{namespace=~"$namespace", container="eve-sde-server"} | pattern "<_> <_> <_> <body>" '
                '| line_format "{{.body}}" | json | level=~"WARN|ERROR"',
    }],
    "options": {"showTime": True, "wrapLogMessage": True, "sortOrder": "Descending", "enableLogDetails": True,
                "dedupStrategy": "none", "prettifyLogMessage": False, "showCommonLabels": False, "showLabels": False},
})
y[0] += 10

# Resources
row("Resources")
ts(0, 8, "Memory working set by node", "What the kubelet compares with the limit. The page cache of the "
   "pack is mostly charged to the container runtime, which read it when unpacking the image.",
   [target(f"sum by (node) (container_memory_working_set_bytes{{{CONTAINER}}})", "{{node}}"),
    target(f'max(kube_pod_container_resource_limits{{{CONTAINER},resource="memory"}})', "limit", "B")],
   "bytes", overrides={**NODES, "limit": BAD}, calcs=("lastNotNull", "max"))
ts(8, 8, "Pack in memory by node", "Bytes of the 556 MB pack in the page cache (mincore), whoever it is charged to.",
   [target(by_node(f"evesde_pack_resident_bytes{{{SEL}}}"), "{{node}}"),
    target(f"max(evesde_pack_bytes{{{SEL}}})", "pack", "B")],
   "bytes", overrides={**NODES, "pack": GREY}, calcs=("lastNotNull", "min"))
ts(16, 8, "Go heap in use by node", "Indexes and buffers. The records themselves live in the mapped pack.",
   [target(by_node(f'go_memstats_heap_inuse_bytes{{{SEL},job=~".+/eve-sde-server"}}'), "{{node}}")],
   "bytes", overrides=NODES, calcs=("lastNotNull", "max"))
y[0] += 8
ts(0, 12, "CPU by node", "CPU used, against the limit.",
   [target(f"sum by (node) (rate(container_cpu_usage_seconds_total{{{CONTAINER}}}[$__rate_interval]))", "{{node}}"),
    target(f'max(kube_pod_container_resource_limits{{{CONTAINER},resource="cpu"}})', "limit", "B")],
   "short", overrides={**NODES, "limit": BAD})
ts(12, 12, "CPU throttling by node", "Share of CFS periods throttled.",
   [target(f"sum by (node) (rate(container_cpu_cfs_throttled_periods_total{{{CONTAINER}}}[$__rate_interval])) "
           f"/ sum by (node) (rate(container_cpu_cfs_periods_total{{{CONTAINER}}}[$__rate_interval]))", "{{node}}")],
   "percentunit", overrides=NODES)
y[0] += 8

dashboard = {
    "uid": "eve-sde-server",
    "title": "EVE SDE Server",
    "description": "EVE Online static data over HTTP for the cluster (github.com/dedo1911/eve-sde-server)",
    "tags": ["eve", "dedo1911"],
    "timezone": "browser",
    "editable": True,
    "graphTooltip": 1,
    "refresh": "30s",
    "schemaVersion": 41,
    "time": {"from": "now-6h", "to": "now"},
    "links": [{"title": "Repository", "type": "link", "url": "https://github.com/dedo1911/eve-sde-server",
               "targetBlank": True}],
    "annotations": {"list": [
        {"builtIn": 1, "datasource": {"type": "grafana", "uid": "-- Grafana --"}, "enable": True, "hide": True,
         "iconColor": "rgba(0, 211, 255, 1)", "name": "Annotations & Alerts", "type": "dashboard"},
        {"datasource": PROM, "enable": True, "iconColor": GREY, "name": "Rollouts",
         "expr": 'changes(kube_deployment_status_observed_generation{namespace=~"$namespace",deployment="eve-sde-server"}[2m]) > 0',
         "step": "1m", "titleFormat": "Rollout", "textFormat": "eve-sde-server rolled out"},
    ]},
    "templating": {"list": [
        {"name": "datasource", "label": "Prometheus", "type": "datasource", "query": "prometheus",
         "current": {"text": "Prometheus", "value": "prometheus"}, "hide": 0, "refresh": 1, "regex": ""},
        {"name": "namespace", "label": "Namespace", "type": "query", "datasource": PROM,
         "definition": "label_values(evesde_pack_info, namespace)",
         "query": {"query": "label_values(evesde_pack_info, namespace)", "refId": "namespace"},
         "current": {"text": "dedo1911", "value": "dedo1911"}, "refresh": 1, "sort": 1, "hide": 0},
        {"name": "pod", "label": "Pod", "type": "query", "datasource": PROM,
         "definition": 'label_values(evesde_pack_info{namespace=~"$namespace"}, pod)',
         "query": {"query": 'label_values(evesde_pack_info{namespace=~"$namespace"}, pod)', "refId": "pod"},
         "current": {"text": "All", "value": "$__all"}, "multi": True, "includeAll": True, "allValue": ".*",
         "refresh": 2, "sort": 1, "hide": 0},
    ]},
    "panels": panels,
}

body = json.dumps(dashboard, indent=2, ensure_ascii=False)
out = sys.stdout
out.write("# Dashboard Grafana di eve-sde-server, generata da scripts/dashboard.py del repo\n")
out.write("# dedo1911/eve-sde-server (uid eve-sde-server): modificare lo script, non questo file.\n")
out.write("# Metriche dal PodMonitor in dedo1911 (porta admin 9090), log da Loki.\n")
out.write("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: grafana-dashboard-eve-sde-server\n"
          "  namespace: monitoring\n  labels:\n    grafana_dashboard: \"1\"\ndata:\n  eve-sde-server.json: |\n")
for line in body.splitlines():
    out.write("    " + line + "\n")
