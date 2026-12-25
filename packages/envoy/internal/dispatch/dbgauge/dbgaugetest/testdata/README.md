# Captures of the Cloud SQL gauge

Each directory here is one run of `envoy-dispatch database-gauge --capture` against production's Cloud SQL instance, then scrubbed.
`dbgaugetest.Serve` replays a directory: it answers each request its `capture.json` recorded with the recorded status and file, and fails the test on any other request.
The tests of `dbgauge/cloudsql_test.go` and `cmd/dispatch/database_gauge_test.go` read them, and `scripts/e2e/database-gauge.sh` (`cf-gauge`) runs those tests and the five wrong decoders against them.

## How each directory was captured

Both ran on a dev box as its VM's own Google identity, through the metadata server's token, which no file holds.
At 2026-12-17T07:41:31Z, `testIamPermissions` on the instance's project answered that identity with both permissions the gauge needs:

```sh
tok=$(curl -s -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token | jq -r .access_token)
curl -sS -X POST -H @/dev/fd/3 -H 'Content-Type: application/json' \
  -d '{"permissions":["monitoring.timeSeries.list","cloudsql.instances.get"]}' \
  https://cloudresourcemanager.googleapis.com/v1/projects/<project>:testIamPermissions 3<<EOF
Authorization: Bearer $tok
EOF
```

Its control, at 07:41:44Z with `resourcemanager.projects.delete` and `cloudsql.instances.delete` beside `monitoring.timeSeries.list`, answered `monitoring.timeSeries.list` alone, so the check names a permission only where the identity holds it.

Each capture is this command, from a build of commit `3bc1d76a2572b2f5dd1789ac7e2a90c01259a6e9` (`go -C packages/envoy build ./cmd/dispatch`):

```sh
env -i PATH="$PATH" HOME="$HOME" DISPATCH_DATABASE_GAUGE=<project>:<region>:<instance> \
  envoy-dispatch database-gauge --capture <raw directory>
```

- `admit/`: at 2026-12-17T08:06:02Z, its `captured_at`, the time each read's window ends at.
  It printed busy cores 6.87 of 32.
- `refuse/`: at 2026-12-17T08:19:45Z.
  It printed busy cores 3.89 of 32.

`--capture` reads `timeSeries.list` with `pageSize` 10, which counts points in the default `FULL` view, so each CPU series of 13 or 14 points came back in two pages, and each disk series of 8 or 9 points in one.
The service reads with `pageSize` 1000.
Each read sends `aggregation.alignmentPeriod=60s` and `aggregation.perSeriesAligner=ALIGN_MEAN`, over the 15 minutes before `captured_at` for the CPU series and the 10 minutes before it for the disk series, as `capture.json` records each request whole.

An earlier run at 2026-12-17T08:04:15Z, from commit `f72b495315e4bebb7d6fb3bc7190e1ddcfb62033`, stopped before its disk reads and is kept nowhere: Cloud Monitoring answered 14 utilization points against 13 `reserved_cores` points, the newest minute's not yet written, and that build refused the whole reading.
Since `3bc1d76a`, a utilization sample counts only with its own minute's reserved cores, and one without them is left out; `TestASampleWithoutItsMinutesReservedCoresIsLeftOut` holds that rule.

## How each directory was scrubbed

Each raw directory went through this command, which writes the scrubbed copy and refuses to write while a replaced value is still in any file:

```sh
go -C packages/envoy run ./cmd/dispatch-gauge-test --mode scrub --capture <raw directory> \
  --output internal/dispatch/dbgauge/dbgaugetest/testdata/<admit or refuse> \
  --replace <project>=example-project --replace <instance>=example-instance \
  --replace <region>=us-central1 --replace <network>=example-network
```

It replaced each value below with its placeholder, the same placeholder for the same value in every file, and changed nothing else: field names, their order, their types and every number are as captured.

- The project id: `example-project`; the instance's name: `example-instance`; its region: `us-central1`, so its zones read `us-central1-b` and `us-central1-c`; its private network's name: `example-network`.
- In `instance.json`: the service account `example-account@gcp-sa-cloud-sql.iam.gserviceaccount.com`, the private address `192.0.2.1` (the documentation range of RFC 5737), and the server CA certificate's `cert`, `sha1Fingerprint` and `commonName`: `example-certificate`, `example-fingerprint` and `example-common-name`.
- Cloud Monitoring's page tokens: `page-2`, in each page that answered one and in the next request that sent it back. A Cloud Monitoring `nextPageToken` holds the project's number, and the reader only sends each token back for the next page.

## How each value was hand-read

`dbgaugetest.HandRead` holds what these reads gave, never the gauge's own decoding.
From each directory, the busy cores are the mean, over the utilization points of both pages that have a `reserved_cores` point at the same `endTime`, of the utilization times those cores, and the newest sample is the latest such `endTime`:

```sh
jq -n --slurpfile u1 cpu-utilization-page-1.json --slurpfile u2 cpu-utilization-page-2.json \
  --slurpfile r1 cpu-reserved_cores-page-1.json --slurpfile r2 cpu-reserved_cores-page-2.json '
  ([$u1[0], $u2[0]] | map(.timeSeries[0].points[])) as $u |
  ([$r1[0], $r2[0]] | map(.timeSeries[0].points[]) | map({key: .interval.endTime, value: .value.doubleValue}) | from_entries) as $r |
  [$u[] | select($r[.interval.endTime] != null) | {end: .interval.endTime, util: .value.doubleValue, cores: $r[.interval.endTime]}] as $s |
  {samples: ($s | length), busy: (($s | map(.util * .cores) | add) / ($s | length)), newest: ($s | map(.end) | max)}'
```

The disk in use and the disk's quota are each series' newest point, `jq '[.timeSeries[0].points[]] | max_by(.interval.endTime)' disk-bytes_used-page-1.json disk-quota-page-1.json`, and the tier, disk size and automatic storage increase are `jq .settings instance.json`'s `tier`, `dataDiskSizeGb`, `storageAutoResize` and `storageAutoResizeLimit`.

| | `admit/` | `refuse/` |
| --- | --- | --- |
| CPU samples | 13 of 13 utilization points | 14 of 14 |
| busy cores | 6.866541718124323 | 3.894359241856416 |
| newest sample | 08:04:02Z | 08:18:45Z |
| disk in use | 674261413888 | 674409873408 |
| disk quota | 913013764096 (850.31 GiB) | 913013764096 |
| `dataDiskSizeGb` | 864 | 864 |
| tier | `db-custom-32-212992` | `db-custom-32-212992` |
| automatic increase | on, no limit | on, no limit |

The quota is 13.69 GiB below the 864 GiB the settings name, as production read after its resize, and free disk counts from the smaller.

## The bars the captures are judged at

The tests judge a rebuild of a 45 GiB graph with the default 4 build workers on each reading with `indexupkeep.Admit`, at the default disk factor (a need of 2.0 times the graph) and the build's 5 cores.
`admit/` is admitted at the default bar, 0.6 × 32 = 19.2 cores.
`refuse/` is refused by load at `dbgaugetest.RefuseBar`, 0.2 × 32 = 6.4 cores, which its 3.89 busy cores and the build's 5 reach.
The bar is lowered because production ran at 0.21 and 0.12 of its 32 cores in the two captures, so no capture of it refuses at the default bar, and production is not loaded to make one.
At that bar a decoder that read utilization as a percentage, 0.04 busy cores, admits the refusing capture.
