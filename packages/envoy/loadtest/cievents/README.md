# The CI webhook rig

`load.sh` drives the webhook listener and Dispatch's CI intake end to end. It sends signed GitHub
deliveries to the listener, counts the raw CI copies the listener stores on `ENVOY_NOTIFICATIONS`,
and checks each sent CI delivery against those copies and Dispatch's record. The Go command it
runs is `loadtest/cmd/ci-webhook-replay` (`replay`, `observe`, `verify`).

## What it runs

- Three nats-server 2.15.4 in one cluster on loopback, without authentication, each with its own
  file store.
- The listener under test, with `ENVOY_GITHUB_CI_COPIES=on`. It creates `ENVOY_NOTIFICATIONS`
  with three copies.
- `envoy-dispatch` built from this checkout, on a new database on the Job's PostgreSQL server
  (`DISPATCH_TEST_DATABASE_URL`). Dispatch creates `dispatch-ci` at its first bind.
- `ci-webhook-replay observe`: a durable of its own over `notifications.github.*.*.ci.>`. Under
  interest retention a copy leaves the stream once every durable over it has acknowledged it, so
  the observer writes each copy to `copies.jsonl` before it acknowledges it.
- `ci-webhook-replay replay`: each request is a new delivery, with a new `X-GitHub-Delivery`
  GUID and an `X-Hub-Signature-256` over the bytes sent. Beside the CI kinds it sends the busiest
  hour's other GitHub deliveries (the rates file's `corpus`), less every kind `dispatch-ci` reads.

## The listener build

The listener must hold two changes:

- P3, branch `INFRA-3663/ci-on-github-lane`: the raw copy on
  `notifications.github.<owner>.<repo>.ci.<event>.<token>`, with `source_event_id` the delivery
  GUID and dedupe key `github-ci.<GUID>`.
- The interest-retention keeper, branch `INFRA-3663/notifications-interest`: the listener
  switches the stream to interest retention once its keeper consumer (`keep-to-max-age-g<N>` or
  `keep-to-max-age`) exists.

Give it in one of two ways:

- `--second-ref <commit>`: a commit that holds both, such as a temporary merge of the two branches
  pushed to a scratch branch. The script builds `./cmd/listener` and `envoy-infra` from it
  (`RT_SECOND_ROOT`).
- `--listener-bin PATH`: a linux/amd64 listener binary built from such a commit, staged with
  `--input listener=<object>#<generation>@<sha256>` and named as `/work/in/listener`. `envoy-infra`
  is then built from this checkout.

The script does not create the stream. It starts the listener with
`ENVOY_NOTIFICATIONS_RETENTION=interest`: the listener keeps limits retention unless that setting
asks for interest (`internal/bus/settings.go`). After the listener starts, the script waits up to 5
minutes for `ENVOY_NOTIFICATIONS` to be on interest retention, with three copies and the run's byte
limit (`stream-start.json`), and for a keeper whose filters reach no CI copy:
`ci-webhook-replay keeper` weighs each of the keeper's filters against the CI copies' pattern with
`bus.SubjectsOverlap` (`stream-start.json.keeper`, its verdict in `stream-start.json.keeper-check`),
and exits 2 where it cannot judge the keeper. A build without the keeper leaves the stream on limits
retention, and the run stops with UNKNOWN. The listener's `go version -m` output is in
`listener-build.txt`. The script reads the stream again at the end, with the same check.

## Run it

Push the commit first. From the repository root of a dev box:

```sh
# The one-minute run and its signature control.
legion-remote-test.sh --ref <dispatch-commit> --second-ref <listener-commit> \
  --class build-nosandbox --postgres-cpus 2 --work-disk 20Gi --deadline 3600 \
  --script packages/envoy/loadtest/cievents/load.sh --smoke

# Step 3b: 1x, 10x, 1x, then the rebind.
legion-remote-test.sh --ref <dispatch-commit> --second-ref <listener-commit> \
  --class build-nosandbox --cpus 24 --mem 48Gi --postgres-cpus 8 --postgres-mem 16Gi \
  --work-disk 160Gi --deadline 14400 --script packages/envoy/loadtest/cievents/load.sh
```

An optional rates file path follows the flags; the default is `rates-e1-intake.json`. `OUT`
defaults to `/work/out/ci-events` and `DATA` to `/work/data/ci-events`; the script refuses a
directory another run used. It stops only the processes it started, and leaves its database and
files. NATS listens on loopback ports 14222–14224, 16222–16224 and 18222–18224, the listener on
19020 and Dispatch on 19031.

The script exits 0 when every check passed, 1 when a check failed (a line starting `FAIL:`), and
2 when it could not read what a check needs (`UNKNOWN:`) or on a usage error.

