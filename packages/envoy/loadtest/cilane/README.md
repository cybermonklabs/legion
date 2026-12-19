# The CI lane's real-surface and load rig

The CI lane is `notifications.ci.<owner>.<repo>.<kind>` on the stream `ENVOY_CI_EVENTS`.
This rig proves a change to it on the surface production runs:
the compiled listener, admitted through the real auth callout under its production grant, on a hub of three nats-server 2.15.4 processes (the release production's hub runs), with the real `envoy-infra topology`.
Nothing here is deployed; a pull request that adds a lane kind adds a set file or a rates file, and code only where a part of its own is new.

- `surface.sh <set.json>` runs the real surface for one set of bodies (`sets/`); each of its parts is a function of `parts.sh`.
- `load.sh <rates.json>` runs phases of load against one listener (`rates.schema.json`).
- `common.sh` is what both share: the tools, the builds, the hub, the listener and the `CHECK` lines.

Their command is `cilanehub` (`internal/testnats/cmd/cilanehub`): the hub, the bodies, the signed deliveries (`postset`, and `replay` at rates), and the reads.
`cilanehub verify` alone judges what the lane stored; `notif` and `order` report the GitHub lane and the order of the two lanes' publishes.
Its header says what each subcommand and flag does.

## Running them

Each script runs in one build Job pod at the repository root, on a native class (not gVisor: nats-server and the listener need the host's processes and ports), and prints its verdicts on `CHECK` lines.
With `legion-remote-test.sh` (`--project` your project):

```bash
# The real surface of a set: the listener under test at --ref, the controls at --second-ref.
legion-remote-test.sh --ref <commit> --second-ref <base commit> --class build-nosandbox --request-limits \
  --cpus 10 --mem 24Gi --work-disk 40Gi --deadline 7200 --artifacts /work/out \
  --sh 'bash packages/envoy/loadtest/cilane/surface.sh packages/envoy/loadtest/cilane/sets/w1b.json'

# The load of a rates file: 22 CPUs at least, which load.sh pins.
legion-remote-test.sh --ref <commit> --class build-nosandbox --request-limits \
  --cpus 22 --mem 64Gi --work-disk 100Gi --deadline 14400 --artifacts /work/out \
  --sh 'bash packages/envoy/loadtest/cilane/load.sh packages/envoy/loadtest/cilane/rates-w1b.json'
```

The rig's commands are always built from `--ref`.
The listener and `envoy-infra` under test are built from `HEAD_ROOT` (the `--ref` checkout unless set), the controls from `BASE_ROOT` (the `--second-ref` checkout, `RT_SECOND_ROOT`, unless set).
So `HEAD_ROOT=$RT_SECOND_ROOT bash .../surface.sh <set>` runs the same checks against the base's listener, the control that shows a check can fail.
`LISTENER_ENV='KEY=VALUE ...'` gives load.sh's listener more settings.

Each script exits with the count of failed checks (at most 255), and writes `$OUT/<name>/` (`/work/out/<name>/`, `<name>` the set's or the rates file's `name`): every log, every read, `checks.jsonl` and `summary.json` (every `CHECK` and `INFO` line of this run as JSON).
A run empties its own directory first and no other, so no check judges an earlier run's file and two runs whose names share a prefix (`w1b`, `w1b-resize`) keep both runs' files in one `OUT`; `outputs.test.sh` is that control, which CI runs as `//packages/envoy/loadtest/cilane:outputs_test`. Each read also removes its output file before it reads.

## What each CHECK line means

A line reads `CHECK <name>: PASS|FAIL|UNKNOWN <detail>`.
`UNKNOWN` says the check read nothing it could judge (a kind with no send, a comparison with no lines); it counts as failed, never as a pass.
A run that wrote no `CHECK` line ends with `CHECK <script>-checks-ran: UNKNOWN` and fails.
An `INFO` line is reported and not gated.

A kind's stored-once verdict judges the deliveries the listener answered 2xx: each must be on the stream once, and none it did not answer 2xx may be there.
A delivery answered 5xx and not stored is counted (`never_2xx_not_stored`) by `verify`.
`<kind>-taken` fails it for a lane kind in every phase; for the corpus, `no-5xx` and `schedule` judge it, unless the phase's `report_only` names them.
A kind with no delivery answered 2xx is `UNKNOWN`.

### surface.sh

Each name begins with the set's name.
The set's `surface.parts` say which parts run; they run in the order of surface.sh's `PARTS` table, which also names the set fields each part reads, the builds it needs and its hub.
The parts marked `a` there (lane-on, topology, deliveries, failed-publish, fresh-mode) share one hub and one listener under test.
surface.sh refuses (exit 64) a set that names no part, a part it does not know, or a part without the set fields it reads: `ci_events_max_bytes`, `file_store_rise` and `ci_events_consumers` for `list`; `ci_events_max_bytes` and `ci_events_consumers` for `lane-on`; `lane_kinds`, `lane_subjects` (each lane kind's literal subject) and `github_lane_payload_kinds` for `deliveries`; `fail_body` for `failed-publish`; `order_control` (the file, the block moved and the line it goes after) for `order-control`; `base_lane_kinds` for `base-control`.
A hub or listener that does not start reports `hub-a-setup`, `listener-a-setup` or `base-c-setup` as failed in place of the checks of the parts on it, and is stopped, so a later part starts clean.

| Part | Check | Passes when |
| --- | --- | --- |
| `list` | `list-ci-row-limit` | the head's `envoy-infra topology list --json` lists `ENVOY_CI_EVENTS` at the set's `ci_events_max_bytes`, 72 h, 3 copies, with exactly the durables of `ci_events_consumers` |
| | `list-filestore-rise` | both lists exit 0 and give a numeric `fileStore`, and the head's less the base's is the set's `file_store_rise` |
| `lane-on` | `listener-made-stream`, `listener-made-durable` | the listener under test, started with `ENVOY_CI_LANE=on` on an empty hub, logs that it made the stream and each durable of `ci_events_consumers` as their row declares them |
| | `durable-settings`, `stream-settings` | the hub holds them as the row declares them (the stream at `ci_events_max_bytes`) |
| `topology` | `topology-check-sees-missing-rows` | the control: `envoy-infra topology check` exits 1 and reports the rows nobody made yet as missing |
| | `topology-check-ci-row-clean` | that check answered (the control passed), and no difference it reports names `ENVOY_CI_EVENTS` |
| | `topology-apply-then-check-clean` | after `apply`, `check` reports none |
| | `restart-no-create-no-difference` | the listener started again sends no create or update call for `ENVOY_CI_EVENTS` (the API watch, which saw the first start's) and logs no make and no difference |
| `deliveries` | `every-delivery-200` | each body, posted once and again as GitHub's redelivery, is answered 200 |
| | `<kind>-stored-once` | `cilanehub verify`: each delivery of the kind the listener answered 2xx is on the stream once, under its GUID, on its kind's subject, its envelope the one `contracts.GithubCIEnvelope` gives it and its payload the bytes sent |
| | `ci-lane-envelopes` | every lane kind passes, no envelope differs from the listener's own, and no message on the lane is a stray (a GUID not sent, or an id that is no GUID) |
| | `ci-lane-<kind>-subject` | each delivery of the kind is on the set's literal `lane_subjects` entry, keyed by its GUID, dedupe key `github.<GUID>`, the body byte for byte: a check that does not call the listener's own code |
| | `github-lane-as-given` | `cilanehub verify`: on `ENVOY_NOTIFICATIONS`, each lane delivery has one message on each topic of the envelopes `contracts.GithubEnvelopes` gives, and each message's envelope names the subject it is on (`UNKNOWN` when the stream gave no message) |
| | `github-lane-payload-kinds` | every GitHub-lane payload's kind is one of the set's `github_lane_payload_kinds` |
| | `github-lane-first` | `cilanehub order`: each delivery published on both lanes published on the GitHub lane first, in each attempt |
| | `counter-by-event` | `envoy_webhook_ci_lane_total` reads exactly n for each lane event and action, stored and duplicate, n being its deliveries (a whole-line match; `UNKNOWN` with no lane delivery sent) |
| `failed-publish` | `failed-publish-non-2xx`, `failed-publish-github-lane-stored` | with the stream deleted under the running listener, the set's `fail_body` is answered 5xx after its GitHub-lane envelopes are stored |
| | `redelivery-stored`, `redelivery-once-on-lane`, `redelivery-github-lane-one-copy` | after `apply` makes the stream again, its redelivery is answered 200 and stored once on each lane (`notif` counts the GitHub lane, since `verify` judges deliveries answered 2xx alone) |
| `fresh-mode` | `fresh-check-missing-is-difference`, `fresh-apply-makes-clickhouse-ci`, `fresh-check-after-apply` | with `ENVOY_CONSUMER_NAMES=fresh`, a missing `clickhouse-ci` is a difference, `apply` makes it as declared, and `check` is then clean |
| | `control-base-fresh-apply-makes-none` | the base's `apply` in that mode runs to its end and makes no `clickhouse-ci`, and the consumer list answers; for the base's check and apply `ENVOY_CI_EVENTS` is set to the base's own limit (apply never lowers one), and back to the limit it had before after (`cilanehub limit -set-max-bytes`) |
| `order-control` | `control-tree-restored`, `control-order-sees-ci-lane-first` | the head's listener built, through `go build -overlay` from a copy, with the set's `order_control` edit (its CI-lane publish moved before its GitHub lane): the order check reports each delivery on both lanes, and the file under test is byte for byte as it was |
| `base-control` | `control-base-stores-lane-kinds` | the base's listener stores on the lane exactly the set's `base_lane_kinds` (`cilanehub verify`, judging no kind, counts what it stored) |
| | `github-lane-unchanged-against-base`, `answers-equal-against-base` | its GitHub-lane messages and its answers are byte for byte the head's, which the part deliveries wrote in this run (`UNKNOWN` without them) |
| `raise` | `raise-base-makes-its-limit` | the base's listener, on an empty hub, makes `ENVOY_CI_EVENTS` at the set's `raise.base_max_bytes`, and the part then sets a 3-minute duplicate window on it, which no row declares |
| | `raise-check-sees-the-held-limit` | the control: the head's `envoy-infra topology check` answers (exit 1, `ENVOY_CI_REVISIONS` reported missing) and names that held limit against the head's row |
| | `raise-head-raises-to-its-row`, `raise-one-update`, `raise-changes-max-bytes-alone` | the head's listener, started on it, leaves it at `raise.head_max_bytes` with the 3-minute window after exactly one `$JS.API.STREAM.UPDATE.ENVOY_CI_EVENTS` on the API watch during its start (the window's edit before it is the watch's control), and the hub's configuration before and after differs in `max_bytes` alone (`cilanehub limit`; UNKNOWN when a reading is empty): a raise that sent the row's configuration would reset the window |
| | `raise-head-logs-the-raise`, `raise-head-logs-no-limit-difference` | its start logs `raise.head_log` at INFO and no `max_bytes` difference |
| | `raise-older-row-sends-no-update`, `raise-older-row-keeps-the-raise`, `raise-older-row-logs-the-difference` | the base's listener started again on the raised stream sends no update (UNKNOWN when the watch saw none at the head's start), leaves the limit, and logs `raise.base_log` |
| | `raise-check-ci-row-clean` | the head's `envoy-infra topology check` answers, names the 3-minute window, the one difference the part made, and no other difference of `ENVOY_CI_EVENTS` or its durables |
| | `raise-control-start-ends-naming-dispatch-ci`, `raise-control-sends-no-update`, `raise-control-limit-stays` | on a hub whose callout grants the base's natsgrant (`hub-base`, the rig's `cilanehub` built against `--second-ref`'s packages through a `go build -overlay`: a broker of the base's release), the head's listener ends its start at ERROR naming the refused read of `dispatch-ci`, sends no update (the API watch and the servers' refused publishes; UNKNOWN when the servers' logs hold no refused read of `dispatch-ci`), and the stream keeps `raise.base_max_bytes` |

### load.sh

Each name begins with the phase's name, but the last.
load.sh refuses (exit 64) a rates file with two phases of one name, before it starts anything.

A send of `cilanehub replay` or a message of `cilanehub flood` due while the rig was stopped, as a shared build node stops it for about 250 ms, goes out late, never dropped, and the sends due meanwhile go out at once after it; so does a send that finds every slot of the replay's `concurrency` taken.
A schedule keeps up when it issued every scheduled send, at least 99% of them within the phase's window (its `duration` from the schedule's start, and 100 ms for the send due at its end), and its last within 10 s after the window.
A sender that cannot keep up with its rate falls further behind each second and below that 99%; one stopped for a moment catches up.
A send not issued by the window's end and the 10 s grace has failed the phase already, so the generator issues nothing after them: a listener that answers nothing ends the phase there, not hours later.
A pause anywhere but the phase's last moments leaves its window whole; one that runs to the window's end may leave out of it only the 1% the floor allows, about 100 ms and 1% of the duration of sending: 3.1 s for a 5-minute phase, 18.1 s for a 30-minute one, and 0.3 s for the 20-second base phase of `rates-smoke.json`, whose short phases a 500 ms pause at their end fails.

| Check | Passes when |
| --- | --- |
| `<kind>-stored-once` | each delivery of a lane class's event (`lane` is not false) that the listener answered 2xx is on the stream once over the phase, payload byte for byte, and none it did not answer 2xx is there |
| `github-lane-<kind>` | on `ENVOY_NOTIFICATIONS`, each such delivery has one message on each topic of the envelopes `contracts.GithubEnvelopes` gives, and each message's envelope names the subject it is on (`UNKNOWN` when the stream gave no message) |
| `<kind>-taken` | every delivery of a lane class's event was answered 2xx; gated in every phase, whatever its `report_only` |
| `<class>-issued` | `cilanehub replay` issued a lane class's whole schedule and kept up with it; gated in every phase, whatever its `report_only` |
| `no-5xx` | no send was answered 5xx or failed |
| `schedule` | `cilanehub replay` issued every scheduled send of every class, the corpus included, and kept up with each schedule, each class's schedule was within 1% of its rate, and every answer was 2xx |
| `flood-<kind>` | the stream acknowledged every message the flood's schedule asked for, and the flood kept up with its schedule |
| `<class>-lateness`, `flood-<kind>-lateness` | an `INFO` line, never gated: the largest lateness of a send of the class or flood, and its count of sends later than 100 ms; `PASS` says only that the replay or the flood reported them, `UNKNOWN` that it reported none |
| `no-stray-or-double` | no stored id was unsent, none is no delivery GUID, none is stored twice, no kind but a lane class's holds a message that is not a flood's, and no kind but a flood's holds a flood message |
| `stream-kept-all` | the stream dropped no message: its first sequence is 1 and it holds every sequence to its last |
| `clickhouse-ci-pending` | at the end, `clickhouse-ci` holds every message of the stream pending |

Each phase's `<phase>-verify.json` holds, per kind, the messages and bytes it put on the stream (`kinds`, floods' among them) and every count behind the verdicts; a kind no lane class names is reported `not judged`.
`load-samples.jsonl` holds the listener's and each server's CPU and memory every 5 s.

## Adding a kind

- A body the listener takes: a set file in `sets/` (`cilanehub bodies` derives each body from a recorded one by `set`, `copy` and `fill`), with its kind in `lane_kinds`.
- A load: a rates file with a class of that event, or a `flood` of its subject at its rate and size where the listener does not publish it yet.
- A part the surface lacks (a raise, a second program): a function `part_<name>` in `parts.sh` and a row in surface.sh's `PARTS` table naming the set fields it reads.
