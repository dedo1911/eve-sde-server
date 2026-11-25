# eve-sde-server

Serves EVE Online's static data export (SDE) over HTTP to the other
services of the cluster. Every table of an SDE release, every record as
CCP publishes it, sits in a pack baked into the container image and mapped
into memory. The apps ask this server for the records they need instead of
parsing the SDE at startup and keeping it in their own heap, so their pods
start faster and need less memory.

Inside the cluster it is a ClusterIP Service; the same API is public at
`https://eve-sde.dedo1911.xyz` through the Cloudflare tunnel and the
`public` Gateway. Every answer carries `Access-Control-Allow-Origin: *`,
so pages on any site can call it.

Written in Go. A lookup is a binary search inside the mapping, the indexes
for filters and names are built on first use, and the process starts in
about 25 ms.

## HTTP, not gRPC

The clients are Go backends (vip-portal-be, the capsuleers website API,
discord-bot, node-queue) and SvelteKit server code. The records are CCP's
JSON, 104 tables whose schema changes with the releases. gRPC would need a
protobuf schema for each table, kept in step with CCP, and generated
clients in every repo, or it would carry the same JSON as opaque bytes and
gain nothing. JSON over HTTP/1.1 with keep-alive costs a fraction of a
millisecond inside the cluster, works from Node and from curl, and lets
the server send records without decoding them. What matters for speed is
asking for many records in one request, which the batch, lookup and
filter endpoints are for.

## API

```
GET  /                                      a short help in plain text, with the release served
GET  /v1/meta                               release, tables, record counts
GET  /v1/tables/{table}                     JSON Lines: every record, or those matching filters
GET  /v1/tables/{table}/{key}               one record
GET  /v1/tables/{table}/batch?keys=34,35    records by key, as one object
POST /v1/tables/{table}/batch               same, body {"keys": [34, 35]}
GET  /v1/tables/{table}/lookup?name=Rifter  the record with this exact name
POST /v1/tables/{table}/lookup              same for many, body {"names": ["Rifter", "Tritanium"]}
GET  /v1/tables/{table}/search?q=rift       records whose name contains q, best match first
GET  /v1/map/route?from=&to=[&avoid=]       shortest gate route
GET  /v1/map/jumps?from=[&max=5]            systems within max gate jumps, with their distance
GET  /v1/map/range?from=&ly=                systems within ly light years, nearest first
GET  /v1/map/adjacency                      the whole gate graph
GET  /v1/map/nearest?system=&x=&y=&z=       the celestial nearest to a point in a system
```

Tables and keys are those of the SDE API at sde.evetech.net: `types`
keyed by `typeID`, `typeDogma` by `typeID`, `mapSolarSystems` by
`solarSystemID`, `translationLanguages` by `language` and so on; `/v1/meta`
lists them. A record is CCP's JSON object byte for byte, unless the request
asks for less:

- `lang=en` (or `de`, `es`, `fr`, `ja`, `ko`, `ru`, `zh`) replaces every
  localized string, at any depth, with its text in that language, falling
  back to English. `{"name": {"de": "Rifter", "en": "Rifter", ...}}`
  becomes `{"name": "Rifter"}`. The SDE has no Italian.
- `fields=typeID,name,groupID` keeps only those top-level fields, in the
  record's order.

Both work on every endpoint that returns records. A types record carries
eight translations of its description, so `lang` and `fields` usually cut
it to a tenth or less.

An integer key must be written plainly: `/v1/tables/types/0587` is a 404.
Unknown tables and keys are 404s, bad parameters 400s, errors are JSON
(`{"error": "..."}`). The data never changes for a release, so every GET
answer carries the same `ETag` (release and server version) and
`If-None-Match` gets a 304. Every answer that sends records, the POST
batch and lookup included, names its release in `X-SDE-Release`, so a
client caching records can tell which release they came from while a
rollout has two of them answering.

### Filters

Every query parameter other than `lang`, `fields`, `keys`, `q`, `name` and
`limit` is a filter on the field it names:

