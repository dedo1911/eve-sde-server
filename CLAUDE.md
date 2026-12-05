# CLAUDE.md

Guidance for Claude Code in this repository. README.md is the reference for
the API, configuration, metrics and numbers; this file covers how to work
on the code and what breaks if you are not careful.

## What it is

eve-sde-server serves EVE Online's static data export over HTTP/JSON to the
other services of the `ore` cluster, so they stop parsing the SDE into their
own memory. Every table of one SDE release sits in `data/sde.pack`, baked
into the image and memory-mapped. Clients in production:

- vip-portal-be (`VeryItalianPeople/vip-portal-be`, package `sde`)
- capsuleers.website API, discord-bot and node-queue (`capsuleers-app/*`)
- eve-kills-server (ship names, and the groups, categories and dogma of its
  value pass)

They call the cluster Service,
`http://eve-sde-server.dedo1911.svc.cluster.local:8080`. The public route,
`https://eve-sde.dedo1911.xyz`, is for local runs of those apps and for
anyone else; production code must not go through Cloudflare.

## Commands

```bash
task test           # go vet + go test -race ./...
task pack           # build data/sde.pack from the latest release (RELEASE=... for another)
task pack:check     # release in data/ vs the latest on sde.evetech.net
task run            # run locally on data/sde.pack, debug logs (ports 8080/9090)
task build          # build the image only
task                # build and push :latest and :<commit>-<pack>-sde<release>
task dashboard      # write the Grafana dashboard into ../kube
```

Use `ENGINE=podman`: there is no docker on this machine. `task run` fails
with "address already in use" when a `kubectl port-forward` holds 8080;
pass `-- -listen 127.0.0.1:28480 -admin 127.0.0.1:29490` instead of
killing it, since another session probably owns it.

`data/` is not in git. The image build and most manual checks need
`task pack` first (5 seconds, about 1 GB of memory, 60 MB download).

## Releasing

Images are built on this PC and pushed to `git.dedo1911.xyz/vip/eve-sde-server`;
the only CI is the SDE update below. Deploying is a commit in the kube repo
(`~/repo/github/dedo1911/kube`): put the tag `task` prints in
`clusters/ore/dedo1911/eve-sde-server.yaml` and push `main`; Flux applies it
within seconds. Then check the rollout with
`kubectl --context ore -n dedo1911 rollout status deploy/eve-sde-server`.

- Always pass `--context ore`: the default kubectl context is a work cluster.
- The kube checkout is shared with other sessions. Pull before editing,
  `git add` only your paths, and read `git log` for the manifest first:
  someone may have deployed a newer tag than the one you remember.
- Comments in kube manifests are in Italian; everything in this repo is in
  English.
- The default tag joins commit, pack sha and release. `task` refuses to
  build it with uncommitted changes under `cmd/`, `internal/`, the module
  files or the Dockerfile: commit first.
- A new SDE release is `task pack:check`, `task pack`, `task`, then the tag
  in the kube repo. Every client moves to the new release at once, so read
  the per-table diff `task pack` logs (tables added, removed, keys changed)
  before deploying.

### SDE update in GitHub Actions

`.github/workflows/sde-update.yml` runs every day at 12:30 UTC (and by hand
from the Actions tab). When `sde.evetech.net` has a release newer than the
one in the deployed tag, it builds the pack from that release on the
deployed commit (not on main), pushes the image and moves the tag in
`clusters/ore/dedo1911/eve-sde-server.yaml` on `main` of the kube repo. It
deploys without reading the per-table diff: the log of the "Build the pack"
step has it. Secrets: `REGISTRY_USERNAME`, `REGISTRY_PASSWORD`,
`KUBE_TOKEN` (contents write on dedo1911/kube). If the tag in the manifest
changed while it was building, it gives up rather than overwrite it.

The `force` input of a run by hand rebuilds the deployed release; with
the same tag it only checks that `KUBE_TOKEN` can push to kube.

## Layout

```
cmd/eve-sde-pack     builds data/sde.pack and data/manifest.json from the SDE API
cmd/eve-sde-server   the server
internal/pack        pack format: writer, mmap reader, mincore residency
internal/sdeapi      client for sde.evetech.net releases and tables
internal/index       lazy field and name indexes, per-table field paths, warm-up list
internal/geo         gate graph, light-year range, nearest celestial
internal/jsonx       fast JSON scanner, lang= and fields= rewriting
internal/server      handlers, filters, help page, metrics
internal/packtest    the small pack the tests share
scripts/dashboard.py the Grafana dashboard (uid eve-sde-server)
```

## Invariants

These hold the design together, and breaking one rarely fails a test.

- **Records are CCP's bytes.** The pack stores each record as the SDE API
  publishes it, only compacted. Never reshape records in the pack builder:
  clients decode CCP's field names. Rewriting happens at serve time, in
  `jsonx`, and only for `lang=` and `fields=`.
- **The pack is deterministic.** Same release, same bytes: the writer sorts
  tables and records and writes no timestamps. That is what lets
  `task pack` keep the old file when nothing changed and the image build
  reuse the pack layer. A change to the layout bumps `version` in
  `internal/pack/pack.go`.
- **The scanner trusts its input.** `jsonx.Members`/`Elements` skip values
  without validating them, because the pack builder already ran
  `json.Valid` on every record. Do not point them at request bodies.
- **Indexes are bounded.** At most `Index.Limit` (512) per process, built on
  first use and never freed. A filter on a path no record has is refused
  by `Index.Paths` before an index exists, which is what keeps crawlers on
  the public route (`?_=123`) from filling the slots. Warm-up builds and
  the internal ones behind `types.categoryID` do not count as uses.
- **Query parameters are filters by default.** Anything not in `reserved`
  (`internal/server/query.go`) filters on the field it names. A new
  option needs its name added there, or it becomes a filter.
- **`batch`, `search` and `lookup` shadow `{key}`.** They are literal
  segments under `/v1/tables/{table}/`. No SDE table has a string key with
  those names; check that again if a new string-keyed table appears.
- **Clients cache by release.** Every answer that sends records carries
  `X-SDE-Release`, POST batch and lookup included, and GETs carry an ETag of
  release plus server version. Keep both on any new endpoint that returns
  records.
- **The API shape is a contract.** Batch answers are an object keyed by key,
  with missing keys left out; errors are `{"error": "..."}`. Changing a
  shape means changing vip-portal-be and the capsuleers apps in the same
  release.
- **The page cache is not where it seems.** The pack's pages are charged to
  containerd, which reads them when it unpacks the image, so the pods'
  working set stays around 40 MB. `evesde_pack_resident_bytes` is the real
  figure. Don't size memory limits from the working set alone.

## Tests

`task test` runs everything; nothing needs the network or `data/`. The
server tests in `internal/server/server_test.go` are a table of requests
and exact answers against `packtest.Pack`. Add a row there for every
endpoint change, and extend the fixture rather than mocking. When a change
touches the real data (pack builder, paths, indexes), also run the server
on `data/sde.pack` and query it with curl.

## Metrics and dashboard

Metrics are `evesde_*` on the admin port (README lists them). Labels must
stay bounded: tables come from the pack, routes from the mux patterns,
clients are capped at 64 names. The dashboard is generated by
`scripts/dashboard.py`; edit the script, run `task dashboard`, commit the
generated file in the kube repo, and check that every query returns data in
Prometheus.

## Writing

README.md is kept current in the same commit as the behavior it describes:
API, configuration table, metrics list and the measured numbers. Commit
messages have an imperative subject and a body that says why, with
concrete figures when there are any, and no attribution lines.
