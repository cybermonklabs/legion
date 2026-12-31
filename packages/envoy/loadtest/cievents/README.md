# The CI webhook rig

`load.sh` drives the webhook listener and Dispatch's CI intake end to end. It sends signed GitHub
deliveries to the listener, counts the CI copies the listener stores on `ENVOY_CI_COPIES` (the
fields of each body that Dispatch reads, `githubbody.ProjectCICopy`), and checks each sent CI
delivery against those copies and Dispatch's record. The Go command it
runs is `loadtest/cmd/ci-webhook-replay` (`replay`, `observe`, `verify`, `answers`).

## The listener build

The listener must publish to the dedicated streams and support the notification retention keeper.
The Dispatch and listener builds must use the same stream routing.

Give it in one of two ways:

- `--second-ref <commit>`: a commit that holds both, such as a temporary merge of the two branches
  pushed to a scratch branch. The script builds `./cmd/listener` and `envoy-infra` from it
  (`RT_SECOND_ROOT`).
- `--listener-bin PATH`: a linux/amd64 listener binary built from such a commit, staged with
  `--input listener=<object>#<generation>@<sha256>` and named as `/work/in/listener`. `envoy-infra`
  is then built from this checkout.

The listener manages `ENVOY_NOTIFICATIONS`. The script sets `ENVOY_NOTIFICATIONS_RETENTION`
from `--retention` and waits up to five minutes for the requested retention, three replicas,
and the configured byte limit (`stream-start.json`).

- `--retention interest`, the default: interest retention with a keeper that covers every
  notification subject, including session CI references and receipts. The verification exits 2
  when it cannot read the keeper's filter configuration (`stream-start.json.keeper-check`).
- `--retention limits`: no keeper check. The copy and receipt streams always use limits retention.

The retention the run measured is in `retention.txt`, and the listener's `go version -m` output in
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

# The answers of ten recovery passes, 7,460 in each, beside ordinary events.
legion-remote-test.sh --ref <dispatch-commit> --second-ref <listener-commit> \
  --class build-nosandbox --cpus 24 --mem 48Gi --postgres-cpus 8 --postgres-mem 16Gi \
  --work-disk 160Gi --deadline 7200 --script packages/envoy/loadtest/cievents/load.sh --answers 7460
```

An optional rates file path follows the flags; the default is `rates-e1-intake.json`. `OUT`
defaults to `ci-events-out` and `DATA` to `ci-events-data` in `$TMPDIR`; the script refuses a
directory another run used. It stops only the processes it started, and leaves its database and
files. NATS listens on loopback ports 14222–14224, 16222–16224 and 18222–18224, the listener on
19020 and Dispatch on 19031.

The script exits 0 when every check passed, 1 when a check failed (a line starting `FAIL:`), and
2 when it could not read what a check needs (`UNKNOWN:`) or on a usage error.

## The one-minute run and its control

Every run starts with these.

1. The 1x phase's four CI kinds, scaled to 60 deliveries in 60 seconds by largest remainder, with
   the background beside them. All 60 must be answered 2xx. `verify` of those 60 must pass
   (`minute-verify.log`): one copy each on the stream, holding the fields of the body sent (each
   sent line's `copy_sha256`), and each applied or parked once.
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

## The answers of recovery passes

`--answers N` runs this in place of step 3b. It measures how long the answers of the CI repair wait
for Dispatch and for the listener, and whether ordinary events wait meanwhile.

1. `fill.sql` fills Dispatch's tables as after an outage of half a day: 1,065,528 receipts of lost
   copies, and rows of the claims, check runs, jobs, suites, workflow runs and pull requests beside them.
2. The 1x phase runs for five minutes without answers (`quiet`), then for the length of the passes
   (`answers`).
3. Beside it, `ci-webhook-replay answers` publishes the passes (`--passes`, 10 by default), one each
   4 minutes 30 seconds, which is the least time between two starts of a pass. A pass is `N` answers
   in their short form, from two installations side by side, each answer after the last one's
   acknowledgement.

`passes.jsonl` holds, for each pass, the seconds until it was published, until Dispatch had applied
its last answer and until the listener had acknowledged it, and what still waited for each of them
when the next pass was due. `answer-samples.jsonl` holds the positions and the stream's bytes, four
times a second at most. `quiet-waits.json` and `answers-waits.json` hold the middle, the 99th of 100
and the longest wait of the ordinary events, from the send to the start of the transaction that
applied them.

The run fails where a pass is not taken by both before the next is due, or where the receipts it
answered are not settled. It also fails where an ordinary event is not applied 60 seconds after the
last send, and where one waits over 10 seconds, beside the answers or without them. So no ordinary
event waits more than 10 seconds longer than it would without the passes.

The run has no round trip to a database on another machine, and PostgreSQL waits for no disk where
the Job runs it without fsync. Dispatch names no repository of a merge window, so the intake writes
no window view.