```
/v1/tables/types?groupID=25&published=true            frigates
/v1/tables/types?categoryID=16&fields=typeID,name     skills
/v1/tables/types?groupID=18,19,20                     any of several values
/v1/tables/mapSolarSystems?regionID=10000002
/v1/tables/blueprints?activities.manufacturing.products.typeID=587
/v1/tables/typeDogma?dogmaEffects.effectID=2663
```

Different fields must all match; several values for one field (comma
separated or repeated) match any of them. A field can be a dotted path,
and arrays along the path are walked, so the blueprint filter above finds
the blueprints that manufacture a Rifter. Numbers compare by value (`25`
and `25.0` are the same). `types` also has `categoryID`, its group's
category, which CCP does not publish on the type. A filter on a field no
record has is a 400, so a typo does not look like an empty result. The
server knows the fields of a table from its records (every path to a
scalar, computed once per table), and refuses the others before making an
index: cache busters such as `?_=123` cost no index slot.

Filters also apply to `search` and `lookup`
(`/v1/tables/types/search?q=shield&categoryID=7&published=true`).

Each (table, field) pair gets an index the first time it is asked for,
held for the life of the process. A field of `types` takes about 80 ms, of
`mapMoons` 150 ms. At startup the server builds the common ones in the
background (`index.DefaultWarm`, 21 indexes in about 2 s with the field
lists of their tables); a request needing
one that is still building waits for it. At most 512 indexes exist; past
that, a request needing a new one gets a 503.

### Batches

```
GET  /v1/tables/types/batch?keys=34,35,999&fields=typeID,name&lang=en
→ {"34":{"typeID":34,"name":"Tritanium"},"35":{"typeID":35,"name":"Pyerite"}}
```

The answer is an object keyed by key, in the order asked; keys that do not
exist are left out, so a Go client can decode it into a
`map[int32]Type`. A batch takes up to `MAX_BATCH` keys (10,000). Use POST
for more than a few hundred, since a GET has to fit its URL in 64 KiB.

### Names

`lookup` and `search` read the top-level `name` field: localized (in
`lang`, or English) or a plain string, as in `dogmaAttributes`. Matching
ignores case. Tables without names (`blueprints`, `typeDogma`) answer 404.

`lookup` returns the record with exactly that name. Names are not unique
(blueprint copies, test items), so a published record beats an unpublished
one and then the lowest key wins, the rule vip-portal-be used. POST takes
a list and answers an object from each name found, as sent, to its record:
one request resolves every line of an EFT fit.

`search?q=` (at least 2 characters) returns up to `limit` records (default
20, at most 1000): exact matches first, then names starting with `q`, then
names with a word starting with `q`, then any substring; published first
within each group, then shorter names, then key order.

### Map

The map endpoints answer what would otherwise need the whole map in the
client's memory: the gate graph, every system position, or the 270 MB of
planets, moons and belts.

- `route?from=30000142&to=30002187` returns
  `{"jumps": 11, "route": [30000142, ..., 30002187]}`, the shortest route
  through gates. `avoid=` takes systems to route around (never the two
  ends). No route is a 404.
- `jumps?from=30000142&max=5` returns `{"30000142": 0, "30000144": 1, ...}`
  for every system within `max` jumps (at most 50).
- `range?from=30004759&ly=7` returns
  `[{"solarSystemID": 30004760, "ly": 0.51, "securityStatus": -0.63}, ...]`,
  every other system within `ly` light years (at most 20), nearest first.
  Wormhole and abyssal systems have positions in a space of their own and
  are not excluded: which systems a jump drive can reach (low and null
  security, no Pochven or Zarzakh) is the client's rule.
- `adjacency` returns `{"30000142": [30000138, ...], ...}` for all 8,490
  systems, about 240 KB, for clients that run their own searches (jump
  planners mixing gates and jump drives).
- `nearest?system=30000142&x=-1e11&y=1e10&z=3e11` returns the planet, moon,
  belt, NPC station, stargate, secondary sun or star nearest to a position
  in meters, as `{"table": "npcStations", "key": "60003055", "distance":
  1.38e11, "record": {...}}`. `tables=mapMoons,mapPlanets` limits the
  candidates; `lang` and `fields` apply to the record. Stars sit at the
  system's origin. Celestial names are not in the SDE: the client builds
  "Jita IV - Moon 4" from the system name and `celestialIndex` /
  `orbitIndex`, as before.