## The one-minute run and its control

Every run starts with these.

1. The 1x phase's four CI kinds, scaled to 60 deliveries in 60 seconds by largest remainder, with
   the background beside them. All 60 must be answered 2xx. `verify` of those 60 must pass
   (`minute-verify.log`): one copy each on the stream, and each applied or parked once.
2. The control: 60 `check_run` deliveries in a minute, the first signed wrongly
   (`replay -bad-signature-at 1`). The listener must answer that one 401 and the other 59 2xx.
   `verify` of the control's deliveries must exit 1 with exactly one `MISMATCH` line, which names
   that delivery and its 401 (`control-verify.log`).

`--smoke` stops after these, sized for them: a 1 GiB stream limit in a 2 GiB file store on each
server.

## Step 3b

Without `--smoke`, the stream limit is 42,949,672,960 B (40 GiB) in a 48 GiB file store on each
server. After the one-minute run and its control, the script runs the rates file's phases: 5
minutes at 1x, 30 minutes at 10x and 10 minutes at 1x. Then it stops Dispatch for an hour of 1x
traffic, starts it again under another hour of 1x traffic, and waits up to 10 minutes for
`dispatch-ci` to drain. Every 5 seconds the sampler reads Dispatch's metrics, `dispatch-ci` and the
stream (`samples.jsonl`). After the restart each sample also reads the age of the oldest live CI
delivery that Dispatch has neither applied nor parked, in one repeatable-read snapshot.

`verify` then checks every delivery of the run (`sent.jsonl`, `verify.log`). `report.json`
holds:

- for each phase, the applied and parked messages a second and the batch p99 (from
  `envoy_dispatch_ci_intake_apply_seconds`);
- the lag curve: each sample's `envoy_dispatch_ci_intake_lag_messages`, oldest pending age,
  `dispatch-ci` counts, stream bytes and live snapshot, and the largest stream fill;
- `peak_catchup_seconds`, from the end of the 10x phase to the first sample whose lag reads 0
  while the intake holds `dispatch-ci` (`envoy_dispatch_ci_intake_bound` 1) and `dispatch-ci`
  reads nothing pending and nothing awaiting an acknowledgement: an intake that loses its hold
  writes a lag of 0 with work still pending, so that sample does not count;
- `rebind`: the offline hour's CI messages by kind, the time from Dispatch's restart until
  `dispatch-ci`'s acknowledgement floor passes the last of them, and the largest sampled live age
  until then.

The run passes when such a sample comes within 10 minutes of the 10x phase, the rebind's backlog is
drained within an hour, and the sampled live age stays under 10 minutes until then. A missing
sample, metric or snapshot gives UNKNOWN, never a zero. `ci-webhook-replay report`
(`loadtest/cmd/ci-webhook-replay/report.go`) reduces the samples into the report and its verdicts;
its tests judge sample files without the rig, so a verdict can fail in `go test`.

## Step 6: the CI repair at 10x

`repair.sh` measures W2-E4's CI repair (plan v12.6 §6, Step 6). It starts the same NATS cluster
and the same listener build as `load.sh`, and beside them `ci-repair-sim`, which is both the
traffic and GitHub:

- it generates a world of heads, suites, workflow runs, jobs and check runs from the busiest hour
  2026-12-18T20Z (`ci-busiest-hour.json`, read from BigQuery `theorem-app-spend.agent_spend`), at
  1x for an hour, 10x for three hours and 1x for two;
- it withholds the deliveries plan line 779-784 names, and records each one;
- it serves a GitHub stand-in that answers the repair's reads from the world's true state, so a
  read finds what GitHub holds whatever was withheld, and it logs every request with its
  `User-Agent`;
- it writes the pull requests' heads into `pull_request_heads` and `pull_request_former_heads`
  directly, each row already read, so neither reconcile polls them.

Dispatch is the `testhooks` build (`dispatchd-test`), with `DISPATCH_TEST_CI_OVERDUE_AFTER`
unset, so no wait of the repair is shortened and its delivery reconcile runs at production's
5-minute interval. Its App key is the run's own, which the stand-in's JWT check accepts, and
`DISPATCH_GITHUB_API_BASE` names the stand-in.

Once the listener copies CI deliveries and Dispatch's intake holds its position, the run records
the CI lane's activation (INFRA-7179 spec v26): `envoy-dispatch ci-lane activate --generation 1`,
with `activation-evidence.json` naming the rig's one listener replica, `ci-repair-rig`, as copying.
Until an activation is recorded the record counts no head whole, and a fact counts as made after it
only when its GitHub time is more than 5 minutes after the activation's database time. So
`repair.sh` writes into the start file the time 6 minutes after the command returned, and the
traffic starts no earlier than that time: every GitHub time of the traffic is after the
activation. The seed's rows are all from before it by their GitHub times, and recall reads none of
them.

