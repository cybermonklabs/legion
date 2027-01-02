# The test scripts of INFRA-10519

These scripts drive a real Dispatch server whose database has none of the eleven tables of the delivery record (`eleven.txt`).
They are for the tester of INFRA-10519 and are not part of the product: this branch has no pull request and is never merged.
All names, tokens and events in them are made up.

## What each one shows

| Script | Shows |
|---|---|
| `two-builds.sh` | `c-two-builds`: the two-build tests beside a release, on the build cluster. It counts the cases and each log line with 42P01 (a missing table). |
| `close.mjs` | `c-same-answers`: an issue whose check waits for a deploy closes after `dispatch deploy`, and not before. |
| `settings.mjs` | `c-settings-refused`, its last sentence: the older `dispatch` command (pi-envoy 44.0.0) lists the settings and saves `new-issue`. |
| `december.mjs` | The `dispatch` command of build 6ca8f1c4c98f (pi-envoy 29.1.0), which calls `/api/v1`: `config list`, `set new-issue`, `get delivery`, and one setting that it can still save. |
| `kept.mjs` | 118 GitHub events that an older release kept, a push and a grant whose marks fail two times, and a push and a grant whose marks always fail. |
| `keys.py` | The key columns of the same events, by the function `events_row_security_stamp` of the head and by another text of it, side by side. |
| `claims.mjs` | The claims of pull requests (#17696) across a roll: #17696's release, then the newer one, then #17696's again, beside a copy that stays on #17696's release. |
| `all.sh` | The last three in turn, or with `control` the two checks on the older release. |

## Start the rig

It needs PostgreSQL 18, `bun`, `openssl`, `gcloud` and `LEGION_REMOTE_TEST`, which a Legion pod has.
Everything goes into `$RIG`, by default `$TMPDIR/rig-10519`.
The ports are fixed: 5544 (PostgreSQL), 18921 (the stand-in for GitHub), 34403 on 127.208.231.115 (NATS) and 47400 (the listener).

Fetch a new commit alone, since a plain `git fetch` compares it with every branch of the clone and takes minutes: `git fetch --no-tags --no-write-fetch-head --negotiation-tip=<the head before> origin <commit>`.

1. `./setup.sh <checkout> <ref>`: takes the stand-in for GitHub and the dev stack from `<ref>` of a checkout, installs both commands and makes a new key for the test App. It gives the server of the stack 300 seconds to start: on a busy disk its migrations take longer than the 60 seconds of `dev-stack.sh`.
2. `./build.sh <ref>`: builds `<ref>` and the older release v101.0.0 on the build cluster, into `$RIG/builds/<12 characters of ref>`. The first build also serves as `current`, which the services use.
3. Start these four, each as a service of its own, and wait for each before the next: `./service.sh pg`, `./service.sh github`, `./service.sh nats`, then `./service.sh buckets` (it ends), then `./service.sh stack`.
4. `./service.sh listener`: it ends when the listener answers.

## Run

- `./two-builds.sh <ref> <release tag>`: the tag is the newest `legion-envoy-v...` in the history of `<ref>`. It needs no rig, only `setup.sh` or `mkdir -p "$RIG"`.
- `python3 -I keys.py <database> <file.sql>`: the database is one that a build has migrated and no server uses, such as `close_<port>` after `close.mjs`. The file holds the other `create or replace function public.events_row_security_stamp()`, such as main's. Two copies of the database are made and dropped again.
- `bun claims.mjs <name> <older build> <newer build> <port> <db>`: the older build is #17696's release, and its `previous` is a release before it. Two trial runs belong to it: with the same build on both sides nothing may differ, and with `FAULT=1` (the marks forget what the rows name) "SHOWS MORE" must appear.
- `./all.sh <build> <first port>`: start it after `build.sh` has ended. It takes 10 ports from `<first port>` and stops at once if one is taken. `kept.mjs` waits for a pass of five minutes two times.
- `./all.sh <build> <first port> control`: run it last. The older release cannot apply the events, so it leaves them on the bus, and the next server takes them. Before the next head, empty the bus: `./service.sh stop`, stop the service `nats`, delete `$RIG/nats-store`, then start `nats`, `buckets` and `listener` again.

Run one server at a time: two servers share the events of one bus.
Each start needs ports that no earlier run used, so that no open connection of an earlier server is in the way.

## What to expect

- `close.mjs`: "no row" first, then the close is refused with `no_deploy`, `deploy_not_merged` two times and `no_result_from_deploy`, then `in_progress -> done`. `errors` is `{}`, or holds one 57014: the background fill of the keys of `events` ended at its time limit, and it runs again. `naming` equals `lookups`: the only statements that name a table of the eleven are lookups of retired indexes. On v101.0.0: 42P01, no head row, and a close that comes too early.
- `settings.mjs`: nine rows, and an error on `delivery` alone (`API_ROUTE_ENDED`). `new-issue` is saved. GET and PUT of the ended addresses answer 410. On v101.0.0 the row `delivery` has no error, and GET answers 200.
- `kept.mjs`: nothing is kept at the end. The heads are 41 open, 42 merged, 43 open, 44 merged and 31 merged. 111 pull request events are given up (110 bad ones and `k-no-number`). The push and the grant go through at the third try. After 30 tries the other grant is given up and the other push is kept, then applied. The pull request beside them waits about 20 s: the consumer takes four unfinished events at a time, and the four failing ones hold every place.
- `claims.mjs`: no "SHOWS MORE": a limited reader gets no pull request that the copy hides. The lines marked "allowed" name their cause. Those of R3 are the repository that only a stored row tied to the hidden project, and a later change of a project or an issue.
- `keys.py`: "differences: 1" for `issue.deployed` alone, which is for readers of every project (`["*"]`), against main's function of 20270102002800.
- `two-builds.sh`: it holds 14 cores for the run, since a run with the usual 8 went red by time on a busy machine. No failed case, "naming the eleven: 0", and no line "the run failed". That last line decides, not the times of the cases: a run can go red by its time limit with no failed case, and a run with three cases over 60 s has passed. The `usage:` line in `two.run` says how many cores the run got. The fewer it got, the slower it was: with a mean of 9 cores the slowest shard took 43 s, with 6.8 it took 84 s and the run was red. Two cases of the table `agreements` are skipped beside v102.7.1 and newer, since those releases make that table themselves.

After the task `drop-tables`, a migration removes the tables. The scripts then find nothing to drop and run as before.

## Stop

`./service.sh stop` stops the servers and the listener. Stop the four services, then delete `$RIG`.