## Using it from the apps

The server holds the data; app logic stays in the apps. Some patterns:

| Today | With the server |
|---|---|
| `sde.GetType(id)` in a loop | collect the ids, one `batch` with the `fields` you read |
| `sde.AllTypes()` filtered by group or category | `/v1/tables/types?categoryID=16&fields=...` |
| `TypeIDByName` per EFT line | one POST `lookup` with every name of the fit |
| `BlueprintProducing(product)` | `blueprints?activities.manufacturing.products.typeID=` |
| system list for a picker (website `/system/list`) | `mapSolarSystems?fields=solarSystemID,name,regionID,securityStatus&lang=en` |
| BFS on stargates, jump range grid | `map/jumps`, `map/route`, `map/range`, or `map/adjacency` |
| nearest celestial of a killmail | `map/nearest` |
| ESI `/universe/ids` and `/universe/names` for types and systems | `lookup` and `batch` |

A client that reads the same few thousand records all the time can keep a
small cache of them: the data only changes with the release, which
`/v1/meta` and the `X-SDE-Release` header report. Inside the cluster the
server is `http://eve-sde-server.dedo1911.svc.cluster.local:8080`.

## Workflow

Everything goes through [Task](https://taskfile.dev). Builds run on your
machine and push to `git.dedo1911.xyz/vip/eve-sde-server`.

```sh
task pack:check        # SDE release in data/ vs the latest on sde.evetech.net
task pack              # build data/sde.pack from the latest release
task pack RELEASE=20261124T110633Z
task                   # build linux/amd64, push :latest and :<commit>-<pack>-sde<release>
task TAG=v1.2.0        # same, with another tag
task build             # build only, no push
task test              # vet + unit tests with the race detector
task run               # run locally on data/sde.pack, debug logs
task dashboard         # write the Grafana dashboard into ../kube (KUBE=...)
```

Set `ENGINE=podman` (or `docker`) to pick the container engine; by default
docker is used if present, podman otherwise.

`task pack` downloads every table of the release (60 MB compressed) and
writes `data/sde.pack` and `data/manifest.json`. It takes about 5 seconds
and 1 GB of memory. The pack depends only on the release: tables and
records are sorted and nothing else goes in, so the same release always
gives the same bytes. When the new pack equals the old one, the file is
left alone and the image build reuses its layer. Against the previous
pack, it logs which tables were added, removed or changed, and warns when
a table's key changes.

The default tag joins the first 12 characters of the commit SHA, the
first 12 of the pack's sha256 and the SDE release, for example
`a1b2c3d4e5f6-d886118322a4-sde20261124T110633Z`. With the default tag,
`task` refuses to build when `cmd/`, `internal/`, the Go module files or
the Dockerfile have uncommitted changes.

The cluster runs the image through Flux: the tag is pinned in
`clusters/ore/dedo1911/eve-sde-server.yaml` of
[dedo1911/kube](https://github.com/dedo1911/kube), and pushing that
change to `main` deploys it. After an EVE patch:

```sh
task pack:check
task pack
task
```

then set the printed tag in the kube repo and push. Every app reads the
same release, and a bump is one reviewable commit in the kube repo
instead of one per app.

## Configuration

Flags override environment variables.

| Variable | Default | Meaning |
|---|---|---|
| `LISTEN_ADDR` | `:8080` | API |
| `ADMIN_ADDR` | `:9090` | `/healthz`, `/readyz`, `/metrics` |
| `PACK_PATH` | `/data/sde.pack` | the pack |
| `MAX_BATCH` | `10000` | keys or names per batch request |
| `GOMEMLIMIT` | 85% of the cgroup memory limit | Go soft memory limit; `off` disables it |
| `LOG_LEVEL` | `info` | `debug` adds one line per request |
| `SHUTDOWN_DELAY` | `5s` | after SIGTERM, time with `/readyz` failing before draining |

## Kubernetes

The image is `gcr.io/distroless/static-debian13:nonroot` with the binary
and `/data/sde.pack`.

- Port 8080 serves the API, port 9090 health and metrics.
- Liveness `GET /healthz`, readiness `GET /readyz`, both on 9090. The pod
  is ready as soon as it listens: the pack needs no parsing. `GET /healthz`
  also answers on 8080, for checks through the Service or the public route.
- On SIGTERM the pod fails readiness, waits `SHUTDOWN_DELAY`, then drains
  for up to 15 s: keep `terminationGracePeriodSeconds` at 25 or more.
- Memory: the Go heap is about 40 MB once the default indexes are built.
  The pack (556 MB) is mapped, so the parts that get read sit in the page
  cache, which the kernel can reclaim. A page is charged to the cgroup
  that first read it: on ore the container runtime reads the whole pack
  when it unpacks the image, so the pods' working set stays around 40 MB.
  Pages the kernel dropped and the pod reads again are charged to the
  pod. `evesde_pack_resident_bytes` shows how much of the pack is in
  memory either way.

## Numbers

Measured on release 20261124T110633Z (build 3739102), on a 32-thread
desktop:

| | |
|---|---|
| pack | 556 MB, 104 tables, 679,052 records |
| `task pack` | 5 s, 1 GB peak RSS |
| server start | 25 ms; 21 default indexes in 2 s more, in the background |
| memory after warm-up | 40 MB Go heap; on ore a 42 MB working set |
| one record, 50 connections | 295k req/s, p50 0.12 ms, p99 0.7 ms |
| batch of 100 types with `fields` | 100k req/s, p50 0.34 ms |
| `search?q=rift` on types | 18k req/s, p50 2.3 ms |
| `map/nearest` in Jita | 135k req/s, p50 0.26 ms |
| `map/route` Jita to Amarr | 114k req/s, p50 0.23 ms |

## Metrics

On `ADMIN_ADDR/metrics`, besides the Go and process collectors:

- `evesde_requests_total{route,code}`, where route is the endpoint pattern
  (`/v1/tables/{table}/{key}`, `/v1/map/route`, ...) or `other`
- `evesde_request_duration_seconds{route}`,
  `evesde_response_bytes_total{route}`, `evesde_requests_in_flight`
- `evesde_table_requests_total{table,route}`: requests to `/v1/tables/*`
  by table (`unknown` for a table that does not exist)
- `evesde_client_requests_total{client}`: requests by the product name at
  the start of the User-Agent, so `vip-portal-be/1.4` counts as
  `vip-portal-be`. Go's default is `Go-http-client`; set your own
  User-Agent to show up by name. Past 64 names, new ones count as `other`.
- `evesde_records_served_total{table}`
- `evesde_batch_keys{route}`: keys or names per batch and lookup request
- `evesde_indexes`, `evesde_index_limit`, and per index
  `evesde_index_uses_total{kind,table,field}`,
  `evesde_index_build_seconds{...}` and `evesde_index_values{...}`
  (distinct values or names). `field` is the path, or `name.<lang>` for a
  name index. Uses count client requests; the warm-up does not.
- `evesde_index_warmup_seconds`: how long the startup warm-up took
- `evesde_pack_info{sde_release,sde_build,sde_release_date}` (value:
  records), `evesde_pack_bytes`, `evesde_table_records{table}`
- `evesde_pack_resident_bytes`: how much of the pack is in memory, from
  mincore(2)

The Grafana dashboard is generated by `scripts/dashboard.py` (`task
dashboard`) into the kube repo, uid `eve-sde-server`.

## Layout

```
cmd/eve-sde-server   the server
cmd/eve-sde-pack     builds data/sde.pack from the SDE API
internal/pack        the pack format: records, sorted index, directory; mmap reader
internal/sdeapi      reads releases and tables from sde.evetech.net
internal/index       lazily built field and name indexes
internal/geo         gate graph, light-year range, nearest celestial
internal/jsonx       fast JSON scanning, lang and fields rewriting
internal/server      HTTP handlers and metrics
internal/config      environment variables, Go memory limit
scripts/dashboard.py the Grafana dashboard, written into the kube repo
```

The pack is one file: a header, every table's records as JSON Lines (a
table is one contiguous run, so dumping it is a single write), a sorted
index of 16 bytes per record (the integer key, or where a string key
lies, then where the record lies), and a JSON directory with the release
and each table's key field and CCP's version hash.