Before the traffic the run seeds 30 days of the CI record, the askable heads and a year's
given-up need-10 rows (`sim seed`), and times two queries over them (`sim explain`,
`EXPLAIN (ANALYZE, BUFFERS)`): the step's own query, read from `repair.go` with `go/ast`, and the
gave-up gap's query of one seeded head, read the same way from `record.go`, which every read of a
head runs. Neither is a copy that can drift from the code it measures. It times both again after
the run.

`sim report` then writes `report.json` and `report.md`: one row for each reading of plan lines
787-792, with its pass rule and its verdict, from the run's own files (`requests.jsonl`,
`reads.jsonl`, `reruns.jsonl`, `withheld.jsonl`, `backlog.jsonl`, `samples.jsonl`, `sends.json`,
`explain-*.json`, `parked.json`) and Dispatch's pass log lines. A reading whose input is missing
is UNKNOWN, never a pass and never a zero. `repair.sh` exits 1 on a failed reading and 2 on an
UNKNOWN.

The full run is below. Its phases take 6 hours, but a head's runs finish up to about 2.4 hours
after the head arrives (the busiest hour's longest), re-runs later still, and the run then waits
up to 90 minutes for the owed objects, so with the 12-minute seed it takes 9 to 11 hours.
`--artifacts` keeps the run's own files, which the pod loses at its end: a report that fails can be
made again from them with `sim report -dir`.

```
legion-remote-test.sh --ref <head> --second-ref <listener build> --class build-nosandbox \
  --cpus 24 --mem 48Gi --postgres-cpus 8 --postgres-mem 16Gi --postgres-data-disk 96Gi \
  --work-disk 400Gi --deadline 43200 --keep-job --artifacts /work/out/ci-repair \
  --sh 'bash packages/envoy/loadtest/cievents/repair.sh'
```

The run keeps every delivery in `ENVOY_NOTIFICATIONS` under limits retention, so the stream must
hold them all: the full world's webhook bodies are about 71.4 GiB. `repair.sh` gives the stream
100 GiB and each of its three NATS servers 110 GiB, hence the 400 GiB work disk; these are the
test's sizes, not production's. Run `20261221T220518Z-e35b5918bc52-9b4c`, with a 40 GiB stream,
had every send refused from 4,451,878 sent until its deadline killed it, and it stored nothing.

A smoke run takes `--phases 1x=10m,10x=10m,1x-after=10m --tail 20m` and `--deadline 14400`. Its
deadline must hold the seed as well as the phases and the tail: the seed takes tens of minutes, and
a 2-hour deadline killed the run `20261220T094058Z-ec92520ad1cb-550b` before its report, which
stored nothing. While it sends and while it waits, the run prints a progress line every 5 minutes
with the deliveries sent, the owed objects applied, the listener's refusals with its last answer,
and the stream's messages and bytes against its limit, so a run its deadline kills still says in
the Job's log how far it came. Once the listener has refused every send for `REFUSE_LIMIT` (10
minutes), the run stops, writes its files and `ended.json` with the reason, and `repair.sh` prints
the stream's state, runs the report (its first reading, the run's end, UNKNOWN) and exits 2. A
lower `STREAM_MAX_BYTES` fills the stream on purpose, the control that the stop works.

### Limits of this measurement

- The skew between related deliveries is drawn, not measured, so every reading of a run before
  Step 0b is provisional. Each of Step 0b's three pairs (a job's `workflow_job` and `check_run`
  completions; a suite's completion and its last check run's; a workflow run's completion and its
  suite's) arrives 0 to 2 minutes apart, uniformly, in either order, half each. The workflow run's
  completion arrives on the same side of the suite's as the last check run's, so no check run
  arrives more than 2 minutes after a completion that need 1 takes as its proof. `world.json`
  holds each pair as the run drew it, and the report posts it as its first reading.
- The askable heads are a BigQuery estimate, not production's count: `seed.json` holds the
  estimate, its query and its read time, and the report names it.
- The stand-in verifies a JWT's signature, not its expiry.
- The run sends no background corpus: only the CI kinds it generates.

## Limits of the measurement

- The bodies are the recorded ones in `scripts/fixtures/github/recorded`, compacted. Check runs
  and suites get ids and heads of their own (the rates file's `heads_every`); workflow jobs and
  runs keep their recorded ids.
- The live age is sampled every 5 seconds, not observed continuously.
- PostgreSQL is the Job's sidecar, whose version and `max_connections` are in
  `database-create.txt`.
- No process is pinned to a CPU.
