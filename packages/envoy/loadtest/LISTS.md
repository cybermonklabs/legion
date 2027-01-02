# Lists and the issue list in the load test

[README.md](README.md) is the load test's guide.
This page holds what the read limits of the lists ([INFRA-7293](dispatch://INFRA-7293)) and the issue list ([INFRA-7548](dispatch://INFRA-7548)) add to it: their files and settings, the list seed and the issue list's corpus, the route-mix lines, forms and placeholders, the probe, the roster front, the access-log report and the two Jobs.
A cross-reference "(…, below)" or "(…, above)" names a section of this page or of README.md.

## Files

| File | What it is |
| --- | --- |
| `api.go` | The Dispatch HTTP client, with the request trace that gives the arrival time; the refusal code of a failed answer, whether an answer is an attachment (a stored file's bytes, `isAttachment`), and the class of a connection-level failure; `callRaw` sends a body of any type (a multipart upload), and `callKeyed` and `callRetryKeyed` send a write under an idempotency key; a request goes as a person (the identity header), a person's own agent token, or the stack's shared bearer (`who`); `callForm` sends an issue-list form's request through a client of its own that adds no `Accept-Encoding` and decodes nothing, and reads the body to its last byte; `callRawWithHeaders` carries a conditional read's `If-None-Match` and User-Agent (Conditional reads, below) |
| `seedlists.go` | `loadgen seed-lists`: the list seed of [INFRA-7293](dispatch://INFRA-7293) (`listseed.Seed` at c-limits' sizes) by SQL, its stored roster made stale, then the people's agent tokens, which `seedtokens.go` mints (The ten-times corpus and the list seed, below) |
| `seedissuelists.go` | `loadgen seed-issue-lists`: the issue list's corpus of [INFRA-7548](dispatch://INFRA-7548) (`issuelistseed.Seed` at its `Production` profile, or `Tenfold` with `-profile tenfold`) by SQL, `issue-list-corpus.json`, and the counts it reads back; for `Tenfold`, the restricted reader, who sees one small project alone, and the private project, which `person-7` alone is listed on and the people's tokens do not see (The issue list's corpus, below) |
| `seedtokens.go` | `loadgen seed-tokens`: the people's agent tokens alone, the token half of `seed-lists`, which `stack.sh seed --corpus issue-lists` runs |
| `tokens.go` | The people's own agent tokens: their mint through `POST /api/v1/me/agent-tokens`, `tokens.json` (mode 600), and who a route's request is sent as (`requestIdentity`), a line's one person of `person:<login>` among them |
| `probe.go` | `loadgen probe`: a step's writes and identities tried once on the clone the step measures (The probe, below) |
| `rosterfront.go` | `loadgen roster-front`: the front of the listener that pads its session list, or with `-sessions` adds the ids of `loadgen roster-sessions`' file to it (The roster front, below) |
| `accesslog.go` | `loadgen accesslog`: Dispatch's access lines read, reported by route and judged on the read limits, each line to its `first_byte_ms` where it carries one (The access-log report, below) |
| `accesslog_issuelist.go` | The issue list's report of `loadgen accesslog`: its routes, the list of one priority, the `/api/v2` filters, the size classes beside production's shares, the forms and the streams' cost, and under `-v2-forms` the `/api/v2` forms' report, which judges each form on the read limits over the time it is judged and over that time's last 5 minutes (the whole window, or for a mix of groups the groups' judged minutes for each route and throughout form and its group's for a form of a group, each group's forms in a table of its own), with the all-visible share of `issues` at the window's start and end under `-visibility` (The access-log report, below) |
| `issuelist.go` | The issue list's load: a route line's form (its encoding, `trees` and the User-Agent `loadgen-issue-list/<form>`), the forms' own client, the `{il_*}` placeholders from `issue-list-corpus.json`, each `changed_after` line's cursor, and each paging line's pager, which pages a form through its whole answer (Route mix, below); and `loadgen issue-list-totals`, c-v2-tenfold's comparison of each page's total with its form's count by SQL (The issue list's checks in a Job, below) |
| `routes-INFRA-7293.txt` | The route mix of [INFRA-7293](dispatch://INFRA-7293)'s read limits: each of its routes at its rate a second (The INFRA-7293 mix, below) |
| `routes-INFRA-7548.txt` | The route mix of [INFRA-7548](dispatch://INFRA-7548)'s issue list: each form of the issue list at its rate a second, with the encoding and the headers of the clients that send it (The INFRA-7548 mix, below) |
| `routes-INFRA-7548-v2-tenfold.txt` | The route mix of R7, the `/api/v2` issue list at ten times the data: each `/api/v2` form c-v2-tenfold names at 1 a second while it runs, read with a person's token as the reader who sees every project but the private one, the `changed_after`, `priority` and `advances` forms twice more, as `person-7`, who sees every project, and as the restricted reader, who sees one small project alone, and the `priority=none`, four-level and `priority=3` forms as the walk reader `person-11`, who sees the largest project alone, each paging through its whole answer; the plain, `ancestor=`, `changed_after=` and `key=` forms run throughout and every other form in one of three groups of 30 (`group=<n>`), which the issue list's Job's `v2-explain` mode explains and its `v2-tenfold` mode runs (The INFRA-7548 mix, below) |
| `routes-INFRA-7548-v2-tenfold.counts.sql` | The count by SQL of the issues each form of that mix keeps and its reader may read, with which the Job's `v2-tenfold` mode compares each page's `total` (The INFRA-7548 mix, below) |
| `routes-INFRA-7548-v2-priority-gate.txt` | The query-plan gate's priority forms at ten times the data: `GET /api/v2/issues` and the largest project's route, each with `priority=none`, with every priority level (`priority=0` to `3` and `none`), with the four levels without `none` (`priority=0` to `3`), with `priority=3` and with `advances=none`, as c-v2-tenfold's three readers and as the walk reader `person-11`, whom the Tenfold seed lists on the largest project alone; a form the v2 mix names too is the same line there, and the `advances=none` forms are the gate's alone; the Job's `v2-explain` mode reads it after the v2 mix, with the boot fills of `priority_members` and `issue_resolved` done and then held not done, and no step runs it (The issue list's checks in a Job, below) |
| `testdata/accesslog/` | Dispatch's access lines as the real systems wrote them, for `loadgen accesslog`'s tests: `production.txt`, one line of each shape from production's log, each host, caller, address and peer replaced by a placeholder; `issue-list-production.txt`, production's lines of the issue list in each size class and of `GET /api/v2/issues`, read the same way; `issue-list-new-shapes.txt`, the lines of each shape the request line gained for the issue list, which `TestTheRequestLineShapesForTheJudge` (`internal/dispatch/accesslog`) prints; and `issue-list-advances-forms.txt`, the lines of four advances forms, which `TestTheRequestLineNamesTheAdvancesFormAndNoID` (`internal/dispatch/api`) writes under `ISSUE_LIST_CAPTURE_DIR` (The access-log report, below) |
| `testdata/changedafter/` | The `/api/v2` issue list's `changed_after` pages as a built server answered them, which `TestTheV2IssueFiltersAnswerOnABuiltServer` (`cmd/dispatch`) writes under `ISSUE_LIST_CAPTURE_DIR`, and the base's refusal of the filter, `base-refused.json`: the load client's cursor is tested on them |
| `testdata/heaponly/` | Two made-up `heap-only.json` in `heap_only_summary`'s shape, a base run and a head run, over which `heaponly_test.go` runs `job/issue-list-run.sh heap-only-judge` (The issue list's checks in a Job, below) |
| `testdata/rosterfront/sessions.json` | The stack's own listener's answer to `GET /v1/sessions?include=unresponsive` with three sessions, which `loadgen roster-front` clones its synthetic sessions from (The roster front, below) |
| `job/lists-run.sh`, `job/lists-job.yaml` | One run of INFRA-7293's read limits in a Kubernetes Job, and its manifest (The lists run in a Job, below) |
| `job/issue-list-run.sh`, `job/issue-list-job.yaml` | Every heavy check of INFRA-7548's issue list in a Kubernetes Job, one mode a run (`load`, `heap-only`, `v2-explain`, `v2-tenfold`, `check-stream`, `v1-same`, `lint-counts`, `scale-tests`), the render of that Job, the submitter's `heap-only-judge` of c-heap-only's four runs, and its manifest (The issue list's checks in a Job, below) |
| `job/v2-tenfold-count-cap.patch` | c-v2-tenfold's second negative control: Dispatch's `/api/v2` issue list with its `total` capped at 1,000, applied to a scratch commit of the head and never merged (The issue list's checks in a Job, below) |
| `job/v2-tenfold-start-state.sh` | run-step.sh's `--before-window` script of the `v2-tenfold` mode: c-v2-tenfold's start state of `issues` before the probe and the warm-up, updates that change no value, read right after them and before any autovacuum (the judge's visibility recovery holds at least 50% of its heap pages not all-visible then), with each build's own settings of `issues` kept, or, with `ISSUE_LIST_V2_START_STATE=skip` on the base side alone, a reading of `issues` at that moment alone (`issue-list-run.sh`'s `v2-start-state` mode) |
| `common.sh` | What the step scripts share, sourced by each: the `LOADTEST_ROOT`, `LOADTEST_SRC` and `LOADTEST_DISPATCH_SRC` paths, the run lock (One run at a time, below), and the setup, start, seed and migration check before a step. The CPU lists' checks (`check_cpu_lists`, which settles the generator's list against the pod's CPU quota with `generator_cpus`, `quota_cpus` and `cpu_quota`, and `check_cpu_affinity`, whose verdict that the pin binds is kept in `$LOADTEST_ROOT/affinity.json` for the rest of the boot; Environment, below), the server list's CPU count (`server_cpu_count`), Dispatch's `GOMAXPROCS` and its refusal (`gomaxprocs`), the refusal a step's `meta.json` gives (`gomaxprocs_refusal`), the wait for a step's window, which a step that ends without one ends at once with its not-run record (`wait_for_window`, `not_run_record`, `window_start`; Acting at a moment of the window, below), and the quiet-box gate before a step (`wait_for_quiet_box`, which reads the box with `box_busy_reading`; A quiet box before each step, Environment, below). The seed's writes in their order (`seed_writes`, with `run_dispatch_seed` and `dispatch_seed_tree` for `--corpus dispatch-seed`, and the corpora `--corpus` takes, `SEED_CORPORA`: `dispatch-seed` and `issue-lists`; The seed, below). Also the replay's download and verify of the manifest's parts, file artifacts of `LOADTEST_REPLAY_ISSUE` (`replay_fetch_parts`, `replay_get_bundle`), which `stack.sh replay-get` and `cluster/cluster.sh replay-prepare` both call |
| `*_test.go` | Unit tests, conditional reads, route-cost reporting and the credential and private-name protection tests among them. They need no NATS, and no Postgres but `TestTheListSeedWritesTheSizesItIsAsked`'s, `TestTheIssueListSeedReadsBackItsCorpus`'s, `TestTheV2TenfoldCountsCountWhatTheFormsKeepOnTenth`'s, `TestTheIssueListSeedWritesProductionsShape`'s, `TestTheV2TenfoldCountsCountWhatTheFormsKeep`'s and `TestTheRestrictedReaderSeesItsOneProjectAlone`'s, each of which takes a database of the server `DISPATCH_TEST_DATABASE_URL` names (`storetest.Open`) and skips without it; the two that read Production's corpus also skip without `DISPATCH_ISSUE_LIST_SCALE_TESTS=1`, which the Job's `scale-tests` mode sets and CI never does; `heaponly_test.go` runs `job/issue-list-run.sh` with `bash` and `jq`: `cd packages/envoy && go test ./loadtest/` |

## Settings

| Variable | Default | What it sets |
| --- | --- | --- |
| `LOADTEST_PG_LOCALE` | `stack.json`'s `pg_locale`, else `C` | The libc locale `setup`'s `initdb` makes the cluster in, with encoding UTF8: `C`, `POSIX` or `<language>_<territory>.UTF-8`. `setup` compiles a locale other than `C` and `POSIX` with `localedef` into `$LOADTEST_ROOT/locale`, which `LOCPATH` names to `initdb` and to each start of Postgres, so the image need not list it, and it stops when `localedef` cannot. `setup` records it as `pg_locale`; later commands reuse it with the variable unset, refuse another on a root that holds data, and `start` refuses a cluster whose `template1` is in another. Production's database is in libc `en_US.UTF8`, where a sort of text in the database's collation calls `strcoll`; the issue list's Job (`job/issue-list-run.sh`) sets `en_US.UTF-8`. |
| `LOADTEST_DISPATCH_ENV` | unset | A file of `NAME=value` lines appended to Dispatch's environment when `stack.sh` starts it, which is how the spec loop's stack points Dispatch at `loadgen stub-embed` (The embedding gate and the stub embedder, below), and how a lists run points its `ENVOY_URL` at `loadgen roster-front` (The roster front, below): a line that names a variable `stack.sh` sets too wins, as `env` takes the later of two. A line that is not `NAME=value`, and a file that cannot be read, are refused naming the file. It is a file rather than a variable so a key never reaches another process's argv or environment listing. |

## Steps (`run-step.sh`)

| Flag | Default | Meaning |
| --- | --- | --- |
| `--group-warmup` | `0s` | Only with a `--route-mix` whose rows run in groups (Route mix, below): each group's warm-up, at most `--warmup`. The groups run one after another, each for its warm-up and then its judged minutes, group 1's warm-up the last of `--warmup`; the window runs from group 1's judged start to the last group's judged end, so each group's judged minutes are `--duration` less the later groups' warm-ups, over the groups. A row of a group runs in its group's span alone, a row with no group throughout, and no request of a warm-up is counted. |
| `--before-window` | none | An executable script, run with the step's directory once the reset has started Dispatch, before `--probe`'s probe, so that it reads the database as the reset left it, and before `loadgen run` (and before `LOADTEST_STATS_SNAPSHOT`'s first snapshot). Where it exits non-zero, Dispatch and the listener's latency proxy stop and the step is refused before its window. `polls-check.sh` is the polls steps' (The polls run, below). |
| `--probe` | off (no value) | Between the reset and `loadgen run`, `loadgen probe` tries once, on the clone the step measures, each write of the step's `--event-mix` and a read with each identity, and refuses the step before its window when one fails (The probe, below). Not a replay flag. |

`run-step.sh` does these steps in order:

   the checkout's current code.
2. `stack.sh start`, then `stack.sh seed`. Each one does nothing when its work is already done. So
   `run-step.sh` is the one command from a fresh checkout. On the first run, the seed alone takes
   37 to 50 minutes.
3. The migration check (Before and after across commits, below).
4. `stack.sh reset`, with Dispatch's log in the step directory (The reset, below).
5. With `--probe`, `loadgen probe -event-mix <the step's --event-mix>` (The probe, below). A
   probe that fails refuses the step: Dispatch stops, and the step's not-run record holds the
   probe's lines.
6. `loadgen run`. It writes the step's files.
7. It stops Dispatch, and the listener's latency proxy of `--envoy-rtt`. It also stops them when
   the step fails. Postgres, the proxy, NATS and the listener keep running. `stack.sh stop` stops
   them.
8. It copies the listener and NATS logs, and the log of the listener's latency proxy under

Whatever refuses the step writes it: a flag, the lock another run holds (the reason names that run), a step directory that already holds a step, the CPU checks, the build, the migration check, the quiet-box gate, the reset, the probe under `--probe`, the `GOMAXPROCS` refusal, `loadgen run` ending before the window, or a signal.

## The stack and the seed

| Command | What it does |
| --- | --- |
| `stack.sh setup` | Builds `envoy-dispatch` (from `LOADTEST_DISPATCH_SRC`, or `LOADTEST_DISPATCH_COMMIT`'s commit), `envoy-listener`, `dev-oidc-issuer`, `fixturebuckets` and `loadgen` into `$LOADTEST_ROOT/bin`. Writes `bin/envoy-dispatch.json`, the build's record, whose `dispatch_src` names the `packages/envoy` tree the build was made from and whose `migrate_step` says whether the built tree supports `migrate`. Builds `nats-server` there too, on every run, from the module `packages/envoy/go.mod` pins for it. Checks the selected native PostgreSQL 18 installation and its extensions without changing them. Runs `initdb` under the root for a new data directory. Writes `stack.json`, including `pg_bindir` and `postgres_version`. Later builds are incremental and compatible existing data is kept. |
| `stack.sh seed [--force] [--min-events N] [--polls] [--corpus dispatch-seed\|issue-lists]` | Makes the seed template `dispatch_seed` (The seed, below). It does nothing when `dispatch_seed` and `seed.meta.json` exist. `--force` drops the old seed and seeds again. `--min-events N` extends the event log to N rows (The seed, below); on an existing seed with fewer rows, it extends that seed in place, in seconds, without seeding again. `--polls` runs `loadgen seed-polls` after `seed-refs`, links the recorded reply chains' `reply_to` in one statement before `seed-finish`, writes `polls-seed.json` and marks `seed.meta.json` with `polls`; over a kept seed without that mark it is refused, naming `--force --polls` (The polls run, above). `--corpus dispatch-seed` seeds the ten-times corpus beneath the stack's own seed, and the list seed with the people's tokens (The ten-times corpus and the list seed, below); `--corpus issue-lists` seeds the issue list's corpus beneath the stack's own seed, and the people's tokens (The issue list's corpus, below); an existing seed of no corpus, or of another, is refused naming both until `--force`, while a call with no `--corpus` (`run-step.sh`'s) takes whichever seed the template holds. |

- **Postgres** 18 from the selected native installation, with `vector`, contrib `btree_gin` and `pg_textsearch` 1.5.1, its cluster in the libc locale `LOADTEST_PG_LOCALE` (`C` by default) with encoding UTF8.
  `initdb` adds the root report's settings: `max_connections 800`, `shared_buffers 1GB`, `fsync on`,
  `full_page_writes on`, `synchronous_commit on`, `log_min_duration_statement 50ms` and `log_lock_waits on`.
  It also adds `track_commit_timestamp = on`, for the delivery latency from commit, `track_wal_io_timing = on`, for the WAL fsync time in `pg_stat_io`, and
  `unix_socket_directories = ''`, for TCP only. Its logs are in `$LOADTEST_ROOT/pg/log`.

`seed.meta.json` records `corpus`: `dispatch-seed` or `issue-lists`, or `null` for a seed of no corpus.

### The ten-times corpus and the list seed (`--corpus dispatch-seed`)

[INFRA-7293](dispatch://INFRA-7293)'s read limits are measured at ten times production's rows,
with the lists at the sizes its page tests bound, so `stack.sh seed --corpus dispatch-seed`
writes, on the database the seed builds, in this order (`common.sh` `seed_writes`):

1. Dispatch starts on the new database, which the build migrates: `envoy-dispatch migrate` before
   it starts, on a build with the migrate step, or its own boot on an older build; then it stops.
2. `cmd/dispatch-seed --scale 1 --no-migrate`, run with `go run` from the tree the Dispatch build was
   made from (`bin/envoy-dispatch.json`'s `dispatch_src`: the checkout, or the export of
   `LOADTEST_DISPATCH_COMMIT`, run as it was built, with `GOWORK=off GOTOOLCHAIN=local`), with no
   server on the database, since a server's loops would write beside the data set it builds
   (`cmd/dispatch-seed`'s `Seed`): ten times production's row counts (10 projects `SEED1` to `SEED10`,
   20,000 issues, 370,000 comments, 1,250,000 events, 80,000 asks, 2,000 sessions;
   `cmd/dispatch/README.md`, "A large test database", which gives about 80 minutes and 14 GB). So
   the template holds exactly the selected build's migrations, at the base commit and at the head
   alike, and the seed command is that commit's own. Its output goes to
   `$LOADTEST_ROOT/logs/dispatch-seed-corpus.log` and to stderr, so a Job's log keeps it too.
3. Dispatch starts again; `loadgen seed` and `loadgen seed-refs`, as above, in their own projects `LGA` to `LGD`, so
   `seed.json` is theirs and every write kind of the default mix has its targets.
4. `loadgen seed-lists` (log `$LOADTEST_ROOT/logs/seed-lists.log`): the list seed
   (`internal/dispatch/store/storetest/listseed`, the one body the page tests seed) by SQL, over a
   direct connection, at c-limits' sizes, `listseed.TestSizes`: 22,890 roster sessions
   (`ses-list-NNNNN`) with their events and 2,000 asks; `person-0` with 10,000 issue marks, 1,000 of
   each other kind and 10,000 direct threads to 10 sessions; `person-1` with 10,000 threads to
   10,000 sessions; `person-2` to `person-6` with a little of each; and, in project `LS`, the
   issue `LS-1` with 10,000 comments and 10,000 events and the document `big-document.md` with
   10,000 comments, at the fixed keys and ids the INFRA-7293 mix names (below). The list seed
   writes only its own rows and settles only its own owners' event counters, so the corpus beneath
   it keeps its own. It stores the roster in `route_roster` as Dispatch stores a listener's answer,
   then makes it stale (`expires_at = sent_at`), so each step's Dispatch asks its listener (the
   roster front, below) for its own. Then it mints one personal agent token for each of
   `person-0` to `person-6` through `POST /api/v1/me/agent-tokens`, sent as that person in the
   identity header, so each token is a row of the template and of every clone, and keeps their
   plaintexts in `$LOADTEST_ROOT/tokens.json`, mode 600, which a route of the `token` identity reads
   (Route mix, below). `-tokens-out` writes them elsewhere.
5. `loadgen seed-finish`, the seed's last write, as above: the outbox, the block index, the
   reference keys, `vacuum analyze` and the commit recorder `public.loadtest_event_commits`.
6. Dispatch stops, `seed.meta.json` records `corpus: "dispatch-seed"`, and the database becomes
   the template.

`stack.sh seed` asks the loadgen at `$BIN` for `seed-lists -h` and the build record for its
tree before it drops anything, so a loadgen or a build that cannot finish the corpus seed is
refused with the old seed in place. Each step's reset clones the template, so `reset`,
`run-step.sh` and `loadgen run` work on it unchanged. Its database is about 15 GB, held twice
while a step runs (the template and the step's clone), so `LOADTEST_ROOT` needs about 40 GB.

### The issue list's corpus (`--corpus issue-lists`)

[INFRA-7548](dispatch://INFRA-7548)'s issue list is measured over production's projects, issue
trees and priorities at their sizes of 2026-12-03, so `stack.sh seed --corpus issue-lists`
writes, on the database the seed builds, in this order (`common.sh` `seed_writes`):

1. Dispatch starts on the new database, which the build migrates: `envoy-dispatch migrate` before
   it starts, on a build with the migrate step, or its own boot on an older build.
2. `loadgen seed-issue-lists` (log `$LOADTEST_ROOT/logs/seed-issue-lists.log`), while that
   Dispatch serves the database: the issue list's corpus
   (`internal/dispatch/store/storetest/issuelistseed`, the one body the issue list's tests seed,
   at its `Production` profile) by SQL, over a direct connection, in one transaction. It is
   17,502 issues in 25 projects, `P01` to `P25`, from 7,558 issues down to none, 5,012 of them open
   in production's shares of the open statuses and the rest done; subtrees of 869 and 525 issues
   and a tree 6 levels deep; twelve priorities, the largest list of 3,865 issues, and 11,106
   issues that advance one; and each issue's fields and events in production's shares. It writes
   its rows by `COPY` and set-based SQL, through none of Dispatch's writers, and writes no column
   that a trigger or a boot fill keeps, so each such value is the one the build's own trigger
   keeps. It keeps the corpus in `$LOADTEST_ROOT/issue-list-corpus.json` (`-corpus-out` writes it
   elsewhere), whose keys the `{il_*}` placeholders read (Route mix, below), and prints the counts
   it reads back by SQL: each project's issues and open issues, the events, the issues below the
   largest subtree's root, the deepest level, and each priority's list.
   With `LOADTEST_ISSUE_LIST_PROFILE` set, `stack.sh` runs it with `-profile` at that value:
   `tenfold` is `issuelistseed.Tenfold`, production's shape at ten times the data,
   163,710 issues with `P01` at 75,580, subtrees of 8,690 and 5,250 issues,
   and the priorities' lists scaled by 163,710 over 17,502,
   which the issue list's Job's `v2-explain` mode seeds (The issue list's checks in a Job, below).
   `Tenfold` also holds the Board's open asks and read marks (`issuelistseed.WriteBoard`):
   an open ask on each issue whose number is 7 in 85, about 1,926,
   and for each of `person-0` to `person-11` a read mark on each issue whose number is 3 in 20,
   at the issue's `last_seq` for half of them and one below it for the rest,
   so `open_asks=true` and `unread=true` read real rows; `Production` holds neither.
   At `tenfold` it then writes the restricted reader (`writeRestrictedReader`), `person-10`, whom
   c-v2-tenfold's mix reads its three-reader forms as a third time:
   a people row of a restricted member, and that person on the access list of one small project,
   the last of the corpus's projects that holds an issue (it lists them largest first).
   Dispatch admits a restricted member to a project only by its owner or its access list
   (`store.PersonSeesProjectSQL`), so the reader sees that project alone.
   In the same transaction it reads what the reader sees as Dispatch resolves a request in its
   identity header (`access.VisibleProjectsSQL`, which `access.Resolve` runs), refuses the seed
   unless that is the one project, and prints the project and its issues.
   Then it makes one project private (`writePrivateProject`): of the projects but `P01` and the
   restricted reader's, the one of fewest issues under one of whose issues an issue of `P01` hangs
   that, through that issue or one above it, both advances the largest priority and, with no
   priority of its own, resolves priority 0, so a reader who may not read the project reads that
   issue with neither (in the grouped layout an issue of `P01` hangs under another project's only
   where the swap of a group's halves moved one of the two, which never reaches the projects at the
   end of every group's list).
   `person-7` alone stands on its list, and `person-0` stays its owner, as of every project of the
   corpus, since the stack's writes go through `person-0`'s identity header.
   A personal token that lists no project, as every token the harness mints, sees the public
   projects alone (`access.VisibleProjectsSQL`), so each of the people's tokens sees every project
   but that one, while `person-0` and `person-7` in the identity header see every project.
   In the same transaction it reads what each of those readers sees, refuses the seed unless each
   sees that, naming what it sees, then keeps the project's key in the corpus as `private_project`
   and prints the project and its issues.
   `TestTheRestrictedReaderSeesItsOneProjectAlone` and
   `TestThePrivateProjectHidesItselfFromTheTokensAlone` hold the two writes and their refusals.
3. `loadgen seed` and `loadgen seed-refs`, as above, in their own projects `LGA` to `LGD`.
4. `loadgen seed-tokens` (log `$LOADTEST_ROOT/logs/seed-tokens.log`): the token half of
   `seed-lists` alone, one personal agent token for each of `person-0` to `person-6`, minted
   through `POST /api/v1/me/agent-tokens` as that person and kept in `$LOADTEST_ROOT/tokens.json`,
   mode 600 (`-tokens-out` writes them elsewhere), which a route of the `token` identity and
   `run-step.sh --probe` read. It writes no list seed.
5. `loadgen seed-finish`, the seed's last write, as above.
6. Dispatch stops, `seed.meta.json` records `corpus: "issue-lists"`, and the database becomes the
   template.

`stack.sh seed` asks the loadgen at `$BIN` for `seed-issue-lists -h` and `seed-tokens -h` before
it drops anything, so a loadgen that cannot finish the corpus seed is refused with the old seed in
place, and a seed drops the old `issue-list-corpus.json` with the old template. The corpus is
written under the selected Dispatch build (`LOADTEST_DISPATCH_COMMIT`), at the base commit and at
the head alike, so the template holds exactly that build's migrations.
`seed.meta.json` records the corpus and not its profile,
so a template of one profile is taken as it stands by a seed that asks for the other:
reseed with `stack.sh seed --force --corpus issue-lists` when `LOADTEST_ISSUE_LIST_PROFILE` changes.
`issue-list-corpus.json` names the profile it holds (`profile`).

## Conditional reads (`GET-IF`)

A route-mix line whose method is `GET-IF` is a conditional read (Route mix, below).
Its name is `<caller> GET-IF <path template>`, so it stays apart from the plain `GET` route of the same template in `summary.json` and `TABLES.md`, and a route-mix file may hold both.
For each reader (a person header, a person's own agent token, or the shared agent bearer) and rendered URL, a GET-IF route sends the ETag of its previous answer as `If-None-Match`, with `User-Agent: dispatch-loadgen-conditional`.
With no ETag to send, as on the first read of a reader and URL, it sends no `If-None-Match` and `User-Agent: dispatch-loadgen-conditional-unvalidated`, which `route-cost` counts apart.
A 2xx replaces the retained ETag with its own, or drops it when it carries none; a 304 keeps the ETag it confirmed, or takes the one it names; a transport error or any other status changes nothing.
A GET-IF route's 304 is an answer, not a failure: `summary.json` counts it under the route's `tolerated`.
A plain `GET` route never sends `If-None-Match`.
`GET-IF` refuses explicit issue-list forms and dynamic paging placeholders (`{il_changed_after}`, `{il_page_offset}`, `{il_page_cursor}`).
A 304 has no page body to advance those cursors.
Use separate ordinary `GET` rows for forms, encoding, trees, cycles and dynamic paging.

`routes-conditional.txt` is the default mix plus two lines, `2 browser person GET-IF /api/v1/issues/{key}/events?after=0&limit=200` and `3 pod agent GET-IF /api/v1/issues/{key}/comments`.
Pass it with `--route-mix` to every step of both sides of a comparison.

So that the window's GET-IF reads carry validators, `loadgen run` primes them before the step's sessions register and before the load's clock starts, so nothing of the priming is measured.
It simulates the step's grouped request picker and identity draws on separate route, cycle, pager and cursor state, then reads each selected conditional key twice through its route, at most eight reads at once: first with no ETag, then with the ETag the first read retained.
No read is tried a third time.
`conditional-prime.json` records each pass's start, end, statuses, transport errors and validated reads, each key's two statuses, and how many keys hold no ETag for the load.
Its reader labels name a person, `agent`, or `token:<login>`, never a token value.
A key whose priming failed holds no ETag, and its first read after priming goes out unvalidated: in the window it counts in `unvalidated.in_window`, not in the warm row.
Priming changes neither the route mix nor the seed, the rates or the arrival schedule, and both sides of a comparison run the same priming.
A step whose route mix has no GET-IF route, and a replay step, prime nothing.

For a before/after comparison, use the same driver, route mix and seed against both Dispatch checkouts, repeat five matched pairs, and report each pair's counts and p95 plus each side's median p95.
Keep the commits and each step's set-aside status beside those measurements.

## Route-mix lines

The request generator sends GET requests at `--requests` per second, picked from a route-mix file.
One route per line. Blank lines and lines that start with `#` are skipped.

```text
<weight> <caller> <identity: person|person:<login>|agent|token> GET <path template> [identity|gzip [trees] [cycle-priority|cycle-advances]] [group=<n>]
<weight> <caller> <identity: person|person:<login>|agent|token> GET-IF <path template without dynamic paging placeholders> [group=<n>]
22 browser person GET /api/v1/issues/{key}
0.5 v1-advances person GET /api/v1/issues?advances={il_largest_priority} gzip trees
```

- The weights are relative and must be more than 0.
- `person` sends `X-Dispatch-User: person-<0..6>`, and `person:<login>` sends that one person on
  every request, a login of the stack's people (`person-<n>`). `agent` sends the stack's bearer
  token. `token` sends `Authorization: Bearer` one of `person-0` to `person-6`'s own agent tokens,
  the credential the command lines read with, and no identity header: `loadgen run` reads them
  from `$LOADTEST_ROOT/tokens.json` (`-tokens` names another file), which `loadgen seed-tokens`
  writes, alone or under `loadgen seed-lists`, and refuses, before any connection, a mix with a
  `token` route when the file is missing or lacks one of the seven. The person a `person` or
  `token` route reads as is drawn afresh for each request; a mix with no `token` route and no
  `person:<login>` route draws the schedule it drew before those identities existed.
- A line that names an encoding after its template is one form of the issue list's load
  (`issuelist.go`; The INFRA-7548 mix, below). `identity` sends no `Accept-Encoding`, as the
  scripts' urllib and curl send none, and `gzip` sends `Accept-Encoding: gzip`, as the web app
  does; `trees` after the encoding sends `Dispatch-Trees: 1`, the web app's ask for display trees.
  Each request of a form carries the User-Agent `loadgen-issue-list/<caller>`, by which the
  access-log report joins Dispatch's lines to the forms (The access-log report, below), and rides
  a client of its own that adds no `Accept-Encoding`, decodes nothing and times out at 140 s,
  above the 130 s bound of Dispatch's streamed listing, so a stream that reaches its bound is
  ended and logged by Dispatch, never by the client. Its body is read to its last byte and dropped
  as it arrives, but for a `changed_after` line's page, which the line's cursor reads, and a
  paging line's page, which its pager reads; a body that ends before its last byte counts in the
  route's `early_ends` in `summary.json`, apart from `transport_errors`, and as a failure.
- `cycle-priority` or `cycle-advances` after the encoding selects the next filter value
  within that form's scheduled rate, with a separate pager for each value (The INFRA-7548 mix, below).
  Cycled requests append `/<value>/<offset>/<last-observed-total>/<limit>` to the User-Agent.
  The value is a label, never a priority id; `-1` means no total has been observed yet.
  `loadgen issue-list-forms` lists scheduled forms with their nested value paths;
  `-concrete-values` lists those paths separately, with no additional scheduled rate.
- `group=<n>` as a line's last word puts the line in group n, a whole number from 1 written with
  no sign or leading zero; a mix's groups are numbered from 1 with none skipped, and a line with
  no marker runs throughout. Under `--group-warmup` the groups run one after another, each for its
  warm-up and its judged minutes: the generator sends at `--requests` times the share of the mix's
  weight that runs at that moment, the lines with no group and the running group's, so each line
  keeps its own rate, and draws among those lines alone. A request in a warm-up is sent and not
  counted, and a group's value cycles restart at its judged start, as the other lines' do at the
  window's start. `loadgen issue-list-forms` gives each line's `group`. A marker of no number, of 0,
  with a sign or a leading zero, or anywhere but the line's last word is refused by its line.
- `GET-IF` sends its reader's retained ETag as `If-None-Match` (Conditional reads, above).
- A route's name in `summary.json` and `TABLES.md` is `<caller> <method> <path template>`.
- Placeholders:
  - `{key}`: the key of a random issue among the issues in use.
  - `{project}`: a random seeded project key.
  - `{artifact_id}`: the spec artifact id of that issue. Under a loop seed it is one of the
    proposal's part documents instead, drawn exactly as `{part_artifact_id}` is, so a route that
    uses it lands only on a proposal that holds a part document.
  - `{key_ref}`: `dispatch://<key>`, URL-escaped for a query string.
  - `{event_head}`: the event log's newest id when the run began, which `loadgen run` reads from
    Postgres once, before the warm-up, and only for a mix that uses it: a recent id, from which a
    tail of the log pages (`GET /api/v1/events/log?after={event_head}&limit=1000`).
  - Six more resolve against the proposal the request landed on, and only the loop's own seed
    fills them (The spec loop's route mix, below): `{part_artifact_id}` and `{part_slug}`, the
    artifact id and the slug of one of the proposal's part documents;
    `{review_page_artifact_id}` and `{review_index_artifact_id}`, one of its review pages and its
    review index; `{search_term}`, a proposal name, which is the target of a requirement query;
    and `{status_term}`, one of the six words a thread's status ends under (`live`, `met`,
    `rejected`, `parked`, `withdrawn`, `other`).
  - Twenty-three more are the issue list's (`{il_*}`). Twenty-one are its corpus, which `loadgen run` reads from
    `$LOADTEST_ROOT/issue-list-corpus.json` (`-issue-list-corpus` names another file), which
    `loadgen seed-issue-lists` writes, and only for a mix that uses one: `{il_big_project}`, the
    largest project (7,558 issues); `{il_project_2243}`, `{il_project_108}`,
    `{il_project_12_to_49}` and `{il_one_issue_project}`, the projects of 2,243, 108, 12 to 49
    issues and one issue; `{il_subtree_869}`, the root of the 869-issue subtree, and
    `{il_subtree_869_project}`, its project; `{il_restricted_project}`, the one project the
    restricted reader sees, the last of the corpus's projects that holds an issue (The issue list's
    corpus, above);
    `{il_largest_subtree}`, the root of the largest subtree (869 issues, 8,690 in `Tenfold`),
    and `{il_largest_subtree_project}`, its project; `{il_parent_20}`, an issue with 20 children;
    `{il_leaf}`, an issue with none; `{il_largest_priority}`, the priority of the largest list,
    and `{il_open_priority}`, the one whose open list holds 100 to 600 issues; `{il_keys_100}`,
    the corpus's 100 keys as 100 `key=` pairs; `{il_after_every_update}`, a moment after every
    issue's update;
    `{il_updated_from}` and `{il_updated_to}`, the window of the newest tenth of the issues' updates,
    and `{il_closed_from}` and `{il_closed_to}`, that of the newest tenth of their closes,
    each moment in RFC 3339; and `{il_changed_after}`, the line's own cursor. Each value is
    URL-escaped for a query. The other two are a paging line's own next page: `{il_page_offset}`,
    its `offset=`, and `{il_page_cursor}`, its `changed_after=`. Before any connection, `loadgen
    run` refuses a placeholder the corpus holds no value of, naming it, its route and the file; a
    line that uses more than one of `{il_changed_after}`, `{il_page_offset}` and `{il_page_cursor}`;
    a paging placeholder on a line that names no encoding, whose answers no pager would read; and
    a `pinned=true` line that reads as anyone but the person who pins the corpus's issues (its
    `pinned_by`), whom it names.
  - `{il_changed_after}` pages as a caller that follows the issues' changes does: each line's
    first request sends the corpus's cursor (its `changed_after`, the event at 90% of the
    corpus's event log), and each later one the `changed_through` of the newest answer of its own
    line, in the line's next slot of the open loop and never sooner. After a refusal, a 4xx other
    than 408 and 429 (as a base build answers the filter, `400 QUERY_KEY_UNKNOWN`), the line sends
    the corpus's cursor again; after any other failure, the same cursor. The route's `cursor` in
    `summary.json` counts the `pages` it read on from, the `refusals` and the `faults`.
  - `{il_page_offset}` and `{il_page_cursor}` page through the form's whole answer, as the
    deployed readers page the `/api/v2` issue list, a page a request in the line's own slots, and
    then from its first page again (`issuelist.go`, `formPager`).
    `{il_page_offset}` reads offset 0, then each answer's `offset` plus its items,
    until a page holds fewer items than its `limit` or the next offset reaches its `total`.
    `{il_page_cursor}` reads the corpus's cursor, then each answer's `changed_through`,
    until a page says `changed_complete: true`.
    After a refusal, a 4xx other than 408 and 429, the line reads its first page again;
    after any other failure, the same page.
    An answer moves the pager only from the page its own request read,
    so an answer of a page the pager has moved on from moves it nowhere.
    The route's `cursor` in `summary.json` counts the `pages` it read on from,
    its `last_pages`, after each of which it started again, the `refusals` and the `faults`.

`loadgen run` refuses the file, with its line number, before any request when a line has:

- a field count other than 5 to 8 besides a final group marker,
- a weight that is not a positive number,
- an identity other than `person`, `person:<login>`, `agent` or `token`, or a login that is not
  `person-<n>`,
- a method other than `GET` or `GET-IF` (writes belong to the event generator),
- `GET-IF` with an explicit issue-list form or a dynamic paging placeholder,
- a path template that does not start with `/`, or has a `{` or `}` without its pair,
- an unknown placeholder,
- an encoding other than `identity` or `gzip`, `trees` with no encoding before it, or a word after
  the encoding other than `trees`,
- the same route as an earlier line.

It also refuses a file with no routes.

The default file, `routes-2026-10-26-1719Z.txt`, is built into the binary. It has 18 routes. Its
source is the request-source capture of 2026-10-26 17:19Z: 60 s of Dispatch's requests,
attributed to their callers. The capture gives the caller
groups: 39% one dashboard tab, 34% `dispatch read` calls, 17% Legion pods, 10% unattributed. The
split inside each group is INFERENCE from the capture's prose. These are the 18 routes of the root
report.

A request that the generator cannot start because 25,000 requests are in flight is dropped and
counted. 25,000 is more than 600 req/s × the 30 s client timeout.

### The INFRA-7293 mix

`routes-INFRA-7293.txt` drives every route of [INFRA-7293](dispatch://INFRA-7293)'s read limits
(R3), each line's weight its rate a second, so a step run with `--requests 297.4`, the sum of the
weights, drives each route at the larger of ten times its mean over production's baseline day and
1 a second (decision D3). A route's lines add up to its rate; `TestTheListsMixNamesEveryRouteOfThisIssueAtItsRate`
holds the file to the plan's table, the identities it names and the list seed's keys.

| Route | Rate a second | Lines |
| --- | ---: | --- |
| `GET /api/v1/issues/{key}/comments` | 184.0 | unpaged, `artifact={artifact_id}` (the issue's spec) and `order=activity&limit=20`, 61 each on `{key}`; the big issue `LS-1` at 1 a second over the same three |
| `GET /api/v1/issues/{key}/events` | 44.5 | `after=0&limit=200` and `order=desc&limit=1`, 21.75 each on `{key}` and 0.5 each on `LS-1` |
| `GET /api/v1/whoami` | 33.3 | the shared token and a personal token, half each |
| `GET /api/v1/agents` | 12.6 | a person: the roster of 22,890 sessions the front answers |
| `GET /auth/whoami` | 10.4 | a person |
| `GET /api/v1/events/log` | 2.0 | `after={event_head}&limit=1000` |
| `GET /api/v1/me/agents/state`, `GET /api/v1/me/state` | 1.6, 1.0 | a person, `person-0` to `person-6` |
| `GET /api/v1/artifacts/{id}/comments` | 1.0 | the big document and the list seed's small one, half each |
| `GET /api/v2/agents` | 1.0 | `limit=200` at `offset` 0, 11400 and 22800 |
| `GET /api/v2/me/marks` | 1.0 | no kind, `kind=agent` and `kind=issue` |
| `GET /api/v2/issues/{key}/comments` | 1.0 | `LS-1` at `offset=0` and `offset=9950` |
| `GET /api/v2/artifacts/{id}/comments`, `GET /api/v2/issues/{key}/events`, `GET /api/v2/events` | 1.0 each | the big document; `LS-1`; `limit=200` |
| `GET /api/v2/me` | 1.0 | a person, the shared token and a personal token, a third each |

The table of the plan names each route's shapes and not their shares, so the split is this
file's: even over the shapes of `{key}`, and the big issue and the big document at 1 a second of
their route, the floor D3 gives a read of its own. The comment filter is the spec's id
(`{artifact_id}`), since the list filters on the anchor's artifact id, and a document's comment
list reads unlinked documents, since `GET /api/v1/artifacts/{id}/comments` refuses one linked to
an issue, which every spec of the stack's own seed is. The big issue, its anchor document and the
two documents are named by the ids the list seed gives them (`listseed.BigIssue`,
`listseed.ID("anchor-document", 1)`, `listseed.ID("document", 1)` and `("document", 2)`).

### The INFRA-7548 mix

`routes-INFRA-7548.txt` drives each form of [INFRA-7548](dispatch://INFRA-7548)'s issue list, one
line a form and each line's weight its rate a second, so a step run with `--requests 10.98`, the
sum of the weights, drives each form at its rate over the issue list's corpus (The issue list's
corpus, above). Each line names its encoding, so each is a form (Route mix, above), and its caller
is the form's name. `TestTheIssueListMixNamesEveryFormAtItsRate` holds the file to the plan's
table of forms and rates, and every other committed mix but `routes-INFRA-7548-v2-tenfold.txt`
(below) to holding no form and no `{il_*}` placeholder.

| Lines | Rate a second | Forms |
| --- | ---: | --- |
| `GET /api/v1/issues`, below 2 KB | 1.47408 | a poll of the big project since a moment after every update, a page of 50; a leaf's children; the one-issue project |
| `GET /api/v1/issues`, 2 KB to 100 KB | 2.24598 | a page of 50 of the big project; a project of 12 to 49 issues; an issue's 20 children; `pinned=true` as `person:person-0` |
| `GET /api/v1/issues`, 100 KB to 1 MB | 1.10556 | a page of 250 of the big project; the 108-issue project; one priority's open list; the big project's `in_progress` issues |
| `GET /api/v1/issues`, 1 MB to 5 MB | 0.05976 | the 2,243-issue project; the big project's open issues |
| `GET /api/v1/issues`, 5 MB or more | 0.09462 | the big project; every open issue |
| `GET /api/v1/issues?advances={id}` | 1.0 | the largest priority's list, whole and open, half each |
| `GET /api/v2/issues`, `GET /api/v2/projects/{key}/issues` | 1.0 each | a page of 200 of the big project; a page of 50 at offset 1,000 |
| `ancestor=` | 1.0 | the 869-issue subtree, half on each `/api/v2` route |
| `changed_after=` | 1.0 | each line's own cursor, half on each `/api/v2` route, one in four with `status=in_progress` |
| `key=` | 1.0 | the corpus's 100 keys, half on each `/api/v2` route |

`GET /api/v1/issues` is ten times its 43,016 requests of the 24 hours from 2026-11-30T04:00Z,
4.98 a second, split over the answer-size classes in production's shares of requests of the 24
hours from 2026-12-02T02:00Z (below 2 KB 29.6%, 2 KB to 100 KB 45.1%, 100 KB to 1 MB 22.2%, 1 MB
to 5 MB 1.2%, 5 MB or more 1.9%), and evenly over each class's forms, each form in the class its
answer falls in on the seeded corpus as the base run `load-base-1` measured it (the gzipped
`?advances={il_open_priority}&open=true`, 87,461 bytes, is a form of 2 KB to 100 KB); the web app's
priority page is 1 a second beside it. The scripts' and curl's forms are read with a person's own token in
`identity`, and the web app's as a signed-in person in `gzip` with `trees`. The pinned listing
reads as `person-0`, who pins the corpus's issues (its `pinned_by`, which `loadgen run` holds the
line to), so its answer is that person's pins and falls in its class. Which class a form's answer
falls in depends on the corpus, and the access-log report refuses a run whose shares of the
classes are off production's (The access-log report, below), after which the forms' weights are
set again.

`routes-INFRA-7548-v2-tenfold.txt` is R7's mix of the `/api/v2` list at ten times the data,
over the corpus `seed-issue-lists -profile tenfold` writes:
each form c-v2-tenfold names, one line a form at 1 a second while it runs, `--requests 102` in all, the lines' rates summed.
`GET /api/v2/issues` and `GET /api/v2/projects/{il_big_project}/issues` are each read with no filter
and with each of `status`, `parent`, `label`, `priority`, `advances` with and without `own`, `open`,
`moved`, `pinned` (as `person:person-0`), `route_status`, the `updated` and `closed` windows,
`ancestor`, `changed_after` and `key`, and `GET /api/v2/issues` with `ref` and `project`
(`project={il_big_project}`, `v2-in-project`) too, which the project's route does not take.
Each form uses `limit=250`, `identity`, and a person's own token.
The seed makes one project private (The issue list's corpus, above), and a personal token that lists no project, as every token the harness mints, sees the public projects alone,
so each of those forms reads as the reader who sees every project but the private one;
the pinned forms read as `person-0`, who owns every project, the private one included, so as a reader who sees every project.
The `changed_after`, `priority`, `advances` and `advances` with `own` forms run twice more, as c-v2-tenfold asks,
each reader's forms named apart, so the report gives each reader's rows apart:
as `person:person-7`, alone on the private project's list, who sees every project
(`v2-listed-priority` and the rest on both routes);
and as the restricted reader, `person:person-10`, who sees one small project alone
(`v2-restricted-priority` and the rest on `GET /api/v2/issues`,
and `v2-project-restricted-priority` and the rest on `GET /api/v2/projects/{il_restricted_project}/issues`, the project the reader sees,
since the project's route answers `404 PROJECT_NOT_FOUND` to a reader who may not see the project).
The `priority` and `advances` forms also run as the walk reader, `person:person-11`,
whom the seed lists on the largest project alone.
`issuelist.go`'s `v2Reader` names each reader in one place.
The Board's filters, `q=Cursor`, which about a fifth of the seed's titles hold, `q` of a key that no other key or title holds (`q=P01-75580`, the largest project's last), a `q` no issue matches (`q=Zqxv`), `roots=true`, `open_asks=true`, `unread=true`, `claim=takeable` and `claim=unclaimed`,
run on both routes as each of the three readers: the token reader and `person:person-7` on the largest project's route,
and `person:person-10` on its own project's route (`v2-q`, `v2-listed-q`, `v2-project-restricted-q` and the rest).
The `claim=takeable` forms' totals are read with the `route_status` forms, between the two reads of the listener's roster.
The plain forms are 1 a second too: ten times their baseline means
(297 and 3 requests in the 24 hours from 2026-11-30T04:00Z) are below 1 a second.
The plain, `ancestor=`, `changed_after=` and `key=` forms, each reader's among them, 12 lines, carry no group marker and run throughout the window;
every other form is in one of three groups of 30 (`group=1` to `group=3`, Route mix, above), each reader's form in the group of the form it repeats:
group 1 the `priority` forms, the Board's `q=Cursor`, `roots` and `open_asks` forms, and `status` and `parent` on both routes;
group 2 the `advances` forms, the Board's `q` of a key, `unread` and `claim=takeable` forms, and `label` and `open` on both routes;
group 3 the `advances` with `own` forms, the Board's `q` of no match and `claim=unclaimed` forms, `moved`, `pinned`, `route_status`, the `updated` and `closed` windows on both routes, `ref` and `project`.
So a chain walk of `priority=` or `advances=` and a text match of `q` run in each group, and 42 forms run at a time.
Each form pages through its own value set's whole answer in order within the window, then starts again:
by offset (`offset={il_page_offset}`), as the deployed readers page it,
and the six `changed_after` forms by `changed_through` (`changed_after={il_page_cursor}`) to `changed_complete` (Route mix, above).
The `priority` forms cycle through their original value set and four added sets: `none`,
every level with `none`, the four levels without `none`, and `3`.
Four of each eight turns go to the original value set; each added set gets one.
The `advances` forms without `own` alternate their original id and `none`.
The `advances` forms with `own` keep their original id and ordered pager.
Each value set has an independent pager.
The added sets use offset strides, including their first and last pages; later passes shift the stride's start.
The report gives each value set's count, p50, p95 and p99, pages read, last-page offset,
and p95 for the first and last quarters of offsets.
Each route and filter, and each form that runs throughout, must meet the read limits over the three groups' judged minutes together and over the window's last 5 minutes,
and each form of a group over its group's judged minutes and their last 5 minutes; no line of a group's warm-up counts.
Each value set must meet them over its form's judged minutes;
its last 5 minutes are a reading, since a value set takes a share of its form's requests and its p95 there rests on its slowest two or three.
The issue list's Job's `v2-explain` mode explains each form at its first page and at its last,
and its `v2-tenfold` mode runs the mix for c-v2-tenfold (The issue list's checks in a Job, below).
`TestTheV2TenfoldMixNamesEveryFormAtOneASecond` holds the file to those forms, their readers and their pagers,
`TestTheV2TenfoldMixRunsTheThroughoutFormsAndThreeGroupsOfTheRest` to its groups,
and both mixes are held to the checks every issue-list mix keeps (`checkIssueListMix`):
each form named once, each placeholder one the corpus fills, and the rates summed to the header's `--requests`.

`routes-INFRA-7548-v2-tenfold.counts.sql` is the count by SQL of the issues each form of the mix keeps
and its reader may read, which each of its pages, and the first page past its end, must answer as its `total`:
one statement for each form, each with the form's own filter written in SQL
as `internal/dispatch/api` defines the `/api/v2` filters
(the priority an issue resolves to, the `advances` relations it states or inherits, and the rest),
over the projects its reader may read: the public projects for a token,
every project for `person-0` and `person-7`, the one project `person-10` owns or is listed on,
and the largest project, the one project `person-11` is listed on;
`priority=` climbs the whole stored chain, whatever its reader may read, so every reader of an issue reads the priority the chain resolves to,
and every other chain a statement reads ends at the first issue its reader may not read,
so `advances=`, `own=true` and `ancestor=` take nothing from above a hidden issue;
a null row for each `changed_after` form, whose `total` is null;
and five checks of the readers: the one private project is the corpus's `private_project`,
each token's person is a full member on no private project's list,
`person-0` and `person-7` see every project, `person-10` is a restricted member who reads one project,
and `person-11` is a restricted member who reads the largest project alone.
`v2-tenfold` runs it with psql, its variables from the corpus as the load client renders its placeholders,
and `route_status=no_holder`'s from the listener's roster: the sessions a route reaches and the roles whose holder it reaches.
`TestTheV2TenfoldCountsHoldOneStatementForEachForm` holds the file to the mix and each statement to its reader,
and `TestTheV2TenfoldCountsCountWhatTheFormsKeep`, which takes a database (`DISPATCH_TEST_DATABASE_URL`),
runs it on Production's corpus beside the walk reader, the restricted reader and the private project as the seed writes them,
with each check's control (`person-1` on the private project's list, `person-7` off it, a second private project,
`person-10` on a second list, `person-11` on the private project's list) making that check 1;
checks thirteen forms' counts against counts made another way:
the plain list's and the project's, and so the every priority level forms' of the token reader on both routes and of `person-7` on the list,
`status=`'s from the event log, `ancestor=`'s on both routes by a walk up each issue's chain,
and `open=`, `person-7`'s `advances=`, `pinned=` and `key=` against the corpus's own counts;
that the walk reader's `priority=none` counts the same on both routes,
and that on each route its four levels and its `priority=none` add up to the largest project's issues;
`route_status=no_holder`'s over three rosters: none, the corpus's role held, and that role held with every session it routes to reached;
that the token reader's `advances=` counts fewer issues on both routes than the same filter with whole chains, the cut,
and that its `priority=` counts the same as the same filter with whole chains, its statement with the readable filter put back in its climb counting fewer;
and the first page of every form but the `changed_after` and `route_status` forms against the total of a Dispatch built from the tree,
each read as its own reader. The Job's run proves the rest against the server's totals.

## The server's time per route (`server-latency`)

```bash
"$LOADTEST_ROOT/bin/loadgen" server-latency --log <step>/dispatch.log --from <meta.json window_start> \
  [--to <RFC 3339>] [--routes <file>] [--scheduled <step>/summary.json]
```

It reads Dispatch's request lines, the one line each served request writes
(`msg="dispatch: request"`, `internal/dispatch/accesslog`), whose time is in `[--from, --to]`
(`--to` defaults to the log's end), and reduces them by method and route pattern to a table:
the count, p50, p95 and p99 of `elapsed_ms` by nearest rank, the max, the count of 1 s or more,
the 5xx count (a status of 500 to 599, or a line with `aborted=true`, an answer that ended before
its last byte whatever status it had sent), the 503 count, and the mean of `db_ms`. Each route is
judged: p95 at most 300 ms, p99 at most 1,000 ms, and 1,000 × 5xx at most the count.

- `--routes` lists the routes the run must cover, one `<METHOD> <route pattern>` a line, as the
  request line names them (blank lines and `#` lines skipped). A listed route with no line fails
  the run, and a route it does not list is reported as `not listed` and not judged.
- A request line that does not parse is counted and named by its line number, and fails the run;
  so does one whose `aborted` is not a boolean.
  A line that is no request line is skipped and counted.
- `--scheduled` reads the step's `summary.json` and needs `--routes`. Each mix line of
  `requests.routes`, keyed `<caller> GET <template>`, is credited to the one listed route whose
  pattern its template's path (before its `?`) matches segment by segment, a `{...}` segment of
  either matching any one segment, so the answers poll's empty and full window lines sum into its
  one route. A mix line that matches no listed route, or several, fails the run, naming it, and is
  credited to none. Beside each listed route the table gives the generator's `scheduled`,
  `dropped`, `sent` and `answered` counts and the server's `200s` and `304s`, and the route fails
  where nothing was scheduled for it (no mix line is credited to it, or those credited scheduled no
  arrival), where its 200s are more than 5% below its schedule, where it answered any 304 (the mix
  sends no `If-None-Match`, so a 304 read no row), or where a sent request has no request line. A
  step that `summary.json` sets aside takes no verdict: each route's verdict is the set-aside
  reason.
- It exits 1 when the run fails or takes no verdict, after it prints the report.

## Percentiles

Every percentile of a step's `summary.json` and `TABLES.md` is the lower nearest rank: the value at
index ⌊p/100 × (n − 1)⌋ of the sorted values (`sample.go`). `loadgen accesslog`'s report, the issue
list's report among it, and `loadgen server-latency`'s take the nearest rank instead: the value at
rank ⌈p/100 × n⌉ of the sorted values, counted from one (`util.go`, `nearestRank`).

## Requests by route

There is one row per route and one column per step.

| Column | Unit | What it shows | Source |
| --- | --- | --- | --- |
| `route` | name | The route name, `<caller> <method> <path template>`; under `-source replay`, `<method> <pattern> [<kind>]`. | the keys of `requests.routes` |
| `<step name>` | ms, then count | Request latency p50 / p99 of the route in that step, then (failures / count). A failure is a status outside 2xx, a transport error, or an issue-list form's body that ended before its last byte (`early_ends`, Route mix, above), an answer the action expected (`tolerated`) apart. The count is the sent requests of the route. When some failures carried a refusal code, the codes and their counts follow, as `(10/100; OVERLOADED 8, REQUEST_TIMEOUT 2)`. `-` when the step sent no request on the route. | `requests.routes.<route>.latency_ms`, `.failures`, `.count`, `.refusals` |

## The probe

`run-step.sh --probe` runs `loadgen probe` after the step's reset and before its `loadgen run`, on
the clone the step is about to measure, so a run that could not drive and time its workload ends
before it measures rather than after a window of refusals:

```bash
packages/envoy/loadtest/stack.sh loadgen probe [-event-mix <preset or kind=w,...>] [-seed <seed.json>] [-tokens <tokens.json>]
```

- One write of each kind the event mix weighs (default `production-2026-10-26`: `comment`,
  `anchored`, `reply`, `edit`, `upload`), each with a marker of the probe's own nonce, on the
  first issue of `seed.json`, as a session, through the step's own writer (`events.go`). A write
  answered other than 2xx fails the probe, and so does a write answered 2xx whose marker has no row
  of its kind's primary event in `public.loadtest_event_commits` (Delivery latency, above): the
  step's delivery join could not time it.
- After the edit and the upload, the spec is put back to the seed's `Revision token r0` with one
  more edit, since the step's writer starts every spec there.
- One `GET /api/v1/whoami` with each identity a route can have: `person-0`'s identity header,
  the stack's shared token, and `person-0`'s own agent token from `tokens.json`. A read answered
  other than 2xx fails the probe.

It prints `probe: PASS: ...`, or `probe: FAIL: <what>` for each failure and exits 1; `run-step.sh`
then stops Dispatch and refuses the step, its not-run record holding the probe's lines (Run one
step, above). The probe needs `tokens.json`, which `stack.sh seed --corpus dispatch-seed` and
`stack.sh seed --corpus issue-lists` mint (`loadgen seed-lists` after its list seed, and
`loadgen seed-tokens` alone).

## The roster front

[INFRA-7293](dispatch://INFRA-7293) measures the agents lists at 22,890 sessions, ten times
production's roster. That many registrations would make as many JetStream consumers on one stack
and measure the listener, so a front between Dispatch and the stack's listener pads the
listener's session list instead, and keeps it the same for the whole run, so two builds read one
roster:

```bash
packages/envoy/loadtest/stack.sh loadgen roster-front -listen 127.0.0.1:<port> \
  -upstream http://127.0.0.1:<the stack's listener port> [-pad 22890]
```

- `GET /v1/sessions` is asked of the listener with the request's own query and headers, its bearer
  among them. Its answer (`listenerwire.SessionInfo` rows) is answered as the listener wrote it,
  then followed by synthetic sessions named as the list seed names its roster's sessions
  (`listseed.SessionID`: `ses-list-00000` onward, the sessions whose events and asks
  `loadgen seed-lists` wrote) until the list holds `-pad`
  sessions; a listener that holds the pad or more gets none. Each synthetic session is a copy of a
  row of `testdata/rosterfront/sessions.json`, in turn, under its own id (its directory, title,
  topics and tmux window renamed with it), its `last_seen` as far behind now as its row was behind
  that file's newest, less a spread of up to 90 s, one heartbeat, so a copy of the unresponsive
  row is unresponsive. The synthetic rows are encoded once, when the front starts.
- With `ids=` that list holds the synthetic sessions asked for alone, and `dir=` and `title=` filter
  them as the listener filters its own.
- `GET /v1/registry/<id>` of a synthetic session answers its row where the listener answers 404.
- An answer of the listener other than 200 (a refill's 503 with its `Retry-After`, a refused
  bearer) passes through as it came; a listener that does not answer is a 502.
- Every other request passes through unchanged, as it streams.

`-sessions FILE`, in place of `-pad`, adds each id of the file that `loadgen roster-sessions` wrote,
live and last seen within a heartbeat, which is how `cluster/cluster.sh replay-mix` runs it.

Dispatch's `ENVOY_URL` names the front through a line of `LOADTEST_DISPATCH_ENV`
(`ENVOY_URL=http://127.0.0.1:<port>`, Environment, above); `loadgen` and the stack's own checks
keep reaching the listener itself. The front runs until SIGTERM or SIGINT. A step's reset
restarts the listener on the same port, so one front serves every step of a root.

`testdata/rosterfront/sessions.json` is the stack's own listener's answer to
`GET /v1/sessions?include=unresponsive`: the listener built from this checkout (`cmd/listener`), on
a NATS server (`internal/testnats/cmd/natsd`), with three sessions registered with the body
`loadgen run` sends (`registrationFieldsOf`, consumer delivery), `ses-lg-0001` also with a host and
a `tmux_place`, and read after `ses-lg-0002` went past the five-minute live window
(`contracts.SessionLiveWindow`) while the other two sent their heartbeat again, so it lists one
unresponsive session.

## The access-log report

`loadgen accesslog` reads Dispatch's own access lines (`msg="dispatch: request"`,
`internal/dispatch/accesslog`), slog text in a step's `dispatch.log`, and a `jsonPayload` or a
`textPayload` in production's log, and reports each route:

```bash
packages/envoy/loadtest/stack.sh loadgen accesslog -log <dispatch.log> [-from <RFC 3339>] [-to <RFC 3339>] \
  [-mix <route-mix file>] [-summary <summary.json>] [-samples <samples.json>] [-issue-list] \
  [-expect-head] [-v2-forms [-visibility <readings.jsonl>] [-group-warmup <duration>]] [-judge]
```

- `-from` and `-to` bound the lines by their `time`, both bounds included: a step's window is its
  `meta.json`'s `window_start` and `window_end`.
- Without `-mix`, one row for each route of the log, by `<method> <route pattern>`. With it, one
  row for each Dispatch route the mix's lines read, in the mix's order: a line is the route whose
  pattern has its path's segments, each literal segment equal and each wildcard standing for the
  line's own value (`/api/v2/issues/LS-1/comments` is `/api/v2/issues/{key}/comments`), the most
  literal pattern winning, as Go's mux takes the most specific. A route of the mix that the log
  never served is a row of its own, served nothing.
- `offered` is what the generator sent on the route in the window, from `-summary`'s
  `requests.routes.<route name>.count`, summed over every mix line the route serves; `-` without a
  summary. `completed` is the route's lines. `p50 ms`, `p95 ms` and `p99 ms` are of each line's
  judged time, by nearest rank: its `first_byte_ms` where it carries one, a stream whose client had
  bytes before it read the list's last row, and its `elapsed_ms` otherwise. `≥ 1 s` counts the
  judged times of 1,000 ms or more, `5xx` the lines of status 500 or more and the lines with
  `aborted=true`, an answer that ended before its last byte whatever status it had sent, `4xx` the
  refusals other than 499, and `499` the requests whose client left.
- `-judge` adds each route's verdict on the read limits of INFRA-7293's c-limits: p95 at most
  300 ms and p99 at most 1,000 ms of the judged time, at most one 5xx in 1,000, and at least 95%
  of the offered count completed. It fails too a route that served nothing, and one that refused
  a request (4xx other than 499): such a route measured a refusal, an overload's 429 or a mix's
  mistake, and not the read. It exits 1 naming how many routes failed, and prints `PASS: every
  one of N routes meets the read limits` otherwise.
- A request line it cannot read (a field every line carries missing, a number that does not
  read, an `aborted` that is not a boolean, as `server-latency` reads it) refuses the log, naming
  the line; other lines of the log are passed over.
- With a `-mix` that names a form of the issue list (a line with an encoding,
  `routes-INFRA-7548.txt`), or with `-issue-list`, as over production's log, which no form names,
  it gives the issue list's report of [INFRA-7548](dispatch://INFRA-7548)
  (`accesslog_issuelist.go`) in place of the routes' rows. A line whose User-Agent is
  `loadgen-issue-list/<form>` for a form of the mix is that form's, and its filters and its list
  of one priority are its template's, at the base, whose lines name neither, and at the head
  alike; any other line's are its own `query_keys` and `advances_form`. A mix line that reads no
  route of the issue list is refused. The report gives, in this order:
  1. the run's lines of `GET /api/v1/issues` in each size class of their answer's `bytes` (below
     2 KB, 2 KB to 100 KB, 100 KB to 1 MB, 1 MB to 5 MB, and 5 MB or more, in bytes of 1,000),
     the run's share of each beside production's share of the route's requests over the 24 hours
     from 2026-12-02T02:00Z (29.6%, 45.1%, 22.2%, 1.2% and 1.9%), and its tolerance, the smaller
     of 1 point and a fifth of production's share. Production's shares were read over every line
     of the route, its `?advances=` lines among them, since its log could not tell them apart
     then. So a line that no form names, as each of production's is, is in its class whatever its
     `advances_form`; and of a run's lines, those of the web app's priority page, the forms whose
     template's advances value is `{il_largest_priority}`, which the mix drives at 1 a second beside
     the classes' forms, are in no class (they count in the list of one priority), so the classes
     hold the forms the mix sets at production's shares of 4.98 a second. A form of one priority
     with another id (`?advances={il_open_priority}&open=true`) is in its class and in the list of
     one priority both;
  2. the issue list's routes and filters: `GET /api/v1/issues`; the list of one priority,
     `GET /api/v1/issues?advances={id}`, whose advances filter names one priority id (a form by
     its template, any other line by `advances_form=one`); `GET /api/v2/issues`;
     `GET /api/v2/projects/{key}/issues`; and each new filter of the `/api/v2` issue list,
     `ancestor=`, `changed_after=` and `key=`, over its lines of both `/api/v2` routes (a form by
     its template, any other line by `query_keys`);
  3. each size class's row, judged on the read limits under `-judge`,
     a class of streamed answers to its first byte;
     its offered count is each form's offered count spread over the classes of that form's
     lines in proportion, since a request's class is known only from its answer;
  4. each form of the mix, by its User-Agent;
  5. the streams' cost: the most streamed answers that held a connection of Dispatch's shared
     pool at one time, beside its 51 connections, each line's hold running from its request's
     start (its `time` less `elapsed_ms`) plus `stream_hold_start_ms`, for `stream_hold_ms`; the
     longest `stream_hold_ms`; and, with `-samples`, the stack's Postgres cores over the window,
     their mean and their highest mean over a whole minute, from the step's `samples.json`.

  The request-line fields these rows read are Dispatch's access-log fields (`internal/dispatch/accesslog/accesslog.go`).
  `query_keys` names the parameters that an issue-list request uses, each once and sorted, and no value.
  A name that the lists do not take is left out, and no other route's line has the field.
  `advances_form` is `one`, `keyword` or `several` on an issue-list line whose `advances` filter names something.
  A streamed answer's line names `stream_fetches`, the blocks it fetched; `stream_hold_start_ms` and `stream_hold_ms`, when it took a pooled connection and how long it held it; and `first_byte_ms`, its first flush that carried a byte, where a fetch after that flush returned a row.
  An early end names `aborted=true` and, on a streamed answer, `stream_end`: `database`, `timeout` or `write`.
  On every route, a final write that fails after a flush also names `aborted=true`, and the judge counts it as a 5xx.

  Each row has a route's figures, and beside them the p50, p95 and p99 of its lines'
  `first_byte_ms`, `elapsed_ms` and `db_ms`, and how many of its lines were judged to their
  first byte and how many to their last.
- Under `-judge`, the issue list's report judges its routes, the list of one priority, the
  filters and the size classes on the read limits,
  each line to its `first_byte_ms` where it carries one,
  so a class of streamed answers is judged to its first byte, as its route is.
  The route's line is mostly small answers,
  so only a class's own line shows that the large answers, the streamed unpaged listing among
  them, meet the limits.
  It reports the forms, which fail only when unmeasured;
  every row with no line fails as unmeasured.
  With `-expect-head` the run is the head's,
  and a form whose answers streamed (`stream_fetches`) fails on any `499`, since no client
  of the run closes a request; without it, the run is the base's, whose `499` answers are counted
  and not judged. A run whose share of a size class is off production's by more than its tolerance
  fails on its shares alone, and its report gives the shares and no latency, since it measured
  another load than production's: the forms' weights are then set again. It exits 1 naming
  `N of M rows of the issue list fail the read limits`, and prints `PASS: every one of N rows of
  the issue list meets the read limits (...)` otherwise. `-samples`, `-expect-head` and `-v2-forms`
  are refused without the issue list's report.
- With `-v2-forms`, for a `-mix` of `/api/v2` forms alone (`routes-INFRA-7548-v2-tenfold.txt`,
  c-v2-tenfold), the report is the `/api/v2` forms': it holds `GET /api/v2/issues`,
  `GET /api/v2/projects/{key}/issues`, the filters `ancestor=`, `changed_after=` and `key=`, and
  each form of the mix, with no size class, no share and no list of one priority, and under
  `-judge` it judges each form on the read limits as it judges a route: p95 at most 300 ms and
  p99 at most 1,000 ms of its judged time, at most one 5xx in 1,000, no 4xx, and at least 95% of
  what it was offered served. Each row is given over the whole window and, beside it on its line,
  over the window's last 5 minutes alone (to `-to`, or to the log's last line), when the window's
  writes have dirtied the pages of `issues`, and is judged over both, but for the served share over
  the last 5 minutes, whose offers `summary.json` does not count; a row with no line in the last 5
  minutes fails there as unmeasured. With `-summary`, each form's row also gives what its answers
  did to its pager over the whole window (`requests.routes.<route name>.cursor`): the pages it read
  on from, the last pages, after each of which it read its answer from its first page again, and
  its faults; under `-judge` a form whose pager reached no last page in the window, `last_pages` 0
  or no cursor at all, fails, judged over the whole window alone, since `summary.json` counts no
  last span, and its faults are counted and not judged, the 5xx limit judging those. With
  `-visibility`, the readings of the all-visible share of `issues` that the Job takes right after
  the start state's updates, at the window's start and at its end (one JSON line each: `reading`,
  `at`, `relpages`, `relallvisible`, `autovacuum_count` and `tries`, the tries its analyze of
  `issues` took), the report also gives each reading's share of the heap pages of `issues` that
  are all-visible and the autovacuum runs on `issues` between them, and under `-judge` it judges
  the visibility recovery of `issues` as a verdict of its own: at least 50% of its heap pages not
  all-visible at the reading after the updates, at least one autovacuum of `issues` from that
  reading to the window's start, and at least 90% of its heap pages all-visible at the window's
  start. Where the first reading is `start state skipped` (the Job's
  `ISSUE_LIST_V2_START_STATE=skip`, which the base side alone may take), the report says the start
  state was skipped and judges no recovery. It refuses readings without one of the moments, with
  another, or with both a reading after the updates and a skipped start state. Under `-judge` it
  refuses too a window-start reading whose analyze took more than one try, since an autovacuum
  held `issues` at each try but the last and the reading waited for it, and that autovacuum may
  have ended in the window and would count as before it; a window-start reading that gives no
  `tries`; and under `-expect-head` a skipped start state, since the head's run judges the
  recovery from its updates. It exits 1 naming each verdict that fails, joined by `; `: `N of M
  rows of the /api/v2 issue list fail the read limits over` the whole window, the window's last 5
  minutes, or each; `N forms of the /api/v2 issue list reached no last page of their answer in the
  window: <forms>`; and `the visibility of issues did not recover before the window: <the
  readings>`. It prints `PASS: every one of N rows of the /api/v2 issue list meets the read limits
  over the whole window, and over the window's last 5 minutes, ..., judged alone (...)` where the
  rows pass, and a `PASS:` or `FAIL:` line of each other verdict it judges. A mix with a line of
  `GET /api/v1/issues`, and no mix, are refused.
  With a `-mix` whose rows run in groups (Route mix, above), `-from` and `-to` are the measured
  window, from group 1's judged start to the last group's judged end, and `-group-warmup` each
  group's warm-up, as `loadgen run -group-warmup` ran them: each group's judged minutes are the
  window less the later groups' warm-ups, over the groups, each after its warm-up, and no line of a
  warm-up counts on any row. Each route and filter, and each form with no group, is judged over the
  groups' judged minutes together and over the window's last 5 minutes, and its pager over those
  minutes; each form of a group over its group's judged minutes and their last 5 minutes, in a
  table of its own, `Group <n>'s forms, <from> to <to>`, beside `Group <n>'s value sets` and its
  coverage, after `The forms that run throughout`. A failed span is named as `the groups' judged
  minutes together`, `group <n>'s judged minutes, <from> to <to>` or `group <n>'s last 5 minutes,
  <from> to <to>`, an unpaged form as reaching no last page `in the time each is judged`, and the
  rows' `PASS:` line reads `over the time each is judged and over that time's last 5 minutes`.
  Without `-from` or `-to` the window takes the log's first or last line, as every report does;
  a window that leaves no judged minutes once the later groups' warm-ups are out of it is refused, and so is `-group-warmup` without such a mix.
  `TestTheV2FormsJudgeHoldsEachFormToTheReadLimits`,
  `TestTheV2FormsJudgeJudgesTheWindowsLastFiveMinutesAlone`,
  `TestTheV2FormsJudgeJudgesEachGroupsFormsOverTheirGroupsSpan`,
  `TestTheV2FormsJudgeFailsAFormWhosePagerReachedNoLastPage`,
  `TestTheV2FormsReportGivesTheAllVisibleShareAfterTheUpdatesAndAtTheWindowsStartAndEnd`,
  `TestTheV2FormsJudgeFailsAStartStateWhoseVisibilityDidNotRecover`,
  `TestTheV2FormsReportJudgesNoRecoveryOfASkippedStartState` and
  `TestTheV2FormsJudgeRefusesReadingsItCannotJudge` hold it to its rule.

`testdata/accesslog/production.txt` holds one production line of each shape (200, 304, 499, the
agents list's 503 with `roster_wait_ms`, a session's write with `credential=`, a search with
`search_key`, an aborted download), read with `gcloud logging read '<filter>'
--project=<project> --bucket=<the requests log bucket> --view=<its view>
--location=global --format='value(textPayload)' --freshness=4d --limit=2`, the filter
`resource.labels.container_name="envoy-dispatch" AND textPayload:"msg=\"dispatch: request\""`
and a condition for each shape (`textPayload:"status=499"`, `textPayload:"credential="`, ...),
on 2026-12-03. Each host, caller, address, peer and credential is a placeholder
(`<name>.<tailnet>.ts.net`, `person@example.com`, `192.0.2.1`), and each issue key and id one of
the stack's. `TestTheAccessLogReaderReadsEveryShapeOfLine` reads every file of that directory.

`testdata/accesslog/issue-list-production.txt` holds production's lines of the issue list, read
the same way on 2026-12-03: six of `GET /api/v1/issues`, at least one in each size class, and one
of `GET /api/v2/issues`. `issue-list-new-shapes.txt` holds a line of each shape the request line
gained for the issue list (a stream with `first_byte_ms`, an early end of each cause, a stream its
client closed, a line with `query_keys`), as `TestTheRequestLineShapesForTheJudge` prints them:

```bash
cd packages/envoy && go test -count=1 -v -run '^TestTheRequestLineShapesForTheJudge$' ./internal/dispatch/accesslog/ | grep 'msg="dispatch: request"' > loadtest/testdata/accesslog/issue-list-new-shapes.txt
```

`issue-list-advances-forms.txt` holds the lines of `advances=<id>`, `advances=any`,
`advances=none` and two ids, which `TestTheRequestLineNamesTheAdvancesFormAndNoID`
(`internal/dispatch/api`) writes where `ISSUE_LIST_CAPTURE_DIR` names that directory.

## The lists run in a Job

[INFRA-7293](dispatch://INFRA-7293)'s c-limits runs in a Kubernetes Job on the build cluster,
never in an issue pod: `job/lists-job.yaml` runs `job/lists-run.sh`, which

1. clones the public repository at the harness commit (`LISTS_HARNESS_COMMIT`) with the Dispatch
   commit beside it (`LOADTEST_DISPATCH_COMMIT`), each commit alone;
2. runs `stack.sh setup` with `LOADTEST_PG_BINDIR=/usr/lib/postgresql/18/bin` and Dispatch's
   `GOMAXPROCS` at the container's CPU limit, `start`, and `seed --corpus dispatch-seed`;
3. starts `loadgen roster-front -pad 22890` on the stack's Postgres port plus 2000, checks that it
   answers 22,890 sessions, and points Dispatch's `ENVOY_URL` at it;
4. runs `run-step.sh lists --probe` with the INFRA-7293 mix at 297.4 requests a second, 1,000
   registered sessions, writes at 20.6 a second (ten times production's ~177,700 a day), a
   5-minute warm-up and a 30-minute window, and `LOADTEST_MAX_BUSY_BEFORE=1`, since the node's
   other pods would hold the quiet-box gate (the step still records `box_busy_before`);
5. checks that `GET /api/v1/agents` answered the padded roster (a median over 5 MB), and runs
   `loadgen accesslog -judge` over the window with the step's `summary.json`.

It copies `run.txt`, the setup and seed logs, `seed.meta.json`, the step's `TABLES.md`,
`summary.json`, `meta.json`, `run.log`, `dispatch.log.gz` and the report `report.md` to
`$LISTS_BUCKET/<run>/` (the build bucket's output prefix for this issue) as each is made, with the pod's own Google
identity, and prints the report to its log. It reads each tool's success from the text the tool
prints as well as its status, and exits 0 when every route met the limits, 3 when at least one
did not (the base run's agents lists must: c-limits' negative control), and 4 when the harness
failed; the manifest ends the Job on 3 and 4 rather than running it again.

The manifest is agent-infra's `build-warm` template: namespace `builds`, the on-demand class and no
`runtimeClassName` (Postgres and Dispatch timed without gVisor), CPU request equal to its limit
with `theorem.dev/cpu-qos: "guaranteed"`, a 150 GiB build-scratch claim at `/scratch`, and a
6-hour deadline, past the 4 hours the Spot class gives a pod that cannot resume; its header
gives each size's source. It holds seven placeholders, which these lines fill, for the base run
(the harness at the branch's pushed head, Dispatch at the base) and,
with the head's commit in both, for a head run. The image and the bucket are the deployment's,
named at render and never in the repository, which is public:

```bash
cd packages/envoy/loadtest/job
head=<the pushed head, 40 hex> dispatch=5273c550e7a7d3c1280d9857ee3099dc906ab573 run=base-1
image=<the worker image the issue pod runs, by digest> bucket=gs://<build bucket>/out/infra-7293
id=${OMP_SESSION_ID:-${DISPATCH_SESSION_ID:-$PI_SESSION_ID}} title='INFRA-7293 c-limits'
t=$(<lists-job.yaml)
t=${t//'${OMP_SESSION_ID}'/"$id"}; t=${t//'${OMP_SESSION_TITLE}'/"${title//"'"/"''"}"}
t=${t//'${LISTS_HARNESS_COMMIT}'/"$head"}; t=${t//'${LISTS_DISPATCH_COMMIT}'/"$dispatch"}; t=${t//'${LISTS_RUN}'/"$run"}
t=${t//'${LISTS_IMAGE}'/"$image"}; t=${t//'${LISTS_BUCKET}'/"$bucket"}
printf '%s\n' "$t" >"$TMPDIR/lists-$run.yaml"
KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds create --dry-run=server -f "$TMPDIR/lists-$run.yaml" -o jsonpath='{.spec.managedBy}'
KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds create -f "$TMPDIR/lists-$run.yaml"
```

Create only after the dry run prints `kueue.x-k8s.io/multikueue`, and follow the Job as the
deployment's heavy-work page says.

## The issue list's checks in a Job

[INFRA-7548](dispatch://INFRA-7548)'s heavy checks run in a Kubernetes Job on the build cluster,
never in an issue pod: `job/issue-list-job.yaml` clones the public repository at
`ISSUE_LIST_COMMIT`, the branch's pushed head, and runs that tree's `job/issue-list-run.sh` in one
mode, which the script's header describes in full:

- `load`, c-limits, at the base and at the head (`ISSUE_LIST_SIDE`: `base` or `head`, the commit
  Dispatch is built at): `stack.sh setup` with `LOADTEST_DISPATCH_COMMIT` at that commit,
  `LOADTEST_PG_BINDIR` at the image's PostgreSQL 18 and Dispatch's `GOMAXPROCS` at the
  container's CPU limit, `start`, and `seed --corpus issue-lists`.
  Then each boot fill whose record its reads take the stored path by must read done in the seeded
  template, which every reset clones (`fills_done`: `priority_members_fill`,
  `priority_members_fields_fill`, `priority_members_order_fill` and `issue_resolved_fill` for
  `load`, the first and the last for `v2-explain` and `v2-tenfold`; a table this build's schema lacks
  is a fill it does not read): one read, since the seed's Dispatch has stopped and no fill can move on
  the template, so the run fails naming a fill not done, and `fills.txt` and the report give each.
  Before the load, on a clone of
  the template that Dispatch serves, it sends one request of each form of `routes-INFRA-7548.txt`,
  one at a time, as `loadgen issue-list-forms -mix <file> [-issue-list-corpus <path>]` prints it:
  one JSON line a form, with its rate, its path rendered over the seeded corpus by the load client's
  own code (the corpus's values, the `changed_after` line's seed cursor), its identity
  (`person:<login>` for a line of one person), its encoding, its trees header and whether it is a
  form of the priority page; the step's `--requests` is the sum of those rates, which the mix's
  header must name. It reads the statements each form sent from the stack Postgres's own log (for
  that phase alone `log_min_duration_statement = 0`, with a `jsonlog` destination), the bytes the
  log gained between its files' sizes before the request and 2 s after the answer: the reads
  (`select`, `with` with no `insert`, `update` or `delete` in it, `declare` or `fetch`, after
  leading whitespace and comments) that name `issues` or fetch, less each whose text, without its
  parameters, a request-free window of 10 s before the forms read (Dispatch's own loops), each text
  with its parameters once. It runs each under `EXPLAIN (ANALYZE, BUFFERS)` with its parameters,
  once on a custom plan and once on a generic one, at the `work_mem` the read's transaction set
  where the log holds its `set_config` of `work_mem` (a plain `/api/v2` read's), in a transaction it rolls back (`explain.md`; a
  refused form records 0 listing statements). Then `run-step.sh issue-lists --probe` with
  the mix at `--requests 10.98`, 1,000 sessions, writes at 20.6 a second (ten times production's
  ~177,700 a day), a 5-minute warm-up, a 30-minute window and `LOADTEST_MAX_BUSY_BEFORE=1`; then
  `loadgen accesslog -judge` over the window with the step's `summary.json` and `samples.json`,
  and `-expect-head` on the head side, into `report.md`, which names both commits, the runtime
  (`go version` of Dispatch's server and of `loadgen`, and `uname -sr`), the PostgreSQL version and
  its extensions, and the container's CPU and memory at the step's start and end. It also writes to
  the bucket the request lines `TestTheAccessLogJudgeGroupsByFormAndSizeClass`
  reads from `testdata/accesslog/`, each host, address and peer made a placeholder: at the base
  the first 20 lines of the priority page's forms, `issue-list-base-advances.txt`; at the head, of
  the forms' lines, the first 5 with each of `first_byte_ms`, `stream_end`, `status=499` and
  `query_keys`, `issue-list-stack.txt`. The base side alone fetches the base commit.
  Its Job runs on the compute class `build-nosandbox` with its scratch on a disk-backed emptyDir of
  the node's local SSD, since each event write's commit holds PostgreSQL's NOTIFY commit lock
  through its WAL flush, so the disk's flush time sets every writer's, and production's Cloud SQL
  runs on SSD persistent disk. After `stack.sh setup`, `disk.txt` names the data directory's device
  and `pg_test_fsync.txt` holds `pg_test_fsync` on it; a device other than an md array fails the
  run. Through the step, `notify-lock.tsv` samples each second every backend that holds or waits for
  that lock with its wait event, and `wal-io.tsv` the WAL rows of `pg_stat_io` every 15 s
  (`stack.sh` sets `track_wal_io_timing = on`); `report.md`'s last section counts both over the
  window beside the disk.
- `heap-only`, c-heap-only, at the base and at the head (`ISSUE_LIST_SIDE`, as for `load`):
  `load`'s setup, seed and step, with the same mix, sessions, writes and warm-up,
  a 10-minute window (`ISSUE_LIST_DURATION` overrides it),
  no `EXPLAIN` of the forms and no judge,
  and `LOADTEST_STATS_SNAPSHOT=1`,
  with which `run-step.sh` runs `vacuum (analyze)` after its reset and the probe and writes `stats-before.json`,
  and writes `stats-after.json` once the load is over and Dispatch has stopped:
  `pg_stat_user_tables` (with `autovacuum_count`, `autoanalyze_count`, `total_autovacuum_time` and
  `total_autoanalyze_time`) and `pg_relation_size` of `issues` and of `issue_last_event`,
  `pg_stat_user_indexes` of each of their indexes with its `pg_get_indexdef`, `pg_stat_wal` and `pg_current_wal_lsn()`,
  with nulls for a table the build has not, as the base has no `issue_last_event`.
  Where the image's PostgreSQL has `pg_walinspect`, the step creates it in the database before the first snapshot,
  holds the WAL from the first snapshot to the second with a physical replication slot,
  so that no checkpoint recycles it, and writes `stats-wal.json`,
  the two snapshots' LSNs and `pg_get_wal_stats`' counts between them by resource manager and by record type, workload and background writes alike, then drops the slot
  (`step.tgz` carries the three files).

  - Then the kinds phase, which tells the kinds of write apart:
    `stack.sh start-dispatch` starts Dispatch again, which the step stopped, on the step's database as the load left it,
    with no clone of the seeded template, whose rows a new boot would state again
    (at 37796d38 a reset's boot updated each of the corpus's 17,502 issues for its task progress, about 1,000 WAL records a second for over a minute),
    and with no load each kind of write runs alone, `ISSUE_LIST_KIND_WRITES` times (default 200), one kind after another,
    through Dispatch's HTTP API with `person-0`'s identity header, as the mix's writes by a person send it,
    on issues of the corpus's largest project:
    `append`, a comment on an issue (an event append and its update of `issues`);
    `create`, an issue;
    `status`, an open issue's status back and forth between `todo` and `backlog`;
    and `rank`, an issue's rank after and then before another's, the move the web app's board sends.
    Without `pg_walinspect` it first turns autovacuum off on `issues` and on `issue_last_event` (where the build has it),
    so that no autovacuum or analyze writes in the whole records the report gives for each kind.
    Then the quiet gate: it takes a reading every 10 s
    and goes on once no row of `issues`, of `issue_last_event` (where the build has it) or of `events`
    is inserted, updated or deleted over a 30 s span (`n_tup_ins`, `n_tup_upd` and `n_tup_del` of `pg_stat_user_tables`),
    for at most 10 minutes, past which the run fails (exit 4), naming the counts that moved.
    It waits on those rows and not on the cluster's WAL rate, which Dispatch's background work after the load keeps above 100 records a second;
    the gate's last span and the quiet window report that rate beside the rows.
    Then it reads `pg_stat_wal` (`wal_records`, `wal_fpi`, `wal_bytes`), `pg_current_wal_lsn()`,
    the autovacuum and autoanalyze runs of `issues` and of `issue_last_event`,
    the rows each of them inserted, updated, HOT-updated and deleted (`n_tup_ins`, `n_tup_upd`, `n_tup_hot_upd`, `n_tup_del` of `pg_stat_user_tables`)
    and the rows inserted, updated and deleted in `events`,
    around a quiet window of 60 s with no request (Dispatch's own loops),
    and around each kind, just before its first write and 12 s after its last,
    once every backend has reported its counts (within 10 s of going idle),
    and then every 5 s until two readings in a row hold the same row counts,
    for at most 60 s, past which the run fails (exit 4), naming the counts that moved;
    c-heap-only reads the counts at least 10 s after the kind's driver stops and again, and takes them only where the two readings are equal.
    Each kind reports its exact LSN range and its operation count.
    A kind's records, full-page images and bytes for each operation are raw,
    and corrected: less the quiet window's rate over the kind's span, divided by its operations;
    each kind reports the quiet window's WAL records a second beside them.
    With `pg_walinspect`, a physical replication slot keeps the phase's WAL until it has been read:
    `pg_get_wal_stats` reads the records of the quiet window and of each kind by resource manager and by record type,
    and `pg_get_wal_block_info` by relation and record type.
    That function gives a row for each block a record holds, so a relation's records of a type are their distinct `start_lsn`:
    a record on two blocks of a relation counts once, a record on two relations counts on each,
    and a record with no block (a commit) is on none, which the record-type counts alone hold.
    A relation is its tablespace, database and relfilenode, resolved (`pg_filenode_relation`) in the measured database
    while it still has the relation, and only for that database or the shared catalogs;
    a relation of another database, or one the database no longer has, keeps those three numbers and no name.
    The autovacuum and autoanalyze counts and time of `issues` and of `issue_last_event` are read before each kind
    and after it, once its requests have stopped and the flush pause has passed.
    No resource manager, record type or relation names the operation or the process that wrote a record:
    each range holds any background write in it too, of any database.
    A write not answered 2xx fails the run, naming its kind.

  From the snapshots, the step's `dispatch.log` and the kinds phase it writes `heap-only.json` and, as tables, `heap-only.md`:
  the run, the side, the commits, the PostgreSQL version, the container's CPUs and kernel,
  the write requests (`POST`, `PUT`, `PATCH` and `DELETE`) and the read requests
  of the access log's `msg="dispatch: request"` lines between the two snapshots,
  the mixed window's exact LSN range, its WAL bytes (the LSN difference) and records, each per write request too, its full-page images,
  and all its records by resource manager and by record type, workload and background writes alike (null without `pg_walinspect`),
  for each table its updates, its heap-only (HOT) updates and their share, its measured autovacuum and autoanalyze runs and their time,
  and its heap's, its indexes' and each index's size at both snapshots and each index's definition,
  and `kinds`, the kinds phase's object (`kinds.json`: the quiet gate, whether `pg_walinspect` read the phase,
  the tables it turned autovacuum off on, the quiet window, and each kind's request, issues, operations, answers, span, LSN range and WAL,
  with the records by resource manager, by record type and by relation and record type (`by_relation`, null without `pg_walinspect`),
  the measured autovacuum and autoanalyze counts and time of `issues` and of `issue_last_event`,
  the rows inserted, updated and HOT-updated in `issues` (`issues_inserts`, `issues_updates`, `issues_hot_updates`)
  and in `issue_last_event` (`issue_last_event_rows`, null for a build without it) and inserted in `events` (`events_inserts`),
  the row counts of the kind's last two readings with the seconds since its driver stopped (`row_readings`),
  and for the append phase the updates and HOT updates of `issues` per append in its range).
  It passes once both files are in the bucket; `heap-only-judge`, below, gives the check's verdict.
- `v2-explain`, R7's measurement of the `/api/v2` list at ten times the data,
  before c-v2-tenfold's run, at the base or at the head (`ISSUE_LIST_SIDE`, as for `load`):
  `load`'s setup, with `routes-INFRA-7548-v2-tenfold.txt`, every `/api/v2` form that c-v2-tenfold names
  (The INFRA-7548 mix, below),
  and `seed --corpus issue-lists` with `LOADTEST_ISSUE_LIST_PROFILE=tenfold`,
  which `stack.sh` hands `loadgen seed-issue-lists` as `-profile tenfold`
  (`issuelistseed.Tenfold`: 163,710 issues, the largest project of 75,580, its walk reader `person-11`,
  a restricted member on that project's access list alone, with the restricted reader
  and the private project, The issue list's corpus, above);
  and after it `routes-INFRA-7548-v2-priority-gate.txt`, the query-plan gate's priority forms:
  `GET /api/v2/issues` and the largest project's route, each with `priority=none`,
  with every priority level (`priority=0`, `1`, `2`, `3` and `none`), with the four levels without `none`
  (`priority=0`, `1`, `2` and `3`), with `priority=3` and with `advances=none`,
  as the v2 mix's three readers (`person-10` on its own project's route) and as the walk reader,
  whom the seeded template must hold as the corpus names it (`walk-reader.txt`),
  and each with the Board's filters, `q=Cursor`, `q` of a key that no other key or title holds (`P01-75580`),
  a `q` no issue matches (`Zqxv`), `roots=true`, `open_asks=true`,
  `unread=true`, `claim=takeable` and `claim=unclaimed`, as the v2 mix's three readers,
  under names of their own (`v2-board-q`, `v2-project-restricted-board-unread` and the rest);
  a form both mixes name is the same line in each and is read once.
  Then `load`'s `EXPLAIN` of the forms of both mixes, each form at its first page and at its last:
  the last page is a form of its own, `<form>-last`, with its own User-Agent,
  at `offset=` the last multiple of the page's limit below the first page's `total`,
  or, where the `total` is null (`changed_after`), at `changed_after=` the first page's `changed_through`
  while it says `changed_complete: false`; a form whose first page is its last has no last page.
  The boot fills of `priority_members` and `issue_resolved` read done there, as the seeded template holds them.
  Then the gate's forms so again with those fills not done.
  A server keeps a fill's record read done for the life of its process,
  and its boot runs each fill until the record reads done (`internal/dispatch/api`, `fillRecordRead` and `runUnleasedFill`),
  so the harness stops Dispatch, sets `done` false on each fill's progress row,
  and holds each row for update in a session of its own from then until after the pass:
  each batch of a fill locks its row for update (the store's `CursorFill`), so no batch can move it,
  and a `select ... for update nowait` of each must be refused.
  `stack.sh start-dispatch` then boots Dispatch on the same database;
  each fill's `done` and `cursor` are read after that boot and after the pass,
  and the run fails unless each reads `done` false with its cursor unmoved.
  It writes `explain-v2.md` and `explain-v2.json`:
  for each form and page of each pass its path, status, bytes and server time
  (`elapsed_ms`, `db_ms` and `db_calls` of its line in Dispatch's log);
  for each of its statements, on the custom plan and on the generic one,
  the execution and planning time, the shared hit and read buffers and the rows;
  each top-level term's share of the execution time:
  each CTE, `InitPlan` and `SubPlan` that hangs off the main plan's tree, and the main plan,
  each the actual total time of its node times its loops, as a percentage of the execution time;
  each hash node of the plan (`Hash`, `HashAggregate` and a hashed `SubPlan`, its `InitPlan`s and `SubPlan`s included)
  with its buckets and batches, now and as planned, its peak memory and disk use in kB, its rows and loops,
  as `EXPLAIN ANALYZE` gives them (it gives no memory of a hashed `SubPlan`), from which `work_mem` is sized,
  in a table of its own, the largest peak memory first;
  the file of each statement's whole JSON plan (`plan_file`), in `explain.tgz` for the pass with the fills done
  and in `explain-not-done.tgz` for the other;
  and each read of the gate's forms, its server time by reader and fill state beside the gate's bound,
  300 ms of server time at rest, with the fills' readings.
  After each pass's requests, with the statement log off, each page of a gate form is read again on the same server
  as its reader: one warm-up read, reported and not judged, then three reads one at a time,
  each with the User-Agent `loadgen-issue-list/<form>~<n>` (`0` the warm-up),
  and the gate judges the median of the three reads' server times;
  a median over 235 ms is named apart, since under the ten-times load a read's p95 ran 1.22 to 1.28 times its median at rest.
  A node's time holds the time of every node below it,
  and PostgreSQL runs a CTE's plan where its `CTE Scan` first reads it,
  so a CTE's time is also inside the time of the term that scans it:
  each share is of the whole execution, and the shares do not add up to 100.
  No step: it passes once both files are in the bucket, every statement ran under `EXPLAIN`,
  and every read of the gate's forms with the fills done answered 200 on each of its three reads with their median within the bound,
  each form's first page read in both passes;
  such a read over the bound or not answered 200 fails the run (exit 3).
  The reads with the fills not done are reported and not judged: the walk is the only answer then, and that state lasts only while a boot fill runs.
  The base side builds the base commit's Dispatch with this tree's harness, seed and `loadgen`, as `load`'s does.
- `v2-tenfold`, c-v2-tenfold, R7's run of the `/api/v2` list at ten times the data,
  at the base or at the head (`ISSUE_LIST_SIDE`, as for `load`):
  `v2-explain`'s setup and seed with `routes-INFRA-7548-v2-tenfold.txt` over `Tenfold`'s corpus, no `EXPLAIN`,
  and `load`'s step, its sessions and writes, the mix's rates summing to 102 requests a second, each form at 1 a second while it runs (the plain forms too, as the mix's header says):
  the plain, `ancestor=`, `changed_after=` and `key=` forms throughout, and every other form in one of three groups of 30 (The INFRA-7548 mix, above),
  one group after another, each for 35 minutes, its first 5 a warm-up (`run-step.sh --group-warmup`, `ISSUE_LIST_WARMUP`; the step's 5-minute warm-up is group 1's) and its last 30 its judged minutes,
  so 42 requests a second at a time and 105 minutes of load;
  the window, from group 1's judged start to group 3's judged end, is 100 minutes (`ISSUE_LIST_DURATION`), and the step records no request of a warm-up;
  each form paging through its own value set's whole answer at `limit=250` in order,
  by offset and the `changed_after` forms by `changed_through` (The INFRA-7548 mix, above),
  every form with a person's token, as the reader who sees every project but the private one,
  but the pinned forms, as `person-0`, who owns every project,
  the `changed_after`, `priority` and `advances` forms twice more, as `person-7`, who sees every project,
  and as the restricted reader, `person-10`, who sees one small project alone,
  and the `priority` and `advances` forms as the walk reader, `person-11`,
  who sees the largest project alone.
  The priority and advances value cycles share each form's rate rather than adding requests;
  their independent pagers and offset strides are described under The INFRA-7548 mix.
  The step's `--before-window` script, `job/v2-tenfold-start-state.sh`, makes the start state of `issues`
  after the step's reset and before its probe and warm-up (the script's header, `v2-start-state`):
  updates that change no value, read right after them (the reading `after the updates`),
  before any autovacuum, and each build's own settings of `issues` back.
  With `ISSUE_LIST_V2_START_STATE=skip` the script makes no update and refuses nothing:
  it takes the reading alone at that moment, named `start state skipped`, and `report.md` and `v2-tenfold.json` say the start state was skipped.
  The base side alone may skip it: the render and the Job refuse `skip` at `ISSUE_LIST_SIDE=head`, whose run judges the start state and its recovery.
  Beside the step, a reader in the background takes two readings, at the window's start and at its end,
  as common.sh's `wait_for_window` gives them (Acting at a moment of the window, above):
  the share of the heap pages of `issues` that are all-visible, `relallvisible` over `relpages` of `pg_class`,
  each read just after an `analyze (skip_locked)` of `issues`, asked again every 2 s while an autovacuum holds the table
  (so that a reading never cancels an autovacuum), with its `autovacuum_count` of `pg_stat_user_tables`
  and the tries its analyze took (`tries`)
  (`visibility/readings.jsonl`, after the start state's reading).
  Then `loadgen accesslog -judge -v2-forms -visibility <those readings> -group-warmup 5m` over the window with the step's `summary.json` and `samples.json`,
  and `-expect-head` on the head side (The access-log report, above):
  for each `/api/v2` route, filter and form, its offered and completed counts,
  the p50, p95 and p99 of its server time and of its `db_ms`, and its 5xx count,
  over the time it is judged and over that time's last 5 minutes alone, each judged on the read limits over both:
  each route, filter and throughout form over the three groups' judged minutes together and the window's last 5 minutes,
  and each form of a group over its group's 30 judged minutes and their last 5 minutes, in a table of the group's own,
  no line of a warm-up counting on any row;
  each form's pages, last pages and pager faults over the time it is judged from `summary.json`,
  and each cycled value set's counts, pages, last-page offset and offset-quarter p95,
  each value set judged on the read limits over its form's judged minutes alone, its last 5 minutes a reading;
  an incomplete original-value pass or an added value set that missed its first or last page fails;
  and the three readings with the autovacuum runs on `issues` between them,
  the visibility recovery judged as a verdict of its own beside the read limits:
  at least 50% of the heap pages of `issues` not all-visible at the reading after the updates,
  at least one autovacuum of `issues` from that reading to the window's start,
  and at least 90% of its heap pages all-visible at the window's start.
  The judge refuses the readings, giving no verdict, where the window-start reading's analyze took more than one try,
  so that it waited for an autovacuum, or where that reading gives no tries.
  No manual vacuum follows the reading after the updates, and a skipped start state's recovery is not judged.
  Then the totals after the window:
  `stack.sh start-dispatch` starts Dispatch again, which the step stopped, on the step's database as the window's writes left it,
  with no write, so the totals read the rows the window's writes left and no total moves while it is read;
  NATS and the listener keep running, with the sessions the window's load registered.
  It reads the listener's roster, the sessions it lists live or unresponsive and the roles they hold,
  as Dispatch judges a route by them,
  and psql runs `routes-INFRA-7548-v2-tenfold.counts.sql`, its variables from the corpus and from that roster,
  which counts each form as its own reader and whose `route_status=no_holder` count takes the roster;
  the run fails on its checks of the readers (a private project other than the seed's,
  a token's person who is not a full member or is on a private project's list,
  `person-0` or `person-7` not seeing every project, `person-10` not a restricted member who reads one project,
  `person-11` not a restricted member who reads the largest project alone),
  and on a roster that moved between its read before the `route_status` forms' pages, which are read first, and its read after them.
  Each form and each value set is read one request at a time as the load client sends it, as its own reader:
  by offset at up to 20 pages spread evenly over the pages of its count, the first and the last among them,
  and a `changed_after` form along its whole chain from the corpus's cursor;
  and then the first page past its end, by offset at the first multiple of the limit at or past its count,
  and of a `changed_after` form from its chain's last `changed_through`;
  each page's `total` must equal its form's count, null for `changed_after`, and a form that did not read the page past its end fails,
  which `loadgen issue-list-totals -forms <the forms> -pages <the pages read> -json <totals.json>` judges,
  printing the totals' table (`TestTheV2TotalsCompareEachPagesTotalWithItsFormsCount` holds it to that rule).
  It writes `report.md`: the issues of the seeded template every reset clones, read by `select count(*)`,
  with the corpus's and the stack's own seed's among them (164,710 at `Tenfold`: the corpus's 163,710 and the seed's 1,000),
  the judge's report and then the totals' table;
  and `v2-tenfold.json`: the run, the commits, the corpus, the database's issues (`database_issues`), the window, the all-visible readings,
  the judge's command, rows and verdict (each row over the time it is judged and that time's last 5 minutes), its rows by group (`judge.groups`: each group's number, judged span, forms and value sets),
  and each form's count, pages, each page's verdict, and totals,
  beside `totals-pages.jsonl`, `totals-counts.tsv` and the totals' `totals-dispatch.log`.
  It passes only when every row meets the read limits over its own two spans, each form's own value set completed its ordered pass,
  each added value set read its first and last pages, the visibility of `issues` recovered
  (where the start state made its updates) and every page's `total` is its value set's count;
  the last line of a failed run names each verdict that failed, from the judge's error.
  Its three load negative controls run the same Job at `ISSUE_LIST_SIDE=base`,
  whose `load_setup` builds the base commit's Dispatch with the head's harness, as `load`'s base side does.
  With `ISSUE_LIST_BASE_COMMIT=aefc0ed54a9338aef5fd6de168e4e93dbca59c5d`, the head of #6938 when R7 was written,
  whose page statement gathers, sorts and counts the whole filtered list in one statement,
  and `ISSUE_LIST_V2_START_STATE=skip`, since that build's step refused the start state,
  the run must fail `GET /api/v2/issues`'s plain form on the read limits.
  With `ISSUE_LIST_BASE_COMMIT` a scratch commit of the head with `job/v2-tenfold-count-cap.patch` applied
  (`git apply`, pushed and never merged), whose `total` counts at most 1,000 issues,
  the totals must differ on each form whose count is above 1,000.
  With `ISSUE_LIST_BASE_COMMIT` a scratch commit of the head without the migration that sets
  the autovacuum settings of `issues` (pushed and never merged), no autovacuum completes before the window
  and at least 50% of its pages remain not all-visible, so the judge fails its visibility recovery and the run fails on it;
  `report.md` gives its three readings, its autovacuum counts and the plain list's latency percentiles beside the head's.
  This control need not fail latency; the head keeps every latency limit.
  Its Job, `disk.txt`, `pg_test_fsync.txt`, the two samplers and the report's last section are
  `load`'s.
- `check-stream`, c-stream: the `internal/dispatch/api` test binary built at `ISSUE_LIST_COMMIT`,
  run against the Job's own PostgreSQL 18
  (an `initdb` of its own, with pgvector,
  collating under `en_US.UTF-8` with the libc provider as CI's Postgres does,
  from a locale `localedef` compiles into the work directory, which `LOCPATH` names to `initdb` and the server,
  since the image has none and the priority-list harness tests read the order the database sorts in;
  started with the settings of CI's Postgres services:
  `bash .github/scripts/postgres-service-settings.sh --command` given to `pg_ctl -o`,
  which `testpg.txt` records beside each setting the server read from its command line
  and the database's `datcollate`, `datctype` and `datlocprovider`)
  with `DISPATCH_ISSUE_LIST_SCALE_TESTS=1`, without which the five scale
  tests skip: the eleven stream tests in one run, the heap test in a run of
  its own, and the four priority-list harness tests in a third.
  Then the stream's block on the
  7,558-issue listing: for each fixed block of 250, 500 and 1,000 rows, the same binary runs the
  first-row test and the heap test again, each in a run of its own, with
  `DISPATCH_ISSUE_STREAM_TEST_BLOCK` at that block, which those two tests give their server through
  `setIssueStreamBlockSize`; beside them, the tree's default (`defaultIssueStreamBlockSize` rows
  first and twice as many each next fetch, up to `defaultIssueStreamBlockCap`) is read from the
  head's own runs. Its report names the fixed block the plan's rule takes, the smallest whose
  `db_ms` is within 5% of the largest block's. With
  `ISSUE_LIST_BASE_COMMIT` set, it runs the same three runs in a tree of the base into which each
  named test's file that the base lacks is copied, and records each verdict beside the one the
  test's doc comment names (`Base verdict:`).

- `v1-same`, c-v1-same: both source revisions are exported into isolated evidence build trees.
  `job/v1-evidence-build.sh` injects identical clock-input wiring at `routes.mount`,
  immediately before `api.Register`, after `api.NewDeps` has built the listener client.
  It uses `clocktest.WithNow(clock.Real(), fixedNow)` at the UTC instant `v1CompareNow`.
  Only `Now()` is fixed: listener time, duration timers, context/connection deadlines and PostgreSQL limits stay real.
  These are evidence builds, not untouched release binaries; the deployed server gains no clock setting.

  `DISPATCH_HEAD_SERVER` and `DISPATCH_BASE_SERVER` name these binaries.
  `DISPATCH_LATER_SERVER` names a third head build at the fixed instant plus 1 ns.
  Before the full corpora, `TestTheV1RawByteComparisonRejectsAOneNanosecondClockChange` runs on AccessTree.
  Its real HTTP responses must give a known omitted gone holder null `last_seen` and exact fixed `takeable_at`.
  It checks the title-mutation control, rejects the one-sided timestamp change and restores equal clock inputs.
  These clock requirements apply only to the issue-list proof.
  `TestTheSharedV1ReadsAnswerTheBaseBytes` keeps its ordinary local head build, writes and real-time cut;
  its only proof input is `DISPATCH_BASE_SERVER`, naming an ordinary base build.

  The full comparison retains trees/no-trees, identity/gzip, present/cut, filters, roster partitions and refused rows.
  Decoded bodies are compared without rewriting any byte.
  `ISSUE_LIST_V1_CORPUS` chooses `production` (default) or `access-tree`.
  `ISSUE_LIST_V1_SCALE=1` adds 7,558- and 75,580-issue corpora.
  Logs separate projects, named cases and raw-identical bodies; Production has 25 projects.
  `v1-evidence.tgz` records source SHAs, exports, the complete overlay, changed paths, build commands and executable digests.
  `v1-same.txt` gives clock inputs and digests; `v1-small.test.log` and `v1-same.test.log` hold results.
  The Job stops if the small proof fails; full tests use a 3 h 20 min timeout unless `ISSUE_LIST_TEST_TIMEOUT` is set.
  A failed comparison exits 3; startup without a selected-test verdict exits 4.
  A nonzero test process exit never passes, even when the selected tests reported passes.
  CI sets no evidence paths, so these opt-in proofs skip there.
  `TestTheV2IssueFiltersAnswerOnABuiltServer` also uses `DISPATCH_BASE_SERVER` for the base's refusal of new filters.
  `ISSUE_LIST_CAPTURE_DIR` records its `changed_after` pages for the client's `testdata/changedafter` fixtures.

- Reproduce the v1 byte comparison on the build route, from the repository root, with `base` and `head` at the source SHAs
  and `DISPATCH_TEST_DATABASE_URL` at an isolated test database:

  ```sh
  b=$(mktemp -d) && h=$(mktemp -d) && e=$(mktemp -d)
  git archive "$base" packages/envoy | tar -x -C "$b"
  git archive "$head" packages/envoy | tar -x -C "$h"
  now=$(sed -nE 's/^const v1CompareNow = "([^"]+)"$/\1/p' packages/envoy/cmd/dispatch/issue_list_v1_compare_test.go)
  bash packages/envoy/loadtest/job/v1-evidence-build.sh "$b" "$base" "$now" "$e/base" "$b/envoy-dispatch"
  bash packages/envoy/loadtest/job/v1-evidence-build.sh "$h" "$head" "$now" "$e/head" "$h/envoy-dispatch" "$h/envoy-dispatch-plus-1ns"
  export DISPATCH_HEAD_SERVER="$h/envoy-dispatch" DISPATCH_BASE_SERVER="$b/envoy-dispatch"
  export DISPATCH_LATER_SERVER="$h/envoy-dispatch-plus-1ns"
  GOWORK=off go -C packages/envoy test -count=1 -v -run '^TestTheV1RawByteComparisonRejectsAOneNanosecondClockChange$' ./cmd/dispatch/ &&
    ISSUE_LIST_V1_CORPUS=production ISSUE_LIST_V1_SCALE=1 GOWORK=off go -C packages/envoy test -count=1 -v -timeout 3h20m \
      -run '^(TestEveryChangedV1IssueListFormAnswersTheBaseBytes|TestTheV1CompareMatrixCoversEveryIssueListQueryKey)$' ./cmd/dispatch/
  ```

- `lint-counts`, c-quality's counts: golangci-lint at the quality adapter's pin, with the base's
  `.golangci.yml`, over `./internal/dispatch/...` and `./cmd/dispatch/...` at the base and at the
  head, each count by linter, and each head finding that the base has fewer of; with
  `ISSUE_LIST_QUALITY_REPORT=1`, `tools/quality`'s report of the two commits too.
- `scale-tests`, the issue list's scale tests: the test binaries of
  `internal/dispatch/api`, `internal/dispatch/store/storetest/issuelistseed` and `loadtest`, built at
  `ISSUE_LIST_COMMIT`, each run once against the Job's own PostgreSQL 18, as `check-stream`'s, with
  `DISPATCH_ISSUE_LIST_SCALE_TESTS=1`: the api package's tests under
  `test_membership/issue_list_scale/`, which read Production's corpus, and the seed's and the load client's tests of
  Production's and `Scale(7558)`'s corpora. Each has a smaller sibling, on AccessTree's corpus
  or, for the load client's, on Tenth's, Production's shape at a tenth of its size.
  `scale-tests.md` gives each verdict, and the run passes only when each test passes.
- `render MODE` is the submitter's: it prints the Job of that mode and touches no cluster. `help`
  prints the script's header.
- `heap-only-judge RUN RUN RUN RUN` is the submitter's too, after four `heap-only` runs:
  two at the base, then two at the head, four different runs, each a run's name under `ISSUE_LIST_BUCKET`,
  whose `heap-only.json` it reads with `gcloud storage cat`.
  It prints the four runs' tables and c-heap-only's verdict term by term, for each head run on its own:
  (a) its HOT share of `issues` updates at least the lower base share less 0.02 percentage point
  (six base runs spanned 0.0115 point, and the widest of their 225 pairings needs 0.0084);
  (b) the heap of `issues` and each index of `issues` that the base has at its first snapshot
  at most the larger base value plus the larger of the two base runs' difference of it and one 8 KiB page (8,192 bytes),
  its line giving the base values, which allowance it took and each head run's value
  (a head run that lacks such an index fails (c), and (b) does not judge that index in it);
  (c) its indexes of `issues` the base's and `issues_list_order`, `issues_project_list_order`, `issues_claimed` and `issues_cross_parents`, which R7's pages need, and no other,
  and each index of `issues` that the base lacks reported at both snapshots, not judged on its size,
  and failed when its definition names a column the append writes
  (`last_seq`, `last_event_at`, `last_event_at_seq` or `updated_at`, which `QueueAppendWithLogins` in `internal/dispatch/events/broker.go` writes);
  and (d) for each kind of the kinds phase (`append`, `create`, `status` and `rank`), per write over the kind's range,
  as `pg_stat_user_tables` counts rows at least 10 s after the kind's driver stops and again, the two readings equal:
  (1) the inserts plus updates of `issues`, for every kind,
  and (2) its updates that are not heap-only, for the append and the create,
  each at most the higher base value plus the larger of the two base runs' difference and 0.5,
  since an index of `issues` takes an entry only for an insert or an update that is not heap-only,
  so a wrong head adds about one to each write it affects
  (a status write's updates of `issues` are not heap-only at both sides, so (1) holds them,
  and a rank write's second update is heap-only only where its page has room, so (2) judges neither);
  and (3) the inserts plus updates of `issue_last_event` at most the inserts of `events` in the range,
  since each event upserts at most one row of it (none for a run without `issue_last_event`).
  With (c), (1) and (2) bound every index entry of `issues`. The terms are row counts and need no `pg_walinspect`.
  No term judges WAL: the tables give, unjudged, the mixed window's WAL records per write request,
  its exact LSN range and every resource manager's and record type's records, workload and background writes alike,
  each kind's records by resource manager (Heap2 among them, which also holds on-access pruning and multi-insert),
  by record type and by relation and record type, raw and per operation,
  WAL that a write adds without adding rows (rows of other tables, a lock-only upsert) among them,
  or, without `pg_walinspect`, each kind's whole records,
  and the measured autovacuum and autoanalyze counts and time of `issues` and `issue_last_event`,
  without attributing any record to an operation or a process.
  Its last line is `heap-only-judge: pass` (exit 0) or `heap-only-judge: fail: <the terms that fail>` (exit 1).
  It refuses (exit 2) four runs it cannot read, one run given twice,
  a run with no write request or no update of `issues` to judge,
  a run without the kinds phase's object (any run before the phase),
  a run without the row counts of a kind (any run before those readings),
  a kind whose counts were not read at least 10 s after its driver stopped and again with the two readings equal,
  a head run whose snapshots hold no definition of an index the base lacks,
  a run with no size at its first snapshot of the heap of `issues`,
  a base run with none of an index of `issues` the base has, and a head run with none of such an index it has,
  which (b) would otherwise read as 0,
  a run whose `side` is not its place's (two base, then two head),
  and runs whose builds do not hold apart: the two base runs must name one `dispatch_commit`, and the two head runs another one.
  It touches no cluster.
  `heaponly_test.go` runs it with a `gcloud` that reads each run from a directory,
  over `testdata/heaponly/heap-only-base.json` and `heap-only-head.json`, made-up runs in `heap_only_summary`'s shape:
  a base without `issue_last_event`, and a head with it and two indexes of `issues` in the list's order,
  whose kinds phase holds more Heap2 and XLOG records over its append and its create than the base's,
  with each phase's row counts, its two readings after the kind and a few of the relations its records hold blocks of.
  Its fixture cases show that each term can fail, as c-heap-only's negative control names them:
  one more update of `issues` per write fails (1), one more update of `issues` that is not heap-only per create fails (2),
  two writes of `issue_last_event` per event fail (3), and a third added index of `issues` fails (c),
  as does a head without an index of the base.

Every mode prints its last line as `issue-list-run: <mode> pass` and exits 0, or as
`issue-list-run: <mode> fail: <why>` and exits 3 when the check ran and failed (a route over the
read limits, which the base `load` run's `GET /api/v1/issues` line must be: c-limits' negative
control; a form over the read limits, a form whose pager reached no last page, a visibility of
`issues` that did not recover before the window or a page whose `total` is not its form's count by
SQL, which `v2-tenfold`'s controls must give; a read of the query-plan gate's forms with the fills
done over its bound in `v2-explain`; a test that failed; a base verdict other than the test's doc
names; a new lint finding)
or 4 when the harness could not run it, which it reads from the text its tools print as well as
from their status. The manifest's `podFailurePolicy` ends the Job on 3 and 4, and a reclaimed pod
runs again from the start. Each result goes to `$ISSUE_LIST_BUCKET/$ISSUE_LIST_RUN/` as it is
made, with the pod's own Google identity, and every log the run wrote goes there as `logs.tgz` at
its end (the archives already there, `out/explain` among them, left out). The script is the
container's PID 1, which ignores a signal it has no handler for, so it traps `TERM` and `INT` and
exits 143: a Spot reclaim's SIGTERM then copies `logs.tgz` once the command running returns.

The manifest is agent-infra's `build-warm` template.
`v1-same`, `lint-counts` and `scale-tests` run under gVisor.
`check-stream` runs natively because the priority-list CPU bound reads scheduler accounting
for both the test process and PostgreSQL, which gVisor does not expose.
Its CPU request equals its limit, and its pod carries `theorem.dev/cpu-qos: "guaranteed"`.
`load` is a timed comparison of the base and the head, whose latency must not move with the pods beside it,
and `heap-only`, `v2-explain` and `v2-tenfold` run in the same shape, as c-heap-only asks and as R7 measures,
so their render sets the container's CPU request equal to its limit,
gives the pod template the label `theorem.dev/cpu-qos: "guaranteed"`, so the CPU-burst policy keeps that request,
and deletes `runtimeClassName`, so Postgres and Dispatch are timed without gVisor's syscall cost
(the deployment's heavy-work page on timed runs).
It holds a `${NAME}` placeholder for
each value a run sets, which `issue-list-run.sh render <mode>` fills with mikefarah's yq v4
(`envsubst`), from the environment and the mode's row of its table of modes (`render_mode`: the
compute class, the deadline, the CPU and the memory, each number a placeholder beside the figures
it was estimated from, or beside the run that measured it);
the render refuses an unset name, a value of the wrong form, and a Job
that still holds a `${NAME}`.
`ISSUE_LIST_V2_START_STATE` is `v2-tenfold`'s alone, `skip` or empty: the render and the Job refuse any other value, any value for another mode, and `skip` at `ISSUE_LIST_SIDE=head`.
`load` runs on the on-demand class with 32 GiB, a 4-hour deadline and a CPU request and limit of 16,
so Dispatch's `GOMAXPROCS` (`ISSUE_LIST_CPUS`) is the same in every `load` run of a base and a head;
`heap-only` likewise with a 2-hour deadline, which holds two runs of at most about 51 minutes with the kinds phase, its quiet gate's 10 minutes at most and each kind's row counts' minute at most to settle among them (`render_mode`'s row),
`v2-explain` likewise with a 4.5-hour deadline, which holds two runs of a base side, about 90 minutes each, whose EXPLAINs run to their statement timeout, where a head's run took 33 to 41 minutes (`render_mode`'s row),
`v2-tenfold` likewise with a 7-hour-20-minute deadline, which holds two runs of about 3 h 35 min: `v2-explain-1`'s measured seed, the step's 105 minutes of load, the judge and the totals, each with the page past its end (`render_mode`'s row).
The other modes run on Spot.
`check-stream` uses the native Spot class with a 6-hour deadline; `v1-same` has a 6.5-hour deadline; `scale-tests` has a 4-hour deadline, which no run has measured yet.
Each holds one full rerun after a reclaim at the first run's end: twice its measured run plus 30 minutes (`render_mode`'s row).
Every mode mounts a 2 GiB memory-backed `/dev/shm`, where the stack's Postgres keeps the dynamic shared memory of its parallel queries:
a container's own is 64 MB, which the `/api/v2` forms filled at `v2-tenfold`'s rate, failing each statement that met it with SQLSTATE 53100.
Each run's `run.txt`, `cgroup-start.txt` and `cgroup-end.txt` give its size as `dev_shm_bytes`, beside the CPU and memory.
The image and the bucket are the deployment's, named at render and never in the repository, which is public:

```bash
cd packages/envoy/loadtest/job
export ISSUE_LIST_IMAGE=<the worker image the issue pod runs, by digest>
export ISSUE_LIST_BUCKET=gs://<build bucket>/out/infra-7548
export ISSUE_LIST_COMMIT=<the pushed head, 40 hex> ISSUE_LIST_BASE_COMMIT=<the base, 40 hex>
ISSUE_LIST_SIDE=base ISSUE_LIST_RUN=load-base-1 bash issue-list-run.sh render load >"$TMPDIR/infra-7548-load-base-1.yaml"
ISSUE_LIST_SIDE=head ISSUE_LIST_RUN=load-head-1 bash issue-list-run.sh render load >"$TMPDIR/infra-7548-load-head-1.yaml"
ISSUE_LIST_SIDE=base ISSUE_LIST_RUN=heap-only-base-1 bash issue-list-run.sh render heap-only >"$TMPDIR/infra-7548-heap-only-base-1.yaml"
ISSUE_LIST_SIDE=base ISSUE_LIST_RUN=heap-only-base-2 bash issue-list-run.sh render heap-only >"$TMPDIR/infra-7548-heap-only-base-2.yaml"
ISSUE_LIST_SIDE=head ISSUE_LIST_RUN=heap-only-head-1 bash issue-list-run.sh render heap-only >"$TMPDIR/infra-7548-heap-only-head-1.yaml"
ISSUE_LIST_SIDE=head ISSUE_LIST_RUN=heap-only-head-2 bash issue-list-run.sh render heap-only >"$TMPDIR/infra-7548-heap-only-head-2.yaml"
ISSUE_LIST_SIDE=head ISSUE_LIST_RUN=v2-explain-head-1 bash issue-list-run.sh render v2-explain >"$TMPDIR/infra-7548-v2-explain-head-1.yaml"
ISSUE_LIST_SIDE=base ISSUE_LIST_RUN=v2-explain-base-1 bash issue-list-run.sh render v2-explain >"$TMPDIR/infra-7548-v2-explain-base-1.yaml"
ISSUE_LIST_SIDE=head ISSUE_LIST_RUN=v2-tenfold-head-1 bash issue-list-run.sh render v2-tenfold >"$TMPDIR/infra-7548-v2-tenfold-head-1.yaml"
ISSUE_LIST_SIDE=base ISSUE_LIST_BASE_COMMIT=aefc0ed54a9338aef5fd6de168e4e93dbca59c5d ISSUE_LIST_V2_START_STATE=skip ISSUE_LIST_RUN=v2-tenfold-base-1 bash issue-list-run.sh render v2-tenfold >"$TMPDIR/infra-7548-v2-tenfold-base-1.yaml"
ISSUE_LIST_SIDE=base ISSUE_LIST_BASE_COMMIT=<the count-cap scratch commit, 40 hex> ISSUE_LIST_RUN=v2-tenfold-cap-1 bash issue-list-run.sh render v2-tenfold >"$TMPDIR/infra-7548-v2-tenfold-cap-1.yaml"
ISSUE_LIST_RUN=check-stream-1 bash issue-list-run.sh render check-stream >"$TMPDIR/infra-7548-check-stream-1.yaml"
ISSUE_LIST_RUN=v1-same-1 bash issue-list-run.sh render v1-same >"$TMPDIR/infra-7548-v1-same-1.yaml"
ISSUE_LIST_QUALITY_REPORT=1 ISSUE_LIST_RUN=lint-counts-1 bash issue-list-run.sh render lint-counts >"$TMPDIR/infra-7548-lint-counts-1.yaml"
ISSUE_LIST_RUN=scale-tests-1 bash issue-list-run.sh render scale-tests >"$TMPDIR/infra-7548-scale-tests-1.yaml"
KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds create --dry-run=server -f "$TMPDIR/infra-7548-<run>.yaml" -o jsonpath='{.spec.managedBy}'
KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds create -f "$TMPDIR/infra-7548-<run>.yaml"
```

The render names the session `OMP_SESSION_ID`, `DISPATCH_SESSION_ID` or `PI_SESSION_ID` holds, a
36-character id, and `OMP_SESSION_TITLE` its title (default `INFRA-7548 issue list <mode> <run>`).
Create only after the dry run prints `kueue.x-k8s.io/multikueue`, and follow the Job as the
deployment's heavy-work page says: the worker deletes the pod and its log seconds after the Job
ends, so the bucket and Cloud Logging keep what it said.

Once the four `heap-only` runs have passed, c-heap-only's verdict is, with `ISSUE_LIST_BUCKET` as above:

```bash
bash issue-list-run.sh heap-only-judge heap-only-base-1 heap-only-base-2 heap-only-head-1 heap-only-head-2
```
