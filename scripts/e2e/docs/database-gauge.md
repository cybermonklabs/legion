# database-gauge.sh

This is `cf-gauge`: the Cloud SQL gauge decodes production's captured Cloud Monitoring and Cloud SQL Admin API answers into the reading the index upkeep's guards judge, and six wrong decoders each fail their named test.
Run it only in a builds Job, never in an issue pod.

```bash
TMPDIR=/work/tmp bash scripts/e2e/database-gauge.sh --output /work/database-gauge
```

It needs go, git and jq, a disk-backed `TMPDIR` and an empty absolute `--output`.
It reads no database and no network but Go's module proxy, with module and build caches of its own under `TMPDIR`.

The captures are `packages/envoy/internal/dispatch/dbgauge/dbgaugetest/testdata/admit/` and `refuse/`, whose README names each command, its time and the scrub.
The script first runs `go test -v ./internal/dispatch/dbgauge/... ./cmd/dispatch-gauge-test/...` at the checkout's head, and requires each named test to pass by name, so a test that did not run is no pass:

- `TestTheCloudSQLGaugeDecodesTheAdmittingCapture` and `TestTheCloudSQLGaugeDecodesTheRefusingCapture`: each field of the reading is the value a person read from the same files, and `indexupkeep.Admit` decides a parallel rebuild of a 45 GiB graph, whose disk need is 2.0 times the graph, on the decoded reading as on the hand-read one, admitting `admit/` at the default bar and refusing `refuse/` by load at the lowered bar its README gives.

- `TestASecondPageOfOneSeriesIsRead`, `TestReservedCoresComeFromEachSample`, `TestASampleWithoutItsMinutesReservedCoresIsLeftOut`, `TestAMissingSeriesIsAnErrorNeverZero`, `TestAForbiddenReadNamesTheStatus`, `TestTheTierGivesTheCurrentCores`, `TestFreeDiskUsesTheSmallerOfQuotaAndSettings` and `TestGrowableBytesFollowTheAutoResizeLimit`, over the captures and copies of `admit/` with one answer changed.

- `TestThePassingReadingPassesEveryGuard`: `dbgaugetest.PassingReading`, which other packages' tests use, passes every guard at the default settings, and a rebuild is refused by disk once its free disk falls one byte short of 2.0 times the index and the reserve, while the cycle's cleanup and a cleanup vacuum call, which take the pause alone, are still admitted.

Then `dispatch-gauge-test --mode mutants` writes the six wrong decoders of `dbgauge/cloudsql.go`, each a checked substitution with its `go test -overlay` file, and `mutants/identities.json` names each one's test and the phrase its failure prints.
A wrong decoder is rejected only when `go test -overlay` exits 1, its named test prints `--- FAIL`, and the log holds its phrase; a build that does not compile is no rejection.

| Wrong decoder | Test | Its failure |
| --- | --- | --- |
| `utilization-percent`: reads utilization as a percentage | `TestTheCloudSQLGaugeDecodesTheRefusingCapture` | the refusing capture is admitted |
| `oldest-point`: takes each disk series' oldest point | `TestTheCloudSQLGaugeDecodesTheAdmittingCapture` | `FreeBytes` differs from the hand-read value |
| `first-page-only`: drops each series' second page | `TestASecondPageOfOneSeriesIsRead` | the second page was never asked for |
| `tier-cores`: takes each sample's cores from the tier | `TestReservedCoresComeFromEachSample` | a capture copy whose tier names 16 cores while its samples report 32 is admitted |
| `swap-used-quota`: reads bytes_used as the quota and the quota as bytes_used | `TestTheCloudSQLGaugeDecodesTheAdmittingCapture` | the admitting capture is refused by disk |
| `settings-size-alone`: takes free disk from the configured disk size alone | `TestFreeDiskUsesTheSmallerOfQuotaAndSettings` | `admit/`, whose quota (850.31 GiB) is below the 864 GiB its settings name after a resize, decodes the settings' size, 13.69 GiB more free disk than the quota leaves |

The script writes `verdict.json` as `{"check":"cf-gauge","pass":true,"captures":2,"wrong_decoders_rejected":6}` only after every check above, and exits nonzero otherwise.
`--output` keeps the head run's log, each wrong decoder's source, overlay and test log, and `source-identities.txt`.
Use the builds runner's `--artifacts /work/database-gauge` to retain it.

The real surface is `envoy-dispatch database-gauge` itself: `DISPATCH_DATABASE_GAUGE=<project>:<region>:<instance> envoy-dispatch database-gauge` prints the reading of the instance as the process's Google identity, which needs `monitoring.timeSeries.list` and `cloudsql.instances.get`, and `--capture <dir>` writes the answers it read beside it.
