# Dispatch load test (`loadtest/`)

This package reproduces the load of the 2026-10-26 Dispatch outage on one 2-core machine. It runs
a local stack (native Postgres, a latency proxy, NATS, the Envoy listener and Dispatch),
puts a measured load on it and writes tables of what happened.

- The outage-load reproduction report of 2026-10-27 (the root report, below), which ran on a
  2-vCPU pod, is the source of the tables' shape. This harness is the committed form of the
  harness that report used.

The recorded measurements below are historical, not measurements of the current PostgreSQL 18 stack.
Local PostgreSQL 16.2 measurements predate the native-server transition.

The harness measures. It changes no Dispatch, listener or outbox code. A fix of the outage runs the
same step before and after its change, and compares the two rows.

## Files

| File | What it is |
| --- | --- |
| `main.go` | The `loadgen` binary: subcommands `proxy`, `seed`, `seed-refs`, `seed-asks`, `seed-polls`, `seed-lists`, `seed-issue-lists`, `seed-tokens`, `probe`, `roster-front`, `accesslog`, `refs-shape`, `refs-fetch`, `refs-census`, `read-limits-verdict`, `run`, `loop-seed-plan`, `loop-seed-write`, `loop-seed-check`, `loop-seed-export`, `plan-docs`, `tables`, `seed-finish`, `stub-embed`, `oidc-mint`, `cgroup-merge`, `vm-sample`, `cloudsql-cpu`, `pg-statements`, `pg-size`, `curves`, `step-check`, `server-latency`, `codepaths`, `backlog`, `restart-report`, `listener-census`, `route-cost`, `series-sessions`, `open-docs-day`, `open-docs`, `open-docs-series`, `open-docs-judge`, `trigger-sql`, `box-busy`, `replay-fetch`, `replay-pack`, `replay-unpack`, `replay-verify-bundle`, `replay-seed`, `replay-check-seed`, `replay-checksum`, `replay-logical-dump`, `replay-plan` |
| `api.go` | The Dispatch HTTP client, with the request trace that gives the arrival time; the refusal code of a failed answer, whether an answer is an attachment (a stored file's bytes, `isAttachment`), and the class of a connection-level failure; `callRaw` sends a body of any type (a multipart upload), and `callKeyed` and `callRetryKeyed` send a write under an idempotency key; a request goes as a person (the identity header), a person's own agent token, or the stack's shared bearer (`who`); `callRawRequest` carries a request's headers: a conditional read's `If-None-Match`, the User-Agent and `Dispatch-Trees` (Conditional reads, below), and an issue-list form, whose request goes through a client of its own that adds no `Accept-Encoding` and decodes nothing, and whose body it reads to its last byte |
| `seed.go` | The seed: 4 projects, 1,000 issues and 8,000 comments through Dispatch's API, and `seed.json` |
| `seed_asks.go` | `loadgen seed-asks`: plan the ask, comment, reader and inbound-reference populations, write them through Dispatch and verify them through their read routes |
| `seed_asks_census.go`, `seed_asks_plan.go`, `seed_asks_refs.go`, `seed_asks_verify.go` | Decode the counts-only census, derive nearest-rank seed counts, write reference nodes and their inbound edges, and check the seed through Dispatch's reads. |
| `asks-census-2026-12-03.json`, `listener-census-2026-12-03.json` | Dated production counts for asks, comments, reader threads, inbound references and listener rows. These files hold no production identifiers or text. |
| `seedfinish.go` | `loadgen seed-finish`: the steps after the seed (the waits for the outbox and for the block-index backfill, `vacuum analyze`, the commit-time trigger), which `stack.sh seed`, `cluster.sh seed` and `vm.sh seed` all run |
| `seedlists.go` | `loadgen seed-lists`: the list seed of [INFRA-7293](dispatch://INFRA-7293) (`listseed.Seed` at c-limits' sizes) by SQL, its stored roster made stale, then the people's agent tokens, which `seedtokens.go` mints (The ten-times corpus and the list seed, below) |
| `seedissuelists.go` | `loadgen seed-issue-lists`: the issue list's corpus of [INFRA-7548](dispatch://INFRA-7548) (`issuelistseed.Seed` at its `Production` profile, or `Tenfold` with `-profile tenfold`, or `Tenth` with `-profile tenth`, or with `--issues <n>` `ProductionAt(n)`) by SQL, `issue-list-corpus.json`, and the counts it reads back; for `Tenfold`, the restricted reader, who sees one small project alone, and the private project, which `person-7` alone is listed on and the people's tokens do not see (The issue list's corpus, below) |
| `seedtokens.go` | `loadgen seed-tokens`: the people's agent tokens alone, the token half of `seed-lists`, which `stack.sh seed --corpus issue-lists` and `--corpus issue-list-scale` run |
| `tokens.go` | The people's own agent tokens: their mint through `POST /api/v1/me/agent-tokens`, `tokens.json` (mode 600), and who a route's request is sent as (`requestIdentity`), a line's one person of `person:<login>` among them |
| `probe.go` | `loadgen probe`: a step's writes and identities tried once on the clone the step measures (The probe, below) |
| `rosterfront.go` | `loadgen roster-front`: the front of the listener that pads its session list (The roster front, below) |
| `accesslog.go` | `loadgen accesslog`: Dispatch's access lines read, reported by route and judged on the read limits, each line to its `first_byte_ms` where it carries one (The access-log report, below) |
| `accesslog_issuelist.go` | The issue list's report of `loadgen accesslog`: its routes, the list of one priority, the `/api/v2` filters, the size classes beside production's shares, the forms and the streams' cost, and under `-v2-forms` the `/api/v2` forms' report, which judges each form on the read limits over the time it is judged and over that time's last 5 minutes (the whole window, or for a mix of groups the groups' judged minutes for each route and throughout form and its group's for a form of a group, each group's forms in a table of its own), with the all-visible share of `issues` at the window's start and end under `-visibility` (The access-log report, below) |
| `accesslog_v1forms.go` | `loadgen accesslog -v1-forms`: the report of `routes-INFRA-7548-v1-tenfold.txt`'s run, whose verdict is one line a rule (The access-log report, below) |
| `issuelist.go` | The issue list's load: a route line's form (its encoding, `trees` and the User-Agent `loadgen-issue-list/<form>`), the forms' own client, the `{il_*}` placeholders from `issue-list-corpus.json`, each `changed_after` line's cursor, and each paging line's pager, which pages a form through its whole answer (Route mix, below); and `loadgen issue-list-totals`, c-v2-tenfold's comparison of each page's total with its form's count by SQL (The issue list's checks in a Job, below) |
| `continuation.go` | The continuation cost run, `loadgen continuation-cost` (the continued `/api/v2` issue lists timed as one caller, one request at a time, and what the server's own executions read of the continuation tables): its constants, the bounds of the settle and the quiet waits, and the lease and pass key of the maintenance sweep the run reads (The continuation cost run in a Job, below) |
| `continuation_client.go`, `continuation_counters.go`, `continuation_db.go`, `continuation_quiet.go`, `continuation_cost.go`, `continuation_filters.go`, `continuation_filtered.go`, `continuation_checkpoints.go`, `continuation_summary.go`, `continuation_judge.go` | The parts of that run: its HTTP client of the continued lists, the counters of the continuation tables, its session on the database, the gate that waits for a quiet database, `continuation-cost`'s phases, groups and windows in their order, the plan of its filtered groups with the count of their keys before any timing, those groups and the judge of them (a group with a first page answered another status than 200 fails, and so does one whose access lines do not account for the first pages it sent), the checkpoints of the stack's PostgreSQL log that the judge names on each group they fell in, its `summary.json` and `report.md`, and the judge |
| `wholeread.go` | The whole read of an answer of `GET /api/v1/issues`, which a route line that names `whole` sends: its body read to the last byte and its issues counted by key; and the pace of a line's slow readers (Route mix, below) |
| `refs.go` | The reference seed: the plan of 1,000 cited documents and their citations, the writes, the shape check (`refs-shape`) and the answer fetch (`refs-fetch`) |
| `refs_census.go` | `loadgen refs-census`: measure the ordinary distribution and the twenty largest totals of inbound references through Dispatch |
| `seed_polls.go` | `loadgen seed-polls`: the polls run's fixtures planned from `seed.json`, written through Dispatch, read back, and recorded in `polls-seed.json` (The polls run, below) |
| `seed_polls_write.go` | Its writes: each fixture class through Dispatch's API under an idempotency key, and the id of a write that landed with no answer to give, read back from its route's own list |
| `seed_polls_check.go` | Its waits for Dispatch's settlement of the block asks and the copied_from tuples, and its read-back of every fixture class before it writes `polls-seed.json` |
| `loopseed.go` | `loadgen loop-seed-plan`: the Verified Linux spec loop's own seed, planned from `proposals-64796913-byid.tsv` alone, with no stack and no network, under the caps a Dispatch document and a comment body have (The spec loop's seed, below). `-rehearsal n` cuts the plan to its first n proposals. |
| `loopseed_write.go` | `loadgen loop-seed-write`: that plan sent through Dispatch's API — the project, one issue per proposal, its part documents in order, the requirement threads anchored on their own quote rows with their replies and resolves, and each live proposal's review pages and review index. Every created object is recorded in `public.loadtest_loop_ids` the moment it exists, so a second run of the same plan writes exactly the objects that map lacks; a refusal is counted by route and error code and the run goes on. |
| `loopseed_check.go` | `loadgen loop-seed-check`: what a seeded database holds of a plan, beside what the plan expected, one line per check. Every expected number comes from the plan file, so a rehearsal checks against its own totals. |
| `loopseed_export.go` | `loadgen loop-seed-export`: `loopseed.seed.json`, which `loadgen run -loop-seed` reads — per proposal its issue key, its part documents with the last marked, its spare quote rows, its review pages and index, a capped sample of its open and resolved thread ids, and its requirement-id count. It is also this package's reader of that file and the weighted draw a step lands a read or a write with. |
| `proposals-64796913-byid.tsv` | The seed's source: one row per proposal of the spec loop, by requirement id, as the loop held them on 2026-10-26. Its verified totals are the seed's identity, and a file that disagrees with one of them is refused by that total's name rather than planned under this seed's name. |
| `stubembed.go` | `loadgen stub-embed`: Dispatch's own Azure embeddings contract, served over https with a certificate it writes, for a deployment that has no Azure resource, and with `-query-delays` each query call answered after a time drawn from production's query embedding times (The embedding gate and the stub embedder, below) |
| `run.go` | One step: its phases (the dashboard probe, the window, the dashboard streams, the event and request generators on one open-loop schedule, the probes) and `summary.json` |
| `schedule.go` | The `-schedule` parser and the rate plan that the open-loop schedule follows |
| `recovery.go` | The recovery after the schedule's last drop, in 10 s windows |
| `pacing.go` | What the generators sent against their schedule, per second, and the largest lateness of an arrival of each kind (`arrivals.json`), and the set-aside rule over it (`summary.json` `pacing`, `set_aside`): its threshold `overScheduleLimit`, its smallest judged schedule `minJudgedSchedule`, its lateness tolerance `lateTolerance` (an arrival at most 100 ms late counts in its scheduled second), and its refusal to judge a step that recorded nothing scheduled of a kind it was to send (`paceTargets`; The set-aside rule, below) |
| `accept.go` | The 1 s sampler of the API listener's accept backlog (`/proc/net/tcp` and `tcp6`) and the box's TCP opens (`/proc/net/snmp`): `accept-backlog.json` and `summary.json` `accept` (The set-aside rule, below) |
| `plandocs.go` | `loadgen plan-docs`: the documents a step's in-window edits and uploads plan the most versions for, from `seed.json` and the step's own flags, without a stack (The load, below) |
| `pgclock.go` | `meta.json`'s `pg_clock`: Postgres's clock against `loadgen`'s, from 10 timed reads at the step's start and after its window |
| `copymeta.go` | `loadgen run -copy-meta`: the cluster copy's description, which `meta.json` records under `copy` |
| `sessions.go` | The simulated sessions: their NATS subscriptions and receipts, their listener registrations and heartbeats |
| `listener_census.go`, `listenerclient/` | Read the listener's session and interest lists, count their shapes and track the rate at which sessions end. The driver reads both lists back at the window boundaries. |
| `relay.go` | Consumer delivery of the simulated sessions, the only way a session is delivered to: relay frames, their replies and receipts, `relay-frames.csv`, and the pull-request spy |
| `loopsessions.go` | The spec loop's own sessions (`loadgen run -unit-starts`): the short-lived unit sessions, each following one proposal, and the one driver session, their registrations, heartbeats, exit messages and the four times the delivery join reads a session's life from (Sessions, below) |
| `backlog.go` | `loadgen backlog`: the publisher of a session backlog, for the listener restart (The listener restart, below) |
| `restartreport.go` | `loadgen restart-report`: one restart run's backlog times and duplicate verdicts |
| `routecost.go` | `loadgen route-cost`: the server elapsed-ms p95, request count, 304 count and other non-2xx count of seven reads (four routes, the comment list and two warm conditional reads), all of which the step must hold or it gets no report, from the step's `dispatch.log` and `meta.json` |
| `conditionalreads.go` | The `GET-IF` route's conditional read (`sendRoute`): the ETag each reader and URL retained, sent as `If-None-Match` under a user agent that ends in `dispatch-loadgen-conditional`, and its unmeasured priming before the load, `conditional-prime.json` |
| `events.go` | The five write kinds, the event mix and each write's plan |
| `marker.go` | The write marker `lgm<nonce><counter>x`: its format, the run's nonce and the parse that keeps one run's markers |
| `routes.go` | The route-mix file parser and the request paths |
| `route_seed_ids.go`, `readers.go` | Seeded route targets and reader logins, read from the files that `seed-asks` writes beside `seed.json`. |
| `read_limits_verdict.go` | `loadgen read-limits-verdict`: reconcile the delivered load with a `server-latency --window` report's data block and judge each server route of the read-limits mix. |
| `delivery.go` | The join of writes, database commits and receipts into delivery latencies, and `lost-pairs.json` (Sessions, below) |
| `sample.go` | The 5 s sampler: CPU, RSS, Postgres connections, goroutines, pool waiters, Dispatch's `/metrics`, NATS `/varz`, and the heap every 15 s under `-heap-samples`. The transaction-id probe. |
| `metrics.go` | The parser of Dispatch's Prometheus `/metrics` text, and its summary for the Pools and admission table |
| `lockprobe.go` | The one-second sampler of the commit-order lock |
| `locksampler.go` | The 1 s sampler of every ungranted lock in `pg_locks` |
| `xactsampler.go` | The 10 ms sampler of `pg_stat_activity` that times how long each Dispatch transaction holds a transaction id (`-xact-interval`) |
| `pgpoll.go` | The poll loop of the lock probes and the transaction-id hold sampler (`pollPG`) and of the room sampler (`poll`), and the error policy of the probes' reads, which the 5 s sampler shares: failed reads are counted, the first three are logged, and so is their total past three |
| `live.go` | The dashboard live sockets' reader of `GET /ws/live` event frames, and the live frame latencies |
| `editors.go` | The browser-editor workload: Yjs peers on the document websocket, the relay latency and the markers the durable-latency probe times (Editors, below) |
| `durable_probe.go` | The editors' durable-latency probe: each marker's time from its send to the commit of the `doc_updates` row that holds it, read through `commit-trigger.sql`'s copy (Editors, below) |
| `rooms.go` | The document rooms' measurements: the 100 ms sampler of the connections rooms hold, and the window's readings of the proxy's wire counts, `dispatch_rooms` and `artifact_versions` (Document rooms, below) |
| `opendocs.go` | `loadgen open-docs`, the open-documents drive: it holds a whole-number multiple of the reading file's documents open on one Dispatch, each of its row's size with its row's sockets, each socket an editor of `editors.go` that types at the drive's rate, and writes `open-docs.json` (Open documents, below) |
| `opendocs_markers.go` | Dispatch address discovery, per-process copies, final marker classification and stored-text recounts. |
| `opendocs_handover.go` | Owner observations and process lifetimes used to qualify a measured handover. |
| `opendocs_lines.go` | The document sockets' access lines: the parse of Dispatch's access line; the readers of Cloud Logging (`entries:list`), of the extract file (`-lines`) and of Dispatch's own stderr text (`-access-log`), each of which drops a copied entry; the extract's writer (`-lines-out`); the count of open documents by R1's rule, and a day's `peak.json` |
| `opendocs_monitoring.go` | Each Dispatch pod's memory over a day from Cloud Monitoring (working set, limit and restart count), the memory extract (`-memory`, `-memory-out`), and a day's memory readings each 60 s |
| `opendocs_mix.go` | The reading file: its form, its size and socket bands, and the checks `open-docs` makes of it |
| `opendocs_series.go` | `series.json`, the series form the judge reads, and `loadgen open-docs-series`: one run of the drive as a series each 15 s, with its completeness gate |
| `opendocs_day.go` | `loadgen open-docs-day`: one production day as a series, its `peak.json` and, with `-dispatch-url`, the reading file; and the read of a document's size at an instant |
| `opendocs_judge.go` | `loadgen open-docs-judge`: one series judged by eight clauses, into `judge.txt` and `open-docs-judge.json` |
| `open-docs-2026-11-30.json` | The reading file: production's peak of open documents of 2026-11-30 (35 documents at 23:13:45Z, 49 sockets), each of those documents' size and sockets, their size and socket bands, and the source and its query. The binary carries it, and `open-docs` holds its rows when `-mix` is not given. |
| `sse.go` | The reader of `GET /api/v1/events`, the dashboard's stream on a Dispatch build that serves no `/ws/live` (The dashboard stream, below) |
| `dashboard.go` | The probe that chooses between the two, once, before the window |
| `reconnect.go` | The live sockets' loop, with `-live-resume` the dashboard's reconnect, the stale sockets and the refetch, and the reconnect table's numbers |
| `restart.go` | `-restart-at`: `stack.sh restart-dispatch` inside the window, and the CPU in the minute after it |
| `mentions.go` | `-mention-frac`: the mentions of the comment writes, and their write latencies |
| `proxy.go` | The TCP latency proxy toward Postgres, and toward the listener for `--envoy-rtt`, and its wire-count endpoint |
| `pgwire.go` | The proxy's reading of the Postgres wire protocol: round trips, room work and the timing of version inserts |
| `tables.go` | `TABLES.md` from one or more `summary.json` files, the pprof tops and the goroutine summary |
| `hold_check.go` | `TABLES.md`'s store wait parts and the hold check: its three judgments of each step with editors, with their named limits and floors |
| `cgroup.go` | `loadgen cgroup-merge`: a step's `cgroup.json` from the cluster sampler's `cgroup.jsonl` (cores, working set and per-minute figures per container, and the sampler-gap failure) |
| `vmsample.go` | `loadgen vm-sample`: one long-lived ssh per virtual machine, each running `vm/sample.sh`, every reading appended to the `cgroup.jsonl` that `cgroup-merge` already merges |
| `cloudsqlcpu.go` | `loadgen cloudsql-cpu`: a step's Cloud SQL instance CPU and memory over its window, from Cloud Monitoring's `database/cpu/utilization` and `database/memory/total_usage` at their own 60 s alignment, as `cloudsql-cpu.json`. It is where the database's cores and bytes come from when the database is an instance and not a container, and pass criterion (h) reads it. |
| `pgstats.go` | `loadgen pg-statements` and `loadgen pg-size`: the step's own `pg-statements.json` (the window's slowest statements, after a reset at its start, and the lock waits its samples of `pg_locks` saw) and `pg-size.json` (the database's size before and after the load) |
| `cgrouptables.go` | How `tables` and `curves` read a step's `cgroup.json` and `step-failed.json` |
| `curves.go` | `loadgen curves`: `CURVES.md`, `curves.csv`, `KNEES.md` and `refine.txt` from cluster step directories (the pass rule, the knee rule and the refinement factors) |
| `stepcheck.go` | `loadgen step-check`: one step directory judged against acceptance A3 of dispatch://INFRA-988, one line per clause, exit 1 on a failed one (The step directory, below) |
| `server_latency.go` | `loadgen server-latency`: the server's time per route from a step's `dispatch.log` request lines, in a time window or of the requests of the step's `window-requests.txt` (`--window`, joined by the sequence number of each request's user agent), its verdict per route, the run's count of requests that waited 100 ms or more for a pooled connection and its longest wait, with `--scheduled` each listed route's 200s against the generator's schedule (The polls run, below), and with `--window` the JSON data block `read-limits-verdict` reads |
| `curvetrend.go` | `TREND.md`: the hour step's least-squares trend of Dispatch's cores, working set and heap |
| `codepaths.go` | `loadgen codepaths`: `CODEPATHS.md` and `codepaths.json`, Dispatch's CPU and memory by code path beside the outage |
| `outage-2026-10-26-buckets.csv` | Production's 10-minute buckets of the outage (Dispatch's cores and memory, mean and max), the default of `codepaths -outage-buckets` |
| `guard.go` | `stack.json`, the endpoint flags and the check that every endpoint is the stack's own |
| `util.go` | Helpers that several files share: the sleep, the profile fetch, the JSON file write and the collector of a step's records |
| `replay_bundle.go` | The replay bundle: a project's state at an instant plus its window of writes (`state.json`, `docs/`, `window.jsonl`, `created-docs/`, `roster.json`, `bundle.meta.json`), with each document's listed version sizes, the open and answered asks and the resolved typed ask blocks still in their document's text (with the resolution), the version each typed ask block's answer or resolve landed at, and the current blocks of every anchored document; `readBundle`, which verifies every file's sha256, and `keepIssue`, the per-issue sample |
| `replay_fetch.go` | `loadgen replay-fetch`: reads a project's issues, event logs, artifact listings, document texts and anchored documents' blocks from a Dispatch, read-only (`DISPATCH_URL`, `DISPATCH_TOKEN_FILE`), caches every response under `<out>/raw/`. A document version's JSON is cached as `raw/versions/<id>/<n>.document.json`, and a `<n>.json` beside it is never read, as its body may be a stored file's bytes. A version Dispatch answers as an attachment (`Content-Disposition: attachment`, a stored file's bytes) is never decoded: it is cached as `<n>.unreadable`, as a refused version is, and the document reads as the nearest lower version, or counts in `docs_unreadable` (`created_docs_unreadable` for a document the window creates). |
| `replay_reconstruct.go` | What `replay-fetch`'s cached logs, listings and texts make of a bundle: the state at the instant, the window, each document's version sizes and blocks, the roster, the counts and the anchor rules |
| `replay_pack.go` | `loadgen replay-pack` and `replay-unpack`: a bundle (not `raw/`) as deterministic zstd tar parts, and back |
| `replay_get.go` | `loadgen replay-verify-bundle`: `readBundle` on an unpacked bundle (every file against `bundle.meta.json`'s sha256), then one line of counts; `stack.sh replay-get`'s last check |
| `replay-2026-10-26.json` | The replay manifest (The replay, below): the bundle's and the seed dump's parts, each a file artifact of the replay's issue (`LOADTEST_REPLAY_ISSUE`; the manifest names no issue) with its slug, version, bytes and sha256 |
| `replay_seed_plan.go` | What the replay seed sends, decided from the bundle, the seed's flags and each issue as the seed reads it back: issue numbers and placeholders (`-keys-file`), which comments are recreated and in what order, the sentences an anchor may fall back to, approval and issue-field mappings |
| `replay_anchor.go` | The rest of the seed's pure decisions: `chooseAnchor`, where an anchor lands (its logged quote, else a sentence of its logged block or of the nearest surviving one), which the replay source calls as `substituteAnchor`; and `planHistory`, the size of every synthetic version so each changes as many bytes as production's, built from a padding paragraph and a removed run of sections |
| `replay_seed.go` | `loadgen replay-seed`: recreates a bundle's state through Dispatch's API, mapping every logged id to its local one in `public.loadtest_replay_ids` and each anchor's rule in `public.loadtest_replay_anchors` as it goes, so a killed seed resumes; `-ops-log` writes one CSV row per write with Dispatch's CPU ticks around it |
| `replay_seed_asks.go` | The seed's step 4 and step 5: an issue's asks (each one's thread, its answer and the version the answer landed at) and then its fields and claim |
| `replay_seed_ids.go` | `public.loadtest_replay_ids`, the cached logged-to-local id map the seed writes as it goes and a resumed seed reads |
| `replay_check.go` | `loadgen replay-check-seed` (each seeded document's version, version size changes, open anchored items, text and anchors against the bundle, the open-anchored-root distribution of the window's written documents, and `-out`, the results file stack.sh keeps) and `replay-checksum` (row counts and an md5 of the versions and comment bodies) |
| `replay_dump.go` | `loadgen replay-logical-dump` (a seed with every uuid and timestamp masked, for `cmp`) |
| `replay_plan.go` | The replay request source's plan (`loadgen run -source replay`, The replay below): the pure plan of a bundle's window (transactions, issue sampling, each logged write's CLI requests, read actions) and `loadgen replay-plan` |
| `replay_run.go` | The replay's sending (`loadgen run -source replay`): the setup taken from the bundle before the step, id resolution through `public.loadtest_replay_ids` and the run's own responses, one connection and one 60 s deadline per action |
| `replay_edit.go` | The replay's edit ops: from the logged diff (`replace` of changed words, `insert` of an added paragraph) or substitutes, each one Dispatch 35efd326's edit route accepts on the client's text (The replay below) |
| `replay_record.go` | The replay's per-run record: `summary.json` `replay` (Dispatch's CPU over the window from `/proc`, cores at the full rate, idle-corrected, drain, writes, saturation) and `meta.json` `replay` |
| `replay-seed-len16.patch` | The allocation-free `len16` that `stack.sh replay-seed` applies to Dispatch at 35efd326 for the seed, with its tests (The replay, below) |
| `zz_loadtest_pprof.go.txt` | The pprof listener a Dispatch tree without `cmd/dispatch/pprof.go` gets when `stack.sh` builds it from another commit |
| `commit-trigger.sql` | The commit-time trigger for the delivery latency from commit |
| `refs-sample-2026-10-27.json` | The reference seed's input: for each of 160 production issues sampled on 2026-10-27, the version count of every member of its references answer. 160 arrays of numbers, no issue key and no name. |
| `routes-2026-10-26-1719Z.txt` | The default route mix |
| `routes-conditional.txt` | The default route mix plus two `GET-IF` routes, the issue events and the comment list, for the warm conditional reads `route-cost` reports (Conditional reads, below) |
| `routes-spec-loop-2026-11-03.txt` | The spec loop's route mix: the seven routes of its driver's reads (Route mix, below) |
| `routes-spec-loop-sensitivity-2026-11-07.txt` | That mix with its two meaning searches served by the proposal's own comment listing, for INFRA-988's report (The sensitivity mix, below) |
| `routes-INFRA-7293.txt` | The route mix of [INFRA-7293](dispatch://INFRA-7293)'s read limits: each of its routes at its rate a second (The INFRA-7293 mix, below) |
| `routes-INFRA-7548.txt` | The route mix of [INFRA-7548](dispatch://INFRA-7548)'s issue list: each form of the issue list at its rate a second, with the encoding and the headers of the clients that send it (The INFRA-7548 mix, below) |
| `routes-INFRA-7548-v2-tenfold.txt` | The route mix of R7, the `/api/v2` issue list at ten times the data: each `/api/v2` form c-v2-tenfold names at 1 a second while it runs, read with a person's token as the reader who sees every project but the private one, the `changed_after`, `priority` and `advances` forms twice more, as `person-7`, who sees every project, and as the restricted reader, who sees one small project alone, and the `priority=none`, four-level and `priority=3` forms as the walk reader `person-11`, who sees the largest project alone, each paging through its whole answer; the plain, `ancestor=`, `changed_after=` and `key=` forms run throughout and every other form in one of three groups of 30 (`group=<n>`), which the issue list's Job's `v2-explain` mode explains and its `v2-tenfold` mode runs (The INFRA-7548 mix, below) |
| `routes-INFRA-7548-v2-tenfold.counts.sql` | The count by SQL of the issues each form of that mix keeps and its reader may read, with which the Job's `v2-tenfold` mode compares each page's `total` (The INFRA-7548 mix, below) |
| `routes-INFRA-7548-v1-tenfold.txt` | The route mix of the `/api/v1` issue list at ten times the data: each page and each whole list c-v1-tenfold names, read to its last byte, and the four slow readers of the window's last 5 minutes (The INFRA-7548 mix, below) |
| `routes-INFRA-7548-v1-tenfold.counts.sql` | The count by SQL of the issues each form of that mix lists, with which the Job's `v1-tenfold` mode judges each read, and the checks of the values the mix writes out (The INFRA-7548 mix, below) |
| `routes-INFRA-7548-v2-priority-gate.txt` | The query-plan gate's priority forms at ten times the data: `GET /api/v2/issues` and the largest project's route, each with `priority=none`, with every priority level (`priority=0` to `3` and `none`), with the four levels without `none` (`priority=0` to `3`), with `priority=3` and with `advances=none`, as c-v2-tenfold's three readers and as the walk reader `person-11`, whom the Tenfold seed lists on the largest project alone; a form the v2 mix names too is the same line there, and the `advances=none` forms are the gate's alone; the Job's `v2-explain` mode reads it after the v2 mix, and no step runs it (The issue list's checks in a Job, below) |
| `testdata/accesslog/` | Dispatch's access lines as the real systems wrote them, for `loadgen accesslog`'s tests: `production.txt`, one line of each shape from production's log, each host, caller, address and peer replaced by a placeholder; `issue-list-production.txt`, production's lines of the issue list in each size class and of `GET /api/v2/issues`, read the same way; `issue-list-new-shapes-json.txt`, the lines of each shape the request line gained for the issue list, which `TestTheRequestLineShapesForTheJudge` (`internal/dispatch/accesslog`) prints; `issue-list-new-shapes.txt`, the same lines in the text form of an older build; and `issue-list-advances-forms.txt`, the lines of four advances forms, which `TestTheRequestLineNamesTheAdvancesFormAndNoID` (`internal/dispatch/api`) writes under `ISSUE_LIST_CAPTURE_DIR` (The access-log report, below) |
| `testdata/changedafter/` | The `/api/v2` issue list's `changed_after` pages as a built server answered them, which `TestTheV2IssueFiltersAnswerOnABuiltServer` (`cmd/dispatch`) writes under `ISSUE_LIST_CAPTURE_DIR`, and the refusal of the filter by a build that does not take it, `base-refused.json`: the load client's cursor is tested on them |
| `testdata/continuation/` | What the continued lists' readers read, as the real systems wrote it: the pages and access lines that `TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServer` (`cmd/dispatch`) writes under `ISSUE_CONTINUATION_CAPTURE_DIR`; and the PostgreSQL counters and WAL bytes `capture-counters.sql` writes, `table-counters.tsv` and `pg-stat-wal.tsv` (The continuation cost run in a Job, below) |
| `testdata/heaponly/` | Two made-up `heap-only.json` in `heap_only_summary`'s shape, a base run and a head run, over which `heaponly_test.go` runs `job/issue-list-run.sh heap-only-judge` (The issue list's checks in a Job, below) |
| `testdata/rosterfront/sessions.json` | The stack's own listener's answer to `GET /v1/sessions?include=unresponsive` with three sessions, which `loadgen roster-front` clones its synthetic sessions from (The roster front, below) |
| `job/lists-run.sh`, `job/lists-job.yaml` | One run of INFRA-7293's read limits in a Kubernetes Job, and its manifest (The lists run in a Job, below) |
| `job/lists-run.test.sh` | The lists runner's quiet-box gate, route verdicts and log collection, tested with fake tools and a listener that writes its final line when stopped. |
| `job/issue-list-run.sh`, `job/issue-list-job.yaml` | Every heavy check of INFRA-7548's issue list in a Kubernetes Job, one mode a run (`load`, `heap-only`, `v2-explain`, `v2-tenfold`, `v1-tenfold`, `check-stream`, `v1-same`, `lint-counts`, `scale-tests`), the render of that Job, the submitter's `heap-only-judge` of c-heap-only's four runs, and its manifest (The issue list's checks in a Job, below) |
| `job/v2-tenfold-count-cap.patch` | c-v2-tenfold's second negative control: Dispatch's `/api/v2` issue list with its `total` capped at 1,000, applied to a scratch commit of the head and never merged (The issue list's checks in a Job, below) |
| `job/v2-tenfold-start-state.sh` | run-step.sh's `--before-window` script of the `v2-tenfold` mode: c-v2-tenfold's start state of `issues` before the probe and the warm-up, updates that change no value, read right after them and before any autovacuum (the judge's visibility recovery holds at least 50% of its heap pages not all-visible then), with each build's own settings of `issues` kept, or, with `ISSUE_LIST_V2_START_STATE=skip` on the base side alone, a reading of `issues` at that moment alone (`issue-list-run.sh`'s `v2-start-state` mode) |
| `job/continuation-run.sh`, `job/continuation-job.yaml`, `job/continuation-negative-control.patch` | The heavy checks of the continued `/api/v2` issue lists in a Kubernetes Job, one mode a run (`cost`, `negative-control`, `copy`), the render of that Job, the submitter's `bed` record of the run's node, claims, storage classes and the check of production's copy, its manifest, and the patch the negative control applies (The continuation cost run in a Job, below) |
| `routes-read-limits.txt` | The judged mix: each route at ten times its baseline, or at 1 request/s where that gives fewer than 1,000 requests in 30 minutes (The read-limits run, below). |
| `routes-polls.txt` | The polls run's route mix: the question map and the answers poll at ten times production's mean rates (The polls run, below) |
| `stack.sh` | The local stack: `setup`, `start`, `seed`, `reset` (and `reset --replay`), `restart-dispatch`, `cold-restart` (a buffer-cold restart of Dispatch and Postgres), `pg-statements` (statement statistics), `stop`, `status`, `build-info`, `loadgen`, `replay-seed-patch-check`, `replay-seed`, which seeds the LINUX replay, runs `replay-check-seed` and dumps the database only when it passed, and the replay's `replay-manifest`, `replay-get` and `replay-prepare` |
| `replay.sh` | The LINUX replay's `stack.sh` commands, sourced by it: `replay-seed-patch-check`, `replay-seed`, `replay-manifest`, `replay-get`, `replay-prepare` and the `reset --replay` that resets from a prepared template |
| `run-step.sh` | The one command for a named step |
| `run-series.sh` | The series of six steps, 0.25x to 10x |
| `read-limits.sh` | Prepare the census seed, run the judged read step and write its reports (The read-limits run, below). |
| `polls-limits.sh` | The polls' limits at a base and a head commit on one seed, and the negative control (The polls run, below) |
| `polls-check.sh` | The polls steps' `--before-window` check: the poll fixtures' counts in the database that takes the load (The polls run, below) |
| `restart-step.sh` | One step whose listener is killed in the middle of the window, and its report (The listener restart, below) |
| `common.sh` | What the step scripts share, sourced by each: the `LOADTEST_ROOT`, `LOADTEST_SRC` and `LOADTEST_DISPATCH_SRC` paths, the run lock (One run at a time, below), and the setup, start, seed and migration check before a step. The CPU lists' checks (`check_cpu_lists`, which settles the generator's list against the pod's CPU quota with `generator_cpus`, `quota_cpus` and `cpu_quota`, and `check_cpu_affinity`, whose verdict that the pin binds is kept in `$LOADTEST_ROOT/affinity.json` for the rest of the boot; Environment, below), the server list's CPU count (`server_cpu_count`), Dispatch's `GOMAXPROCS` and its refusal (`gomaxprocs`), the refusal a step's `meta.json` gives (`gomaxprocs_refusal`), the wait for a step's window, which a step that ends without one ends at once with its not-run record (`wait_for_window`, `not_run_record`, `window_start`; Acting at a moment of the window, below), and the quiet-box gate before a step (`wait_for_quiet_box`, which reads the box with `box_busy_reading`; A quiet box before each step, Environment, below). The seed's writes in their order (`seed_writes`, with `run_dispatch_seed` and `dispatch_seed_tree` for `--corpus dispatch-seed`, and the corpora `--corpus` takes, `SEED_CORPORA`: `dispatch-seed`, `issue-lists` and `issue-list-scale`; The seed, below). Also the replay's download and verify of the manifest's parts, file artifacts of `LOADTEST_REPLAY_ISSUE` (`replay_fetch_parts`, `replay_get_bundle`), which `stack.sh replay-get` and `cluster/cluster.sh replay-prepare` both call, and the refusal of a selected commit's export whose `go.mod`, the one `go` would build `packages/envoy` with, is missing or resolves outside the export, or whose `go.sum` beside that `go.mod` is present but resolves outside the export or to no regular file (`in_tree_go_module`), which `stack.sh` and `cluster/cluster.sh` check before they build a commit |
| `cmd/webhook-corpus/` | The signed webhook input generator and its `mix` subcommand. It writes 10,000 mixed GitHub/Slack deliveries plus check-run minute templates and a 604,604,194-byte CI-lane volume. Its [README](cmd/webhook-corpus/README.md) gives fixture paths, flags, phase selection and 61-minute replay rules, schema inventory and exclusions, named tests, staging and read-back verification. The committed mix is provisional. An action-labelled session-listener capture is committed, and the production reading remains to be taken. |
| `*_test.go` | Unit tests, conditional reads, route-cost reporting and the credential and private-name protection tests among them. They need no NATS, and no Postgres but the tests that read `DISPATCH_TEST_DATABASE_URL` or `LEGION_TEST_PG_DSN`, and the test of the continuation run's copy mode, which starts a PostgreSQL 18 of its own; the two that read Production's corpus also skip without `DISPATCH_ISSUE_LIST_SCALE_TESTS=1`, which the Job's `scale-tests` mode sets and CI never does; `heaponly_test.go` runs `job/issue-list-run.sh` with `bash` and `jq`: `cd packages/envoy && go test -tags testhooks ./loadtest/`, but for the three files that only Bazel builds |
| `testdata/opendocs/` | Captured, scrubbed fixtures used by credential and private-name protection checks: Cloud Logging and Cloud Monitoring pages and an artifact answer. Its `README.md` gives the capture commands and what the scrub replaced. |
| `seed_asks*_test.go`, `read_limits*_test.go`, `listener_census_test.go` | Tests of the read-limits run: its censuses, its mix, its seed and its verdict |
| `testdata/route-cost/` | The `route-cost` tests' fixtures: access lines of a real stack step on the synthetic seed, priming's 304s among them, the fields of its `meta.json` the reducer reads, a priming window drawn around the real lines, and expected rows computed apart from the reducer; its `README.md` gives the capture, the selection and the versions. |
| `stack.test.sh` | The stack's migration, startup, readiness, seed-reuse and replay-manifest checks, and the shell readers of Dispatch build records, using fake Dispatch, Postgres, NATS and curl. |
| `cluster/cluster.sh` | The load test on a full-size copy in a Kubernetes namespace (Running on a cluster copy, below) |
| `cluster/manifests/` | The copy's templates: `postgres.yaml`, `dispatch.yaml`, `listener.yaml`, `oidc-issuer.yaml` (the copy's own token issuer, Dispatch's identity at the copy's listener, below), `runner.yaml`, `secrets.yaml.tmpl`, and `nats.yaml`, the committed render of chart `nats/nats` 2.15.1 |
| `cluster/manifests/drive.yaml` | The Job the open-documents drive runs in on the cluster copy: one pod of 4 CPUs and 8Gi, apart from the runner (Open documents, below) |
| `cluster/render-nats.sh`, `cluster/nats-values.yaml`, `cluster/nats-2.15.1.tgz` | The render of `manifests/nats.yaml` from the chart's archive, vendored here so that no render downloads it and checked against its published sha256 before helm reads it, and from its values, with every image pinned by digest |
| `cluster/replay-residual.md` | What the replay on the copy does not reproduce: `loadgen codepaths -residual-notes` lists it under each replay's residual |
| `cluster/cluster.test.sh` | The test of `cluster.sh`. It fakes `kubectl`, `gh`, `curl`, `go`, `git`, `uv`, `dispatch`, `hostname` and `sleep` and needs no cluster: `cd packages/envoy && bash loadtest/cluster/cluster.test.sh <part>`. The `render` part runs the real `helm`; `module-archives` and `stored-order-overlays` build fixture commits with the real `git` and `go`, and `stored-order-overlays` needs `python3` 3.9 or later too. From `packages/envoy`, `bash loadtest/cluster/cluster.test.sh --parts` lists `refusals`, `path`, `typing`, `open-docs`, `units`, `daemons`, `waits`, `render`, `module-archives`, `stored-order-overlays`, `replicas`, `roll`, `outage` and `counts`. With no part or an unknown one, the harness exits 2. To run every part, each alone, and fail if any part fails, run from `packages/envoy`: `rc=0; for p in $(bash loadtest/cluster/cluster.test.sh --parts); do bash loadtest/cluster/cluster.test.sh "$p" \|\| rc=1; done; [ "$rc" = 0 ]` |
| `vm/vm.sh` | The load test on the deployment of virtual machines (Running on the deployment, below) |
| `vm/sample.sh` | The sampler that runs on a load-test VM: one reading per watched container from its cgroup v2 files, and one for the machine from `/proc`, every `-i` seconds. `loadgen vm-sample` embeds it and sends it on ssh's standard input, so a VM needs nothing installed. |
| `vm/vm.test.sh` | Credential and private-name protection tests of `vm.sh`. It fakes `ssh`, `docker`, `curl`, `psql`, `nc`, `loadgen`, `sleep` and the profiling tunnel's `ssh -N -L`, and needs no VM, no instance and no network. It runs in parts: `bash loadtest/vm/vm.test.sh --parts` prints them, and `bash loadtest/vm/vm.test.sh` with no part prints the loop that runs them all, each alone. A part runs the shared setup and its own cases in a temporary directory of its own, so parts can run beside each other: `cd packages/envoy && bash loadtest/vm/vm.test.sh <part>` |

This loop runs every retained protection part of `vm/vm.test.sh`, each alone, and fails when any
part fails. The subshell keeps its `exit` from ending your shell.

```sh
cd packages/envoy && (rc=0; for p in $(bash loadtest/vm/vm.test.sh --parts); do bash loadtest/vm/vm.test.sh "$p" || rc=1; done; exit "$rc")
```

## Requirements

- A Linux machine with 2 vCPUs, the shape of a Legion issue pod. The root report ran on such a
  pod: `nproc` 2, 19 GiB of memory, a gVisor sandbox. The samplers read `/proc`, so the harness
  runs on Linux only.
- No other heavy work on the machine during a step. `meta.json` records `box_busy_before`: the
  share of the box's CPU time that was busy over 5 s just before the step, from two `/proc/stat`
  reads. `run-step.sh` takes it before its reset, while Dispatch is stopped and the rest of the
  stack is idle (`loadgen box-busy`), so Dispatch's own start-up work is not in it; an idle box
  reads 0%. When it is above 10%, `run.log` warns that another process on the machine uses CPU; before it, `run-step.sh` waits for a box at most 10% busy and refuses the step when the box stays busier (A quiet box before each step, Environment, below). The
  load average proves nothing here: on gVisor `/proc/loadavg` always reads 0.00. Each Legion role
  runs in its own PID namespace, so the processes of other roles in the same pod are invisible to
  `ps` and to the sampler, but their CPU shows in this number.
- One run at a time on a `LOADTEST_ROOT` (One run at a time, below).
- The Go toolchain (`go`). `stack.sh setup` builds the binaries and `nats-server` with it.
  `loadgen tables` uses `go tool pprof`.
- A native PostgreSQL 18 installation with `postgres`, `initdb`, `pg_config`, `psql`, `pg_dump` and `pg_restore` in one bin directory.
  The default is `/usr/lib/postgresql/18/bin`, as in the worker and browser images.
  Another installed PostgreSQL 18 can be selected with `LOADTEST_PG_BINDIR`.
  Its extension directory must supply `vector`, contrib `btree_gin`, and `pg_textsearch` with default version **1.5.1**.
  With `LOADTEST_PG_STAT_STATEMENTS=1`, for the read-limits run, it must supply contrib `pg_stat_statements` too.
  `setup` checks their control files and shared libraries through that installation's own `pg_config`.
  It also checks `pg_textsearch--1.5.1.sql`.
  The worker image recipe is `packages/daemon/docker/worker.Dockerfile`.
  On another machine, install these server, client and extension files before setup.
  The harness installs or modifies none of them.
  It needs no Docker, Python, `uv`, extension compiler or wheel.
- `jq`, `curl` and `flock` (util-linux), and `taskset` (util-linux) when a CPU list is set
  (Environment, below).
- `find` from GNU findutils 4.9+ (for `-files0-from`), to identify processes holding a port.
- `git` is optional. Without it, `meta.json` and `seed.meta.json` record the build commit as
  `unknown`.
- Disk space under `LOADTEST_ROOT`. In the historical PostgreSQL 16.2 runs, each step directory held 20-25 MB, most
  of it `heap.txt`, and the Postgres data directory held about 520 MB: the seed template and the
  step's copy of it. These sizes are not PostgreSQL 18 measurements.

### Existing roots

Do not start PostgreSQL 18 on an existing PostgreSQL 16 data directory.
`setup`, `start` and database commands refuse an incompatible data major, recorded version or binary directory before they change the stack.
They do not delete or reinitialize the data.
`stop` and `status` still recognize a running old server by its recorded executable.
For a root without `pg_bindir`, they recognize the old wheel's executable path for process cleanup only.
They do not require that executable to remain installed.

Prefer a fresh root and reseed it:

```bash
# Preserve the old root. Stop its processes by their recorded pids.
LOADTEST_ROOT=/path/to/old-root packages/envoy/loadtest/stack.sh stop

# Choose a new, unused path. The old data and results remain unchanged.
export LOADTEST_ROOT=/path/to/new-pg18-root
packages/envoy/loadtest/stack.sh setup
packages/envoy/loadtest/stack.sh start
packages/envoy/loadtest/stack.sh seed
```

For data that must be retained, use PostgreSQL's logical dump/restore upgrade procedure into a separate, initialized PostgreSQL 18 root.
Run the old server with its matching binaries only for the export.
Use the new installation's `pg_dump` and `pg_restore` for the logical transfer.
Keep the old root until the new databases and their seed/replay records have been verified.
Do not copy a PostgreSQL 16 data directory or stale seed/replay metadata into the new root.

### Environment

| Variable | Default | What it sets |
| --- | --- | --- |
| `LOADTEST_ROOT` | `${TMPDIR:-/tmp}/dispatch-loadtest` | The directory that holds all the stack's state, binaries and step output. On a Legion pod, `$TMPDIR` is `/legion/scratch/tmp`, the issue's volume. |
| `LOADTEST_SRC` | The checkout that holds the script | The checkout that `stack.sh setup` builds `envoy-listener` and `loadgen` from, and `envoy-dispatch` unless `LOADTEST_DISPATCH_SRC` or `LOADTEST_DISPATCH_COMMIT` names another. |
| `LOADTEST_DISPATCH_SRC` | `LOADTEST_SRC` | The checkout that `stack.sh setup` builds `envoy-dispatch` from. It need not hold this package (Before and after across commits, below). `build-info`, `meta.json` and `seed.meta.json` record its commit. |
| `LOADTEST_PG_BINDIR` | `stack.json`'s `pg_bindir`, else `/usr/lib/postgresql/18/bin` | A native PostgreSQL 18 bin directory with the server, clients and required extensions. `setup` records its physical path as `pg_bindir` and its server version as `postgres_version`. Later setup/start/reset/replay and shared SQL calls reuse it with the override unset. A conflicting override is refused. No wheel or system-client fallback is used. |
| `LOADTEST_PG_LOCALE` | `stack.json`'s `pg_locale`, else `C` | The libc locale `setup`'s `initdb` makes the cluster in, with encoding UTF8: `C`, `POSIX` or `<language>_<territory>.UTF-8`. `setup` compiles a locale other than `C` and `POSIX` with `localedef` into `$LOADTEST_ROOT/locale`, which `LOCPATH` names to `initdb` and to each start of Postgres, so the image need not list it, and it stops when `localedef` cannot. `setup` records it as `pg_locale`; later commands reuse it with the variable unset, refuse another on a root that holds data, and `start` refuses a cluster whose `template1` is in another. Production's database is in libc `en_US.UTF8`, where a sort of text in the database's collation calls `strcoll`; the issue list's Job (`job/issue-list-run.sh`) sets `en_US.UTF-8`. |
| `LOADTEST_PG_PORT` | `B + 10k` | The Postgres port. |
| `LOADTEST_PROXY_PORT` | `B + 1 + 10k` | The latency proxy port. |
| `LOADTEST_PROXY_STATS_PORT` | `B + 8 + 10k` | The latency proxy's wire-count port (`GET /stats`, Document rooms, below). |
| `LOADTEST_NATS_PORT` | `B + 2 + 10k` | The NATS client port. |
| `LOADTEST_NATS_MONITOR_PORT` | `B + 3 + 10k` | The NATS monitoring port (`/varz`). |
| `LOADTEST_LISTENER_PORT` | `B + 4 + 10k` | The Envoy listener port. |
| `LOADTEST_DISPATCH_PORT` | `B + 5 + 10k` | The Dispatch HTTP port. |
| `LOADTEST_PPROF_PORT` | `B + 6 + 10k` | The Dispatch pprof port (`DISPATCH_PPROF_PORT`). |
| `LOADTEST_METRICS_PORT` | `B + 7 + 10k` | The port the 5 s sampler scrapes for #2402's `/metrics` listener. The stack still sets `DISPATCH_METRICS_ADDR=127.0.0.1:<port>` on the legacy startup path. This tree's Dispatch does not listen there (Pools and admission, below): it reads no `DISPATCH_METRICS_ADDR` and serves `/metrics` on its own HTTP port (`cmd/dispatch` `dispatchHandler`), where `polls-limits.sh` reads it (The polls run, below). |
| `LOADTEST_ENVOY_PROXY_PORT` | `B + 9 + 10k` | The port of `envoy_proxy`, the latency proxy in front of the listener (`--envoy-rtt`). |
| `LOADTEST_PROXY_RTT` | `1ms` | The round trip that the proxy adds, as a Go duration. Read when the proxy starts. |
| `LOADTEST_PG_DIRECT` | unset (`1` for a `--replay` step) | `1` connects Dispatch to Postgres directly, without the proxy. Read when Dispatch starts, so set it on `run-step.sh`. `stack.json` and `meta.json` record it as `pg_direct`. |
| `LOADTEST_PG_STAT_STATEMENTS` | unset | `1` makes `setup` and `start` require contrib `pg_stat_statements` of the native installation, and `start` preload it, for `stack.sh pg-statements` and the read-limits run. |
| `LOADTEST_LISTENER_CENSUS` | unset | Counts-only listener census file. `stack.sh loadgen` passes it as the default for `loadgen run -listener-census`. |
| `LOADTEST_ENVOY_RTT` | unset | A Go duration: Dispatch's `ENVOY_URL` goes through `envoy_proxy` with that round trip. Read when `stack.sh reset` starts Dispatch. `run-step.sh` sets it from `--envoy-rtt` and clears it otherwise. `stack.json` and `meta.json` record it as `envoy_rtt`. |
| `LOADTEST_DISPATCH_COMMIT` | unset | `stack.sh setup` builds `envoy-dispatch` alone from that commit of `LOADTEST_SRC`, ahead of `LOADTEST_DISPATCH_SRC` (`run-step.sh --replay --dispatch-commit`). |
| `LOADTEST_DISPATCH_ENV` | unset | A file of `NAME=value` lines appended to Dispatch's environment when `stack.sh` starts it, which is how the spec loop's stack points Dispatch at `loadgen stub-embed` (The embedding gate and the stub embedder, below), and how a lists run points its `ENVOY_URL` at `loadgen roster-front` (The roster front, below): a line that names a variable `stack.sh` sets too wins, as `env` takes the later of two. A line that is not `NAME=value`, and a file that cannot be read, are refused naming the file. It is a file rather than a variable so a key never reaches another process's argv or environment listing. |
| `LOADTEST_GOMAXPROCS` | the number of CPUs in `LOADTEST_SERVER_CPUS` when that is set, else nproc | Dispatch's `GOMAXPROCS` (`run-step.sh --replay --gomaxprocs`), which `stack.sh` sets in Dispatch's environment. An explicit `GOMAXPROCS` overrides Go's own default, which since Go 1.25 follows the CPU affinity mask and the cgroup quota. The unpinned shell's nproc gave Dispatch `GOMAXPROCS` values of 32 and 48 when it was pinned to two CPUs. #2402's server change sizes admission lanes by `runtime.GOMAXPROCS`; this tree's Dispatch has no such lanes. With the server list set, `GOMAXPROCS` is the list's CPU count, each CPU counted once (`common.sh` `gomaxprocs`), and a value that differs from that count is refused, naming both numbers, before anything starts (`run-step.sh`, `run-series.sh`, and every `stack.sh` command that starts Dispatch). `meta.json` records the `GOMAXPROCS` Dispatch runs with, read back from its process, beside `server_cpus` and `server_cpu_count`, and a step where it is not that count is refused before its window opens (The step directory, below). |
| `LOADTEST_REPLAY_ISSUE` | unset | The issue the replay's bundle and seed parts are file artifacts of. `stack.sh replay-get` and a `run-step.sh --replay` step require it and refuse before they start without it; the manifest names no issue. To find it, search Dispatch for the bundle parts' name before `.tar.zst` (the manifest's `bundle.parts[].file`; for this manifest, `dispatch search --query 'linux-replay-2026-10-26'`): among the hits is that issue's comment naming the parts. A search for the manifest's file name does not find it. |
| `DISPATCH_URL`, `DISPATCH_TOKEN_FILE` | unset | Read by `stack.sh replay-get` alone, in its own shell, to download the replay's parts. |
| `LOADTEST_NO_RESUME` | unset | `1`, under consumer delivery, leaves the resume point out of every registration's `delivery`, as a plugin sends that never wrote a frame. `stack.sh loadgen` passes it to `loadgen run`. |
| `LOADTEST_SERVER_CPUS` | unset | A CPU list as `taskset -c` reads it (`0`, `0-3`, `0,2`): `stack.sh` starts Postgres, the latency proxy, NATS, the listener, `envoy_proxy` and Dispatch under `taskset -c` this list, on every start, restart and reset, and `restart-step.sh` restarts its listener on it, and Dispatch's `GOMAXPROCS` is its CPU count (`LOADTEST_GOMAXPROCS`, above). Unset pins nothing. `summary.json` records it as `config.server_cpus`, and `meta.json` as `server_cpus`, with its CPU count, `server_cpu_count`. |
| `LOADTEST_GENERATOR_CPUS` | unset | A CPU list for the generator, or `auto`: every `stack.sh loadgen`, `loadgen run` and its samplers among them, runs under `taskset -c` this list; beside `LOADTEST_SERVER_CPUS` under a pod CPU quota, `auto` and an unset list are the CPUs the quota leaves the generator, and a list too wide for the quota is refused (The pod's CPU quota, below), and otherwise unset pins nothing. `summary.json` records the list the generator ran on as `config.generator_cpus`, and `meta.json` as `generator_cpus`. |
| `LOADTEST_MAX_BUSY_BEFORE` | `0.10` | The busiest the box may be for a step to start, as a fraction of its CPU time over 5 s (`loadgen box-busy`, the measure of `meta.json`'s `box_busy_before`): `run-step.sh` waits for a box above it to go quiet and refuses the step when it has not once its pauses add up to `LOADTEST_QUIET_WAIT` (A quiet box before each step, below); `1` lets every reading through. |
| `LOADTEST_QUIET_WAIT` | `900` (15 minutes) | How long `run-step.sh` pauses, in whole seconds, while it waits for a box above `LOADTEST_MAX_BUSY_BEFORE` to go quiet before a step: it reads the box again every 30 s until its pauses add up to this, and each reading takes its own 5 s besides, so a box that stays busy holds a step about 17.5 minutes at the default; `0` reads it once and refuses a busy box at once. |

Every process listens on `127.0.0.1`. The default ports follow `LOADTEST_ROOT`: the root's block
`k` is the first 8 hex digits of the sha256 of its physical path, modulo 200, and each port is
`B + 10k` plus the offset above, so every port lies between `B` and `B + 1999` and no two ports of
a root meet. `B` keeps every port below the machine's ephemeral range, from which the kernel takes
the source port of every outgoing connection, so no connection of the stack can take a stack port
before its process binds it. `B` is 10000 when the range starts at 12000 or above, as Linux's
default (32768-60999) and a gVisor pod's (16000-65535) do, so the ports lie between 10000 and
11999. Otherwise it is the 2000 ports just below the range. When the range starts too low to leave
2000 ports above 1023, `stack.sh setup` refuses and names both ranges, unless every
`LOADTEST_*_PORT` is set. The block is a hash, not a reservation: two roots land in one block about
1 pair in 200, and then they hold the same 10 ports. Two Legion roles of one pod, each with its own
`LOADTEST_ROOT`, therefore almost always run a stack each with no port variable set; on a collision
`stack.sh start` refuses the second stack (`check_port`, so no stack is ever shared) and the
refusal names the block and the remedies: set the `LOADTEST_*_PORT` variables, or move to another
`LOADTEST_ROOT`, which picks another block with probability 199/200. Each `LOADTEST_*_PORT`
overrides its own port, and `stack.json` keeps the port a `setup` recorded; a port that is not
this root's block default any more is refused without the block explanation, which would name a
block that has nothing to do with the port in use.

The block lies below the ephemeral port range, the ports the kernel hands to outbound
connections: on the Legion pods that range is 16000-65535
(`/proc/sys/net/ipv4/ip_local_port_range`), and the base was 15000 until a root whose block ran
to 16257 lost its Dispatch port to one of the load generator's own connections between steps -
`bind: address already in use`, twice. 10000 also clears the thousand ports the NATS test rig's
gates take just under that range (`internal/testnats`). `stack.sh setup` moves a port `stack.json`
recorded inside the machine's range to the root's default below it, and refuses a port a
`LOADTEST_*_PORT` sets inside it (`check_ephemeral_ports`, which reads that file and passes
everything when it cannot), naming the range, each port inside it and the variable that moves it.
`stack.sh start` refuses a port inside the range (`check_port`), so a `stack.json` written under
the old base is caught there until a `setup` moves it.

`stack.sh setup` writes the ports into `$LOADTEST_ROOT/stack.json`, and `stack.sh status` prints
them with the path of that file. A later `setup` keeps the ports the file records and moves only
those whose variable the environment sets and those inside the ephemeral range, and it refuses to
move or drop a port while a stack process runs. It adds a port that `stack.json` lacks even then:
a `stack.json` written before `ports.metrics` existed gets it at the next `setup`, while the stack
keeps running. `start` refuses a port that another process holds: it names the process when this
PID namespace can see it, and says that it cannot see one when another Legion role of the pod, in
its own PID namespace, holds the port.

Every stack process starts under `env -i` with an explicit environment. The `DISPATCH_URL`,
`ENVOY_URL`, `ENVOY_NATS_URL`, `AWS_*`, `HOME` and `XDG_*` of your shell never reach the stack or
`loadgen`. The stack's `HOME` is `$LOADTEST_ROOT/home`. Dispatch keeps its signing key there, so
the key stays the same across steps. `stack.sh` stops each process by the pid in its pidfile
(`$LOADTEST_ROOT/run/<name>.pid`), never by name.

**CPU pinning.**
On one box the generator and the server side share the CPUs, so a box that stalls one stalls the other, and a generator that runs late then sends a burst (The set-aside rule, below).
`LOADTEST_SERVER_CPUS` and `LOADTEST_GENERATOR_CPUS` hold the two sides to CPUs of their own.
Both are empty by default, and then nothing is pinned and nothing changes.
When either is set, `run-step.sh`, `run-series.sh` and `restart-step.sh` refuse, before anything starts:

- a list `taskset` refuses (a CPU the box lacks, or no list at all), naming the variable, the list
  and `taskset`'s own words; every `stack.sh` command but `stop`, `status` and `build-info` refuses
  it too;
- two lists that share a CPU, naming both lists and the CPUs they share;
- a generator list that, with the server list, asks for more CPUs than the pod's CPU quota, naming the quota, both lists and the list `auto` gives, and `LOADTEST_GENERATOR_CPUS=auto` without the server list (The pod's CPU quota, below).
  Every `stack.sh` command but `stop`, `status` and `build-info` refuses them too;
- a `LOADTEST_GOMAXPROCS` (`run-step.sh --replay --gomaxprocs`) that differs from the server list's
  CPU count, naming both numbers: a Dispatch pinned to N CPUs with M processors is not the bed any
  reading names (Environment, above). Every `stack.sh` command that starts Dispatch (`seed`,
  `reset`, `restart-dispatch`, `replay-seed`, `replay-prepare`) refuses it too, before it stops
  anything;
- a runtime that records the pin and does not enforce it.
  Two busy loops pinned to the first CPU of the server list (else the generator's) are timed against the same two unpinned.
  A pin that binds holds both on one CPU and makes them about twice as slow, so a pinned pair less than 1.6 times as slow fails the try (`AFFINITY_MIN_SLOWDOWN`).
  The check tries three times (`AFFINITY_TRIES`), and refuses only when no try reaches 1.6x, naming every try's two times and, when `/proc/version` or `dmesg` shows it, the runtime.
  gVisor, the sandbox of a Legion pod, sets the mask and ignores it (9.0 s pinned against 8.5 s unpinned), so no try reaches the bar there; the pinned reading is for a runtime that binds, such as runc.
  A box still busy with what an earlier step left pulls a pin that binds short of the bar (a runc bed after a 10x step: 1.39 s against 1.13 s, 1.23x), which the next try can clear.
  A verdict that the pin binds is kept in `$LOADTEST_ROOT/affinity.json`, with its times, every try, the CPU and the boot it was measured on (`/proc/sys/kernel/random/boot_id`).
  A later step of the same boot takes it, says so, and measures nothing, since whether the runtime enforces the mask does not change while the kernel runs; a boot whose id differs or cannot be read measures again.
  A verdict that the pin does not bind is never kept.

**The pod's CPU quota.**
`taskset` pins a process to CPUs and reserves none of them: where the pod's CPU limit is a CFS quota (a Job's `limits: {cpu: "8"}`), CFS throttles every process of the pod once together they pass the quota, and a pinned server side is throttled with the rest.
In INFRA-592's tester round 40 the head steps peaked at 3.3 to 3.4 cores against round 39's 2.8, with `loadgen` at 1.4 to 1.5 against 0.8, and one sample showed `loadgen` at 12.88 cores in a pod of an 8-CPU quota, while neither the quota nor the throttling was recorded.
So `common.sh` reads the quota (`cpu_quota`, `quota_cpus`): cgroup v2's `/sys/fs/cgroup/cpu.max`, where `max <period>` is no quota, else cgroup v1's `cpu/cpu.cfs_quota_us` over `cpu/cpu.cfs_period_us`, where `-1` is none, in whole CPUs rounded down.
Beside `LOADTEST_SERVER_CPUS` under a quota, `LOADTEST_GENERATOR_CPUS=auto` and an unset list are the pod's lowest CPUs outside the server list (`cpuset.cpus.effective`, else the shell's own affinity), as many as the quota's whole CPUs less the server list's count and at least one, so the two lists together ask for no more than the quota: a quota of 8 beside `LOADTEST_SERVER_CPUS=0,1` on a 14-CPU node gives `2,3,4,5,6,7`, which the script names.
A list given whose CPUs and the server list's add up to more than the quota is refused before anything starts, naming the quota, both lists and the list `auto` gives, since such a list lets CFS throttle the pinned server; when the server list alone fills the quota, a list of one CPU, as `auto` gives, passes.
So a Job that gives the generator every other CPU of its cpuset (`2-13` on a 14-CPU node under an 8-CPU quota) is refused, and it leaves the list unset or sets `auto` instead.
Without a quota an unset or given list stands as it is, and `auto` is every CPU of the pod outside the server list; `auto` without the server list is refused.
`check_cpu_lists` settles the list once, in the first script of a run (`run-step.sh`, `run-series.sh`, `restart-step.sh`, which checks the lists before its lock as `run-series.sh` does, or a `stack.sh` command run on its own), and exports it, so every `stack.sh loadgen` runs on it, a later check takes it as given, and `loadgen run` records it in `summary.json` (`config.generator_cpus`) and `meta.json` (`generator_cpus`), beside `meta.json`'s `cpu_quota` (the text `cpu.max` holds, or cgroup v1's two numbers as `<quota> <period>`) and `quota_cpus`, which are those of the pod `loadgen run` runs in.

**Throttling.**
Each step reads the `cpu.stat` of the pod `loadgen run` runs in at the window's start and at its end: cgroup v2's `nr_throttled` and `throttled_usec`, else cgroup v1's `nr_throttled` and `throttled_time` (nanoseconds).
`summary.json` keeps the difference over the window as `resources.cpu_throttled_periods` and `resources.cpu_throttled_ms`, and the Resources table shows the two (`pod CPU throttled periods / ms`, The tables, below); a step that read no `cpu.stat` records `null` there, never 0.
On the local stack that pod is the server's too, and a pinned server is throttled with the rest of the pod whenever the pod's processes together pass its quota, so a reading of the bed is read only where that throttling is zero or named beside it.
On a cluster copy (Running on a cluster copy, below) `loadgen run` runs in the runner pod, so the two figures, and `meta.json`'s `cpu_quota` and `quota_cpus`, are the runner's alone, and Dispatch's throttling is `cgroup.json`'s `throttled_s`.

**A quiet box before each step.**
A step whose box is busy with other work before it starts measures the box, not Dispatch: that work is in every reading the step takes.
The other roles of a Legion pod show in `/proc/stat`, and where `/proc/stat` is the node's, as a runc pod's is, so do the node's other pods.
A stress step on a node 40 to 43% busy before it (`box_busy_before` 0.40 to 0.43, against 0.005 on a quiet node) degraded in every arm, and its readings had to be set aside by hand.
So after the lock and the stack, while Dispatch is stopped, `run-step.sh` reads the box with `loadgen box-busy`, the 5 s `/proc/stat` measure of `box_busy_before` (`common.sh` `wait_for_quiet_box`).
A reading at or under `LOADTEST_MAX_BUSY_BEFORE` (default `0.10`) starts the step at once.
Above it, the step says so and waits for the box to go quiet, reading it again every 30 s until its pauses add up to `LOADTEST_QUIET_WAIT` seconds (default 900, 15 minutes); the first reading at or under the bar starts the step.
`loadgen run` gets every reading and the bar, and `meta.json` keeps them as `box_busy_gate` (the reading the step started on), `box_busy_gate_readings` and `box_busy_gate_max`, beside the step's own `box_busy_before`, which is still read after the gate, just before the reset.
A box still above the bar once the wait is over refuses the step before its reset, and its not-run record (Run one step, below) carries every reading (`box_busy_gate_readings`), the bar (`box_busy_gate_max`) and the wait (`box_busy_gate_wait_s`).
`LOADTEST_MAX_BUSY_BEFORE=1` lets every reading through.

The server side runs on one list: `stack.sh` records it in `stack.json` (`server_cpus`) as its
processes start, and refuses to start one on another list while any of them still runs, since a
reset restarts Dispatch, NATS and the listener but leaves Postgres and the proxy running. `stack.sh
stop`, then a start on the new list, moves it.

Each step's `meta.json` records the `GOMAXPROCS` Dispatch runs with, read back from the running
process's `/proc/<pid>/environ` and not from the variable the script set. This tree's Dispatch
does not expose `GOMAXPROCS` on its API port's `/metrics` or its pprof listener. The Go metrics
in #2402's server change do not expose it either. Dispatch never sets `GOMAXPROCS` itself, so
the value its runtime read from its environment at start is the one it runs with. This appears
beside the server list (`server_cpus`) and its CPU count (`server_cpu_count`, which `stack.sh
loadgen` passes to `loadgen` as `LOADTEST_SERVER_CPU_COUNT`). With the list set, `loadgen run`
refuses a step whose recorded `GOMAXPROCS` is not that count, or could not be read, right after it
writes `meta.json` and before the window opens: it exits 1 with `loadgen run: refused before the
window: Dispatch runs with GOMAXPROCS M (...) and is pinned to LOADTEST_SERVER_CPUS='L', N CPUs: a
Dispatch pinned to N CPUs with GOMAXPROCS M is not the bed any reading names`, and `run-step.sh`
says so first: `STEP <name> IS REFUSED before its window opened, so nothing was measured: ...`.

## Run one step

```bash
packages/envoy/loadtest/run-step.sh <name> --events <per s> --sessions <n> --requests <per s> \
  [--duration 180s] [--warmup 30s] [--grace 20s] [--event-mix <preset or kind=w,...>] \
  [--route-mix <file>] [--human 0.1] [--live <n>] [--rng-seed 1] [--xact-interval 10ms] \
  [--readers <file>] [--preflight <command>] [--before-generators <command>] \
  [--heap-samples] [--out <dir>] \
  [--schedule <factor>x:<duration>,...] [--recovery-ref-p99 <ms>] \
  [--live-resume 0|1] [--live-stale <n>] [--restart-at <duration>] \
  [--mention-frac <0..1>] [--mentions <n>] [--envoy-rtt <duration>] \
  [--editors 0] [--editor-rate 2] [--editor-docs 10] [--before-window <script>] [--probe]
```

A replay step takes `--replay` and the replay's flags instead (The replay, below).

Example, the 1x step of the root report:

```bash
packages/envoy/loadtest/run-step.sh step-1x --events 4 --sessions 400 --requests 60
```

The step name comes first.
It holds at most 184 ASCII letters, digits, `.`, `_` and `-`.
`loadgen run -name` and its default from the output directory have the same bound.
That leaves room in Dispatch's 256-byte access-log field for the largest uint64 sequence and the longest user-agent tag without losing the request's join or conditional mode.
Every flag takes a value but `--heap-samples`, `--probe` and `--replay`, which take none.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--events` | required | Writes per second. `0` sends no writes. With `--schedule`, the 1x rate. |
| `--sessions` | required | Simulated sessions, 1 or more. A schedule does not change it. |
| `--requests` | required | GET requests per second. `0` sends no requests. With `--schedule`, the 1x rate. |
| `--duration` | `180s` | The measured window. More than 0. With `--schedule`, the schedule's total; a `--duration` given must equal it, or `loadgen run` refuses the step. |
| `--warmup` | `30s` | Load before the window. Nothing in it is counted. It runs at 1x under a schedule. |
| `--group-warmup` | `0s` | Only with a `--route-mix` whose rows run in groups (Route mix, below): each group's warm-up, at most `--warmup`. The groups run one after another, each for its warm-up and then its judged minutes, group 1's warm-up the last of `--warmup`; the window runs from group 1's judged start to the last group's judged end, so each group's judged minutes are `--duration` less the later groups' warm-ups, over the groups. A row of a group runs in its group's span alone, a row with no group throughout, and no request of a warm-up is counted. |
| `--grace` | `20s` | The wait for late receipts after the generators stop. |
| `--event-mix` | `production-2026-10-26` | A preset name or `kind=weight,...` (Event mix, below). |
| `--route-mix` | the committed `routes-2026-10-26-1719Z.txt` | A route-mix file (Route mix, below). It must be a file. |
| `--readers` | `person-0` through `person-6` | One login per line. Each `person` line draws uniformly from these logins; `agent` lines still use the stack's bearer. Passed to `loadgen run`. |
| `--preflight` | none | Bash command run after reset and before `loadgen run`, with the absolute step directory appended as its last argument. A non-zero exit refuses the step. |
| `--before-generators` | none | Bash command run by `loadgen run` after listener setup and heartbeat start, before the generators start. A non-zero exit refuses the step. |
| `--human` | `0.1` | The share of writes that a person makes, 0 to 1. |
| `--live` | `max(1, round(requests × f / 30))` | Dashboard streams, each subscribed to the event feed as a dashboard tab is, with f the highest factor of `--schedule` (1 without one): 2 at 60 req/s, 20 at 600 req/s, 10 at 60 req/s under a schedule that peaks at 5x. They open `GET /ws/live`, or `GET /api/v1/events` against a build that serves no live socket (The dashboard stream, below). |
| `--rng-seed` | `1` | The seed of the event, request and editor schedules. |
| `--xact-interval` | `10ms` | The interval of the transaction-id hold sampler (Transaction-id holds, below). `0` turns it off, for a control step without its reads. |
| `--heap-samples` | off (no value) | Read Dispatch's heap profile every 15 s inside the window, which fills the `heap live MiB` column. Off by default: Dispatch writes the profile itself, so the read is charged to the CPU the step measures (Resources, below). |
| `--out` | `$LOADTEST_ROOT/runs/<name>` | The step directory. It must not exist, or it must be empty. |
| `--schedule` | none | The load over the window, `<factor>x:<duration>,...` (Load schedule and recovery, below). |
| `--recovery-ref-p99` | the last three recovery windows | Only with a `--schedule` that has a drop: the reference request p99, in ms, of the recovery criterion (Load schedule and recovery, below). |
| `--live-resume` | `0` | `1`: each live socket reconnects as the dashboard does, subscribing with `resume: {since: <last id>}`, and its reconnects are measured (The restart scenario, below). |
| `--live-stale` | `0` | Of the `--live` sockets, how many reconnect once at the restart with `since` the event 12,600 rows below the newest. Needs `--live-resume 1`, `--restart-at` and an event log of at least 12,601 rows (`stack.sh seed --min-events 13000`). |
| `--restart-at` | none | A Go duration into the window, less than `--duration`: `stack.sh restart-dispatch` runs then. |
| `--mention-frac` | `0` | The share of comment writes (`comment`, `anchored`, `reply`) that mention `--mentions` live sessions, 0 to 1. |
| `--mentions` | `3` | The sessions each such comment mentions: 1 to 10, and fewer than `--sessions`. |
| `--envoy-rtt` | none | A Go duration such as `200ms`: Dispatch's `ENVOY_URL` goes through a latency proxy with that round trip in front of the listener. `loadgen` itself reaches the listener directly. |
| `--editors` | `0` | Browser editors on document websockets (Editors, below). `0` starts none. `--schedule`'s factors do not scale them. |
| `--editor-rate` | `2` | Updates per second per editor. More than 0. |
| `--editor-docs` | `10` | The documents the editors share: the first N seeded specs in key order. With fewer editors than documents, the editors edit only as many documents as there are editors. |
| `--before-window` | none | An executable script, run with the step's directory once the reset has started Dispatch, before `--probe`'s probe, so that it reads the database as the reset left it, and before `loadgen run` (and before `LOADTEST_STATS_SNAPSHOT`'s first snapshot). Where it exits non-zero, Dispatch and the listener's latency proxy stop and the step is refused before its window. `polls-check.sh` is the polls steps' (The polls run, below). |
| `--probe` | off (no value) | Between the reset and `loadgen run`, `loadgen probe` tries once, on the clone the step measures, each write of the step's `--event-mix` and a read with each identity, and refuses the step before its window when one fails (The probe, below). Not a replay flag. |

Rates are used as given. `0` is a real zero. The event, request and editor schedules are open-loop
Poisson from the RNG seed, so two runs of one step with one seed offer the same arrivals. Without
`--schedule`, a step draws exactly the arrivals that it drew before `--schedule` existed.

`run-step.sh` does these steps in order:

1. `stack.sh setup`: it builds the binaries from the checkout (incremental), so a step always runs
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
   `--envoy-rtt`, into the step directory and runs `loadgen tables` there.

A step of a series skips steps 1 to 3: `run-series.sh` did them once, before its first step (Run
the series, below).

Before step 1, `run-step.sh` takes the run lock of the root (One run at a time, below).

**A step whose stack process exits fails.** The sampler checks every stack process (Dispatch, the
listener, NATS, the proxy, Postgres and the listener's latency proxy) at each 5 s sample, and once
more after the grace. A process is alive while `/proc/<pid>` exists and is not a zombie. At each
sample the sampler reads `stack.json` again, so it follows a Dispatch that `-restart-at` restarted
to its new pid, and Dispatch's absence while `stack.sh restart-dispatch` runs is not an exit. When
one has exited, `loadgen run` still writes `summary.json`, with `stack_exits` (each process's name,
pid and the time it was first seen gone), and the other files that it can take. Then it exits with
status 1: `loadgen run: dispatch (pid N) exited during the step (first seen gone at T); this row
does not measure the load`. `run-step.sh` renders `TABLES.md` for diagnosis, with the mark
`(dispatch exited)` after the step name, and exits with status 1, pointing at `loadgen run`'s message and at `run.log`.
A Dispatch crash or out-of-memory kill at a high step thus never reads as the overload that the series measures.
If `stack.sh restart-dispatch` times out waiting for `/readyz` or `/healthz`, `loadgen` records the command's failure in `restart.error` in `summary.json`.
The timeout does not stop the new Dispatch process: the stack starts it in a separate session with `setsid`.
The timeout alone does not count as a process exit or make `loadgen run` exit nonzero.

**A step whose commit rows cannot be read fails.** The committed counts, the receipts and the
delivery latencies all come from the run's rows of `public.loadtest_event_commits` (Delivery latency,
below). When `loadgen` cannot read them, because the database has no `commit-trigger.sql` or
Postgres does not answer, it still writes `summary.json` with `events.commits_error` (why the read
failed), `meta.json` and `samples.json`. Then it exits with status 1, naming the commit-row read and
`events.commits_error`. `run-step.sh` renders `TABLES.md` for diagnosis, where every cell that
depends on those rows shows `-` and the step name carries the mark `(commit rows not read)` (The
tables, below), and exits with status 1; `run-series.sh` stops there. The other reads of the
database (the lock probe, the ungranted-lock sampler, the 5 s sampler's `pg_stat_activity`, the
transaction-id probe and the Postgres version in `meta.json`) feed none of those columns. A failure
of one of them marks its own table, or `meta.json`, and the step does not fail.

**A step whose stream gains more consumers than its sessions fails.** `loadgen run` reads
`ENVOY_NOTIFICATIONS`'s own `consumer_count` from the stream's info twice, before the sessions
register and after the load and the grace, and writes both under `sessions.stream_consumers`
(`start`, `end`), beside `sessions.registered`. A session's consumer goes with its session's
record, at a clean stop and at the session reaper's pass, so the stream's consumers follow the
fleet rather than its churn: a step whose end count stands more than twice the sessions it
registered above its start count exits with status 1, naming the difference, the bound and the
sessions. The rule judges that difference, the consumers that exist because of this step, and not
the end count, which also holds the population the step inherited: the listener's durable and
Dispatch's stand under every step, and `stack.sh loadgen run` resets nothing, so an earlier run's
consumers stand too. The denominator is the sessions the step registered, which are the sessions
within the gone horizon (one hour): a step runs for minutes, so every session it registered is
inside the horizon when it ends. A read that failed leaves its count `null`, with `start_error`
or `end_error` saying why, and refuses no step: the rule holds no difference then.

**A step whose generator broke its schedule is set aside**, and so is one whose generator recorded
nothing scheduled of a kind the step was to send. It is neither a pass nor a failure (The set-aside
rule, below): `loadgen run` and `run-step.sh` exit 0 for it, as for a step that ran, and say so
first; `TABLES.md` says so before its first table.

To run a step name again, remove its step directory first.

**A step that never opens its window leaves a not-run record.**
Every exit of `run-step.sh` before the window opens writes `<step dir>.not-run.json` beside the step directory: `$LOADTEST_ROOT/runs/<name>.not-run.json`, or `<dir>.not-run.json` under `--out <dir>`.
Whatever refuses the step writes it: a flag, the lock another run holds (the reason names that run), a step directory that already holds a step, the CPU checks, the build, the migration check, the quiet-box gate, the reset, the probe under `--probe`, the `GOMAXPROCS` refusal, `loadgen run` ending before the window, or a signal.
It holds `name`, `step_dir`, `exit_status` (`null` for a signal), `reason`, `at` (UTC) and `last_lines`.
Once the quiet-box gate has taken a reading, it also holds `box_busy_gate_readings`, `box_busy_gate_max` and `box_busy_gate_wait_s` (A quiet box before each step, Environment, above).
`reason` is the refusal's own message: the line that `run-step.sh`, or a `stack.sh` it ran, died with, which `die` also writes to the file `LOADTEST_DIE_FILE` names (`common.sh`).
`last_lines` are the last 40 lines that the step wrote, its standard output and standard error together, which `run-step.sh` copies as it goes.
An attempt removes the record an earlier one left as it starts, and a run that opens its window leaves none, so a record is the latest attempt's.
A step that fails after its window opened keeps its step directory and its `summary.json`, as before, and writes no record.
Only a call with no step name, or with a name that is not one, writes none, and a step killed by `SIGKILL` cannot write one.

The record lies beside the step directory, not in it, so it never makes a later run of the step refuse a directory that already holds a step.
It is named after the step directory, so the record of a series step lies in the series directory, where that step's directory would be.
It carries the step's own last lines because the log of the job that ran the step may be gone before anyone reads it.
So a step missing from a series, or from any job's run of steps, is read from its record, and is not taken for a Dispatch that died.

`loadgen run` also takes `-nats-conns` (default 50), the NATS connections that the sessions share.
`run-step.sh` does not pass it.

### Load schedule and recovery

`--schedule <factor>x:<duration>,...` (`loadgen run -schedule`) varies the load over the window.
For example, `--events 4 --sessions 400 --requests 60 --schedule 1x:60s,5x:60s,1x:120s` runs 60 s at
1x, 60 s at 5x (20 events/s and 300 req/s), then 120 s at 1x again: a burst and the drop after it.

- Each factor is a number more than 0 followed by `x`; each duration is a Go duration more than 0.
  `loadgen run` refuses, before any connection, an item that is not `<factor>x:<duration>`, a factor
  that is not a number more than 0 and a duration that is not more than 0, and names the item.
- A factor multiplies the step's own `--events` and `--requests` for its segment. `--sessions` is
  used as given. The `--live` default takes the highest factor: `max(1, round(requests × f / 30))`.
- The warm-up runs at 1x. The window is the schedule's total: a `--duration` given must equal it,
  or `loadgen run` refuses the step.
- The event and request schedules stay open-loop Poisson from the same RNG streams, with a rate that
  changes at each segment's start. Without `--schedule` they draw exactly the arrivals that they drew
  before it existed.
- The target columns show the 1x rate times the schedule's time-weighted mean factor, and the
  below-target mark compares the sent requests with that. `config.events_per_s` and
  `config.requests_per_s` stay the 1x rates; `config.schedule` holds each segment's `factor` and
  `duration_s`. `run.log`'s configuration line names the schedule (`none` without one).

**Recovery.** The drop is the start of the last segment whose factor is lower than the preceding
segment's factor. A schedule with no drop records no recovery.

- The windows are the whole 10 s windows from the drop to the end of that segment. The step
  ignores a remainder shorter than 10 s and all later segments.
- A request counts in the window in which it started (when the client began it), a write in the
  window of its scheduled arrival.
- Per window: the share of requests that got a 2xx status, the committed and offered events
  (committed as Delivery latency, below, defines it, whatever the HTTP status), and the request p99
  (the latency of `req ms`, failures included).
- A window is recovered when at least 99% of its requests got a 2xx status, at least 95% of its
  offered events committed, and its request p99 is at most 2 times the reference. A criterion with
  nothing to measure (no request, no offered event, or no reference) is met, so a window with nothing
  to measure counts as recovered.
- **Recovery seconds** is the time from the drop to the start of the first window from which every
  window, that one included and to the last, is recovered. It is null when the last window is not
  recovered, or when the drop starts a segment with no whole window.
- The reference p99 is `--recovery-ref-p99`, in ms, when given: for example the `req ms p99` of a 1x
  step on the same build, to judge recovery against the unloaded latency. `loadgen run` refuses the
  flag unless the schedule has a drop and the reference is finite and greater than 0 ms. Without the
  flag, the reference is the p99 over the last three recovery windows, or all recovery windows if fewer.

`summary.json` holds the result in `recovery`: `schedule`, `drop_s` (the drop's offset into the
window), `factor_before` and `factor_after` (the factors on either side of the drop), `window_s` (10),
`ref_p99_ms` and `ref_source` (`-recovery-ref-p99` or `last 3 windows`), `recovery_seconds`, and
`windows`: per window `start_s` (after the drop), `requests`, `requests_2xx`, `req_ms` (p50, p90,
p99, max), `offered`, `committed` and `recovered`. The Recovery and Recovery windows tables show it
(The tables, below).

### One run at a time

A step resets the stack and measures the whole box, so one `LOADTEST_ROOT` runs one step or one
series at a time. A second `run-step.sh` on the root of a running step would stop that step's
Dispatch and listener in its reset, and the first step would finish as a row of connection
failures.

`run-step.sh`, `run-series.sh` and `read-limits.sh` take an exclusive `flock` on `$LOADTEST_ROOT/.run.lock`, kept on
file descriptor 9, before they touch the stack. The lock lasts until every process that holds that
descriptor has exited: the holder and the children that inherit it. Once locked, the holder empties
the lock file and writes its pid, its PID namespace (`/proc/self/ns/pid`), command, start time and
a random token into it. Another run on the root that sees a live holder is refused at once. While
it sees none, it tries the lock for up to 3 s, on descriptor 8 so that a waiting run never holds
descriptor 9 on the file, and takes it when the lock is freed in that time. These `stack.sh`
commands are refused the same way: `setup`, `start`, `seed`, `reset`, `restart-dispatch`,
`cold-restart`, `pg-statements`, `stop`, `replay-seed-patch-check`, `replay-seed`, `replay-get`
and `replay-prepare`. `stack.sh status`, `build-info`, `loadgen` and `replay-manifest` take no lock.
A refusal exits with status 1 and names the root and the holder that it can find:

- the pid in the lock file, when that pid runs in the refused caller's PID namespace. The pid is
  trusted only when the lock file names that namespace;
- else, when that run has exited and its children still hold the lock, those processes;
- else the pid, start time and command that the lock file records for that run. Then the holder
  is not visible in this PID namespace: a run in another PID namespace, such as another Legion
  role in this pod on a shared `LOADTEST_ROOT`. A pid that the lock file records for another PID
  namespace is written as `pid=N in PID namespace pid:[M]`, since pid N here is an unrelated
  process. The refusal says not to remove `.run.lock`: that run still holds the lock, and a run
  that locked a new file would reset the stack under it.

The holder's own children pass: the holder exports the token as `LOADTEST_LOCK_TOKEN`, and a caller
whose token equals the lock file's and whose descriptor 9 is the holder's locked one keeps that
descriptor and goes on without locking. Thus the series' own `run-step.sh` calls, the `stack.sh`
calls of a run, and the `stack.sh restart-dispatch` that `loadgen run -restart-at` makes
(`stack.sh loadgen` passes the token to `loadgen` and `loadgen` inherits descriptor 9) are not
refused, and a series step, with the `loadgen run` that it starts, keeps the root when
`run-series.sh` is killed. A caller with the token but without the descriptor is refused. No stack
process holds the lock: `stack.sh` starts each one with descriptor 9 closed.

### Acting at a moment of the window

A job or a script that acts at a moment of a step's window (a restart, a stopped generator, a read of every document) waits for the window with `wait_for_window` from `common.sh`.
It never writes a loop of its own on a file that a step refused before its window never writes.

```bash
source packages/envoy/loadtest/common.sh && resolve_paths
packages/envoy/loadtest/run-step.sh m-stress-2 --events 4 --sessions 400 --requests 60 &
start=$(wait_for_window m-stress-2 $!) || exit 1 # standard error says why the step did not run
sleep $(($(date -d "$start" +%s) + 120 - $(date +%s))) # 120 s into the window
```

`wait_for_window STEP PID` takes the step's name, or its directory for a step run with `--out`, and the pid of the process that runs the step.
It checks the process every 0.1 s and reads the step's `meta.json` every 0.5 s.
Once `meta.json` names the window's start, it prints that start as `meta.json` writes it and returns 0.
A start from before the process started is an earlier run's, left in a step directory that this run refuses, and is not taken.
Once the process has ended without a window, it returns 1 at once, within a second of the end, and says why on standard error: the exit status and reason of the step's not-run record (Run one step, above), or that the process left none, killed by `SIGKILL` or not a `run-step.sh`.
`restart-step.sh` waits for its window this way.

### The set-aside rule

The generators are open loops (`run.go` `openLoop`): each arrival is sent at its scheduled time,
and an arrival whose time has passed is sent at once (`util.go` `sleepUntil`). So a generator the
box stalls sends nothing while it is stalled and then every arrival it owes in one burst. In the
failing 10x step of INFRA-592 the generator shared a 2-vCPU sandbox with the server and was stalled
for seconds at a time, and `/proc/net/snmp` counted 700 to 3,540 new connections a second against a
schedule of 640: the step did not deliver the load it claimed, and its connection failures measured
the test bed. So every step records what its generators sent, beside what they were to send:

- **Per second** (`arrivals.json`), of the window and of the warm-up apart: the requests and the
  event writes the schedule put in that second (scheduled, from the schedule's own times), and
  those the generator let go in it (sent, when it actually issued them). Every population's
  generators are summed, and a replay's actions count as requests. A request that the in-flight cap
  drops counts as sent when the generator reached it.
- **Lateness.** An arrival counts as sent in the second its schedule put it in, unless it was sent
  **more than 100 ms** after its scheduled time (`pacing.go` `lateTolerance`): then it counts in the
  second it was sent, and one sent so late at or after the window's end is counted apart
  (`*_sent_after_window`). A generator on time sends each arrival a few milliseconds late, and at a
  rate drop those milliseconds carry the faster second's last arrivals into the slower one: counted
  in the second each was sent, the tester's recovery step read 60 sent against 57 scheduled in its
  drop second (1.053x), and `1x:60s,10x:60s,1x:60s` at a constant 5 ms lateness was set aside in 18
  of 400 seeds, at 12 ms in 241 of 400, though nothing fell behind. A stalled generator is seconds
  late, and the second it catches up in holds 5.5 to 18 times its schedule. 100 ms lies far above
  the first and far below the second, so the tolerance moves a rate edge's carry-over back to the
  second it belongs to (at 12 ms every second of that drop step sends exactly what it scheduled)
  and leaves a stalled generator's burst in the second it lands in, all but the newest 100 ms of its backlog, which counts back in the seconds its schedule put it in.
  So **a stall shorter than about 200 ms is seldom set aside**: what a stall moves into the second it ends in is the arrivals it held up for more than 100 ms that the schedule put in an earlier second, at most the stall's length less 100 ms of arrivals, which at a steady rate passes the rule's tenth (100 ms of a second's arrivals) only once the stall passes 200 ms, and then only when it crosses a second's start.
  That loses the rule nothing it is for: a generator on time is milliseconds late, a stall under 200 ms still sends every arrival it held up within a fifth of a second of its time, and a stall that takes from a step the load it claims is seconds long.
  The largest lateness of an arrival of each kind, of the window's and of the warm-up's schedule apart, is recorded beside the counts.
- **The rule.** A step is **set aside** when, in any second of its measured window, the requests or
  the event writes sent exceed that second's schedule by **more than a tenth** (`pacing.go`
  `overScheduleLimit`, 0.1). A generator on time sends each second what it scheduled; a stalled one
  sends the seconds it missed in one, many times a second's schedule. The warm-up is recorded and
  not judged.
- **Small seconds.** Below ten arrivals one arrival across a second's edge is more than a tenth (a
  second scheduled 4 that sends 5 is 25% over), so a second whose schedule holds fewer than ten is
  judged as if it held ten (`minJudgedSchedule`): its edge effects never set a step aside, while a
  burst into it (more than 11 sent) still does. A second scheduled 0 or 1 is thus not judged by its
  own ratio. `sent / max(scheduled, 10)` is the ratio every reading below gives.
- **A kind that recorded nothing.** The rule judges a kind by what its generator recorded, so a
  kind the step was to send (a request rate above 0, or a replay plan that holds an action; an event
  rate above 0) whose generator recorded nothing scheduled, in the warm-up or the window, never
  reached the rule. The rule refuses to judge such a step and sets it aside with that reason
  (`set_aside.unrecorded`), never reading it as on time with empty counts.
- **`summary.json`**: `pacing` holds the rule's three constants (`over_schedule_limit`,
  `min_judged_schedule`, `late_tolerance_ms`) and, for `requests` and for `events`, the window's
  `scheduled`, `sent` and `sent_after_window`, the window's second furthest over its schedule
  (`max_over`, the ratio, and `max_over_second`) and the warm-up's (`warmup_max_over`,
  `warmup_max_over_second`), `null` for a span with nothing scheduled or sent, and the largest
  lateness in ms of the window's arrivals (`max_lateness_ms`) and of the warm-up's
  (`warmup_max_lateness_ms`), `null` for a span that held none. `set_aside` is there only for a
  set-aside step: `why`; `seconds`, every second of the window that broke the rule, each with
  `second`, `kind` (`requests` or `events`), `scheduled`, `sent` and `over` (`[]` when none did);
  and `unrecorded`, each kind the rule refused to judge, absent when there is none.
- **A set-aside step** is marked `(set aside)` after its name in every table, and `TABLES.md` opens
  with it, before its first table, with why. `run.log` has a `SET ASIDE` line and `run-step.sh`
  says so before its last line. Whatever reads a step's pass rule reads it as set aside, neither a
  pass nor a failure: `loadgen curves` writes `set aside` in its Pass table and in `curves.csv`'s
  `passes`, lists it under the Pass table and in `KNEES.md`, and takes no knee and no bracket's end
  from it, under every `-series`; `loadgen step-check` gives its set-aside clause the verdict
  `set aside`, opens its verdict line with `SET ASIDE` and exits 1 (Running on a cluster copy and
  The step directory, below). Run it again where the generator keeps, and records, its schedule
  (CPU pinning, Environment, above).

Beside it, so that a step's connection failures can be read against the queue that gave them, a
sampler reads once a second from the step's start to the window's end (`accept.go`,
`accept-backlog.json`):

- **The accept backlog**: the line of Dispatch's API listener in `/proc/net/tcp` and
  `/proc/net/tcp6`, the LISTEN socket (state `0A`) whose local port is Dispatch's. Its `rx_queue`
  is the connections that completed their handshake and wait for `accept`. Its `tx_queue` is kept as
  read, but it is not the queue's limit: for a LISTEN socket the kernel prints the bytes not yet
  acknowledged there, 0 for a socket that sends nothing (the limit is what `ss` shows as Send-Q).
  The limit is `/proc/sys/net/core/somaxconn`: Go listens with that backlog, and the kernel caps
  every listen at it.
- **The box's TCP opens**: `/proc/net/snmp`'s `Tcp: ActiveOpens` (connections this box opened) and
  `PassiveOpens` (connections it accepted), and their rise per second since the reading before.
  The failing step showed its burst there.
- **`summary.json` `accept`**, over the window's readings: `port`, `readings`, `backlog_max`,
  `backlog_limit`, `seconds_above_half` (the readings whose `rx_queue` was above half the limit),
  `active_opens_max_per_s` and `passive_opens_max_per_s`. A value no reading gave is `null`, never
  0, and `backlog_error`, `limit_error` or `opens_error` says why: a Dispatch URL with no port, a
  port with no LISTEN socket on this box (a foreign run's Dispatch on another machine), a file that
  cannot be read, or a gVisor kernel. gVisor's `/proc/net/tcp` reads every LISTEN socket's queue as
  0 and lists no connection before its `accept`, so on a gVisor kernel (`/proc/version`) the queue
  is not read at all and the opens are; the backlog is read where the kernel publishes it, such
  as runc.

## The listener restart

`restart-step.sh` runs one step and kills its listener in the middle of the window, so that the
step answers two questions: once the listener is back, how long is it before every session has the
backlog that built up while it was down, and does any relay frame reach a session twice?

```bash
packages/envoy/loadtest/restart-step.sh <name> [--events 40] [--sessions 1000] [--requests 600] \
  [--duration 300s] [--out <dir>] [--warm-at 60] [--kill-at 120] [--down 30] \
  [--backlog-per 3] [--backlog-over 25s] [--warm-over 10s] [other run-step.sh flags]
```

`--warm-at`, `--kill-at` and `--down` are whole seconds; `--duration`, `--backlog-over` and
`--warm-over` are durations as Go reads them. Any other flag goes to `run-step.sh`.

The step is a `run-step.sh` step under consumer delivery, as every step is: every session asks
for a consumer of its own. Its defaults are the series' `step-10x` row with a 300 s
window. Counted from the window start (`meta.json` `window_start`):

| When | What happens |
| --- | --- |
| `--warm-at` (60 s) | One envelope to each session (`loadgen backlog -per 1`, event ids from 910,000,000). Each session answers it `done`, so each holds a resume point, as a session that has been running for a while does. With `LOADTEST_NO_RESUME=1` this step is left out and no registration carries a resume point. |
| `--kill-at` (120 s) | The stack's listener is SIGKILLed. |
| +2 s | The backlog: `--backlog-per` envelopes to each session over `--backlog-over` (`loadgen backlog`), so every session has one while the listener is down. |
| `--down` (30 s) after the kill | The listener is started again with the same binary, arguments and environment, read from `/proc/<pid>` before the kill. Its output is appended to the stack's listener log and its pid goes into the stack's pidfile, so `stack.sh stop` stops the new one. A start that exits at once (on gVisor the killed listener's port can still be held: `bind: address already in use`) is started again after 1 s. The restart time is the start that stayed up. |
| The window end | The step ends, and `loadgen restart-report` reads what the run recorded. |

`restart-step.sh` waits for the window start with `wait_for_window` (Acting at a moment of the window, above).
A step that ends before its window opens ends the script at once, which names the step's not-run record.

The step fails by design: its sampler sees the listener's pid exit, so `summary.json` carries
`stack_exits` and `run-step.sh` exits non-zero. `restart-step.sh` accepts that one failure and no
other: a step that exited for anything but the listener it killed fails the script.

Beside what every step writes, the step directory holds `restart.json` (the kill, the first start
attempt, the start that stayed up, its first answer, all in Unix ns, and the start attempts),
`backlog.json` and `warm.json` (the backlog runs' summaries) and `restart-report.json`.

### The backlog publisher

```bash
packages/envoy/loadtest/stack.sh loadgen backlog -sessions 1000 -per 3 -over 25s [-id-base 900000000] -out <file>
```

It publishes `-per` envelopes to each of the first `-sessions` sessions' agent subjects
(`notifications.agent.ses-lg-<i>`), as Dispatch's outbox publishes a message meant for one session.
The envelopes go out in rounds, evenly spread over `-over`: every session has its first envelope
before any has its second. Each one is an agent-sourced envelope whose payload carries its event
id, where `relay.go` and the plugins read it, and each goes over JetStream under a `Nats-Msg-Id` of
its own, so a run started twice by mistake stores one copy of each. The NATS URL is the stack's;
one that differs is refused, as the endpoint flags of `loadgen run` are, and the guard first reads
`/varz` to confirm the server is the stack's own.

The summary names the id range (`id_from`, `id_to`) and counts the publishes: `published` is what
the stream acknowledged, `publish_duplicates` those it acknowledged as a repeat of an id it held,
`publish_errors` those it refused or failed, and `publish_pending` those whose acknowledgement had
not arrived when the wait ran out. Every acknowledgement is waited for, so a failed asynchronous
publish is counted, never taken for a stored message. Such a publish is named on standard error
and does not fail the command, because the restart report shows the count beside the envelopes the
sessions received; a run that stored nothing at all is an error.

### The restart report

```bash
packages/envoy/loadtest/stack.sh loadgen restart-report -run <step dir>
```

It reads the run's `relay-frames.csv`, `restart.json` and `backlog.json`, writes
`restart-report.json` in the run directory and prints it.

| Field | What it holds |
| --- | --- |
| `listener_down_s`, `starts`, `first_start_to_restart_ms`, `restart_to_first_answer_ms` | The kill to the exec of the start that stayed up; the start attempts; the first attempt to that exec (above 0 when a start exited at once and was tried again); that exec to the listener's first answer on `/v1/sessions`. |
| `backlog_ms_after_restart` | Each session's last backlog frame, in ms after that exec, as `n`, `p50`, `p90`, `p99` and `max`. A session's backlog is every first frame whose message the stream stored while the listener was down, and every one stored before the kill but received after it (in flight at the kill). The `max` is the run's "every session has its backlog" time, the one the plan's bar of 10 s applies to. |
| `backlog_ms_after_first_answer_max` | The same maximum counted from the listener's first answer. |
| `sessions_with_backlog`, `backlog_frames`, `backlog_frames_per_session_median` | How much backlog there was. |
| `backlog_published`, `backlog_publish_errors` | The backlog run's own counts, from `backlog.json`. |
| `backlog_envelopes_received_once`, `..._more_than_once`, `..._missing`, `..._missing_ids` | Each published envelope over the id range, by how many sessions got it. A clean run has every envelope received once and none missing. |
| `duplicate_counts`, `duplicates` | Every relay frame whose stream sequence its session already had: its session, event id, stream sequence, subject, whether it came before or after the kill, whether the session had answered the earlier copy `done`, its dedupe identity, and the verdict below. The list is bounded at 500 rows, every defect first; the counts cover them all. |

The verdict on a duplicate is what the real plugin would do with it
(`packages/envoy-client/src/consumer-delivery.ts`, and the ledger `pi-envoy` and `claude-envoy`
persist). A plugin answers a frame `done` once it has written it and recorded its dedupe identity
(the envelope's `event_id`, else its `dedupe_key`) in its ledger, so `relay-frames.csv` carries
both the `done` answer and the `identity` of every frame.

| Verdict | What the plugin does |
| --- | --- |
| `ledger_dedupe` | The earlier copy was answered `done`, so the plugin had written it and its ledger holds the identity. The ledger answers this copy `done` without showing it. |
| `unwritten_redelivery` | The earlier copy was not answered `done`, so the plugin had not written it. A copy that arrives while the first is still held is attached to it by its `<stream id>:<stream sequence>` claim, and a copy that arrives after the first was given up on is that frame's first write. The transcript holds it once either way. |
| `shown_twice` | The earlier copy was written, but the frame carries no dedupe identity, so nothing in the ledger could recognise it and the session would be shown it again. This is a defect: `restart-report` names the run and the frames and exits non-zero, and `restart-step.sh` fails with it. |

## The listener census

```bash
"$LOADTEST_ROOT/bin/loadgen" listener-census --listener "$ENVOY_URL" --token-file "$ENVOY_TOKEN_FILE" \
  --reads 12 --every 5m --out listener-census.json
```

The command reads both listener lists immediately and starts each later read five minutes
after the previous one by default. It sends the token only as a bearer header. The JSON records
the first read's UTC date, how many reads completed, and each count's minimum and maximum:
live and unresponsive sessions; interest rows for listed sessions, ended sessions and stopped
sessions; and topics across all interest rows, including stopped rows. It records no session IDs,
machine IDs or topic names.

`ends_per_minute` counts newly unlisted rows that are not marked stopped, divided by the minutes
between the first and last reads. A row already unlisted in the preceding read does not count again.
A single read reports a rate of zero.

To build just the binary used above, with `LOADTEST_ROOT` set to an absolute path, run from
the repository root:

```bash
mkdir -p "$LOADTEST_ROOT/bin"
(cd packages/envoy && go build -o "$LOADTEST_ROOT/bin/loadgen" ./loadtest/)
```

## Server latency (`server-latency`)

Set `STEP_DIR` to the judged step's directory under `LOADTEST_ROOT`.

```bash
packages/envoy/loadtest/stack.sh loadgen server-latency --log "$STEP_DIR/dispatch.log" \
  --window "$STEP_DIR/window-requests.txt" --routes "$STEP_DIR/routes.txt" --subscribers judged \
  --out "$STEP_DIR/server-latency.md"
```

`loadgen server-latency` is the one reducer of Dispatch's request lines: its table, its limits and
`--routes` are under The polls run, below (The server's time per route). With `--window` it reads
the request lines of the sent requests in the window alone, joined by the sequence number in
`loadgen/1 <step> <n> [<tag>]`, not by the time on the line.
The optional tag names the references direction, the conditional mode (Conditional reads, below) or
the issue list's form (`loadgen-issue-list/<form>`).
Give it the log for that step, including lines written after the window closed.
A second line of one request, or a line of another step, stops it with no report.
The read limits count a 429 as an error, so with `--window` alone the
table has a 429 column, a route passes at p95 ≤ 300 ms, p99 ≤ 1,000 ms and at most one 5xx or
429 per 1,000 requests, and Dispatch's `unmatched` lines are not judged. Set
`--subscribers reported` to report the v1 and v2 issue and artifact subscriber routes without
judging them. The report gives one line for the whole run: how many requests waited 100 ms or
more for a pooled connection (`db_wait_ms`) and the longest wait. A request line with no
`db_wait_ms` leaves no count, and the report names it. The report ends with a JSON data block that
the read-limits verdict reads, the pool waits among it. A sent request with no line takes the
run's verdict away, and the report is still written, so the read-limits verdict can check the
driver's transport counts. A window file that lists no request takes the verdict away too.
It exits 0 when every judged route passes, and 1 when a route fails or the run takes no verdict.

## Delivered read load and limits (`read-limits-verdict`)

```bash
"$LOADTEST_ROOT/bin/envoy-dispatch" routes > "$STEP_DIR/routes-v1.json"
"$LOADTEST_ROOT/bin/envoy-dispatch" routes --version 2 > "$STEP_DIR/routes-v2.json"
packages/envoy/loadtest/stack.sh loadgen read-limits-verdict --summary "$STEP_DIR/summary.json" \
  --latency "$STEP_DIR/server-latency.md" --mix "$PWD/packages/envoy/loadtest/routes-read-limits.txt" \
  --readers "$LOADTEST_ROOT/seed-readers.txt" --routes-v1 "$STEP_DIR/routes-v1.json" \
  --routes-v2 "$STEP_DIR/routes-v2.json" --subscribers judged
```

Use the route indexes from the tested Dispatch build. Add a `# requests_per_day=<decimal>`
comment before each judged mix row, with that row's share of the baseline day's requests. A
route, the server pattern its rows map to, is driven at ten times its baseline: each row at
`requests_per_day / 8640` requests per second, its weight its `requests_per_day`. A route that
ten times its baseline gives fewer than 1,000 requests in 30 minutes (fewer than 4,800 requests a
day), a route with no baseline request among them, is driven at one request per second instead:
its rows' weights sum to 8640, split in proportion to their `requests_per_day` (equally where the
route's baseline is 0) and written to six decimal places. The verdict refuses a mix whose weights
are otherwise. Sum the routes' rates for `loadgen run --requests`; `read-limits.sh --rate FILE`
prints that sum. If a route has several forms or callers, divide its baseline count among their
rows; keep separate caller labels for plain and `trees` lines of the same template.

The verdict checks that the run used the mix's rate, the seed's readers file and a
30-minute window on the single schedule segment `1x:30m`. It checks sent, scheduled and
dropped counts for each mix row, and matches the answered requests to the server request
lines. A transport failure without an HTTP answer can account for a missing line, but
still counts against the route's error limit. That limit reads the driver's own count of
failed requests, each once, so a 503 with no request line counts too. The verdict maps each
row to its server pattern with Go's HTTP mux, then reports the combined count and percentiles
per pattern, with the scheduled rate beside the mix rate. The `Mix:` line gives how many routes
are driven at one request per second, and the Mix/s cell of each such route gives its rate at
ten times its baseline beside it, as `1.000000 (floor; 0.420139 at ten times)`. Under the table
the verdict gives the report's pool-wait line.

Exit 0 is a pass. Exit 1 means a judged route had no lines or exceeded a limit; 429 and
transport failures count alongside 5xx. Exit 2 means the load cannot be judged: for example,
the driver set the run aside, the counts did not reconcile, a judged route answered a
4xx other than 429, or `server-latency` found a malformed request line or a listed route with none. An answered request with no request line leaves its route unjudged, unless
the driver's failures alone exceed the error limit, and gives exit 2 where no route fails.
With `--subscribers reported`, the four subscriber routes are shown as report-only and their
latency and status do not decide the verdict.

## Run the series

```bash
packages/envoy/loadtest/run-series.sh [step flags]
```

The series runs six steps with `run-step.sh`, in order, each from a fresh reset. It writes them
into `$LOADTEST_ROOT/runs/series-<UTC time>/step-<f>x/`, and one `TABLES.md` across them in the
series directory.

| step | events/s | sessions | requests/s | live sockets |
| --- | --- | --- | --- | --- |
| step-0.25x | 1 | 100 | 15 | 1 |
| step-0.5x | 2 | 200 | 30 | 1 |
| step-1x | 4 | 400 | 60 | 2 |
| step-2x | 8 | 467 | 120 | 4 |
| step-5x | 20 | 667 | 300 | 10 |
| step-10x | 40 | 1,000 | 600 | 20 |

- Events are 4/s and requests 60/s at 1x, multiplied by the load factor f.
- Live sockets are `max(1, round(2f))`.
- Sessions are piecewise linear through the spec's three points: 100 at 0.25x, 400 at 1x and
  1,000 at 10x. That is 400·f up to 1x, and 400 + 600·(f − 1)/9 above it.
  `loadgen series-sessions <f>` prints the value.
- The series passes every other flag to each step as given, and `run-step.sh` refuses one that it
  does not know: `--duration`, `--warmup`, `--grace`, `--event-mix`, `--route-mix`, `--human`,
  `--rng-seed`, `--xact-interval`, `--schedule`, `--recovery-ref-p99`, the restart scenario's
  flags, and `--editors`, `--editor-rate` and `--editor-docs` (Editors, below), which it does not
  scale. With `--schedule`, each step's factors multiply that step's events and requests, and its
  live sockets stay the series' `max(1, round(2f))`. The series refuses `--events`, `--sessions`,
  `--requests`, `--live` and `--out`, because it sets them.
- With the default window, a step takes about 5 minutes and a series about 30 minutes.
- `run-series.sh` runs the setup (one build of the checkout), the start, the seed and the migration
  check once, before the series directory exists, and reads the build's commit and dirty flag once
  (`stack.sh build-info`). It passes them to its steps in `LOADTEST_SERIES_BUILD`. Its steps skip
  the setup and record that build in `meta.json`, so every step of a series runs one build, even
  when the checkout changes during the series. A `run-step.sh` that does not hold the series' lock
  ignores `LOADTEST_SERIES_BUILD` and builds the checkout.
- The series holds the run lock for its whole run.
- A failed step stops the series. `run-series.sh` still writes the series `TABLES.md`, over the
  steps that ran (the failed step included when it wrote `summary.json`), and exits with status 1,
  naming the step.

- A step that never opened its window is read from its not-run record in the series directory, `step-<f>x.not-run.json` (Run one step, above).
  Its directory there is absent, or its `meta.json` names no window.

## The polls run

```bash
# From a checkout of the head: the seed at the base, then each commit's polls and writes steps.
packages/envoy/loadtest/polls-limits.sh <base> <head> <out>
# The negative control on that kept seed, Dispatch built from a copy of the head with its change uncommitted.
packages/envoy/loadtest/polls-limits.sh <base> <head> <out> --step control --control-src <copy>
```

`polls-limits.sh` measures Dispatch's two polls, `GET /api/v1/references/questions` and
`GET /api/v1/agents/{session_id}/answers`, at ten times production's mean rates
(`routes-polls.txt`, 641.7 and 374.1 requests a second), at a base and a head commit on one seed.
It refuses a checkout whose `HEAD` is not `<head>`, so that `loadgen`, `stack.sh` and the mix are
the head's, and it holds the run lock for its whole run (One run at a time, above).

- **The seed**, made once by the base's server: `stack.sh setup` with
  `LOADTEST_DISPATCH_COMMIT=<base>`, `start`, and `seed --force --polls`, which runs
  `loadgen seed-polls` after `seed-refs` (The seed, below). With `LOADTEST_REUSE_SEED=1`, and
  always for `--step control`, it takes the kept seed, and refuses one that `seed.meta.json` does
  not mark `polls` or that another Dispatch than `<base>` made.
  Each reset uses the migrations of the selected build.
  When the binary supports `migrate`, `stack.sh` runs that command before starting Dispatch.
  Older binaries migrate at boot (The stack, below).
- **The steps**, each into `<out>/<step>`, each after `stack.sh setup` at its commit, refused
  where `bin/envoy-dispatch.json` names another commit, and each with
  `--before-window polls-check.sh`, which reads the poll fixtures' counts back in the database
  that takes the load and refuses the step before its window where one is short:
  - `base-polls` and `head-polls`: `--route-mix routes-polls.txt --requests 1015.8 --events 0
    --sessions 400 --warmup 0s` for `LOADTEST_POLLS_DURATION` (default `30m`);
  - `base-writes` and `head-writes`: `--events 40 --requests 0 --sessions 400` for
    `LOADTEST_WRITES_DURATION` (default `10m`), ten times the stack's event rate, whose report is
    evidence of the revision triggers' cost beside the base's and gates nothing.

  `--step all` (the default) runs the four in that order, `--step base` and `--step head` one
  commit's two, and `--step control` one `control-polls` step whose Dispatch `stack.sh setup`
  builds from `--control-src` (`LOADTEST_DISPATCH_SRC`), refused unless that build names
  `<head>` and is dirty.
- **A set-aside polls step** (The set-aside rule, above) gives no verdict: its directory moves to
  `<out>/<step>.set-aside`, the step runs once more, and the run stops, naming the step, where it
  is set aside again.
- **The verdicts.** Each polls step is judged by `loadgen server-latency` over its
  `dispatch.log` from its window's start, with `--routes` naming both polls and `--scheduled`
  naming its `summary.json` (below). The control passes as a control where its question map fails
  on p95 and its answers poll passes. The script runs every step it was asked for, then exits 1
  where a polls step failed, where the control did not fail as it must, or where a head reading
  below is missing.

| File under `<out>` | What it holds |
| --- | --- |
| `<step>/` | The step directory (Run one step, above) |
| `<step>-latency.txt` | `loadgen server-latency`'s report of the step |
| `routes-polls-judged.txt` | The two polls, the routes a polls step must cover (`--routes`) |
| `head-cache-stats.txt` | `envoy_dispatch_question_blocks_cache_entries` and `envoy_dispatch_question_blocks_cache_bytes` of the head polls step, read every 30 s from its window's start on Dispatch's own `/metrics`, and the last reading at or before the window's end |
| `revision-tables-stat.txt` | `pg_stat_user_tables`' `relname`, `n_live_tup`, `n_dead_tup`, `last_autovacuum` and `autovacuum_count` of `question_document_revisions`, `question_owner_revisions`, `question_project_revisions` and `question_version_revisions` in database `dispatch` after `head-writes` |
| `verdicts.txt` | One line a step |

This tree's Dispatch serves `/metrics` on its HTTP port (`cmd/dispatch` `dispatchHandler`) and
reads no `DISPATCH_METRICS_ADDR`, so the stack's metrics port (`LOADTEST_METRICS_PORT`) refuses
every connection and the 5 s sampler skips every metrics sample. `polls-limits.sh` reads the
cache's two gauges at `http://127.0.0.1:<dispatch port>/metrics` instead, a read that writes no
request line.

### The server's time per route (`server-latency`)

```bash
"$LOADTEST_ROOT/bin/loadgen" server-latency --log <step>/dispatch.log \
  (--from <meta.json window_start> [--to <RFC 3339>] | --window <step>/window-requests.txt) \
  [--routes <file>] [--scheduled <step>/summary.json] [--subscribers judged|reported] [--out <file>]
```

It reads Dispatch's request lines, the one line each served request writes
(`dispatch: request`, `internal/dispatch/accesslog`), in its JSON form or an older build's text
form, whose time is in `[--from, --to]`
(`--to` defaults to the log's end), and reduces them by method and route pattern to a table:
the count, p50, p95 and p99 of `elapsed_ms` by nearest rank, the max, the count of 1 s or more,
the 5xx count (a status of 500 to 599, or a line with `aborted=true`, an answer that ended before
its last byte whatever status it had sent), the 503 count, and the mean of `db_ms`. Each route is
judged: p95 at most 300 ms, p99 at most 1,000 ms, and 1,000 × 5xx at most the count. Under the
table one line gives, for the whole run, how many of the request lines it reduces waited 100 ms or
more for a pooled connection (`db_wait_ms`) and the longest wait.

- `--window` reads the request lines of the step's `window-requests.txt` instead, whatever their
  time (Server latency, above), and ends the report with the data block `read-limits-verdict`
  reads, the pool waits among it. With it alone the table has a 429 column, the error limit is
  1,000 × (5xx + 429) at most the count, and a route Dispatch matched to no pattern
  (`route=unmatched`) is not judged.
- `--subscribers reported` reports the v1 and v2 issue and artifact subscriber routes as
  `report-only` and judges neither.
- `--out` writes the report to a file rather than to standard output.
- `--routes` lists the routes the run must cover, one `<METHOD> <route pattern>` a line, as the
  request line names them (blank lines and `#` lines skipped). A listed route with no line fails
  the run, and a route it does not list is reported as `not listed` and not judged.
- A request line that does not parse is counted and named by its line number, and fails the run;
  so does one whose `aborted` is not a boolean.
  A line that is no request line is skipped and counted.
  A request line with no `db_wait_ms` is reduced, but the report then gives no count of pool waits,
  and with `--window` names that line.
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

## The document-room steps

Four named steps measure the document rooms' database work before and after a change. Each is
one `run-step.sh` command. Run each on
the build before the change and on the build after it, back to back, with the same seed, and
give each run its own name (for example `1x-before` and `1x-after`):

```bash
# 1x: the full REST mix of step-1x, plus 20 editors at 2 updates/s on 10 specs.
packages/envoy/loadtest/run-step.sh 1x --events 4 --sessions 400 --requests 60 \
  --editors 20 --editor-rate 2 --editor-docs 10
# 10x: the full REST mix at 10 times 1x, plus 200 editors at 2 updates/s on 100 specs.
packages/envoy/loadtest/run-step.sh 10x --events 40 --sessions 4000 --requests 600 \
  --editors 200 --editor-docs 100
# The editors of 1x over the 0.25x REST mix, which main at c3d09eec survives (plan D7.6).
packages/envoy/loadtest/run-step.sh editors-1x-over-0.25x --events 1 --sessions 100 --requests 15 \
  --editors 20 --editor-docs 10
# The editors of 10x over the 0.25x REST mix.
packages/envoy/loadtest/run-step.sh editors-10x-over-0.25x --events 1 --sessions 100 --requests 15 \
  --editors 200 --editor-docs 100
```

- The 10x step runs 4,000 sessions, as plan D7.6 names it; the series' `step-10x` runs 1,000
  (Run the series, above). Its sessions wrap over the 1,000 issues.
- The editor rate is 2 updates a second in every step (`--editor-rate`'s default).
- The editors' tables are Editors and Document rooms (The tables, below). `loadgen tables` over
  the step directories puts the runs side by side.

## The stack (`stack.sh`)

| Command | What it does |
| --- | --- |
| `stack.sh setup` | Builds `envoy-dispatch` (from `LOADTEST_DISPATCH_SRC`, or `LOADTEST_DISPATCH_COMMIT`'s commit), `envoy-listener`, `dev-oidc-issuer`, `fixturebuckets`, `loadgen` and `dispatch-seed-harness` (`dispatch-seed` from the harness's tree) into `$LOADTEST_ROOT/bin`. Writes `bin/envoy-dispatch.json`, the build's record, whose `dispatch_src` names the `packages/envoy` tree the build was made from and whose `migrate_step` says whether the built tree supports `migrate`. Builds `nats-server` there too, on every run, from the module `packages/envoy/go.mod` links for it: the nats-server fork's release its `replace` names. Checks the selected native PostgreSQL 18 installation and its extensions without changing them. Runs `initdb` under the root for a new data directory. Writes `stack.json`, including `pg_bindir` and `postgres_version`. Later builds are incremental and compatible existing data is kept. |
| `stack.sh start` | Starts Postgres, the proxy, NATS and the listener. NATS starts on a fresh store, and `fixturebuckets` gives it the buckets a listener copies before the listener starts; where `$LOADTEST_ROOT/bin` holds no `fixturebuckets`, `start` stops and says to run `stack.sh setup` first. It keeps a process that already runs. It refuses a port that another process holds, and names that process when this PID namespace can see it. Dispatch (and the listener's latency proxy) start only in `seed` and `reset`. |
| `stack.sh seed [--force] [--min-events N] [--polls] [--corpus dispatch-seed\|issue-lists\|issue-list-scale] [--asks-census FILE]` | Makes the seed template `dispatch_seed` (The seed, below). When `dispatch_seed` and `seed.meta.json` exist, it seeds nothing: it checks the actual template's migration ledger, and the corpus it holds where `--corpus` names one, before reusing it. `--force` drops the old seed and seeds again. `--min-events N` extends the event log to N rows (The seed, below); on an existing seed with fewer rows, it extends that seed in place, in seconds, without seeding again. `--polls` runs `loadgen seed-polls` after `seed-refs`, links the recorded reply chains' `reply_to` in one statement before `seed-finish`, writes `polls-seed.json` and marks `seed.meta.json` with `polls`; over a kept seed without that mark it is refused, naming `--force --polls` (The polls run, above). `--corpus dispatch-seed` seeds the ten-times corpus beneath the stack's own seed, and the list seed with the people's tokens (The ten-times corpus and the list seed, below); `--corpus issue-lists` seeds the issue list's corpus beneath the stack's own seed, and the people's tokens (The issue list's corpus, below); an existing seed of no corpus, or of another, is refused naming both until `--force`, while a call with no `--corpus` (`run-step.sh`'s) takes whichever corpus the template holds. `--asks-census FILE` adds the ask, comment, reader and references populations; a kept seed must match the requested census. |
| `stack.sh reset [LOG]` | Resets the stack to the seed and starts Dispatch, with its log in `LOG` (default `$LOADTEST_ROOT/logs/dispatch.log`). `run-step.sh` does this before each step. |
| `stack.sh reset --replay [LOG]` | The same from this build's prepared replay template (The replay, below), refused without one; before Dispatch starts, `loadgen replay-checksum -db dispatch` into `$LOADTEST_ROOT/replay/last-reset.json`. |
| `stack.sh restart-dispatch` | Stops Dispatch by the pid in its pidfile (SIGTERM, then SIGKILL after 60 s) and starts it again as the last `reset` started it: the binary and database, the Postgres path (`pg_direct`), the listener path (`envoy_rtt`) and the log (`dispatch_log`) that `stack.json` recorded, the log appended after a `stack.sh: restart-dispatch` line. It uses the same migration and readiness checks as `reset`, and writes the new pid into `stack.json` and the pidfile. The listener's latency proxy keeps running. `loadgen run -restart-at` calls it. |
| `stack.sh cold-restart` | Stops Dispatch and Postgres, evicts Postgres's data files from the page cache and restarts both. NATS and the listener keep running. Refuses a failed eviction. |
| `stack.sh pg-statements create\|reset\|table` | Creates `pg_stat_statements` in the step database, resets its counters, or prints its statement statistics as CSV. Requires Postgres started with `LOADTEST_PG_STAT_STATEMENTS=1`. |
| `stack.sh replay-manifest --bundle-pack FILE --bundle DIR [--seed-dir DIR] [--part-version N]` | Prints a replay manifest from `replay-pack`'s JSON, the bundle's `bundle.meta.json` and `replay-seed`'s `seed.meta.json` (`"seed": null` without `--seed-dir`), every part at version N (default 1). |
| `stack.sh replay-get [--manifest FILE] [--from-dir DIR]` | Gets, verifies and unpacks the manifest's bundle, and restores its seed dump into the template `dispatch_replay_seed` (The replay, below). |
| `stack.sh replay-prepare` | Makes this build's replay template `dispatch_replay_<key>` from `dispatch_replay_seed` (The replay, below). |
| `stack.sh stop [NAME...]` | Stops `dispatch`, `envoy_proxy`, `listener`, `nats`, `proxy` and `postgres`, or only the named ones. |
| `stack.sh status` | Prints this root's ports and the `stack.json` that records them, each process's pid and ports, and the seed's migration, build commit, counts and event extension. |
| `stack.sh build-info` | Prints the commit of the Dispatch checkout (`LOADTEST_DISPATCH_SRC`) and `true` or `false` for uncommitted changes in its tree, as `<commit> <dirty>`. `run-step.sh` records them in `meta.json`. |
| `stack.sh loadgen ARGS...` | Runs `$LOADTEST_ROOT/bin/loadgen` in its own place (`exec`), so a signal to it reaches `loadgen`, with the stack's environment, from the root, with `LOADTEST_STACK_SH` (this script's path), the run's `LOADTEST_LOCK_TOKEN`, and, under `LOADTEST_SERVER_CPUS`, that list's CPU count as `LOADTEST_SERVER_CPU_COUNT` (`common.sh` `server_cpu_count`, the count Dispatch's `GOMAXPROCS` defaults to), without which `loadgen run` refuses a server list. `run-step.sh` and `run-series.sh` call `loadgen` this way, and so does the continuation Job's cost run. |

When a build supports `migrate`, the stack runs it on the target database before starting Dispatch, with output in the Dispatch log.
A failed migration stops the command without starting Dispatch.
After a successful migration, the stack starts Dispatch with `DISPATCH_MIGRATE_STEP=on`, waits up to 30 s for `/readyz` to return HTTP 200 with `ready: true`, and then waits separately for `/healthz` to report both `ok` and `nats`.
A build record with `migrate_step: false` keeps startup's own migrations and the `/healthz` wait alone.
A build record with no `migrate_step` key does the same and logs its path and how to update it with `stack.sh setup`.
The stack runs `migrate --help` only when a binary has no build record, and uses the migrate step if that probe exits zero.

`setup`, `start`, `seed`, `reset`, `restart-dispatch`, `cold-restart`, `pg-statements`, `stop`,
`replay-seed-patch-check`, `replay-seed`, `replay-get` and `replay-prepare` take the run lock.
They are refused while another run holds it (One run at a time, above).

The processes:

- **Postgres** 18 from the selected native installation, with `vector`, contrib `btree_gin` and `pg_textsearch` 1.5.1, its cluster in the libc locale `LOADTEST_PG_LOCALE` (`C` by default) with encoding UTF8.
  `initdb` adds the root report's settings: `max_connections 800`, `shared_buffers 1GB`, `fsync on`,
  `full_page_writes on`, `synchronous_commit on`, `log_min_duration_statement 50ms` and `log_lock_waits on`.
  It also adds `track_commit_timestamp = on`, for the delivery latency from commit, `track_wal_io_timing = on`, for the WAL fsync time in `pg_stat_io`, and
  `unix_socket_directories = ''`, for TCP only. Its logs are in `$LOADTEST_ROOT/pg/log`.
  Every owned server start passes `-c shared_preload_libraries=pg_textsearch -c pg_textsearch.compress_segments=off`, independent of the installation's sample config.
  The compression is off as production's Cloud SQL flag sets it: `pg_textsearch` 1.5.1 cannot read a compressed posting block near a segment's end ([timescale/pg_textsearch#584](https://github.com/timescale/pg_textsearch/issues/584)).
  Before an owned start, `stack.sh` writes `log_parameter_max_length = 0` into the data directory's `postgresql.conf` where it is missing, so a statement that `log_min_duration_statement` logs carries no parameter values.
  A running server must include `pg_textsearch` in its preload list, and run with `pg_textsearch.compress_segments` off and `log_parameter_max_length` 0.
  Other libraries in that list do not cause a refusal.
  If the library is absent or either setting differs, run `stack.sh stop` and `stack.sh start`.
  This is the load test's own durable server and superuser, not `legion-testpg` or a supplied DSN.
  `psql`, shared `sql_dispatch`, replay's `pg_dump` and replay's `pg_restore` use only this installation's PostgreSQL 18 clients.
  A missing or wrong-major client is an error, never a reason to use a system wrapper.
- **The latency proxy**, `loadgen proxy -rtt 1ms -stats 127.0.0.1:<proxy_stats>`. It holds each
  chunk for half the round trip in each direction. Dispatch reaches Postgres through it. In the
  root report, `-rtt 1ms` added about 4 ms per round trip: `select 1` took 4.18 ms p50 through the
  proxy and 0.13 ms directly. A short sleep in gVisor oversleeps. With `-stats`, it also reads the
  Postgres wire protocol of every connection and serves its counts at `GET /stats` (Document
  rooms, below). The parse reads the chunks the relay has already copied, on its own goroutines,
  and never blocks the relay, so the delay is the same with or without it. Its CPU is in the
  `proxy cores` column.

  `stack.sh start` keeps a proxy that already runs. A proxy started from an older `loadgen` serves
  no wire counts, so after a `setup` that rebuilt `loadgen`, run `stack.sh stop proxy` and
  `stack.sh start`. A `stack.json` from before `proxy_stats` gains it at the next `setup`, which
  refuses while a stack process runs: `stack.sh stop` first.
- **NATS** with JetStream: `nats-server -js -a 127.0.0.1 -n <stack name> -m <monitor port>`, on a
  fresh store directory at each start.
- **The listener**, with `ENVOY_MACHINE_ID=<stack name>` and a random API token.
- **Dispatch**, with a random agent token and header identity
  (`DISPATCH_IDENTITY=header:X-Dispatch-User`, `DISPATCH_IDENTITY_HEADER_TRUSTED=1`). It reaches
  the stack's listener (`ENVOY_URL`) and NATS. It gets no `AWS_*` variables, so it calls no
  embedding model. `DISPATCH_WEB_DIST` is an empty directory. `DISPATCH_PPROF_PORT` is the pprof
  port.
  On the step-on path the stack omits `DISPATCH_METRICS_ADDR`: `envoy-dispatch config check`
  refuses it because no settings row reads it. The legacy path still sets it for historical builds.
  With no listener on that port, the 5 s sampler records each scrape as a failed read and the metric columns stay empty (Pools and admission, below).
- **The listener's latency proxy** (`envoy_proxy`), only under `LOADTEST_ENVOY_RTT` (run-step.sh
  `--envoy-rtt`): `loadgen proxy -rtt <d>` from `LOADTEST_ENVOY_PROXY_PORT` to the listener.
  Dispatch's `ENVOY_URL` names it; `loadgen` reaches the listener directly. `reset` starts it
  before Dispatch, and stops an earlier one first. Its log is `$LOADTEST_ROOT/logs/envoy-proxy.out`.

`stack.json` holds the stack name (`loadtest-<random>`), the two random tokens, every port,
every pid, `pg_bindir` and `postgres_version` (the version observed at setup).
It also records how the running Dispatch was started: `pg_direct`, `envoy_rtt` and `dispatch_log`.
A patch upgrade within PostgreSQL 18 at the recorded binary directory is allowed.
The data major and installation identity must still match.
Postgres process identity also checks `-D` against this root's data directory because native executables are shared across roots.
The file is mode 600. `loadgen` reads every endpoint and token from it.

## The seed

`stack.sh seed` makes the database that every step starts from. It takes 37 to 50 minutes on a
2-vCPU pod: 14 to 27 minutes for the issues and comments with the wait for the block index
(1,086 s and 1,600 s in two seeds on 2026-10-27, 14 minutes on 2026-10-29), and about 23 minutes
more for the references (2,232 s for the whole seed on 2026-10-29). It does these steps:

1. It creates database `dispatch` and starts Dispatch (log: `$LOADTEST_ROOT/logs/dispatch-seed.log`).
2. `loadgen seed` writes through Dispatch's API with 8 writers (log: `$LOADTEST_ROOT/logs/seed.log`):
   - 4 projects, `LGA`, `LGB`, `LGC` and `LGD`, with 400, 300, 200 and 100 issues.
   - One spec (`spec.md`) per issue. Every fifth issue (20%) gets a 40-50 KB spec with 18-row
     tables. The others get 4-12 KB specs with 4-row tables. Each spec has one `Revision token r0`
     line. Each table row has a unique cell `Requirement <project>-<n>-R<row> holds`, which
     anchored comments quote.
   - 8 comments per issue. Every second comment is anchored to a requirement cell. So each issue
     has 4 anchored and 4 plain root comments.
   - The route of each issue, in key order: issue i goes to session `ses-lg-<i>` (4 digits). Thus
     no step spends its warm-up on route changes.
3. `loadgen seed-refs` adds the `dispatch://` references, with 8 writers (log:
   `$LOADTEST_ROOT/logs/seed-refs.log`), so `GET /api/v1/issues/{key}/references` does the work it
   does in production:
   - 1,000 target documents, `ref-target-<n>.md`, on the 600 issues of `LGB`, `LGC` and `LGD`:
     target n on the n mod 600-th of them, in key order. No step writes a `ref-target-*` document,
     so the targets stay as the seed wrote them.
   - 19,471 versions in all. Each target's version count is drawn from
     `refs-sample-2026-10-27.json`, the per-member version counts of 160 production issues'
     references answers on 2026-10-27. Each target has 1 to 3 writers from a pool of 600, and the
     first of them creates it.
   - Each writer is a session actor whose origin is padded, so its one-actor author list encodes
     to 231 bytes, production's mean per version row.
   - One `references.md` per `LGA` issue i, in key order. It cites as many targets as the sampled
     issue at position i mod 160 had members, each as
     `dispatch://<KEY>/artifact/ref-target-<n>-md`. 310 of the 400 issues get one; the other 90
     cite nothing and get none.
   - The whole plan comes from one generator seeded 650, so every seed writes the same documents
     with the same writers.
4. With `--asks-census FILE`, `loadgen seed-asks` adds the populations for the ask and inbound
   references read limits (log: `$LOADTEST_ROOT/logs/seed-asks.log`). It runs before `seed-finish`,
   so every reset gets the same data. The seed metadata records the census's SHA-256; a different
   census or missing ID files require `--force` before the stack replaces the template.
5. `loadgen seed-finish` (`seedfinish.go`) runs while Dispatch still runs.
   It reaches Postgres directly, not through the proxy.
   It waits until the outbox publishes every seed event (at most 900 s).
   Then it waits until Dispatch's block-index backfill owes nothing (`document_block_versions` with a null version and `block_grammar_owed` both empty, at most 900 s; a build older than migration 0121 has neither table and skips this wait).
   A seed that still owed the backfill would give every step about 100 s of it in its window: Dispatch indexes 20 documents every 2 s.
   Then it deletes the idempotency keys of the reference writes (`request_keys`, a build older than migration 0137 has none), which protect retries during the seed only, and checks that none is left.
   Left in the template, Dispatch's sweep of keys older than a day would delete about 19,800 rows inside the window of every step on a seed older than that.
   Then it runs `vacuum analyze` and installs the commit-time trigger (`commit-trigger.sql`, which `loadgen trigger-sql` prints).
6. It stops Dispatch.
7. With `--min-events N`, it extends the event log to N rows (below), then runs `vacuum analyze`:
   the clones are written after `seed-finish`'s own analyze, so they need their own.
8. It writes `seed.meta.json` and renames the database to `dispatch_seed`, the template.

The seed content does not depend on the clock. Each issue's text comes from a generator seeded by
its project and number.

**The event-log extension.** A stale socket of the restart scenario resumes 12,600 events behind
the head, so the log has to hold at least 12,601 rows. The issue and comment seed writes 10,004
events, and the reference seed one more per target version and source document. `--min-events N`
clones `comment.created` events, as test data, until the log holds N rows: the seed's comment
events in id order, from the first one again when more are needed, each clone a new row on its
source's issue with that issue's next sequence number (the issue's `last_seq` moves with it),
`published_at` set (so the outbox publishes none of them) and `created_at` the time of the
extension. The clones carry their source's payload, so `comment.created` events repeat comment
ids; nothing in a step reads them but the replay and the issue event list
(`GET /api/v1/issues/{key}/events`), which shows each issue about three more comment events.
`--min-events 13000` holds the restart scenario's floor on a seed that holds fewer rows, and adds
nothing to one that already holds more. On an existing seed with fewer rows,
`stack.sh seed --min-events N` extends `dispatch_seed` in place, vacuums its event table and
rewrites `seed.meta.json`.

`$LOADTEST_ROOT/seed.json` is what `loadgen run` reads: the project keys and, per issue, its key,
project, `artifact_id` (the spec), `spec_name`, `spec_bytes`, `quotes` (the requirement cells),
`anchored_comment_ids`, `plain_comment_ids` and `route`. `loadgen seed-refs` reads the same file
for the issue keys.

`$LOADTEST_ROOT/seed.meta.json` records `migration` (the highest Dispatch migration applied),
`migrations` (every Dispatch migration version applied, in order), `build_commit` and `build_dirty` (the Dispatch checkout), `dispatch_commit`,
`dispatch_binary_sha256` and `dispatch_build` (the whole of
`$LOADTEST_ROOT/bin/envoy-dispatch.json`: the Dispatch that made the seed, another commit than
`build_commit` when `setup` ran with `LOADTEST_DISPATCH_COMMIT`), `created_at`, `seed_seconds`,
`postgres_version`, `corpus` (`dispatch-seed`, `issue-lists` or `issue-list-scale`, or `null` for a seed of no corpus), `counts` and `event_extension`. `counts` holds projects, issues, comments,
artifacts, artifact versions, `ref_targets` (the artifacts named like `ref-target-%`),
`ref_target_versions` (their versions), `ref_sources` (the artifacts named `references.md`),
`artifact_refs` (the rows of `refs` that point at an artifact) and events. `event_extension` is
`{min_events, cloned_comment_events}`, or `null` without `--min-events`. The reference plan writes
1,000 targets, 19,471 target versions and 310 source documents. Before the references and without
`--min-events`, one seed counted 4 projects, 1,000 issues, 8,000 comments, 1,000 artifacts, 1,000
artifact versions and 10,004 events.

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
   [A large test database](../../../docs/site/src/content/docs/dispatch/server/large-test-database.md) gives about 80 minutes and 14 GB). So
   the template holds exactly the selected build's migrations, at the base commit and at the head
   alike, and the seed command is that commit's own. Its output goes to
   `$LOADTEST_ROOT/logs/dispatch-seed-corpus.log` and to stderr, so a Job's log keeps it too.

3. Dispatch starts again on the corpus.
   `LOADTEST_CORPUS_BOOT_SECONDS` sets the `/healthz` wait, from 1 to 86,400 s, default 10,800 s.
   A build with the migrate step runs its release passes in `envoy-dispatch migrate` before this wait; the migrate command has no time limit.
   Then `loadgen seed` and `loadgen seed-refs` write their own projects `LGA` to `LGD`, so `seed.json` supplies the default event mix's targets.
   With `--polls`, `loadgen seed-polls` follows them, as in a seed of no corpus.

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
   Then Dispatch stops and starts again, with step 3's wait.
   This settles the list seed's decisions-step work in the template rather than leaving it to each step's reset.

5. `loadgen seed-finish`, the seed's last write, as above: the outbox, the block index, the
   reference keys, `vacuum analyze` and the commit recorder `public.loadtest_event_commits`.

6. Dispatch stops, `seed.meta.json` records `corpus: "dispatch-seed"`, and the database becomes
   the template.

`stack.sh seed` says how long the two long starts took: `the first boot on the corpus reported /healthz ok after N s` and `the boot after the list seed reported /healthz ok after N s`.
A wait of the stack that runs past half an hour says every half hour how long it has waited, the newest line of its log and the statement that has run longest on the seed's database.

**The corpus can be kept and used again.**
Keep a corpus dump to reuse the seed and its first boot.

- `LOADTEST_CORPUS_DUMP_OUT=<path>` dumps the database that step 2 filled to that path before step 3's boot (`pg_dump -Fd`, one job a CPU).
  `<path>.json` beside it names the Dispatch commit whose tree made it, its highest migration and `after_first_boot: false`.
  Once step 3's boot reports `/healthz`, Dispatch stops, a dump with `after_first_boot: true` takes the first one's place, and Dispatch starts again for the rest of the seed.
  The replacement includes that build's completed release passes.
  A run that fails before the second dump keeps the first.

- `LOADTEST_CORPUS_DUMP_IN=<path>` restores such a dump into the new database in place of steps 1 and 2 (`pg_restore -j`, log `$LOADTEST_ROOT/logs/corpus-restore.log`).
  Step 3 migrates the restored database to the selected build's schema and runs its release passes.
  Restore jobs build their indexes with `max_parallel_maintenance_workers = 0`: a `pg_textsearch` index build fails when it can launch no parallel worker, and one job for each CPU can take every worker slot.
  `seed.meta.json`'s `corpus_dump_in` is the restored dump's record, or `null` for a seed that restored none.

Either is refused without `--corpus dispatch-seed`, and so are the two together.
The input directory must hold `toc.dat`, and its `<path>.json` must parse as JSON.
For an output, the parent directory must exist and be writable, and `<path>`, `<path>.json`, `<path>.booted` and `<path>.booted.json` must not exist.
Neither path may end in `/`.
These checks run before Dispatch stops or the old seed is dropped.
Saving a dump when a seed already stands requires `--force`; a no-op seed does not make a dump.

`stack.sh seed` asks the loadgen at `$BIN` for `seed-lists -h` and the build record for its
tree before it drops anything, and refuses a tree without migration `20261224144057`, whose
`task_run_starts` the list seed writes, naming it, so a loadgen or a build that cannot
finish the corpus seed is refused with the old seed in place. Each step's reset clones the
template, so `reset`, `run-step.sh` and `loadgen run` work on it unchanged. Its database is about
15 GB, held twice while a step runs (the template and the step's clone), so `LOADTEST_ROOT` needs
about 40 GB.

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
   that a trigger keeps, so each such value is the one the build's own trigger
   keeps. It keeps the corpus in `$LOADTEST_ROOT/issue-list-corpus.json` (`-corpus-out` writes it
   elsewhere), whose keys the `{il_*}` placeholders read (Route mix, below), and prints the counts
   it reads back by SQL: each project's issues and open issues, the events, the issues below the
   largest subtree's root, the deepest level, and each priority's list.
   With `LOADTEST_ISSUE_LIST_PROFILE` set, `stack.sh` runs it with `-profile` at that value:
   `tenfold` is `issuelistseed.Tenfold`, production's shape at ten times the data,
   163,710 issues with `P01` at 75,580, subtrees of 8,690 and 5,250 issues,
   and the priorities' lists scaled by 163,710 over 17,502,
   which the issue list's Job's `v2-explain`, `v2-tenfold` and `v1-tenfold` modes seed (The issue list's checks in a Job, below);
   `tenth` is `issuelistseed.Tenth`, a tenth of production's size, 1,750 issues, to try the harness.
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

### The issue list's corpus at a count of issues (`--corpus issue-list-scale`)

The continuation cost run times the continued `/api/v2` lists over a seed at
ten times production's 17,844 issues of 2026-12-03, whose largest list must hold exactly the
corpus's issues, so its last page lies in a known chunk. `stack.sh seed --corpus issue-list-scale`
writes, on the database the seed builds, in this order (`common.sh` `seed_writes`):

1. Dispatch starts on the new database, which the build migrates: `envoy-dispatch migrate` before
   it starts, on a build with the migrate step, or its own boot on an older build.
2. `loadgen seed-issue-lists --issues "$LOADTEST_ISSUE_LIST_ISSUES"`: the issue list's corpus at
   `issuelistseed.ProductionAt(n)`, production's 25 projects `P01` to `P25` with each project's
   issues, open issues, trees and priority lists scaled from 17,502 to n, the projects' sizes
   summing to n (at n = 178,440, `P01` holds 77,057), as `--corpus issue-lists` writes
   `Production`. From `Tenfold`'s 163,710 issues on, its two large subtrees are `Tenfold`'s, 8,690
   and 5,250 issues below their roots, and it writes `Tenfold`'s open asks and read marks.
3. `loadgen seed-tokens`, the people's tokens.
4. `loadgen seed-finish`.
5. Dispatch stops, `seed.meta.json` records `corpus: "issue-list-scale"`, and the database becomes
   the template.

No `loadgen seed` and no `seed-refs` run, so the template holds the profile's issues alone: the
caller `person-0` reads exactly n issues in `GET /api/v2/issues`. `LOADTEST_ISSUE_LIST_ISSUES` is
required, a positive whole number, and `stack.sh seed` refuses it unset or otherwise before it drops
anything, as it refuses a loadgen whose `seed-issue-lists` takes no `-plan-only`. Before that too, and
where the kept seed is of this corpus, it refuses `--min-events`, `--polls` and `--asks-census`, whose
rows this corpus does not hold, and `LOADTEST_ISSUE_LIST_PROFILE`, which names a size of
`--corpus issue-lists`. A kept seed of another number of issues than `LOADTEST_ISSUE_LIST_ISSUES` is
refused, not kept. `ProductionAt`
refuses an n whose `P01` would hold more than 147,763 issues, the most whose ranks keep their
numbers' order (n up to about 342,000); `loadgen seed-issue-lists -plan-only` asks it before the drop.

### Read the references back

Two commands read what the reference seed wrote. Each needs Dispatch running, so each follows a
reset:

```bash
packages/envoy/loadtest/stack.sh reset
packages/envoy/loadtest/stack.sh loadgen refs-shape
packages/envoy/loadtest/stack.sh loadgen refs-fetch -out $LOADTEST_ROOT/references.tsv
```

`refs-shape` reads every `LGA` issue's references answer, with no query, and prints the members,
version rows and response bytes per issue (p50, p90, max, mean), the share of author lists that
differ and the author bytes per row. It passes when the mean version rows are within 25% of
production's 3,187, the distinct author-list share is in [0.03, 0.12], and the author bytes per
row are within 25% of 231. It prints `PASS` or `FAIL` and exits 1 on a failure.

`refs-fetch` writes one TSV row per seeded issue, in key order: key, status, ETag, body sha256 and
bytes. Two builds' answers compare row by row.

## `seed-asks`

`loadgen seed-asks --census FILE` writes to the local stack. Use `stack.sh seed --asks-census FILE`
to run it after `seed-refs` and keep its data in the reset template. Pass `--seed FILE` only when
the issue list is not at `$LOADTEST_ROOT/seed.json`.

The dated `asks-census-2026-12-03.json` holds production counts and sizes, not production
identifiers or text. Each population's observed percentiles apply to the number of members in
the stack, not to production's member count: the plan keeps the observed share of zero-count
members, pins the nearest ranks and the maximum, and interpolates the counts in between.
The plan comes from a fixed generator seed. `--plan-only` prints seeded and census member counts,
population totals and the number of Dispatch requests without connecting to the stack.
The production source is a census of the production database;
the largest response sizes are from the baseline day's measurements.
`comment_body_bytes` is the aggregate of ask-reply and thread bodies. The seed uses the two
separate distributions to choose body lengths; their interpolation does not also reproduce the
aggregate distribution exactly. It writes one byte where the census counted a legacy empty
comment the API can no longer create.
The seed dismisses zero-reply threads after creating their roots, in batches of up to 500
per reader.
A create takes a question of at most 1,000 UTF-16 units, and production still serves longer ones that were
written before that cap. `seed-asks` creates such a question cut to the cap, then stores it whole, as an ask written
before the cap holds it: in its row, its `ask.opened` event, that event's keyword version and revision 1 of its parts.
`--dispatch-seed` names the `dispatch-seed` binary whose `--stored-questions` writes them; `stack.sh setup` builds it
from the harness's tree into `bin/dispatch-seed-harness`, so a base run seeds as the head's does. Without that binary
`seed-asks` refuses a census whose plan holds such a question before it writes anything, and the committed census is
one. `stack.sh seed` asks `--plan-only --require-references` first, which refuses it too, so the old seed stays. The plan
refuses a census whose longest question and its option exceed the 32,000 units Dispatch ever took
for an ask's wording.

The committed census's `references` field contains `ordinary` (the same distribution shape) and
`largest` (exactly twenty `{"edges":[{"kind":"comment","count":123}]}` rows), sorted by total inbound
edge count, greatest first. Use the source kind from the API's `edges[].node.kind`, not the relation
name in `edges[].kind`. An unmeasured census can set `references` to `null`; the writer and
`--plan-only --require-references` refuse it. With `references` set to `null`, a plain
`--plan-only` reports the measured portion and says its request total does not include references.
If a combination of source kinds needs edges to different target types, the planner reports it
instead of substituting a different kind.

The write produces `seed-ask-ids.json` and `seed-readers.txt` beside `seed.json`. The first holds
the route targets, each project document's follow topic, the largest reader's login, and each
member's expected counts and answer sizes. The second has one login per line for
`loadgen run --readers`. After resetting the stack, run `loadgen seed-asks --verify` before driving
the mix. Verification reads every largest case and up to 200 ordinary members per population,
checks exact counts, and rejects answers below 90% of the seeded text lengths or below the
production byte minimum for a largest object.

## The read-limits run

Run on an otherwise idle Linux load-test worker, with a `LOADTEST_ROOT` of its own. Use the
same harness for both Dispatch commits but a fresh root for each. GNU `dd` must support
`iflag=nocache`; a failed cache eviction refuses the step.

```bash
packages/envoy/loadtest/read-limits.sh "$DISPATCH_COMMIT" --subscribers-commit "${SUBSCRIBERS_MERGE_COMMIT:-}"
```

Run the command above from the repository root.
`--dry-run` with a commit prints the step and its commands without starting a stack.
`--subscribers-commit` leaves the four subscriber routes report-only if omitted,
empty, or not an ancestor of the tested commit. It does not change their load.
`--duration WINDOW` (a whole number of `s`, `m` or `h`; default `30m`) sets the step's window.
`read-limits-verdict` gives no verdict for a window under 30 minutes, and `server-latency.md` still
judges each route: the negative control for these limits runs `--duration 5m`
against a server that adds 400 ms to each node load of the references read.

1. The wrapper builds Dispatch at the given commit and the listener and load generator from the
   harness checkout. It starts the stack and seeds the dated ask census and references.
2. The judged step resets to that seed. `run-step.sh --preflight COMMAND` runs after reset, passing
   the step directory as its last argument. The wrapper verifies the seed through its read routes
   and runs `loadgen run --preflight-mix judged|reported --route-mix FILE --readers FILE`. This
   sends each rendered mix line once with its own kind of caller. It refuses, before any connection,
   a mix with a `token` line or a placeholder that the seed's files do not fill. Every answer must be HTTP 200,
   except for a reported subscriber route answering `503 ENVOY_UNAVAILABLE` or
   `503 ENVOY_REFILLING`. The check and any such refusals are in the step's `preflight.log`.
3. `loadgen run --listener-census FILE` prepares the listener population for a local read-only
   step with no request warmup. `stack.sh loadgen` passes `LOADTEST_LISTENER_CENSUS` as the default
   file. The listener's production census supplies the ranges of live and unresponsive sessions,
   listed, ended and stopped interest rows, and topics. The wrapper takes the midpoint of the
   live range for `--sessions`; the registrar spreads heartbeats over the live sessions and
   replaces inbox-only sessions at the observed rate for at least 20 minutes before the window.
   It registers unresponsive cohorts once, early enough to pass the live window but not become
   gone, and only creates stopped rows if the census calls for them. The run logs and checks both
   lists at the window boundaries and fails if any count falls outside its range. The live sessions
   share the census's remaining topics, which follow the seeded documents the mix can read and the
   seeded issues in turn. Before that setup, a run whose mix reads issue or document subscribers
   reads those of one followed issue or document of each kind, and stops if the answer does not
   name the session that follows it; a `503 ENVOY_UNAVAILABLE` or `503 ENVOY_REFILLING` that
   outlasts the retries is only logged.
4. `run-step.sh --before-generators COMMAND` passes a command to `loadgen run` that runs after
   listener setup but before the timed requests. Here it calls `stack.sh cold-restart` to stop
   Dispatch and Postgres, evict the Postgres data files from the page cache, and restart both
   without resetting the listener or NATS. It waits for Dispatch's health check. The wrapper
   enables `LOADTEST_PG_STAT_STATEMENTS=1`: setup checks that the native installation supplies the extension, start
   preloads it, preflight creates it in the reset database, and `stack.sh pg-statements reset`
   clears its counters just before the window. The wrapper saves `stack.sh pg-statements table`
   as `pg-statements.csv` after the window.
5. The judged window is `1x:30m`, with no excluded request warmup, at **113.5208 reads/s**.
   **102.5208** is ten times the baseline of the 8 routes that it gives 1,000 requests or more in
   30 minutes. Each of the other 11 routes, the three absent from the baseline among them, gets
   **1 read/s**, so that its p99 is a percentile of 1,800 requests and not its slowest few.
   `routes-read-limits.txt` names the pinned baseline, the daily shares and the largest objects'
   shares. `--readers FILE` selects the seeded person logins, rather than the seven default
   people. The file's `# route=` lines give the required access-log patterns;
   `read-limits.sh --list-routes FILE` prints those patterns, and `read-limits.sh --rate FILE`
   the generator's rate.
6. Under `$LOADTEST_ROOT/read-limits-<commit>-<timestamp>/`, `loadgen server-latency --log FILE
   --window FILE --routes FILE --subscribers judged|reported --out FILE` writes
   `server-latency.md`, matching the access log to `window-requests.txt`. When the reducer writes
   a report, including on exit 1, the wrapper runs `loadgen read-limits-verdict --summary FILE
   --latency FILE --mix FILE --readers FILE --routes-v1 FILE --routes-v2 FILE --subscribers
   judged|reported`. `verdict.md` records delivery and latency, with the two route indexes taken
   from the tested binary. It names each route driven at 1 read/s with its rate at ten times its
   baseline, and gives the run's count of requests that waited 100 ms or more for a pooled
   connection and the longest wait.

## The references census

Use the same Dispatch reader for both commands. Pass its bearer in a token file, not on the
command line. The census makes one request at a time and starts at most two per second by
default; `--rate` changes the start rate and applies to retries too. It does not follow redirects.

```bash
"$LOADTEST_ROOT/bin/loadgen" refs-census ordinary --dispatch "$DISPATCH_URL" --token-file "$DISPATCH_TOKEN_FILE" \
  --draws refs-draws.tsv --n 2000 --out ordinary.json
"$LOADTEST_ROOT/bin/loadgen" refs-census largest --dispatch "$DISPATCH_URL" --token-file "$DISPATCH_TOKEN_FILE" \
  --candidates refs-candidates.tsv --out largest.json
```

- `refs-draws.tsv` has no header. Each line is `<kind><TAB><live row count><TAB><dispatch:// address>`.
  Repeat the total for the kind on each of its lines, in order by the MD5 of the database row's
  ID. Include every kind with live rows that the route addresses: issues, artifacts, document
  blocks, asks and their parts, comments and their blocks, messages and their blocks, and
  components. The command gives each kind its share of the sample, rounding up the kinds with
  the largest fractional remainders until the quotas sum to `--n`. `400` and `404` reads take
  the next draw of that kind; neither counts as an unreferenced node.
- `refs-candidates.tsv` starts with `# unlisted_upper_bound<TAB><bound>`. Each remaining line is
  `<upper bound><TAB><dispatch:// address>`. Bounds must apply to the route's full inbound edge
  counts. The command reads in descending bound order until the twentieth verified total is at
  least the next unread candidate's bound. It then checks that the twentieth total also covers
  the unlisted bound. It skips `404` targets, which are missing or not visible to this reader.
  A `400` or insufficient bounds leave the ranking unproven.
- Both commands count the unpaged `GET /api/v1/references?to=...` answer as sent, and retry a
  target up to three times on 5xx or transport failure. An exhausted retry or a short draw list
  leaves the census incomplete; use a fresh output path for each run.

`ordinary.json` contains the sample count, count with no edges, nearest-rank percentiles and
sample maximum. `ordinary.json.report.json` holds the identity from `GET /api/v1/whoami`, the
share with no edges, and the number of attempts by target kind and HTTP status (`transport`
when no answer could be read). It also records attempts on an incomplete ordinary run.
`largest.json` contains the twenty rows, each counting `edges[].node.kind`, sorted by total
edges. `largest.json.addresses.json` lists the corresponding addresses in the same order.

Copy `ordinary.json` and `largest.json` into the seed census's `references.ordinary` and
`references.largest` fields, respectively. Keep `references.ordinary.max` as the ordinary draw's
own maximum. `references.largest` holds the twenty largest verified nodes. Never commit the
inputs or sidecar files: they contain addresses or the reader's identity.

## The spec loop's seed

The Verified Linux spec loop has a seed of its own ([INFRA-988](dispatch://INFRA-988)), because
its records are not the shape of the one above: the loop's work is 891 proposals, each a Dispatch
issue whose requirement ids are comment threads on the proposal's part documents, with review
pages and a review index for each proposal its driver is live on.

| What the seed holds | Count |
| --- | --- |
| Proposals, one Dispatch issue each | 891 |
| Requirement threads, one comment row each | 334,536 |
| Superseding lines, a reply in their own thread | 130,066 |
| Bytes of thread text | 564,113,205 |
| Review pages | 6,057 |
| Review indexes, one per proposal the driver is live on | 536 |

Those are the loop's own counts of 2026-10-26, from `proposals-64796913-byid.tsv`: one row per
proposal, by requirement id. The file's totals are the seed's identity. `loop-seed-plan` refuses a
source file that disagrees with one of them, naming that total, rather than plan a different seed
under this one's name.

Four commands run in this order. The first needs no stack and no network; the second writes
through Dispatch's API, with the endpoint flags of the deployment it writes to (The guard, below);
the last two read Postgres directly.

```bash
packages/envoy/loadtest/stack.sh loadgen loop-seed-plan -out $LOADTEST_ROOT/loopseed.plan.json [-seed 1] [-rehearsal <n>]
packages/envoy/loadtest/stack.sh loadgen loop-seed-write -plan $LOADTEST_ROOT/loopseed.plan.json \
  -out $LOADTEST_ROOT/loopseed.meta.json [-project LOOP] [-workers 8]
packages/envoy/loadtest/stack.sh loadgen loop-seed-check -plan $LOADTEST_ROOT/loopseed.plan.json \
  (-pg <postgres url> | -pg-file <path>)
packages/envoy/loadtest/stack.sh loadgen loop-seed-export -plan $LOADTEST_ROOT/loopseed.plan.json \
  (-pg <postgres url> | -pg-file <path>) -out $LOADTEST_ROOT/loopseed.seed.json
```

1. **`loop-seed-plan`** turns the source file into the plan of the records a deployment must hold
   to carry the loop. It reads nothing from the network and draws every size from `-seed` alone,
   so one seed gives one plan on any machine. It records each part's counts and byte totals, never
   one record per thread: 334,536 thread records would make a file nobody can read, and the writer
   expands a part into its threads again as a pure function of the plan and the indexes.
2. **`loop-seed-write`** sends the plan through Dispatch's API: the project, one issue per
   proposal, each proposal's part documents in order, the requirement threads that anchor on their
   own quote rows in those documents with their replies and their resolves, and each live
   proposal's review pages and review index. A worker takes one proposal at a time and expands one
   part at a time, so a run holds one part's markdown and one part's threads per worker, never the
   plan's 334,536 threads or its 564 MB of bodies.
3. **`loop-seed-check`** prints one line per check — the proposal issues, the comment rows, the
   thread text bytes, the review pages, the review-page bytes, the review indexes, the part
   documents, and the documents past a cap, which must be 0 — and exits non-zero when one fails. A
   count the plan fixes exactly is judged exactly; a byte or row total is judged within 1%, since
   a deployment's own rendering and a refusal the run recorded both move a total by a fraction of
   a percent. Every expected number comes from the plan file, never from a constant typed again.
4. **`loop-seed-export`** writes `loopseed.seed.json`, which `loadgen run -loop-seed` reads: for
   every proposal its issue key, the artifact ids of its part documents with the last marked, the
   spare quote rows an anchored write can take, its review pages and review index, a capped sample
   of its open and of its resolved thread ids (`-threads-per-proposal`), and the requirement-id
   count a read or a write is drawn by. The file also carries the project key, the plan identity
   and the two search-term lists a requirement query reads by. A proposal the id map does not hold
   — a write the deployment refused — is recorded with what it has, and the file's missing counts
   say how many of each kind the export could not fill, so a run never reads nothing in silence.

**`-rehearsal n`** plans the first n proposals alone, for a stack too small for the whole seed. It
is a cut of the whole plan, not a plan of its own, so it writes byte for byte what the whole seed
writes for those proposals, and no second planner can drift from the one the loop's seed comes
from. The plan records the cut; every count `loop-seed-check` judges comes from the plan, so a
rehearsal is checked against its own totals, and both commands say so in their last line:
`loop-seed-plan -rehearsal 10` on this checkout planned 10 issues, 16 parts, 5,030 comment rows
and 16 review pages, with their byte totals, and marked the line `(a rehearsal of 10 of 891
proposals)`; `loop-seed-check` ended `all 8 checks passed (a rehearsal of 10 proposals, not the
loop's whole seed)`. An `n` at or above the source's proposal count gives the whole plan back,
unmarked.

The plan stays under the caps these records meet in Dispatch, because a write past one is a
refusal and not a slow write:

| Cap | What it bounds |
| --- | --- |
| 1 MiB | One document's comment margin, over every record it ever held (`internal/dispatch/docs/growth.go`); a write past it answers 413 `CAP_EXCEEDED`. |
| 256 KiB | One margin record: a comment and its replies, written whole at every change. |
| 1 MiB | One document's markdown (`internal/dispatch/pmdoc/elements.go`). |
| 65,536 bytes | One markdown element. |
| 32,000 UTF-16 units | One comment body (`internal/contracts/generated.go`); a longer body answers 400 `CAP_EXCEEDED`. Every body this seed writes is ASCII, so a body's bytes are its UTF-16 units. |

Under them, an earlier part's threads fill at most 95% of the margin cap and the last part of a
proposal stops at 70%; a part's markdown fills at most 95% of its cap, of which its quote rows and
spares take at most half and at most 16,384 rows, so the proposal's own text always has the other
half; and a proposal has at most 999 parts.

The last part of each proposal carries **64 spare quote rows that no thread uses**. They are what
a step's `requirement` writes anchor on: a new requirement thread needs a line in the document to
quote, and the 70% that part's margin stops at is what leaves room for the threads a run writes.
A run that takes all 64, or that meets a 413 on that document, opens a part document of its own
with 64 fresh rows and counts it (`summary.json` `loop.new_parts`, `loop.cap_exceeded`).

**`loop-seed-write` resumes, one object at a time.** Every created object is recorded in
`public.loadtest_loop_ids` — the plan that minted it, its kind, its logical path and its local id
— the moment it exists, as `replay-seed` records a logged id in `public.loadtest_replay_ids`. A
second run of the same plan against the same database reads that map whole at the start and skips
every write whose path it already holds, so a run over a plan the map holds any part of writes
exactly the objects the map lacks: a proposal written half way through has the rest of it
written, down to one reply of one thread. Every write also carries an idempotency key minted
from the plan's identity and that same path, so a retry of a write whose answer was lost adds
no second object either. Only a failure of the id map itself stops a run, since without it a
resume would write everything again. A refusal is data, not a failure: a 413, a 400
`CAP_EXCEEDED` or any other non-2xx answer is counted by route and error code, and every object
it left unwritable that the map does not already hold is counted as skipped — so what a run
reports as skipped is what the plan still lacks, and the run goes on. A write that landed with no
answer to give (`409 KEY_COMMITTED`, or a replayed 2xx reading `ANSWER_NOT_KEPT`) is no refusal:
the run reads what it made back from its route's own list (the project's issues, the issue's
documents or comments) by its title, name or body, records it and counts it written. Only one
that read finds nothing is counted, as `LANDED_UNREAD`.

**The map is a table of `public`, and every statement of this package names the schema of every
Dispatch table it reads.** Postgres's default `search_path` is `"$user", public`, so a schema
named as the database's login is stands in front of `public` for every unqualified name. A
`create schema` of this tool's under a login called `loadtest` made such a schema on the
deployment; Dispatch's own `create table if not exists` then built a second, empty copy of its
whole schema there at the next restart and served it, while the seed sat in `public`
(dispatch://INFRA-988). This tool now creates no schema at all — `public.loadtest_loop_ids`,
`public.loadtest_event_commits`, `public.loadtest_replay_ids` and
`public.loadtest_replay_anchors` are its four tables — and names `public.` in every statement, so
a login called anything at all reads the same tables.

On the local stack of a 2-vCPU pod at this checkout, the rehearsal of 10 proposals wrote 6,214
objects in 19m51s with 0 refusals; the same command again wrote 0 and skipped 6,214 in 60 ms;
`loop-seed-check` passed all 8 of its lines; and `loop-seed-export` wrote the run's seed.

## The embedding gate and the stub embedder

A step that starts the moment the seed ends would measure a deployment still embedding its own
fixture, and a meaning search over it would rank a fraction of the seed. So `seed-finish` waits:

```bash
packages/envoy/loadtest/stack.sh loadgen seed-finish (-pg <postgres url> | -pg-file <path>) \
  -url <dispatch url> -token-file <path> [-embed-timeout 8h] [-embed-progress <path>]
```

Without `-url`, `seed-finish` does what it always did (The seed, above) and says that it is not
waiting for meaning search. With `-url`, it also polls Dispatch's coverage report until nothing
lacks a vector, writing one entry per poll to `-embed-progress` (default
`$LOADTEST_ROOT/seedfinish.embed.json`), and the run's record keeps that progress. The gate has a
bound of its own, `-embed-timeout` (default 8h), because it waits on hours of the embed queue's
work rather than on a count Postgres settles in minutes.

It refuses rather than waits wherever waiting cannot help:

- **A deployment that holds none of the seed.** The coverage report counts no issue at all, so
  the database `-url` reads is not the one `-pg` was seeded, or the seed did not land. Nothing
  lacks a vector in a database that holds nothing, so without this the gate reported "meaning
  search covers the seed: 0 items current" and the seed finished 0; it is the only check of
  `seed-finish` that reads the deployment rather than the database, so a seed written to another
  database shows up here or nowhere.
- **No embedder.** The coverage report answers identity, place and model as null, so nothing the
  deployment holds is ever embedded. The refusal names `DISPATCH_EMBEDDER` and the
  `DISPATCH_AZURE_*` settings, and `loadgen stub-embed` as what stands in for Azure.
- **Rows Dispatch gave up on.** The refusal names what failed.
- **Coverage unreadable for the whole timeout**, and **vectors still lacking at the timeout**,
  which names what lacks them. A read that fails for now is no refusal: it is read again until the
  timeout has passed.

`loadgen stub-embed` is the Azure AI Foundry endpoint, stood in for a deployment that has no Azure
resource:

```bash
packages/envoy/loadtest/stack.sh loadgen stub-embed -key-file <path> \
  [-listen 127.0.0.1:8443] [-cert-out $LOADTEST_ROOT/stub-embed.pem] [-host <name or address>] [-throttle-every 0] \
  [-query-delays <file> [-query-delay-draw each-call]]
```

Dispatch's own client is the contract (`internal/dispatch/embed/azure.go`): the stub serves the
route and api-version that client posts to, answers one vector of 1,536 floats per input text, and
refuses what Azure refuses — a batch past 96 texts or 320,000 bytes of input, a width other than
1,536, and a request whose api-key header is not the key it was given. Each vector is derived from
its text alone, so the same text has the same vector in every process and on every machine: a seed
embedded twice ranks the same both times. It serves **https** with a certificate it generates and
writes to `-cert-out` as PEM, because Dispatch refuses an endpoint that is not an absolute https
URL with a host and no query or fragment (`cmd/dispatch/embedder.go`); whoever starts Dispatch
points `SSL_CERT_FILE` at that file and Dispatch trusts the stub with no other change.

**The pace is Dispatch's own, never the stub's.**
`DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE` bounds what Dispatch spends — 1,000,000 for the
production deployment — and background work gets two thirds of it. The stub answers as fast as it
can hash, which is faster than that pace, so a seed waits on Dispatch's queue and not on this
server. `-throttle-every n` answers 429 to every nth batch, which is the one way to exercise the
queue's throttle path without a real quota.

**A query call waits as long as production's do, given `-query-delays`.**
A query call (`input_type` `query`) is the one a reader waits for: a search, or a related-item
check, embeds its own text and waits for the vector up to its bound (`internal/dispatch/api`,
`embedQuery`). Answered as fast as a hash, that wait costs a run nothing, which production never
sees. `-query-delays <file>` names production's query embedding times, one a line in whole
microseconds: the `embed_us` of each record of `GET /api/v2/search-records` in the window read,
leaving out the records whose `embed_us` is null, which hold no time; the route answers at most
500 records a page, so a whole window is every page of it (`jq -r '.items[].embed_us // empty'`
over each page's body). The stub answers each query call that it would answer with vectors after
a time drawn from those times, or until its caller gives up, and the call's log line ends
`, query delay <n>us` with the time drawn, so a run's count and percentiles of what its embedder
drew come from the stub's log. A batch (`input_type` `document`) is the embedding
queue's, which the pace above bounds, and a refusal is what Azure answers before any model runs:
both are answered at once, and their lines name no delay. Without `-query-delays` every call is
answered at once. A line that is not a whole number of microseconds, 0 or more, and a file with no
time in it are refused naming the file and the line, before the port is taken. Each request whose
body the stub read names its model (deployment) on its line, as `model "<name>"`, so a run whose
Dispatch sends two deployments, as a hedged embedding call does, can tell their calls apart.

**`-query-delay-draw` selects how that time is drawn.**
Dispatch sends two calls for each query embedding at once and takes the first answer
(`embed.FirstOf`), so a run that compares two builds may need one search to meet the same times in
both. The flag needs `-query-delays`, and an unknown value is refused:

- `each-call`, the default: each call draws uniformly at random, apart from every other call.
- `by-text`: the call's text alone fixes its time, so equal texts take equal times in every process
  and every run with the same file.
- `by-text-second-apart`: as `by-text`, but the second call of a search takes a time of its own,
  which the text fixes too.
- `by-search`: both calls of one search take one time, drawn at random for each search, so a text
  searched often does not take the same time each time.

Another program computes the pick of the two text modes so: with `n` times in the file (blank lines
do not count) and `D` the SHA-256 of the text's UTF-8 bytes as the call carries it, the first call
takes time number `uint64(D[0:8]) mod n` and the second, in `by-text-second-apart`, time number
`uint64(D[8:16]) mod n`, each word read big-endian and the times counted from 0. For the text `abc`
and a file of 7 times those are times 2 and 0. A call of several texts, which Dispatch never sends
as a query, counts as their join with a newline.

The stub tells a second call from a first by what still waits, in every mode. A query call is the
second when a first call of the same text still waits for its time and has had no second yet;
otherwise it is a first. The deployment does not decide it, because both calls name one deployment
when `DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT` is unset, and then nothing on the wire tells them
apart. Each query call's line names the role before the delay, as `, query role first` or
`, query role second`, so the first calls less the second calls are the calls that found no partner.
A later search of the text starts a new pair, whose first call takes the first draw again in the two
text modes and a new one in the others.

Four limits follow, and a comparison has to allow for them:

- **Overlapping searches of one text.** When a second search of a text sends its calls while a call
  of the first search has no partner yet, the stub can pair calls of different searches. A Dispatch
  that sends one call for each search has no second calls, so there a search that overlaps another of
  its text is taken for that search's second call, and a third one starts a new pair.
- **A late second call.** A second call that arrives after its first was answered takes the first's
  draw in the two text modes, a new random one in the others, and is logged as a first. Dispatch has its answer by then.
- **A refused call.** With `-throttle-every`, a call answered 429 takes no role, so its partner
  counts as a call that found none.
- **Which call is first.** The first call is the one that arrives first, not the primary
  deployment's, so with two deployments a text's two times can change places between runs. The
  shorter of the two, which the search waits for, stays the same.

`LOADTEST_DISPATCH_ENV` names a file of `NAME=value` lines that `stack.sh` appends to Dispatch's
environment when it starts it. It is a file rather than a variable so a key never reaches another
process's argv or environment listing. These five lines point the local stack's Dispatch at the
stub:

```text
DISPATCH_EMBEDDER=azure
DISPATCH_AZURE_EMBED_ENDPOINT=https://127.0.0.1:8443
DISPATCH_AZURE_EMBED_KEY=<the key in the stub's -key-file>
DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE=1000000
SSL_CERT_FILE=<the stub's -cert-out>
```

## The reset

Every step starts from the same state, so the before and after runs of a fix start equal.
Before these steps, reset checks the actual template's migration ledger against the build under test and refuses a missing retired fill creator (Before and after across commits, below).
`stack.sh reset` does these steps:

1. It stops Dispatch and the listener.
2. It drops database `dispatch` and creates it again from the template `dispatch_seed`.
3. It restarts NATS on a fresh JetStream store, then the listener.
4. It stops the listener's latency proxy, and under `LOADTEST_ENVOY_RTT` starts it again with
   that round trip.
5. It runs `migrate` before starting Dispatch when the step's build supports it, then starts Dispatch and waits up to 30 s for `/readyz` on that path.
   With either startup path it waits up to 120 s for `/healthz` to report `ok` and `nats`.
   If a readiness check times out, it prints the end of the log and exits with status 1.

The generator's revision tokens start at `r0`, because the database is at the seed again.

## Before and after across commits

These examples run both builds on one seed, so neither build may still run one of the ten one-time fills that Dispatch has retired.
A build runs none of them when `git merge-base --is-ancestor fd07553d <commit>` exits 0.
An older build needs a seed of its own: name it in `LOADTEST_DISPATCH_COMMIT` or `LOADTEST_DISPATCH_SRC`, run `stack.sh setup` and `stack.sh seed --force`, then its steps.
On the seed of a build that has dropped the fills' tables it cannot start; on a newer seed that still has them it would run its fills, and send its older SQL until they end, while a step measures it.
`run-step.sh` refuses that pair only where the older build lacks a migration that the seed holds.
Nothing checks that an older build's fills ended on its own seed: before its steps, run the query under Migrations in `docs/site/src/content/docs/dispatch/running-dispatch.md` on `dispatch_seed`, without the tables that its schema lacks.
It has to answer `0`, and no wait changes the answer, since `seed` stops Dispatch before it names the database `dispatch_seed`, and each step runs on a copy.
On another answer, run that older Dispatch on `dispatch_seed` itself: after `stack.sh reset`, run `stack.sh stop dispatch`, set `dispatch_db` to `dispatch_seed` in `$LOADTEST_ROOT/stack.json`, and run `stack.sh start-dispatch`.
Once the query answers `0`, run `stack.sh stop dispatch`, then the steps.

```bash
packages/envoy/loadtest/stack.sh setup         # build this checkout's Dispatch, listener and loadgen
packages/envoy/loadtest/stack.sh start
packages/envoy/loadtest/stack.sh seed --force  # seed with a build that has loadgen seed-refs
LOADTEST_SRC=<older checkout> packages/envoy/loadtest/run-step.sh step-1x-before \
  --events 4 --sessions 400 --requests 60
packages/envoy/loadtest/run-step.sh step-1x-after --events 4 --sessions 400 --requests 60
```

Seed with a checkout that has `loadgen seed-refs`. The references are part of the seed, and a
loadgen older than them cannot write them: `stack.sh seed` asks that loadgen for `seed-refs -h` and refuses
to drop the template, naming the cause. The references add no Dispatch migration, so a seed with
them sits at the migration level a seed without them sat at, and an older build's steps run on it, unless that build needs a seed of its own (above).

`stack.sh seed` builds nothing. It uses the binaries of the last `setup`, so run `setup` with the
checkout that seeds first. `setup` builds `loadgen` from `LOADTEST_SRC` too, so that checkout must
hold this package. For an older Dispatch whose checkout lacks this package (or lacks a flag the
step uses), keep `LOADTEST_SRC` on this checkout and name the older one in
`LOADTEST_DISPATCH_SRC`: the same `loadgen` then runs against both builds.

```bash
LOADTEST_DISPATCH_SRC=<base checkout> packages/envoy/loadtest/run-step.sh restart-before <flags>
packages/envoy/loadtest/run-step.sh restart-after <flags>
```

`LOADTEST_DISPATCH_COMMIT=<rev>` is the other way to name that older Dispatch: `setup` then builds
`envoy-dispatch` alone from that commit of `LOADTEST_SRC`, in a `git archive` export of its
`packages/envoy` (The replay, below), and ignores `LOADTEST_DISPATCH_SRC`. Use it when the older
build is a commit of this checkout rather than a checkout of its own.

`run-step.sh` with another `LOADTEST_SRC` or `LOADTEST_DISPATCH_SRC` prepares the stack for that
checkout: it runs `setup`, which builds that checkout's Dispatch, listener and loadgen into
`$LOADTEST_ROOT/bin` over the ones the seed used, then runs `start` and `seed`.
Before reusing the template, `seed` reads its own `schema_migrations` ledger.
The shared guard refuses a seed missing any retired fill's creating migration that this build holds, even when the ledger's maximum is higher.
`stack.sh reset`, cluster resets and redeploys, and VM resets and seed adoption apply the same guard before stopping services or dropping a database.
`stack.sh start-dispatch` and `restart-dispatch` apply it to the database they start the stack's own Dispatch build on, which an older build may have left there.
`cluster.sh seed` and `vm.sh seed` refuse, before they write anything, a build whose commit or migrations they cannot read, since every later reset would refuse its seed.
A matching old build and old seed still work: creators absent from both do not count.

`prepare_stack` also compares `seed.meta.json` with `bin/envoy-dispatch.json`'s `migrations`, or the Dispatch checkout's migration files when there is no build record.
It refuses a build that lacks a version the seed metadata holds.
For other migrations the build holds and the seed lacks, it prints a note: Dispatch migrates each step's copy forward, but does not run retired one-time fills.
The general comparison falls back to maximum versions for older metadata, but the retired-creator guard still reads the actual template ledger.
An older build record without `migrations` uses its recorded commit's migration files from this checkout's git store for that guard.
A build record with `dispatch_binary_sha256` must match the executable beside it; a mismatch refuses a kept seed and a new one, and asks for `stack.sh setup` to write both again.
To measure one build alone, seed with it (`stack.sh seed --force`); for a build of another checkout or commit, name its Dispatch alone, with `LOADTEST_DISPATCH_SRC` or `LOADTEST_DISPATCH_COMMIT`, and leave `LOADTEST_SRC` on this checkout.
The seed ends in the `seed-finish` of the `loadgen` from `LOADTEST_SRC`, which can fail there after everything else is written:
one whose `seed-finish -h` lists `-boot-fills` refuses to run without that flag, which this `stack.sh` does not give, and one from before `fd07553d` waits up to 15 minutes for a retired fill and then fails, unless the Dispatch it seeds runs that fill.
`meta.json` records the build commit and whether the tree had uncommitted changes.

Committed rate at 1x varies from run to run. Across the runs of 2026-10-27 it was 0.34 to 2.14
events/s. The lowest ran a build at migration 0128 on a seed at 0120, with the block-index backfill
inside the step. With a seed made by the same build, eight 1x runs committed 0.74, 1.16, 1.38,
1.63, 1.77, 1.81, 1.83 and 1.95 events/s (median 1.70), each with the commit-order lock held in
99.6-100% of samples and 41-46 waiters (p50), and `box_busy_before` at most 1%. That number sees
only this pod's CPU: other pods on the same node are not in `/proc/stat`. So a before and after
compares several runs of each side (five or more), and their medians, not one run of each.

### Server time by read (`route-cost`)

After `run-step.sh` stops Dispatch, reduce its access log:

```bash
packages/envoy/loadtest/stack.sh loadgen route-cost --step "$LOADTEST_ROOT/runs/<name>" \
  --out "$LOADTEST_ROOT/runs/<name>/route-cost.json"
```

`--step` is required; `--out` defaults to `<step>/route-cost.json`.
The command writes the JSON report and prints it.
It reports seven rows, each named by its method and templated `route`, not by an issue's concrete path: `GET /api/v1/issues/{key}/events`, `GET /api/v1/inbox`, `GET /api/v1/references?to=`, `GET /api/v1/search` (the search path the default route mix sends), `GET /api/v1/issues/{key}/comments`, and the warm conditional reads `GET-IF /api/v1/issues/{key}/events` and `GET-IF /api/v1/issues/{key}/comments`.
The access line logs no query string, so the comment-list row holds the mix's comment reads with and without `?artifact=spec`.
For the same reason the driver tags each references request's `user_agent` with `loadgen-route-cost/references-to` or `loadgen-route-cost/references-from`.
Scheduled requests append the tag after their sequence number.
The references-to row holds only the first, and an untagged references line is refused rather than guessed to be a backlinks read.
The report skips only the exact preflight user agent `loadgen-preflight/1` before classifying references direction.
A GET-IF row holds the reads of a GET-IF route that sent a retained ETag.
Their user-agent tag is `dispatch-loadgen-conditional`.
The plain GET row of the same route holds neither those reads nor the route's unvalidated ones.

The measured window is `[window_start, window_end)` in the step's `meta.json`.
A request starts at its access line's `time` minus `elapsed_ms`.
Only starts in that window count, including requests that finish after the window.
Each row gives `count`, `not_modified` (its 304s), `other_non_2xx` (every other status outside 200–299), `p95_ms`, `statuses` (each status's count), `ended_after_window` and `outside_window`.
The p95 is over every status, 304s and failures included.
A GET-IF row also gives `unvalidated`: its route's reads that carried no ETag, `in_window` and `outside_window`.
None of them is in `count` or the p95.
The p95 uses `pct` in `sample.go`: sort elapsed milliseconds and select index `floor(0.95 × (count − 1))`.
These are server elapsed times, not the client's request latencies in `TABLES.md`.

The command exits nonzero, naming what, for a missing `meta.json` or `dispatch.log`, an absent or invalid window, a row with no request that started in the window, a references line with no direction tag, or a cut or unparseable line of a row.
A row with no request in the window is a missing measurement, never a pass: a GET-IF row whose window holds only unvalidated reads is missing, and no cold or combined p95 stands in for it.
It adds no latency gate.

#### Conditional reads (`GET-IF`)

A route-mix line whose method is `GET-IF` is a conditional read (Route mix, below).
Its name is `<caller> GET-IF <path template>`, so it stays apart from the plain `GET` route of the same template in `summary.json` and `TABLES.md`, and a route-mix file may hold both.
For each reader and rendered URL, a GET-IF route sends the ETag of its previous answer as `If-None-Match`.
The reader is the person a person's route reads as, a person's own agent token, or the shared agent bearer.
The user-agent tag is `dispatch-loadgen-conditional`.
With no ETag, as on the first read of a reader and URL, it sends no `If-None-Match` and uses `dispatch-loadgen-conditional-unvalidated`, which `route-cost` counts apart.
A 2xx replaces the retained ETag with its own, or drops it when it carries none; a 304 keeps the ETag it confirmed, or takes the one it names; a transport error or any other status changes nothing.
A GET-IF route's 304 is an answer, not a failure: `summary.json` counts it under the route's `tolerated`.
A plain `GET` route never sends `If-None-Match`.
`GET-IF` refuses explicit issue-list forms and dynamic paging placeholders (`{il_changed_after}`, `{il_page_offset}`, `{il_page_cursor}`).
A 304 has no page body to advance those cursors.
Use separate ordinary `GET` rows for forms, encoding, cycles and dynamic paging.

Scheduled route reads use this user-agent grammar:

```text
loadgen/1 <step> <sequence> [<tag>]
```

The sequence is a positive decimal integer.
Plain reads have no tag.
References reads append `loadgen-route-cost/references-to` or `loadgen-route-cost/references-from`.
Conditional reads append `dispatch-loadgen-conditional` or `dispatch-loadgen-conditional-unvalidated`.
Issue-list forms append `loadgen-issue-list/<form>` (Route mix, below).
`server-latency --window` joins the sequence without losing the tag.
`route-cost` reads that suffix and also accepts the captured unsequenced forms.
Those forms are `Go-http-client/1.1` followed by a references tag, or a conditional tag alone.
Unmeasured conditional priming uses the conditional tag alone and has no scheduled sequence.

`routes-conditional.txt` is the default mix plus two lines, `2 browser person GET-IF /api/v1/issues/{key}/events?after=0&limit=200` and `3 pod agent GET-IF /api/v1/issues/{key}/comments`.
Pass it with `--route-mix` to every step of both sides of a comparison.

So that the window's GET-IF reads carry validators, `loadgen run` primes them before the step's sessions register and before the load's clock starts, so nothing of the priming is measured.
It simulates the step's grouped request picker and identity draws on separate route, cycle, pager and cursor state, then reads each selected conditional key twice through its route, at most eight reads at once: first with no ETag, then with the ETag the first read retained.
No read is tried a third time.
`conditional-prime.json` records each pass's start, end, statuses, transport errors and validated reads, each key's two statuses, and how many keys hold no ETag for the load.
Its reader labels name a person, `agent`, or `token:<login>`, never a token value.
When a key holds no ETag, its first read after priming goes out unvalidated: in the window it counts in `unvalidated.in_window`, not in the warm row.
Priming changes neither the route mix nor the seed, the rates or the arrival schedule, and both sides of a comparison run the same priming.
A step whose route mix has no GET-IF route, and a replay step, prime nothing.

For a before/after comparison, use the same driver, route mix and seed against both Dispatch checkouts, repeat five matched pairs, and report each pair's counts and p95 plus each side's median p95.
Keep the commits and each step's set-aside status beside those measurements.

## The load

### Sessions

Each of N sessions (`ses-lg-0000`, `ses-lg-0001`, ...) works on one issue and watches four more:
session i has issue i mod min(N, 1,000), and the issues 37, 74, 111 and 148 places after it, with
the same wrap. A step with fewer than 1,000 sessions touches only the first N issues in key order.

- Each session registers with the listener as the pi plugin does: `POST /v1/interests/subscribe`,
  `self_subscribed: true`, port 0. It sends a heartbeat every 90 s. The heartbeats of all sessions
  are spread evenly. It advertises no capability, or with `--mention-frac` the capability `steer`
  (Comment mentions, below).
- A session subscribes nothing over core NATS: it is delivered to by the relay of its own
  consumer alone, so a core subscription here would count copies no plugin receives. The sessions
  share 50 NATS connections. `run.log` records the subscriptions (one relay subject per session,
  N expected), the sessions registered and the registration errors.

#### Consumer delivery

Each session does what the pi plugin does, since a session receives only what its own consumer
holds:

- It subscribes its relay subject, `notifications.envoy.deliver.<session>`, before it registers.
- Its registration carries `delivery: {consumer: true, epoch}`, with one random epoch per NATS
  connection. The run reads each answer's `delivery.mode`. `summary.json`
  `sessions.delivery` counts the sessions whose last answer was `consumer`, those whose last
  answer named no consumer, and those that got no answer at all. The listener refuses a
  registration it can give no consumer, so such a refusal is counted among the registration
  errors, and a step with any session not on consumer delivery measured a path that delivers
  nothing to it.
- It answers each relay frame `received`, then `done`, on the frame's reply subject. The frame is
  the session's receipt: the first frame of each stream sequence counts, matched to its write by
  the event id in the payload. A frame of a sequence that the session has received already counts
  as a duplicate, not as a receipt.

A relay frame carries the stream's store time of the event (`Envoy-Stored-At`). The **delivery
latency from publish** is the receipt time minus that time, over the same receipts as the other
latencies (`events.delivery_ms_from_publish`). Each relay frame is a row of `relay-frames.csv` in
the step directory.

`loadgen` subscribes `$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.>` on a connection of its own
and counts the pull requests on the stream's consumers, those of session consumers
(`s-<session>`) apart. The 5 s sampler also reads NATS `/jsz`: the JetStream consumers and API
requests.

The run counts the stream's consumers twice over, and the two counts answer different questions.
`sessions.stream_consumers` is `ENVOY_NOTIFICATIONS`'s own `consumer_count`, from the stream's
info, at the step's start and at its end: the session consumers, the listener's durable and
Dispatch's, and nothing else. Its two counts are what the step's health rule judges, by their
difference (A step whose stream gains more consumers than its sessions fails, above).
`resources.js_consumers_max` and
`js_consumers_last` are the 5 s sampler's `/jsz` count of every consumer the server holds, the
key-value buckets' watchers among them, so that number is larger and says nothing about one
stream.

#### The spec loop's sessions

A step with `loadgen run -unit-starts <per s>` runs the spec loop's own sessions beside the flat
`-sessions` population above, which a step without the flag still runs alone. There are two
classes, and `summary.json` counts each apart (`events.by_class`):

- A **unit session** is what the loop's spec work is made of. It starts, registers on its listener
  with consumer delivery, follows exactly one proposal's issue topic, heartbeats every 90 s while
  it lives, lives `-unit-life` (default `5m`), publishes one exit message on a team topic of the
  run's own (`notifications.team.loadtest-<nonce>.unit-exit`, which the stream carries, so the
  listener stores it and the driver is delivered it), unsubscribes its topics and stops
  heartbeating. There is no deregistration route: the listener's registry drops a session 300 s
  after its last write, so a session stops by going quiet. One proposal holds at most **30 unit
  sessions at once**; a draw past that goes to the next proposal by share, and the spill is
  counted.
- One **driver session** follows `-driver-topics` issue topics (default 614) and the units' exit
  topic for the whole step, as the loop's own driver does. With `-loop-listeners <urls>` the unit
  sessions round-robin over all but the last endpoint and the driver takes the last.
- A loop session of either class subscribes nothing over core NATS, as a flat session does not:
  it takes every message from the relay of its own consumer, on
  `notifications.envoy.deliver.<session>` alone, and answers each frame `received`, then `done`.
  Its receipts carry its own session id, which is what counts them by class.

What each class was owed and what it got is counted under the rule the session's own subscribe and
unsubscribe acknowledgements give, which the run records for every session it starts:

| Count | What it is |
| --- | --- |
| `expected` | (write, session) pairs the session was owed a receipt of: the listener acknowledged its subscribe before the write committed, and acknowledged its unsubscribe more than `-receipt-deadline` (default `1s`) after it. |
| `received` | Those a receipt arrived for. It counts a receipt of a boundary write too, so it is no subtraction of `expected`. |
| `lost` | Those expected that no receipt arrived for. |
| `duplicate` | The second and later receipts of one event id by one session. Each gives no delivery latency, since the first already gave one. |
| `boundary` | Pairs whose write committed inside an edge of the session's life. |

**A lost pair is named, not only counted.** A step whose accounting finds any `lost` pair writes
`lost-pairs.json` beside its `summary.json`, one record per pair (The step directory, below): the
count alone cannot say where a notification stopped, and the writes it is read from
(`public.loadtest_event_commits`) are dropped by the next step's reset.

**A boundary write fails nothing.** An edge is the subscribe still in flight, where the registry
may have held the interest or not when the event fanned out, or the last `-receipt-deadline`
before the unsubscribe was acknowledged, where the session's topics went away while the event was
still on its way. Neither delivery nor loss means anything there, and unit sessions start and stop
every `-unit-life`, so without this column a correct deployment would read as losing
notifications on timing alone. A write whose commit time Postgres did not keep
(`track_commit_timestamp` off), and every write of a session whose subscribe the listener never
acknowledged, is placed nowhere: the rule is a comparison of times, and there is no time to
compare.

### Event kinds

The event generator sends five kinds of write, each on its real route. Each write carries a
marker, `lgm<nonce><counter>x`: the run's nonce, 9 random decimal digits drawn when `loadgen run`
starts, then the write's counter in the run (1, 2, ...). `summary.json` (`config.marker_nonce`),
`meta.json` (`marker_nonce`) and the first line of `run.log` record the nonce. The run counts only
the commit rows and live frames whose marker carries its own nonce, so a run on a database that
earlier runs wrote to without a reset (`stack.sh loadgen run` resets nothing) still counts only its
own writes.

| Kind | Request | Primary event type | Marker field in the event |
| --- | --- | --- | --- |
| `comment` | `POST /api/v1/issues/{key}/comments` with `body` | `comment.created` | `payload.body` |
| `anchored` | The same, with `anchor: {artifact: "spec", quote}` on a seeded requirement cell | `comment.created` | `payload.body` |
| `reply` | The same, with `reply_to` a seeded root comment: an anchored root with probability 0.77, else a plain root | `comment.created` | `payload.body` |
| `edit` | `POST /api/v1/artifacts/{id}/edits`: one `replace` of `Revision token rN` with `rN+1`, with a `summary` | `artifact.version` | `payload.version.summary` |
| `upload` | `GET /api/v1/artifacts/{id}/text`, then `POST /api/v1/issues/{key}/artifacts` with `name: "spec.md"`, the same text with the token line changed, and a `summary` | `artifact.version` | `payload.version.summary` |

- The primary event types and marker fields were measured from the saved `envelope-*.json` files
  of a live step. The envelope's `payload` field holds the whole Dispatch event as a JSON string.
  The marker field is a path in that event.
- The 0.77 is from production: 1,217 of 1,576 replies were in anchored threads
  (the 2026-10-26 production write counts, §2 of the replay report of those writes).
- A write can add other events with its marker, for example an anchored comment's document
  snapshot or a reply's `comment.reopened`. `summary.json` counts them (`events.other_events`,
  `events.other_receipts`). The harness does not time them.
- Each write goes to one of the five issues of a random session. With probability `--human`, a
  person makes it: the request carries `X-Dispatch-User: person-<n>`, and route copies go to the
  agent topics. Otherwise the session makes it, with the stack's bearer token and
  `actor: {kind: "session", id}`.
- Edits and uploads to one issue run one at a time. The generator tracks each spec's revision
  token. When it does not see the response of an edit or upload, it reads the token from the
  document again (`GET /api/v1/artifacts/{id}/text`).

#### The spec loop's write kinds

A step with `-loop-seed` sends three more kinds, which read the loop's own seed and no other
(The spec loop's seed, above). They follow the five in the mix's fixed order, so a mix of the five
picks exactly as it always has.

| Kind | Request | Primary event type | What it sends |
| --- | --- | --- | --- |
| `verdict` | `POST /api/v1/artifacts/{id}/edits` on one of the proposal's review pages | `artifact.version` | One `replace` of the page's paragraph with one of the same size, drawn afresh, as the loop's verdict rewrites the review text it reads. The page, and so the op's find and its with, average 9,954 bytes. Two verdicts never draw one page at once; a verdict whose op did not apply re-reads the page and is counted (`loop.page_resyncs`). |
| `requirement` | `POST /api/v1/issues/{key}/comments` with an `anchor` | `comment.created` | A new requirement thread on the proposal's last part document, anchored on one of its spare quote rows (The spec loop's seed, above). A body averages 1,205 bytes, the loop's measured per-line mean. |
| `status` | The same with `reply_to`, then the thread's resolve | `comment.created` | A status change: a reply in an open thread and then its resolve, two requests; or, for 1.2% of them, a reply alone in a resolved thread, which reopens it (`loop.reopens`). A note averages 124 bytes. |

A status change's reply in a resolved thread appends `comment.reopened` in the same transaction
before its `comment.created`; that event is counted, not timed, as the other secondary events are.

### Event mix

`--event-mix` is a preset name or `kind=weight,...`. The weights are relative. A kind with weight 0,
or no weight, is not sent. `loadgen run` refuses, before any connection, an unknown kind, a weight
that is not a number, a negative weight, a kind given twice and a mix whose weights are all 0. It
also refuses a mix with `reply` or `anchored` when `seed.json` has no root comment ids or no
quotes, and one with `verdict`, `requirement` or `status` when the seed it was given holds no
review page, no spare quote row or no resolved thread for it: the loop's three kinds need the
loop's own seed (`-loop-seed`), and the refusal names the kind and what the seed lacks.

| Preset | Weights | Source |
| --- | --- | --- |
| `production-2026-10-26` (default) | `comment=3,anchored=33,reply=35,edit=22,upload=7` | The 2026-10-26 production write counts for 22:55-23:34Z: 153 plain roots, 1,495 anchored roots, 1,576 replies, 1,329 document versions (§2 of the replay report of those writes). The 3 to 1 split of the versions into edits and uploads is INFERENCE from the production profile's write counts: `editArtifact` 6, `uploadArtifact` 2 (§3 of the production CPU profile of 2026-10-27). |
| `report-2026-10-27` | `comment=50,anchored=30,edit=20` | The root report's mix, so that its 1x row can be compared. |
| `spec-loop-2026-11-03` | `verdict=106,requirement=48,status=50` | The Verified Linux spec loop's own writes over a driver day, as the issue's plan counts them: 106 verdicts and 48 requirement lines for every 50 status changes. It is the mix of a step driven against the loop's own seed, which is the only seed these three kinds read. |

### Two populations in one step

A step measures whether Dispatch carries the Verified Linux spec loop **on top of production's
own traffic**, so one `loadgen run` drives two populations at once: production's own, drawn from
`seed.json`, and the loop's, drawn from the loop seed. Give it both seeds:

```bash
packages/envoy/loadtest/stack.sh loadgen run -name step-6x -out "$LOADTEST_ROOT/runs/step-6x" \
  -seed "$LOADTEST_ROOT/seed.json" -loop-seed "$LOADTEST_ROOT/loopseed.seed.json" \
  -events 25 -requests 291 -baseline-events 4 -baseline-requests 60 -sessions 400 \
  -event-mix production-2026-10-26 -loop-event-mix spec-loop-2026-11-03 \
  -route-mix packages/envoy/loadtest/routes-spec-loop-2026-11-03.txt
```

| Flag | What it is |
| --- | --- |
| `-events`, `-requests` | The step's **totals**, both populations together. |
| `-baseline-events`, `-baseline-requests` | The portion of each total production's own population sends, from `seed.json`. The loop sends the remainder. Both are required with `-seed` and `-loop-seed` together, and refused without them. |
| `-event-mix` | The baseline population's write mix (default `production-2026-10-26`). A step whose only population is the loop's names that population's mix with this flag, as a loop step always has. |
| `-loop-event-mix` | The loop population's write mix (default `spec-loop-2026-11-03`). It applies only with `-loop-seed`. |
| `-route-mix` | The loop population's read mix. The baseline population reads the production routes loadgen holds embedded (`routes-2026-10-26-1719Z.txt`), which no flag names. |

Each population is read and refused on its own, before the first connection: `-event-mix`
against `seed.json` and `-loop-event-mix` against the loop seed, each refusal naming the kind and
what that seed lacks, and each population's read mix against its own seed. A kind one seed cannot
serve is never drawn from the other. A baseline portion above its total is refused by name
(`-baseline-events 40 is more than -events 4`).

Both populations share the step's sessions, its window, its marker counter and its in-flight cap.
Each session follows the issues it watches in **each** population, so it takes the writes of
both. The baseline draws its writes and reads on PRNG streams 1 and 2 and the loop on 4 and 5
(the loop sessions' starts are stream 3), so a step given one seed draws on 1 and 2 whichever
seed it is: one `-rng-seed` gives it the very schedule it always has.

`summary.json` counts the two together in `events` and `requests`, which is what the pass rule
reads (`loadgen curves`), and each apart in `populations`: per population its `name` (`baseline`
or `loop`), its `seed`, its `event_mix` and `route_mix`, its own `events_per_s` and
`requests_per_s` targets, and its own `events` and `requests` objects. The two add up to the
step's own. `TABLES.md` renders them as *Each population of a two-population step*, one row per
population. A step given one seed carries no `populations` key and behaves exactly as it did
before.

### The documents a step writes versions to (`plan-docs`)

Two of the five kinds write a document version: `edit` and `upload`. Which documents they hit is
decided before the run, by the event generator alone, so `loadgen plan-docs` prints it without a
stack and without a network:

```bash
packages/envoy/loadtest/stack.sh loadgen plan-docs -seed "$LOADTEST_ROOT/seed.json" -events 40 -sessions 1000 \
  -warmup 30s -duration 10m -rng-seed 1 -top 20 [-event-mix <mix>] [-json]
```

With the same inputs, it walks the event arrivals `loadgen run` sends. It draws each arrival,
then uses `planEvent` to draw the session, the issue and the kind. It counts the in-window `edit`
and `upload` writes on each issue's spec document (`seed.json` `artifact_id`). It prints the `-top` K
documents, most versions first, ties by artifact id: one artifact id per line, or with `-json` an
array of `{"artifact", "edits", "uploads", "versions"}`, `versions` being `edits + uploads`.

The plan is a pure function of `seed.json`, `-sessions`, `-events`, `-warmup`, `-duration`,
`-schedule`, `-event-mix` and `-rng-seed`. With `-schedule`, pass the same schedule as the step.
The window is its total duration, so omit `-duration` or give that total. The plan does not depend
on `-requests`, `-route-mix`, `-human`, `-grace`, `-live` or the clock, which draw from other
streams or none. With a step's flags, `plan-docs` counts the writes that the step plans, even
if the run later loses a write to an error. `cluster.sh step --typing` chooses its typed
documents with it (Browser typing, below).

### Route mix

The request generator sends GET requests at `--requests` per second, picked from a route-mix file.
One route per line. Blank lines and lines that start with `#` are skipped.

```text
<weight> <caller> <identity: person|person:<login>|agent|token> GET <path template> [trees | identity|gzip [trees] [cycle-priority|cycle-advances] [whole]] [group=<n>|readers=<n>]
<weight> <caller> <identity: person|person:<login>|agent|token> GET-IF <path template without dynamic paging placeholders> [trees] [group=<n>]
22 browser person GET /api/v1/issues/{key}
0.5 v1-advances person GET /api/v1/issues?advances={il_largest_priority} gzip trees
```

- The weights are relative and must be more than 0, but for a line of `readers=<n>`, whose weight is 0.
- `person` sends a login drawn from `--readers` in `X-Dispatch-User` (by default `person-0` through
  `person-6`), and `person:<login>` sends that one person on every request, a login of the stack's people (`person-<n>`). `agent` sends the stack's bearer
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
  Each request of a form carries `loadgen-issue-list/<caller>` as the tag of its User-Agent, by
  which the access-log report joins Dispatch's lines to the forms (The access-log report, below), and rides
  a client of its own that adds no `Accept-Encoding`, decodes nothing and times out at 140 s,
  above the 130 s bound of Dispatch's streamed listing, so a stream that reaches its bound is
  ended and logged by Dispatch, never by the client. Its body is read to its last byte and dropped
  as it arrives, but for a `changed_after` line's page, which the line's cursor reads, and a
  paging line's page, which its pager reads; a body that ends before its last byte counts in the
  route's `early_ends` in `summary.json`, apart from `transport_errors`, and as a failure.
- `cycle-priority` or `cycle-advances` after the encoding selects the next filter value
  within that form's scheduled rate, with a separate pager for each value (The INFRA-7548 mix, below).
  Cycled requests append `/<value>/<offset>/<last-observed-total>/<limit>` to that tag.
  The value is a label, never a priority id; `-1` means no total has been observed yet.
  `loadgen issue-list-forms` lists scheduled forms with their nested value paths;
  `-concrete-values` lists those paths separately, with no additional scheduled rate.
- `whole` after the encoding, on a line of `GET /api/v1/issues` alone, has the load client judge each body as it reads it to its last byte (`wholeread.go`):
  the body closes, holds each key once, and is a list, whose issues it counts,
  or a page, which holds as many issues as its `total`, `limit` and `offset` leave it, and which counts its `total`.
  The route's `whole` in `summary.json` holds `counts`, the reads by the count they answered, and `wrong`, the reads by what was wrong with a body that closed;
  a read that was refused or ended early is in neither.
  The rows of a mix that holds such a line are taken in turn, each due again one over its weight after it was due last, and not drawn at random,
  so a row read once in tens of seconds keeps its interval.
  Such a mix has no group, and such a line no value cycle and no paging placeholder.
- `readers=<n>` as a line's last word, on a line that names `whole`, makes it no scheduled request:
  n readers send it, each one request after another without a pause,
  from 5 minutes before the window's end (or from its start, where that is later) until the window ends,
  and each takes 1 MB of the body a second.
  The body under way at the window's end is read to its end.
  A reader waits a second after a read that was refused or ended early.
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
- A line whose one word after the template is `trees` sends `Dispatch-Trees: 1`, with either method.
  The option does not change the route's name, so different headers on the same template need different caller labels.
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

  - `{roster_middle}` and `{roster_end}`: time-only `after` positions for `GET /api/v2/agents`, written as `<RFC3339 time>,` and computed at each request.
    They are 45 s and 414.695 s before the request.
    The latter includes the fixture's 324.695 s lag and the 90 s heartbeat cycle.
    It selects a terminal band that can be empty, not an exact final page.

  - Only the loop's own seed fills six more, the first four from the proposal the request landed
    on (The spec loop's route mix, below): `{part_artifact_id}` and `{part_slug}`, the
    artifact id and the slug of one of the proposal's part documents;
    `{review_page_artifact_id}` and `{review_index_artifact_id}`, one of its review pages and its
    review index; `{search_term}`, a proposal name, which is the target of a requirement query;
    and `{status_term}`, one of the six words a thread's status ends under (`live`, `met`,
    `rejected`, `parked`, `withdrawn`, `other`).
  - Thirty-six more are the issue list's (`{il_*}`). Thirty-four are its corpus, which `loadgen run` reads from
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
    `{il_priority_2}` to `{il_priority_12}`, those of the lists after it by their size,
    and `{il_open_priority}`, the one whose open list holds 100 to 600 issues;
    `{il_big_last_offset_50}` and `{il_big_last_offset_250}`, the offset of the largest project's last page of 50 and of 250; `{il_keys_100}`,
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
  - `{ask_id}`, `{comment_id}` and `{doc_id}`: a random ask, comment thread root or unlinked
    project document, respectively. `{largest_ask_id}`, `{largest_comment_id}` and
    `{largest_asks_key}` name the largest ask, comment thread and issue ask list, respectively.
    `{ref_target}` draws an ordinary inbound-reference address and `{largest_ref_1}` through
    `{largest_ref_20}` name the twenty largest, in falling order. The renderer URL-escapes them
    for the `to=` query. These placeholders read `seed-ask-ids.json` beside `seed.json`, written
    by `loadgen seed-asks`. A stack seeded without `--asks-census` or a loop seed does not fill them.
    A mix that reads `{doc_id}` subscribers is refused when that file holds no document topics.

`loadgen run` refuses the file, with its line number, before any request when a line has:

- a field count other than 5 to 8 besides a final group marker,
- a weight that is not a positive number, or 0 on a line of `readers=<n>`,
- an identity other than `person`, `person:<login>`, `agent` or `token`, or a login that is not
  `person-<n>`,
- a method other than `GET` or `GET-IF` (writes belong to the event generator),
- `GET-IF` with an explicit issue-list form or a dynamic paging placeholder,
- a path template that does not start with `/`, or has a `{` or `}` without its pair,
- an unknown placeholder,
- a first word after the template other than `trees`, `identity` or `gzip`, any word after a leading
  `trees`, or a word after the encoding other than `trees`, a value cycle or `whole`,
- `whole` on another route than `GET /api/v1/issues`, or with a value cycle or a paging placeholder,
- `readers=<n>` on a line that names no `whole`, or with an n that is no whole number from 1,
- the same route as an earlier line.

It also refuses a file with no routes, and one that holds both a line that names `whole` and a group.

The default file, `routes-2026-10-26-1719Z.txt`, is built into the binary. It has 18 routes. Its
source is the request-source capture of 2026-10-26 17:19Z: 60 s of Dispatch's requests,
attributed to their callers. The capture gives the caller
groups: 39% one dashboard tab, 34% `dispatch read` calls, 17% Legion pods, 10% unattributed. The
split inside each group is INFERENCE from the capture's prose. These are the 18 routes of the root
report.

A request that the generator cannot start because 25,000 requests are in flight is dropped and
counted. 25,000 is more than 600 req/s × the 30 s client timeout.

#### The spec loop's route mix

`routes-spec-loop-2026-11-03.txt` is the Verified Linux spec loop's own mix, the reads its driver
makes over a driver day (decision D1 of [INFRA-988](dispatch://INFRA-988)'s plan). Every row's
caller is `loop`, as the default file names its callers `browser`, `cli`, `pod` and `other`, and
every row is an `agent`. Each row's weight is that read's share of the loop's reads; the seven add
up to 99, because the loop's remaining 1% is reads of no one shape.

| Weight | Route | What the driver is doing |
| --- | --- | --- |
| 13.7 | `GET /api/v1/issues/{key}/comments` | A requirement query by its owner |
| 13.7 | `GET /api/v1/search?q={search_term}&project={project}` | A requirement query by its target |
| 13.6 | `GET /api/v1/search?q={status_term}&project={project}` | A requirement query by its status |
| 24 | `GET /api/v1/artifacts/{review_page_artifact_id}/text` | A review page |
| 10 | `GET /api/v1/artifacts/{review_index_artifact_id}/text` | The index that lists a proposal's pages |
| 21 | `GET /api/v1/issues/{key}/comments?artifact={part_artifact_id}` | The requirement file of one part document |
| 3 | `GET /api/v1/issues/{key}/artifacts/{part_slug}/text` | The part document itself, by its file name |

Which proposal a request lands on is drawn in proportion to that proposal's requirement ids, as
each write's is. A route that uses one of the six placeholders is refused, naming the placeholder
and its route, when the step has no `-loop-seed`, and again when no proposal of the loop seed
holds the record that placeholder needs: a read of an empty id is no read. `{artifact_id}`, which
a plain `seed.json` run fills from its issue, is held to the same rule under a loop seed: it
needs a part document.

#### The sensitivity mix

`routes-spec-loop-sensitivity-2026-11-07.txt` is that same mix with its two meaning-search reads
served by the cheapest existing route that returns the same threads.
It measures one thing, for [INFRA-988](dispatch://INFRA-988)'s report, and is no part of the spec
loop's own load: what the loop costs when the requirement queries by target and by status are
served by a route that exists.
Those two queries have no route of their own in Dispatch, so the loop's own mix stands them in
with `GET /api/v1/search`, and one meaning search was measured on a 500,000-comment deployment at
about 230 ms of database CPU and 0.75 GB of shared-buffer touches, two HNSW walks over a 10 GB
index, which at 98.5 requests/s offers 6 to 7.5 of an 8-vCPU instance from those two rows alone.

The stand-in is the proposal's own comment listing, which the driver already reads.
The 13.7 of the by-target query and the 13.6 of the by-status query are added to that listing's
21, giving one row of 48.3: `routes.go` refuses two rows with one caller and one path, so the two
queries are folded into the row rather than carried beside it, and a reader of a step's route
table sees one 48.3 row where the mix means three reads.
Every other row and the total of 99 are the spec loop's.

Its limit, which any report of a run on it states: the listing answers a different question.
It returns the thread of a proposal the caller already names, where the loop's two queries ask
which threads match a target or a status.
No existing route answers those, which is what a run on this mix is for.

#### The INFRA-7293 mix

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
| `GET /api/v2/agents` | 1.0 | `limit=200` at the head of the list and after `{roster_middle}` and `{roster_end}`, a third each; a build that does not page by position answers those two 400 |
| `GET /api/v2/me/marks` | 1.0 | no kind, `kind=agent` and `kind=issue` |
| `GET /api/v2/issues/{key}/comments` | 1.0 | `LS-1` at `offset=0`, `offset=5000` and `offset=9950` |
| `GET /api/v2/artifacts/{id}/comments`, `GET /api/v2/issues/{key}/events`, `GET /api/v2/events` | 1.0 each | the big document at `offset=0` and `offset=5000`; `LS-1`; `limit=200` |
| `GET /api/v2/me` | 1.0 | a person, the shared token and a personal token, a third each |

The four comment lists, the two issue event lists, `GET /api/v1/events/log` and `GET /api/v2/events` ask for display trees at half their rate.
The lines that ask use caller labels `pod-trees` or `cli-trees`; the other half sends no trees header.

The table of the plan names each route's shapes and not their shares, so the split is this
file's: even over the shapes of `{key}`, and the big issue and the big document at 1 a second of
their route, the floor D3 gives a read of its own. The comment filter is the spec's id
(`{artifact_id}`), since the list filters on the anchor's artifact id, and a document's comment
list reads unlinked documents, since `GET /api/v1/artifacts/{id}/comments` refuses one linked to
an issue, which every spec of the stack's own seed is. The big issue, its anchor document and the
two documents are named by the ids the list seed gives them (`listseed.BigIssue`,
`listseed.ID("anchor-document", 1)`, `listseed.ID("document", 1)` and `("document", 2)`).

#### The INFRA-7548 mix

`routes-INFRA-7548.txt` drives each form of [INFRA-7548](dispatch://INFRA-7548)'s issue list, one
line a form and each line's weight its rate a second, so a step run with `--requests 10.98`, the
sum of the weights, drives each form at its rate over the issue list's corpus (The issue list's
corpus, above). Each line names its encoding, so each is a form (Route mix, above), and its caller
is the form's name. `TestTheIssueListMixNamesEveryFormAtItsRate` holds the file to the plan's
table of forms and rates, and every other committed mix but the other `routes-INFRA-7548-*` files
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

`routes-INFRA-7548-v1-tenfold.txt` is the mix of c-v1-tenfold, the `/api/v1` list at ten times the data,
over the corpus `seed-issue-lists -profile tenfold` writes:
one line a form, `--requests 8.77` in all, each line naming `whole`, so its rows are taken in turn (Route mix, above).

| Lines | Rate a second, each | Forms |
| --- | ---: | --- |
| pages | 0.2 | a page of 50 and one of 250 with no filter, of the largest project, of it with `status=done` and with `status=todo`, and its last page; a page of 50 with each other filter, and in `order=rank` alone and with `status=todo`, `label=`, `parent=` and `priority=` |
| whole lists of at most 5,000 issues | 0.2 | `parent=`, `pinned=true`, `route_status=unknown` and `no_holder`, the smallest project, the largest project's `status=todo` |
| whole lists of more | 0.025 | `label=`, `updated_since=`, `closed_since=`, `closed_before=`, `open=true`, `status=done`, `moved=true`, `priority=` a value, in either order, and `none`, `advances=none`, `any` and `any` with `own=true`, the largest project |
| the list of all issues | 0.01 | in each order |
| the lists of one priority | 0.07 and 0.09 | `advances=` each of the corpus's twelve priorities, 1 a second in all |
| `v1-slow-readers` | 0 | the largest project's list, `readers=4` |

The value of a filter is the one that most issues match:
`label=api`, `priority=3`, the parent of the most children, the priority of the largest list, and for a time filter a moment that no issue lies outside of.
`route_status=unknown` keeps nothing while the listener answers.
The lines read in turn as a person's own token, which sees every project but the seed's private one, and as `person-7`, who sees every project; the pinned forms read as `person-0`.
The list holds no access rule, so each reader reads the same issues, but while a project is private the server decides for each reader which parents and priority sources it hides.
`TestTheV1TenfoldMixReadsEveryFilterPagedAndWhole` holds the file to the query keys the route declares:
each filter in a page and in a whole list, so a filter the route takes and the mix lacks fails.
`limit`, `offset` and `after` place a page and `as_of` reads a past cut, so they are no filters.
`TestTheV1TenfoldMixReadsEachListAsOftenAsItsSizeAsks` holds the rates to the report's rule of the load.

`routes-INFRA-7548-v1-tenfold.counts.sql` counts by SQL the issues each form lists, one row a form,
over the issues, their parent chains and the priorities' tuples, and reads none of the tables that Dispatch derives from them.
Its `check:` rows are 0 where each value the mix writes out is the one most issues match, which holds for `Tenfold`'s corpus.
`TestTheV1TenfoldCountsCountWhatTheFormsList` runs it over `Tenth`'s corpus
and holds each form's count to the list a Dispatch built from the tree answers the load client.

### Editors

`--editors N` adds browser editors: N Yjs peers that type into the seeded specs over Dispatch's
document websocket, as the dashboard's editor does
(`packages/proof-editor/src/transport.ts`, `createDocumentConnection`).

- Editor i edits spec i mod D of the first D seeded specs in key order (`--editor-docs`), as the
  person `person-<i>`: the request carries `X-Dispatch-User: person-<i>`, the stack's header
  identity, which the document websocket takes as a person (`docs.Service.resolveSocketCaller`).
- It connects to `/ws/doc/{artifact_id}?schema_version=<pmdoc.SchemaVersion()>`, on Hocuspocus
  framing (each frame starts with the document's name). As `@hocuspocus/provider` does, it sends
  the token frame (the dashboard's token is its schema version), then sync step 1. It answers the
  room's sync step 1 and applies every update the room relays. It is synced once the room's sync
  step 2 has arrived.
- After sync, each socket sends its user and cursor awareness, renews it every 15 s, and changes its cursor state with each edit.
  `awareness_sent` counts successful awareness writes over the whole drive, including warm-up and reconnects.
  `awareness_received` counts awareness frames the browser sockets received over the same interval.
- The editors connect before the step starts, and the step waits, up to 2 min, until every editor
  is synced (`run.log`: `editors: <n> of <N> synced <t> after the first dial, before the load
  starts`); only then do the warm-up, the events and the requests start. Dialled under a load that
  saturates the server, an editor's upgrade can wait past its 10 s handshake timeout again and
  again, and an editor that is not synced sends nothing, so the step would measure a fraction of
  the editors' rate. An editor whose connection ends or fails connects again 1 s later, with a new
  copy of the document: the edits its old copy held that the room had not stored are dropped, and
  nothing sends them again (a real page keeps them and sends them after its reload). So a marker
  edit whose room closed with 4412 before storing it is lost by the editor, not resent.
- Each editor sends updates at `--editor-rate` per second, open-loop Poisson from the RNG seed
  (stream 3 + i, which also picks each update's word), from the step's start to the window's end.
  Where an update lands in the document comes from another stream, so a skipped update does not
  move the schedule. An update scheduled while its editor is not connected and synced is not sent;
  `not_sent` counts it by reason.
- An update is one keystroke's transaction on the editor's copy: it inserts a space and a word of
  the seed's vocabulary, with no marks, into the text of a top-level paragraph, at a position
  inside the text (never at its start or end). It never edits the document's first paragraph,
  which in a seeded spec is the `Revision token rN` line that the event generator's edits replace,
  nor a paragraph with more than one text run. The edit stays in the Proof schema.
- Every 50th update of an editor inserts, in place of the word, a space and a marker
  `lge<n>x`, with n in 12 digits: 16 bytes, unique in the step, inserted as one string, so the
  update's bytes hold it whole.
- The room answers every sync step 2 and update an editor sends with one SyncStatus frame, in
  order, unless it closes the socket first: 1 once what the room applied is stored, 0 when it did not take the whole update (a read-only
  connection, an update it refused, or one that waits for an earlier update). `acknowledged` and `refused` count these answers for the updates scheduled in the
  window.

The two latencies:

- **Relay**: from just before an editor writes an update to its socket, to when another editor of
  the same document reads the frame after which its copy holds the update (its state vector holds
  the sender's clock after the update). Each other editor of the document that was connected and
  synced when the update was sent counts one receipt. Both times are `loadgen`'s clock. The value
  includes `loadgen`'s own scheduling of its readers. A document with one editor has no relay
  latency; `TABLES.md` names those documents. That happens when N < 2D.
- **Durable**: from the same send time to the commit of the transaction that stored the marker's
  row in `doc_updates`. A probe finds the row over its own direct Postgres connection
  (`application_name` `loadgen-durable-probe`), not through the proxy. Every 10 ms it sends, in one
  pipelined batch, for each marker not yet found, `select d.version,
  pg_xact_commit_timestamp(c.xmin) from doc_updates d join public.loadtest_doc_update_commits c
  using (artifact_id, version) where artifact_id = $1 and version > $2 and position($3 in update) >
  0`, so it reads the documents with a marker pending only. `$2` is the highest version the probe
  had seen on the document before the marker was sent: its read of each document's head before the
  first editor connects, then the versions of the markers it found. The value ends at the commit of
  the transaction that stored the row, not at the look's answer, which can come long after it under
  load. The probe does not read that commit from the `doc_updates` row's own `xmin`: Dispatch
  rewrites a row in place when a guarded landing moves parked bytes out of it
  (`docs.landedGuardRewrites`) or a refusal cuts a client's bytes out of it
  (`docs.PgVersioned.RefuseGuarded`), and compaction folds it after 2 min, each of which gives the
  row a new `xmin`. It reads the `xmin` of the row's copy in `public.loadtest_doc_update_commits`,
  which `commit-trigger.sql`'s trigger on `doc_updates` inserts inside the storing transaction, for
  each row that holds `lge`, and which nothing rewrites. A marker row with no copy is never found,
  so it counts in `markers` minus `markers_found`. Postgres takes the commit time just before it
  flushes the commit to the WAL, so the value leaves out that flush and Dispatch's read of the
  commit's answer; the probe's own timing is not in it. The commit time needs
  `track_commit_timestamp = on`, which the local stack and the cluster copy set, and the trigger,
  which `loadgen seed-finish` installs: on a Postgres without either the probe does not start, and
  `durable_note` says which. The trigger adds one small insert to each storing transaction of a
  marker row (every 50th update of an editor), as the events trigger does to each event's. The
  commit time is Postgres's clock: on the local stack that is the box's clock, and elsewhere the
  value needs `loadgen` and Postgres on one clock, as the delivery latency from commit does. A
  marker not found 60 s after
  its send is given up: `markers` minus `markers_found`.

- **Delivery beyond the store**: for each marker update, each of its relay latencies minus that
  same marker's durable latency (`editors.delivery_over_store_ms`): the delivery delay one edit
  sees beyond its own store, paired edit by edit rather than as two percentiles over different
  edits. `editors.paired_markers` counts the markers with both a durable latency and a receipt.
  The durable side ends at the commit time (above), so a value also holds the commit's WAL flush
  and Dispatch's read of its answer. On one clock, a value below 0 is a delivery before the edit's
  commit.
- **Marker deliveries** (`editors.marker_deliveries`): for every in-window marker update, whether
  the probe found its row, how many other editors of its document were relaying when it was sent,
  how many of them received it by the step's end and the first receipt's delay, and its delivery:
  `delivered` when one received it, `not delivered` when it had a receiver and every receiver's
  connection lasted to the step's end or ended on the room's close frame (any code but 1006) without
  receiving it, and `unknown` when it had no receiver, or a receiver's connection ended with no close
  frame, on a read error or on a frame it could not read before receiving it. A receipt after the
  sender's own connection ended still counts. Of the markers the probe never found,
  `markers_delivered_not_found` were delivered (an editor read an edit the store never held),
  `markers_delivery_unknown_not_found` have a delivery that cannot be told, and
  `markers_neither_stored_nor_delivered` were neither.

The latencies count only the updates whose schedule is in the window, as the other workloads do.

### Open documents

`loadgen open-docs`, the open-documents drive, serves R2 of dispatch://INFRA-7432. It keeps a
whole-number multiple of production's peak of concurrently open documents open on the Dispatch at
`-url`. That peak is 35 documents, at 2026-11-30T23:13:45Z, with 49 sockets open to them. Each
document the drive holds has the size of its row of the reading and its row's count of sockets, so
multiple 10 is 350 documents and 490 sockets. Every socket types 1 update a minute, open-loop
Poisson. The drive chose that rate, and its report says so (`rate_chosen_by_drive`): production's
rate of edits is not read, since a browser's edit goes over its socket and writes no access line.
A room stays resident while one socket is in it, so the sockets alone keep each room resident; the
typing puts Dispatch's write path to work under that memory.

Four commands make up the drive and its measure:

- `loadgen open-docs` holds the documents open and writes `open-docs.json`.
- `loadgen open-docs-series` turns one run of the drive into `series.json`: each 15 s, each
  Dispatch process's working set and limit, and the documents open.
- `loadgen open-docs-day` turns a production day into the same form, with `peak.json` and, with
  `-dispatch-url`, the reading file.
- `loadgen open-docs-judge` judges one `series.json` and exits 1 naming each miss.

#### The reading file

`open-docs-2026-11-30.json` is production's peak and its mix, the reading of R1. `open-docs-day`
wrote it from the day 2026-11-30T04:00:00Z to 2026-12-01T04:00:00Z:

```bash
"$LOADTEST_ROOT/bin/loadgen" open-docs-day -project <project> -from 2026-11-30T04:00:00Z -to 2026-12-01T04:00:00Z \
  -dispatch-url <Dispatch's URL> -token-file <file> -mix-out open-docs-2026-11-30.json \
  -reading-link dispatch://INFRA-7432/artifact/open-documents-2026-11-30-md -out <dir>
```

Its source is Dispatch's access log in Cloud Logging: the project's `_Default` bucket, which keeps
a line 30 days, or, for a day older than that, the deployment's 90-day request-log view, which
`-view` names whole (`projects/<p>/locations/global/buckets/<b>/views/<v>`). Each document's size
comes from Dispatch's API.

| Field | What it holds |
| --- | --- |
| `day` | `from` and `to`, the day read. |
| `rule` | The rule a document is open by (below), as text. |
| `source` | `log`, the log read; `query`, the Cloud Logging filter, which reads closes up to `-close-margin` past the day's end; `view_after_30_days`, the `-view` a day older than 30 days needs; and `sizes`, where each document's size comes from: `GET /api/v1/artifacts/{id}`, the size of the newest version created at or before the peak (`versions.SizeOf`). |
| `readings_s` | The interval of the readings, 15 s. |
| `peak` | `documents`, `at` and `sockets`: the highest reading of the day (the first on a tie), its instant, and the sockets open at it. |
| `rows` | One row for each document open at the peak, largest first: `bytes`, its size, and `sockets`, the sockets open to it. The rows hold no document id. |
| `bands` | The size bands (`by` `size`: under 4 KiB, 4 to 16 KiB, 16 to 64 KiB, 64 to 256 KiB, 256 KiB or more, each holding its `min` and not its `max`) and the socket bands (`by` `sockets`: 1, 2, 3, 4 to 6, 7 or more, each holding both ends), each with `label`, `min`, `max` (`null` for the open band), `documents`, `share` (a percentage rounded to 0.1 by the largest remainder, so the shares of one kind add to 100.0) and, for a size band, `sockets`. |
| `reading` | The link of the reading document. |

`open-docs` refuses a reading file with no rows, a row of negative bytes or of fewer than 1 socket,
and a `peak` whose documents or sockets are not the rows' count and their sockets' sum.

#### Open, as the commands count it

A document is open while at least one `/ws/doc/{room}` socket with status 101 to it is open, and it
counts once however many sockets and processes hold it. Dispatch writes a socket's access line
once, when the socket closes, so a socket is open from `time − elapsed_ms` to `time` of its line
(`time − elapsed_ms` ≤ t < `time`). A refused upgrade (401, 503) is no socket. The commands read the
count each 15 s: a day's from its `-from`, a run's from the drive's first dial. An entry that is a
copy of another is dropped: in Cloud Logging, one with the same timestamp, pod and text (the
`_Default` bucket held 83 such copies of the day's lines); in an extract file, the same line; in an
`-access-log` file, the same line of the same process.

#### `loadgen open-docs`

```text
"$LOADTEST_ROOT/bin/loadgen" open-docs -url <Dispatch's URL> -multiple <M> (-project <KEY> | -docs <file>) \
  -token-file <file> [-warmup 5m] [-duration 1h] [-updates-per-minute 1] [-markers] -out <dir>
"$LOADTEST_ROOT/bin/loadgen" open-docs -recount <dir>
```

Copy c of row r of the reading is document c × R + r, where R is the reading's count of rows (35).
With `-docs seed`, the default, the drive creates each document as an issue of `-project`, 8 at a
time, as `loadgen seed` creates an issue as an agent: its spec is a `# ` heading and paragraphs of
the seed's vocabulary, of the row's size and with no table, so every byte is text a browser can
type into, and the 0-byte row's issue has no spec. It then reads each document's stored size and
refuses, naming each row whose document is outside max(64 bytes, 2%) of the row, before any socket
opens. `-docs <file>` takes the documents from a file of artifact ids, one a line, in place of the
seed. It reads the stored size of each id of the file once, and gives each document an id within
the same tolerance, each id used once. The rows' tolerances overlap, so it matches them as
intervals and sizes: the documents in order of their tolerance's upper end, lowest first, each
taking the smallest size not taken yet at or above its lower end, which gives every document an id
whenever the file holds enough. It refuses, naming each row that is short of documents, before
any socket opens.

Then it opens every socket, at most `-dial-concurrency` dials at a time. Socket k of document d is
an editor of `editors.go` (Editors, above) that logs in as `<person-prefix>-<d>-<k>` by the
`X-Dispatch-User` header alone, so the Dispatch at `-url` must take a person from that header, as
the local stack's and the cluster copy's do. A socket whose dial fails, or that the server closes,
dials again 1 s later; each connection is one record of the report. Each socket types from the
first dial to the end, on its own stream of `-rng-seed`: one word an update, after the first
character of any paragraph of its copy that holds one text run, the first paragraph included. A
copy with no such paragraph, as the 0-byte row's and a heading alone are, gets a new paragraph at
the end of the document that holds the word alone, as a browser's keystroke on an empty line
makes one. So every socket types, whatever its document holds. An update due while its socket is
not connected and synced is not sent, and counts by its reason.

At the first dial it prints `open-docs: measured from=<RFC3339Nano> to=<RFC3339Nano>`.
The cluster script uses these boundaries to wait for the remaining warm-up and timestamp owner observations.

The drive prints `open-docs: holding <n> documents, <k> sockets` on its standard output once every
socket is synced. If that has not happened by the warm-up's end, it prints there
`open-docs: holding <d> of <n> documents, <s> of <k> sockets at the warm-up's end`. It holds for
`-warmup`, `-duration` and one second more from the first dial, so the measured window's last
reading, at `started` + `-warmup` + `-duration`, falls while every socket is still open: Dispatch's
clock, which stamps the access lines the documents are counted from, runs some milliseconds apart
from the drive's. Then it closes each socket from its side with a close frame (normal closure),
waits at most 5 s for the room's close, and writes `open-docs.json`. A
SIGINT or SIGTERM ends the hold early the same way, and the report is written all the same. A
refusal of the seed or of the pick writes the report with the documents the drive has, and exits 1.

With `-markers` the drive also proves that no acknowledged edit is lost or stored twice.
Each update is a text of its own, `lgm<nonce><n>x`, typed at the end of a paragraph, so that no later update splits it.
The room's answer to an update is counted for that update's marker.
The sockets of a document are spread over every Dispatch address: each `-url`, and for an `http://` one each address its host name has, read again every 5 s.
A socket whose address leaves dials another one.
At the end the drive waits up to 2 min for the last answers and for the copies of each document to agree.
A copy is the live room of each Dispatch process, the state that a fresh load of the stored history gives, and each open socket whose every update was applied.
It reads the first two from `GET /api/v1/artifacts/{id}/_test/yjs-state`, so Dispatch needs `DISPATCH_TEST_HOOKS=1`; the drive refuses to start without it.
For a document with multiple sockets, every process serving one of its sockets must supply a live room.
An equal stored copy and browser copy alone cannot satisfy that requirement.
After all sockets have closed, it counts their final answers against a fresh stored-text read.
It then writes `markers.json` and `stored-text.jsonl`, and exits 1, naming each document and marker, when

- an acknowledged marker is not in the stored text,

- a marker is in it twice, or in the text of another document,

- the state vectors of a document's copies differ, or it has no copy beside the stored one, or

- no update of the run was acknowledged.

An unanswered marker can be in the text or not.
`-recount <dir>` makes the same count from the two files of an earlier run, with no Dispatch.
As a control of the count, delete one acknowledged marker from a copy of `stored-text.jsonl`: `-recount` then names it.

Without `-handover`, a recount states `handover not judged` unless `markers.json` retains earlier handover evidence.
To qualify a handover, run `-recount <dir> -handover <handover.json>` with the run's `open-docs.json` in the same directory.
The handover input contains `processes`, each with `process` and `ended`, and `owners`, each with `doc`, `at`, `owner` and `fence`.
Process names match `X-Dispatch-Process`.
`ended` is an RFC 3339 timestamp inside the measured window for a replaced process, or `""` for a process that remains.
Owner observations come from `doc_room_state`: `artifact_id` becomes `doc`, `owner` stays the opaque UUID, and `owner_fence` becomes `fence`.
`at` records when that row was read.
The recount derives the measured window from `started`, `warmup_s` and `duration_s` in `open-docs.json`, and retains that window, the process lifetimes and the owner observations in `markers.json`.
It keeps each document's processes whose socket lifetimes overlap the measured window.
It fails when a process has no lifetime, a multi-socket document has only one serving process, or no multi-socket document changed owner with a raised fence between two observations inside the window.
It also requires a process that served one of those documents to end strictly inside the window, and acknowledged markers strictly before and after the same document's observed owner move.
Old marker files remain readable, but their qualification fails as unproven when they lack valid acknowledgement timestamps.
Empty owners during release and observations outside the window cannot prove a move.
Replaced processes remain in the evidence and need no live room at the final capture.
A later plain `-recount` judges the retained handover evidence again.

| Flag | Default | What it sets |
| --- | --- | --- |
| `-dial-concurrency` | `16` | Socket dials in flight at most, 1 or more. |
| `-docs` | `seed` | `seed` creates each document as an issue of `-project`; any other value is a file of artifact ids, one a line, from which the drive picks each document by its stored size. |
| `-duration` | `1h0m0s` | The measured time, after the warm-up. More than 0. |
| `-handover` | (none) | With `-recount`, the process lifetimes and owner observations JSON for a handover judgment. Also needs `open-docs.json` in the recount directory. |
| `-markers` | `false` | Types markers and counts them at the end (above). Needs an `-updates-per-minute` above 0. |
| `-mix` | (none) | The reading file whose rows the drive holds open (`open-docs-day -mix-out`). Without it, the committed `open-docs-2026-11-30.json`, which the binary carries, so the drive runs from any directory; the report's `mix_file` then reads `open-docs-2026-11-30.json (embedded)`. |
| `-multiple` | (required) | Copies of each row of the reading to hold open, a whole number from 1 to 100. |
| `-out` | (required) | The directory `open-docs.json` is written in. |
| `-person-prefix` | `opendocs` | The start of each socket's login: socket k of document d logs in as `<prefix>-<d>-<k>` (`X-Dispatch-User`). |
| `-project` | (none) | The project the drive creates its issues in. Required with `-docs seed`. |
| `-recount` | (none) | A directory with an earlier run's `markers.json` and `stored-text.jsonl`, to count again. `-handover` adds or replaces its retained handover evidence. |
| `-rng-seed` | `1` | The seed of the specs' text and of every socket's typing schedule. |
| `-token-file` | (required) | A file holding Dispatch's agent bearer, for the issue creates and the size reads. It is never printed. |
| `-updates-per-minute` | `1` | Each socket's typing rate, open-loop Poisson; `0` types nothing. |
| `-url` | (required) | Dispatch's base URL, `http://host:port` or `https://...`; the sockets dial its `ws://` or `wss://` form. Repeat it to spread the sockets of each document over several; the issue creates and the size reads go to the first. |
| `-warmup` | `5m0s` | The hold before the measured time, from the first dial. 0 or more. |

#### `loadgen open-docs-series`

```text
"$LOADTEST_ROOT/bin/loadgen" open-docs-series -cgroup <cgroup.jsonl> -drive <dir>/open-docs.json \
  (-project <p> -namespace <ns> -run <id> | -lines <file> | -access-log <process>=<file> ...) -out <dir>
```

It makes a reading each 15 s from the drive's `started` to its `ended`. At each reading t it gives
each Dispatch process whose life the reading's interval (t − 15 s, t] overlaps (The files, below),
one a pod of the role `-role` in `cgroup.jsonl` or in a container snapshot, the highest working set
(`memory_current` less `inactive_file`) of its good samples in that interval, with that sample's
`memory_max` as the limit, and the documents open at t: every document (`all`), and the drive's own
(`drive`), from the lines whose caller is the report's `person_prefix` or starts with
`person_prefix-`: with the prefix `person-1`, the caller `person-10` is not the drive's. The
measured window is the drive's `started` + `warmup_s` for `duration_s`, or `-from` to `-to`; the
readings run from `started` to `ended` either way.

It takes exactly one source of access lines: Cloud Logging (`-project`, `-namespace` and `-run`
together: the container `envoy-dispatch` of the pods labelled `dispatch-loadtest/run=<run>`, from
the drive's `seeding_started` to `-log-settle` after its `ended`, which it waits for), an extract
file (`-lines`), or Dispatch's own stderr text, one file a process (`-access-log`). It refuses
(exit 1) a source with a socket line that has no caller, naming the source and how many of its
lines have none: only the caller tells the drive's sockets from another load's. Its Google calls
use the default credentials of the machine it runs on.

The completeness gate: each socket record of `open-docs.json` needs its access line, a 101 line of
its room and caller whose close is within 30 s of the record's `closed`, each line serving one
record at most. A record that never closed has none. `series.json`'s `drive.lines_missing` counts
the records without a line, and the command prints `lines missing: <n> of the drive's <k> sockets`
when it is not 0.

A process's end (`ended`) comes first from the container snapshots, when `-snapshot-before` and
`-snapshot-after` name them (`cluster.sh`'s `containers-before.tsv` and `containers-after.tsv`): a
`restartCount` that rose is `oom_killed` when the second snapshot's `lastState.terminated.reason`
is `OOMKilled`, and `restart` otherwise, and a pod in the first snapshot and not in the second is
`gone`, or `rollout` when `-snapshot-rolled` names it and its `restartCount` there had not risen.
Then a process whose good samples stop more than 30 s before the drive's `ended` is `gone`,
and any other is `running`.

| Flag | Default | What it sets |
| --- | --- | --- |
| `-access-log` | (none) | `<process>=<file>`: the access lines of `<process>` from Dispatch's own stderr text in `<file>`, as `kubectl logs` and `docker logs` print it, gzip or plain. Once for each process. |
| `-api` | (none) | A Google API base URL in place of Cloud Logging's, for a test server. It sends no token. |
| `-cgroup` | (required) | The run's `cgroup.jsonl`, the sampler's 5 s samples of each container. |
| `-drive` | (required) | The drive's report, `open-docs.json`. |
| `-from` | the drive's `started` + `warmup_s` | The measured window's start, RFC 3339, with `-to`. |
| `-lines` | (none) | The access lines from this extract file (`open-docs-day -lines-out`), gzip or plain. |
| `-log-settle` | `2m0s` | How long after the drive's `ended` Cloud Logging is read at the soonest, so that the lines of the drive's last sockets, which Dispatch writes as they close, have arrived. |
| `-namespace` | (none) | The copy's Kubernetes namespace, for Cloud Logging. |
| `-out` | (required) | The directory `series.json` is written in. |
| `-project` | (none) | The GCP project whose Cloud Logging holds the run's access lines, with `-namespace` and `-run`. |
| `-role` | `dispatch` | The role of `cgroup.jsonl` whose containers are Dispatch's processes, one a pod. |
| `-run` | (none) | The run id of the copy's pods (the label `dispatch-loadtest/run`), for Cloud Logging. |
| `-snapshot-after` | (none) | `cluster.sh`'s container snapshot at the run's end, with `-snapshot-before`. |
| `-snapshot-before` | (none) | `cluster.sh`'s container snapshot at the run's start, with `-snapshot-after`. |
| `-snapshot-rolled` | (none) | The pods that a roll of the run replaced, as `cluster.sh` saw them removed, in the form of its container snapshots (`containers-rolled.tsv`), with `-snapshot-before`. |
| `-to` | the window's start + the drive's `duration_s` | The measured window's end, RFC 3339, with `-from`. |

#### `loadgen open-docs-day`

```text
"$LOADTEST_ROOT/bin/loadgen" open-docs-day -project <p> -from <t> -to <t> [-view <whole view name>] [-lines-out <file>] \
  [-memory-out <file>] [-dispatch-url <url> -token-file <file> -mix-out <file> -reading-link <link>] -out <dir>
```

It reads one production day: the document sockets' access lines from Cloud Logging (the container
`-container` in the namespace `-namespace`, from `-from` to `-close-margin` past `-to`, since a
socket open in the day writes its line when it closes) or from an extract (`-lines`), and each
pod's memory from Cloud Monitoring (`kubernetes.io/container/memory/used_bytes` with
`memory_type=non-evictable` as the working set, `kubernetes.io/container/memory/limit_bytes` as the
limit, and `kubernetes.io/container/restart_count`, from `-from` to `-to`) or from an extract
(`-memory`). It keeps the sockets whose close is in [`-from`, `-to` + `-close-margin`) and that
opened before `-to`, and writes `series.json` and `peak.json`. With `-dispatch-url` it reads the
size of each document open at the peak, as of the peak, and writes the reading file to `-mix-out`.
It prints one line,
`peak: <n> documents at <t> (<k> sockets; by_process <n> at <t>; instant_max <n> at <t>; quietest_hour <t> peak <n>)`,
then the files it wrote. Its Google calls use the default credentials of the machine it runs on.

| Flag | Default | What it sets |
| --- | --- | --- |
| `-api` | (none) | A Google API base URL in place of Cloud Logging's and Cloud Monitoring's, for a test server. It sends no token. |
| `-close-margin` | `36h0m0s` | How far past `-to` socket closes are read. 0 or more. |
| `-container` | `envoy-dispatch` | The Kubernetes container name, for Cloud Logging and Cloud Monitoring. |
| `-dispatch-url` | (none) | Dispatch's base URL, for the size of each document open at the peak. Requires `-mix-out`. |
| `-from` | (required) | The day's start, RFC 3339. |
| `-lines` | (none) | Read the socket lines from this extract file (gzip or plain) instead of Cloud Logging. |
| `-lines-out` | (none) | Write every socket-route line read to this extract file. |
| `-memory` | (none) | Read the pods' memory from this extract file instead of Cloud Monitoring. Only the points of the window count, as from Cloud Monitoring: a pod with no working-set point from one reading interval before `-from` to `-to` is no process of the window, and a rise of its restart count outside that span is no restart of it. |
| `-memory-out` | (none) | Write the memory extract read to this file. |
| `-mix-out` | (none) | The reading file's path. Requires `-dispatch-url`. |
| `-namespace` | `dispatch` | The Kubernetes namespace, for Cloud Logging and Cloud Monitoring. |
| `-out` | (required) | The directory `series.json` and `peak.json` are written in. |
| `-project` | (none) | The GCP project id. Required to read Cloud Logging without `-view`, and to read Cloud Monitoring (without `-memory`). |
| `-reading-link` | (none) | The reading document's link, which the reading file records as `reading`. |
| `-to` | (required) | The day's end, RFC 3339, after `-from` by a whole number of 15 s cadences: the day's readings run each 15 s from `-from` to one cadence before `-to`, and any other span is refused. |
| `-token-file` | (none) | A file holding Dispatch's bearer, for the size reads. It is never printed. |
| `-view` | (none) | A whole Cloud Logging view name, `projects/<p>/locations/global/buckets/<b>/views/<v>`, read in place of the project. |

#### `loadgen open-docs-judge`

```text
"$LOADTEST_ROOT/bin/loadgen" open-docs-judge -series <dir>/series.json [-target N] [-measured-from t -measured-to t] \
  [-count drive|all] [-out <dir>]
```

| Flag | Default | What it sets |
| --- | --- | --- |
| `-count` | `drive` when the series has a drive, else `all` | The documents count judged: `drive` (the drive's own) or `all` (every document). A day has no drive count, so `-count drive` refuses a day. |
| `-measured-from` | the series' `measured.from` | The measured window's start, RFC 3339, with `-measured-to`. |
| `-measured-to` | the series' `measured.to` | The measured window's end, RFC 3339, with `-measured-from`. |
| `-out` | (none) | The directory `judge.txt` and `open-docs-judge.json` are written in. Without it the judge writes no file. |
| `-markers` | `false` | Reports the per-reading document share without failing below 95% during a marker run. Missing readings and every other judgment still fail. |
| `-series` | (required) | The `series.json` to judge, of `open-docs-series` (a run) or `open-docs-day` (a day). |
| `-target` | the series' `target` | The target of documents, 1 or more. |

#### The files

`open-docs.json` is the drive's report. Its times are RFC 3339 in UTC with microseconds; a time the
drive never reached is `null`.

| Field | What it holds |
| --- | --- |
| `urls`, `markers` | Each `-url`, and whether the drive typed markers. |
| `url`, `multiple`, `mix_file`, `mix_sha256` | The first `-url`, `-multiple`, `-mix` (`open-docs-2026-11-30.json (embedded)` without it) and the reading file's sha256. |
| `rate_per_minute`, `rate_chosen_by_drive` | `-updates-per-minute`, and `true`: the drive chose the rate. |
| `warmup_s`, `duration_s` | `-warmup` and `-duration`, in seconds. |
| `person_prefix` | `-person-prefix`. |
| `seeding_started`, `seeded_at` | The start and the end of the seed, or of the pick of `-docs`' documents. |
| `started`, `holding_at`, `ended` | The first dial, the first time every socket was synced, and the time every socket had closed. |
| `documents` | Each document held: `id` (its artifact id), `row`, `target_bytes` (its row's size), `stored_bytes` (`null` when its size was never read) and `sockets`. |
| `sockets` | One record for each connection a socket made: `doc` (the artifact id, the room of its access line), `caller`, `process` (the Dispatch process the upgrade answer's `X-Dispatch-Process` header named, `""` for none), `opened` and `closed` (`""` for a connection that never closed). |
| `connects` | The connections opened. |
| `connect_failures` | The dials that failed, by reason: `http <status>` for an upgrade the server refused (`http 503` past the server's caps; The bounds, below), `dial` for any other. |
| `closes` | The connections the server ended, by close code (`1006` for one with no close frame), or `read error`. The drive's own closes at its end are not among them. |
| `updates` | `sent`; `acknowledged` and `refused`, the sent updates the room answered with SyncStatus 1 and 0; and `not_sent`, the updates due that were not sent, by reason (`disconnected`, `write failed`). Every socket types into its copy, so the editors' reason `no paragraph` never occurs here. |
| `awareness_sent` | Successful awareness writes over the whole drive, including warm-up and reconnects. This is not a count of server PostgreSQL notifications during an outage. |
| `awareness_received` | Awareness frames the browser sockets received over the whole drive, including warm-up and reconnects. |

`markers.json` holds the `nonce` of a `-markers` run and, for each document, its `id`, `sockets`, final `acknowledged`, `refused` and `unanswered` marker numbers, and its `copies`, each a `source`, `process` and `state_vector`.
An optional `acknowledged_at` map holds the RFC 3339 receipt time of each acknowledged marker, keyed by marker number.
`serving` names the processes serving the document at the live-copy capture.
After a handover recount, `processes` names its processes during the measured window and `handover` retains the window, process lifetimes and owner observations.
`stored-text.jsonl` has one line for each document, its `id` and its stored `text`.

`series.json`, schema 1, is the form the judge reads: `open-docs-series` writes it of kind `run`,
and `open-docs-day` of kind `day`.

| Field | What it holds |
| --- | --- |
| `schema` | `1`. |
| `kind` | `run` (one run of the drive) or `day` (a production day). |
| `source` | Where the access lines and the memory were read. |
| `cadence_s` | `memory` and `documents`, the interval of each kind of reading in seconds: 15 and 15 in a run, 60 and 15 in a day, whose memory is Cloud Monitoring's 60 s points. |
| `target` | The target of documents: in a run, the documents the drive held (`open-docs.json` `documents`); in a day, the peak. |
| `measured` | `from` and `to`, the measured window: in a run, the drive's `started` + `warmup_s` for `duration_s`, or `-from` and `-to`; in a day, the peak's instant, both. |
| `drive` | `null` in a day. In a run: `caller_prefix` (the report's `person_prefix`), `seeded_at`, `started`, `warmup_s`, `duration_s`, `sockets` (the report's socket records) and `lines_missing` (the completeness gate). |
| `documents` | Each reading of documents: `at`, `all` (every document open) and `drive` (the drive's own; `null` in a day). |
| `processes` | Each Dispatch process: `name` (its pod), `first` and `last` (its first and last good sample in a run, `""` for a pod of which `cgroup.jsonl` holds none; its first and last point in a day), `ended` and `readings`. |

A process's `ended` is `running` (it ran to the end), `rollout` (a day's pod whose points stop more
than 120 s before `-to` with no restart, or a run's pod that `-snapshot-rolled` names), `restart` (its restart count rose), `oom_killed` (a run's
container the kernel killed for its memory) or `gone` (a run's pod that left, or whose samples
stopped more than 30 s before the drive's end). Its life in a day is its first to its last point.
In a run with the container snapshots (`-snapshot-before` and `-snapshot-after`, which
`cluster.sh` gives), it starts at the first reading when the snapshot before the drive names its
pod (it was there when the drive started), else at its first good sample, and it ends at the last
reading when the snapshot after the drive names its pod (it was there when the drive ended), else
at its last good sample. A pod that a snapshot names and of which `cgroup.jsonl` holds no good
sample is a process too, with every reading missing and its `ended` from the snapshots alone; it
lives at the first reading alone when only the snapshot before names it, and at the last reading
alone when only the snapshot after does. In a run without them, as on a VM or through
`-access-log`, only the sampler says which processes ran: each pod that a sample of the run in
`cgroup.jsonl` names, good or the sampler's error line, is a process (a line naming no pod names
none), and it lives over the whole run, so a read the sampler missed is a missing reading. Such a
run also fails on a Dispatch pod replaced just before the drive started, whose last error line
can fall inside the run; on a cluster, give `-snapshot-before` and `-snapshot-after` as
`cluster.sh` does. A run's process whose good samples stop more than 30 s before the drive's end is
`gone`, a miss of `processes`; one the sampler never read well has every reading missing, a miss of
`readings`. Its `readings` are at each time t of the memory
cadence whose interval (t − the cadence, t] overlaps its life, each `at`, `working_set` and `limit`
in bytes, and `limit_text` when `memory.max`'s text is not a number (`max`, no limit). A missing
reading has `working_set` and `limit` `null`: its interval holds no good sample (a run) or no point
(a day). A missing limit is a reading with a `working_set` and a `null` limit: in a run, a sample
with no `memory_max`, or whose `memory_max` is `max`; in a day, no limit point within 60 s of the
working set's.

`peak.json`, of `open-docs-day`:

| Field | What it holds |
| --- | --- |
| `documents`, `at`, `sockets` | The peak: the highest reading (the first on a tie), its instant and the sockets open at it. |
| `by_process` | `count` and `at`: the highest reading when a document counts once for each process that holds a socket to it, without R1's once-across-processes rule (41 on 2026-11-30, against the peak of 35). |
| `instant_max` | `documents` and `at`: the highest count at any instant, between the readings too. |
| `quietest_hour` | `from` and `peak`: the hour from `-from` whose highest reading is the lowest, and that reading. |
| `open` | Each document open at the peak: `room` (its artifact id) and `sockets`, most sockets first. |

The line extract, which `-lines-out` writes and `-lines` reads, is one JSON object a line,
`{"timestamp", "time", "pod", "room", "status", "elapsed_ms", "caller"}`, without `caller` where the
source gave none: every socket-route line read, of any status and with its copies, in the order
read, gzip when the file's name ends in `.gz`. The memory extract, which `-memory-out` writes and
`-memory` reads, holds `source`, `window` (`[from, to]`), `metrics` (the metric of each series),
and `working_set`, `limit` and `restart_count`, each a list of `{pod, points}` with each point a
`[time, value]` pair.

`judge.txt` holds the judge's lines as it prints them (The judge, below). `open-docs-judge.json`
holds `verdict` (`pass` or `fail`) and `clauses`, the measures in the order of the clauses, each
`{id, value, unit, limit, comparison, state}`: a measure passes when `value <comparison> limit`,
`unit` is `count` or `ratio` (0.8 is 80%), and `state` is `pass`, `fail` or `not_judged`.
dispatch://INFRA-7176 adds these measures to dispatch://INFRA-7159's report.

| Measure | Its value | Held to |
| --- | --- | --- |
| `open_docs.cadence` | The cadences that are not 15 s. | `== 0` in a run. A day's limit is `null` and its comparison empty, and it passes. |
| `open_docs.processes.ended` | The processes whose end is a miss. | `== 0`. `null` when the series has no process. |
| `open_docs.limits.missing` | The readings with a working set and no limit. | `== 0`. |
| `open_docs.readings.missing` | The readings missing inside the processes' lives. | `== 0`. `null` when the series holds no memory reading at all. |
| `open_docs.memory.<process>` | The process's highest working set over its limit, among its readings that have both. | `< 0.8`. `null` and `not_judged` when it has no such reading. |
| `open_docs.drive.lines_missing` | The drive's sockets with no access line. | `== 0`. `null` and `not_judged` without a drive. |
| `open_docs.reached` | The highest count judged at or before the drive's `started` + `warmup_s`, over the target. | `>= 0.95`. `null` when no reading is that early or the target is below 1; `null` and `not_judged` without a drive. |
| `open_docs.documents.min_share` | The lowest count judged among the readings the measured window holds, over the target. | `>= 0.95`. `null` when the window holds no reading or the target is below 1. |
| `open_docs.documents.absent` | How many readings the documents cadence wants in the measured window are absent. | `== 0`. `null` when the window holds no reading or the target is below 1. |

#### The judge

The judge reads one series, applies `-target`, the measured window and `-count`, and judges it by
eight clauses, in this order. It prints one line for each, `<clause>: <reading> — ok` or
`<clause>: <reading> — FAIL`. A FAIL names the process and the reading's time where it has them,
and counts the process's other misses.

1. `cadence`: a run's two cadences are 15 s each (R3). A day keeps its own, and passes.

2. `processes`: the series has a Dispatch process, and none ended in a miss: any end but `running` and `rollout`.
   A FAIL names each such process, its end and its last sample, or `with no good sample` for a process whose `last` is `""`.

3. `limits`: each reading with a working set has a limit. A FAIL names the process and its first
   such reading, with `memory.max is <text>` when the limit's text was not a number.
4. `readings`: none is missing inside a process's life. A reading whose working set is `null`, a
   reading absent where the memory cadence wants one between two of the process's readings, and a
   process with no reading each count, and a series with no memory reading at all fails.
5. `memory`: each reading with both a working set and a limit is below 80% of its limit. A FAIL
   names the process, the reading's time, its bytes of its limit and the share; a pass names the
   highest.
6. `drive lines`: with a drive, each of its sockets has its access line (`lines_missing` is 0).
   Without one, `not judged (no drive)`, and ok.
7. `reached`: with a drive, a reading at or before the drive's `started` + `warmup_s` is at or above
   95% of the target (R2's "within the warm-up"). Without one, `not judged (no drive)`, and ok.
8. `documents`: the measured window (from ≤ at ≤ to) holds each reading the documents cadence
   (`cadence_s` `documents`) wants in it, and each of its readings is at or above 95% of the target.
   A reading is absent before the window's first reading when that comes one cadence or more after
   from, between two readings more than one cadence apart, and after the window's last reading when
   to is one cadence or more after it, as in the series of a drive that a signal ends inside its
   window. A day's readings run from its `-from` to one cadence before its `-to` (`open-docs-day`,
   which refuses a span that is not a whole number of 15 s cadences), so a window that ends at the
   day's own end wants no reading there. A FAIL names the first absent time, `<count> documents at <t>: no reading`, and counts
   the other absent readings; then it names the first reading below 95% and counts the others
   below, so a window that has both names both, the absent reading first. A window with no reading
   fails as such.
   With `-markers`, the minimum document share remains in the JSON report as `not_judged`, and readings below 95% do not fail the exit status.
   A healthy roll can lower an individual reading while marker integrity and copy convergence still hold.
   Missing readings still fail.

The count judged is the drive's own (`-count drive`, a run's default) or every document's
(`-count all`, a day's default and only count). 95% is n × 20 ≥ target × 19 and 80% is working set
× 5 ≥ limit × 4, so a reading exactly at a limit is judged exactly, and a printed share is cut, not
rounded, to two decimals. A target below 1 fails `reached` and `documents`.

After the clauses come the peak lines:

- `peak documents: <n> at <t>`: the highest reading of the count judged over the whole series, the
  earliest of equal ones.
- For each process, `<process>: peak <bytes> of <limit> (<share>%) at <t>`: its highest working set,
  with that reading's limit; `of no limit (memory.max is max)` or `of no limit` where that reading
  has none, and `<process>: no working set read` for a process with no working set.
- For a day, `<process>: <bytes> at the peak reading <t> (its memory reading of <t>)`, for each pod
  whose memory reading's interval holds the peak.

Then `verdict: pass`, or `verdict: FAIL (<n> clauses)`. The judge exits 0 when every clause passes;
1 when a clause fails, when the series cannot be read, or when it refuses a flag's value (such as
`-target 0`); and 2 when the flag package refuses a flag (an unknown flag, or a value of the wrong
type). It refuses a series of another schema or kind, a time it cannot parse, a cadence of 0 s or
less, a negative working set, a limit of 0 bytes or less, and `-count drive` on a series with no
drive.

#### The bounds

The server refuses a document socket once one process holds 1,000 live rooms or 1,000 document
connections (`maxLiveRooms`, `maxRoomConnections`, `internal/dispatch/docs/service.go`). Multiple M
opens 35 × M rooms and 49 × M sockets, so on the cluster copy's one Dispatch process the highest
multiple that fits is 20 (700 rooms, 980 sockets). The drive does not refuse a higher multiple,
since another surface can run more processes: it takes any whole number from 1 to 100, and its
report counts each refused upgrade under `connect_failures` (`http 503`).

The drive's own memory grows with the multiple. Each socket keeps its own copy of its document
(`dialEditor` makes a new Yjs document for each connection), so at multiple 10 the drive holds 490
copies of documents of up to 278,519 bytes. Its Job on the cluster copy has 4 CPUs and 8Gi. At
multiple 10 for an hour on the copy (run `ten3` of 2026-12-03, `REPORT.md`, "The memory of the
drive"), the drive's container peaked at a working set of 270,561,280 bytes, 3.15% of its 8Gi. No
run measured a higher multiple.

#### On the cluster copy

```bash
packages/envoy/loadtest/cluster/cluster.sh open-docs --namespace <ns> NAME --multiple M \
  [--warmup 5m] [--duration 1h] [--updates-per-minute 1] [--markers [--qualify-handover]] \
  [--nats-down DURATION | --count-notifications]
packages/envoy/loadtest/cluster/cluster.sh step --namespace <ns> NAME FACTOR [step flags] --open-docs M
packages/envoy/loadtest/cluster/cluster.sh replay --namespace <ns> NAME [replay flags] --open-docs M
```

The drive runs in a Job of its own, `drive` (`manifests/drive.yaml`): one pod of 4 CPUs and 8Gi,
request equal to limit, never the runner pod and never the worker's own pod, so its CPU and memory
are its own and no load's. Its container sleeps until the Job's deadline (`activeDeadlineSeconds`:
the drive's warm-up and measured time and 30 min more), and nothing retries it (`backoffLimit: 0`,
`restartPolicy: Never`). `cluster.sh` copies the run's `loadgen` and the reading file into it and
starts `loadgen open-docs` there detached, at Dispatch's Service
(`http://dispatch.<namespace>.svc:8766`). The copy's Dispatch agent token reaches the drive as it
reaches a runner job (Subcommands, below): on the standard input of that `kubectl exec`, into
`/work/secrets/drive.<random>/dispatch-token`, removed once the drive has ended. While the Job
runs, the drive's container is sampled every 5 s as the role `drive` into the step directory's
`drive-cgroup.jsonl`, never into the run's `cgroup.jsonl`, whose every role `cgroup-merge` judges.
The drive's report and log come back into the step directory whatever its end, and only then is
the Job deleted; a command that exits while its drive runs sends the drive SIGTERM first.

`open-docs` runs the drive alone, into `steps/NAME`: the reset, a container snapshot, the drive at
M × the reading's documents in `LGD` (the seed's smallest project), a second snapshot and the crash
check, then, on the worker's pod, `loadgen open-docs-series` over the drive's own window and
`loadgen open-docs-judge` against the target M × 35. A drive exit status other than 0 is a
`step-failed.json` reason, kind `open_docs`, and so is a drive that recorded no exit status within
its wait (`wait_s`, until 360 s before the Job's deadline) and needed the SIGTERM fallback. It needs
`cluster.sh seed` first, and once every file is written it exits 0 where the judge passes and the
step has no `step-failed.json`, else 1; a SIGTERM that ends the hold one cadence (15 s) or more
before the window's end
fails the judge too, since the window then lacks a reading. Before it touches the
copy it refuses an M that is not a whole number from 1 to 100, a `--warmup` that is not 0 or a whole
number of s, m or h, a `--duration` that is not a whole number of them, an `--updates-per-minute`
not above 0, a step directory that exists, and a pod whose metadata server names no GCP project.

`open-docs` takes three more measures, each alone or, for `--markers`, with one of the others:

- `--markers` runs the drive with `-markers` at the Service `dispatch-pods`, whose name has the address of each Dispatch pod.
  The reset before the run turns Dispatch's test hooks on, and the next reset turns them off, so no other run measures a Dispatch with hooks.
  The drive checks every acknowledged marker, duplicate or foreign markers, the current serving processes' live copies and equal state vectors.
  After copying the evidence, the harness runs plain `loadgen open-docs -recount <dir>`.
  This mode states `handover not judged`, requires no owner movement and can run with `--nats-down`.
  Add `--qualify-handover` with `--markers` to qualify a roll, and run `cluster.sh roll` in a second shell during the measured window.
  Qualification also requires two final serving processes for each document with multiple sockets, an observed owner change with an increasing fence, a process end strictly inside the measured window and acknowledged markers before and after that change on the same document.
  It records process lifetimes and owner observations in `handover.json`, then runs `loadgen open-docs -recount <dir> -handover <dir>/handover.json`.
  A missing process end or owner move fails the step.
  `--qualify-handover` without `--markers` is refused before the harness reads the namespace.

- `--nats-down DURATION` stops NATS once the warm-up has passed: the StatefulSet `nats` goes to 0, the window starts when its last pod is gone, and it ends as the StatefulSet goes back to 3.
  The measured time must be 5 min longer, for NATS to stop and start in.
  The listener restarts without NATS, and the crash check accepts that restart unless the kernel killed it for its memory.
  `outage.json` gives Postgres's CPU as the nearest-rank p95 of its 1-minute means, in percent of its CPU limit.
  A measurement requires the full requested outage, at least one whole minute, every whole minute sampled, a positive CPU limit and a merge with no sampler failure.
  Incomplete coverage fails the step and leaves `measurement_complete: false` and a null `postgres_cpu_p95_percent`.
  The report records the run, namespace, Dispatch commit, image and replica count alongside the requested and measured window.
  `awareness_sent` is the summed increase of each serving process's `envoy_dispatch_room_sync_sends_total{channel="dispatch_doc_awareness"}` counter across the outage.
  A missing or invalid counter, changed process, counter reset or zero total fails the step.
  It applies no CPU budget threshold.

- `--count-notifications` counts what Dispatch sends through Postgres: one `psql` session in the Postgres pod listens on the seven channels of Dispatch's document rooms for half of the measured time, 10 min at most, from the warm-up's end.
  `pg_stat_statements` is reset first and read after.
  It is refused beside `--nats-down`, since awareness uses Postgres while NATS is unavailable.
  Durable rows and signals recover through rereads, so the outage does not send their traffic through Postgres notifications.
  A session that ends early gives no count and is an `open_docs` failure.

To move the pods in a run, run `cluster.sh roll` (Subcommands, below) from another shell while it holds.
A roll to the commit that already runs ends each Dispatch process by SIGTERM in turn.

`--open-docs M` on `step` and `replay` runs the drive at multiple M beside the load, with 1 update a
minute on each socket: after the reset and before `loadgen run`, with a 5 min warm-up and a
`-duration` of the load's warm-up (30 s), window and grace (20 s) and 10 min more, seeded into `LGD`
for a step and into the project of the replay bundle's `state.json` for a replay. `loadgen run`
starts only once the drive's log holds one of its holding lines. A drive that ends before then, or
prints neither line within its warm-up and 15 min more, fails the step (`step-failed.json` kind
`open_docs`), which then sends no load. Once the load has ended the drive is sent SIGTERM, copied
back and deleted, before the stored-order check, and an exit status other than 0 is an `open_docs`
failure. After that check `open-docs-series` reads the drive over the load's window (`meta.json`
`window_start` and `window_end`, as `-from` and `-to`) and the judge judges it against M × 35; a
miss, or a series or a judge that gives no verdict, is an `open_docs` failure, never a silent
pass. `collect` leaves each step the drive ran in out of `curves/`.

`open-docs-series` reads the copy's access lines from Cloud Logging in the worker pod's GCP
project, which the metadata server names, by the copy's namespace and run id; Dispatch's samples
from the run's `cgroup.jsonl` (the role `dispatch`); and the step's two container snapshots. Beside
the step's own files, the step directory then holds:

| File | What it holds |
| --- | --- |
| `open-docs.json`, `open-docs.log` | The drive's report, and its output. |
| `drive-cgroup.jsonl` | The drive's container's samples, each a line of `cgroup.jsonl`'s form, of the role `drive`. |
| `series.json` | `open-docs-series`'s series. |
| `markers.json`, `stored-text.jsonl` | Only with `--markers`: the drive's two marker files (The files, above). |
| `handover.json`, `owners.jsonl`, `process-ends.json` | Only with `--qualify-handover`: handover evidence, observed owner/fence rows and the container end timestamps used to assemble the handover. Recount retains the handover evidence in `markers.json`. |
| `outage/meta.json`, `outage/cgroup.jsonl`, `outage/cgroup.json` | Only with `--nats-down`: the window without NATS, Postgres's samples and `cgroup-merge` of them over that window. |
| `outage/before/`, `outage/after/`, `outage/awareness-deltas.json` | Only with `--nats-down`: raw per-process metric readings and process identities at both boundaries, and the validated counter increases. |
| `outage.json` | Only with `--nats-down`: the run, namespace, Dispatch commit, image and replicas; `window_start`, `window_end`, `requested_s`, `window_s`, `expected_minutes`, sampled `minutes` and `unsampled_minutes`; `postgres_limit_cores`, `measurement_complete`, `postgres_cpu_p95_percent` (nearest-rank p95 of 1-minute means, in percent of the CPU limit, or null without a complete measurement), `listener_restarts` and `awareness_sent` (the total server PostgreSQL awareness notifications during the outage). |
| `notifications.json` | Only with `--count-notifications`: `began`, `ended`, `seconds`, the count of each of the seven `channels`, their `total`, and `pg_stat_activity_statements`, the statements that read `pg_stat_activity`, with query, database and counts. `pg_stat_activity_calls` retains their total call count for existing consumers. |
| `pg-stat-statements.json` | Only with `--count-notifications`: each statement of that time with its database, calls, rows and total time. |
| `judge.txt`, `open-docs-judge.json` | The judge's lines and its measures. |
| `REPORT.md` | The judge's lines, the series against the target, each Dispatch process's peak against its limit, the drive's own peak working set against its limit (from `drive-cgroup.jsonl`), and each size and socket band of the reading beside the same × M and the documents and sockets the drive held in it. |

Dispatch's memory on the copy is `up --dispatch-memory` (default `32Gi`), and each process's limit is its container's `memory.max` as the sampler reads it.
The sampler reads each Dispatch pod of `up --dispatch-replicas`, and one that a roll starts within 5 s of its start.
A Dispatch pod that the container snapshots name and the sampler did not read is in the series with every reading missing, and the judge names it.

#### On the deployment's machines

`vm/vm.sh` (Running on the deployment, below) runs no drive of its own. `vm/sample.sh` reads each
container's `memory.max` into `cgroup.jsonl`'s `memory_max`, the limit in bytes or `max` (the
machine's own reading has none), so `open-docs-series -cgroup` reads Dispatch's limit there as it
does on the copy. Dispatch's access lines on a machine are its container's standard error, which
`docker logs dispatch >dispatch.log 2>&1` on Dispatch's machine writes to a file as it is, and
`open-docs-series -access-log <process>=dispatch.log` reads that file.

#### Who runs it

- dispatch://INFRA-7364, for its memory check at ten times, on a copy whose Dispatch has the limit
  production's pods had on 2026-11-30 (21 GiB):

  ```bash
  packages/envoy/loadtest/cluster/cluster.sh up --namespace <ns> --storage-class <sc> \
    --dispatch-commit <sha> --pg-major <n> --production-repo <owner/repo> --dispatch-memory 21Gi
  packages/envoy/loadtest/cluster/cluster.sh seed --namespace <ns>
  packages/envoy/loadtest/cluster/cluster.sh open-docs --namespace <ns> ten --multiple 10 --duration 1h
  ```

- dispatch://INFRA-7361, for its load runs: the drive beside a step,
  `cluster.sh step --namespace <ns> NAME FACTOR --open-docs M`, or alone,
  `cluster.sh open-docs --namespace <ns> NAME --multiple M`.
- dispatch://INFRA-7176, beside dispatch://INFRA-7159's replay at multiple 10, in INFRA-7159's Job:

  ```bash
  "$LOADTEST_ROOT/bin/loadgen" open-docs -url <the server INFRA-7159's replay drives> -multiple 10 \
    -docs <that copy's documents, one artifact id a line> -token-file <file> -out <dir>
  ```

  Once the drive has ended, Dispatch's own log of each process goes into a file:
  `docker logs <its container> ><file> 2>&1` on a VM, `kubectl logs` on a cluster. Then:

  ```bash
  "$LOADTEST_ROOT/bin/loadgen" open-docs-series -cgroup <cgroup.jsonl> -drive <dir>/open-docs.json \
    -access-log <process>=<file> ... -out <dir>
  "$LOADTEST_ROOT/bin/loadgen" open-docs-judge -series <dir>/series.json -out <dir>
  ```

  With no container snapshots, the sampler that writes `cgroup.jsonl` (the VM step's, or
  `loadgen vm-sample`) must run from at least 15 s before the drive's `started` until after its
  `ended`: a reading it did not cover is a missing reading, and the judge exits 1 on it.

  Where that surface's Dispatch logs to Cloud Logging as the copy's does (the container
  `envoy-dispatch`, its pods labelled `dispatch-loadtest/run`),
  `-project <p> -namespace <ns> -run <id>` takes the place of `-access-log`.

### The dashboard stream

`--live` streams follow Dispatch's event feed as a dashboard tab does. Which request that is
depends on the build under test, and a step measures both kinds:

| The build serves | The step opens | `summary.json` `config.dashboard` |
| --- | --- | --- |
| `GET /ws/live` (one live socket per tab, from the live-socket release on) | `--live` live sockets, each subscribed to the events view | `live` |
| `GET /api/v1/events` (the server-sent-event feed, builds before that release) | `--live` SSE streams | `sse` |

The step probes the build once, before the window and after the guard: it dials `/ws/live`, and,
when the dial is refused (an older build answers 404), it asks for `/api/v1/events` with
`Accept: text/event-stream`. A build that serves neither fails the step before it starts, naming
what each request answered. `run.log` records the choice (`dashboard: <n> <kind> stream(s) on
<url>`). Both readers time every event frame the same way and fill the same `live` fields of
`summary.json` (Delivery from sending, and live socket frames, below), so the frame counts and
latencies of a step on either build are read from one place. A replay step at a commit from
before the live-socket release (`--dispatch-commit`) therefore reports `dashboard: sse`.

## The replay (`-source replay`)

`loadgen run -source replay` replaces the request generator with a replay bundle's logged writes:
LINUX's real write log of 2026-10-26 22:55:00Z-23:34:00Z, re-sent at the log's offsets from
22:55:00 as the dispatch CLI 10.25.1 sends each write, with read actions before each
write at a stated assumption (no read was logged). It runs against a stack whose Dispatch database
holds the restored replay seed (`stack.sh replay-seed`'s dump), whose
`public.loadtest_replay_ids` maps every logged comment, artifact, ask and issue to its local id;
`loadgen run` reads that table once, over the stack's Postgres URL, before the window.

For a current build, use `--manifest` with the manifest of a dump prepared by **Finishing the seed's one-time fills** below.
The default manifest's migration 114 is refused by `replay-get` before it downloads or restores the seed.

```bash
# One replay step (setup, start, replay-get, replay-prepare, reset --replay, loadgen run, tables).
# LOADTEST_REPLAY_ISSUE names the issue the bundle's and the seed's parts are file artifacts of:
LOADTEST_REPLAY_ISSUE=<issue> packages/envoy/loadtest/run-step.sh replay-f0.05 --replay --rate 0.05 --manifest <finished-seed-manifest>
# The same on another commit compatible with that seed's migration ledger, Dispatch on one core:
LOADTEST_REPLAY_ISSUE=<issue> packages/envoy/loadtest/run-step.sh replay-f0.05-rev --replay --rate 0.05 --manifest <finished-seed-manifest> --dispatch-commit <rev> --gomaxprocs 1
# What a run would send, without a stack (counts only; no issue, it downloads nothing):
packages/envoy/loadtest/stack.sh loadgen replay-plan -replay-inputs "$LOADTEST_ROOT/replay/bundle" -replay-rate 0.05
```

**The bundle** (`loadgen replay-fetch`, read-only from a Dispatch; `replay_bundle.go`) is LINUX's
state at 22:55:00Z and its writes up to 23:34:00Z:

| File | What it holds |
| --- | --- |
| `state.json` | Every issue number up to the largest created before 22:55 (a placeholder for a number with no issue then), with each issue's fields, claim, artifacts (each document's listed version sizes, `version_sizes`), open and resolved comments with their anchors (`block_id`, quote), the asks open or answered at 22:55, the resolved typed ask blocks still in their document's text (with the resolution), and the version each typed ask block's answer or resolve landed at; `block_maps`, the current blocks of every document an anchor in the state or the window names. |
| `docs/<id>.md` | Each document's markdown at 22:55 (the nearest readable lower version when that one is not). |
| `window.jsonl` | The window's events as served. |
| `created-docs/<id>.md` | Version 1 of each document the window creates, the created issues' specs among them (`created_specs` maps each created issue to its spec). |
| `roster.json` | The session ids the state and the window name. |
| `bundle.meta.json` | The project, the instant, the window's end, `fetched_at`, `counts` and every other file's sha256. |

The 2026-10-26 bundle (`replay-2026-10-26.json`'s `bundle.counts`) holds 1,047 issues, 1,760
documents (81 MB of markdown), 28 files, 18,899 open comments (10,350 of them anchored), 68 open or
answered asks, 8 resolved typed ask blocks, 5,379 window events, 65 created documents, 109 created
specs, 385 block maps and a roster of 452 sessions. No document version lacks a size.

**The seed** (`stack.sh replay-seed --bundle DIR`, `loadgen replay-seed`) recreates the bundle's
state through Dispatch's API with Dispatch at 35efd326, production's commit on 2026-10-26
(migration 0114). That is older than the tables of ten one-time fills that Dispatch no longer runs.
For a current build, `replay-get` refuses that dump's manifest before downloading or restoring it.
Finish the fills on a separate restored copy and publish a new dump and manifest (Finishing the seed's one-time fills, below); the build under test then migrates it forward. Every issue is recreated at its
number, and every logged id is mapped to its local one in `public.loadtest_replay_ids` as it goes,
so a killed seed resumes (`--resume`). Each anchor's rule is recorded in
`public.loadtest_replay_anchors`. What it writes:

- **History at real sizes** (`planHistory`). A document gets production's version count, and
  version n changes as many bytes as production's version n did. Each version before the restore
  version is a base (the text at 22:55 with a run of sections removed and the typed ask blocks
  still to be answered or resolved left open) plus a padding paragraph of synthetic words sized to
  production's size. The restore version removes the padding and puts the run back, and the typed
  ask blocks' answers and resolves land at their logged versions, so the last version is the text
  at 22:55. Where the base cannot be made small enough, a version changes by production's change
  with the sign flipped: 21 versions, all on documents with typed ask blocks (`sign_flipped`).
- **Request bodies under Dispatch's 1 MiB.** Dispatch refuses a JSON body over 1 MiB (413
  `REQUEST_TOO_LARGE`), and padding paragraphs run to hundreds of KB, so no edit carries one
  whole. The paragraph is a prefix of a stream of words that each occur once in the document
  (`padAt`): a version that grows by d appends the stream's next d bytes, one that shrinks by d
  drops the last d, and one whose size does not change swaps its last word for a same-length one
  (`padSwap`), each as a replace of the paragraph's tail from the last whole word before the
  change (`padEdit`). A padding edit's body is its change plus about 130 bytes, so the largest
  single version change bounds it. The restore deletes the paragraph by its block id and
  re-inserts the run whole in that one edit (splitting it would add versions), so the run is
  chosen among the runs whose JSON-encoded markdown fits 1 MiB less 1 KiB (`chooseRun`); a
  document whose needed run does not fit gets the longest run that does, and its versions out of
  reach flip sign or are raised as before. In the 2026-10-26 bundle the bound changes no
  document's run.
  Largest in the 2026-10-26 bundle: a padding edit of 623,266 bytes (a 623,138-byte
  version change), a restore of 637,584 bytes, a replay upload of 665,020 bytes.
- **Comments.** Every open thread in creation order, those on asks last and none on a resolved ask,
  and every resolved thread that is on no ask and that a window event refers to (created, then
  resolved). The others are not recreated, but one on an open or answered ask that a window event refers to stops the seed. A comment
  its author deleted since is served by every event without its body, so it is written with a
  placeholder body (`deletedPostBody`) and keeps its place; one deleted before 22:55 stays live
  in the seed, since 35efd326 has no delete route (`comments_deleted` in `bundle.meta.json`).
- **Anchors** (`chooseAnchor`). Most logged blocks no longer exist in today's block maps, so an
  anchor lands by the first rule that applies. `bundle.meta.json`'s `anchor_rules` counts the
  state's and the window's anchors by rule:

| Rule | Anchors | Where the anchor lands |
| --- | --- | --- |
| `logged_quote` | 4,110 | On the logged quote, which is not orphaned and occurs once in the text at 22:55. |
| `in_logged_block` | 960 | On a sentence that is unique in the text and lies inside the logged block, whose text occurs once in the text; the sentence is drawn by `fallbackOrder` from the rng seed, the document id and the item id. |
| `nearest_surviving_block` | 7,002 | On such a sentence in the nearest block, in current order, whose text occurs once and holds one, measured from the logged block (else from the block holding the logged quote, else from the quote's relative position). |
| `no_text` | 4 | Not counted by a rule: the document has no text at 22:55. |

`stack.sh replay-seed` then runs `loadgen replay-check-seed`, which compares the seeded database
with the bundle, and dumps the database only when the check passed. Its file is kept beside the
dump as `seed-check.json`, and in `seed.meta.json` and the manifest's `seed.check` without the
`*_list` fields:

| Field | What it is |
| --- | --- |
| `documents` | Documents checked. |
| `differences` | Differences from the bundle: a document with no local one, another version, another number of open anchored items, another text (each ask block's server-owned attributes aside, as the text route serves it), or another answer of an answered or resolved typed ask block, read as its ask's node holds it. |
| `version_size_mismatches` | Versions whose stored size change is neither production's nor its negative. |
| `anchors_outside_logged_block` | Anchored items with no recorded rule or stored quote, or whose stored quote is not unique in the text or lies outside the span its rule chose. |
| `anchor_rules` | `logged_quote`, `in_logged_block`, `nearest_surviving_block`: anchors seeded by each rule. |
| `sign_flipped` | Versions whose size change is production's with the sign flipped. |
| `passed` | `differences`, `version_size_mismatches` and `anchors_outside_logged_block` are all 0. |
| `anchor_rules_all` | Every rule's count, `no_block_map` and `unanchorable` included. |
| `difference_list`, `version_size_mismatch_list`, `anchors_outside_list` | The lists, ids and numbers only. |

**The len16 patch.** The seed's Dispatch carries `replay-seed-len16.patch`, an allocation-free
`len16` (a string's length in UTF-16 units) that counts what 35efd326's
`len(utf16.Encode([]rune(s)))` counts, so the seed runs faster and persists the same state.
`stack.sh replay-seed-patch-check BUNDLE_DIR` runs the patch's tests (`TestLen16Seed`) with every
`*.md` under the bundle as the corpus. `--stock` seeds with the unpatched build
(`bin/dispatch-seed-stock`). Stock and patched seeds persist the same state when their logical
dumps are equal; `replay-logical-dump` masks every uuid and timestamp:

```bash
packages/envoy/loadtest/stack.sh replay-seed --bundle BUNDLE --keys-file KEYS --stock --out "$TMPDIR/seed-stock"
packages/envoy/loadtest/stack.sh loadgen replay-logical-dump -db dispatch_replay_build -out "$TMPDIR/stock.dump"
packages/envoy/loadtest/stack.sh replay-seed --bundle BUNDLE --keys-file KEYS --out "$TMPDIR/seed-patched"
packages/envoy/loadtest/stack.sh loadgen replay-logical-dump -db dispatch_replay_build -out "$TMPDIR/patched.dump"
cmp "$TMPDIR/stock.dump" "$TMPDIR/patched.dump"
```

**Running a replay step.** `LOADTEST_REPLAY_ISSUE=<issue> run-step.sh <name> --replay [--rate F]
[--reads RHO] [--read-mix M] [--uploads U] [--rng-seed N] [--from D --to D] [--roster N]
[--keys-file FILE] [--warmup D] [--gomaxprocs N] [--dispatch-commit REV] [--manifest FILE]
[--out DIR]` runs, in order (`LOADTEST_REPLAY_ISSUE` names the issue the manifest's parts are file
artifacts of; a `--replay` step without it is refused before anything starts):

1. `stack.sh setup` (incremental). `--dispatch-commit REV` builds `envoy-dispatch` alone from REV
   (`LOADTEST_DISPATCH_COMMIT`); a REV that names no commit is refused before anything starts.
2. `stack.sh start`. The synthetic seed (`dispatch_seed`) and its migration check are not used.
3. `stack.sh replay-get --manifest FILE` (default `replay-2026-10-26.json`) checks the manifest's migration against this build before downloading or restoring.
   Current builds refuse the default seed; give a finished-seed manifest instead.
   On repeated calls it still checks compatibility, then verifies the parts' and bundle files' hashes before reusing them.
4. `stack.sh replay-prepare`: this build's template, made once per build.
5. `stack.sh reset --replay`, whose `last-reset.json` it copies into the step directory.
6. `loadgen run -source replay -events 0 -requests 0 -replay-inputs $LOADTEST_ROOT/replay/bundle`,
   with `--rate`, `--reads`, `--read-mix`, `--uploads`, `--from`, `--to`, `--roster` and
   `--keys-file` as `-replay-rate`, `-replay-reads`, `-replay-read-mix`, `-replay-uploads`,
   `-replay-from`, `-replay-to`, `-replay-roster` and `-replay-keys-file`, then `loadgen tables`.

`--events`, `--sessions`, `--requests`, `--duration`, `--grace`, `--event-mix`, `--route-mix`,
`--human` and `--live` are refused with `--replay`. A replay step opens 2 dashboard streams: the
live sockets of the build under test, or its SSE streams when it serves no `/ws/live` (The
dashboard stream, above). `summary.json` `config.dashboard` records which ran, and `config.live`
their count. The flags `run-step.sh` keeps for itself:

| Flag | Default | What it sets |
| --- | --- | --- |
| `--rng-seed N` | `1` | `loadgen run -rng-seed`: the issue sampling, the reads, the upload split and every substitute (Planning, below). |
| `--warmup D` | `30s` | The warm-up before the window: the roster registers, the dashboard streams open, no replay request. |
| `--gomaxprocs N` | the number of CPUs in `LOADTEST_SERVER_CPUS` when that is set, else nproc | `LOADTEST_GOMAXPROCS`, Dispatch's `GOMAXPROCS`. With the server list set, an N other than its CPU count is refused before anything starts (Environment, above). |
| `--dispatch-commit REV` | the checkout | `LOADTEST_DISPATCH_COMMIT`: `envoy-dispatch` alone is built from REV; `loadgen`, the listener and the manifest's seed stay the same. Every step's `meta.json` records that build as `dispatch_commit`, `dispatch_binary_sha256` and `dispatch_build`, beside the checkout's `build_commit`. |
| `--manifest FILE` | `replay-2026-10-26.json` | The manifest `replay-get` reads. |
| `--out DIR` | `$LOADTEST_ROOT/runs/<name>` | The step directory. |

Dispatch reaches Postgres directly (`LOADTEST_PG_DIRECT=1`) unless the environment sets
`LOADTEST_PG_DIRECT`; `meta.json`'s `pg_direct` records it.

**The manifest** (`replay-2026-10-26.json`, schema 1) names no URL, host or issue. It holds
`project`, `window` {`from`, `to`}, `bundle` {`tar_zst_sha256`, `bytes`, `fetched_at`,
`counts` (`bundle.meta.json`'s), `parts`} and `seed`, null or {`dump_sha256`, `bytes`,
`compression`, `migration`, `dispatch_commit`, `dispatch_tree`, `patch`, `patch_sha256`,
`go_version`, `postgres_version`, `seed_seconds`, `keys_file`, `counts`, `check` (the seed check
without its `*_list` fields), `parts`}. Each part is {`file`, `slug`, `version`, `bytes`,
`sha256`}; the slug is the file name lower-cased with every character outside `[a-z0-9]` a `-`,
and the issue those parts are file artifacts of is the operator's `LOADTEST_REPLAY_ISSUE`, not the
manifest's. A manifest whose `seed` is null gets the bundle alone: `replay-plan` runs on it;
`replay-prepare` refuses, as no seed was restored.

**Rebuilding the bundle and the seed.** Both are fixed inputs: rebuild them for another window, or
when the bundle's format changes, then commit the new manifest. `replay-fetch` reads
`DISPATCH_URL` and `DISPATCH_TOKEN_FILE` from its own environment, so it runs as the bare binary,
not through `stack.sh loadgen`:

```bash
# 1. The bundle, read-only (-concurrency 1 to 4; every response is cached under BUNDLE/raw/, so a rerun resumes):
"$LOADTEST_ROOT/bin/loadgen" replay-fetch -project LINUX -at 2026-10-26T22:55:00Z -until 2026-10-26T23:34:00Z -out BUNDLE
# 2. Its deterministic zstd tar parts of at most 24 MiB, with their sha256 in pack.json:
"$LOADTEST_ROOT/bin/loadgen" replay-pack -in BUNDLE -out PARTS/linux-replay-2026-10-26.tar.zst >pack.json
# 3. The seed, on a started stack: the len16 patch's tests on the bundle, then the seed and its check,
#    which writes the dump's parts, seed-check.json and seed.meta.json under SEED_OUT:
packages/envoy/loadtest/stack.sh replay-seed-patch-check BUNDLE
packages/envoy/loadtest/stack.sh replay-seed --bundle BUNDLE --out SEED_OUT
# 4. Each part (PARTS/*.part*, SEED_OUT/*.dump.part*) as a file artifact of the replay's issue.
#    --force writes the next version of a part name the issue already holds, which an upload
#    without it is refused for:
dispatch artifact --issue <issue> --name linux-replay-2026-10-26.tar.zst.part00 --path PARTS/linux-replay-2026-10-26.tar.zst.part00 --force
# 5. The manifest (without --seed-dir its seed is null; rerun with it once the seed is uploaded):
packages/envoy/loadtest/stack.sh replay-manifest --bundle-pack pack.json --bundle BUNDLE --seed-dir SEED_OUT \
  >packages/envoy/loadtest/replay-2026-10-26.json
```

`replay-manifest` writes `--part-version N` (default 1) as every part's `version`. A part uploaded
again under the same name is a new version of the same artifact: pass the version its upload made
(the 2026-10-26 bundle's parts are at version 2, so `--part-version 2`). The seed's wall time is
`seed_seconds` in `seed.meta.json` and in the manifest's `seed`.

**`stack.sh replay-get`** refuses before it reads or downloads anything unless
`LOADTEST_REPLAY_ISSUE` names the issue the parts are file artifacts of, naming the variable.
Before downloading or restoring a seed, it also refuses a manifest whose migration is below a retired fill creator held by the build under test.
The manifest's maximum cannot prove that lower versions exist; `replay-prepare` checks the actual template ledger too.
It keeps each part at `$LOADTEST_ROOT/replay/parts/<file>` when its sha256 matches; else it copies it
from `--from-dir DIR` or downloads `GET
$DISPATCH_URL/api/v1/issues/$LOADTEST_REPLAY_ISSUE/artifacts/<slug>/versions/<version>` with the
bearer token in `DISPATCH_TOKEN_FILE`, from the caller's environment (curl reads the header on its
standard input; the token is never printed). A part whose sha256 differs is deleted and refused,
naming the part and both hashes. Then the joined bundle parts must match `tar_zst_sha256`; they
are unpacked into `$LOADTEST_ROOT/replay/bundle` (not again while `replay/bundle.unpacked.json`
names the same parts and the bundle's `bundle.meta.json`), and `loadgen replay-verify-bundle`
checks every file. The joined seed parts must match `dump_sha256`; the dump is restored once
(`pg_restore --no-owner --no-privileges -j 2` into a fresh database) into the template
`dispatch_replay_seed`, recorded in `replay/seed-restored.json` {`seed_dump_sha256`, `migration`,
`restore_seconds`, `postgres_version`, `restored_at`, `check_passed`, `dispatch_commit`}. The same
dump is not restored again; another one drops `dispatch_replay_seed` and every prepared template
first. A null seed restores nothing. The pilot's 11 MB dump restored in 3 s.

**`stack.sh replay-prepare`** keys the template by the first 16 hex of `bin/envoy-dispatch.json`'s
`dispatch_binary_sha256`. It refuses, before anything starts, a build whose `newest_migration` is
older than the migration that `dispatch_replay_seed` holds (naming both) and a seed whose check did
not pass.
A template recorded complete for the same seed dump is reused.
The seed or cached template's actual `schema_migrations` ledger must also hold every retired fill creator that the build under test holds.
A build holding none of them can replay on its own old seed.
When no cached template can be reused, it creates
`dispatch_replay_<key>` from `dispatch_replay_seed`, restarts NATS on a fresh store and the
listener, then uses the
stack's startup sequence on the copy, directly against Postgres. With a build that supports
`migrate`, it runs that command first and waits for `/readyz`; otherwise Dispatch migrates at
boot. Both paths wait for `/healthz` to report `ok` and `nats` (within 1,800 s), then wait for the
block-index backfill (`document_block_versions` with a null version and `block_grammar_owed`
empty, when they exist; at most 3,600 s, logged every 30 s), then `wait_quiet` (no owed work, then
below 0.05 cores over 30 s), stops Dispatch and runs `vacuum analyze`. It installs no commit-time
trigger. `replay/prepared/<key>.json` records `key`, `dispatch_commit`, `dispatch_binary_sha256`,
`seed_dump_sha256`, `migration_before`, `migration_after`, `prepare_seconds`,
`backfill_wait_seconds`, `quiet_wait_seconds`, `created_at` and `last_used_at`. The three most
recently used templates are kept; older ones are dropped with their records. On the pilot seed
(20 seeded issues), the checkout's build (migration 114 to 129) took 152 s, 117 s of it the
backfill and 31 s the quiet wait; 35efd326 (114 to 114) took 34 s.

**Finishing the seed's one-time fills.** Dispatch no longer runs ten one-time fills of earlier
releases, so on a seed they never reached, the build under test leaves the seed's rows out of
searches, issue lists and priorities, and a replay measures reads that find almost nothing.
When the build under test holds a migration of one of these fills and the seed lacks it, the replay commands refuse the seed, as they refuse the 2026-10-26 dump for a current build.
They do not check that the fills of a later dump finished: read that yourself, with the query below, before you take the dump.

To obtain the default replay's dump and bundle when a current build refuses its manifest, first prepare a separate local stack with a Dispatch build from before the ten creating migrations.
Run its `replay-get` with the default manifest and the replay issue configured; that old build can restore the migration-114 seed and download the bundle.
Keep that bundle for the seed comparison, and upgrade a disposable restored copy with a release that still runs the fills as follows.

To finish them:

- On a database that `legion-envoy-v45.3.0` or a later release that still runs the fills has
  migrated, keep that release running.
- On an older database, the 2026-10-26 dump among them, run `legion-envoy-v45.3.0`, which migrates it
  first. On that dump, its migration `20261111210103_projects_default_assignee_not_null` needs the
  manual SQL in [Repairing an old dump's default assignee](#repairing-an-old-dumps-default-assignee).
- Stop that release once the query under Migrations in
  `docs/site/src/content/docs/dispatch/running-dispatch.md` answers 0, and only then start the build
  under test: a current build drops the fills' tables, and no release can finish a fill after that.

On the local stack, an already restored `dispatch_replay_seed` can be upgraded in place for direct `stack.sh replay-prepare` and `stack.sh reset --replay` use.
`run-step.sh --replay` always runs `replay-get` first, so it still needs the new dump and manifest described below; finishing the restored database does not change the default manifest.
For a dump not yet restored, restore it into a separate database and finish the fills there.

Before running `stack.sh replay-prepare` on a database upgraded in place, or checking or dumping a separate copy, move an old replay ID map to the names the current `loadgen` reads.
`replay-prepare` reuses a finished template, so a move made after it does not reach that template.
The following does nothing when the tables already have their public names:

```sql
do $$
begin
  if to_regclass('loadtest.replay_ids') is not null
     and to_regclass('public.loadtest_replay_ids') is null then
    alter table loadtest.replay_ids set schema public;
    alter table public.replay_ids rename to loadtest_replay_ids;
    alter table loadtest.replay_anchors set schema public;
    alter table public.replay_anchors rename to loadtest_replay_anchors;
  end if;
end;
$$;
```

Compare the upgraded copy with the unchanged replay bundle using `loadgen replay-check-seed`, passing the bundle directory with `-bundle` and the database name with `-db`.
Take a new dump (`pg_dump -Fc`) only after that check passes.
Update the existing manifest's `seed` to describe the new dump: `dump_sha256`, `bytes`, `compression`, `migration` and `parts`, and record the new check result under `seed.check`.
That check must have `passed: true`, `version_size_mismatches: 0` and `anchors_outside_logged_block: 0`; a missing or failed check is refused.
Upload the new seed parts and give the updated manifest with `--manifest`.

**`stack.sh reset --replay`** recreates database `dispatch` from this build's prepared template
(refused without one: run
`replay-prepare`), then, before Dispatch starts, writes
`replay/last-reset.json` {`template`, `key`, `seed_dump_sha256`, `checksum` (`loadgen
replay-checksum -db dispatch`), `migration`, `prepared` (the template's record), `backfill_empty`
(the block index owes nothing, or its tables are absent), `reset_at`}. Two resets from one template
give one checksum.

The flags of `loadgen run -source replay`:

| Flag | Default | What it sets |
| --- | --- | --- |
| `-replay-inputs` | (required) | The bundle directory. |
| `-replay-rate` | `0.05` | The rate factor F, more than 0 and at most 1: the share of issues replayed, each issue kept or dropped whole (`keepIssue` of `-rng-seed` and the key; an issue created in the window is its own unit). Times are not scaled. F 0.1 and 0.15 were flagged saturated on the 2-core pod, so the default is 0.05. |
| `-replay-reads` | `1` | Read actions before each write, rho; a fraction is a Bernoulli draw per write. |
| `-replay-read-mix` | `read=0.55,docread=0.30,commentref=0.10,search=0.05` | The read actions' kinds and weights. |
| `-replay-uploads` | `0.25` | U: the share of named versions with a diff re-sent as a whole-document upload (the rest are edits), drawn per event from `-rng-seed`. |
| `-replay-from`, `-replay-to` | `0`, `39m` | The sub-window, from 22:55:00: events with from <= offset < to. |
| `-replay-roster` | `762` | Sessions registered with the listener: the bundle's roster ids it accepts as a session key, then `ses-replay-<n>`. |
| `-replay-keys-file` | (none) | Replay only the issues the file lists (as `replay-seed -keys-file`). |

With `-source replay`, `-events 0 -requests 0` are required, `-sessions` is refused (the roster is
the sessions), `-duration` is ignored and set to to - from, the warm-up stays, and `-live` defaults
to 2. Every bad input is refused by name before any connection; a `-replay-*` flag without
`-source replay` is refused too.

**Planning** is pure: one bundle, one set of flags, one `-rng-seed` and the document texts the
build under test serves (The client's text is the build's, below) give one plan, which
`loadgen replay-plan` prints as JSON counts (actions, requests per route, writes and reads per kind,
events not sent by reason, substitutes). Every random choice is a hash of the rng seed and the
choice's own key (an issue key, an event id, a document or item id), never a generator shared
between senders: the issue sample (`keepIssue`), the upload split, each write's read count and each
read's kind, document, comment and search words, substitute quotes (`fallbackOrder`), substitute
edits, synthetic specs and documents, file bytes and their multipart boundary. The plan is built
in log order before the window, and so is the client's copy of each document, so every edit,
upload and quote is fixed before anything is sent. At send time only the ids of the objects the
run creates, the events cursor (`last_seq`), an ask's `edited_at` and a document's token come from responses. Two runs of one bundle, flags and rng seed
against one build send the same requests, action by action, but for the rest of an action that fails or passes its deadline, and the actions that need an object it did not create. Another rng
seed sends other content. They end with the same anchors and versions when Dispatch takes the
writes to each document in log order and none fails, so each document's writes are sent in plan
order (Sending, below). A write that
fails (`writes.failed`) can still change what the later writes to its document store, or make them
fail. `replay.end_state` records what the run left (The record, below), so two runs can be compared.

A logged write is one transaction: the events of one actor id at one `created_at`. Each becomes
one action of one kind:

| Logged write | Kind | Requests (`->` in order, `\|\|` in parallel) |
| --- | --- | --- |
| anchored root comment | `anchored` | `GET /issues/{key}` -> `POST /issues/{key}/comments` with `anchor {artifact, quote}`: the logged quote when the client's current text holds it exactly once, else `substituteAnchor`'s (the seed's rules, The seed above, on the client's current text; counted in `substitutes.quote`) |
| reply | `reply` | `POST /issues/{key}/comments` with `reply_to` |
| plain root | `plain` | `POST /issues/{key}/comments` (with `ask_id` on an ask) |
| named version with a diff, by a session | `upload` (share U) or `edit` | `POST /issues/{key}/artifacts {name, content, summary}` with the client's whole text after the edit; or `GET /issues/{key}` -> `POST /artifacts/{id}/edits {ops, summary}` |
| unnamed version without a diff, by a session | `edit-unnamed` | `GET /issues/{key}` -> `POST /artifacts/{id}/edits {ops}` |
| named version without a diff, or by a person | not sent | server settlement, or a browser |
| status change by a session | `status` | `GET /issues/{key}` -> `PATCH /issues/{key}` |
| issue update by `legion-daemon:*` (an `issue.closed` with no `issue.updated` in its transaction included) | `daemon` | `GET /issues/{key}` -> `PATCH /issues/{key}` |
| other issue update | `fields` | `GET /issues/{key}` -> `PATCH` with the fields that changed from the previous snapshot (title, status, labels, priority, route, assignee, parent, blocked_by, repo, external_links); a write that changed none of them (a rank, claim or components change) sends the unchanged status and is counted `patch_unchanged` |
| message by the daemon | `daemon-message` | `GET /issues/{key}/events?order=desc&limit=200` -> `POST /issues/{key}/messages` |
| message by a session | `message` | `POST /issues/{key}/messages` |
| issue created | `issue-create` | `POST /issues {project, title, parent, spec, force}` -> `GET /projects/LINUX/architecture-sources` (404 at 35efd326, which does not fail the action) -> `GET /projects/LINUX/architecture-source`; the spec is its `created-docs/` version 1 (`bundle.meta.json`'s `created_specs`), else synthetic, of its first logged version's size, else of the window's created documents' median first version (counted in `spec_sizes`) |
| markdown artifact created | `doc-create` | `POST /issues/{key}/artifacts` with its `created-docs/` version 1 |
| file artifact created, file version | `file-create`, `file-version` | multipart `POST /issues/{key}/artifacts` with deterministic bytes of the logged size |
| comment resolved | `resolve` | `POST /comments/{id}/resolve` |
| comment deleted | `comment-delete` | `DELETE /comments/{id}` as its author |
| message deleted | `message-delete` | `DELETE /messages/{id}` as its author; a message no planned write creates (one written before the window: the seed writes none) is not sent (`unseeded_message`) |
| ask opened, answered, resolved; issue claimed | `ask-open`, `ask-answer`, `ask-resolve`, `claim` | `POST /issues/{key}/asks`; `GET /asks/{id}` -> `POST /asks/{id}/answer` as the answering person (`X-Dispatch-User`, with the ask's `edited_at`); `POST /asks/{id}/resolve`; `POST /issues/{key}/claim` |
| `child.status`, `comment.anchor_refreshed`, `comment.reopened`, `issue.closed` beside its `issue.updated`, `message.delivery`/`accepted`, `user_state.*` | not sent | derived by the server |

A file or an image whose recorded name gives a role document's slug (`plan.md`, `Verification.MD`)
is seeded, adopted and sent under that name with ` (replayed file)` added
(`replayFileName`), since Dispatch refuses a file there (`400 ARTIFACT_ROLE_NAME`, R15 of
dispatch://INFRA-4071/spec); its bytes, size and type stay as recorded.

A comment or a message its author deleted since is served by every event of it without its body
(`deleted_at` and `deleted_by` in its place), and Dispatch refuses a post with an empty body (`400
INVALID_COMMENT`, `400 INVALID_MESSAGE`), so its create is sent with a placeholder body
(`deletedPostBody`), counted by event type in `deleted_bodies`; the post keeps its place, and its
delete is sent where the window holds it.

All paths are under `/api/v1`. The client keeps each document's text (the build's own text, below;
its own edits; the created documents), so an upload sends the current text with no read. Every edit
holds to what `POST /artifacts/{id}/edits` accepts at Dispatch 35efd326 (`replay_edit.go` names
the code): a `find` or an insert's anchor is matched once against the document's rendered text,
inside one textblock, so it holds no list marker, escape, table pipe or line break (else `404
TARGET_NOT_FOUND`, `400 TARGET_SPANS_BLOCKS`, `409 TARGET_AMBIGUOUS`), and a `with` is inline (two
paragraphs, or the block's own marker, is `400 INVALID_OP`). So each op replaces a plain run of one
line (outside code spans, emphasis, links, autolinks and inline HTML, in no fence or directive) by
plain text that is never empty. An edit is the logged diff (`edits.diff`) when the diff is complete
(not cut at 4,094 characters), the client's text is the version it was taken from (each context and
removed line is where its hunk says), and every run of changed lines is either as many lines
changed as removed, each a `replace` of the changed words widened a word at a time until unique, or
a paragraph added between two blocks, an `insert` of it after the one-line paragraph or heading
before it, anchored on a unique plain run of that line; else `replace`s of unique sentences by
synthetic words that change the length by the logged size change, as many sentences as a shrink
takes (`edits.substitute`). A version with no usable sentence is not sent (`no_edit`). Dispatch then
holds the client's text byte for byte, but for an answered ask block's `answered_at`, which the
seed set when it answered.

**The client's text is the build's** (`readBaseTexts`, `replay.base_docs`). The bundle holds the
markdown the Dispatch it was fetched from served, and a build renders a stored document its own
way, so a newer build can serve another text for the same document, and can refuse the older one:
markdown it stores round-trips, markdown an older build rendered need not. At Dispatch 8a911ecc one
of the LINUX bundle's documents is such a text. Its stored table row holds a code span with an
unescaped `|`; 35efd326 served that row as it was and read it back with the cells past the table's
width dropped, while 8a911ecc renders the same row with the pipe escaped outside the code span and
refuses the older form (`400 INVALID_MARKDOWN`, "a table row holding 7 cells where its table has
5"). Planned against the bundle's text, every upload of that document is refused by that build and
by no other, which measures the two renderings instead of the build. So, after
`public.loadtest_replay_ids` is read and before the window opens, the run reads each document the
plan modelled (`GET /artifacts/{id}/text`, the agent bearer) and, for every text the build serves
otherwise than the bundle holds it, plans again from the build's text. Where the build serves the
bundle's text, every document included, nothing is replanned and the plan is byte for byte the one
`loadgen replay-plan` prints. Both the reads and the replan happen before the window starts
(`prepareReplay`), so they cost the measurement nothing, and a document the build will not serve
keeps the bundle's text and is counted `unread`; a plan no document of which can be read is
refused.

**Reads** (the stated assumption): before each write, rho read actions on its issue (on the parent
for a created issue), read j of n sent (n - j) s before the write, never before the sub-window:

| Read | Requests |
| --- | --- |
| `read` | `GET /issues/{key}` \|\| `GET /issues/{key}/references` -> `GET /issues/{key}/events?after=<last_seq-10>&limit=10` -> `GET /references?to=dispatch://KEY` \|\| `?from=...` (\|\| `GET /agents` when a session holds the issue's claim) |
| `docread` | `GET /issues/{key}` -> `GET /artifacts/{id}/text` \|\| `GET /issues/{key}/comments?artifact={id}` |
| `commentref` | `GET /comments/{id}` -> `GET /references?to=<comment ref>` \|\| `?from=...` |
| `search` | `GET /search?q=<two synthetic words>&project=LINUX&limit=20&offset=0` |

A `docread` or `commentref` on an issue with no document or comment is a `read`. The reads before
a write are planned before it: they see the claim before the write, and pick only the comments and
documents that exist at 22:55 or whose creating write is sent before them, so no read waits on a
later write.

**Sending**: each action starts at window start + (offset - from) on its own goroutine, on its
own connection (a fresh transport, as each CLI call is a new process), under one 60 s deadline from
that time over all its requests, with no retry; its first failed request ends it. A write on a
document (an anchored root; a reply or resolve in an anchored thread, whose projection writes the
root's document; an edit, upload or create; an anchored ask; a typed ask's answer or resolve) sends
its reads at their times, then, before its write, waits until the previous planned write on that
document has returned, succeeded or failed. The wait counts inside the 60 s deadline, and the
write's latency then counts from its scheduled time, so a slow Dispatch still shows as latency and
saturation (`doc_order_waits`, `doc_order_wait_s`). Each request is one record of
the Requests table, named `<method> <pattern> [<kind>]`. Replay writes carry no marker, so the
delivery columns stay empty. A logged id resolves to the response of the run's own action that
created it (waited for) or to `public.loadtest_replay_ids`; an action naming an object that
neither has (a reply to a comment whose creation failed, say) is not sent and is counted in
`skipped_missing_dep` by kind. The roster replaces the `ses-lg` sessions: the bundle's roster ids
the listener accepts as a session key (the NATS KV key alphabet; an actor id such as
`legion-daemon:LINUX` is no session id and is skipped, `roster_skipped`), then synthetic ids up to
`-replay-roster`. Each registers with a title, a directory and its home issue's topic (the issue
its claim held at 22:55, else one of the kept issues) plus further issues' topics until its
registration is about 458 bytes, and keeps the 90 s heartbeat; each subscribes the same topics on
NATS. A request the action expects to fail (the issue create's `GET
/projects/{project}/architecture-sources`, which 404s at 35efd326 as it does for the CLI) does not
end its action; summary.json counts it under the route's `tolerated`, not its `failures`. Every
route's non-2xx answers are counted by `<status> <code>` in `codes`, the code read from Dispatch's
error body.

**The record.** At the window start: one read of Dispatch's `/proc/<pid>/stat` (utime + stime),
then `heap-start.pprof` (`/debug/pprof/heap`, no GC), then the first write. At its end:
`heap-end.pprof`, then a `/proc` read, then the CPU profile's end, the goroutine dump and
`heap.pprof`. After the drain, while Dispatch still runs, the end state of every document the run
wrote is read into `end_state.json`: its version, size and anchors over the stack's Postgres URL,
and where each anchor's block stands in the document over the run's own Dispatch client (`GET
/api/v1/artifacts/{id}/blocks`, the agent bearer). In the step directory,
`go tool pprof -sample_index=alloc_space -diff_base=heap-start.pprof -top envoy-dispatch heap-end.pprof`
gives the bytes allocated in the window alone, by function, where `envoy-dispatch` is the step's
Dispatch binary (`$LOADTEST_ROOT/bin/envoy-dispatch` until the next `stack.sh setup` rebuilds it;
`meta.json`'s `dispatch_build` names it by sha256). `summary.json` `replay`:

| Field | What it is |
| --- | --- |
| `inputs` | `rate_factor`, `reads_per_write`, `read_mix`, `upload_share`, `rng_seed`, `from_s`, `to_s`, `bundle_sha256` (of `bundle.meta.json`), `seed_dump_sha256` (from `$LOADTEST_ROOT/replay/last-reset.json`, else `""`), `gomaxprocs` (Dispatch's, from its environment, else `LOADTEST_GOMAXPROCS` or nproc), `dispatch_commit` (from `$LOADTEST_ROOT/bin/envoy-dispatch.json`) |
| `window_s` | Between the two `/proc` reads. |
| `cpu_source` | `proc`, or `none` with no Dispatch pid (`-allow-foreign`); the CPU fields are null then. On a cluster copy, `loadgen cgroup-merge` fills them from the cgroup and sets `cgroup` (Running on a cluster copy, The replay on the copy). |
| `dispatch_cpu_s` | Dispatch's CPU-seconds over the window. |
| `cores_full_rate` | `dispatch_cpu_s / window_s / rate_factor`. |
| `idle_cores_before` | Dispatch's cores over the 30 s before the window (the warm-up: the roster's heartbeats and the dashboard streams, no replay request). |
| `cores_full_rate_idle_corrected` | `(dispatch_cpu_s - idle_cores_before × window_s) / window_s / rate_factor`. |
| `drain_cpu_s` | Dispatch's CPU from the window's end until every action returned (at most 300 s). |
| `writes` | By kind: `planned`, `sent`, `failed`. |
| `skipped_missing_dep` | Actions (reads too) not sent for a missing object, by kind. |
| `substitutes` | `quote`: anchored roots sent with a substitute quote; `edit`: versions (edits and uploads) whose content is a substitute. |
| `edits` | Edit requests by derivation: `diff`, `substitute`. |
| `inflight_at_end`, `timeouts` | Actions in flight at the window end; actions that hit the 60 s deadline. |
| `saturated`, `saturated_reasons` | Saturated when Dispatch's 5 s cores reach 0.9 × `saturation_cores` in at least 10% of the window's samples (`dispatch_cpu`), an action timed out (`timeouts`), or more than 20 actions were in flight at the end (`inflight_at_end`). |
| `saturation_cores`, `saturation_cores_from` | The cores the CPU criterion was measured against: the least of Dispatch's `GOMAXPROCS`, the number of CPUs Dispatch's process may run on (its affinity mask: `LOADTEST_SERVER_CPUS` when that is set, whatever list the generator has, else the box's nproc) and the cgroup's CPU quota in cores, and which of the three set it (`gomaxprocs`, `nproc`, `cgroup_cpu_max` on a cgroup v2 box or `cgroup_cpu_quota` on a cgroup v1 one). `--gomaxprocs 3` on a 2-core pod is measured against 2 cores, not 3. |
| `roster` | Sessions registered. |
| `roster_skipped` | Bundle roster ids the listener refuses as a session key, replaced by synthetic ids. |
| `doc_order_waits` | Writes that found the previous write on their document still running and waited for it (Sending, above). |
| `doc_order_wait_s` | Those waits in seconds: `n`, `p50`, `p90`, `p99`, `max`. |
| `base_docs` | {`read`, `unread`, `differed`, `replanned`, `documents`}: the documents the plan modelled whose current markdown the build served and those it did not, how many it serves otherwise than the bundle holds them (their logged ids in `documents`, sorted), and whether the plan was built again from those texts (The client's text is the build's, above); null when the plan modelled no document. |
| `end_state` | {`documents`, `sha256`}: the documents the run wrote and the sha256 over one sorted line per document (its logged artifact id, its highest version number, that version's size, and, sorted, the sha256 of the quote and the block index of each unresolved anchored root comment on it). A block index is where the anchor's block stands in the document: `<i>` for the i-th top-level block, `<i>.<r>` for its r-th table row, `<i>.<r>.<c>` for that row's c-th cell, `-1` for a block id the document no longer holds. The digest covers the block index, not the block id, because Dispatch mints a fresh uuid for every block a write creates, so two runs that did the same work differ in their block ids. `end_state.json` in the step directory holds the lines' fields (ids, numbers and hashes, no quote text), keeps each anchor's `block_id` for debugging, and names the digested fields in its `digest` field. Null when a read failed (`-allow-foreign` with no Postgres or no API reachable). |

`meta.json` `replay` holds the same `inputs`, `cgroup_cpu_max`, `cgroup_cpu_quota`,
`heap_start_at`, `heap_end_at` and `last_reset` (`replay/last-reset.json`: the template,
`seed_dump_sha256`, `checksum`, ...); `nproc`, `build_commit` and `pg_direct` are `meta.json`'s
own. The cgroup's CPU quota is read from whichever hierarchy the box mounts:
`cgroup_cpu_max` is `/sys/fs/cgroup/cpu.max` (`<quota> <period>` in microseconds, `max` for no
quota) and is `""` on a cgroup v1 box, which has no such file; `cgroup_cpu_quota` is the quota
from either hierarchy, `{version, quota_us, period_us}` with `version` 2 for `cpu.max` and 1 for
`/sys/fs/cgroup/cpu/cpu.cfs_quota_us` and `cpu.cfs_period_us`, `quota_us` `-1` when no quota is
set, and null when neither hierarchy's files are there. The Dispatch that ran the step is
`meta.json`'s own top-level `dispatch_build` (the build JSON: `dispatch_commit`, `dispatch_tree`,
`dispatch_pprof_overlay`, `dispatch_binary_sha256`, `go_version`, `newest_migration`), with
`dispatch_commit` and `dispatch_binary_sha256` beside it, written once for every step, replay or
not (The step directory, below); `replay.inputs.dispatch_commit` names the same commit.

**Measuring a change.** This README states no merge rule: the work that asks for a measurement
states its own. It states how to run a comparison and what to compare.

A change to Dispatch's write path is measured with six runs of one bundle, one set of flags, one
`--gomaxprocs` and one `--rng-seed`: three with `--dispatch-commit` at the commit before the change
and three at its head. The plans are equal unless the two builds serve different markdown for a
document the window writes, which `replay.base_docs.documents` names on each side, so the runs
differ only in Dispatch.

Run the six on one box in one session, interleaved base, head, base, head, base, head, never three
of one build then three of the other. The absolute cores figure is a property of the machine and
the hour, not of Dispatch alone: the same binary, the same inputs and the same work at 35efd326
gave 9.60-9.98 cores at the full rate on 2026-10-28 23:50Z-01:53Z and 14.65-14.88 cores on the
2026-10-29 afternoon, on the same 2-core pod type. A comparison is valid only between runs
interleaved on one box in one session; runs from two sessions, or two boxes, are not comparable.

```bash
export LOADTEST_REPLAY_ISSUE=<issue>
for i in 1 2 3; do
  packages/envoy/loadtest/run-step.sh base-$i --replay --rate 0.05 --rng-seed 1 --gomaxprocs 2 --dispatch-commit B
  packages/envoy/loadtest/run-step.sh head-$i --replay --rate 0.05 --rng-seed 1 --gomaxprocs 2 --dispatch-commit H
done
```

B is the commit before the change and H is its head; the six steps are `base-1`, `head-1`,
`base-2`, `head-2`, `base-3`, `head-3`, in that order.

What to compare, from each step's `summary.json` and `samples.json`:

| Read | Where | What it says |
| --- | --- | --- |
| The CPU | `summary.json` `replay.dispatch_cpu_s` | Dispatch's CPU-seconds over the window: the figure the three base runs and the three head runs are compared on. The spread is the highest base run's value less the lowest. |
| The same work | `summary.json` `replay.end_state.sha256` | Equal hashes show the runs did the same work. Within one build they are always equal; across the two builds they are equal when neither replanned (`base_docs.replanned` false on both) and the builds' answers are the same, and can differ when the builds' renderings differ (The client's text is the build's, above). |
| Not saturated | `summary.json` `replay.saturated` | False in every one of the six runs that are compared. A saturated run measures the box's limit, not the change (A saturated run, below). |
| Memory | `samples.json` `rss_kib` key `dispatch`, over the samples with `in_window` true | Dispatch's resident size during the window. It is the memory figure of a replay: a replay is compared on Dispatch's CPU, so it is run without `-heap-samples` and reads no heap profile in the window (Resources, below). |

**A saturated run.** A run with `replay.saturated` true is discarded: it is not compared. Run it
again in the same place of the interleave, under a new name and with the same flags: a saturated
`base-2` is run again as `base-2b` before `head-2` starts (`run-step.sh` refuses a step name that
already holds a step). One upload past its 60 s deadline is enough to saturate a run, and at the
default F on a 2-core pod this happens in some full-window runs. If more than one run of one
comparison saturates, the reruns included, run the whole comparison again at a lower F, and name
that F.

The pull request quotes the six runs in their order, their `replay.dispatch_cpu_s`, the spread, the
command and the inputs (`replay.inputs`), and how many runs were saturated and run again.

**What the replay does not reproduce:**

- **GOMAXPROCS 16.** Production's Dispatch ran with 16 cores, and Go's garbage collector runs idle
  mark workers on idle processors, which count as CPU. On this box `GOMAXPROCS` is the server
  list's CPU count, nproc or `--gomaxprocs`, so there are fewer idle workers to count.
- **The machine's own speed.** The cores figure is a property of the box at the hour of the run,
  not of Dispatch alone: the same binary, inputs and work at 35efd326 gave 9.60-9.98 cores at the
  full rate on 2026-10-28 23:50Z-01:53Z and 14.65-14.88 on the 2026-10-29 afternoon, on the same
  2-core pod type. Only runs interleaved on one box in one session compare (Measuring a change,
  above).
- **Reads.** None were logged: the read actions are an assumption, rho per write at the read mix.
- **The edit and upload split.** U is an assumption: a named version with a diff is an upload with
  share U, else an edit.
- **Historical version contents.** The seed's history is synthetic padding at production's sizes.
  The text of a version whose diff was cut at 4,094 characters, or that has no diff, is a
  substitute of the logged size change; a created spec whose version 1 was unreadable is synthetic,
  of the logged size (`spec_sizes`).
- **The 22:47Z restart's warm-up.** Production's Dispatch restarted at 22:47Z, 8 minutes before the
  window. The replay starts on a quiet, prepared template after a 30 s warm-up.
- **Other projects' writes and events with no issue key.** The bundle holds LINUX's issues' event
  logs only: other projects' writes (2.6% of the window's) and events with no issue key are absent.
- **Browser tabs.** Beyond the 2 dashboard streams, no browser: no document websockets, no browser
  document edits or settlements (not sent), no dashboard refetches.
- **Embeddings.** Dispatch gets no AWS credentials locally, so it computes none.
- **Cloud SQL and its proxy.** Dispatch reaches the stack's local Postgres directly.
- **Resolved comments the window never refers to.** The seed does not recreate them.
- **The roster's exact size.** 762 sessions is an inference; the bundle names 452, and the rest are
  synthetic.
- **Sampling.** At F below 1, whole issues are kept or dropped, and `cores_full_rate` divides by F:
  the full rate is an extrapolation.
- **Production block ids.** The block maps are today's blocks, and most anchors' logged blocks no
  longer exist in them, so an anchor lands by the seed's rules (7,002 of 12,076 on the nearest
  surviving block).
- **CLI start-up.** The time a CLI process takes to start between its requests.

## The restart scenario

The restart work measures a Dispatch build before and after with these flags: a Dispatch restart
under load, dashboard live sockets that reconnect as a browser does (some of them an hour behind),
the refetch a browser makes, and comments that mention live sessions through a slow listener. The
same `loadgen` runs against both Dispatch builds (Before and after across commits, above):

```bash
packages/envoy/loadtest/stack.sh seed --min-events 13000
packages/envoy/loadtest/run-step.sh restart-1x --events 4 --sessions 400 --requests 60 \
  --live 50 --live-resume 1 --live-stale 10 --restart-at 90s \
  --mention-frac 0.2 --mentions 3 --envoy-rtt 200ms
```

### Resuming sockets (`--live-resume`)

Without `--live-resume`, each socket subscribes to the events view with no resume, and is dialed
again 1 s after the socket ends. With it, each socket reconnects as the dashboard does
(`packages/dispatch/web/src/api/live-socket.ts`, `api/event-feed.ts`):

- It keeps the highest event id it has received, and subscribes with
  `resume: {"since": "<that id>"}`, or with no resume when it has received none.
- It waits the dashboard's backoff before each attempt (`live-socket.ts` `reconnectDelayMs`): the
  first attempt after a dropped socket is spread uniformly over 2 s, and each later attempt waits
  half of `min(1 s × 2^attempt, 30 s)` plus a random share of the other half. An attempt whose
  dial is refused (Dispatch is down), or whose subscription Dispatch will not start, is a failed
  attempt, and the socket backs off again.
- Every end of a socket counts the same way: a Dispatch restart (close 1012), the close at a
  socket's 30-60 min age (4001), a transport error.
- Just before each attempt it reads the event log's head, `select max(id) from events`, over a
  direct Postgres connection. The frames of the new socket whose event id is at or below that
  head are the **replay**: they committed before the reconnect.
- Each reconnect is one entry of `reconnects.json`: the socket, the kind (`last_id`, `stale`,
  `no_id`), when its dial started and whether that was after the restart began, the `since`, the
  head, the failed attempts before it, the gap from the previous socket's end to the
  `events_start` frame, the time from the dial's start to that frame, the frame's
  `replay_complete`, the replayed frames, their bytes (each frame's whole message), the time from
  the dial's start to the last replayed frame, and the refetch.
- Replayed frames count in `live frames`, but the live latency columns do not time them: their
  delay is the socket's absence.

A subscription's `events_start` says `replay_complete` true only when Dispatch replayed every
event after the resume it was sent. `internal/dispatch/api/live_events.go` (`maxLiveReplay`,
`maxLiveReplayBytes`) replays at most 3000 events whose encodings, display trees included, total
at most 16 MiB; past either bound it replays nothing and says false, as it does for a
subscription that named no resume and for a resume whose event the log no longer holds.
The bounds limit the memory and the work of one replay, not a span of time: how many events
commit in a minute varies.

`--live-resume` needs the live socket. A build that serves the SSE feed instead (The dashboard
stream, above) is refused before the window: its streams are read without resuming.

### Stale sockets (`--live-stale`)

The first K sockets (0 to K − 1) subscribe once with `since` the event that has 12,600 rows above it,
read just before the dial: a tab that comes back after an hour at the outage night's 3.5
events per second. They do it at their first reconnect that starts after `stack.sh
restart-dispatch` has begun, and resume from their last id at every other reconnect.
The cursor is counted in rows because each start of Dispatch raises the event ids to the database's
clock, so a distance of ids can cover a handful of rows. `loadgen run` refuses
`-live-stale` when the event log holds fewer than 12,601 rows; `stack.sh seed --min-events 13000`
gives it more (The seed, above).

### The refetch

On a reconnect whose `events_start` says `replay_complete: false`, the dashboard refreshes every
query it holds (`api/event-feed.ts` `refreshEverything`). The socket does the same with the route
mix: it issues every route whose caller is `browser`, once each, all at once, as the socket's
viewer (`X-Dispatch-User: viewer-<i>`), with `{key}` the socket's issue (issue i of the issues in
use) and `{project}` that issue's project. In the default route mix these are the six routes of
the dashboard tab:

- `browser GET /api/v1/issues/{key}` (issue read)
- `browser GET /api/v1/issues?project={project}` (issue list)
- `browser GET /api/v1/inbox` (inbox)
- `browser GET /api/v1/me/replies` (replies)
- `browser GET /api/v1/me/state` (state)
- `browser GET /api/v1/issues/{key}/events?after=0&limit=200` (issue events)

The refetch counts in the Live reconnects table, not in the request columns. `run.log` lists the
routes; `summary.json` keeps them in `live_reconnects.refetch_routes`. A route mix with no
`browser` route makes no refetch.

### The restart (`--restart-at`)

At `--restart-at` into the window, `loadgen run`:

1. takes a sampler sample at once, and the next samples 5 s apart from there;
2. marks Dispatch as restarting, so its absence is not a stack exit;
3. reads the old Dispatch pid's CPU ticks every 20 ms until it has exited, so its shutdown work
   counts;
4. runs `bash $LOADTEST_STACK_SH restart-dispatch`, under the run's lock token, and logs its
   output in `run.log` (`restart:` lines);
5. reads `stack.json` for the new pid.

The sampler keeps each process's CPU ticks across its pids: the old pid's last reading plus the
new pid's own. So `Dispatch cores` in the Resources table covers the window across the restart.
The Restart table gives Dispatch's and Postgres's CPU-seconds from the restart's start to 60 s
after it, and per 5 s, from the samples' ticks interpolated linearly at each end. The CPU profile
(`cpu.pprof`) covers the window from the restarted Dispatch's `/healthz` to its end, since one
profile cannot span two processes. Writes and requests sent while Dispatch is down fail, and count
as such.

### Comment mentions (`--mention-frac`, `--mentions`)

- A comment write (`comment`, `anchored` or `reply`) mentions K sessions with probability F. The
  draw comes from a generator seeded by the write's marker, so the event schedule is the same with
  and without mentions. The K sessions are distinct and other than the writing session.
- The comment's body carries `mentions: [{"target": "session:ses-lg-NNNN"}, ...]` and no
  `delivery`, so Dispatch uses its default delivery, `steer`
  (`internal/dispatch/api/comment_create.go` `validateCommentMentions`).
- Dispatch resolves each mention with the listener (`GET /v1/registry/<session>`), and refuses a
  session that does not advertise the delivery as a capability
  (`internal/dispatch/api/envoy_resolve.go` `resolveDeliveryTarget`). So with `--mention-frac`
  every session registers with `capabilities: ["steer"]`; the sessions are live (registered, with
  their heartbeats). Dispatch then sends each mention through the listener
  (`POST /v1/messages/send`), which publishes it to the session's own NATS subscription. A comment
  with mentions also makes Dispatch resolve the issue's route.
- `--envoy-rtt D` puts a latency proxy with round trip D between Dispatch and the listener, so
  each of those listener calls costs about D more. `loadgen`'s own registrations and heartbeats
  reach the listener directly.

## Delivery latency

A **receipt** is one envelope that one session gets on a topic it subscribes to. Its time is when
`loadgen`'s NATS handler runs. A receipt is matched to its write by the event `id` in the
envelope's payload.

A write's **primary event** is the event with the lowest id among the events that carry its marker
and have its kind's primary type. Only primary events on issue topics are timed.

- **From sent**: the receipt time minus the write's send time. The send time is when the client
  started the write's request. For an upload, it is the start of the `POST`, not of the `GET`
  before it. So the value also includes the client's own wait for a connection and the time to
  write the request.
- **From arrival**: the receipt time minus the write's arrival time. The arrival time is when the
  whole request is in Dispatch's socket (`httptrace.ClientTrace.WroteRequest`). When the trace does
  not see that, it is when the client started the request. So the value includes the time in
  Dispatch's accept queue, the header read, the pool wait, the lock and the commit, as the outage
  work's spec asks: "time spent queued before the commit counts" (its acceptance line 4). The
  client's own wait for a connection is in `summary.json` as `conn_wait_ms`, so a generator that
  queues its own requests shows it.
- **From commit**: the receipt time minus the commit time of the primary event's transaction.
  - The seed installs `public.loadtest_event_commits` and an `AFTER INSERT` trigger on
    `public.events`. For each new event that carries a marker, the trigger copies the event id,
    the type and the first marker in its payload. Events without a marker insert nothing.
  - After the grace period, `loadgen` reads `pg_xact_commit_timestamp(xmin)` of the rows whose
    marker is one of the run's in-window writes, its nonce included. This needs
    `track_commit_timestamp = on`.
  - The trigger runs inside the transaction and inside the commit-order lock that it measures. Its
    cost is one small insert, with no round trip.
  - The value compares a time from `loadgen`'s clock with a time from Postgres's clock. On the local
    stack both are the box's clock. Elsewhere the column needs the generator and Postgres on one
    clock.

The counts:

- **Offered**: the writes whose scheduled arrival is in the window.
- **Committed**: the offered writes whose primary event is in `public.loadtest_event_commits` with the
  write's marker, whatever their HTTP status. A write that hit the 30 s client timeout but committed
  counts, and gets delivery latencies. Another run's rows never count: their nonce differs.
- **Expected issue-topic receipts**: the committed primary events × the sessions that subscribe to
  the topic of the event's issue. **Got** is the issue-topic receipts of primary events.
  `missing` = expected − got.
- **Agent-topic receipts**: route copies on session agent topics. Counted (`agent_topic_receipts`),
  not timed.
- **`clock_anomalies`**: the receipts whose event committed before its write arrived. It must be 0
  on the local stack. A value above 0 means that the two clocks disagree.
- **`commit_times_missing`**: the primary events with no commit time. They get no latency from
  commit.

When `loadgen` cannot read the run's rows of `public.loadtest_event_commits`, `events.commits_error` holds
why. Then every count and latency that comes from the commit rows is 0 because nothing was read, not measured:
committed (also per kind), the issue-topic and agent-topic receipts, the expected receipts,
`missing`, `other_events`, `other_receipts`, `commit_times_missing`, `clock_anomalies` and every
delivery latency. So is `live.live_frame_ms_from_write_response`, and
`resources.dispatch_cpu_s_per_op` is null. The tables show those cells as `-` with the mark
`(commit rows not read)`, and the step fails (Run one step, above). A step with no write in the
window reads no rows: nothing depends on them.

Every percentile of a step's `summary.json` and `TABLES.md` is the lower nearest rank: the value at
index ⌊p/100 × (n − 1)⌋ of the sorted values (`sample.go`). `loadgen accesslog`'s report, the issue
list's report among it, and `loadgen server-latency`'s take the nearest rank instead: the value at
rank ⌈p/100 × n⌉ of the sorted values, counted from one (`server_latency.go`, `nearestRank`).

## The step directory

| File | What it holds |
| --- | --- |
| `summary.json` | The step's results. Every table cell comes from it (The tables, below). `config.marker_nonce` is the run's marker nonce (Event kinds, above). `config.schedule` is the `--schedule`, absent without one. `config.dashboard` is the dashboard stream the build under test served, `live` or `sse` (The dashboard stream, above), and `config.live` their count. `config.server_cpus` and `config.generator_cpus` are `LOADTEST_SERVER_CPUS` and `LOADTEST_GENERATOR_CPUS`, the CPU lists the stack and `loadgen` were pinned to, the generator's as `check_cpu_lists` settled it, `""` when not pinned (Environment, above). `sessions.stream_consumers` is `ENVOY_NOTIFICATIONS`'s own `consumer_count` at the step's `start` and `end`, beside `sessions.registered`; a count `null`, with `start_error` or `end_error`, is a read that failed. `metrics` is the Pools and admission table's source; `box_busy_before` and `box_busy_gate` are `meta.json`'s two readings of the box, side by side (`null` when not read, the gate's for a step run without it); `resources.cpu_throttled_periods` and `resources.cpu_throttled_ms` are how often and how long CFS throttled the pod `loadgen run` runs in over the window, the server's too on the local stack and the runner pod alone on a cluster copy (`null` when `cpu.stat` was not read: Throttling, Environment, above). `pacing` is what the generators sent against their schedule, `set_aside` is there only when that sets the step aside, and `accept` is the API listener's accept backlog and the box's TCP opens (The set-aside rule, above). `recovery` is present only when the schedule has a drop: a segment whose factor is lower than the preceding segment's factor (Load schedule and recovery, above). `stack_exits` is there only when a stack process exited during the step: each entry's `name`, `pid` and `first_seen_gone`. Such a step failed. `events.commits_error` is there only when the run's commit rows could not be read (Delivery latency, above). Such a step failed too, and so did a step whose `sessions.stream_consumers.end` is above twice `sessions.registered` (Run one step, above). `live_reconnects`, `restart` and `comment_mentions` are `null` without `--live-resume`, `--restart-at` and `--mention-frac`. |
| `TABLES.md` | The tables of this step. `loadgen tables` writes it. |
| `meta.json` | Mode 600 (owner only). The step name and arguments (`args`: the normalized flag list, each flag given to `loadgen run` once as `-name=value` in name order, the URL of each of `-url`, `-listener`, `-nats-mon`, `-pprof` and `-metrics` read whole by Go's `net/url` and written without its userinfo and its `password` parameter, and `-nats` split at commas as nats.go splits it, each server without its own userinfo; the user name goes too, since nats.go takes a user name with no password as the NATS token. `-pg` is written from pgx's own parse of it (`pgconn.ParseConfig`, the parser `pgx.Connect` uses), never from the text given: `postgres://`, each host and port pgx would try, comma-separated (a port the URL leaves out as pgx fills it in, such as 5432), then `/` and the database, such as `postgres://127.0.0.1:15432/dispatch`; never its user, password, `sslpassword` or any other parameter, and `<redacted>` when pgx does not read it as a URL. The two tokens come only from their files (`-token-file`, `-listener-token-file`), and a Postgres URL with a password only from `-pg-file` (The guard, above); each of those flags is recorded as the path it names, which is no credential. No file of the step, and no line that `loadgen run` prints, holds a token, a URL password or a NATS token), `start`, `window_start`, `window_end`, `end`, `nproc`, CPU model, kernel, `box_busy_before` and `box_busy_before_window_s` (5), `box_busy_gate`, `box_busy_gate_readings` and `box_busy_gate_max` (the quiet-box gate's reading the step started on, every reading it took and its bar: A quiet box before each step, Environment, above; `null` for a step run without the gate), `gomaxprocs`, the `GOMAXPROCS` Dispatch runs with, read back from the running process's `/proc/<pid>/environ` (`unset` when its environment holds none; `""` when it could not be read, and then `gomaxprocs_error` says why: no Dispatch pid under `-allow-foreign`, or the read failed), beside `server_cpus` (`LOADTEST_SERVER_CPUS`, `""` unpinned) and `server_cpu_count` (its CPU count, `null` unpinned): with the list set, a step whose `gomaxprocs` is not that count is refused before its window (CPU pinning, Environment, above), `generator_cpus` (the list the generator ran on, as `check_cpu_lists` settled it; `""` unpinned), `cpu_quota` (the CPU quota of the pod `loadgen run` runs in, the server's too on the local stack and the runner's alone on a cluster copy: cgroup v2's `cpu.max` text, `max 100000` for none, else cgroup v1's `cpu.cfs_quota_us` and `cpu.cfs_period_us` as `<quota> <period>`, `-1 100000` for none; `null` when neither can be read) and `quota_cpus` (that quota in whole CPUs, rounded down; `null` without a quota: The pod's CPU quota, Environment, above), the Postgres version (`postgres_version`: empty when it could not be read, and then `postgres_version_error` says why), `build_commit` and `build_dirty` (the Dispatch checkout `stack.sh` built from), `dispatch_commit`, `dispatch_binary_sha256` and `dispatch_build` (the whole of `$LOADTEST_ROOT/bin/envoy-dispatch.json`: the Dispatch binary this step ran, which `--dispatch-commit`/`LOADTEST_DISPATCH_COMMIT` makes another commit than `build_commit`; empty, and `run.log` says so, when that file is absent), the seed meta, the `stack.json` path, `pg_direct` (always `false` under `-allow-foreign`, which takes nothing about the target from `stack.json`), `envoy_rtt` (`--envoy-rtt`; `""` without it, and always under `-allow-foreign`), `allow_foreign`, the pids at the start and `marker_nonce`. `box_busy_before` is the share of the box's CPU time, all CPUs, that was not idle or I/O wait over 5 s just before the step, from two `/proc/stat` reads: `run-step.sh` reads it with `loadgen box-busy` before its reset, after the quiet-box gate's own readings (`-box-busy-gate`, `-box-busy-gate-max`), and passes it as `-box-busy-before`; a `loadgen run` without that flag reads it itself (Requirements, above). `null` when `/proc/stat` gave no ticks. |
| `run.log` | `loadgen run`'s log: the configuration with the schedule and the marker nonce, the guard, the dashboard choice (the stream count, `live` or `sse`, and the URL), the `meta: quiet-box gate:` line of the gate's readings and bar, a warning when `box_busy_before` is above 10%, the `meta:` line of Dispatch's `GOMAXPROCS` and the server CPU list (and the refusal of a step whose `GOMAXPROCS` is not that list's count), the sampler's metrics endpoint and pids, the NATS subscriptions, the registrations, the stream's consumer count at the step's start and at its end (or why that read failed), the window, the refetch routes under `--live-resume`, the restart's `restart:` lines, failed writes, the first three failed reads of each Postgres probe and of the 5 s sampler's Postgres, pprof, metrics and NATS reads (and each one's total, past three), the first three failed readings of the accept backlog (and their total, past three) or why it is not read at all, a failed read of the commit rows, of the transaction ids or of the Postgres version, the result line, the `pacing:` and `accept:` lines, the `SET ASIDE` line of a set-aside step, and the failure line when a stack process exited, the commit rows were not read or the stream gained more consumers over the step than its sessions allow. An endpoint that a line names is written without its URL password. |
| `samples.json` | The 5 s samples: CPU ticks (each process's ticks across its pids) and RSS per process, `/proc/stat` ticks, Postgres connections by state, goroutines, pool waiters, the heap (every 15 s, under `-heap-samples` alone), Dispatch's `/metrics` (`metrics`: every `dispatch_*` series, keyed `name{label="value",...}` with the labels sorted by name), NATS `/varz`. With `--restart-at`, one more sample at the restart's start. The heap is `heap_live_bytes` and `heap_live_objects`: the sums of `inuse_space` and `inuse_objects` in Dispatch's binary heap profile (`/debug/pprof/heap`), which the runtime scales from its sampled records to estimates of the live heap as of its last GC. It is not runtime.MemStats `HeapInuse`, and the sampler never reads `?debug=1`: that text formats every heap record, grew past 500 MB, and its reads took 29% of Dispatch's CPU in the r16 replay. Without `-heap-samples`, which is the default, no sample holds a heap read at all and the harness asks Dispatch for no heap profile inside the window (Resources, below). An older run's `samples.json` holds `heap_inuse` (with `heap_alloc` and `heap_sys`, read in each sample, with no `heap_at`), runtime.MemStats from `?debug=1`; `loadgen curves` still reads it, under its own name. `failed_reads` names a sample's reads that failed (`postgres`, `goroutines`, `heap`, `metrics`, `nats`); their values in that sample are 0 (`metrics` absent, `nats` empty) and enter no statistic. A read that failed once the run had ended is neither named nor counted. Dispatch's pprof reads fail while `--restart-at` restarts it. The heap read runs on its own, one at a time with up to 2 minutes each, so a slow read of a large heap delays no sample: each read lands in the first sample after it ends, with its end in `heap_at`, and enters the window (`heap_in_window`, `resources.heap_live_mib`, `pprof_read_errors`) by that time. |
| `arrivals.json` | The generators' arrivals per second (The set-aside rule, above): `warmup` and `window`, one entry per second of each counted from its own start (`second`), with `requests_scheduled`, `requests_sent`, `events_scheduled` and `events_sent`, every population and the replay's actions summed; then `requests_sent_after_window` and `events_sent_after_window`; then each kind's largest lateness, sent minus scheduled in ms, of the window's arrivals (`requests_max_lateness_ms`, `events_max_lateness_ms`) and of the warm-up's (`requests_warmup_max_lateness_ms`, `events_warmup_max_lateness_ms`), `null` for a span that held none. Scheduled is the second the schedule put an arrival in; sent is that second too unless the generator let it go more than 100 ms later, and then the second it let it go. |
| `accept-backlog.json` | The API listener's accept backlog and the box's TCP opens, one reading a second from the step's start to the window's end (The set-aside rule, above): `port`, `limit` (`/proc/sys/net/core/somaxconn`, `limit_source`), `backlog_error` when the queue was not read at all, and `readings`, each with `at`, `in_window`, `rx_queue`, `tx_queue`, `active_opens`, `passive_opens`, `active_opens_per_s`, `passive_opens_per_s` and an `error` when part of it was not read. A value not read is `null`, never 0. |
| `window-requests.txt` | Each sent route-mix request whose scheduled arrival was inside the window, one line of `<sequence number> <caller> <GET\|GET-IF> <template>`, then ` unanswered` when no HTTP status arrived. The request's `User-Agent: loadgen/1 <step> <sequence number> [<tag>]` joins it to Dispatch's `user_agent` access-log field. Warm-up requests get sequence numbers but no rows. Requests dropped at the cap have no rows. |
| `reconnects.json` | Under `--live-resume`: every reconnect of every live socket, in and out of the window (The restart scenario, above). |
| `cpu.pprof` | Dispatch's CPU profile over the whole window; with `--restart-at`, from the restarted Dispatch's `/healthz` to the window's end. |
| `heap.pprof` | Dispatch's heap profile at the end of the window. |
| `heap-start.pprof`, `heap-end.pprof` | Under `-source replay`: Dispatch's heap profile at the window's start and end (The replay, above). |
| `end_state.json` | Under `-source replay`: the end state of every document the run wrote, read after the drain, and its sha256 (`replay.end_state`, The replay, above). |
| `last-reset.json` | A `--replay` step's copy of `$LOADTEST_ROOT/replay/last-reset.json` (The replay, above). |
| `heap.txt` | The same heap profile as text (`/debug/pprof/heap?debug=1`), with the runtime's memory statistics (`# runtime.MemStats`, which `loadgen codepaths` reads). `loadgen run` fetches it once, after the window, the CPU profile, the goroutine dump and `heap.pprof`, so its 500 MB render falls outside the window and outside the CPU profile; on the VM deployment nothing else reads Dispatch's profiling port either (The profiling tunnel, below). Its fetch has 10 minutes, since with a heap of tens of GiB the text is over 500 MB; a fetch cut short leaves no `# runtime.MemStats` block, and `loadgen codepaths` then shows `-` in each row from runtime.MemStats, with a note saying why. |
| `goroutines.txt` | Dispatch's goroutine dump (`debug=2`) at the end of the window, after the CPU profile. |
| `goroutines.summary.txt` | The goroutines that wait for a pool connection, the goroutines in `events.(*Broker).Append`, other request and document goroutines, and the top states. |
| `cpu.top.txt`, `cpu.cum.txt` | `go tool pprof -top` of `cpu.pprof`: by own time (40 nodes) and by cumulative time (80 nodes). |
| `heap.top.txt` | `go tool pprof -top` of `heap.pprof`, by in-use bytes (40 nodes). |
| `envelope-<type>.json` | One envelope that a session got on an issue topic, per event type, with a marker when one arrived. |
| `envelope-agent.<type>.json` | The same for an agent topic. `envelope-agent.send.json` is a listener send there, which carries no event type: a mention under `--mention-frac`. |
| `relay-frames.csv` | Under consumer delivery, one row per relay frame: the session, the stored subject, the stream sequence, `Envoy-Delivered`, the store time and the receipt time (Unix ns), the event id, whether it was a duplicate, the frame's dedupe identity (the envelope's `event_id`, else its `dedupe_key`) and whether the session answered it `done`. |
| `lost-pairs.json` | Only in a step whose accounting found a `lost` (write, session) pair (`events.by_class.<class>.lost`, Sessions, above): one record per pair, by commit time, earliest first. `lost` counts every lost pair of the step, `written` those below, `limit` the bound of 1,000, and `truncated` says the bound was reached and the later `lost - written` pairs were left out. Each pair carries `event_id`, `kind` and `marker` (the write's counter in the run; with `config.marker_nonce` it is the marker the write carried), the `issue` whose topic it was owed on, `commit_ns`, the `session` and its `class`, the session's own `sub_sent_ns`, `sub_ack_ns`, `unsub_sent_ns` and `unsub_ack_ns` (so a reader sees for itself that the commit fell inside the session's life and on neither edge of it), the write's `write_status` and `write_error`, `event_receipts` and `event_relay_frames` (the receipts of that event any session took, and those of them that came as a relay frame: both 0 says the event reached no session at all, above 0 says this session alone missed it), and `session_received` with `session_last_recv_ns` (what this session did take, and when it last took anything). A step that lost no pair writes no such file. |
| `pg-statements.json` | Postgres's slowest statements over the step's window and the lock waits beside them, which R6 of dispatch://INFRA-988 asks for; `loadgen pg-statements` writes it (The step's Postgres readings, below). `statements` is the slowest by total time first, each with `query` (normalized by `pg_stat_statements`), `queryid`, `calls`, `total_ms`, `mean_ms`, `rows`, `shared_blks_read` and `shared_blks_hit`, a column the installed extension does not offer being null. `lock_waits` is one entry per (lock, waiter, blocker) its samples of `pg_locks` saw, each with `lock_type`, `target`, `mode`, `waiter_query`, `blocker_query`, `observations`, `first_seen`, `last_seen`, `seen_for_s` and, where the server has `pg_locks.waitstart`, `wait_ms_max` and `wait_ms_mean`, longest wait first. `reset` records the reset at the window's start — its `call`, `result_type`, `ok`, `at`, `returned` and `error` — so a step whose reset failed is not read as a step with few statements, and `lock_samples`, `lock_sample_failures`, `lock_interval_s` and `lock_wait_source` say how the waits were sampled. `loadgen step-check` reads it: the file must be there with at least one statement, and `lock_waits` must be there and may be empty, which is a step where nothing waited. |
| `pg-size.json` | The database's size in bytes at the step's start and at its end (`start_bytes`, `end_bytes`, with `start_at` and `end_at`), which R6 asks for; the two phases of `loadgen pg-size` write it. `end_bytes` is null until the end phase has run. `loadgen step-check` takes both above 0 and the end at or above the start: a step adds rows and drops no table. |
| `dispatch.log` | Dispatch's log for the step. |
| `route-cost.json` | Written on request by `loadgen route-cost`: server elapsed-ms p95, request counts, 304 counts and other non-2xx counts of seven reads (Before and after across commits, above). |
| `conditional-prime.json` | Only in a step whose route mix has a `GET-IF` route: the two unmeasured priming reads of each of its readers and URLs before the load, their statuses, and the keys left with no ETag (Conditional reads, above). |
| `listener.log`, `nats.log` | The listener's and NATS's logs since their restart in the reset. |
| `envoy-proxy.log` | Under `--envoy-rtt`: the log of the latency proxy in front of the listener. |
| `restart.json`, `backlog.json`, `warm.json`, `restart-report.json` | Of a `restart-step.sh` step only: the restart's times and start attempts, the backlog runs' summaries, and the report (The listener restart, above). |

A file that a step could not take is absent, and `run.log` names the reason. The Postgres log stays
in `$LOADTEST_ROOT/pg/log`, the proxy log in `$LOADTEST_ROOT/logs/proxy.out`.

A step that never opened its window leaves its not-run record beside its directory, `<step dir>.not-run.json` (Run one step, above).

`loadgen tables <step dir>...` renders the tables of one or more steps again. With one directory it
writes `TABLES.md` in it. With more, it writes `TABLES.md` in the current directory, or the file
that `-out` names. Under `stack.sh loadgen`, the current directory is `$LOADTEST_ROOT`. It also
writes `cpu.top.txt`, `cpu.cum.txt`, `heap.top.txt` and `goroutines.summary.txt` in each step
directory. `-tops=false` does not write these files. `run-series.sh` uses `-tops=false` for the
series `TABLES.md`, because `run-step.sh` already wrote them for each step.

`loadgen step-check <step dir>` judges one step against acceptance A3 of dispatch://INFRA-988,
from the step's own files alone, so a step's conformance is read rather than asserted:

```bash
# One step of a run, judged where the run keeps it:
"$LOADTEST_ROOT/bin/loadgen" step-check /legion/scratch/tmp/lt/runs/<run>/steps/2x
```

It prints the step's name, factor and window, then one line per clause, `<clause>: <reading> —
ok|FAIL|n/a`, and a verdict line; it exits 1 when a clause fails, so a role puts the output
straight into the check's result. The clauses are:

- **the rates of R5.** First that the step's own targets are R5's rates for the step it stands
  for — production's own 4 writes and 60 requests a second in the `baseline` population at every
  factor, and the `loop` population's writes, reads and unit starts each at the step's
  `config.loop_factor` times R5's 3.5, 38.5 and 1.75 — then that what the step offered met those
  targets, within 5% both ways: the writes offered, the reads sent, each population's own share
  of them, the unit starts (the unit sessions of `events.by_class` over the warm-up and the
  window, which is the span the start schedule runs over), and the unit sessions live at one
  time (the median of the once-a-second samples against the start rate times a session's life).
  Both halves are needed: a step run at half its read rate meets the target it was given, and
  only the first half sees that the target was not the step's.
- **the bound of R5**: no proposal held more than 30 unit sessions at once
  (`loop_sessions.most_on_one_proposal`).
- **every measurement of R6**, each its own clause with its reading: the write latency of each
  kind and the read latency of each route, the delivery latency from arrival and from commit,
  the delivery of each session class, the notifications expected, received, lost and duplicate,
  the session start, subscribe and unsubscribe latencies, the offered and committed rates, the
  unit sessions at one time and the most on one proposal, the writes a document cap refused, the
  CPU and memory of Dispatch, the Auth Proxy, each listener, NATS, the load generator
  (`config.generator_role`'s machine) and Postgres, the requests waiting for a database
  connection, Postgres's slowest statements and lock waits, Dispatch's CPU profile, and the
  database's size at the start and the end. A measurement the step's own load leaves nothing to
  make — a baseline step has no unit session — is `n/a` and no failure; one the step should hold
  and does not is `FAIL` and is named, with the file it is read from.
- **a pass or a fail for each criterion of R8**, judged by the spec loop's series rule
  (`loadgen curves -series loop`, The pass rule and the knee rule, below) read here one step at a
  time, and its void rule. A criterion with no verdict for want of a file the step should hold —
  no `cgroup.json` for (d), no `cloudsql-cpu.json` for (h) — fails this check even though the
  curves draw the step without it: A3 asks that the step's own file say pass or fail.
- **the set-aside rule** (The set-aside rule, above): `ok` with the furthest second of the
  requests and of the event writes; `set aside`, with why, for a step whose generator sent more
  than a tenth over a second's schedule or recorded nothing scheduled of a kind the step was to
  send, which no clause counts as failed and which opens the verdict line with `SET ASIDE, neither
  a pass nor a failure` and still exits 1, since the step's own file then says neither pass nor
  fail; `FAIL` for a `summary.json` with no `pacing`, since then nothing says the generator kept
  its schedule.

### The step's Postgres readings

Three readings R6 asks for are the server's own and come from no sampler: the window's slowest
statements, its lock waits, and the database's size before and after the load. `loadgen
pg-statements` and `loadgen pg-size` take them, beside the instance's CPU and memory that
`loadgen cloudsql-cpu` reads from Cloud Monitoring. Both take the database's URL as a file
(`-pg-file`), as every credential of this package is taken, so no password reaches a command
line; `vm/vm.sh` writes that file at mode 600 for the step and removes it afterwards.

```bash
# At the step's start, after the reset and before the load:
"$LOADTEST_ROOT/bin/loadgen" pg-size -step <step dir> -pg-file <url file> -phase start
"$LOADTEST_ROOT/bin/loadgen" pg-statements -step <step dir> -pg-file <url file> &
# At its end, after the load: SIGTERM the watcher, wait for it, then the second size.
kill -TERM "$!"
"$LOADTEST_ROOT/bin/loadgen" pg-size -step <step dir> -pg-file <url file> -phase end
```

`pg-statements` runs for the length of the step. At its start it reads the catalogue — the
installed `pg_stat_statements`, the columns its version of the view offers, the
`pg_stat_statements_reset` the server has and what that call returns, and whether `pg_locks`
carries the `waitstart` Postgres 14 added — and resets the statistics, so the statements it
reads at the end are this step's own. A database with no `pg_stat_statements`, or a view it
cannot read a total time from, is refused there and then, with no file written.
`pg_stat_statements.track` and `.max` are flags of the instance, and they carry no view: the
extension belongs to the database it was created in, and every reset makes the step's database
again from the template, so `vm/vm.sh` runs `create extension if not exists
pg_stat_statements` in the step's database after the reset and before these collectors
(`pg_collect_start`). A reset the server refused does not stop the step; it is recorded in
the file's `reset`, so a window whose statistics still hold older steps is not read as a step
with few statements.

Over the window it reads `pg_locks` every `-interval` (2 s), naming each waiter's blocker from
the same scan as the run's own sampler does and never calling `pg_blocking_pids`. A lock wait
that is over leaves no row, so the waits are sampled rather than read once, and each entry says
how many samples saw it and how long it was in view beside the length `pg_locks.waitstart`
gives. On SIGTERM or SIGINT it reads the window's `-top` (50) slowest statements, writes
`pg-statements.json` and exits 0; a run killed before that leaves no file, which is how
`loadgen step-check` tells a collector that never ran from one that ran and found nothing.

`pg-size -phase start` writes the size before the load and `-phase end` adds the size after it
to that same file. An end phase with no start file is refused rather than writing a start size
of 0, which would read as a step that began with an empty database.

## The tables

`TABLES.md` has nineteen tables, and a twentieth, Replay, when a step replayed. Each has one row
per step, but Live reconnects (one row per step and resume kind), Requests by route (one row per
route) and Recovery windows (one row per window). The
window is the measured window (`--duration`). "Cores" means CPU-seconds per second. A cell is `-`
when it has no value, and also when the read that it comes from failed; a failed read also marks
the step name with `(commit rows not read)`, `(1 failed read)` or `(<n> failed reads)` (below), so
no cell shows a failed read as a measured 0. A JSON path below is a field of the step's
`summary.json`. When a step is set aside (The set-aside rule, above), `TABLES.md` opens with
`**SET ASIDE: no pass and no failure.**`, each set-aside step and why, before its first table,
and the step's name carries the mark `(set aside)` in every table.

### Events, delivery and requests

| Column | Unit | What it shows | Source |
| --- | --- | --- | --- |
| `step` | name | The step name, with the mark `(set aside)` when the step is set aside (The set-aside rule, above), `(<process> exited)` when a stack process exited during the step, and `(commit rows not read)` when the run's commit rows could not be read (below). | `config.step`, `set_aside`, `stack_exits`, `events.commits_error` |
| `start (UTC)` | date and time | The start of the window. | `meta.json` `window_start` |
| `sessions` | count | The simulated sessions. | `config.sessions` |
| `events/s target / offered / committed` | writes per second | The target rate, then the offered writes and the committed writes, each divided by the window. `0` when the target is 0. The target is `--events` times the schedule's time-weighted mean factor (1 without `--schedule`). Committed is `-` when the commit rows were not read. | `config.events_per_s`, `config.schedule`, `events.offered_per_s`, `events.committed_per_s` |
| `write errors non-2xx / transport` | count | The offered writes that got a status outside 2xx, then the offered writes that ended with no complete response: a connection error, the 30 s client timeout, or a failed read of the spec before an upload. A 429 or 503 answer to that read is the upload's status outside 2xx, not a transport error (Connection failures, below). | `events.write_errors.non_2xx`, `events.write_errors.transport` |
| `write refusals OVERLOADED / DATABASE_BUSY / REQUEST_TIMEOUT / EDIT_QUEUE_FULL` | count | The offered writes whose answer outside 2xx carried each refusal code in its JSON `code`: `429 OVERLOADED` (admission), `503 DATABASE_BUSY` (a pool's acquire bound), `503 REQUEST_TIMEOUT` (a read's deadline), `429 EDIT_QUEUE_FULL` (a document's writer gate). The other answers outside 2xx are `events.refusals.other_non_2xx`. | `events.refusals.codes` |
| `write connect timeout / refused / reset / response timeout` | count | The offered writes with no complete response, by connection failure (Connection failures, below). | `events.refusals.connection_failures` |
| `write refusal ms p50 / p99` | ms | The write latency of the writes answered 429 or 503: from arrival to the end of the answer. | `events.refusals.refusal_ms` |
| `delivery ms from arrival p50 / p99` | ms | Delivery latency from arrival, over every issue-topic receipt of a primary event. `-` when the commit rows were not read. | `events.delivery_ms_from_arrival` |
| `delivery ms from commit p50 / p99` | ms | Delivery latency from commit, over the same receipts. `-` when the commit rows were not read. | `events.delivery_ms_from_commit` |
| `issue-topic receipts got / expected` | count | The issue-topic receipts of primary events, then the expected number. `-` when the commit rows were not read. | `events.issue_topic_receipts`, `events.expected_issue_topic_receipts` |
| `req/s target / sent` | requests per second | The target rate, then the requests sent in the window divided by the window. `0` when the target is 0. The target is `--requests` times the schedule's time-weighted mean factor (1 without `--schedule`). The mark `(below 95%)` follows when the sent rate is below 95% of the target. | `config.requests_per_s`, `config.schedule`, `requests.target_per_s`, `requests.sent_per_s`, `requests.below_target` |
| `req 2xx` | percent | The share of sent requests that got a 2xx status. | `requests.ok_2xx` ÷ `requests.sent` |
| `req ms p50 / p99` | ms | Request latency, from arrival (as for a write) to the end of the response body, over every sent request, failures included. A failed request counts with the time it took to fail: about 30,000 for the client timeout, and about 5,000 for the 5 s connect timeout. A request that never connected has no arrival, so its time starts when the client began the request. | `requests.latency_ms` |
| `req refusals OVERLOADED / DATABASE_BUSY / REQUEST_TIMEOUT / EDIT_QUEUE_FULL` | count | The same as for writes, over the sent requests. | `requests.refusals.codes` |
| `req connect timeout / refused / reset / response timeout` | count | The same as for writes, over the sent requests. | `requests.refusals.connection_failures` |
| `req refusal ms p50 / p99` | ms | The request latency of the requests answered 429 or 503. | `requests.refusals.refusal_ms` |
| `requests dropped at the in-flight cap` | count | The requests scheduled in the window that the generator did not send, because 25,000 were in flight. | `requests.dropped_inflight_cap` |

In `summary.json`, `requests.routes` records each mix line's `scheduled` arrivals before
dispatch, requests `dropped` at the in-flight cap and requests `answered` with an HTTP status.
`count` counts sent requests. If a body read fails after the HTTP status arrives, the request
counts in both `answered` and `transport_errors`. `config.readers` names the supplied readers
file, when there is one, and `config.reader_count` is the number of logins available to the mix.

A refusal column reads `-` for a `summary.json` from before refusals were counted.

**Connection failures.** The request trace records whether the request got a connection
(`httptrace` `GotConn`). A request that did not:

- `connect refused`: the dial was refused (`ECONNREFUSED`).
- `connect timeout`: the dial timed out (the error that `ConnectDone` reports, after the client's
  5 s dial timeout), or the client's 30 s timeout ran out while it waited for a connection.
- `reset`: any other failure.

A request that got a connection: `response timeout` when the client's 30 s timeout ran out while it
waited for or read the response, `reset` otherwise (a reset or an EOF on the connection). A failed
read of the spec before an upload with no connection failure, such as an answer without the
revision token, counts in `write errors … transport` but in none of these columns. A 429 or 503
answer to that read is Dispatch refusing the upload: it counts as a refusal of the write, with the
read's code and latency (`write errors non-2xx`, the write refusal columns and `write refusal ms`),
not as a transport error.

Each write also records the connection it rode, from the same trace (`GotConnInfo`): whether the
transport dialled it or took it from its idle pool, and how long it had been idle. `run.log` names
it on every failed write, after the error: `a new connection`, `a reused connection idle for
412ms`, or `no connection`. An `EOF` with no answer is a connection the server closed without
telling the client. #2402's server change counts those closes in
`dispatch_http_conns_closed_unanswered_total`. This tree's Dispatch does not serve that series.
The trace still says whether a failed write took a pooled connection and how long that connection
had sat there. The round-22 run threw the trace's connection away, so its four `EOF`s named no
connection at all.

**The below-target mark.** `(below 95%)` in `req/s target / sent` means that the step sent fewer
than 95% of its target requests per second. Its request columns then describe a lighter load than
its name says. `TABLES.md` repeats this under the table when a row has the mark.

**The stack-exit mark.** `(dispatch exited)` after the step name, in every table, means that the
named stack process (`dispatch`, `listener`, `nats`, `proxy` or `postgres`) exited during the step
(`stack_exits` in `summary.json`). The step failed, and its row does not measure the load: its
numbers show a stack without that process. `TABLES.md` repeats this under the first table when a
row has the mark.

**The commit-rows mark.** `(commit rows not read)` after the step name, in this table, the
write-latency-by-kind table, the resources table, the delivery-from-sending table and the two
recovery tables, means that `loadgen` could not read the run's rows of
`public.loadtest_event_commits`: the database has no `commit-trigger.sql`, or Postgres did not
answer. `events.commits_error` says why. Every cell that depends on those rows shows `-`, not a
measured 0: here the committed rate, both delivery latencies and the receipts; per kind the
committed count; in the resources table the Dispatch CPU-s per operation; the delivery from sent
and the live frame latency from write response; and in the recovery tables the recovery seconds,
each window's committed events and whether it recovered. The step failed (Run one step, above).
`TABLES.md` repeats this under each table where a row has the mark.

**Connect timeouts above 1x.** At 10x on the 2-vCPU pod (series run of 2026-10-27, step
`step-10x`), most requests and writes ended with `dial tcp …: i/o timeout` after 5 s, and
`req ms p50` was about 5,000. During a second 10x run, a second client (`curl` to `/healthz` from
another process) did not connect either, while about 3,200 connections to Dispatch's port waited
in `SYN_SENT` (`/proc/net/tcp`). It connected again when the generators stopped. Thus new
connections to Dispatch's port were not accepted on the box, and the cause is not the
generator's own client. `run.log` lists each failed write with its error, and the
`connect timeout` columns count these failures. INFRA-592 found the generator itself stalled in
those steps and then sending its overdue arrivals at once; the Generator pacing and accept backlog
table (below) now shows both, and sets such a step aside.

### Generator pacing and accept backlog

What the generators sent against their schedule, how late their latest arrival was, and the API
listener's accept backlog and the box's TCP opens over the window (The set-aside rule, above). A
`summary.json` from before these readings shows `-` in their cells. Under the table, `Not measured`
names each step whose backlog, limit or opens were not read, with why (`accept.backlog_error`,
`limit_error`, `opens_error`).

| Column | Unit | What it shows | Source |
| --- | --- | --- | --- |
| `step` | name | The step name, with its marks. | `config.step` |
| `requests sent / scheduled` | count | The requests the generators let go in the window, then those the schedule put in it; an arrival counts in its scheduled second unless sent more than 100 ms late. | `pacing.requests.sent`, `pacing.requests.scheduled` |
| `requests most over schedule` | ratio, then second | The window's second furthest over its schedule, `sent / max(scheduled, 10)`, and that second, counted from the window's start: `1.04x (s 17)`. `-` with nothing scheduled or sent. | `pacing.requests.max_over`, `pacing.requests.max_over_second` |
| `requests max lateness ms` | ms | The most any request the window's schedule held was sent after its scheduled time. `-` with none. | `pacing.requests.max_lateness_ms` |
| `events sent / scheduled` | count | The same for the event writes. | `pacing.events.sent`, `pacing.events.scheduled` |
| `events most over schedule` | ratio, then second | The same for the event writes. | `pacing.events.max_over`, `pacing.events.max_over_second` |
| `events max lateness ms` | ms | The same for the event writes. | `pacing.events.max_lateness_ms` |
| `set aside` | yes or no | `yes:` when the step is set aside, with `<n> seconds`, the seconds of the window that broke the rule, and `no <kind> recorded` for each kind the step was to send that recorded nothing scheduled; `no` otherwise. | `set_aside.seconds`, `set_aside.unrecorded` |
| `accept backlog max / limit` | connections | The window's highest `rx_queue` of the API listener's LISTEN socket, then the queue's limit (`somaxconn`). | `accept.backlog_max`, `accept.backlog_limit` |
| `seconds above half the limit` | count | The window's readings, one a second, whose `rx_queue` was above half the limit. | `accept.seconds_above_half` |
| `opens max/s active / passive` | per second | The most `Tcp: ActiveOpens`, then `PassiveOpens`, that `/proc/net/snmp` gained in one second of the window. | `accept.active_opens_max_per_s`, `accept.passive_opens_max_per_s` |

### Write latency by kind

There is one column per kind, in this order: `comment`, `anchored`, `reply`, `edit`, `upload`.

| Column | Unit | What it shows | Source |
| --- | --- | --- | --- |
| `step` | name | The step name, with the mark `(commit rows not read)` when the run's commit rows could not be read (Events, delivery and requests, above). | `config.step`, `events.commits_error` |
| `comment ms p50 / p99 (committed / offered)` | ms, then count | Write latency of the kind's writes that got a 2xx status: from arrival to the end of the response body. Then the committed and offered writes of the kind. `-` alone when the step offered no write of the kind. `-` before the counts when no write of the kind got a 2xx status. `-` for committed when the commit rows were not read. | `events.by_kind.comment.write_ms`, `.committed`, `.offered` |
| `anchored ms p50 / p99 (committed / offered)` | ms, then count | The same for `anchored`. | `events.by_kind.anchored` |
| `reply ms p50 / p99 (committed / offered)` | ms, then count | The same for `reply`. | `events.by_kind.reply` |
| `edit ms p50 / p99 (committed / offered)` | ms, then count | The same for `edit`. | `events.by_kind.edit` |
| `upload ms p50 / p99 (committed / offered)` | ms, then count | The same for `upload`. The write latency covers the `POST` only, not the `GET` before it. | `events.by_kind.upload` |

`events.by_kind.<kind>` also holds `primary_type` and the kind's delivery latencies.

### Resources

The sampler reads every 5 s. It uses the samples from the window start to 5 s after the window end.
A process's cores are its CPU ticks at the last of those samples minus the ticks at the first,
divided by 100 ticks per second and by the seconds between the two samples.

| Column | Unit | What it shows | Source |
| --- | --- | --- | --- |
| `step` | name | The step name, with the mark `(commit rows not read)` when the run's commit rows could not be read (Events, delivery and requests, above), then `(1 failed read)` or `(<n> failed reads)` when n of the sampler's Postgres and pprof reads in the window failed (below). | `config.step`, `events.commits_error`, `resources.pg_read_errors`, `resources.pprof_read_errors` |
| `Dispatch cores mean / peak 5 s` | cores | Dispatch's mean cores in the window, then its highest cores in one 5 s sample interval. | `resources.cpu_cores_mean.dispatch`, `resources.cpu_cores_peak_5s.dispatch` |
| `Postgres cores` | cores | Mean cores of the stack's Postgres: the postmaster, its live children and the postmaster's time for children that exited. | `resources.cpu_cores_mean.postgres` |
| `listener cores` | cores | Mean cores of the listener. | `resources.cpu_cores_mean.listener` |
| `NATS cores` | cores | Mean cores of `nats-server`. | `resources.cpu_cores_mean.nats` |
| `loadgen cores` | cores | Mean cores of the `loadgen run` process: the generators, the sessions and the samplers. | `resources.cpu_cores_mean.loadgen` |
| `proxy cores` | cores | Mean cores of the latency proxy. | `resources.cpu_cores_mean.proxy` |
| `box busy` | percent | The share of the box's total CPU time (all CPUs) that was not idle or I/O wait, from `/proc/stat`. | `resources.sys_busy_frac` |
| `box busy before / gate` | percent | The same share over 5 s just before the step, read by `run-step.sh` before its reset, while Dispatch is stopped: the other work on the machine, other roles' processes in the pod included. Above 10%, the step shared the box (`run.log` warns); after the slash, the reading of the quiet-box gate the step started on, at or under `LOADTEST_MAX_BUSY_BEFORE` (A quiet box before each step, Environment, above), and `-` for a step run without the gate. | `meta.json` `box_busy_before` / `box_busy_gate` |
| `Dispatch RSS max MiB` | MiB | Dispatch's highest resident memory (`VmRSS`) in a sample. | `resources.rss_mib_max.dispatch` |
| `heap live MiB p50 / max` | MiB | Dispatch's live heap, read every 15 s under `-heap-samples`: the in-use bytes of its heap profile (`/debug/pprof/heap`, the sum of `inuse_space`), a sampled estimate, not runtime.MemStats `HeapInuse`. `-` for a step run without that flag, which is the default: it read no heap (Why the harness reads no heap profile in the window, below). A step of an older run, whose `summary.json` holds `resources.heap_inuse_mib` (runtime.MemStats `HeapInuse` from `?debug=1`) in its place, shows that with the mark `(MemStats HeapInuse, older run)`, and a note under the table says it is a different metric. | `resources.heap_live_mib`, or an older run's `resources.heap_inuse_mib` |
| `goroutines p50 / max` | count | Dispatch's goroutines, from `/debug/pprof/goroutine?debug=1`. | `resources.goroutines` |
| `goroutines waiting for a pool connection p50 / max` | count | Dispatch's goroutines with a pgx pool `Acquire` frame (puddle) in their stack. | `resources.pool_acquire_goroutines` |
| `Postgres connections max` | count | The highest number of `pg_stat_activity` rows for database `dispatch`. It includes up to 5 connections of `loadgen`: the sampler, the lock probe, the ungranted-lock sampler, the transaction-id hold sampler and the transaction-id probe; a step with editors adds 2 (the room sampler and the durable probe), and the window's two readings of `artifact_versions` hold 1 for a moment each. | `resources.pg_conns_total.max` |
| `connections waiting on a lock p50` | count | The p50 of `dispatch` connections with state `active` and wait event type `Lock`, over the samples that saw at least one. `0` when no sample saw one. An advisory lock wait has this type. | `resources.pg_conns_by_state["active\|Lock"]` |
| `Dispatch CPU-s per operation` | CPU-seconds | Dispatch's mean cores divided by the operation rate. An operation is a committed write or a sent request in the window. `-` when the commit rows were not read. | `resources.dispatch_cpu_s_per_op` |
| `pod CPU throttled periods / ms` | count / ms | How often and how long CFS stopped the processes of the pod `loadgen run` runs in over the window for passing that pod's CPU quota, from its `cpu.stat` at the window's start and end (Throttling, Environment, above): on the local stack that pod is the server's too, so a cell other than `0 / 0` means the pinned server was stopped with the rest of the pod for part of the window; on a cluster copy it is the runner pod alone, and Dispatch's throttling is `cgroup.json`'s `throttled_s`; `-` means `cpu.stat` was not read (`null`, never 0). | `resources.cpu_throttled_periods`, `resources.cpu_throttled_ms` |

`resources` also holds every process's RSS, Postgres connections by state, and NATS messages in and
out per second and slow consumers. The NATS rates are over the first and last in-window `/varz`
reads that worked, `null` when fewer than two worked; slow consumers are the last such read's,
`null` when none worked. Under `-allow-foreign`, `loadgen` has no stack pids, so only the `loadgen`
cores have a value, and no stack process is checked for an exit.

A sample's read of `pg_stat_activity` fails when the query fails or the sampler cannot connect;
its read of Dispatch's goroutine or heap profile fails when the GET fails, answers other than 200,
or holds no goroutine total (for the heap: does not parse as a profile, or has no `inuse_space` or
`inuse_objects`); its read of NATS `/varz` fails when the GET fails, answers other than 200 or
holds no JSON. `resources.pg_read_errors` counts the
in-window samples whose Postgres read failed, `resources.pprof_read_errors` the in-window goroutine
and heap reads that failed, and `resources.nats_read_errors` the in-window NATS reads that failed.
The row carries the mark `(1 failed read)` or `(<n> failed reads)` with the sum of the first two;
no column shows the NATS reads. `run.log` shows the first three of each kind and their total; its
totals count every sample from the warm-up to the end of the grace period, while
`pg_read_errors`, `pprof_read_errors` and `nats_read_errors` count in-window samples only, so the
two totals can differ. A failed read enters no statistic, so the Postgres, goroutine, pool-waiter
and heap columns are over the reads that worked, and a column with no read that worked shows `-`,
not 0. `TABLES.md` repeats this under the table when a row has the mark.

**Why the harness reads no heap profile in the window.** By default the sampler takes no heap
profile from Dispatch while the window runs: it sends no request to `/debug/pprof/heap` at all,
`heap live MiB p50 / max` shows `-`, and Dispatch's resident memory (`Dispatch RSS max MiB`, read
from `/proc`) is the memory the tables show. Dispatch writes any heap profile itself, inside its
own process, so every profile read inside the window is charged to the CPU this harness measures
for Dispatch, and the binary profile `-heap-samples` reads (below) has had no measurement of its
own share in a replay. The text form this sampler read before shows what such a read can cost:
over six GC-pass runs, `runtime/pprof.writeHeap`'s cumulative time was 46% to 51% of the
profile's total (`go tool pprof -top -cum -nodecount=100000 <dispatch binary> cpu.pprof`, the
`runtime/pprof.writeHeap` line's cum). On an older Dispatch build that text render buffered
gigabytes in `text/tabwriter`; a client that timed out (30 s) left the render running, and the
renders piled up until one run grew Dispatch's RSS to 9.4 GB and the pod was OOM-killed. No
sampler reads the text form now. The goroutine profile is far cheaper to render and stays. The
binary profiles at the window's edges stay too (`heap-start.pprof`, `heap-end.pprof`, and
`heap.pprof` and `heap.txt` after the CPU profile): they are taken before the window's measured
work, or once it has ended.

**Reading the heap in the window: `-heap-samples`.** A run given `-heap-samples`
(`run-step.sh --heap-samples`, and every `cluster.sh step`, whose curves show the heap series)
reads Dispatch's live heap every 15 s inside the window, as the `heap live MiB p50 / max` column
and `samples.json` `heap_live_bytes` above describe. That read takes the binary profile
(`/debug/pprof/heap`, no `?debug=1`), which is far cheaper than the text: the text's reads took
29% of Dispatch's CPU in the r16 replay. It is not free, though: Dispatch writes the binary
profile itself, inside the process, so those writes are charged to the CPU this harness measures
for Dispatch. Use the flag where the heap is the question (a capacity curve, a leak hunt), and
leave it off where Dispatch's CPU is (a replay that compares one build against another).

### Pools and admission

The 5 s sampler tries to scrape #2402's Prometheus endpoint (`GET <metrics>/metrics`). The
legacy startup path sets that port via `DISPATCH_METRICS_ADDR`. The sampler keeps every
`dispatch_*` series it reads in `samples.json` under `metrics`. The table uses the in-window
samples (as Resources, above). A maximum is over the
samples whose scrape worked; a delta is the last such sample minus the first, and needs
two. A series that the first sample lacks counts from 0 there: a pool that opens on first use has
no series until it opens. A scrape that fails (the GET fails or answers other than 200, the text
does not parse, or it holds no `dispatch_*` series) counts as a failed read and a skipped metrics
sample. This tree's Dispatch does not listen on that separate metrics port, so the table shows
zero scraped samples and `-` in the columns for the metrics themselves. A skipped scrape is not
one of the failed reads of the Resources mark. `run.log` shows the first three failed scrapes
and their total.
Under `-allow-foreign` without `-metrics`, every sample is skipped.

| Column | Unit | What it shows | Source |
| --- | --- | --- | --- |
| `step` | name | The step name. | `config.step` |
| `metrics samples scraped / skipped` | count | The in-window samples whose scrape worked, then those whose scrape failed. | `metrics.scraped`, `metrics.skipped` |
| `pool waiting max` | count | Per pool (`requests` first, then by name), the highest `dispatch_db_pool_waiting`: acquires waiting for a connection. | `metrics.pools.<pool>.waiting_max` |
| `pool in use max` | count | Per pool, the highest `dispatch_db_pool_in_use_conns`. | `metrics.pools.<pool>.in_use_max` |
| `pool acquire p99 ms` | ms | Per pool, the 99th percentile of the acquires in the window, from the deltas of the `dispatch_db_pool_acquire_seconds` buckets: the upper bound of the bucket that holds it (the lower nearest rank, as every percentile here). `>30,000` when it is in the `+Inf` bucket, past the last bound. `-` with no acquire. | `metrics.pools.<pool>.acquire_p99_ms`, `.acquire_p99_above_ms` |
| `checkouts per request` | ratio | The `requests` pool's checkouts (the delta of `dispatch_db_pool_acquire_seconds_count`) divided by the in-window requests and offered writes that got an HTTP status, whatever it was. | `metrics.checkouts_per_request`, `metrics.pools.requests.checkouts`, `requests.answered`, `events.answered` |
| `HTTP queued max read / write` | count | The highest `dispatch_http_queued` of each class: requests waiting for admission. | `metrics.http_queued_max` |
| `HTTP in flight max read / write` | count | The highest `dispatch_http_in_flight` of each class: admission units that admitted requests hold. | `metrics.http_in_flight_max` |
| `HTTP refused queue_full / wait_exceeded` | count | The delta of `dispatch_http_refused_total` by reason, both classes summed: the requests that Dispatch refused `429 OVERLOADED`. | `metrics.http_refused` |
| `doc writer queued max` | count | The highest `dispatch_doc_writer_queued`: writers waiting for a document's writer gate. | `metrics.doc_writer_queued_max` |
| `settlements running / waiting max` | count | The highest `dispatch_settlements_running`, then the highest `dispatch_settlements_waiting`. | `metrics.settlements_running_max`, `metrics.settlements_waiting_max` |
| `log records dropped` | count | The delta of `dispatch_log_dropped_total`, every level summed: log records that Dispatch dropped because its log writer fell behind. | `metrics.log_dropped` |

`metrics.pools.<pool>.checkouts` holds every pool's checkouts.

### Session delivery, listener and NATS

| Column | Unit | What it shows | Source |
| --- | --- | --- | --- |
| `step` | name | The step name, with the mark `(commit rows not read)` as in the first table. | `config.step`, `events.commits_error` |
| `sessions on consumer / without one` | count | The sessions whose last registration answered `consumer`, then those whose answer named no consumer or that got none. `-` when the step wrote no delivery summary. | `sessions.delivery` |
| `delivery ms from publish p50 / p99` | ms | Delivery latency from publish, over the issue-topic receipts of primary events that carry the store time. `-` when the commit rows were not read. | `events.delivery_ms_from_publish` |
| `delivery ms from arrival p50 / p99` | ms | As in the first table. | `events.delivery_ms_from_arrival` |
| `issue-topic receipts lost` | count | Expected minus got. | `events.missing` |
| `relay frames / duplicates / redelivered` | count | The relay frames, those of a sequence already received, and those with `Envoy-Delivered` above 1. | `sessions.delivery` |
| `listener cores first / last third` | cores | The listener's cores over the first and the last third of the window's samples. | `resources.trends.listener` |
| `listener RSS MiB first / last third (max)` | MiB | Its mean RSS in each third, then its highest. `resources.trends.listener.rss_slope_mib_per_min` holds the least-squares slope. | `resources.trends.listener`, `resources.rss_mib_max.listener` |
| `NATS cores first / last third`, `NATS RSS MiB first / last third (max)` | cores, MiB | The same for `nats-server`. | `resources.trends.nats` |
| `ENVOY_NOTIFICATIONS consumers start / end (sessions registered)` | count | That stream's own `consumer_count` before the sessions register and after the load, then the sessions the step registered. `?` is a count the read did not get. A step whose end count stands more than twice those sessions above its start count fails (Run one step, above). | `sessions.stream_consumers`, `sessions.registered` |
| `JetStream consumers max (server-wide)` | count | The most JetStream consumers in a sample (`/jsz`): every consumer the server holds, the key-value buckets' watchers included. | `resources.js_consumers_max` |
| `pull requests/s all / session` | per second | The pull requests on the stream's consumers, then those on session consumers. | `resources.pull_requests_per_s`, `resources.session_pull_requests_per_s` |
| `JetStream API requests/s` | per second | The JetStream API requests (`/jsz` `api.total`). | `resources.js_api_per_s` |

### Commit-order lock

The lock probe reads once a second from 20 s after the window start to the window end. When the
window is shorter than 20 s, it starts at the window start. The lock is Dispatch's database-wide
advisory lock `0x4449535041544348` (`internal/dispatch/events/broker.go`), which orders event
commits.
It read every 20 ms before INFRA-988 measured what that cost on the instance it was measuring:
68,062 calls in one 1x hour for 2,938 s of database time, 7.3% of every statement the window ran
and about 0.82 of one of the instance's 8 cores.

| Column | Unit | What it shows | Source |
| --- | --- | --- | --- |
| `step` | name | The step name, with the mark `(1 failed read)` or `(<n> failed reads)` when the probe had failed reads. | `config.step`, `commit_order_lock.errors` |
| `time held` | percent | The share of samples in which a backend held the lock. | `commit_order_lock.held_fraction` |
| `waiters p50 / max` | count | The backends that wait for the lock, per sample. | `commit_order_lock.waiters` |
| `hold ms p50 / p90 / p99` | ms | Hold durations. One hold is a run of samples with the same holder pid and transaction start. It lasts from its first sample to the sample that ends it. A hold that is open at the last sample is not counted. The resolution is the sample interval. | `commit_order_lock.hold_ms` |
| `holds seen` | count | The holds counted for `hold ms`. | `commit_order_lock.holds_observed` |
| `what the holder was doing (share of held samples)` | text, percent | Up to four holder states, most frequent first, each with its share of held samples. A state is `<state> (<wait event type>:<wait event>)`, or `active: <query>` with the query cut to 70 characters. `idle in transaction (Client:ClientRead)` means that Postgres waits for Dispatch to send the next statement. | `commit_order_lock.holder_doing` (up to 12 entries) |

**The failed-reads mark.** `(<n> failed reads)`, or `(1 failed read)`, after the step name, in this
table, the ungranted-locks table and the transaction-id holds table, means that n of that probe's
reads (of `pg_locks`; of `pg_stat_activity` for the transaction-id hold sampler) failed: a failed
query, or a failed connect, which counts as one and leaves the probe with no sample.
`commit_order_lock.errors`, `ungranted_locks.errors` and `xid_holds.errors` count them, and
`run.log` shows the first three of each probe and their total. The probe's samples miss those
reads, so its shares are over the reads that worked, and a row with no sample reads `-`, not 0: a
probe that failed is never shown as a lock nobody held. `TABLES.md` repeats this under the table
when a row has the mark. The transaction-ids table uses the mark `(1 failed read)` for its probe
(Transaction ids, below). None of these probes feeds the committed, receipt or delivery columns, so
a failed read marks its own table and does not fail the step.

When the event-lock change removes the commit-order lock, this table reads 0 by construction. No
backend can hold or wait for a lock that Dispatch does not take. The ungranted-locks table
(Ungranted locks, below) is then the measure of lock waits.

### Delivery from sending, and live socket frames

Each dashboard stream (`--live`) follows the event feed on the stream the build under test serves,
probed before the step started (The dashboard stream, above): the dashboard live socket, or the
SSE endpoint of a Dispatch that serves no such socket. The frames, the bytes and every column here
are the same on either one.

On the live socket, each stream opens `GET /ws/live` as `viewer-<i>` and sends the frame a
dashboard tab sends for the event feed, `{"type":"subscribe","sub":"events","view":{"kind":"events"}}`,
with no resume, so it follows the feed from its head. Dispatch answers `events_start`, then one
`event` frame per event: `{"type":"event","sub":"events","id":"<n>","event":<the event's JSON>}`. Only
`event` frames count as frames; `events_start`, `heartbeat` and every other frame type are read and
not counted. The frame time is when its message arrives. Only the frames that arrive in the window
count. A frame's event id is its `id`. An `ended` frame (the subscription fell behind) is answered
with the same subscribe frame on the same socket, as a tab does. When the socket ends (Dispatch
closes each at a random 30-60 min age with 4001, and at shutdown with 1012), or its subscription is
refused or ends before its `events_start`, the socket is dialed again a second later. Each socket
offers permessage-deflate, as a browser does. `live_bytes` is the bytes of every message the
sockets read, after decompression.

Against a build that serves no `/ws/live` (The dashboard stream, above), each stream is instead
`GET /api/v1/events` as `viewer-<i>`, with `Accept: text/event-stream`, asked again a second after
the stream ends. Dispatch writes each event there as `id: <n>`, `event: <type>` and `data: <the
event's JSON>`, closed by a blank line; a frame counts on that blank line, and `: open` and
`: heartbeat` comments do not. The frame time is when the blank line arrives, and a frame's event
id is its data's `id`, else its `id:` field. `live_bytes` is then the bytes of every stream read.
The columns below are the same for either stream; `config.dashboard` names which one ran.

| Column | Unit | What it shows | Source |
| --- | --- | --- | --- |
| `step` | name | The step name, with the mark `(commit rows not read)` when the run's commit rows could not be read (Events, delivery and requests, above). | `config.step`, `events.commits_error` |
| `NATS delivery ms from sent p50 / p99` | ms | Delivery latency from sent (Delivery latency, above), over every issue-topic receipt of a primary event. `-` when the commit rows were not read. | `events.delivery_ms_from_sent` |
| `live frame ms from created_at p50 / p99` | ms | The frame time minus the `created_at` of the frame's event, over every frame with a `created_at` that a reconnect did not replay (The restart scenario, above). | `live.live_frame_ms_from_created_at` |
| `live frame ms from write response p50 / p99` | ms | The frame time minus the time when the client read the write's response. Only the frame of a primary event counts, and not a replayed one. Its write must be in the window, have a 2xx status and be committed. A write with no complete response has no response time, so its frames do not count. `-` when the commit rows were not read. | `live.live_frame_ms_from_write_response` |
| `live frames` | count | The event frames of all dashboard streams that arrived in the window, replayed ones included. | `live.live_frames` |
| `live order violations` | count | The frames whose event id is not more than the event id of the previous frame on the same connection. The check starts again on each new connection. A value above 0 means that a stream sent events out of id order. | `live.live_order_violations` |
| `transport` | name | The dashboard stream the step's streams ran on: `live` (`GET /ws/live`) or `sse` (`GET /api/v1/events`). The column is there only when a step used something other than `live`. A step whose `summary.json` has no `config.dashboard` is read from the older `live.transport` (`sse` there is `sse` here, `ws` and `none` are `live`), and one with neither field, from a run before either, reads `live`. | `config.dashboard`, else `live.transport` |

### Ungranted locks

The ungranted-lock sampler reads `pg_locks` once a second, from the same start to the same end as the
lock probe (Commit-order lock, above). It reads over a direct Postgres connection, not through the
proxy. Each sample lists every heavyweight lock that a backend waits for (`granted` is false). The
sampler groups these waits by lock type, target and mode.

The target names the lock:

- `commit_order_lock`: Dispatch's commit-order advisory lock (Commit-order lock, above).
- `notify_commit_lock`: the commit lock of Postgres's `NOTIFY`. It is the `object` lock on database
  0 that `PreCommit_Notify` takes.
- A relation name, for a `relation` or `tuple` lock. For a relation in another database, `loadgen`
  reads the name after the step, with one short connection to that database. When that read
  fails, the target is `<database>:<oid>`.
- `row_wait`, for a `transactionid` lock: a wait for a row that another transaction locked.
- `<classid>:<objid>`, for another advisory lock.
- The ids of the lock, joined by `:`, for any other lock.

For each wait, the sampler records the waiter's statement and the statement of its first blocker.
The first blocker is the backend with the lowest pid that holds the same lock, granted, in the same
`pg_locks` read. For a relation lock, that holder can hold a mode that does not conflict with the
wait. Each statement is the `query` of `pg_stat_activity`, cut to 80 characters.

The sampler reads once a second, as the lock probe now does, because each read costs Postgres CPU
on the box it measures. Read every 20 ms with about 45 waiters at 1x, one read took 75 to 180 ms
of a Postgres backend, and 1x committed 0.29 to 0.82 events/s, against 1.63 to 1.81 without the
sampler, on the same build and seed (2026-10-27). The lock probe kept its own 20 ms until
INFRA-988 measured the same effect on it (Commit-order lock, above). It never calls
`pg_blocking_pids`, which takes exclusive access to Postgres's lock manager.

| Column | Unit | What it shows | Source |
| --- | --- | --- | --- |
| `step` | name | The step name, with the mark `(1 failed read)` or `(<n> failed reads)` when the sampler had failed reads (Commit-order lock, above). | `config.step`, `ungranted_locks.errors` |
| `samples with an ungranted lock` | percent | The share of samples that saw at least one ungranted lock. | `ungranted_locks.share_of_samples_with_any_ungranted` |
| `locks waited for: type target mode, samples with a waiter, waiters p50 / max` | text, percent, count | Up to four groups. The group with a waiter in the most samples comes first. Each group shows its lock type, target and mode. Then it shows the share of samples with at least one waiter in the group. Then it shows the waiters per sample, p50 / max. A sample with no waiter in the group counts as 0. | `ungranted_locks.groups[]`: `locktype`, `target`, `mode`, `share_of_samples_with_waiter`, `waiters_p50`, `waiters_max` |
| `top waiter query → first blocker query (count), per lock` | text, count | One entry for each group of the column before, in the same order. The entry is the most frequent pair of waiter statement and first-blocker statement, then the number of waits with that pair. `(none)` is an empty statement: the sampler found no blocker, or the backend had no statement text. | `ungranted_locks.groups[].top_pairs[0]`: `waiter_query`, `blocker_query`, `count` |

`ungranted_locks.samples` is the number of samples and `ungranted_locks.errors` the failed reads.
`groups` holds every group, and `top_pairs` holds up to 3 pairs per group, most frequent first. A
step whose sampler took no sample has `-` in every cell.

### Transaction ids

| Column | Unit | What it shows | Source |
| --- | --- | --- | --- |
| `step` | name | The step name, with the mark `(1 failed read)` when the transaction-id probe's connect or one of its two reads failed (Commit-order lock, above). | `config.step`, `resources.xid_read_error` |
| `transaction ids per s` | transaction ids per second | The transaction ids that Postgres assigned per second in the window, in all databases of the server. The transaction-id probe reads the next transaction id (`pg_snapshot_xmax(pg_current_snapshot())`) at the window start and at the window end. It divides the difference by the seconds between the two reads. The probe assigns no transaction id itself. `-` with the mark when a read failed (`resources.xid_read_error` holds the error, and `run.log` shows it); `-` alone when `resources` is null. | `resources.xids_per_s` |

### Transaction-id holds

The transaction-id hold sampler reads `pg_stat_activity` every `--xact-interval` (10 ms by default)
from the window start to the window end, over a direct Postgres connection, not through the proxy.
Each read lists the client backends of database `dispatch` that are in a transaction (`xact_start`
set), the sampler's own backend excluded: the pid, `xact_start`, whether `backend_xid` is set, the
state and the first 80 characters of the statement. It reads no `pg_locks`. `--xact-interval 0`
turns the sampler off, for a control step against a step with it on; the row then reads `off`.

One transaction is one pid and `xact_start`. It ends at the first read that does not show it. A
transaction counts when a read showed it with a transaction id (`backend_xid` set) and it ended in
the window: one still open at the last read has no known end and is not counted. A transaction
gets its id at its first write and keeps it to its end, so the hold leaves out the reads before the
first write, which `transaction ms` and the idle time without an id include.

A read sees a transaction only while it is open. A hold shorter than the interval is seen with a
chance of about its length over the interval, so the sampler misses many short holds:
`xid holders / committed events` falls as holds shorten, and the percentiles are over the holds
that a read saw.

| Column | Unit | What it shows | Source |
| --- | --- | --- | --- |
| `step` | name | The step name, with the mark `(<n> failed reads)` when the sampler had failed reads (Commit-order lock, above). | `config.step`, `xid_holds.errors` |
| `interval ms (samples/s)` | ms, reads per second | The interval, then the reads per second that the sampler made: the reads minus one, divided by the seconds from the first read to the last. Below 1,000 / interval, slow reads made it skip slots (`pgpoll.go`). `off` when `--xact-interval 0` turned the sampler off. | `xid_holds.interval_ms`, `xid_holds.samples_per_s` |
| `xid holders / committed events` | count | The transactions counted (above), then the committed writes of the window. | `xid_holds.xid_holders`, `xid_holds.committed_events` (`events.committed`) |
| `xid hold ms` | ms, p50 / p99 / max | From the transaction's first read with a transaction id to its last, plus one interval. A hold that one read saw is one interval. | `xid_holds.xid_hold_ms` |
| `transaction ms` | ms, p50 / p99 / max | From `xact_start` to the transaction's last read. | `xid_holds.xact_ms` |
| `idle in transaction with xid ms` | ms, p50 / p99 / max | The transaction's reads in state `idle in transaction` with a transaction id, times the interval: Postgres waited for Dispatch's next statement while the transaction held its id. | `xid_holds.idle_in_xact_with_xid_ms` |
| `idle in transaction without xid ms` | ms, p50 / p99 / max | The same, without a transaction id: before the transaction's first write. | `xid_holds.idle_in_xact_without_xid_ms` |
| `longest xid holders: hold ms, last statement` | ms, text | The five longest holds, longest first, each with the transaction's statement at its last read, whitespace collapsed. `(none)` is an empty statement. | `xid_holds.longest_xid_holders[]`: `xid_hold_ms`, `xact_ms`, `last_query` |

Each value of the four ms columns is one transaction counted. `xid_holds.samples` is the number of
reads and `xid_holds.errors` the failed reads; each statistic also has its p90. A step whose
sampler made no read has `-` in every cell. A `summary.json` written by a `loadgen` without the
sampler has `xid_holds` null, and its row is all `-`.

### Live reconnects

The reconnects of the resuming live sockets (`--live-resume`, The restart scenario, above) whose
dial started in the window. There is one row per step for `all` reconnects, then one per kind that
occurred: `last_id` (`since` the last event id received), `stale` (`since` the event 12,600 rows below
the newest, at the restart) and `no_id` (no resume). A step without `--live-resume` has one row of `-`. "Per
reconnect" columns hold one value for each reconnect, a reconnect that replayed nothing as 0.

| Column | Unit | What it shows | Source |
| --- | --- | --- | --- |
| `step` | name | The step name. | `config.step` |
| `kind` | name | `all`, or the kind of reconnect. | the keys of `live_reconnects.groups` |
| `reconnects (complete)` | count | The reconnects, then those whose `events_start` said `replay_complete: true`. | `.reconnects`, `.complete` |
| `after restart` | count | The reconnects whose dial started after `stack.sh restart-dispatch` began. | `.after_restart` |
| `failed attempts` | count | The attempts before these reconnects whose dial was refused, or whose subscription Dispatch would not start (Dispatch down or starting). | `.failed_attempts` |
| `gap s p50 / max` | s | From the end of the previous socket to the reconnect's `events_start` frame: how long the socket had no feed. | `.gap_ms` |
| `events_start ms p50 / max` | ms | From the reconnect's dial start to its `events_start` frame. | `.start_ms` |
| `replayed frames per reconnect p50 / max` | count | The frames whose event id is at or below the event log's `max(id)` read just before the dial. | `.replay_frames` |
| `replayed KiB per reconnect p50 / max` | KiB | The bytes of those frames' messages. | `.replay_bytes` |
| `replayed KiB total` | KiB | The bytes of every replayed frame. | `.replay_bytes_total` |
| `replay ms p50 / max` | ms | From the dial start to the last replayed frame, over the reconnects that replayed a frame. | `.replay_ms` |
| `refetches` | count | The reconnects whose subscription did not replay in full and that made the refetch. | `.refetches` |
| `refetch requests (failures)` | count | The refetch's GETs, each dashboard route once per refetch, then those with a status outside 2xx or a transport error. | `.refetch_requests`, `.refetch_failures` |
| `refetch KiB` | KiB | The response bodies of the refetch's GETs. | `.refetch_bytes` |
| `refetch ms p50 / p99` | ms | Each refetch GET from arrival to the end of its response body. | `.refetch_ms` |

`live_reconnects` also holds `stale_sockets` and `refetch_routes`, and each group holds
`replay_frames_total`. Every value of each reconnect is in `reconnects.json`.

### Restart

The restart of `--restart-at` (The restart scenario, above). A step without it has one row of `-`.

| Column | Unit | What it shows | Source |
| --- | --- | --- | --- |
| `step` | name | The step name. | `config.step` |
| `restart at s` | s | `--restart-at`: when into the window the restart was due. | `restart.at_s` |
| `restart s (stop to /healthz)` | s | From the start of `stack.sh restart-dispatch` (it stops Dispatch at once) to its end, when the new Dispatch reported `/healthz` `ok` and `nats` or the restart failed. | `restart.duration_s` (`restart.at`, `restart.done`) |
| `pid old → new` | pid | Dispatch's pid before and after. | `restart.old_pid`, `restart.new_pid` |
| `Dispatch CPU-s in 60 s` | CPU-seconds | Dispatch's CPU from the restart's start to 60 s after it: the old process's shutdown, the new one's start and its load, the old pid's ticks up to its exit plus the new pid's. The sampler's cumulative ticks are interpolated linearly at each end. `-` when the samples do not reach 60 s after the restart. | `restart.dispatch_cpu_s_60s` |
| `Dispatch CPU-s per 5 s` | CPU-seconds | The same per 5 s from the restart's start, up to the last 5 s the samples cover. | `restart.dispatch_cpu_s_per_5s` |
| `Postgres CPU-s in 60 s` | CPU-seconds | The stack's Postgres CPU (Resources, above) over the same 60 s. | `restart.postgres_cpu_s_60s` |
| `Postgres CPU-s per 5 s` | CPU-seconds | The same per 5 s. | `restart.postgres_cpu_s_per_5s` |
| `error` | text | Why the restart failed, when it did. | `restart.error` |

### Comment mentions

The comment writes (`comment`, `anchored`, `reply`) of `--mention-frac` (The restart scenario,
above), split by whether they mention sessions. A step without it has one row of `-`. Each cell is
the write latency p50 / p99 of the 2xx writes (from arrival to the end of the response body, as in
Write latency by kind), then (2xx / offered). `-` when there was no such write.

| Column | Unit | What it shows | Source |
| --- | --- | --- | --- |
| `step` | name | The step name. | `config.step` |
| `mention share / sessions per comment` | percent, count | `--mention-frac` and `--mentions`. | `comment_mentions.mention_frac`, `.mentions_per_comment` |
| `window with mentions` | ms, then count | The comment writes scheduled in the window that mention sessions. | `comment_mentions.window.with_mentions`: `write_ms`, `ok_2xx`, `offered` |
| `window without mentions` | ms, then count | Those that mention none. | `comment_mentions.window.without_mentions` |
| `after restart with mentions` | ms, then count | The comment writes sent from the restart's start to 60 s after it that mention sessions. `-` without `--restart-at`. | `comment_mentions.after_restart_60s.with_mentions` |
| `after restart without mentions` | ms, then count | Those that mention none. | `comment_mentions.after_restart_60s.without_mentions` |

### Editors

The browser editors (Editors, above). A step without editors, and a `summary.json` from before
them, has no `editors` (null), and its cells are `-`. Updates, latencies and markers count the
updates scheduled in the window; connects, connect failures and closes count the whole step,
warm-up and grace included.

| Column | Unit | What it shows | Source |
| --- | --- | --- | --- |
| `step` | name | The step name. | `config.step` |
| `editors on documents (with one editor)` | count | The editors, the documents they edit, then how many of those documents have one editor. A note under the table names those documents per step. | `editors.editors`, `editors.docs`, `editors.single_editor_docs` |
| `updates/s target / sent` | updates per second | Editors × `--editor-rate`, then the updates sent in the window divided by the window. | `editors.target_per_s`, `editors.sent_per_s` |
| `updates sent / acknowledged / refused` | count | The updates sent, then those the room answered with SyncStatus 1, then with 0. The rest had no answer by the end of the grace. | `editors.sent`, `editors.acknowledged`, `editors.refused` |
| `updates not sent` | count | The updates scheduled in the window that were not sent, then the count per reason: `disconnected` (the editor was not connected and synced), `no paragraph` (its copy held no paragraph it may edit) or `write failed` (the socket refused the frame). | `editors.not_sent` |
| `relay ms p50 / p95 / p99` | ms | Relay latency over every receipt (Editors, above). | `editors.relay_ms` |
| `durable ms p50 / p99 / max (found / markers)` | ms, then count | Durable latency, send to the row's commit, then the markers found and the markers sent. `-` when the probe could not connect, found `track_commit_timestamp` off or `commit-trigger.sql` missing, or could not read the heads; a note names why. The max is `-` too where no marker was measured. | `editors.durable_ms`, `editors.markers_found`, `editors.markers`, `editors.durable_note` |
| `connects / connect failures` | count | The connections opened, then the connection attempts that failed, with the count per reason: `http <status>` for a refused upgrade, `dial` for any other failure. | `editors.connects`, `editors.connect_failures` |
| `closes by code` | count | The connections the room ended, per WebSocket close code (`1006`: no close frame), most first; `read error` and `unreadable frame` for the other ends. `0` when the room ended none. | `editors.closes` |

`editors` also holds `readonly_connections` (the room admitted the editor read-only, so it
refused its updates), `auth_denied` (the room refused the token frame), and `paired_markers` and
`delivery_over_store_ms` (Delivery beyond the store, Editors, above), which the Hold check table
reads.

### Document rooms

Dispatch's document rooms' database work. Every step after this table was added has `rooms`; a
`summary.json` from before it has none, and its cells are `-`. A note under the table says why a
step has no value for a column.

**Round trips.** The latency proxy reads the Postgres wire protocol of each client connection
(`pgwire.go`), and `loadgen run` reads its counts (`GET /stats` on `ports.proxy_stats`) at the
window's start and at its end; the columns are the differences.

- The parser follows the startup (an SSLRequest or GSSENCRequest first, which the server refuses
  with one byte: the harness DSN is `sslmode=disable`), then the typed frames. It maps every
  prepared statement's name, the unnamed one included, to its SQL from the `Parse` frames.
- A **round trip** is each `Sync`, each simple `Query` and each function call: each is what a
  client waits on, and Postgres answers each with one `ReadyForQuery`. A `Flush` is one too when a
  frame since the last round trip awaits an answer. pgx v5.11 sends no `Flush`: only
  `pgconn.Pipeline.SendFlushRequest` does, and neither pgx nor Dispatch calls it; `flush` in
  `rooms.round_trips` counts them. The startup's `ReadyForQuery` is no round trip.
- A round trip is **room work** when one of its statements (the SQL of a `Parse`, the statement a
  `Bind` names, or a `Query`'s text), matched case-insensitively, names `doc_updates`,
  `doc_checkpoints`, `doc_pending_authors` or `doc_settlements_pending`, or takes, tries or frees
  the document's advisory lock as Dispatch writes it: `pg_advisory_(xact_)lock(hashtext($n))`,
  `pg_try_advisory_lock(hashtext($n))`, `pg_advisory_unlock(hashtext($n))`. A lock on
  `hashtext` of a literal (`'issue-rank:' || $1`) or on two keys is not a room's. The match is on
  the SQL text, so it counts the same on any build.
- The proxy counts every connection through it: Dispatch's, and no other, since `loadgen`'s
  samplers reach Postgres directly. A connection whose stream the parser cannot follow (a frame it
  cannot read, an encrypted stream, or a parser 4,096 chunks behind the relay) is not counted from
  then on; `unparsed_connections` counts them, and a note names the step.
- The two readings are some milliseconds after the window's start and end, `interval_s` apart.
- `-` with a note when Dispatch reaches Postgres directly (`LOADTEST_PG_DIRECT=1`), when
  `stack.json` names no `proxy_stats`, when the proxy serves no `/stats` (one started from an
  older `loadgen`), or under `-allow-foreign`. `proxy_stats` is no endpoint flag: a foreign run
  takes nothing from `stack.json`, so it reads no proxy's counts, and the rule that a foreign run
  gives every endpoint flag does not cover it.

**Connections held by rooms.** In a step with editors only, a sampler reads every 100 ms, from the
window's start to its end, over its own direct connection (`loadgen-room-sampler`), the backends
of database `dispatch` that hold or wait for a single-key advisory lock (`pg_locks`,
`locktype = 'advisory'`, `objsubid = 1`) other than the events commit-order lock
`0x4449535041544348` (`internal/dispatch/events/broker.go`), together with the backends that are
not idle and whose statement names `doc_updates`. `loadgen`'s own backends are left out. A step
without editors runs no such sampler, so its load is the one the other tables measured before the
sampler existed: each read of `pg_locks` costs Postgres CPU (Ungranted locks, above). Its failed
reads, a failed connect counting as one, mark the row `(<n> failed reads)` as the other probes'
failed reads do (Commit-order lock, above); `rooms.connections.errors` counts them, and `run.log`
shows the first three and their total.

**Batches.** `loadgen run` reads Dispatch's `dispatch_rooms` from the profiler's `/debug/vars` at
the window's start and end. A build that serves no `dispatch_rooms` reads `not served by this
build`, with the profiler's answer when it answered an error; the cell shows it on one line, its
white space collapsed and `|` escaped.

**Whole markdown per version.** At the window's start and end, over a direct
connection, `loadgen run` reads `pg_total_relation_size('artifact_versions')` (heap, TOAST and
indexes) and the table's rows. The proxy times each round trip that runs a statement matching
`insert into artifact_versions`: from its `Sync` or `Query` reaching Postgres (after the proxy's
delay) to Postgres's `ReadyForQuery` reaching the proxy, so it is Postgres's time for the insert
and its triggers, plus a loopback hop, without the added round trip. A round trip that only
prepares the insert is not timed.

| Column | Unit | What it shows | Source |
| --- | --- | --- | --- |
| `step` | name | The step name, with the mark `(<n> failed reads)` when the room sampler had failed reads. | `config.step`, `rooms.connections.errors` |
| `round trips room / all` | count | The room-work round trips, then all round trips, in the window. | `rooms.round_trips.room`, `.all` |
| `room round trips per update` | round trips | Room-work round trips divided by the editor updates sent in the window. The numerator includes room work that is not the editors' (a REST edit's write to a room, a settlement, a room's load). `-` without editors. | `rooms.round_trips.room_per_update` |
| `connections held by rooms p50 / p99 / max` | count | The backends counted per sample. | `rooms.connections.held` |
| `shared-pool share` | percent | Over every sample, the counted backends whose pool is not `dispatch-room-appends`, `dispatch-rooms` or `dispatch-compaction`, divided by all counted backends. This tree's Dispatch sets `application_name` to the bare pool name for these pools. The sampler uses the part after the last `/` to also accept the `DATABASE_URL` name prefix from #2402's server change (for example, `<name>/dispatch-rooms`). A build whose room appends use the shared pool reads 100%. | `rooms.connections.shared_pool_share` |
| `append batches / updates / round trips` | count | `dispatch_rooms`' `append_batches`, `appended_updates` and `append_round_trips` in the window. | `rooms.batches` |
| `batch sizes (updates: batches)` | count | `dispatch_rooms`' `batch_sizes` in the window: for each bucket of updates per batch that holds a batch, its batches. | `rooms.batches.batch_sizes` |
| `artifact_versions KiB/s` | KiB per second | The growth of `artifact_versions` divided by the seconds between the two reads. Postgres grows a relation by 8 KiB pages, so the growth is exact to a few pages per relation. | `rooms.versions.bytes_per_s` |
| `versions written` | count | The rows `artifact_versions` gained. | `rooms.versions.written` |
| `version insert ms p50 / p99 (count, total ms)` | ms, then count and ms | The timed version inserts: p50 / p99 over those the proxy's ring of the latest 16,384 still held (`insert_samples_missing` counts the rest), then their count and their time in all, which are exact. | `rooms.versions.insert_ms`, `.insert_count`, `.insert_total_ms` |

### Store wait parts

Only for a build that serves `dispatch_rooms.hold_ms`, Dispatch's store hold:
each part of a browser update's wait for its store, as the window's difference of five
histograms whose buckets end at 1, 2, 5, 10, 20, 50, 100, 200, 500, 1,000, 2,000, 5,000 and
10,000 ms. Each cell is p50 / p95 / p99, each the upper bound of the bucket it falls in
(`> 10,000` past the last), then the count.

| Column | What it counts |
| --- | --- |
| `queued` | Each stored update, from its classification to the start of the room append that stores it: the wait for the room's appender. |
| `locked` | From that start, or its classification if later, to the answer of the append's opening pipeline: a room-appends connection, the document's advisory lock, begin and the gate's read. |
| `committed` | From there to the commit's answer. |
| `released` | Once per releaser wait that ends in a release, for the oldest held commit position it waited for: from the last commit of that position's updates that the room's own append stamped to the end of the wait. The positions let go with it add none, and a wait whose updates a joined writer stored, so carrying no stamp, adds none. The hold's own lag. |
| `held` | Once per held commit position let go, from the offer of its first message to its release: the whole wait that position saw. The messages offered at one position share one wait, so a position counts once, however many messages and sockets it held. |

### Hold check

The store hold's delivery judgments, for each step with editors.
Five floors keep a judgment from passing without making a measured failure UNKNOWN: a step whose
editors sent under 90% of their target rate (every judgment), judgment 2 under 1,000 paired
markers, judgment 3 with no store wait measured, judgments 2 and 3 with a marker the probe never
found whose delivery cannot be told (Marker deliveries, Editors, above), or that a summary written
before deliveries were recorded gives no delivery, and judgments 2 and 3 on a summary.json written
before stats held a p95 (`p95 not recorded`, `delivery p95 not recorded`; the tables show such a
p95 as `-`, never 0). Under a floor, a judgment that would pass is `UNKNOWN`, naming the floor,
and one that fails on what was measured is `FAIL`; a step short of the rate ends its `FAIL` cells
with the share sent. A marker the probe never found that an editor received fails judgments 2 and
3, naming the count delivered and never stored. A marker
neither found nor delivered measures no delivery beyond the store and floors nothing; the cell
counts it after the verdict, as `PASS (27 / 53 (1,389)), 1 marker neither stored nor delivered`.
A judgment with nothing measured is `UNKNOWN`. Which step each judgment binds at is the
measurement's (10x for 1 and 2, 5x for 3), not the table's.

| Column | Judgment | Source |
| --- | --- | --- |
| `editors sent of target` | - | `editors.sent_per_s` / `editors.target_per_s` |
| `1: hold's own part p95 ≤ 50, p99 ≤ 200 ms` | The `released` part's p95 at most 50 ms and its p99 at most 200 ms, each by its bucket's upper bound. `UNKNOWN` on a build that serves no parts, or with no held message. | `rooms.batches.hold_ms.released` |
| `2: delivery − own store wait p95 ≤ 50, p99 ≤ 200 ms` | Delivery beyond the store (Editors, above): p95 at most 50 ms and p99 at most 200 ms; the cell ends with the paired markers. Under 1,000 paired markers, or with a marker the probe never found whose delivery cannot be told, a pass is `UNKNOWN`, naming the floor, and a failure is `FAIL`; with no paired marker it is `UNKNOWN`. A marker never found that an editor received is `FAIL`. Markers neither found nor delivered are counted after the verdict. `editors.marker_pairs` keeps each paired marker's store wait and deliveries. | `editors.delivery_over_store_ms`, `editors.paired_markers`, `editors.markers_found`, `editors.markers`, `editors.markers_delivered_not_found`, `editors.markers_delivery_unknown_not_found`, `editors.markers_neither_stored_nor_delivered` |
| `3: delivery p95 ≤ 500 ms, p99 ≤ 2 s, longest store wait < 10 s` | Relay p95 at most 500 ms and p99 at most 2 s, and the longest durable latency under 10 s. With no relay latency measured, a longest store wait at or over 10 s is `FAIL` and anything else `UNKNOWN`. When the probe found no marker, failing relay limits are `FAIL` and passing ones `UNKNOWN`. When it found some but not all, the markers it did not find are read as in judgment 2: one an editor received is `FAIL`, one whose delivery cannot be told floors a pass to `UNKNOWN`, and one neither found nor delivered is counted after the verdict. | `editors.relay_ms`, `editors.durable_ms.max`, `editors.markers_found`, `editors.markers`, and the three counts of judgment 2 |

### Requests by route

There is one row per route and one column per step.

| Column | Unit | What it shows | Source |
| --- | --- | --- | --- |
| `route` | name | The route name, `<caller> <method> <path template>`; under `-source replay`, `<method> <pattern> [<kind>]`. | the keys of `requests.routes` |
| `<step name>` | ms, then count | Request latency p50 / p99 of the route in that step, then (failures / count). A failure is a status outside 2xx, a transport error, or an issue-list form's body that ended before its last byte (`early_ends`, Route mix, above), an answer the action expected (`tolerated`) apart. The count is the sent requests of the route. When some failures carried a refusal code, the codes and their counts follow, as `(10/100; OVERLOADED 8, REQUEST_TIMEOUT 2)`. `-` when the step sent no request on the route. | `requests.routes.<route>.latency_ms`, `.failures`, `.count`, `.refusals` |

### Recovery

The recovery after the `--schedule`'s last drop (Load schedule and recovery, above).

| Column | Unit | What it shows | Source |
| --- | --- | --- | --- |
| `step` | name | The step name, with the mark `(commit rows not read)` when the step has a recovery and the run's commit rows could not be read (Events, delivery and requests, above). | `config.step`, `events.commits_error` |
| `schedule` | text | The schedule, each duration in seconds. `-` without one. | `recovery.schedule`, `config.schedule` |
| `drop s into the window (factor before -> after)` | s, then factors | The start of the last segment with a lower factor than the preceding segment, in seconds after the window start. Then the factors on either side of the drop. `-` without a drop. | `recovery.drop_s`, `.factor_before`, `.factor_after` |
| `reference p99 ms (source)` | ms, then text | The reference request p99 from `-recovery-ref-p99` or from the last three recovery windows (`last 3 windows`). `-` before the source when those windows hold no request. | `recovery.ref_p99_ms`, `.ref_source` |
| `recovery s` | s | The time from the drop to the start of the first window from which every window is recovered. `not recovered` when the last window is not. `-` when there were no whole recovery windows or the commit rows were not read. | `recovery.recovery_seconds` |

### Recovery windows

There is one row per whole 10 s window from the drop to the end of that segment. A step without
any recovery windows has one row of `-` after the step name.

| Column | Unit | What it shows | Source |
| --- | --- | --- | --- |
| `step` | name | The step name, with the mark `(commit rows not read)` when the step has a recovery and the run's commit rows could not be read. | `config.step`, `events.commits_error` |
| `s after the drop` | s | The start and end of the window, in seconds after the drop. The window ends at or before the end of the segment that starts at the drop. | `recovery.windows[].start_s`, `recovery.window_s` |
| `req success` | percent | The share of the requests that started in the window that got a 2xx status. `-` with no request. | `.requests_2xx` ÷ `.requests` |
| `events committed / offered` | count | The writes scheduled in the window that committed, then those offered. Committed is `-` when the commit rows were not read. | `.committed`, `.offered` |
| `req p99 ms` | ms | The p99 latency of the requests that started in the window, failures included. `-` with no request. | `.req_ms.p99` |
| `recovered` | yes or no | Whether the window met every criterion. `-` when the commit rows were not read. | `.recovered` |

### Replay

One row per step that replayed (`-source replay`); the table is absent otherwise.

| Column | Unit | What it shows | Source |
| --- | --- | --- | --- |
| `F`, `rho`, `U` | factor, count, share | The rate factor, the read actions per write, the upload share. | `replay.inputs.rate_factor`, `.reads_per_write`, `.upload_share` |
| `window s` | s | The window between the two `/proc` reads. | `replay.window_s` |
| `Dispatch CPU s` | CPU-seconds | Dispatch's CPU over the window. | `replay.dispatch_cpu_s` |
| `cores at full rate` | cores | CPU-seconds / window / F. | `replay.cores_full_rate` |
| `idle-corrected` | cores | The same with the idle cores before the window taken off. | `replay.cores_full_rate_idle_corrected` |
| `saturated` | yes (reasons) or no | The saturation rule (The replay, above). | `replay.saturated`, `.saturated_reasons` |
| `writes sent / planned`, `failures` | count | Over every write kind. | `replay.writes` |
| `substitutes quote / edit` | count | Substituted anchor quotes and version contents. | `replay.substitutes` |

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
Against another stack it needs an explicit `-tokens` (The guard, below).

## The roster front

The agents load uses a roster of 22,890 sessions.
Registering that many sessions would create as many JetStream consumers and measure the listener.
Instead, the roster front pads the listener's answer with synthetic sessions whose heartbeats move their positions in the list:

```bash
packages/envoy/loadtest/stack.sh loadgen roster-front -listen 127.0.0.1:<port> \
  -upstream http://127.0.0.1:<the stack's listener port> [-pad 22890]
```

- `GET /v1/sessions` goes to the listener with the request's query and headers.
  The front preserves its rows and adds synthetic sessions until the answer holds `-pad` rows.
  A listener with that many rows or more gets none.
  Synthetic session ids match `loadgen seed-lists`: `ses-list-00000` onward.
  Each row copies `testdata/rosterfront/sessions.json` in turn, with its directory, title, topics and tmux window renamed for its id.

- Each synthetic session heartbeats once in every 90 s cycle (`contracts.SessionHeartbeat`), at a phase of its own spread over the cycle.
  Its `last_seen` is the latest heartbeat less its fixture row's lag behind the newest row; `updated_at` moves by the same amount.
  Unresponsive fixture rows stay unresponsive.
  Answers 90 s apart move every synthetic session once; answers 5 s apart move about one in 18.
  Each answer copies the pre-encoded rows and replaces their timestamps.

- An answer of the listener other than 200 (a refill's 503 with its `Retry-After`, a refused
  bearer) passes through as it came; a listener that does not answer is a 502.

- Every other request passes through unchanged, as it streams.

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

`loadgen accesslog` reads Dispatch's own access lines (`dispatch: request`,
`internal/dispatch/accesslog`), one JSON object each in a step's `dispatch.log` and in production's
`jsonPayload`, or the text form that an older build wrote and that production's log keeps as
`textPayload`, and reports each route:

```bash
packages/envoy/loadtest/stack.sh loadgen accesslog -log <dispatch.log> [-from <RFC 3339>] [-to <RFC 3339>] \
  [-mix <route-mix file>] [-summary <summary.json>] [-samples <samples.json>] [-issue-list] \
  [-expect-head] [-v2-forms [-visibility <readings.jsonl>] [-group-warmup <duration>]] [-judge]
packages/envoy/loadtest/stack.sh loadgen accesslog -v1-forms -log <dispatch.log> -from <RFC 3339> -to <RFC 3339> \
  -mix <route-mix file> -summary <summary.json> -counts <counts.tsv> [-samples <samples.json>]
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
  `requests.routes.<route name>.count`, summed over every mix line the route serves.
  It leaves out the scheduled requests dropped at the in-flight cap.
  It prints `-` without a summary, without a mix, or when any mix line of the route lacks a count; an explicit 0 is known.
  `completed` is the route's lines.
  `p50 ms`, `p95 ms` and `p99 ms` use nearest rank over each line's judged time: `first_byte_ms` for a stream that sent bytes before reading its last row, otherwise `elapsed_ms`.
  Whole-read forms use `elapsed_ms` even when the line carries `first_byte_ms`.
  `≥ 1 s` counts judged times of at least 1,000 ms.
  `5xx` includes status 500 or higher and `aborted=true`, an answer cut before its last byte whatever its status.
  `4xx` counts refusals other than 499; `499` counts clients that left.
- `-judge` adds each route's verdict on the read limits: p95 at most 300 ms, p99 at most 1,000 ms, at most one 5xx in 1,000 requests and at least 95% of offered requests completed.
  A route with no completed request fails.
  A 4xx other than 499 also fails: a refusal, including an overload's 429, does not measure the read.
  For the route report, `-summary` requires `-mix` and a count in the summary for every line of that mix.
  Without `-summary` it judges all but the share completed.
  The route report refuses a window with no request line, and a refusal gives no route a verdict.
  The separate issue-list report below keeps its existing rules; it still reads a missing offered count as 0.
  It exits 1 with the number of failed routes, or prints `PASS: every one of N routes meets the read limits`.
- A request line it cannot read (a field every line carries missing, a number that does not
  read, an `aborted` that is not a boolean, as `server-latency` reads it) refuses the log, naming
  the line; other lines of the log are passed over.
- With a `-mix` that names a form of the issue list (a line with an encoding,
  `routes-INFRA-7548.txt`), or with `-issue-list`, as over production's log, which no form names,
  it gives the issue list's report of [INFRA-7548](dispatch://INFRA-7548)
  (`accesslog_issuelist.go`) in place of the routes' rows. A line whose User-Agent is
  `loadgen-issue-list/<form>`, alone or as the tag of a numbered request's, for a form of the mix is that form's, and its filters and its list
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
  The list of one priority, `advances=<id>` alone or with `open`, is judged to its last byte though it streams,
  in its own row and in each other row its lines are in.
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

- With `-v1-forms`, for a `-mix` whose every line names `whole` (`routes-INFRA-7548-v1-tenfold.txt`, c-v1-tenfold),
  the report is of the reads of `GET /api/v1/issues` that started in the window, each to its end, past `-to` too,
  and a read that started before `-from` is in no row.
  `-counts` is each form's count by SQL, a form, a tab and the count a line.
  A line is judged to its `first_byte_ms` where it carries one, and else to its `elapsed_ms`.
  A line carries one where the server read a row after that byte, so where a whole list took more than one block;
  that judgement rests on c-stream's pass at the same head.
  A line of status 499 counts as an early end, since no client of the run closes a request.
  It gives the route over the window and over its last 5 minutes;
  each form's count by SQL, offered and completed reads, server time, `db_ms`, time to the last byte where it streamed, largest body, 5xx and early ends, whole reads and longest gap between two reads;
  `db_wait_ms` of the route's other reads in the last 5 minutes, of those before them, and of the slow readers' own;
  the most streamed lists under way, and holding a connection, at one time, and the longest hold, for the route's other reads, the readers' own and both;
  and one `PASS:` or `FAIL:` line for each rule:
  1. the route over the window has p95 at most 300 ms, p99 at most 1 s and at most 1 answer in 1,000 that is a 5xx or ends early;
  2. the route over the window's last 5 minutes has the same;
  3. no read of a whole list of more than 5,000 issues answers 5xx or ends early;
  4. each form of fewer than 100 reads has a median of at most 300 ms, and each of its reads ends whole with its first byte within 1 s;
  5. each form of 100 reads or more is within the route's limits, and none of its reads was cut short where the server's line calls it whole;
  6. each body that closed holds each key once and as many issues as SQL counts;
  7. each read of the slow readers ends whole with its first byte within 1 s;
  8. the load ran as asked: the route at 4.98 requests a second or more, the lists of one priority at 1 in all,
     and each form at least once every 10 s, a whole list of more than 5,000 issues once a minute, the list of all issues once every 2 minutes in each order.

  The slow readers' reads are in rule 7 alone and in no figure of the route.
  A `NOTE:` line names each form of fewer than 100 reads whose p95 is over 300 ms, whose cause the run's record gives,
  and each form that fails rule 5 on its p95 or p99 where the route meets both,
  which c-v1-tenfold passes only on the architect's answer that the form is left; the command fails on it all the same.
  It exits 1 naming `N of 8 rules of the /api/v1 issue list fail`.
  `TestTheV1FormsJudgeHoldsEachRuleApart` spoils one thing at a time and holds the report to the rules that then fail.

`testdata/accesslog/production.txt` holds one production line of each shape (200, 304, 499, the
agents list's 503 with `roster_wait_ms`, a session's write with `credential=`, a search with
`search_key`, an aborted download), read with `gcloud logging read '<filter>'
--project=<project> --bucket=<the requests log bucket> --view=<its view>
--location=global --format='value(textPayload)' --freshness=4d --limit=2`, the filter
`resource.labels.container_name="envoy-dispatch" AND textPayload:"msg=\"dispatch: request\""`
and a condition for each shape (`textPayload:"status=499"`, `textPayload:"credential="`, ...),
on 2026-12-03. These lines are slog text. A JSON line is in `jsonPayload`: select it with
`jsonPayload.message="dispatch: request"` and `jsonPayload.status=499`, and read it with
`--format=json | jq -c '.[].jsonPayload'`. Each host, caller, address, peer and credential is a placeholder
(`<name>.<tailnet>.ts.net`, `person@example.com`, `192.0.2.1`), and each issue key and id one of
the stack's. `TestTheAccessLogReaderReadsEveryShapeOfLine` reads every file of that directory.

`testdata/accesslog/issue-list-production.txt` holds production's lines of the issue list, read
the same way on 2026-12-03: six of `GET /api/v1/issues`, at least one in each size class, and one
of `GET /api/v2/issues`. `issue-list-new-shapes-json.txt` holds a line of each shape the request
line gained for the issue list (a stream with `first_byte_ms`, an early end of each cause, a stream
its client closed, a line with `query_keys`), as `TestTheRequestLineShapesForTheJudge` prints them,
and `issue-list-new-shapes.txt` the same lines in the text form of an older build:

```bash
cd packages/envoy && go test -tags testhooks -count=1 -v -run '^TestTheRequestLineShapesForTheJudge$' ./internal/dispatch/accesslog/ | grep '"message":"dispatch: request"' > loadtest/testdata/accesslog/issue-list-new-shapes-json.txt
```

`issue-list-advances-forms.txt` holds the lines of `advances=<id>`, `advances=any`,
`advances=none` and two ids, which `TestTheRequestLineNamesTheAdvancesFormAndNoID`
(`internal/dispatch/api/tests/issues`) writes where `ISSUE_LIST_CAPTURE_DIR` names that directory.

## The lists run in a Job

Run the lists load on the build cluster, not in an issue pod.
`job/lists-job.yaml` runs `job/lists-run.sh`, which:

1. Clones the harness at `LISTS_HARNESS_COMMIT` and fetches `LOADTEST_DISPATCH_COMMIT` for the server and corpus seed.

2. Sets up PostgreSQL 18, starts the stack and seeds `--corpus dispatch-seed`.
   Dispatch's `GOMAXPROCS` equals the container's CPU limit.
   `LISTS_CORPUS_DUMP_OUT=1` saves the corpus at `$LISTS_BUCKET/$LISTS_RUN/corpus-dump`; `LISTS_CORPUS_DUMP_IN` restores a saved dump instead.
   Set only one of them.
   The runner supplies its dump path to the corpus seed alone, not to later step preparation, and ignores inherited `LOADTEST_CORPUS_DUMP_IN` and `LOADTEST_CORPUS_DUMP_OUT`.
   `LISTS_CORPUS_BOOT_SECONDS` sets each long start's health wait, from 1 to 86,400 s, default 10,800 s.

3. Starts the roster front, checks its 22,890-session answer and points Dispatch's `ENVOY_URL` at it.

4. Runs `run-step.sh lists --probe` with `routes-INFRA-7293.txt`: 297.4 requests/s, 20.6 writes/s, 1,000 registered sessions, a 5-minute warm-up and a 30-minute window.
   The normal quiet-box gate stays in force unless the run sets `LOADTEST_MAX_BUSY_BEFORE` or `LOADTEST_QUIET_WAIT` (Environment, above).

5. Reads the stored roster from `route_roster` to check its size and that its answer was sent since the window began, then judges the window's access log with the step's `summary.json`.
   Wire bytes do not prove roster size because the client accepts gzip.

Read `$LISTS_BUCKET/$LISTS_RUN/report.md` for the per-route verdict, latency percentiles, offered and completed counts, refusals, lock waits and WAL fsyncs.
The Job also prints this report to its log.
A Dispatch that takes no `after` on `GET /api/v2/agents` refuses the mix's middle and terminal reads with 400; those refusals fail the route and are not latency measurements.

The runner uploads `run.txt`, setup and seed logs, `seed.meta.json`, `TABLES.md`, `summary.json`, `meta.json`, `run.log`, `dispatch.log.gz` and `report.md` as they become available.
Disk and database samples are in `disk.txt`, `pg_test_fsync.txt`, `notify-lock.tsv` and `wal-io.tsv`.
It exits 0 when every route passes, 3 when a route fails, and 4 for a harness or collection failure.
The manifest ends the Job on 3 or 4 rather than retrying.
A step set aside exits 4; its report judges the access log for the record, not as a valid load result.
On a harness failure, the runner stops the stack and uploads the logs collected so far as `logs.tgz`, including the step's logs.
It separately uploads any completed corpus dump that this runner made and has not already copied.

Before archiving logs, the runner stops the stack so the archives include the listener's final buffered output.
`stack-logs.tgz` holds `root/logs` and `root/pg/log`; `pg-log.tgz` holds the PostgreSQL log.
`collection.txt` records the route verdict's exit status, stop time, script and archive SHA-256 digests, and archive members.
A collection failure exits 4 even when the routes passed.

From `packages/envoy`, run `bash loadtest/job/lists-run.test.sh` to test the quiet-box gate, verdict handling and stopped-log collection without a cluster.
`--parts` lists the cases; a case name runs it alone.

The manifest requests 12 CPUs, 32 GiB memory and 10 GiB ephemeral storage, with equal limits and `theorem.dev/cpu-qos: "guaranteed"`.
It uses an on-demand node without gVisor, a 150 GiB scratch claim and a 4 GiB memory-backed `/dev/shm` for PostgreSQL's parallel work.
The Job and pod deadlines are 24 hours.
These sizes are estimates; allow room for the database template and its clone, source trees, Go caches, corpus dumps and logs.

Fill all ten placeholders before submitting.
The harness commit can differ from the Dispatch commit, so use the same harness to compare a server base and head.
Supply the deployment's image by digest and its output bucket:

```bash
cd packages/envoy/loadtest/job
head=<the pushed head, 40 hex> dispatch=<the head's merge base with main, 40 hex> run=base-1
image=<the worker image the issue pod runs, by digest> bucket=gs://<build bucket>/out/infra-7293
dump_in= dump_out=
boot=10800
id=${OMP_SESSION_ID:-${DISPATCH_SESSION_ID:-$PI_SESSION_ID}} title='INFRA-7293 c-limits'
t=$(<lists-job.yaml)
t=${t//'${OMP_SESSION_ID}'/"$id"}; t=${t//'${OMP_SESSION_TITLE}'/"${title//"'"/"''"}"}
t=${t//'${LISTS_HARNESS_COMMIT}'/"$head"}; t=${t//'${LISTS_DISPATCH_COMMIT}'/"$dispatch"}; t=${t//'${LISTS_RUN}'/"$run"}
t=${t//'${LISTS_IMAGE}'/"$image"}; t=${t//'${LISTS_BUCKET}'/"$bucket"}
t=${t//'${LISTS_CORPUS_DUMP_IN}'/"$dump_in"}; t=${t//'${LISTS_CORPUS_DUMP_OUT}'/"$dump_out"}
t=${t//'${LISTS_CORPUS_BOOT_SECONDS}'/"$boot"}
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
  Before the load, on a clone of
  the template that Dispatch serves, it sends one request of each form of `routes-INFRA-7548.txt`,
  one at a time, as `loadgen issue-list-forms -mix <file> [-issue-list-corpus <path>]` prints it:
  one JSON line a form, with its rate, its path rendered over the seeded corpus by the load client's
  own code (the corpus's values, the `changed_after` line's seed cursor), its identity
  (`person:<login>` for a line of one person), its encoding, its trees header and whether it is a
  form of the priority page; the step's `--requests` is the sum of those rates, which the mix's
  header must name. It reads the statements each form sent from the stack Postgres's own log (for
  that phase alone `log_min_duration_statement = 0` and `log_parameter_max_length = -1`, with a `jsonlog` destination), the bytes the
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
  of the access log's request lines between the two snapshots,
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
  It writes `explain-v2.md` and `explain-v2.json`:
  for each form and page its path, status, bytes and server time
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
  the file of each statement's whole JSON plan (`plan_file`), in `explain.tgz`;
  and each read of the gate's forms, its server time by reader beside the gate's bound,
  300 ms of server time at rest.
  After the pass's requests, with the statement log off, each page of a gate form is read again on the same server
  as its reader: one warm-up read, reported and not judged, then three reads one at a time,
  each with the User-Agent `loadgen-issue-list/<form>~<n>` (`0` the warm-up),
  and the gate judges the median of the three reads' server times;
  a median over 235 ms is named apart, since under the ten-times load a read's p95 ran 1.22 to 1.28 times its median at rest.
  A node's time holds the time of every node below it,
  and PostgreSQL runs a CTE's plan where its `CTE Scan` first reads it,
  so a CTE's time is also inside the time of the term that scans it:
  each share is of the whole execution, and the shares do not add up to 100.
  No step: it passes once both files are in the bucket, every statement ran under `EXPLAIN`,
  and every read of the gate's forms answered 200 on each of its three reads with their median within the bound,
  each form's first page read;
  such a read over the bound or not answered 200 fails the run (exit 3).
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
- `v1-tenfold`, c-v1-tenfold, the `/api/v1` list at ten times the data, in three parts.
  `ISSUE_LIST_V1_PART=1`, `2` or `3` runs one part alone, so that three Jobs can run beside each other; without it one Job runs the three in turn.
  Part 1 is the load, at the base or at the head (`ISSUE_LIST_SIDE`, as for `load`):
  `v2-tenfold`'s seed, whose template `loadgen seed-finish` vacuums and analyzes, so every clone has its statistics,
  Dispatch's shared pool set to 51 connections (`DISPATCH_POOL_SIZE_SHARED`),
  and `load`'s step with `routes-INFRA-7548-v1-tenfold.txt` (The INFRA-7548 mix, above), its sessions, writes, warm-up and 30-minute window.
  After the step, psql runs `routes-INFRA-7548-v1-tenfold.counts.sql` on the seeded template and on the step's database,
  with the listener's roster as `v2-tenfold` reads it.
  The run fails (exit 4) where the two differ, since the step's writes change no list's count,
  or where a `check:` row is not 0.
  Then `loadgen accesslog -v1-forms` judges the window (The access-log report, above) into `report.md`.
  Its negative control is `ISSUE_LIST_SIDE=base`, which runs part 1 alone:
  at a build whose lists of all issues and of the largest project end as 500, rules 3 and 4 fail and name them.
  That build's own statements can take the processors that the generator needs.
  So this side's step is judged even where it was set aside, and `report.md` says so before its rows; where every rule then holds, the run fails (exit 4).
  Part 2 runs `TestEachV1ListEndsWholeWithNoStatistics` (`cmd/dispatch`) over a server built at the head and writes `no-statistics.md`.
  Part 3 runs `TestNoV1ListTakesMoreDatabaseTimeThanTheBase` over servers built at the head and at `ISSUE_LIST_BASE_COMMIT` and writes `pairs.md`.
  Each of its servers reaches PostgreSQL through a latency proxy of its own (`loadgen proxy -rtt 1ms`), and `pairs.md` gives the round trips of each list beside its times.
  Both use the Job's own PostgreSQL 18, as `check-stream` starts it, and seed their own corpora.
  A part that fails does not keep the later ones from running, and the last line names each that failed.
  `ISSUE_LIST_PROFILE=tenth`, given to `render`, seeds part 1 at a tenth of production's size, to try the harness: the `check:` rows of the values `Tenfold` holds are then not judged.
  The rule of the load fails at that size: the mix sends each list as often as its full size asks, and the judge wants a list of up to 5,000 issues every 10 s.
- `check-stream`, c-stream: the `internal/dispatch/api/tests/issues` test binary built at `ISSUE_LIST_COMMIT`,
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
  `setIssueStreamBlockSize`; beside them, the tree's default (up to `defaultIssueStreamBlockCap` keys
  in the first fetch; a list of more has a first block of `defaultIssueStreamBlockSize` rows and up to
  `defaultIssueStreamBlockCap` in each next one) is read from the
  head's own runs. Its report names the fixed block the plan's rule takes, the smallest whose
  `db_ms` is within 5% of the largest block's.

- `v1-same`, c-v1-same: both source revisions are exported into isolated evidence build trees.
  `job/v1-evidence-build.sh` injects identical clock-input wiring in `routes.mountOn`,
  immediately before it calls `mount`, after `api.NewDeps` has built the listener client.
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
  its only proof input is `DISPATCH_BASE_SERVER`, naming an ordinary base build with `-tags testhooks`.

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
  `ISSUE_LIST_CAPTURE_DIR` has `TestTheV2IssueFiltersAnswerOnABuiltServer` record its `changed_after` pages for the client's `testdata/changedafter` fixtures.

- Reproduce the v1 byte comparison on the build route, from the repository root, with `base` and `head` at the source SHAs
  and `DISPATCH_TEST_DATABASE_URL` at an isolated test database.
  `base` must be `legion-envoy-v51.5.9` or later, because an earlier release reads tables that `head`'s migrations drop:

  ```sh
  b=$(mktemp -d) && h=$(mktemp -d) && e=$(mktemp -d)
  git archive "$base" packages/envoy | tar -x -C "$b"
  git archive "$head" packages/envoy | tar -x -C "$h"
  now=$(sed -nE 's/^const v1CompareNow = "([^"]+)"$/\1/p' packages/envoy/cmd/dispatch/issue_list_v1_compare_test.go)
  bash packages/envoy/loadtest/job/v1-evidence-build.sh "$b" "$base" "$now" "$e/base" "$b/envoy-dispatch"
  bash packages/envoy/loadtest/job/v1-evidence-build.sh "$h" "$head" "$now" "$e/head" "$h/envoy-dispatch" "$h/envoy-dispatch-plus-1ns"
  export DISPATCH_HEAD_SERVER="$h/envoy-dispatch" DISPATCH_BASE_SERVER="$b/envoy-dispatch"
  export DISPATCH_LATER_SERVER="$h/envoy-dispatch-plus-1ns"
  GOWORK=off go -C packages/envoy test -tags testhooks -count=1 -v -run '^TestTheV1RawByteComparisonRejectsAOneNanosecondClockChange$' ./cmd/dispatch/ &&
    ISSUE_LIST_V1_CORPUS=production ISSUE_LIST_V1_SCALE=1 GOWORK=off go -C packages/envoy test -tags testhooks -count=1 -v -timeout 3h20m \
      -run '^(TestEveryChangedV1IssueListFormAnswersTheBaseBytes|TestTheV1CompareMatrixCoversEveryIssueListQueryKey)$' ./cmd/dispatch/
  ```

- `lint-counts`, c-quality's counts: golangci-lint at the quality adapter's pin, with the base's
  `.golangci.yml`, over `./internal/dispatch/...` and `./cmd/dispatch/...` at the base and at the
  head, each count by linter, and each head finding that the base has fewer of; with
  `ISSUE_LIST_QUALITY_REPORT=1`, `tools/quality`'s report of the two commits too.
- `scale-tests`, the issue list's scale tests: the test binaries of
  `internal/dispatch/api/tests/issues`, `internal/dispatch/store/storetest/issuelistseed` and `loadtest`, built at
  `ISSUE_LIST_COMMIT`, each run once against the Job's own PostgreSQL 18, as `check-stream`'s, with
  `DISPATCH_ISSUE_LIST_SCALE_TESTS=1`: the tests that `internal/dispatch/api/tests/issues` names under its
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
control; a rule of `v1-tenfold`'s load; a form over the read limits, a form whose pager reached no last page, a visibility of
`issues` that did not recover before the window or a page whose `total` is not its form's count by
SQL, which `v2-tenfold`'s controls must give; a read of the query-plan gate's forms
over its bound in `v2-explain`; a test that failed; a new lint finding)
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
and `heap-only`, `v2-explain`, `v2-tenfold` and `v1-tenfold` run in the same shape, as c-heap-only asks and as R7 and R8 measure,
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
`ISSUE_LIST_V1_PART` is `v1-tenfold`'s alone, `1`, `2`, `3` or empty, and `1` at `ISSUE_LIST_SIDE=base`: the render and the Job refuse any other.
`load` runs on the on-demand class with 32 GiB, a 4-hour deadline and a CPU request and limit of 16,
so Dispatch's `GOMAXPROCS` (`ISSUE_LIST_CPUS`) is the same in every `load` run of a base and a head;
`heap-only` likewise with a 2-hour deadline, which holds two runs of at most about 51 minutes with the kinds phase, its quiet gate's 10 minutes at most and each kind's row counts' minute at most to settle among them (`render_mode`'s row),
`v2-explain` likewise with a 4.5-hour deadline, which holds two runs of a base side, about 90 minutes each, whose EXPLAINs run to their statement timeout, where a head's run took 33 to 41 minutes (`render_mode`'s row),
`v2-tenfold` likewise with a 7-hour-20-minute deadline, which holds two runs of about 3 h 35 min: `v2-explain-1`'s measured seed, the step's 105 minutes of load, the judge and the totals, each with the page past its end (`render_mode`'s row).
`v1-tenfold` likewise with `v2-tenfold`'s deadline, which holds two runs of its three parts in turn: about 63, 11 and 30 minutes, each measured in a Job of its own.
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
ISSUE_LIST_SIDE=head ISSUE_LIST_V1_PART=1 ISSUE_LIST_RUN=v1-tenfold-load-1 bash issue-list-run.sh render v1-tenfold >"$TMPDIR/infra-7548-v1-tenfold-load-1.yaml"
ISSUE_LIST_SIDE=head ISSUE_LIST_V1_PART=2 ISSUE_LIST_RUN=v1-tenfold-statistics-1 bash issue-list-run.sh render v1-tenfold >"$TMPDIR/infra-7548-v1-tenfold-statistics-1.yaml"
ISSUE_LIST_SIDE=head ISSUE_LIST_V1_PART=3 ISSUE_LIST_RUN=v1-tenfold-pairs-1 bash issue-list-run.sh render v1-tenfold >"$TMPDIR/infra-7548-v1-tenfold-pairs-1.yaml"
ISSUE_LIST_SIDE=base ISSUE_LIST_V1_PART=1 ISSUE_LIST_RUN=v1-tenfold-base-1 bash issue-list-run.sh render v1-tenfold >"$TMPDIR/infra-7548-v1-tenfold-base-1.yaml"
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

## The continuation cost run in a Job

The continuation cost run is a Kubernetes Job, never a run in an
issue pod: `job/continuation-job.yaml` clones the public repository at `CONTINUATION_COMMIT`, the
branch's pushed head, and runs that tree's `job/continuation-run.sh` in one mode:

- `cost`, on the seed: `stack.sh setup` with `LOADTEST_DISPATCH_COMMIT` at the head, the
  image's PostgreSQL 18 and `LOADTEST_PG_LOCALE=en_US.UTF-8` with the libc provider,
  `start`, PostgreSQL's data directory on the data volume `/pgdata` (`pg_disk`); the data
  directory's device, its storage class, the node's block devices, the machine's CPU and
  `pg_test_fsync` on that device (`disk.txt`, `pg_test_fsync.txt`, `disk_reading`), a device other than the data volume's ending the run with 4
  (`disk_on_data_volume`); and `seed --corpus issue-list-scale` at
  `CONTINUATION_ISSUES=178440` (The issue list's corpus at a count of issues, above); then
  a second index with the definition of `issues_rank_list_order` built on the seeded template
  concurrently after a checkpoint, without dropping the serving index; its size and the build's
  milliseconds and WAL bytes in `rank-index-build.tsv`, then the second index removed;
  `person-2` made a restricted member on `P01`'s access list alone in that template
  (`limited_caller`), so the filtered groups have a caller who may read fewer issues than it may
  not (`limited-caller.log`); then
  `TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServer` of `cmd/dispatch`, with its parts 2 and 3, against the
  Job's own PostgreSQL 18, its captured fixtures in `continuation-fixtures.tgz` (the test runs
  here where the issue pod cannot compile it); then `stack.sh reset` and
  `loadgen continuation-cost`, below; then the run's updates of `issues` and how many of them were
  heap-only, the growth of `pg_stat_user_tables`' counters from right before `continuation-cost` to
  its end, each reading taken once two readings 11 s apart agree, in `issues-updates.tsv`; and
  the stack's PostgreSQL log, whose checkpoints the judge names, in `pg-log.tar.gz`.
- `negative-control`: the same without the built-server test, after `git apply` of
  `job/continuation-negative-control.patch` onto the cloned head before anything is built, so
  `loadgen` and `envoy-dispatch` (built from the patched checkout) both carry it. The patch changes
  `continuation.KeyRowsStatement` alone: a later page reads its key rows from chunk 0 to the chunk
  of its own last place and answers its own chunks from them. A patch that `git apply --check`
  refuses ends the mode with 4 before any build; the run writes the head it cloned and the clone's
  `git diff` after the apply (`negative-control.txt`, `negative-control.diff`) to the bucket. Its
  expected end is `fail` (3): the growth verdict of the largest list fails (`summary.json`'s
  `judge.growth`), naming its last page (place 178,250, chunk 713) reading 714 key rows where the
  second page (place 250, chunk 1) reads 2. Any other verdict, a pass or a failure of other groups
  alone, ends the mode with 4, since the control then did not show the growth it is there to show, and
  so does a `summary.json` with `wrong_pages`: the patch leaves every page its own issues.
- `copy`, on the copy of production's data, in namespace
  `dispatch-scratch` of cluster `dispatch`: the same builds and `stack.sh start`, for the stack's
  listener (its own Postgres stays unused), then `envoy-dispatch` started on
  `CONTINUATION_DATABASE_URL`, which the manifest takes from the copy's Secret. Before boot or
  any copy write, in a read-only transaction, the run refuses a session whose role (`current_user`)
  is no superuser by that name alone: the supported cluster copy uses its Postgres pod's `POSTGRES_USER` superuser.
  For a superuser it names each need the server does not meet (`copy_preflight`): PostgreSQL 18, for
  its completed-checkpoint count, and a primary whose sessions can write. A refusal ends the run
  without a verdict; no phase is skipped and no grant is made.
  Dispatch's boot runs the head's migrations there, with the stack's listener as `ENVOY_URL`,
  so `route_status=no_holder` reads its roster; no seed.
  The copy's database credentials reach `psql` through a private libpq service file and environment, not its command line.
  No `psql` or libpq diagnostic of a call that holds those credentials reaches a log, since one
  can quote any field of the URL: a failed call prints its status or cause and the functions that
  called it. Beside that, before `psql` runs and with status 65 and a line of its own, a URL is
  refused whose part between `://` and its first `/` holds a second `@`, or a `?` or `#` before its
  `@`; whose host, address or database holds `@`, whose user holds `:` or `/`, or whose port holds
  anything but digits and commas; or that does not parse, or whose values a libpq service file
  cannot hold.
  These forms are not every way a malformed URL can put a credential into another field, so the
  withheld diagnostics are the guarantee.
  The shared stack's ephemeral listener bearer has a separate launch path; this is no claim that
  every stack command line is secret-free.
  The concurrent build of a second equivalent index leaves the serving `issues_rank_list_order`
  intact (`rank_index_build`, `rank-index-build.tsv`); the caller the copy's instructions name (`CONTINUATION_COPY_CALLER`) gets a personal agent
  token through `POST /api/v1/me/agent-tokens` sent as that person, and so does
  `continuation-limited`, a login the run then makes a restricted member on the access list of the
  copy's largest project alone (`copy_limited_caller`, `limited-caller.log`), the limited caller.
  The same `loadgen continuation-cost` runs on the same database with `-project` that largest
  project and the limited caller's filtered groups. The copy's PostgreSQL log is not on the Job's machine, so `continuation-cost` reads
  the checkpoints with `-checkpoint-poll` (below), and the run's updates of `issues` go to
  `issues-updates.tsv` as `cost`'s do. Only the data's source, the preflight's expectations, the
  limited caller and the checkpoints' source differ from `cost`.
- `bed JOB [NAMESPACE]` is the submitter's, run in its own pod once the Job's pod has a node, with
  `KUBECONFIG` naming the cluster that runs the pod (the worker `job-where` names for a Job of
  `builds`, cluster `dispatch` for the copy's Job in `dispatch-scratch`): it records what the Job
  cannot read from inside its pod, which holds no Kubernetes credential, in `bed.json` and
  `bed.txt` in the run's output prefix: the node and its instance type, machine family, zone and
  compute class; each claim the pod mounts with its volume, its storage class and that class's
  type, and the zonal disk behind it with its own type, size, IOPS and throughput (`gcloud compute
  disks list`), since `build-scratch`'s type is `dynamic`; `kubectl get storageclass`; and
  the copy's check `c-copy` as Dispatch gives its results (`continuation-run.sh`, `bed`), with whether
  a pass of it stands (its `pass_stands.answer`), the check's first branch. A pod with no node yet
  ends it with 2, and a read that fails, or a reading that names no check `c-copy` or gives it no
  `pass_stands.answer`, with 1, each copying nothing.
- `render MODE` is the submitter's: it prints the Job of that mode and touches no cluster. `help`
  prints the script's header.

`cost` and `negative-control` measure in production's collation, libc `en_US.UTF-8`:
`setup_stack` exports `LOADTEST_PG_LOCALE=en_US.UTF-8` (the stack's settings, above, say what
`setup` does with it). The run reads `datcollate`, `datctype` and `datlocprovider` of `template1`
before the seed, of `dispatch_seed` before the rank index build and of the reset's `dispatch`
before timing, each into `collation-<database>.tsv` in the run's output prefix, and a database in
another locale or provider ends the run with 4.
`copy` reads the copy as it stands.

`loadgen continuation-cost -url <Dispatch on loopback> -pg-file <file> -token-file <file> -caller
<login> -project <key> -log <Dispatch's access log> -out <dir> [-expect-total <n>]
[-quiet-wait <duration>] [-node <name>] [-title-word <word>]
[-limited-token-file <file> -limited-caller <login>]` refuses a Dispatch that is not on this machine's loopback,
since each first page it sends writes a continuation. `-node`, the node the Job's pod runs on
(`CONTINUATION_NODE`, the downward API's `spec.nodeName`, which `run.txt` names too), goes into
`summary.json` (`node`) and `report.md`. As the caller, one request at a time, at `limit=250`:

1. The preflight, before any timing: the projects the caller sees and their issues, by SQL under the
   caller's access (`access.VisibleProjectsSQL`), and the caller's first page of
   `GET /api/v2/issues?limit=250` and of `GET /api/v2/projects/{key}/issues?limit=250`, the
   project's list being `-project`'s. It stops unless each
   first page's `total` equals its SQL count, and, with `-expect-total`, unless the largest list's
   equals it (the seed's 178,440 with `-project P01`). It then reads `issue_list_times` beside
   `issues`: its rows, the count of issues and its size with its index and TOAST
   (`summary.json`'s `issue_list_times`), which the run reads again after the measurements. It
   reads the compression of `issue_continuation_keys.keys`
   (`issue_continuation_keys_compression`) and stops unless it is `lz4`, since another one would
   time another write. It plans the filtered groups of step 5, choosing their values from the
   database, and, with a limited caller, counts the issues that caller may and may not read (the
   largest list's `total` as each caller reads it; `limited_caller`), stopping unless it may read
   fewer than it may not. It then counts the keys of every filtered group, the limited caller's
   two among them (`counted_before_timing`). With `-expect-total`, the seed's run, it stops where
   one holds no more keys than its limit, whose first pages would make no continuation, but for
   `route_status=no_holder` on the one project's list, which holds 233 keys of the seed; on a copy
   of production's data it names those groups (`groups_too_small`) and goes on. It stops on either
   where `unread=true` or `claim=unclaimed` keeps the whole list, or where `q=` keeps fewer than
   one in ten of its list's issues, since a rare word would time a short list. `-title-word` sets
   that word (`Cursor` by default), and `CONTINUATION_TITLE_WORD` sets it for a Job.
2. The quiet gate, before the first timed request: the run waits until the database Dispatch serves
   is quiet, that is until 30 reads in a row, 1 s apart, see no backend of that database but the
   run's own `active` in `pg_stat_activity`; a read that sees one starts the count again. After the
   reset Dispatch's own loops can still be catching up on the seed, and a phase timed beside them
   measures them too. `seed-finish` waits for the outbox and the block-index backfill alone, and
   `loadgen box-busy` reads the whole node's `/proc/stat`, which the Job's node shares with other
   pods, so the gate reads the database itself, on the counters' connection and with their role,
   the database's owner, which sees the state and the statement of each backend of its own role
   (Dispatch's, which connects as the same role on the stack and on the copy). 30 reads over 29 s
   see a loop that issues a statement of a few hundred milliseconds every few seconds
   (`quietFirstReads`). Each statement is read as its first 80
   characters, cut before its first quote or dollar quote, so no literal is read, and Dispatch
   sends its values as parameters, which the text names `$1` and the like
   (`continuationActiveStatement`). The run says it waits at its first read and at most once a
   minute after. All the run's waits together are bounded by `-quiet-wait`, default 45 minutes
   (`defaultQuietWait`); a database still busy when they reach it ends the run with no verdict, a
   harness failure (`continuation-run.sh` ends with 4), naming the statements still active, so no
   phase is timed on a busy database. `summary.json` (`quiet_waits`, `quiet_wait_bound_s`) and
   `report.md` name each wait: the phase it came before, when it started, how long it took, its
   reads, and the last active statements it saw with when.
3. For the largest list and then the project's list, one list at a time, its timed phases, then the
   largest list's rank group (below), then the list's dirty group (step 4), and only then the next
   list's timed phases. The timed phases: 200 first pages with `continuation=true`
   (User-Agent `loadgen-continuation/first-<list>`), the 200 second pages their links name
   (`second-<list>`), a walk of a new continuation to its last page (`walk-<list>`), and that last
   page's link 200 times (`last-<list>`), each later page inside its continuation's 15 minutes,
   which the client refuses to cross. Each timed phase after the first starts only once the gate
   passes again with 5 quiet reads in a row, so a loop that wakes mid-run is waited for. A phase
   must start at least 5 minutes before the continuation it reads expires (200 requests within the
   read limits take about 200 s at most); where the database goes quiet later than that, the run
   makes the continuations again outside the nine groups, 200 first pages (`fresh-first-<list>`)
   for the second pages or a new walk for the last pages, and waits for a quiet database again, so
   no phase times an expired list; `summary.json` names each such phase under its list's
   `renewed`. Each later page is sent to its link's target as it is; no token is read, printed or
   logged (the User-Agent names the form). `pg_stat_wal`'s `wal_bytes` is read before the first
   pages, once the database is quiet, and after them, the second read once the server's backends
   have flushed (11 s), and `pg_total_relation_size` of both tables after each 50 requests
   (`sizes.tsv`). Right after the wait before each list's first pages and before their first
   request, the run reads `relpages` and `relallvisible` of `public.issues` in `pg_class` as they
   stand and keeps them under the phase's name (`first-issues`, `first-project`) in
   `summary.json`'s `issues_visibility`, with one line of `report.md` a phase. The timed phases run
   with autovacuum on and the dirty groups with it off on `issues` alone, all at the head's
   migrations and with no manual VACUUM of any table: the measurement windows, whose tries vacuum the
   continuation tables, wait until every list's timed phases and dirty groups have run (step 6). The
   migration
   `20261221144802_issues_autovacuum` sets `autovacuum_vacuum_scale_factor = 0` and
   `autovacuum_vacuum_threshold = 100` on `issues` alone, which the run never changes (it turns
   autovacuum off on `issues` only for the span of a dirty group), and an autovacuum of `issues`
   that runs is another backend, which the gate waits for. Dispatch's boot on the reset's copy of
   the seed updates only the issues whose task progress has drifted, of which the seed holds none,
   so the first phases read the heap as the seed's vacuum left it; these readings say how much of the heap an index-only scan of `issues` finds all-visible when each list's first
   pages start.
   After the largest list's timed phases, and before its dirty group, 200 more of its first pages
   with `continuation=true` and `sort=rank` (`first-issues-rank`), once the gate passes again, after
   a reading of `relpages` and `relallvisible` of `issues` under that name: each keeps the list in
   the one board order, and the judge holds them like the other first-page groups.
   `pg_stat_wal`, read before its first request and after its last, gives the WAL it wrote
   (`summary.json`'s `first_page_group_wal`, and a table of `report.md`), as it does for each dirty
   group below.
4. After each list's timed phases (and the largest list's rank group), one more first-page group for
   that list, `first-issues-dirty10` and `first-project-dirty10`: 200 first pages at `limit=250`,
   one request at a time, judged like the other first-page groups, on a heap a tenth of whose
   pages are dirtied and with no vacuum, the state production's writes leave between two
   autovacuums. Before it the run turns autovacuum
   off on `issues` alone (`alter table public.issues set (autovacuum_enabled = false)`); dirties a
   tenth of the heap's pages with committed updates that set the event append's columns
   (`last_seq`, `last_event_at`, `last_event_at_seq`, `updated_at`) to themselves on one row of
   each page whose block number, the first part of the row's `ctid`, is a multiple of 10
   (`continuationDirtyStatement`); runs `analyze public.issues`; reads `relpages` and
   `relallvisible` and keeps them in `issues_visibility` under the group's name with the rows
   updated; and ends the run with no verdict, a harness failure naming the shares, unless the
   update dirtied 9% to 12% of the pages and at least 9% are then not all-visible. Then it waits through the gate (5 quiet reads in a row),
   sends the group between two readings of `pg_stat_wal`, and puts autovacuum back as the
   migration set it (`alter table public.issues reset (autovacuum_enabled)`), also when the group
   or a statement of it failed. After the last
   group, the project's, the run measures one autovacuum of `issues` from that state: before the
   reset it sets `log_autovacuum_min_duration = 0` on `issues`; once autovacuum is back it reads
   `autovacuum_count` of `issues` in `pg_stat_user_tables` every 5 s, for at most 10 minutes,
   until it rises; `summary.json` (`issues_autovacuum`) and `report.md` hold the time the
   autovacuum started (`last_autovacuum`), how long the wait took from the reset, both counts and
   `relpages` and `relallvisible` after it; the PostgreSQL log line of that autovacuum, which holds
   its elapsed time, is in the Job's logs. Then it resets `log_autovacuum_min_duration`. A wait that
   reaches 10 minutes is recorded (`timed_out`), not a failure. The judge's verdict covers both
   groups.
5. Then the filtered groups, still before any window that vacuums: 50 first pages with
   `continuation=true` each, one request at a time, every group after the gate (5 quiet reads in a
   row) and a reading of `relpages` and `relallvisible` of `issues` (`summary.json`'s
   `filtered_groups[].issues_pages_at_start`). Step 1 plans them (`planFilteredGroups` in
   `continuation_filters.go`; `summary.json`'s `filters`), and each keeps its own limit, 250 but
   where the text names another.
   For each list and each of `sort=status` and `sort=rank` (`filtered-<list>-<sort>-<filter>`),
   each filter: `open=true`; `label=` of the label most issues hold; `priority=` of the level most
   issues resolve to (the route's own totals of 0 to 3); `priority=none`; every level and `none`
   together, which keeps every issue; every level without `none`; `advances=` of the priority whose
   list holds the most issues (the route's totals of each priority in `priority_nodes`), alone and
   with `own=true`; `advances=none&advances=any`, which keeps every issue; `advances=any`;
   `updated_from` of the times that keep nine in ten, one in two and one in ten issues
   (`percentile_disc` 0.1, 0.5 and 0.9 of `updated_at`; `updated`, `updated50`, `updated10`), each
   alone and with that `label=` (`-label`); `closed_from` of the first close, which keeps every
   closed issue, and of the times that keep one in two and one in ten of all issues (`closed`,
   `closed50`, `closed10`), each alone and with that `label=`; `updated_to` of the time that keeps
   one in two issues and `closed_to` of the time that keeps one in two closed ones;
   `route_status=no_holder`; and the Board's filters, `q=` of the run's word, `open_asks=true`, `unread=true`,
   `claim=takeable`, `claim=unclaimed` and `roots=true`.
   Then both lists with no filter in `sort=-status` and `sort=-rank`; `ancestor=` of the root of
   the largest subtree on the largest list and on its root's project's list
   (`filtered-root-project-<sort>-ancestor`), in `sort=status` and `sort=rank`; `key=` of 250
   issues at `limit=50`; and, on the largest list, the filters that a list without
   `continuation=true` reads by walking the parent chain, `route_status=no_holder` with that `priority=` and with that
   `advances=` at `limit=50`, `pinned=true` with each at `limit=5`, since the seed pins 40 issues for
   its caller, and that `ancestor=` with each at `limit=250`. With
   `-limited-token-file` and `-limited-caller`, the last groups send `priority=` of that level and
   `priority=none` on the largest list as that caller (`filtered-limited-<filter>`).
   A first page that does not answer within the client's 2 minutes counts against its group, which
   stops at its second, so a form that never answers costs the run 4 minutes. Each group names its
   caller, its limit, the keys its list holds (the largest `total` its first pages answered) and
   each `total` they answered (`totals`), the keys counted before the timing
   (`keys_before_timing`), and its first pages sent, unanswered, that made a continuation, and that
   made none though the count or their own `total` is above its limit (`unlinked`).
   Right after each group of a time window, and of a filter that a list without
   `continuation=true` reads by walking the parent chain, the run sends its request once without
   `continuation=true` (`total-<form>`) and keeps that `total` (`total_without_continuation`): the
   plain list reads a window from `issues`, and priorities and advances beside `route_status` or
   `pinned=true` from the parent chain, where a continued list reads `issue_list_times` and the stored membership
   (`readPlainTotal`).
   Then, for each `updated_from` and `closed_from`, alone or with the label, whose `sort=status`
   group on the largest list holds at least half of its issues, one more filtered group of that window,
   `filtered-issues-status-<window>-dirty10`: autovacuum off on `issues`, a tenth of its heap's
   pages dirtied and its pages read again as a dirty group's are, the gate, 50 first pages, and
   autovacuum back as the migration set it, also where the group failed (`windowDirtyGroups`).
6. Once every list's timed phases and dirty groups and the filtered groups have run and the wait
   for an autovacuum of `issues` has ended, and outside every timed sample, the reads of the
   server's own executions,
   for the largest list and then the project's list: for one second page and one last page of a new
   continuation of that list (`measure-walk-<list>`, then `measure-second-<list>` and
   `measure-last-<list>`). Before opening any window, the fresh walk must match the preflight
   total and timed walk's page count, include every key and reach distinct second and last targets
   where the list exceeds two pages. Each try first runs
   `vacuum (analyze) issue_continuations, issue_continuation_keys` on the run's own database
   connection (outside any transaction block, as the tables' owner) so autovacuum and autoanalyze
   have nothing pending on the two tables during the window, and then opens the window when the
   `boundary` of the maintenance lease's `duty_passes` row (`suggestion-outcomes/60000000000`)
   moves: a settled reading (two reads of `pg_stat_user_tables` and `pg_statio_user_tables` 11 s
   apart that agree, each after `pg_stat_clear_snapshot()`, read after that vacuum ended so its
   counts sit outside the window), the one request, and a settled reading after it. A failure of
   the vacuum ends the run as a harness failure naming it. Each read also reads that `boundary` and
   whether the lease's advisory lock is held in `pg_locks`. A window in which the `boundary` moved
   again, the lease was held at a read, a phase's last two readings disagree, `n_tup_del` of either
   table moved, or a vacuum or an analyze of either table ended (each counts the blocks it read) is
   measured again, at most three times, and the run fails after the third. A page's reads of a
   table are its rows (`seq_tup_read`
   plus `idx_tup_fetch`) and its bytes (the blocks hit and read of the heap, its indexes, its TOAST
   table and the TOAST index, 8,192 bytes each); every reading is in `table-counters.tsv`. After
   the largest list's dirty group, before any window, the run reads the largest continuation's size
   with its header and every column of its key rows, its keys alone, its key rows and its largest
   key row.
7. The judge, in the same process, over the access log. With
   `-pg-log-dir`, the stack's PostgreSQL log directory, the run then names on each group every
   checkpoint that ran while its requests did, from the log's `checkpoint starting` and
   `checkpoint complete` lines (`summary.json`'s `judge.groups[].checkpoints`, and a list under the
   verdict's table); the checkpoints judge nothing, so a group's p95 and p99 count every page.
   With `-checkpoint-poll`, for a database whose log is not on this machine, the run instead reads
   `checkpoint_time` of `pg_control_checkpoint()` and `num_done` of `pg_stat_checkpointer`
   (PostgreSQL 18) every 2 s on a connection of its own, from its start to the judge
   (`checkpointPoll`): pg_control takes a checkpoint's start time only once it completes, so each
   new value is a checkpoint that started then and completed between the previous read's start and
   this read's end, not at an exact time. Where `num_done` rose by more than the new values account
   for, a checkpoint completed between two reads unseen, and the span from the anchor to this read
   is marked. The checkpointer counts a checkpoint only after it writes pg_control and recycles
   WAL, so `num_done` can trail pg_control for several reads; it reports that count before it
   sleeps in its main loop (`wait_event` `CheckpointerMain` in `pg_stat_activity`), so a read that
   finds it asleep counts every checkpoint it shows. The anchor is the newest checkpoint shown at
   the last such read whose count the shown and already marked checkpoints account for;
   checkpoints run one at a time, so any later one started after the anchor completed. Each read
   takes pg_control, then whether the checkpointer sleeps, then `num_done`, then pg_control again,
   and repeats the last three while the two pg_control values differ, so no checkpoint completed
   while the count was read; the counts are compared from the poll's start. Seeing the
   checkpointer's `wait_event` takes a superuser or `pg_read_all_stats`; any other login's poll
   never settles.
   Sampled annotations state possible overlap, not exact intervals.
   At the judge the poll waits until the anchor started after the last group, or at most three
   `checkpoint_timeout` periods; an idle period alone proves no completion, and a poll that ends
   unsettled marks possible overlap from the anchor on, or from its start where no read succeeded.
   Connects and reads each have a deadline, and every exit cancels and joins the poll before its connection closes.
   `summary.json` keeps the bounds and whether the poll settled; a deadline before the anchor
   started after the last group records `judge.checkpoints_unsettled`.
   `-pg-log-dir` and `-checkpoint-poll` are not given together.

It writes `summary.json` and `report.md` as each phase ends, after each wait for a quiet database,
after each reading of the pages of `issues` and after the wait for its autovacuum, prints the
judge's verdict, and exits non-zero on a failed one.
TERM and INT cancel the cost run and restore autovacuum settings through fresh connections with
bounded deadlines, because cancelling a query can close its original connection.
It ignores SIGPIPE, so the end of the reader of its output does not end it before it puts them back.
SIGKILL or a database outage can prevent restoration; the run must use a disposable database.

Table-size samples use one request counter across the full and limited callers, their filtered
requests among them. It starts after the preflight, the choice of the filters' values and the
counts before the timing, the limited caller's among them.
The judge requires both the second- and last-page window for each of the largest and project lists,
each settled (its last two readings before and after its request agree) and each with a row read of
both tables, which every later page reads; partial, unsettled or unmoved counter evidence is a
harness failure, not a pass.

It groups the run's lines by their form: each of the nine groups (`first-`, `second-`
and `last-` of `issues` and `project`, `first-issues-dirty10`, `first-project-dirty10` and `first-issues-rank`)
passes only with exactly 200 answers, each of status 200,
p95 at most 300 ms and p99 at most 1 s of `elapsed_ms`; the growth verdict of each
list passes when its last page reads at most two key rows and at most one chunk row's bytes (the
largest key row's, as the whole 8,192-byte blocks it fills) more of `issue_continuation_keys` than
its second page, and the verdict names each page's rows and bytes of both tables. It
also fails a list's timed first pages (`first-issues`, `first-project`),
`first-issues-rank` or a dirty group where fewer than its 200 first pages made a continuation
(answered 200 with a `rel="next"` link; `summary.json`'s `lists[].continuations_made`, counted
before any renewal, and `first_page_group_wal[].continuations_made`): a renewal makes the second
pages' continuations again, so their group's 200 lines alone do not show that every timed first
page made one (`requireContinuations`). It fails a
group with a page of status 200 that does not answer the total known before the timing, or as many
issues as its place gives, `min(limit, total - place)`, naming the first such page and their number
(`summary.json`'s `wrong_pages`, `requirePages`). It fails a filtered group, whatever its list's size, whose access
lines do not account for the first pages it sent (`summary.json`'s `filtered_groups[].sent` and
`unanswered`), naming both counts: each answered first page has exactly one line, and a first page
the client gave up on at its two minutes has one or none, since the server writes a line when its
handler ends. It fails a filtered group whose first pages answered more than one `total`, naming
each, and for each first page that made no continuation of a list that holds more keys than the
group's limit, by the count before the timing or by the page's own `total`. It holds each such
group, and each with a first page that did not answer, to the same p95 and p99, and fails it for
each first page that did not answer; a group counted at one page or fewer, whose first pages all
answered as few, is shown and held to its total, its count of access lines and answers of 200, not
to the times (`addFilteredGroups`). It fails a group whose request without `continuation=true`, where
the run sent one, answered another `total`, or none, and the
whole verdict where a reading of `issue_list_times` holds other than one row for each issue
(`requireIssueListTimes`). Every percentile is by nearest rank,
as `loadgen accesslog`'s.

A list with no whole walk has no last page to time, so the run ends there, with a failed verdict: where
a walk's keys or pages are not the list's, where a page of it answers another status than 200, where a
page of status 200 holds no `items` with a total or an issue with no key, and where no first page of a
group links on. So it ends at each page that no group times: one of a walk, one that plans or counts a
group, or one whose reads are measured, before its counters are read again. Such a page is held to the
issues that its place leaves of its list's total (`continuationPageCheck.hold`); where only the server
knows a filter's total, of the total that it answers. The verdict says which, and names each group that
read wrong pages before it (`wrongListError`).

`testdata/continuation/table-counters.tsv` and `pg-stat-wal.tsv`, which the tests of the reading and
of the judge read, are PostgreSQL's own output for the server's statements, captured in a database of
their own on the pod's server, from `packages/envoy`:

```bash
db="pgcap_$(date +%s)" && createdb -h 127.0.0.1 -p 5433 -U legion_test "$db" &&
  psql -h 127.0.0.1 -p 5433 -U legion_test -d "$db" -v ON_ERROR_STOP=1 -v out=loadtest/testdata/continuation \
    -f loadtest/testdata/continuation/capture-counters.sql &&
  dropdb -h 127.0.0.1 -p 5433 -U legion_test "$db"
```

Every mode prints its last line as `continuation-run: <mode> pass` and exits 0, or as
`continuation-run: <mode> fail: <why>` and exits 3 when the check ran and failed, or 4 when the
harness could not run it; the manifest's `podFailurePolicy` ends the Job on 3 and 4, and a
reclaimed pod runs again from the start. Each result goes to
`$CONTINUATION_BUCKET/$CONTINUATION_RUN/` as it is made, `cost/` within a minute of each write, and
every log as `logs.tgz` at the end. The manifest is agent-infra's `build-warm` template, as
`job/issue-list-job.yaml` is; `cost`, `negative-control` and `copy` are timed (a CPU request equal to its limit of
16 with `theorem.dev/cpu-qos: "guaranteed"`, no `runtimeClassName`, 32 GiB, an 8-hour deadline for
`cost`, a 5-hour one for `negative-control` and a 6-hour one for `copy`).
`cost` and `negative-control` run on `build-timing-c4d-highcpu-32`, whose one machine is a C4D of 32
CPUs and which waits for one rather than take another family, with PostgreSQL's data
directory and WAL on a 200Gi `build-scratch` claim mounted at `/pgdata`: network-attached SSD,
Hyperdisk Balanced on C4D, since a first page extends `issue_continuation_keys` and flushes the WAL
inside its key statement, so the disk's sync time is the page's own cost, and the builds namespace
admits no claim of `pd-ssd`'s class; through
`loadgen continuation-cost` they read `pg_stat_io`'s WAL rows every 15 s into `wal-io.tsv`
(`wal_io_start`; `stack.sh` turns `track_wal_io_timing` on). `copy` runs on the on-demand class. Fill the placeholders (the image and the bucket are the deployment's, named at render
and never in the repository, which is public), dry-run each Job on the MultiKueue manager, create
it there, then read its outputs:

```bash
cd packages/envoy/loadtest/job
export CONTINUATION_IMAGE=<the worker image the issue pod runs, by digest>
export CONTINUATION_BUCKET=gs://<build bucket>/out/infra-7641
export CONTINUATION_COMMIT=<the pushed head, 40 hex>
CONTINUATION_RUN=cost-1 bash continuation-run.sh render cost >"$TMPDIR/infra-7641-cost-1.yaml"
CONTINUATION_RUN=negative-control-1 bash continuation-run.sh render negative-control >"$TMPDIR/infra-7641-negative-control-1.yaml"
KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds create --dry-run=server -f "$TMPDIR/infra-7641-<run>.yaml" -o jsonpath='{.spec.managedBy}'
KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds create -f "$TMPDIR/infra-7641-<run>.yaml"
# once job-where names the worker that runs the Job and its pod has a node, before the Job ends:
CONTINUATION_RUN=<run> KUBECONFIG=<that worker's kubeconfig> bash continuation-run.sh bed <the Job's name>
gcloud storage ls "$CONTINUATION_BUCKET/<run>/"
gcloud storage cat "$CONTINUATION_BUCKET/<run>/cost/report.md"
```

`cost` and `negative-control` take two optional SQL hooks, so one run can measure a candidate (an
index, say) and record `EXPLAIN (ANALYZE, BUFFERS)` of its statements at 178,440 issues. Each is
the `gs://<bucket>/<object>` URI of one SQL file, given at render like the other `CONTINUATION_*`
values and passed into the container's env (empty where unset); `render` refuses a value that is
not such a URI, and either hook for `copy`. The run copies each file with the pod's own
Google identity (`gcloud storage cp`, as its uploads) before anything is built, so a URI that names
no object the pod can read ends the run with 4 before the seed, and writes each file's URI and
sha256 to `sql-hooks.txt`. Each runs as `psql -X -v ON_ERROR_STOP=1 -f <file>` on the stack's
Postgres as its `postgres` user: `-f` runs each statement in its own transaction unless the file
opens one, so `create index concurrently` works in it.

- `CONTINUATION_SQL_BEFORE` runs on the template `dispatch_seed` once the seed is done and checked,
  before the built-server test and `stack.sh reset`, whose clone of it, `dispatch`, is the database
  every timed phase reads: what the file makes is there in every timed phase. Its output is
  `sql-before.log`.
- `CONTINUATION_SQL_AFTER` runs on `dispatch` once `loadgen continuation-cost` has returned and the
  cost run's outputs are in the bucket, before the verdict: a quiet database that holds the run's
  continuations. Its output is `sql-after.log`.

A statement that fails ends the run with 4, a harness failure, naming the file and its log; the
after hook's failure takes the verdict's place, after the cost run's outputs reached the bucket. A
run with either hook is a measurement of a candidate, not the continuation cost run at the head. A
run with neither is the same as before: no `sql-*` file and no line of them.

```bash
gcloud storage cp <index>.sql <explain>.sql gs://<build bucket>/in/infra-7641/
CONTINUATION_RUN=explain-1 CONTINUATION_SQL_BEFORE=gs://<build bucket>/in/infra-7641/<index>.sql \
  CONTINUATION_SQL_AFTER=gs://<build bucket>/in/infra-7641/<explain>.sql \
  bash continuation-run.sh render cost >"$TMPDIR/infra-7641-explain-1.yaml"
gcloud storage cat "$CONTINUATION_BUCKET/explain-1/sql-after.log"
```

The copy's variant renders the same Job for namespace `dispatch-scratch` of cluster `dispatch`,
with the Secret, its key and the caller that the copy's instructions name; the role that needs the
run posts the rendered manifest on the copy's issue, which the header of `continuation-run.sh` names,
and INFRA's controller dry-runs and creates it there:

```bash
CONTINUATION_RUN=copy-1 CONTINUATION_COPY_SECRET=<its Secret> CONTINUATION_COPY_SECRET_KEY=<its key> \
  CONTINUATION_COPY_CALLER=<its caller's login> bash continuation-run.sh render copy >"$TMPDIR/infra-7641-copy-1.yaml"
kubectl -n dispatch-scratch create --dry-run=server -f "$TMPDIR/infra-7641-copy-1.yaml"
kubectl -n dispatch-scratch create -f "$TMPDIR/infra-7641-copy-1.yaml"
CONTINUATION_RUN=copy-1 KUBECONFIG=<cluster dispatch's kubeconfig> bash continuation-run.sh bed <the Job's name> dispatch-scratch
```

The render names the session `OMP_SESSION_ID`, `DISPATCH_SESSION_ID` or `PI_SESSION_ID` holds, a
36-character id, and `OMP_SESSION_TITLE` its title (default `INFRA-7641 continuation <mode> <run>`).
Create a `builds` Job only after the dry run prints `kueue.x-k8s.io/multikueue`, and follow it as
the deployment's heavy-work page says: the worker deletes the pod and its log seconds after the Job
ends, so the bucket and Cloud Logging keep what it said.

## The guard

`loadgen run`, `loadgen seed` and the reference commands (`seed-refs`, `refs-shape`, `refs-fetch`)
read every endpoint and token from `stack.json`. Never point them at the pod's live listener
(`127.0.0.1:9020`) or at production. A step writes comments and document versions at the rate it
is given. The guard stops a mistaken target before the first write:

1. An endpoint flag (`-url`, `-listener`, `-nats`, `-nats-mon`, `-pprof`, `-metrics`, `-pg`,
   `-token-file`, `-listener-token-file`) that differs from `stack.json` is refused before any
   connection, unless `-allow-foreign` is given; a token file differs when the token it holds
   does. The refusal names the flag and `-allow-foreign`. Under `-allow-foreign`, every one of
   these flags but `-metrics` is required, and the first one left empty is refused by name before
   any connection; so is a URL flag whose value is not a URL with a scheme and a host as Go's
   `net/url` reads it (for `-nats`, a comma-separated list of servers, each naming a host), and a
   `-pg` that does not start with `postgres://` or `postgresql://` (case-sensitive, as pgx checks
   it) or that pgx's own parser (`pgconn.ParseConfig`) refuses. Each is refused by its name and
   the reason alone, never the value or pgx's error, since an error that printed the value would
   print its credentials. `-metrics` is the base URL the sampler uses to request #2402's `/metrics`.
   Under `-allow-foreign` without it, the sampler scrapes no metrics, never the local stack's.
2. No credential is taken on the command line, where every user of the machine reads every
   argument of every process (`/proc/<pid>/cmdline`, `ps -eo args`) for as long as it runs, here
   and on any machine an `ssh` carries the command to. Each comes from a file of mode 600 that the
   caller writes: the guard's `-token-file`, `-listener-token-file` and `-pg-file`,
   `loop-seed-check`'s, `loop-seed-export`'s, `pg-statements`' and `pg-size`'s `-pg-file`,
   `seed-finish`'s `-pg-file` and `-token-file`, and `stub-embed`'s `-key-file`. `-token`,
   `-listener-token` and `stub-embed`'s `-key` are removed: given a value, empty or not, each is
   refused right after the flags are parsed, before the command checks, reads or opens anything
   else, naming its file form, and the refusal holds nothing of the value.
   So is one given after a positional argument or `--`, where the flag package stops reading flags.
   A `-h`, or a parse error beside one (an unknown flag, a bad number, one of these flags given no value at all),
   is handled as each command handles its own flag errors,
   and prints nothing of the value either: these flags never fail their own parse, and the usage shows none of their values.
   `-pg` still takes a URL that sets no password, as the local
   stack's own does. Every `-pg` the command line gives is judged, not the last alone, and after
   a positional argument or `--` too, and as text, before anything reads a file it names: one
   that sets a password where pgx reads one (a `postgres://` URL's userinfo, which pgx ends at the
   first `@` before any `/`, or a `password` or `sslpassword` key of a keyword list or of a URL's
   query, percent-encoded or not) is refused the same way, naming `-pg-file`. The other URL flags
   are not judged: no caller puts a user or a password in one, so a check of them guards against
   nothing anyone has seen. One reader serves every credential (`readCredentials`), so
   each reads the same way: the file's content, with its trailing white space trimmed, is the
   value, so a file written with a final newline carries the credential itself. The file form
   satisfies `-allow-foreign`.
   A `-pg` given with `-pg-file` too is refused, naming the two flags; a file that cannot be read,
   or that holds nothing, is refused by the flag and the path, before any connection. `vm.sh`
   writes every credential file on the machine its command runs on (Running on the deployment,
   below) and `cluster.sh` writes them in the runner for the one job that reads them (Running on
   a cluster copy, below); the local stack's commands read the tokens from `stack.json` and give
   `-pg` a URL with no password.
3. Before its first write, `loadgen` checks:
   - NATS `/varz` `server_name` is the stack name.
   - Dispatch answers `GET /api/v1/projects` with the stack's random agent token.
   - The listener answers `/v1/sessions` with the stack's random API token, and refuses a random
     other token.

   A failed check exits before any write, and names the check.

The pod's live listener and production Dispatch hold other tokens, so a mistaken target fails the
check.

`-allow-foreign` is for a stack that is not local, such as the cluster load test's copy.
With it, every endpoint and token comes from its flag or its file, and none from `stack.json`. A flag that fell
back to the local stack would have a run write to the remote Dispatch while it counted commits in
the local database or profiled the local Dispatch, with no error.
Give `-nats-server-name` to keep the NATS check. The sampler gets no pids. `meta.json` records
`allow_foreign`, and `pg_direct` false.
Personal tokens are selected separately.
A `run` with any `token` route and every `probe` requires explicit `-tokens` with `-allow-foreign` or when the resolved `-stack` file is not the resolved default `$LOADTEST_ROOT/stack.json`, including another file below that root.
`seed-lists` and `seed-tokens` require `-tokens-out` in those modes before connecting, seeding or minting.
Symlinks are resolved: a link to another stack is foreign; a link back to this root's stack keeps the local default.
A foreign run without token routes reads no personal-token file.
Local commands default to `$LOADTEST_ROOT/tokens.json`.

## Differences from production

- **Two vCPUs, shared.** Postgres, the proxy, NATS, the listener, Dispatch and `loadgen` share the
  2 CPUs. Production Dispatch has 16 CPUs and a 16-vCPU database instance (root report). So the
  load at which Dispatch fails here is lower than in production. The mechanism is what carries
  over.
- **gVisor.** Every syscall costs more in the sandbox. In the root report, `Syscall6` was 16-61% of
  Dispatch's CPU samples. INFERENCE: Dispatch's CPU per operation here is higher than in
  production, if the production node is not gVisor.
- **The database.** Local native PostgreSQL 18 with the extensions and durable settings above, not the production database service.
  Dispatch reaches it through the latency proxy at `-rtt 1ms`.
  In the historical root report, that proxy added about 4 ms per round trip, not 1 ms.
  `LOADTEST_PG_DIRECT=1` removes the proxy.
- **Historical PostgreSQL 16 measurements.** Earlier local runs used PostgreSQL 16.2 from the `pgserver` wheel.
  Production Dispatch used PostgreSQL 18 from 2026-10-28 (`gcp:Dispatch`'s default database version is `POSTGRES_18`).
  Those local before/after comparisons used one PostgreSQL 16 version.
  Their observed numbers remain historical and must not be read as PostgreSQL 18 results.
- **Header identity.** A person's request names the person in `X-Dispatch-User`. Each such request
  also writes a `people` row. Production uses cookie identity. Agents use the shared bearer token
  and a session actor.
- **No embeddings.** Dispatch gets no AWS credentials or region. Meaning search is unavailable, and
  search falls back to keyword.
- **A smaller dataset.** 1,000 issues, and an event log of the 10,004 events of the issue and
  comment seed plus one per reference target version and source document, at the start of each
  step (`stack.sh seed --min-events N` raises it to N rows, the extra ones cloned comment events).
  A replay step starts on LINUX's 1,047 issues at their real sizes (The replay, above).
- **Browser documents in editor steps only.** A step with `--editors` opens document websockets
  and types into specs (Editors, above); the others open none. The browser share of the route mix
  is plain GETs. The live sockets subscribe to the event feed alone (no delivery or agent views)
  and time each event frame; with `--live-resume` they also reconnect and refetch as the dashboard
  does (The restart scenario, above), but hold no query cache: the refetch is the route mix's
  dashboard routes, not the queries a real tab holds.
- **One listener, sessions on their own relay.** The sessions receive nothing over core NATS, as
  the pi plugin receives nothing there: each registers with port 0 and asks for consumer
  delivery (Consumer delivery, above), and the one listener relays every session's consumer to
  it. A mention's send reaches a session the same way, as a frame of that relay stored on its
  agent subject.
- **One process each.** One Dispatch process, one NATS server and one listener, all on
  `127.0.0.1`. Dispatch's `GOMAXPROCS` is `LOADTEST_GOMAXPROCS`, by default the server list's CPU
  count when `LOADTEST_SERVER_CPUS` is set and nproc otherwise; production's was 16.

## Differences from the root report

Compare the right rows:

- 0.25x and 0.5x run 100 and 200 sessions (the spec's definition). The report ran 350 and 367.
- Every step starts from the seed. The report's database grew across steps, which it ran in the
  order 1x, 2x, 5x, controls, 10x, 1x-rerun, 0.25x, 0.5x.
- Delivery is reported from arrival and from commit (the spec's columns), and from sent. The report
  had "after commit response" and "after event created_at".
- Committed writes come from the database. The report counted 2xx responses.
- The default event mix is production's (`production-2026-10-26`), which adds replies and uploads.
  `--event-mix report-2026-10-27` runs the report's mix. Compare that row with the report's
  `step-1x-rerun`.
- The CPU profile covers the whole window. The report took 30 s.
- The goroutine dump and the heap profile come at the end of the window, outside the CPU profile.
  The report took the dump inside the profile (its bias 6).
- The lock probe runs from 20 s into the window to its end. The report sampled for 60 s.
- Postgres CPU counts only the stack's postmaster, its children and its exited children. The
  report summed every process named `postgres` on the box.
- The request generator caps at 25,000 requests in flight. The report capped at 4,000.
- Dispatch is built from this checkout and uses its configured shared connection pool size.

## Running on a cluster copy

`cluster/cluster.sh` runs this load on a full-size copy of Dispatch in a Kubernetes namespace
([INFRA-598](dispatch://INFRA-598)). It runs from a Legion worker pod. The copy is Postgres at the
Cloud SQL tier's size, Dispatch with production's 16 CPUs and the memory `up --dispatch-memory`
gives it (default `32Gi`), the Envoy listener, a three-pod NATS JetStream hub, and a runner pod in
which `loadgen` runs. Every pod of the copy carries the label `dispatch-loadtest/run=<run id>`. The
copy holds the harness's synthetic seed and, for the replay, INFRA-639's seed of LINUX (The replay
on the copy, below). It takes no production credential: every token and password is random and
made for the run.

Set `LOADTEST_BILLING_LABEL_KEY` in the deployment that starts `cluster.sh up` or `cluster.sh all` to label the copy's pods for spend attribution.
When your installation provides a load-test launcher, invoke `up`, `all` and later commands through it to use that installation's billing settings.
For example, `LOADTEST_BILLING_LABEL_KEY=accounting.example/session` uses that key on each Deployment, StatefulSet and Job pod template and the bare runner pod.
The drive Job also carries the label on the Job itself.
The first nonempty value among `OMP_SESSION_ID`, `DISPATCH_SESSION_ID` and `PI_SESSION_ID` supplies the label value.
The key must be a Kubernetes label key outside the copy's own `dispatch-loadtest/` and `app.kubernetes.io/` prefixes and `helm.sh/chart`.
The session must be a Kubernetes label value of at most 63 characters, beginning and ending with a letter or digit.
`up` refuses an invalid key or session and refuses a configured key without a session before it creates anything.
The run records `billing_label_key` and `session` in `state.json`, so `db-size`, `redeploy` and the open-documents drive reuse the starting command's label.
An unset or empty key leaves the copy unlabeled for billing.
Pass `--attribute-spend` to `up` or `all` when the deployment requires attribution and should refuse to start without a key.
If an existing run's `state.json` has a session and lacks the billing key field, supply the deployment's existing key in `LOADTEST_BILLING_LABEL_KEY` to each command that renders a manifest for that run.
This includes `db-size`, `redeploy`, `open-docs`, and `step` or `replay` with `--open-docs`.

The copy passes `http://dispatch.<namespace>.svc:8766` as `-metrics` to its `loadgen` commands:
Dispatch serves `/metrics` on its HTTP port, and the manifest sets no `DISPATCH_METRICS_ADDR`,
which no settings row reads and `envoy-dispatch config check` refuses.

### Prerequisites

- **A namespace.** `--namespace` names it on every subcommand. There is no default: a Legion pod's
  own namespace is `builds`. Every `kubectl` call names the namespace.
- **These rights in the namespace.** Check each row with `kubectl -n <ns> auth can-i <verb>
  <resource>`:

  | Resource | Verbs | What `cluster.sh` does with it |
  | --- | --- | --- |
  | `configmaps` | `create`, `get`, `list`, `watch`, `patch`, `delete` | The lock, NATS's configuration, and the copy's token issuer's documents |
  | `secrets`, `services` | `create`, `get`, `list`, `watch`, `patch`, `delete` | The run's random credentials and Dispatch's minted identity token, and the copy's Services (all ClusterIP) |
  | `deployments.apps`, `statefulsets.apps` | `create`, `get`, `list`, `watch`, `patch`, `delete` | Dispatch, the listener, the token issuer and nats-box; Postgres and NATS. `kubectl rollout status` watches them. |
  | `deployments.apps/scale`, `statefulsets.apps/scale` | `patch` | `kubectl scale` in each reset, and of NATS in `open-docs --nats-down` |
  | `pods` | `create`, `get`, `list`, `watch`, `delete` | The runner pod; `kubectl wait`; the pod lookups of the sampler and the crash check, and `roll`'s watch |
  | `pods/exec` | `create` | `psql` and `pg_restore` in Postgres (and the replay's dump streamed into it), the `nats` CLI in nats-box, Dispatch's `/healthz`, `cpu.max` and its identity check at the listener, the sampler's cgroup reads, `kubectl cp` and the replay's bundle into the runner, `loadgen`, `envoy-dispatch stored-order` and `browsertype` in the runner, and `kubectl cp` and `loadgen open-docs` in the open-documents drive's pod |
  | `pods/log` | `get` | Each step's container logs |
  | `persistentvolumeclaims` | `get`, `list`, `delete` | `down` |
  | `jobs.batch` | `create`, `get`, `list`, `delete` | The open-documents drive's Job (Open documents, above), and `down` |
  | `replicasets.apps` | `get`, `list` | `down`'s listing of what is left |

  `down` names these kinds one by one. `kubectl get all` also lists kinds such as
  replicationcontrollers and daemonsets, which such a Role may not list, so it is refused.
- **The lock.** One copy runs in a namespace at a time. `up` creates the ConfigMap
  `dispatch-loadtest-lock` with six data keys: `holder-pod`, `holder-uid`, `issue`, `run`,
  `started` and `heartbeat`. `up` reads the uid and the issue from `POD_UID` and `LEGION_ISSUE`,
  which a Legion pod sets. The heartbeat changes every 60 s while the run is being driven: each
  command registers its pid and start time in `<run>/commands/`, and the heartbeat stops once
  none of them is the same live process any more and no hold (`all --keep-for`, `cluster.sh
  hold`) holds the run. A run whose command was killed without its
  EXIT trap (a SIGKILL, an OOM, an interrupted worker turn) thus leaves a lock that ages, and the
  run's next command starts the heartbeat again. The sampler stops with the heartbeat: once
  `heartbeat.pid` has named no live heartbeat of the run for 60 s, or the run directory is gone,
  it stops its `kubectl exec` reads, one for each container it samples, and exits, so a killed or torn-down run leaves neither
  open execs nor error lines appended to `cgroup.jsonl` every 5 s. While the lock exists, `up`
  refuses with exit
  status 2 and names the holder and the heartbeat's age. A heartbeat older than 15 min is stale,
  and `up` then names the holder's pod and issue, says to confirm with that issue's holder that
  the run is abandoned, and gives the `down` command that clears it (Clean up after a killed run,
  below).
  prove-loadtest's pod mode
  refuses to run while this ConfigMap exists, so its quota fill cannot starve a running copy. The
  name and the six keys are that contract: do not change them.
- **One PID namespace drives a run.** `up` records its PID namespace (`readlink
  /proc/self/ns/pid`) in `state.json` as `pid_ns`. A Legion pod runs each role in a PID namespace
  of its own over one `LOADTEST_CLUSTER_ROOT`, so the pids one role recorded (the run's command
  files, the daemons' pidfiles) name nothing in another. Every subcommand but `status` and `down`
  is refused from another PID namespace, before it registers a command or starts a daemon, naming
  the recorded namespace, the holder pod and the issue: only the role that ran `up` drives that
  run, and another role runs a copy of its own in another namespace. `down` still deletes the
  run's objects and the lock; it says that it cannot stop daemons it cannot see, which stop on
  their own (the heartbeat once the lock is gone, the sampler once that heartbeat is). A
  `state.json` from before `pid_ns` is not checked.
- **The quota.** The copy at the 16-vCPU tier requests 47.25 CPUs, 121.31Gi of memory with
  Dispatch at the default `up --dispatch-memory 32Gi` (89.31Gi besides Dispatch's), 14.5Gi of
  ephemeral storage, 9 pods, 9 Services, and 4 claims on `--storage-class`: NATS's three of 20Gi
  (60Gi) and Postgres's data volume, `up --pg-volume` (default `100Gi`), 160Gi in all. The
  namespace's quota allows `requests.storage` 300Gi over 10 claims, so `up` refuses a
  `--pg-volume` above 240Gi. At the
  4-vCPU tier (`db-size 4 15Gi`) Postgres requests 12 CPUs and 45Gi less, on the same claim.
  Each Dispatch replica after the first (`up --dispatch-replicas`) adds a pod of 16.05 CPUs, the `--dispatch-memory` and 64Mi, and 2.25Gi of ephemeral storage.
  The open-documents drive's Job adds 4 CPUs, 8Gi of memory, 5Gi of ephemeral storage and one pod while it runs (Open documents, above).
  No Service is a LoadBalancer or a NodePort, and no pod has a priority class.
- **The tools on the worker's `PATH`:** `kubectl`, `jq`, `curl`, `gh`, `go`, `git` (`up`'s
  stored-order checker and `--browsertype-commit`), `python3` 3.9 or later (`up
  --stored-order-source`, whose overlay reads the selected tree's Go module path), `setsid`,
  `timeout`, `tar`, `gzip` and `base64` (the stored-order evidence), `sha256sum`, `uv`
  (collect's zstd compression) and `dispatch` (only for `--upload-issue`). `gh` must read the
  deployment repository that `--production-repo` names: `up` reads its main's `dispatch/database.go`
  (`databaseVersion`) and `dispatch/Pulumi.prod.yaml` (`<project>:listenerImage`).
- **For the replay:** `LOADTEST_REPLAY_ISSUE`, the issue the parts are file artifacts of (the
  manifest names none), and `DISPATCH_URL` and `DISPATCH_TOKEN_FILE` (a token that may read that
  issue's artifacts), from which `replay-prepare` downloads the parts, as
  `stack.sh replay-get` does. The copy's pods never reach production: the worker downloads, and
  pushes into the copy.
- **An image of the commit** (An image for a commit, below).
- **For the stored-order check:** the `--dispatch-commit` in this checkout's git store (`jj git
  fetch` fills it), and, when its tree has no `packages/envoy/cmd/dispatch/storedorder.go`, a
  `--stored-order-source` there too (The stored-order check, below).
- **For browser typing:** the `--browsertype-commit` in this checkout's git store, with
  `packages/envoy/loadtest/browsertype` in its tree (Browser typing, below).
- **Prebuilt binaries, to keep builds off the worker pod:** `up` builds loadgen (`./loadtest`),
  the stored-order checker (a static `envoy-dispatch`), and `fixturebuckets` (which provisions
  the copy's NATS). Set `LOADTEST_CLUSTER_LOADGEN`, `LOADTEST_CLUSTER_CHECKER`, or
  `LOADTEST_CLUSTER_FIXTUREBUCKETS`, respectively, to a static binary built elsewhere, such as
  in a cluster Job. `up` copies each named binary instead of building it. Before it creates
  anything, `up` refuses a nonempty value that does not name an executable regular file and
  tells you to build the binary first or unset the variable to build it on the worker.
  `up` also refuses a `LOADTEST_CLUSTER_LOADGEN` whose `oidc-mint -h` lists no
  `-sub <subject>=<file>` (Dispatch's identity at the copy's listener, below), as it refuses a built one.
  `up` does not check its `seed-finish`: each of the two older kinds of `loadgen` that Before and after across commits, above, names can make `cluster.sh seed` fail after everything else is written.
  `LOADTEST_CLUSTER_CHECKER` must be built from the tree the checker would be built from (The
  stored-order check, below); `state.json`'s `stored_order` records `prebuilt: true`, since the
  caller vouches for that tree. `redeploy` with `LOADTEST_CLUSTER_CHECKER` set installs that file
  as the checker of the commit it deploys, so the steps after it check with that commit's
  renderer (`renderer_matches` true).

### Dispatch's identity at the copy's listener

The listener takes a send's role mark from Dispatch's verified principal alone
(`ENVOY_DISPATCH_PRINCIPAL`), and the replay's role-routed issues need that mark. It verifies
Dispatch's identity token against the issuer it discovers (`ENVOY_OIDC_ISSUER`). A listener that
cannot read that issuer's discovery document takes no mark from Dispatch: an older one exits, and
a newer one starts and answers that issuer's tokens 503 until it can read it. The
namespace's NetworkPolicy lets the copy's pods reach each other and DNS and nothing else, so the
cluster's own token issuer is out of their reach. The copy has an issuer of its own instead:

- `loadgen oidc-mint -issuer <url> -audience <aud> -lifetime <duration> -sub <subject>=<file>
  [-sub <subject>=<file>]...` generates one P-256 key, writes one ES256 token of it for each
  `-sub` to that `-sub`'s file (mode 600), and prints the key's public half, `{"kid", "x", "y"}`.
  A subject is `system:serviceaccount:<namespace>:<name>`, the shape the listener's
  `ENVOY_OIDC_ACCOUNTS` lists. The private key stays in that process's memory and is never
  written, so one call mints every token a run needs. `up` names one subject, Dispatch's: `iss`
  `http://oidc-issuer.<namespace>.svc:8080`, `sub` `system:serviceaccount:<namespace>:default`
  (the listener's `ENVOY_DISPATCH_PRINCIPAL` and `ENVOY_OIDC_ACCOUNTS`), `aud`
  `envoy-listener-loadtest` (`ENVOY_OIDC_AUDIENCE`), living 168 h, longer than any run (the runner
  pod ends 12 h after `up` creates it). `state.json` keeps the issuer (`oidc_issuer`), the key's
  public half (`oidc_key`) and the token (`secrets.account_token`). The mint runs once the lock is
  taken, so `up` builds loadgen (or copies `LOADTEST_CLUSTER_LOADGEN`) before it takes the lock and
  refuses, with nothing created, one whose `oidc-mint -h` lists no `-sub <subject>=<file>` (a
  loadgen from before `oidc-mint`).
- `manifests/oidc-issuer.yaml` serves the discovery document and the key set inside the
  namespace: a ConfigMap of the two documents, served by socat (the pprof sidecar's image) through
  a short script, behind the Service `oidc-issuer`. `up` starts it before the listener. A render
  takes this namespace's exact issuer URL alone, so no other namespace's issuer is ever rendered.
- `manifests/dispatch.yaml` mounts the token from the run's Secret as Dispatch's
  `ENVOY_ACCOUNT_TOKEN_FILE`, where production's Dispatch has the kubelet's projected token.
- Once Dispatch is up, `up` checks the whole chain from Dispatch's container. On the token's file it
  sends a send that names no target and is marked with the role `-identity-probe`, which no claim
  can name, so every answer is a refusal and nothing is written. A listener that reads role marks
  (from #4387 on) answers 400 naming the role only after it takes the mark from Dispatch's verified
  principal. A build from before role marks answers 400 naming the missing target: it admitted the
  token, and the replay's role-routed sends reach their targets unmarked. The send goes through the
  listener's Service, which sends nothing to a pod whose readiness fails, and a listener with the
  delivery lease fails it while it starts: its `/healthz` answers `503 starting` until NATS is
  connected, its webhook and `/v1` routes are open, its receive loop has started, its interest and
  session copies have each read their bucket, which may come after `/v1` opens, and it has held the
  lease once or seen another holder's record advance. With fresh consumer names it also waits for an
  admitted selection. So a 503 is a listener that cannot
  read its issuer, or a listener build without the delivery lease still starting: its `/healthz`
  answers 200 `starting` before its `/v1` opens, so it is Ready while `/v1` answers `503 service
  starting`. `up` sends again every 3 s for 120 s, and a 503 that lasts the 120 s stops it.
  A send that did not run (an API server error, kubectl's own time-out, curl's exit 7 or 28) is made
  again the same way. Any other answer stops `up` and names it: 401 is a token the listener did not
  verify, 403 is another principal. A listener whose Deployment names no
  `ENVOY_DISPATCH_PRINCIPAL` takes a send's source dispatch from no one, so it refuses every send
  Dispatch makes, and Dispatch sends no direct message through its send route; a message to a
  session that no store of the listener knows still goes, since Dispatch publishes it on the
  session's subject itself (`queueForUnknownSession`). `up` stops there, naming the setting and
  why, and makes no send.
- A run that a `cluster.sh` from before this issuer started keeps the cluster's https issuer in its
  `state.json`, and no `oidc_key` or account token, so its manifests no longer render. `db-size` and
  `redeploy` refuse it before they change anything; take it `down` and start it `up` again.

### The one command

```bash
packages/envoy/loadtest/cluster/cluster.sh all --namespace loadtest --storage-class premium-rwo \
  --dispatch-commit <sha> --pg-major <n> --production-repo <owner/repo> \
  --profile full
```

`<owner/repo>` is the deployment repository. `all` runs `up`, `seed`, the series (1x, 2x, 3x, 5x,
7x, 10x, then the control `10x-reads`), the refinement (profile `full` only), the hour
`10x-hour`, `replay-prepare` and the replay `r16`, `db-size 4 15Gi`, the step `1x-db4`, the replay
`r4`, `collect` and `down`. It packs each phase when the phase ends (the phase `replay` after each
replay). A manifest whose seed is null, or whose seed check failed, skips the replay phases:
`all` prints one line for each (`skipped phase replay-prepare: …`, `… replay r16: …`, `… replay
r4: …`) and goes on.
A replay-prepare that fails skips both replays the same way.
The default manifest's seed is at migration 114, below the retired creators in current builds, so `all` skips both `r16` and `r4` before downloading or restoring it.
Use `--manifest` with the manifest of a dump prepared by **Finishing the seed's one-time fills** above to run those replays.
Any exit runs `down`, unless `--keep`, which instead holds the run for `--keep-for` (default 2h).
A full run takes hours: start it with `setsid`, with its output in a file.
`all` runs no browser typing, so its curves and replays are the load alone; the typing runs (for
INFRA-514: `replay r16-typing`, `replay r4-typing` and `step 10x-typing 10`, each with `--typing`)
run on a copy that `up --browsertype-commit` (or `all --browsertype-commit --keep`) left up, whose
hold `cluster.sh hold --namespace <ns> --for <duration>` extends while you type them
(Browser typing, below).

| Flag | What it sets |
| --- | --- |
| `--namespace` | The namespace of the copy. Required. |
| `--storage-class` | The storage class of the Postgres and NATS claims. Required. For GKE: `premium-rwo`. |
| `--dispatch-commit` | The full 40-hex commit whose envoy image Dispatch runs. Required. |
| `--pg-major` | `16` or `18`. Required. It must equal production's major (`databaseVersion` in the deployment repository), else `up` refuses and names both. |
| `--production-repo` | The deployment repository, `owner/repo`. Required. |
| `--pg-volume` | The size of the Postgres data volume, a whole number of Gi (`100Gi`). Default `100Gi`. `up` refuses more than `240Gi`, which is what the namespace's quota leaves beside NATS's three 20Gi claims. `db-size` keeps the claim, so one run has one volume size. |
| `--dispatch-memory` | Dispatch's memory request and limit, a whole number of Gi from 1 to 96 (`21Gi`). Default `32Gi`. `up` refuses any other value. `state.json` keeps it as `dispatch_memory`, and `redeploy` renders Dispatch with it. |
| `--dispatch-replicas` | How many Dispatch pods the copy runs, 1 to 9. Default 1. `state.json` keeps it as `dispatch_replicas`, and every later start of Dispatch uses it. `all` does not take it. `step`, `series`, `soak` and `replay` run on one replica alone and refuse a copy with more: they read Dispatch's profiles and `/metrics` through a Service, which picks a pod for each connection. `open-docs` runs on several. |
| `--listener-image` | The listener's image. Default: production's `listenerImage` from the deployment repository. |
| `--stored-order-source` | The full 40-hex commit whose INFRA-707 files (`internal/dispatch/docs/storedorder.go`, `cmd/dispatch/storedorder.go`) and `stored-order` registration are added to the `--dispatch-commit` tree to build the stored-order checker (The stored-order check, below). Required when that tree has no `cmd/dispatch/storedorder.go`; refused when it has one. For INFRA-598's 9b92ac14: INFRA-707's head. |
| `--stored-order-checker-commit` | The escape: the full 40-hex commit the stored-order checker is built from wholly, in place of the `--dispatch-commit` tree. `up` warns that its renderer may differ from Dispatch's and records `renderer_matches: false`. Refused beside `--stored-order-source`. |
| `--browsertype-commit` | The full 40-hex commit whose INFRA-707 `browsertype` types into documents for `step --typing` and `replay --typing` (Browser typing, below). Optional: without it, `--typing` is refused. `all` itself runs no typing. |
| `--profile` | `quick` or `full` (Profiles, below). Required. |
| `--manifest` | The replay's manifest. Default: the committed `replay-2026-10-26.json`. |
| `--upload-issue` | A Dispatch issue key. Each phase's tar parts go to that issue with `dispatch artifact`. |
| `--keep` | No `down` at the end or on a failure. The run stays up for debugging, held for `--keep-for`. |
| `--keep-for` | How long `--keep` holds the run: a duration (`90s`, `30m`, `2h`). Default `2h`, and valid only with `--keep`. Until the hold expires the heartbeat renews the lock with no command of the run running, so no other worker's `up` calls it stale; `cluster.sh hold` extends it. |

### Subcommands

Each subcommand needs `--namespace`. After `up`, a subcommand finds its run from the lock's `run`
key, or from `--run <id>`. A `--run` that names a run other than the one the lock names is
refused, naming both: the copy answers to fixed names (the pods `runner` and `postgres-0`, the
deployments `dispatch` and `listener`), so they all reach the run the lock names, and a command
of the other run would stop, scale or clear that run's copy. Three subcommands take such a
`--run`: `status`, which reads; `collect`, which reads the run's directory on this pod and
reaches no pod of the copy; and `down`, whose deletes are scoped to one run's label. Which paths
read the lock before they write into, kill in or remove from the copy's pods, and which are
exempt, is one list, in `cluster.sh`'s header. A `kubectl exec` that
only reads (a `psql` query, a nats-box listing,
a file read in the runner or a container) and fails on a transient API server error (`error
dialing backend`, as in `Error from server: error dialing backend: dial timeout, backstop`, or a
refused or reset connection to the API server) is retried once, 5 s later, with one line saying
so. A write (`drop database`, a `kubectl cp`, a start in the runner) is never retried.

No credential of the copy is an argument of anything, on this pod or in the runner, where every
argument of every process is readable by every user of the machine (`/proc/<pid>/cmdline`). `up`
makes the copy's four secrets (the Postgres password, the two tokens, the signing key) and gives
each to the `jq` that writes `state.json` as a file it reads (`--rawfile` from a pipe), never as
a value; each manifest takes them through `sed`'s standard input. Each `loadgen` job that reads
the Dispatch agent token, the listener token or the Postgres URL with its password — `seed`,
`seed-refs` and `seed-finish`, a step's and a replay's `loadgen run`, and `replay-checksum` —
gets them on the standard input of the `kubectl exec` that starts it. The
runner's `sh` writes them into `/work/secrets/<job>.<random>`, a directory of mode 700 that one
start alone claims (its `mkdir` fails on one that is there, and then nothing is written, removed
or started), each in a file of mode 600, and `loadgen` is given `-token-file`,
`-listener-token-file` and `-pg-file` (The guard, above). The `sh` that waits on the job removes
the directory once the job has ended, however it ended, and on a `HUP` or `TERM` of its own
(a detached job's shell ignores `INT`, as `sh` does in every background job, so an `INT` leaves
it running with its job), so no credential outlives the job that read it, and two starts of one
job name never share a directory. Browser typing is given none.

| Subcommand | What it does |
| --- | --- |
| `up <up's flags>` | Refuses, before it creates anything, a commit with no image, a `--pg-major` other than production's, a `--pg-volume` that is not a whole number of Gi or is above 240Gi, a `--dispatch-memory` that is not a whole number of Gi from 1 to 96, a session id that is not a Kubernetes label value (Running on a cluster copy, above), an image tag that does not resolve to a digest, stored-order flags it cannot build the checker from (The stored-order check, below: a `--dispatch-commit` the git store does not hold; a tree without `cmd/dispatch/storedorder.go` and no `--stored-order-source`, or one with it and a `--stored-order-source`; a source or checker commit the git store does not hold or whose tree lacks INFRA-707's files or registration), an overlay whose subcommand table lacks the registration's anchor, a checker that does not compile (naming the dispatch commit, the source commit and the compiler's first error), and a `--browsertype-commit` that the git store does not hold, whose tree has no `loadtest/browsertype` or whose `browsertype` has no `-protect` or no `-person` flag (Browser typing, below). Refuses with exit status 2 while the lock exists. Then takes the lock, installs the copy (Dispatch with the memory request and limit of `--dispatch-memory`, which `state.json` keeps as `dispatch_memory`), builds `loadgen` and (with `--browsertype-commit`) `browsertype`, starts the heartbeat and the sampler, and prints each container's requests and limits and the size of the Postgres data volume. |
| `seed` | `loadgen seed` from the runner through Dispatch's Service, then `loadgen seed-finish`. Then it stops Dispatch and the listener and renames the database to the template `dispatch_seed`. |
| `step NAME FACTOR [--duration 10m \| --schedule F1x:D1,F2x:D2,...] [--reads-only] [--typing [--typing-peers 2] [--typing-rate 5] [--typing-docs 20]] [--open-docs M]` | The reset, the Postgres data volume read (The Postgres data volume, below), then one `loadgen run` at FACTOR × (4 events/s, 60 requests/s) with the `series-sessions` count, then the crash check, the stored-order check, `cgroup-merge` and `tables`. The run is given `-heap-samples`, so its samples carry the heap the curves and the trend show (Resources, above); a `replay` step is not. FACTOR can be fractional (`8.5`). `--schedule` hands `loadgen run` its `-schedule` (Recovery, above): each segment's factor multiplies FACTOR's rates, the window is the segments' total, so it is refused beside `--duration`, and `summary.json` carries the recovery after the last drop (`step recovery 1 --schedule 0.5x:60s,10x:60s,0.5x:120s`). `--reads-only` sends 0 events, and is refused with `--typing`. Postgres's write-out counters go into `pg-stats-before.json` and `pg-stats-after.json`. `--typing` adds browser typing (below), into the documents `loadgen plan-docs` says the step's own writes plan the most versions for. `--open-docs M` runs the open-documents drive at multiple M beside the load, and judges it (Open documents, above). |
| `series [--duration 10m]` | 1x, 2x, 3x, 5x, 7x, 10x and `10x-reads`, then the refinement (below). |
| `soak [--duration 60m]` | The step `10x-hour`. |
| `db-size CPU MEMORY` | Postgres at the Cloud SQL tier of CPU and MEMORY (for example `4 15Gi`), restarted on the same claim. Postgres's `cpu.max` must then read the new limit. |
| `redeploy --dispatch-commit SHA` | Dispatch on the image of another commit, then a reset. Before changing the copy, it checks the actual seed ledger against SHA's migration files in this checkout's git store; SHA must be available there. A before-and-after pair runs on one compatible seed. Keep the same image until the copy's seed has ended and its template exists; if the image changes before then, start again with empty databases. |
| `roll --dispatch-commit SHA` | Dispatch on the image of another commit while the copy runs, on the same database: one pod stops, its successor is ready for 60 s, then the next stops (`maxSurge: 0`, `maxUnavailable: 1`). With `--dispatch-replicas 2` or more, both builds so serve together; with 1, Dispatch is away while its pod is replaced. `redeploy` stops every pod first and resets the database. The crash check of the step that a roll happens in accepts a pod that the roll removed, unless a container of it crashed: `roll` watches each pod it replaces until its removal, and exits 1 where the watch missed one, whose replacement that crash check then fails. Let a roll end before its step does. A SHA that already runs replaces every pod too. |
| `replay-prepare [--manifest FILE] [--from-dir DIR]` | The replay's template `dispatch_replay` (The replay on the copy, below). It refuses, before it touches the copy, a manifest whose seed is null or whose seed check failed. Before downloading or restoring, it refuses a seed migration below a retired fill creator held by the build under test. Before starting Dispatch it checks the actual ledger. |
| `replay NAME [--from 0] [--to 39m] [--typing [--typing-peers 2] [--typing-rate 5] [--typing-docs 20]] [--open-docs M]` | One replay step from `dispatch_replay` (refused without it) over the sub-window FROM to TO after 22:55, with the same Postgres data volume guard as a step (below), then the step's after-work and `loadgen codepaths` beside the outage. `--typing` adds browser typing (below). `--open-docs M` runs the open-documents drive at multiple M beside the replay, its issues in the project of the replay bundle's `state.json`, and judges it (Open documents, above). |
| `open-docs NAME --multiple M [--warmup 5m] [--duration 1h] [--updates-per-minute 1] [--markers] [--nats-down DURATION \| --count-notifications]` | The open-documents drive alone, into `steps/NAME` (Open documents, above): the reset, a container snapshot, `loadgen open-docs` in the drive's Job at M × the reading's documents in the project `LGD`, a second snapshot and the crash check, then on this pod `loadgen open-docs-series` and `loadgen open-docs-judge` against the target M × 35. It needs `seed` first. It exits 0 where the judge passes and the step has no `step-failed.json`, else 1. It refuses, before it touches the copy, an M that is not a whole number from 1 to 100, a `--warmup` that is not 0 or a whole number of s, m or h, a `--duration` that is not a whole number of them, an `--updates-per-minute` not above 0, a step directory that exists, and a pod whose metadata server names no GCP project. |
| `collect [--upload-issue KEY]` | The cross-step outputs, with every step in the order the steps ran (`meta.json` `start`): `STORED-ORDER.md` (with each step's typing), `TABLES.md`, `loadgen curves` into `curves/` over every step but the phase `replay`'s, those that ran browser typing and those the open-documents drive ran in (the phase `open-docs`, and each step with an `open-docs.json`), and `loadgen codepaths` in each step directory that holds `summary.json` (a replay step's with the flags `replay` gives it). Then it packs each phase and the phase `results`. A failed command is reported, the rest still runs, and `collect` exits with status 1. |
| `status` | The lock, the run, its PID namespace when it is not this one, its hold, its heartbeat and sampler, and its pods. It runs from any PID namespace. |
| `down [--run ID]` | Removes the run's hold, stops the heartbeat and the sampler, deletes everything labelled with the run id (the claims, the Secrets and the lock too), waits until nothing of the run is left, and prints that listing. It removes the lock of another run only when `--run` names that run. It runs from any PID namespace: a run another one started keeps its daemons, which `down` says and which then stop on their own. |
| `hold [--for DURATION]` | Holds the run that is up for DURATION (default `2h`), starting its heartbeat and sampler again when they stopped. While the hold lasts the heartbeat renews the lock with no command of the run running, so the copy keeps its seed for the steps and replays you type by hand. Each call sets the hold afresh, so it extends one. Refused when no run is up. |
| `all <up's flags> --profile quick\|full [--manifest FILE] [--upload-issue KEY] [--keep [--keep-for DURATION]]` | The one command (above). |

**The refinement** (profile `full`, and `series`): `loadgen curves` over the steps of the series
and of the refinement writes `refine.txt`. Each line is one factor at which a refinement step
narrows a knee's bracket. `cluster.sh` runs each factor F as the step `<F>x` (for example `8.5x`)
for the grid's duration, then runs `curves` again. It stops when `refine.txt` is empty. `curves`
gives at most two refinement steps per knee.

### The Postgres data volume

The copy's Postgres keeps its data, its WAL among it, on one claim of `up --pg-volume` (default
`100Gi`) on `--storage-class`, mounted at `/var/lib/postgresql/copy` with `PGDATA` under it.
`db-size` renders the StatefulSet again and keeps that claim, so one run has one volume size.

A full volume is not a slow step but a lost one: on a 20Gi volume, a replay with browser typing
on the reference seed filled it mid-run, and Postgres crash-looped with `FATAL: could not write
to file "pg_wal/xlogtemp.49": No space left on device`, so the step's stored-order check could
not even connect. So every step and every replay guards the volume with `df -B1
--output=size,used,avail` of that mount in the Postgres pod:

- After its reset and before any load. With less than `15%` of the volume free
  (`LOADTEST_PG_DISK_MIN_FREE_PCT`, a whole percent from 1 to 99, overrides it), the step sends no
  load: it is a failed step (`step-failed.json` kind `pg_disk`) whose one message names the
  volume's size, what is used, what is free, the threshold and `--pg-volume`. The series goes on
  and shows the failed row.
- Every 30 s while `loadgen run` runs. The first reading under the threshold stops that runner job
  and the step's browser typing and records the same failed step with the reading, so Postgres
  never reaches a full volume with load still arriving. The step's after-work (the copy back, the
  crash check, the stored-order check, `cgroup-merge`, `tables`) still runs. A watcher whose step
  is gone stops at its next reading, recording nothing and stopping no job: a step killed outright
  runs neither its stop nor its `EXIT` trap, and step names, job names and pods repeat across
  runs, so a watcher left behind would mark a dead step failed and stop a later run's job of the
  same name.
- When the load ends.

Each step and replay writes `<step>/pg-disk.json` from those readings (Output files, below). A
read that failed is a sample with `error` and no number, and is never 0: it is no measurement, so
it never refuses a step by itself.

### The replay on the copy

The replay (The replay, above) runs on INFRA-639's pieces: the manifest `replay-2026-10-26.json`,
its bundle and seed dump parts on dispatch://INFRA-639, and `loadgen run -source replay`.

**`replay-prepare`** (once per run) refuses, before it touches the copy, a manifest whose `seed`
is null (it says that INFRA-639's seed is not uploaded yet), a seed whose check failed:
`check.passed` not true, or `version_size_mismatches` or `anchors_outside_logged_block` not 0
(INFRA-514's architect requires both counts to be 0), and an unset `LOADTEST_REPLAY_ISSUE`, which
names the issue the parts are file artifacts of, since the manifest names none (`--from-dir`
included). Before downloading or restoring, it refuses a seed whose manifest migration is below a retired fill creator held by `--dispatch-commit`.
Once restored, the seed's actual `schema_migrations` ledger must contain those creators, including any below its maximum.
On the worker, it gets the parts under
`<run>/replay/` with `stack.sh replay-get`'s own code (common.sh `replay_get_bundle` and
`replay_fetch_parts`): each part's sha256 against the manifest, downloaded from `DISPATCH_URL` or
copied from `--from-dir`; the joined bundle parts against `tar_zst_sha256`, unpacked and checked by
`loadgen replay-verify-bundle`; the joined seed parts against `dump_sha256`. In the copy: Dispatch
and the listener to 0; a fresh database `dispatch`; the dump streamed into the Postgres pod (on
its claim, its sha256 checked there) and `pg_restore --no-owner --no-privileges -j 8` into it,
which must give the manifest's migration; a seed that holds `loadtest.replay_ids` and no
`public.loadtest_replay_ids` gets its id map and anchors moved into `public` as
`public.loadtest_replay_ids` and `public.loadtest_replay_anchors`, the names
`loadgen run -source replay` reads, in one transaction that drops the schema `loadtest` too
unless it holds anything else, with one note naming them — because INFRA-639's seed dump is older
than this tool's move of its tables into `public` (The spec loop's seed, above;
dispatch://INFRA-988) and holds them as `loadtest.replay_ids` and `loadtest.replay_anchors`,
on which the replay stops at once (a seed with the `public` names is left as it is); NATS
purged, the listener, then Dispatch at
`--dispatch-commit`, which migrates the seed forward (`/healthz` within 1,800 s, its
`schema_version` kept); the block-index backfill tables, those that exist, empty
(`document_block_versions` with a null version, `block_grammar_owed`; at most 3,600 s); the quiet
check from the sampler's reads of Dispatch's container (below 0.05 cores over 30 s, at most
900 s); Dispatch and the listener to 0; `vacuum analyze`; `loadgen replay-checksum` from the
runner; the rename to the template `dispatch_replay`. A template of the same seed dump is reused
when its actual migration-ledger check passes, and otherwise `replay-prepare` stops and changes
nothing in the copy.

**`replay NAME`** resets as each step does, but from `dispatch_replay`, and reads
`loadgen replay-checksum` of the new database before Dispatch starts (`reset.json` `checksum`).
It copies the bundle into the runner (`/work/bundle`, checked again there), and writes the two
files `loadgen run` reads for the replay's inputs under the runner's `LOADTEST_ROOT=/work/root`:
`replay/last-reset.json` (`seed_dump_sha256`, so `inputs.seed_dump_sha256` is the dump's) and
`bin/envoy-dispatch.json` (`dispatch_commit`, so `inputs.dispatch_commit` is the commit's). It
sets `LOADTEST_GOMAXPROCS` to Dispatch's container CPU limit, rounded up, so
`inputs.gomaxprocs` is Dispatch's. Then, detached in the runner:

```bash
/work/loadgen run -allow-foreign -source replay -events 0 -requests 0 -replay-inputs /work/bundle \
  -replay-rate 1 -replay-from <from> -replay-to <to> -rng-seed 1 -warmup 30s \
  -copy-meta ... <every endpoint flag>
```

The reads, their mix, the upload share and the roster are INFRA-639's defaults. After it: the
step's after-work (the copy back, the crash check, the stored-order check, `cgroup-merge`,
`tables`), then `loadgen codepaths -heap-start heap-start.pprof -heap-end heap-end.pprof
-outage-cores 11.1,13.8 -outage-memory 13.8 -residual-notes <run>/replay-residual.md
-window-offset <from>`, where `<run>/replay-residual.md` is `cluster/replay-residual.md` followed
by two lines from the manifest's seed check: the anchors by placement rule, with the share placed
on the nearest surviving block, and the versions whose size change has its sign flipped (`not
recorded` for a count the check does not give).

**`cgroup-merge` fills the replay block** of `summary.json`, whose CPU fields a foreign run leaves
null (`cpu_source` `none`), from the `dispatch` role's samples: `cpu_source` `cgroup`;
`dispatch_cpu_s` (the role's `cpu_s` over the window, which `window_s` then holds);
`idle_cores_before` (the 30 s before `window_start`); `cores_full_rate` and
`cores_full_rate_idle_corrected` by the formulas above with `inputs.rate_factor`; `drain_cpu_s`
(from `window_end` to `meta.json` `end`, at most 300 s); and `saturated` and `saturated_reasons`:
`loadgen run`'s `timeouts` and `inflight_at_end` reasons stay, and `dispatch_cpu` is added when the
5 s cores reach 0.9 × the Dispatch container's CPU limit in at least 10% of the window's sample
intervals. A figure the samples cannot give stays `null`, never 0: the window's needs the role's
`cpu_s`, the idle and drain spans need good reads on both sides with no gap over 30 s. A re-run
gives the same block, and the rest of `summary.json` keeps its bytes. A block with `cpu_source`
`proc` (the local stack) is left as it is.

`all` runs `replay r16` on the 16 vCPU database after the hour, and `replay r4` on the 4 vCPU
database after `1x-db4`, both over 0 to 5 min under `quick` and 0 to 39 min under `full`, at
F = 1. The replay steps are the phase `replay`. `curves` leaves them out: they are not points of
the scaling curves.

#### Repairing an old dump's default assignee

When finishing an old dump on a release that still runs the fills, migration `20261111210103_projects_default_assignee_not_null` can refuse projects with no default assignee.
The replay driver does not repair those projects or restart a failed pod.
On a disposable restored copy, after migration `0116_project_default_assignee` has added the column, choose the intended assignee, or use the first signed-in person for the replay fixture:

```sql
update projects set default_assignee = (select lower(email) from people order by email limit 1) where default_assignee is null;
```

The `people` table must hold that person.
Restart the release that still runs the fills and follow **Finishing the seed's one-time fills** above before making the usable dump.

### The stored-order check

The check is INFRA-707's correctness oracle, `envoy-dispatch stored-order`
([INFRA-707](dispatch://INFRA-707)). For each document, it folds the stored updates in version
order and compares the result with every stored class and every version's markdown. It reads
only, in read-only transactions, and runs no migration. Each step and each replay runs it, so
every spec that the load wrote is checked after its runs.

The checker must render markdown as the Dispatch under test does: a checker with another
renderer reports renderer skew as a mismatch (on replay r16 of 9b92ac14, a checker built from
ac29b1a9, which has #2272's table rendering of a pipe in inline code, reported one such
document). So `up` builds the checker from `--dispatch-commit`'s own tree: `git archive <sha>
packages/envoy` from this checkout's git store, then `CGO_ENABLED=0 GOWORK=off go build
./cmd/dispatch` in a scratch directory, before it takes the lock, then into
`<run>/envoy-dispatch`. The runner gets the binary as `/work/envoy-dispatch` only when its sha256
differs there, as with `loadgen`.

A dispatch tree older than the command (INFRA-598's 9b92ac14 has no `stored-order`) needs
`--stored-order-source <sha>`, which `up` refuses for a tree that has the command. The overlay is
applied to the scratch copy only: it copies that commit's
`packages/envoy/internal/dispatch/docs/storedorder.go` and
`packages/envoy/cmd/dispatch/storedorder.go` into it, and inserts that commit's `stored-order`
entry of the subcommand table (`packages/envoy/cmd/dispatch/subcommands.go`, from its
`{"stored-order", func(` line to the `}},` that closes it) on the line after the dispatch tree's
table opener `var subcommands = []subcommand{`. `up` refuses a source without that entry, a source
whose copied file is a link or no regular file, and a dispatch table that holds the opener on
other than exactly one line, naming the anchor. For 9b92ac14 with INFRA-707's head, nothing else
is needed: the build compiles, and the binary's `stored-order` without `DATABASE_URL` answers
`stored-order: DATABASE_URL is required`.

The escape `--stored-order-checker-commit <sha>` builds the checker wholly from another commit
whose tree has the command. `up` warns that its renderer may differ from Dispatch's, so a mismatch
it reports may be renderer skew, and records `renderer_matches: false`. It is refused beside
`--stored-order-source`, and when it names `--dispatch-commit` itself.

A checker that does not build is refused before `up` creates anything: `up` shows go's output,
then one line naming the dispatch commit, the source commit (or `none`) and the first error.
`state.json` `stored_order` records the checker: `dispatch_commit` (the commit it was built for),
`built_from` (the commit whose tree was built), `overlay_source` (or `null`), `overlay_files` (`[]`
without an overlay), `registration` (the file the overlay edited, or `null`), `renderer_matches`
(`true` but for the escape) and `sha256`, the binary's.

The check runs after the step's window, when `loadgen run` has finished and while Dispatch still
runs: before the next reset or scale-down, so the document rooms are still resident, as INFRA-707
asks. In the runner:

```bash
DATABASE_URL=<the copy's Postgres URL, the one Dispatch uses> \
  timeout 7200 /work/envoy-dispatch stored-order --since <meta.json window_start>
```

The bound is 7,200 s, and `LOADTEST_STORED_ORDER_SECONDS` (a whole number of seconds) overrides
it: a typed document carries thousands of stored updates, and at 10x with 20 typed documents the
old 1,800 s bound ran out after 976 of 1,000 documents (run `lt-20261029t115927-655c`).

A step that typed (Browser typing, below) is checked twice, both calls inside that one bound:

1. The typed documents alone, `stored-order --since <window_start> --artifact <id>` with one
   `--artifact` of each, into `stored-order-typed.txt` and `stored-order-typed.json` (the same
   fields as `stored-order.json`). It runs first, so INFRA-707's own documents have a result even
   when the run over every document then runs out of the bound.
2. The run over every document, with what is left of the bound, into `stored-order.txt` and
   `stored-order.json`. With nothing left, it does not run: its `exit` is `null` and
   `stored-order.txt` says the typed call used the whole bound.

The URL goes to the runner on the standard input of `kubectl exec`. It is on no command line and
in no recorded file. `--since` folds the rows and versions from before the window as the base,
without a check. Each call prints one line with the checker and its counts. Each step then
writes:

- `stored-order.txt`: the command's standard output and standard error. That is one line for each
  document, one line for each mismatch, and the summary line `stored-order: documents=N clean=N
  mismatched=N refused=N failed=N`, which INFRA-707's checker from eb0fe0be on ends with
  ` unchecked=N`: a document it compared no update and no version of, which it never counts as clean, and for which it exits 1 only where `--artifact` names it or no document was compared.
- `stored-order.json`: the checker's fields from `state.json` (`dispatch_commit`, `built_from`,
  `overlay_source`, `overlay_files`, `registration`, `renderer_matches` and `sha256`), `exit`,
  `since`, and `documents`, `clean`, `mismatched`, `refused`, `failed` and `unchecked`, from the
  last summary line; `unchecked` is `null` for a checker whose line has no such count.
  `STORED-ORDER.md` has an Unchecked column, and a Typed unchecked column for the typed call.
  `renderer_matches` is `false` too when `redeploy` moved Dispatch to another commit than
  the checker's `dispatch_commit` (`redeploy` warns so). A count is `null`, never 0, when there
  is no summary line. A run that takes longer than the bound is stopped: its `exit` is 124 and its
  counts are `null`. A step whose `meta.json` has no `window_start` does not run the command: its
  `exit` is `null`.
- `stored-order-typed.txt` and `stored-order-typed.json`: the same two files of the typed call,
  only for a step that typed.

`cluster.sh` prints one line with the checker (its commits and `renderer_matches`) and the counts.
Exit 0 means that every document it compared replays. Exit 1 (a mismatch, a refused document, or a read that
failed) is a correctness finding, not a failed step: the step goes on, and it writes no
`step-failed.json` reason. `collect` writes `<run>/STORED-ORDER.md`, which names the checker (the
dispatch commit, its own tree or the overlay's source commit and files or the escape's commit,
`renderer_matches` and the binary's sha256) and has one row for each step, in the order the
steps ran: `since`, the exit, the five counts (`not run` for a step with no `stored-order.json`),
the five Typed counts of the step's typed call (`stored-order-typed.json`, `none` for a step that
typed into no document), the step's `renderer_matches`, and Typing, the keystroke updates browser
typing sent during the step (`browsertype.json` `sent`), or `none` for a step without `--typing`
(Browser typing, below).

The next step's reset drops the database, and with it the rows behind a mismatch. So when
`stored-order.txt` names a document as mismatched or refused (its document line has
`mismatches` above 0 or a `refused=`, or a `version number=`, `class update=` or `pending
update=` line names it), the check exports that document's rows before the step ends, into
`<step>/stored-order-evidence/<artifact uuid>/`, as gzipped CSVs with a header line:

- From database `dispatch` at the step's end: one file per table, `artifacts.csv.gz` (`id`), `doc_checkpoints.csv.gz`, `artifact_versions.csv.gz` (by
  `number`) and `doc_updates.csv.gz` (by `version`, the `update` bytes as psql's hex), and
  `doc_snapshots.csv.gz` (by `name`), each the rows `artifact_id` names.
- `artifact_version_forms.csv.gz`: all form columns of those versions, joined to
  `artifact_versions` by `version_id`, filtered to the document and ordered by version `number`.
  This includes `schema_version` for whole versions as well as delta versions.
  It is exported only when database `dispatch` has `public.artifact_version_forms`.
  `artifact_versions.csv.gz` stays a raw dump of the stored version rows, not decoded text.
- `issue-events-in-window.csv.gz`: the events of the document or of its issue (`artifact_id` is
  the document, or `issue_key` is the document's issue) created at or after the step's
  `window_start`, by `seq`.
- `version-<n>.md`: the document text of each mismatched version, byte for byte, as Dispatch's
  accessor (`internal/dispatch/versions`) reads it from a whole or a delta row, when the version is
  a document. Only when the database has no `artifact_version_text` function does the export read
  the `markdown` column instead.
- `start-doc_checkpoints.csv.gz`, `start-artifact_versions.csv.gz`, `start-doc_updates.csv.gz` and
  `start-doc_snapshots.csv.gz`: the same tables from the template database the step was reset from
  (`template` in `reset.json`: `dispatch_seed` for a step, `dispatch_replay` for a replay), the
  document as it was before the step. Without a template in `reset.json`, they are not exported,
  and `error` names each.
- `start-artifact_version_forms.csv.gz`: the same form columns of the template's versions, only
  when a template is named and that database has `public.artifact_version_forms`.
  The export checks each database's table independently.
  An absent table omits its optional form CSV without an error; a failed or invalid table-presence
  read is an export error.

Each file is one `psql -c "set statement_timeout = '<s>s'" -c '\copy (select ...) to stdout with
csv header'` in the Postgres pod, streamed out through `kubectl exec`, so no file is left in the
pod; the statement timeout is what is left of the export's time, so a psql that outlives its
`kubectl exec` does not hold the template database that the next reset copies. A document that
failed to read (`error`) is not exported. `stored-order.json` `evidence` lists each document as
`{artifact, files: {<file>: <rows>}, versions: [<n>], error}`, with `error` only when a part
failed; a clean run's is `[]`. The export of one step stops after 600 s; a part that fails or runs
out of time is printed and named in `error`, and is never a step failure. The evidence holds
document text, which a replay recreates from a production bundle, so it stays in the run directory
on the worker pod: `collect` leaves it out of the tar parts and uploads nothing of it.

### Browser typing

INFRA-707's race is agent writes through the HTTP API against browsers typing into the same
document over its websocket room ([INFRA-707](dispatch://INFRA-707)). Without typing, a step's
documents get agent writes alone, and the stored-order check can only find what those writes
break. `step --typing` and `replay --typing` add the browsers: INFRA-707's `browsertype` connects
`--typing-peers` peers (default 2) to each of the step's `--typing-docs` documents (default 20)
and each types inside existing paragraph text at `--typing-rate` keystroke updates per second
(default 5), each peer a person of its own, while `loadgen run` sends the step's own writes. The
curves run without it: `all` runs no typing, and `collect` leaves a step that typed out of
`curves/` (a replay is left out anyway), so typing never moves a knee. The steps that type are
the caller's: for INFRA-514, the two replays and the step `10x-typing`, each named with
`-typing`.

`up --browsertype-commit <sha>` builds `browsertype` from that commit with the stored-order
check's build code, before it takes the lock: `git archive <sha> packages/envoy` from this
checkout's git store, then `CGO_ENABLED=0 GOWORK=off go build ./loadtest/browsertype` in a scratch
directory, moved into `<run>/browsertype` once the lock is taken. `state.json` `browsertype`
records the commit and the binary's sha256. The runner gets the binary as `/work/browsertype` only
when its sha256 differs there. Before it creates anything, `up` refuses, and names, a commit that
git does not have or whose tree has no `packages/envoy/loadtest/browsertype`, and, after the
build and still before the lock, a `browsertype` whose `-help` lists no `-protect` and one whose
`-help` lists no `-person`. A `--browsertype-commit` before INFRA-707's `67ac05a4` is refused for
that second reason: its driver connects with the copy's agent token, which Dispatch's document
room no longer admits (sjawhar/legion#2541), so its peers would type nothing. Give `67ac05a4` or
a later commit. `--typing`
on a run that `up` gave no `--browsertype-commit` is refused, naming the flag, before the step
touches anything.

`-protect` is what keeps typing from breaking the load. A load step's edits replace the spec's
`Revision token r<N>` and its uploads read it. A browser that types into that paragraph changes the
token, and every later edit of the document fails `404 TARGET_NOT_FOUND` and every later upload
stops at its read: in run `lt-20261029t115927-655c`, with a driver that had no `-protect`, step
`10x-typing` lost 114 edits and 30 uploads that way, and its typed documents kept 0 to 5 versions.
`cluster.sh` passes `-protect 'Revision token'`, so no peer types into that paragraph. A replay's
edits find their logged text, which typing can change too: `r16-typing` and `r4-typing` of that run
lost 82 and 85 of 874 edits, against none without typing. `-protect` does not cover those, and a
replay with typing is not compared with the outage.

The documents are the ones the step writes most:

- A replay: the artifacts with the most agent writes in the bundle's `window.jsonl` over the
  replay's sub-window (`artifact.version` events that the replay sends: not a person's, which a
  browser made, and not a named version with no diff), among the documents of the bundle's
  `state.json`, mapped to the copy's ids through `public.loadtest_replay_ids` (kind `artifact`)
  of the reset database. Ties go by the logged id. A document the window creates has no copy id
  when the replay starts and is not typed into.
- A load step: the K documents `loadgen plan-docs` names (The load, above: `plan-docs`), those
  that the step's own in-window edits and uploads plan the most versions for, most first, ties by
  artifact id. `cluster.sh` runs it with the step's own flags, the ones it then gives `loadgen
  run`: `-seed <run>/seed.json -sessions <series-sessions> -top <K> -events <4 × factor> -warmup
  30s -duration <window> -rng-seed 1`. With `--schedule`, the window is the schedule's total and
  `cluster.sh` passes the same `-schedule` to `plan-docs` and `run`.
  When the Kth document has fewer than 10 planned
  versions, the versions INFRA-707's acceptance 2 needs of every typed document, one warning line
  names the count and the step runs on; `--reads-only` with `--typing` is refused, since a step
  with no agent write has nothing to rank its documents by.

The peers are people, not the copy's agent: Dispatch admits only the identity service's person
into a document room (sjawhar/legion#2541). Peer n of every document connects as the person
`browsertype-<n>`, named in the `X-Dispatch-User` header, which the copy's Dispatch reads a
person from and trusts (`manifests/dispatch.yaml`:
`DISPATCH_IDENTITY=header:X-Dispatch-User`, `DISPATCH_IDENTITY_HEADER_TRUSTED=1`). `browsertype`
is given no token of the copy: the people the header names are its peers, and all it is given of
the step is the document list under `/work/typing`, removed when typing stops. (The runner does
hold the copy's tokens: `loadgen run` is given them on its command line.) Just before `loadgen
run` starts, so the peers connect during its 30 s warm-up, the runner starts:

```bash
/work/browsertype -url http://dispatch.<namespace>.svc:8766 \
  -identity-header X-Dispatch-User -person browsertype \
  -artifacts-file /work/typing/<step>.docs -peers <P> -rate <R> \
  -duration <s> -seed 1 -protect 'Revision token'
```

`-duration` is `loadgen run`'s bound (its warm-up, window, grace and drain), the stored-order
check's 7,200 s and 600 s more, so it outlasts the window and both of the check's calls.
`cluster.sh` stops it with SIGTERM right after the last stored-order command ends, while the
peers still hold their rooms, before
the evidence export (and at the latest when the step ends, also when the step dies on the way).
The step then writes:

- `browsertype.txt`: browsertype's output, one line per peer: `artifact=<id> peer=<i> sent=<n>
  skipped=<n> errors=<0|1> error="<message>"`.
- `browsertype.json`: `commit`, `docs` (the copy ids), `planned_versions` (a load step's planned
  edits and uploads of each typed document, by artifact id; `null` for a replay), `peers`,
  `rate`, `exit` (0, or 1 when a
  peer failed to connect or ended early; `null` when it gave no exit status within 120 s of the
  SIGTERM) and `sent`, `skipped` and `errors`, the sums of the peer lines (`null`, never 0, when
  there is none).

`cluster.sh` prints one line with the sums. A peer error is reported, never a step failure.

### Profiles and timings

| Profile | Step window | Hour | Replays | Refinement | Time |
| --- | --- | --- | --- | --- | --- |
| `quick` | 2 min | 5 min | 0 to 5 min | none; `all` prints one line that says so | 47 min without the replay, measured on 2026-10-28: `up` about 5 min, the seed 183 s, each reset 23 to 39 s, each 2-minute step about 3.8 min. The replay is not measured. |
| `full` | 10 min | 60 min | 0 to 39 min | until `refine.txt` is empty | About 2.8 h without the replay, and about 12 min for each refinement step. [INFERENCE] Not measured: it is the quick run's time for each step added to the full windows. Each replay adds its 39 min, its reset and up to 5 min of drain; `replay-prepare` is not measured. |

### Output files

The run directory is `${LOADTEST_CLUSTER_ROOT:-$TMPDIR/dispatch-loadtest-cluster}/<run id>/`, on
the worker pod.

| File | What it holds |
| --- | --- |
| `state.json` | Mode 600. The namespace, the run id, the storage class, the commit, the Postgres major, the deployment repository, the start time, the holder pod, the holder's PID namespace (`pid_ns`, which every subcommand but `status` and `down` must run in), every image by digest, the Postgres tier, its data volume (`postgres.volume`, `up --pg-volume`) and its settings, `dispatch_memory` (Dispatch's memory request and limit, `up --dispatch-memory`), `stored_order` (the stored-order checker: `dispatch_commit`, `built_from`, `overlay_source`, `overlay_files`, `registration`, `renderer_matches` and the sha256 of its `envoy-dispatch`), `browsertype` (the `--browsertype-commit` and the sha256 of its `browsertype`, or `null` without the flag), and the run's random credentials. |
| `loadgen` | The static `loadgen` of this checkout, which the runner also gets. |
| `envoy-dispatch` | The stored-order checker: the static `envoy-dispatch` of `--dispatch-commit`'s tree (with `--stored-order-source`'s overlay, or of `--stored-order-checker-commit`), which the runner also gets (The stored-order check, above). |
| `browsertype` | Only with `--browsertype-commit`: the static `browsertype` of that commit, which the runner also gets (Browser typing, above). |
| `seed.json`, `seed.meta.json` | The seed (The seed, above), and its migration, build commit, start time, `seed_seconds` and counts. |
| `postgres-settings.txt`, `postgres-version.txt` | Postgres's `SHOW ALL` (after `up` and after `db-size`) and `select version()`. |
| `cgroup.jsonl` | The sampler's reads: every 5 s, for each copy container (`dispatch`, `pprof`, `postgres`, `nats-0`, `nats-1`, `nats-2`, `listener`, `runner`), one line with `at` (the worker's clock), `role`, `pod`, `container`, `usage_usec`, `throttled_usec`, `cpu_max`, `memory_current`, `inactive_file` and `memory_max` (`memory.max` as the kernel writes it: the limit in bytes, or `max` for a container with no limit). A failed read, a read whose `memory.max` is neither among them, is a line with `error`, no number and an empty `memory_max`. The open-documents drive's container is sampled into its step's `drive-cgroup.jsonl` instead (Open documents, above). |
| `steps/<name>/` | One step directory (below). |
| `rolls/<time>.tsv` | What each `roll` saw of the Dispatch pods: a line for each container at each event of its watch, the event (`ADDED`, `MODIFIED` or `DELETED`) and then the form of `containers-before.tsv`. A container that crashed and was not started again counts as one more restart, with its exit code (`exit 2`) or `OOMKilled` as the reason. |
| `phases/<phase>` | The steps of each phase (`series`, `refinement`, `soak`, `replay`, `db4`, `open-docs` for the `open-docs` subcommand, and `steps` for the `step` subcommand), in the order they started. |
| `replay/` | `replay-prepare`'s inputs: `parts/` (INFRA-639's parts), `bundle/` and `bundle.unpacked.json`. |
| `replay-prepared.json` | `replay-prepare`'s record: `template`, `manifest`, `seed_dump_sha256`, `bundle_tar_zst_sha256`, `bundle_meta_sha256`, `dispatch_commit`, `dispatch_image`, `migration_before`, `migration_after`, `schema_version` (`/healthz`'s), `checksum` (`loadgen replay-checksum` of the template), `postgres_version`, `prepared_at`, and `seconds` for `inputs`, `stream`, `restore`, `migrate`, `backfill`, `quiet`, `vacuum`, `checksum` and `total`. |
| `TABLES.md` | The tables (The tables, above) of every step, in the order the steps ran. |
| `STORED-ORDER.md` | The stored-order check (above): the commit its `envoy-dispatch` was built from, the commit `browsertype` was built from, and one row for each step, in the order the steps ran, with `since`, the exit, the counts, the typed call's counts (`none` for a step that typed into no document) and the typing (`sent`, or `none`). |
| `curves/CURVES.md`, `curves/curves.csv` | One row per step: the six series (delivery latency, throughput, CPU, memory, database connections, database CPU), pool waiters, commit-order lock waiters, failed rows, the Pass table, and the control's and the 4 vCPU step's comparisons. The memory series' Go heap is `heap_live_mib_p50` and `heap_live_mib_max` ("Go heap live … (heap profile)"), the heap profile's in-use bytes from `resources.heap_live_mib`; an older run's step, whose `summary.json` holds runtime.MemStats `HeapInuse` (`resources.heap_inuse_mib`), fills `memstats_heap_inuse_mib_p50` and `memstats_heap_inuse_mib_max` ("MemStats HeapInuse … (older run)") instead, so the two metrics never share a column. |
| `curves/KNEES.md` | The knee series' failed steps, each listed as `not judged (failed: <kinds>)`, then each knee: the criteria it tripped, its bracket, the measured limit and the evidence files. |
| `curves/refine.txt` | The refinement's factors, one per line. Empty when no knee needs another step. |
| `curves/TREND.md` | Only with an hour step: the trend of Dispatch's cores, working set and Go heap over minutes 5 to 60. The heap series is `Go heap live MiB (heap profile)`, or, from an older run's `samples.json` (`heap_inuse`), `MemStats HeapInuse MiB (older run)`. |
| `upload/` | The tar parts, `cluster-load-test-<run id>-raw-<phase>.tar.zst.partNN`, each under 24 MiB, and the markers `<phase>.packed` and `<phase>.uploaded`. The run id begins with the run's date and time, so two runs of one day upload apart. The phase `results` holds `curves/`, `TABLES.md`, `STORED-ORDER.md`, and each step's `CODEPATHS.md` and `codepaths.json`. |
| `logs/` | The heartbeat's and the sampler's logs, `seed.log`, `seed-finish.log`, `replay-restore.log` (`pg_restore`'s output), and the reset record of each `redeploy`. |
| `commands/<pid>`, `hold-until` | What holds the run alive for the heartbeat: the start time of each command that registered its pid, and the epoch second a hold (`all --keep-for`, `cluster.sh hold`) ends. `down` removes the hold. |
| `heartbeat.pid`, `sampler.pid` | The daemons' pids, in the PID namespace that `up` ran in. Each daemon removes its own when it stops. |

A step directory holds the files of `loadgen run` (The step directory, above). `TABLES.md` takes
its cores and working set from `cgroup.json`. It also holds:

| File | What it holds |
| --- | --- |
| `meta.json` | Also `copy` (`copy-meta.json`, as given) and `pg_clock`: at the start and after the window, the reads, `rtt_ms_min`, `rtt_ms_p50` and `offset_ms` (Postgres's clock minus `loadgen`'s), or `error`. The delivery latency from commit spans the two clocks. |
| `copy-meta.json` | The copy at the step's start: the namespace, the run id, the step's phase (`phase`) and whether it sent reads alone (`reads_only`, which with `phase` places the step in the curves), the commit, the deployment repository, the Postgres major, the images, Postgres's version, the SHA-256 of its `SHOW ALL`, its tier, data volume (`postgres.volume`) and settings, the node CPU model in the Dispatch and Postgres containers, and each pod's node and each container's image and resources. |
| `postgres-settings.txt` | Postgres's `SHOW ALL` at the step's start. |
| `reset.json` | The reset before the step: `started`, `ended`, `seconds`, the template, the stream `ENVOY_NOTIFICATIONS` on 3 replicas, each KV bucket's replicas, and in a replay step `checksum` (`loadgen replay-checksum` of the new database before Dispatch started). |
| `pg-stats-before.json`, `pg-stats-after.json` | Postgres's write-out counters just before and just after `loadgen run`: `at`, `bgwriter` (`pg_stat_bgwriter`) and, on Postgres 17 and later, `checkpointer` (`pg_stat_checkpointer`). The difference shows a disk-bound step: checkpoints, their write and sync times, and the buffers written. A failed read leaves no file. |
| `pg-disk.json` | The Postgres data volume over the step (The Postgres data volume, above): `size_bytes`, `used_before` and `used_after` (the readings around the load), `used_peak`, `free_min`, `samples` (each reading with its `at`, or with `error` and no number when that read failed) and `threshold_pct`. A figure no reading gave is `null`, never 0. |
| `replay-prepared.json`, `last-reset.json`, `envoy-dispatch.json` | Only in a replay step: `replay-prepare`'s record, and the two files written into the runner's `LOADTEST_ROOT` for `loadgen run` (above). |
| `containers-before.tsv`, `containers-after.tsv` | Each sampled container's role, pod, container, `restartCount` and `lastState.terminated.reason`, before and after the step. |
| `containers-rolled.tsv` | Only where a `roll` removed Dispatch pods in the step: those pods, in the same form, at their removal. |
| `step-failed.json` | Only when the step failed: `reasons`, each with `kind`, `role` and `detail`. `restart`: a container of the copy restarted during the step. `loadgen_exit`: `loadgen run` exited non-zero. `copy_back`: the step's files could not be copied back from the runner, so they are missing here and stay in the runner at `/work/steps/<name>`; a `heap.txt` that alone did not come back is no failed step, since the step is whole without it, and has no reason here: it leaves the marker file `heap-missing.txt` (below). `pg_disk`: the Postgres data volume had less than `threshold_pct` free, so the step sent no load, or the watcher stopped its load; the detail names the reading and `--pg-volume` (The Postgres data volume, above). `sampler_gap`: a container had no good cgroup read for more than 30 s in the window. `open_docs`: the open-documents drive ended with an exit status other than 0, or, beside a load, did not hold its documents before the load, or its judge named a miss or gave no verdict (Open documents, above). |
| `heap-missing.txt` | Only when `heap.txt` alone did not come back from the runner, which leaves a whole step without its heap profile (`loadgen codepaths` then shows `-` in the `runtime.MemStats` rows), never a failed step: the words of the note the step printed, written after the removal it describes and from that removal's result. One of three: both tries of that file's own stream failed and the step's other files were removed from the runner, so `heap.txt` stays there alone at `/work/steps/<name>/heap.txt`; the same with that removal failed too, so every file of the step stays at `/work/steps/<name>`; or the read of whether the runner holds `heap.txt` failed, and nothing of the step was removed there. |
| `cgroup.json` | `loadgen cgroup-merge` of `cgroup.jsonl` over the window: `window_start`, `window_end`, `window_s`, `failed` and `failures`, and for each role `pods`, `container`, `samples`, `failed_reads`, `restarts`, `cpu_max`, `limit_cores`, `cores_mean`, `cores_peak_5s`, `cpu_s`, `throttled_s`, `working_set_bytes_mean` and `working_set_bytes_max` (`memory.current` less `inactive_file`), `max_gap_s`, and `minutes` (each whole minute's cores and mean working set; `null` for a minute with a gap over 30 s). A figure the reads cannot give is `null`, never 0. Where several pods served a role in the window, as Dispatch's replicas do `dispatch` and `pprof`, its cores, `cpu_s` and `throttled_s` are the sum of the pods', its mean working sets are of all their samples, `working_set_bytes_max` is the highest pod's, `max_gap_s` is the longest of any pod, `limit_cores` is one container's, and `by_pod` gives each pod's `limit_cores`, `cores_mean` and `working_set_bytes_max`. A share of the CPU limit is the highest pod's. |
| `loadgen.out` | The output of `loadgen run` in the runner. |
| `stored-order.txt`, `stored-order.json`, `stored-order-evidence/` | The output of `envoy-dispatch stored-order --since <window_start>` over every document after the step, and the checker's fields (`dispatch_commit`, `built_from`, `overlay_source`, `overlay_files`, `registration`, `renderer_matches`, `sha256`), `exit`, `since` and the counts of its summary line (`null` without one, never 0) and `evidence`; and the rows of each mismatched or refused document, never uploaded (The stored-order check, above). A non-zero exit is a correctness finding, not a `step-failed.json` reason. |
| `stored-order-typed.txt`, `stored-order-typed.json` | Only with `--typing`: the same two files of the call over the typed documents alone (one `--artifact <id>` each), which runs first (The stored-order check, above). |
| `browsertype.txt`, `browsertype.json` | Only with `--typing`: browsertype's output, one line per peer, and `commit`, `docs`, `planned_versions` (a load step's planned edits and uploads of each typed document; `null` for a replay), `peers`, `rate`, `exit` and the sums `sent`, `skipped` and `errors` (Browser typing, above). A peer error is reported, not a `step-failed.json` reason. |
| `open-docs.json`, `open-docs.log`, `drive-cgroup.jsonl`, `series.json`, `judge.txt`, `open-docs-judge.json`, `REPORT.md` | Only where the open-documents drive ran (`open-docs`, or `--open-docs`): its report and output, its container's samples, its series, the judge's lines and measures, and the report of the run (Open documents, above). |
| `dispatch.log`, `listener.log`, `postgres.log`, `nats-0.log`, `nats-1.log`, `nats-2.log` | Each container's log from the step's start. With more than one Dispatch pod, each has its own `<pod>.log`, and `dispatch.log` holds one after the other, not in the order of time. |
| `CODEPATHS.md`, `codepaths.json` | `loadgen codepaths` (a replay step's from `replay` and again from `collect`, with the replay's flags; every other step's from `collect`): Dispatch's CPU by entry point and by subsystem (cores = the share × the Dispatch container's `cores_mean`), its working set at the window's end split into heap by code path, heap idle retained (HeapSys − HeapInuse − HeapReleased), stacks, other runtime memory and non-Go memory (working set − (Sys − HeapReleased)), with HeapReleased, the heap the runtime has returned to the OS and so outside the working set, on a line under the table and in no row (a `runtime.MemStats` block without HeapReleased keeps HeapSys − HeapInuse and working set − Sys, with a note saying so), and the outage's 10-minute buckets beside it. |

### The pass rule and the knee rule

- `loadgen curves -series cluster|loop` is the rule a set of steps is judged by: its grid, how
  narrow a knee's bracket is refined to, the criteria of its Pass table, and whether a starved
  generator voids a step. There are two load tests and two rules, so the rule is the flag and not
  a constant: `cluster`, the default, is INFRA-598's series on a cluster copy, and reads as it
  always has; `loop` is the Verified Linux spec loop's on the deployment of virtual machines
  (Running on the deployment, below).

  | `-series` | Grid | Bracket | Criteria |
  | --- | --- | --- | --- |
  | `cluster` (default) | 1, 2, 3, 5, 7, 10 | 1.0 | (a) to (f) |
  | `loop` | 1, 2, 3, 4, 6, 8, 12, 16, 20 | 0.5 | (a) to (h), and the void rule |

- A step passes when each criterion its series judges holds: (a) committed events/s ≥ 0.95 ×
  offered; (b) requests 2xx ≥ 0.99 × sent, and sent/s ≥ 0.95 × the target; (c) delivery p99 from
  arrival ≤ 1,000 ms; (d) no container's mean cores ≥ 0.9 × its CPU limit (`cgroup.json`);
  (e) Dispatch's pool acquire waiters have a p50 of 0; (f) no failed row: no `step-failed.json`,
  and `cgroup.json` is present, not failed and holding the `dispatch` role; **(g)** no notification a loop session was owed is
  lost — every class of `events.by_class` lost 0, which is n/a for a step with no loop session
  class, and where a write on the boundary of a session's life is no loss (The spec loop's
  sessions, above); **(h)** the Cloud SQL instance's cores mean < 0.9 × its vCPUs, from
  `cloudsql-cpu.json`, which is n/a for a step on a database that is not a Cloud SQL instance and
  so has no such file. (e) is FAIL when the sampler measured no waiters: a criterion wants a
  measurement, and want of one is not a pass. (d) and (f) read the roles `cgroup.json` holds and
  not the file's being there, for the same reason: a file of no role at all, and one that sampled
  every container but Dispatch's, leave the container the test measures unread, so (d) is FAIL
  rather than a pass over the roles the file does hold, and (f) is FAIL rather than a file to
  point at.
- **The void rule** (the `loop` series): a step whose files do not show its own load generator
  keeping up is **void**: neither a pass nor a failure. That is a generator that held a cores
  mean of **0.7 or more of its own processors**, which offered what that machine could send and
  not what the step asked for, so the step measures the generator and not Dispatch; and it is
  also a step that recorded no `config.generator_role`, one with no `cgroup.json`, and one whose
  generator role carries no cores mean against its processors, since "not void" is the claim that
  the generator kept up and those steps hold nothing that supports it.
  It ends no knee bracket, it is no knee, and every renderer says `void` of it where
  another step reads yes or no — `curves.csv` carries a `void` column saying what voided it (the
  generator's role and its cores mean as a share of the machine's processors, or what the step
  did not record), and `CURVES.md`
  and `KNEES.md` list each void step under the Pass table. What a reader does with a void step is
  run it again, on a larger generator or with the generator recorded; it measures nothing until
  then. The generator is
  `summary.json` `config.generator_role`, from `loadgen run -generator-role vm-<host>`, and never
  a `vm-` role of `cgroup.json` read by its name: the application VMs report a `vm-` role of their
  own, so only the run that sent the load knows which machine sent it, and a series whose steps
  ran on different generators still reads right. A step naming a role its `cgroup.json` holds no
  series for is an error, not a step that can silently never be void.
- **The set-aside rule** (every series; The set-aside rule, above): a step whose `summary.json`
  carries `set_aside` — its generator sent more than a tenth over a second's schedule, or a kind it
  was to send recorded nothing scheduled — is **set aside**: neither a pass nor a failure.
  The Pass table and `curves.csv`'s `passes` read `set aside`, `CURVES.md` and `KNEES.md` list it with why, and it is no knee and ends no bracket.
  A step from before the rule carries no `set_aside` and reads as it always has.
- A step's factor is `loadgen run -loop-factor`, which `summary.json` records as
  `config.loop_factor`: the factor of its series' grid that the step stands at, which is where
  `curves` draws it. Without it the factor is the step's own rates over the cluster series'
  baseline (requests/s ÷ 60, or events/s ÷ 4), which is no baseline at all for a series whose
  steps each offer their own rates.
- The knee series is the grid and refinement steps, in factor order. A knee is a step of it that
  fails after the previous judged step passed, or the series' first judged step when it fails. A
  failed step is not judged: it gives no number, so it is neither a knee nor the end of a bracket,
  and `KNEES.md` lists it as `not judged (failed: <kinds>)`. Its row still shows FAIL on (f) in
  the Pass table, and a refinement never asks for its factor again. The control, the hour and the
  4 vCPU step are judged, but are not in the series.
- Where a step sits comes from the run, not from its name. With a `meta.json` `copy` that names
  the phase (the cluster step's `copy-meta.json`): the hour is the phase `soak` or a window of an
  hour or more; the 4 vCPU step is a copy whose Postgres has fewer than 16 vCPUs
  (`copy.postgres.cpu`, the knee series' tier); the control is a step the run marked `reads_only`,
  one that offered no event, or one that drove none of this series' load — for a series whose
  steps each offer their own rates (the loop series), a step whose summary carries no
  `config.loop_factor`, which reads factor 0 (`droveNoSeriesLoad`); every other step is in the
  knee series. Without such a copy (a `run-step.sh` run on the local stack, a `vm.sh series`
  run, which passes no copy, or a run from before `cluster.sh` recorded the phase, whose `copy`
  names the series' tier for every step) the step's name says it: `-hour`, `-db4`, `-reads`; and
  a step that drove none of the series' load is the control there too (`droveNoSeriesLoad`).
  The name is the row's label either way.

### Differences from production

- The commit is `--dispatch-commit`. INFRA-598's run measures 9b92ac14, not the outage's 35efd326:
  #2302's pipelined outbox and 64-connection pool, and every other change of
  `git log 35efd326..9b92ac14 -- packages/envoy/cmd/dispatch packages/envoy/internal/dispatch`.
- GOMAXPROCS is 16, from the container's CPU limit, as in production.
- No cloud-sql-proxy sidecar (0.14 to 0.19 cores in production, BG-11).
- Postgres runs in a pod, not in Cloud SQL, with `track_commit_timestamp` on and the commit-time
  trigger. A setting that Cloud SQL's documentation does not give stays at PostgreSQL's default.
  JIT is off (`jit=off`), as in Cloud SQL, whose features page lists LLVM JIT compilation as
  unsupported; at PostgreSQL's default, on, INFRA-1950 measured JIT at about 1,330 ms of a
  1,350 ms references statement.
- The copy's database carries only Dispatch. Production's instance also serves the secrets broker
  and Legion's daemons. No synthetic load stands for them, also not on the 4 vCPU database.
- Dispatch reaches NATS directly, not through the tailnet SOCKS5 proxy.
- NATS has no auth, and runs on three pods, not on one e2-small VM.
- Header identity, not cookies. No tailnet front door.
- Dispatch's identity at the listener is a token `up` mints for the copy's own issuer, served inside
  the namespace, not the kubelet's projected token of the cluster's issuer. The listener
  verifies it with the same code; it reads the key set from inside the namespace (Dispatch's
  identity at the copy's listener, above).
- `meta.json`'s `pg_clock` gives the copy's Postgres round trip, not that of production's proxy
  path.
- The node CPU model is read in the containers. Production's machine type is not readable by the
  worker: nodes are outside the Role.
- The curves use the harness's synthetic data set (1,000 issues, specs of 4 to 50 KB) and its event
  mix from INFRA-512's counts (5 write kinds), not every event type of production.
- The replay: reads assumed at ρ = 1; the edit and upload split assumed at U = 0.25; version
  history that holds the 22:55 text with a marker line; anchors placed on a substitute sentence
  where the logged quote is gone; not the 22:47Z restart's cold rooms; not other projects' writes
  (2.6% of the window); not browser tabs beyond 2 streams; no embeddings. `cluster/replay-residual.md`
  lists every difference, and `codepaths` prints it under the residual of each replay.
- The database's disk is a claim of `up --pg-volume` (default `100Gi`) on `--storage-class`
  (`premium-rwo` for GKE). Production's
  Cloud SQL disk is 14.7 GiB of PD_SSD. So the IOPS ceiling differs. Each step and replay records
  Postgres's write-out counters before and after it (`pg-stats-before.json`, `pg-stats-after.json`:
  `pg_stat_bgwriter`, and `pg_stat_checkpointer` on Postgres 17 and later), so a disk-bound step
  shows in them.

### An image for a commit

`up --dispatch-commit` resolves `ghcr.io/cybermonklabs/legion/envoy:<full sha>` by digest.
If that production tag is missing, it tries `envoy:test-<full sha>`.
If neither tag is available, `up` refuses before creating resources and names the newest first-parent ancestor on `main` with an image.

To publish images for a test, run `gh workflow run release.yaml --ref main -f source_commit=<full-commit-sha>` with the commit that contains the loadtest code.
Wait for the `Publish test images · build <run-id>` run for the build. On a ref that provides `cluster.sh run-job`, pass its `ghcr.io/cybermonklabs/legion/loadtest@sha256:…` digest to `--image`.

### Clean up after a killed run

A run killed with no `down` leaves the copy and the lock. Its heartbeat stops (and its sampler
within 60 s of that). 15 min later, `up` in that namespace says:

```text
that heartbeat is older than 15 min, so the holder is stale: pod <pod>, issue <KEY>.
confirm with issue <KEY>'s holder that run <id> is abandoned before you clear it (ask on <KEY>: a
kept run holds its copy for typing steps and replays, and the down below deletes it).
once they confirm, clear its copy and the lock with: cluster.sh down --namespace <ns> --run <id>
```

A stale heartbeat is not proof that the run is abandoned: a run that `all --keep` held may have
outlived its `--keep-for`, and its copy holds an hour of seeding and the steps its issue is
measuring. Ask that issue's holder first (`dispatch ask --issue <KEY>`, or a comment on it); when
they confirm, run the command:

```bash
packages/envoy/loadtest/cluster/cluster.sh down --namespace <ns> --run <id>
```

It deletes everything labelled with the run id and the lock, and prints the empty listing. `down`
without `--run` refuses to remove the lock of another run. A holder who needs the copy for longer
runs `cluster.sh hold --namespace <ns> --for <duration>` instead, which keeps the lock fresh.

A step whose `cluster.sh` command is killed (SIGKILL, an OOM, an interrupted worker turn) leaves
its runner job going in the copy: `loadgen run` (job `step-<name>`, or `replay-<name>` for a
replay) and, with `--typing`, `browsertype` (job `typing-<name>`) run in the runner pod until they
end by themselves, after the step's window, grace and drain. They keep sending load to the copy
meanwhile, so a step started before then measures both. The run's daemons stop on their own; the
jobs do not. `down` ends them with the runner pod. To keep the copy, stop each job by the pid it
recorded, then start the next step:

```bash
kubectl -n <ns> exec runner -c runner -- sh -c 'kill -TERM "$(cat /work/logs/step-<name>.pid)"'
kubectl -n <ns> exec runner -c runner -- sh -c 'kill -TERM "$(cat /work/logs/typing-<name>.pid)"'
```

`kubectl -n <ns> exec runner -c runner -- ls /work/logs` lists the jobs; a job whose `.rc` file
exists has ended.

A killed `open-docs`, `step --open-docs` or `replay --open-docs` also leaves the open-documents
drive's Job (`drive`, `manifests/drive.yaml`) running until its `activeDeadlineSeconds` (keeping
its sockets open and typing on the copy), and then Failed until deleted, which blocks any later
drive of the run because the Job has the fixed name `drive`. `down` removes it with the run; to
keep the copy, delete it before starting another drive:

```bash
kubectl -n <ns> delete job -l dispatch-loadtest/run=<run>,dispatch-loadtest/role=drive
```

An `open-docs --nats-down` that is killed with SIGKILL in its outage leaves NATS stopped.
Any other end of the command starts it again.
To keep the copy, start it by hand:

```bash
kubectl -n <ns> scale statefulset nats --replicas 3
```

What the killed step leaves on the worker's own pod needs nothing: its disk watcher, its wait on
the runner job and the drive's sampler loop hold the step shell's pid and start time, and each
ends at its next poll (30 s, 15 s and after an open stream ends with its pod) once that shell is
gone, recording nothing in the dead step's directory and stopping no job. That matters because
step names, job names and pods repeat across runs: an orphan that went on polling would, at the
dead step's deadline, `kill -TERM` the pid `/work/logs/step-<name>.pid` holds in whatever pod is
then named `runner` — a later run's step of the same name — or sample a later drive into an old
step's file.

The same names are why nothing of one run touches the copy once the lock names another: before
it stops a runner job, removes a step's files or its browser typing document list from the
runner, copies that list in, scales
`dispatch` or `listener`, resets the runner's own directories or streams the replay's bundle into
it, or streams, restores or removes the replay dump in `postgres-0`, `cluster.sh` reads the lock
and leaves all of it alone when the run there is not its own, saying which copy it left. That
guard fails closed: a read of the lock that fails is tried three times, 2 s apart, and once
every try has failed the run stops and removes nothing there either, since a lock it cannot read
may name another run; the note that says so carries the words of that last failed read, which is
all anyone is told about it. Failing closed is to act on nothing this time, not to stop
watching: a step's disk watcher and its wait on the runner job, the two that keep polling,
record nothing and stop no job at a poll where no read of the lock answered and read it again at
the next poll, while a lock that names another run ends them. A step that ends because its wait
found the lock renamed therefore stops no typing job and deletes no document list of the run
that holds the namespace now.

A runner pod that can take no exec at all is the other way a step could hold the namespace for
ever: an OOM kill, an eviction, a `delete` or the 12 h `activeDeadlineSeconds` of the runner
pod itself leaves every `kubectl exec runner` answering `cannot exec into a container in a
completed pod`, so past its deadline the step's wait can neither stop the runner job nor read
that job's `.rc`. Each step of that stop is bounded by 120 s instead: no SIGTERM delivered
within one of the deadline, no SIGKILL within two of the SIGTERM, or no exit status within one
of the SIGKILL ends the wait non-zero, naming the pod it could not reach. The step
command then ends under `set -e` — its `EXIT` trap stops the disk watcher and the browser
typing — so no command of the run is live, the heartbeat stops, and the lock ages into the
stale state above instead of being renewed while no load runs. The disk watcher is bounded the
same way from the other side: a kill `kubectl` refused has it try again at its next poll, and
the TERM `pg_disk_watch_stop` sends at the end of the step ends it at its next check, between a
failed kill and the nap that would follow it included.

## Running on the deployment

`vm/vm.sh` runs the spec loop's load on the deployment of [INFRA-988](dispatch://INFRA-988): the
virtual machines its deployment file names and a Cloud SQL instance of its own
([INFRA-1051](dispatch://INFRA-1051)), driven from a Legion worker pod over ssh.
`cluster/cluster.sh` is the model — the same subcommands, the same flag parsing and refusals, the
same run directory — and only the deployment changes, from a Kubernetes namespace to a set of
virtual machines and a managed instance. The machines and the instance are INFRA-1051's to create
and to remove: no subcommand creates, resizes or removes one.

Every subcommand needs `--config`, the deployment file (below); there is no default. After `up`,
a subcommand takes the run named in `<root>/current` unless `--run` names another. The run
directory is `${LOADTEST_VM_ROOT:-$TMPDIR/dispatch-loadtest-vm}/<run id>`, on the worker pod:
`state.json` (mode 600), the run's own OS Login keypair with the `oslogin.imported` record of
when that key was last imported, `cgroup.jsonl`, `steps/`, `curves/` and `logs/`.

| Subcommand | What it does |
| --- | --- |
| `up --config FILE [--run ID] [--loadgen PATH]` | Starts every container of the specification below by image digest, each on the machine the file puts it on, with its CPU and memory limits and nothing silently defaulted, installs `loadgen` and the stub embedder on the load machine, makes the database `cloudsql.database` names when the instance does not hold it yet, and waits until Dispatch answers `/healthz`. It makes the run directory and names the run. |
| `check --config FILE [--run ID]` | The read-back: every container's CPU, memory and image, Dispatch's network mode, the instance's own settings from the Cloud SQL Admin API, every machine's run-time limit from the Compute API, every endpoint setting of every container, and that each production address the file names is refused from every machine. One markdown table of expected beside found, and exit 1 on any difference. |
| `seed --config FILE [--run ID] [--embed-timeout 8h] [--workers 8]` | Both seeds a step draws on: `loop-seed-plan`, `loop-seed-write` on the load machine, `loop-seed-check`, `loop-seed-export`, then the baseline population's own seed (`loadgen seed` on the load machine, into `paths.remote_work`/`seed.json`), then `seed-finish` with the embedding gate, whose one wait covers the items of both seeds; each phase's wall clock and the gate's coverage progress in `<run>/seed.json`; then the template database. A deployment is seeded once and every later run adopts that seeding (below). A phase is idempotent: a `seed.json` already on the load machine with the deployment's own shape — projects, and at least `load.baseline.sessions` issues, each with a key and its route — is left as it is rather than written a second time. |
| `reset --config FILE [--run ID]` | The whole reset (below), its duration recorded. |
| `step --config FILE [--run ID] NAME FACTOR [--duration 10m] [--warmup 30s]` | One step: the reset, the VM sampler, the profiling tunnel (below), Postgres's own collectors (below), `loadgen run` at FACTOR, then `cgroup-merge`, `cloudsql-cpu` and `tables`. Every profile of the window is `loadgen run`'s own, taken through the tunnel; the driver reads nothing of Dispatch's profiling port (below). A step stopped before its window is out takes its remote work with it (below). |
| `series --config FILE [--run ID] [--duration 10m] [--long 60m] [--long-warmup 5m]` | The baseline, 1x and 2x at `--long` after a `--long-warmup` warm-up, then the grid 3, 4, 6, 8, 12, 16 and 20 at `--duration`, stopping at the first failing step, then the refinement `loadgen curves` asks for until `refine.txt` is empty. |
| `collect --config FILE [--run ID]` | `loadgen curves -series loop` over the run's steps, in the order they ran, into `<run>/curves`. |
| `down --config FILE [--run ID]` | Stops every container and the stub embedder, and removes the run's credential files from the load machine. The machines and the instance are left alone. |

```bash
packages/envoy/loadtest/vm/vm.sh up --config <deployment file>
packages/envoy/loadtest/vm/vm.sh check --config <deployment file>
packages/envoy/loadtest/vm/vm.sh seed --config <deployment file>
packages/envoy/loadtest/vm/vm.sh series --config <deployment file>
packages/envoy/loadtest/vm/vm.sh collect --config <deployment file>
```

A step whose machine is stopped is discarded, never recorded: each machine stops itself 72 hours
after it starts, and a machine that is gone is no Dispatch failure. `step` reads every machine's
Compute status before the reset and again after the load; any one of them not `RUNNING` removes
the step's directory, names the machine that stopped, and ends the step with status 3, which
`series` reports and stops on.

**A deployment is seeded once, and every later run adopts that seeding.** The seed is hours of
writes — twelve on this deployment — and the template database is named once on the instance, so
`seed` on a run that holds no record of its own, against an instance that already holds the
template `cloudsql.template` names, writes nothing: it proves the deployment really is seeded,
records in that run's `<run>/seed.json` the template it adopted and that it adopted rather than
wrote it, and exits 0. The proof is read, never assumed — the template's own loop seed id map
(`public.loadtest_loop_ids`) and the issues of the production seed's projects, counted in the
template, and both seed files on the load machine, `seed.json` of the shape a step reads and
`loopseed.seed.json` with its proposals — and a deployment missing any one of them is refused by
the name of that part, with the reminder that `seed` writes a seeding only on a deployment that
holds no template. A run that already holds its own `<run>/seed.json` is refused as before.
Before this, a second run of a seeded deployment could never run a step: `up` made the run,
`step` refused it (`no <run>/seed.json: vm.sh seed first`), and `seed` refused to write that
record because the instance already held the template, so the only way through was dropping the
template and seeding again — twelve hours. A replaced pod, a machine Google stopped at its
72-hour limit, a rehearsal beside a real run and an operator picking the work up tomorrow each
make a new run.

To reseed a disposable VM deployment after a retired-fill creator was missing, stop its database clients and remove both configured databases, `cloudsql.template` and `cloudsql.database`.
Remove `seed.json` under `paths.remote_work` on the load machine too, so the production seed writer does not reuse its old id map.
Then use a new run with the intended image for `vm.sh up` and `vm.sh seed`; dropping only the template can preserve incomplete rows in the live database.
Keep one Dispatch image from the start of a seed until its template exists, and start again with empty databases after a change.

`vm.sh` needs `ssh`, `ssh-keygen`, `curl`, `jq`, `psql`, `tar`, `gzip`, `git` and `loadgen` on the worker pod, and `nc` on the machines.
Before a reset or seed adoption, it reads the configured Dispatch image's `org.opencontainers.image.revision` label on the Dispatch VM and the migration files of that commit in this checkout's git store.
The commit must be available there; a missing image label or unreadable migration set refuses reuse without stopping services.

### The machines, and the containers on them

`vms` takes any number of machines, each one `{"host": ..., "instance": ...}`: the address the
other machines reach it at, and its Compute instance name. `containers` says which of them each
container of the specification below runs on. The deployment this was written for has three — an
application machine, a load generator, and a machine of their own for NATS and the hub listener,
which is production's own shape — and a file that keeps NATS on the application machine describes
a deployment of two just as well.

Two machines have a role the script's own work depends on, and the file names both:

- **the load machine**, `load_vm`: `loadgen` is installed there, both seed writers — `seed` and
  `loop-seed-write` — and every `loadgen run` run there, the stub embedder serves from there,
  `paths.remote_work` is there (both seeds among its files), and
  the near end of a step's profiling tunnel listens there;
- **the machine Dispatch runs on**, which `containers.dispatch` names, so the file says it once
  and cannot say it twice over: it is the far end of that tunnel, the machine a step fetches its
  profiles from, and the machine the stub embedder's certificate is copied to.

A container `containers` places nowhere, a container it places that this deployment does not run,
a container placed on a machine `vms` does not name, a machine no container runs on, and a
`load_vm` that is no machine of the file are each refused **by name**, before anything is started.
Everything that walks the machines follows the file: `up`'s mount of each remote root, `check`'s
read-back, the sampler's `-vm` arguments, `down` and the reset's restarts.

### Reaching the machines: OS Login

The machines carry `enable-oslogin` and `block-project-ssh-keys`, and a Legion worker pod's Google
identity is a federated Kubernetes principal with no POSIX profile of its own, so no key of the
pod's authenticates anywhere. Before it reaches a machine, each subcommand:

1. mints an access token for `login_service_account` — the account that holds
   `roles/compute.osAdminLogin` on the machines — at `iamcredentials`, with the pod's own metadata
   token;
2. imports the run's public key for that account at `oslogin`, with an expiry of 24 hours, and
   records the second it did so in `oslogin.imported` beside the keypair, which is where the
   work that follows reads how much of that life is left;
3. reads that account's POSIX user name from its login profile;
4. runs every ssh as `ssh -F /dev/null -i <the run's private key> -o
   StrictHostKeyChecking=accept-new -o UserKnownHostsFile=<the run directory>/known_hosts <that
   user>@<the machine's host>`, so no `~/.ssh/config` of the pod's can change where an ssh goes
   or who it goes as, and no `known_hosts` of the pod's decides what the run trusts. The
   machines are made by a merge and this pod has never met them, so there is no host key to have
   known beforehand: `accept-new` takes each machine's key the first time and refuses it if it
   changes while the run lasts, which is the part worth refusing, since a machine replaced
   mid-series is not the machine the earlier steps measured. `docker` on a machine runs under
   `sudo`, because that user is not root and the docker socket is.

The keypair is the run's own, made once under the run directory, mode 600, and copied nowhere; a
second `up` of one run imports the key it already has. The minted token lives in one shell
variable and reaches no log, no command line another process can list — `curl` takes the
`Authorization` header on its standard input — and no file the run keeps. A refusal names which of
the four steps failed and what the endpoint answered, and `up` refuses before it starts anything.

Twenty-four hours outlasts a subcommand, not a run. A `series` of hour-long steps and a `seed`
whose embedding gate waits eight hours are each **one process** that can outlive the key it
imported when it started, and a key that expires part way through refuses every ssh after it
with `Permission denied (publickey)` — which `check` reads back as containers it cannot see
rather than as a key it cannot use, which is how this was found. So every step (`run_step`) and
every seed phase (`seed_phase`) begins by reading `oslogin.imported`, and imports the same
public key again, with the same 24-hour expiry, when under two hours of its life is left. The
expiry stays at 24 hours, the keypair is still made once per run, and the key is never imported
again while it is good: the cost is one more call to the OS Login API per step or phase, at
most, and none at all for a run that finishes inside the day.

Because `vms.<name>` no longer carries a user, the file names a host and an instance alone. The
profiling tunnel is the exception that proves it: its command runs **on the load machine**, not
on this pod, so `vm.sh` puts the run's own private key on that machine for the life of the run
and appends `-i <that file>` to the command, with the run's own `known_hosts` under
`accept-new` (The profiling tunnel, below). The deployment file names no key of its own.

### Where the deployment's credentials go

`ps -eo args` on this pod, and on any machine an `ssh` carries a command to, lists every argument
of every process, so a credential of the deployment is not one:

- **Every container's settings** go in an environment file of mode 600 on its own machine,
  written over `ssh`'s standard input and given to `docker run` as `--env-file`, so Dispatch's
  `DATABASE_URL`, its agent token, the listener token and the embedder's key are no arguments of
  `docker`.
- **The credentials of the commands that run on the load machine** — the Dispatch agent token,
  the listener token, the Postgres URL with its password and the embedder's api-key — go in
  files of mode 600 under the run's own directory there, `<paths.remote_work>/runs/<run id>`,
  written the same way; `seed`, `loop-seed-write` and `loadgen run` are given `-token-file`,
  `-listener-token-file` and `-pg-file`, and the stub embedder `-key-file` (The guard, above).
  The endpoint flags that are addresses alone stay on the command line.
- **The profiling tunnel's identity** — the run's own OS Login private key — goes in a file of
  mode 600 in that same directory, put there by the first `step` that opens a tunnel, because
  that tunnel is an `ssh` the load machine runs itself (The profiling tunnel, below). It is the
  one credential there that reaches all three machines, and `down` removes it with the rest.
- **The credentials of the seed's phases that run on this pod** — `loop-seed-check`,
  `loop-seed-export` and `seed-finish` — go in files of mode 600 under the run's directory
  here, given as `-pg-file` and, for the embedding gate, `-token-file`. Each is removed when the
  seed ends, whatever ends it, so the run directory this pod keeps holds no credential.
- **`psql`** is given the instance's URL without its password and reads the password from a
  passfile of mode 600, written under the run directory for that one call and removed with it.
- **The minted OS Login token** reaches `curl` on its standard input (above).

No credential of the deployment is an argument anywhere, on either machine. `down` removes the
run's own directory from the load machine with every credential file in it, and says so: a
deployment that is turned off should leave no token, no api-key and no database password on a
disk that outlives it. The containers' environment files are their machines' own and stay with
them, as the machines and the instance do (`dispatch://INFRA-1051`'s merge removes those).

#### What reads each file on a machine, and at what mode

Mode 600 is a credential's: the writer's own and nobody else's. A container runs as a user of its
own, not as the ssh user this script writes as, so a path a container opens for itself needs more
than that. The stub embedder's certificate — the one such file `put_file` writes — went in at 600
once, and Dispatch, which reads it through `SSL_CERT_FILE`, opened nothing, trusted nothing, and
answered every embedding of the seed `tls: bad certificate` — 12,412 of them, with the whole
seed's embedding gate hanging on it — while the certificate itself was correct in every other way
([INFRA-988](dispatch://INFRA-988)). The local stack cannot show that defect at all: there
Dispatch runs as the user that writes the file. So `put_file` takes the mode its file's own
reader needs, and these are the readers:

| Path on the machine | Read by | Mode |
| --- | --- | --- |
| `paths.cert`, mounted read-only at `/etc/ssl/stub-embed.pem` in `dispatch` | the Dispatch container, **as its own user**, through `SSL_CERT_FILE` | 644 — a certificate is public, and a 600 one is unreadable to every user but the ssh user that wrote it |
| `paths.nats_store`, mounted at `/data` in `nats` | the NATS container, **as its own user**, as its JetStream store | 755 — `up` makes it with `mkdir` under the machine's own umask, never with `put_file`, so it is no owner-only directory |
| `<paths.remote_root>/env/<container>.env`, given as `--env-file` | `docker`, as **root**, before the container starts | 600 — it holds the credentials above, and no container user reads it |
| `<paths.remote_work>/runs/<run id>/<name>` | the command on the load machine it is given to as a `-…-file` flag, as the ssh user that wrote it | 600 |
| `paths.remote_loadgen` | the load machine, which executes it | 755 |

`vm/vm.test.sh` reads every one of those modes off the file itself after an `up`, and takes the
paths handed to a container out of the `docker run` calls `up` made rather than from a list of its
own, so a file that lands at the wrong mode fails the suite however the mode came to be applied.

### The deployment file

Nothing of the deployment is named in the script. Every machine, address, port, image, credential
and production address comes from the JSON file `--config` names, because the deployment's own
shape has changed twice under this issue and will change again. It is one object, and
`packages/envoy/loadtest/vm/deployment.example.json` is one: every key the script reads, each
optional one at its own default, with placeholder machines, addresses and credentials
throughout. Copy it and edit it:

```bash
cp packages/envoy/loadtest/vm/deployment.example.json my-deployment.json
```

The example shows the configuration's fields. The following sections explain why each key is
there.

- `cloudsql.expect` is read as it is written: each key is a path into the Cloud SQL Admin API's
  answer and each value what that path must read, so a change of production's instance is a change
  of this file and not of the script.
- `production_addresses` are the addresses the deployment may never reach; `check` proves each one
  refuses a connection from every machine.
- `load` holds what a step sends. A step drives two populations at once, because the question
  INFRA-988 asks is whether production Dispatch carries the spec loop's load on top of
  production's own usual traffic. The baseline population is INFRA-598's 1x, which every step
  carries as it is: its writes are drawn from `seed.json`'s issues with `baseline.event_mix` and
  its reads from the production routes `loadgen run` holds embedded. The loop population's rates
  are multiplied by the step's factor: its writes are drawn from `loopseed.seed.json`'s
  proposals with `loop.event_mix` and its reads from `loop.route_mix`. So a step at factor F
  sends `baseline.events + loop.writes × F` events a second, of which `baseline.events` are
  production's own, `baseline.requests + loop.reads × F` requests a second, of which
  `baseline.requests` are production's own, `baseline.sessions` flat sessions and
  `loop.unit_starts × F` unit starts a second. Its defaults are `{"baseline": {"events": 4,
  "requests": 60, "sessions": 400, "event_mix": "production-2026-10-26"}, "loop": {"writes":
  3.5, "reads": 38.5, "unit_starts": 1.75, "event_mix": "spec-loop-2026-11-03", "route_mix":
  "routes-spec-loop-2026-11-03.txt"}, "unit_life": "5m", "driver_topics": 614,
  "receipt_deadline": "1s"}`. Every step names both seeds, both event mixes and both portions,
  factor 0 included: a step at factor 0 is the baseline alone because the loop's share of its
  rates is 0, and `loadgen run` counts the two populations apart and together, so the report
  shows production's own writes beside the loop's at every factor.
- `loop.route_mix` is a file, and the step reads it where the load runs. A bare name, such as
  the loop's own `routes-spec-loop-2026-11-03.txt`, is read from `packages/envoy/loadtest`, the
  directory holding the committed mixes; a value that starts with `/` is a path on the pod that
  drives the run, taken as given. The step puts that file in `paths.remote_work` on the load
  machine, once per run, and gives `loadgen run` `-route-mix <that copy>`, because `loadgen`
  opens the file on the machine it runs on. A `route_mix` that names no file on the driving pod
  is refused with the deployment file's other values, before a container or a step is touched:
  an hour-long step that starts without its mix dies in its first second. An empty `route_mix`
  names no file and leaves the loop's reads to `loadgen`'s own committed
  `routes-2026-10-26-1719Z.txt`. The baseline population has no `route_mix` of its own:
  `-route-mix` carries the loop's reads alone, and production's reads are the routes `loadgen`
  holds embedded.
- `paths.stateful_dir` is the directory under `/mnt/stateful_partition` that `up` bind-mounts at
  `remote_root`, on every machine, at every run. The machines run Container-Optimized OS, where
  `/var` is mounted `noexec`, so a `loadgen` copied under `/var/lib/...` cannot be executed and
  every step would fail at its first command. `up` makes that directory with `sudo`, mounts it
  where it is not mounted already, remounts it `exec,nosuid,nodev`, gives it to the ssh user,
  reads the mount table back, and refuses before it starts anything when the root is not mounted
  or still reads `noexec`. The mount is the harness's and not the deployment's, so `check`'s
  table has no row for it, as it has none for the profiling tunnel. Its default is
  `remote_root`'s own last element, so a deployment that moves `remote_root` does not silently
  share one backing directory with another.
- The other optional keys and their defaults: `ssh_command` `"ssh"`, `ports.pprof_tunnel` `16060`,
  `pprof_tunnel_command` `"ssh -N -o BatchMode=yes -o ExitOnForwardFailure=yes"`, `paths.loadgen`
  `"$LOADTEST_ROOT/bin/loadgen"`, `paths.remote_loadgen`, `paths.remote_work`,
  `paths.nats_store`, `paths.cert`, `paths.cgroup`
  `"/sys/fs/cgroup/system.slice/docker-%s.scope"`, `pprof_url` (the profiling endpoint the
  sampler is given when no step tunnel stands in for it, `http://<the host of Dispatch's
  machine>:<ports.pprof>`), `embed_tokens_per_minute` `1000000`, production's own quota, and
  `token_url`, `sqladmin`, `compute`, `iamcredentials` and `oslogin`, the Google endpoints, for a
  test server.

### The containers

`up` starts these and `check` reads them back. Every container is started by image digest, never
by a tag, so a run can name the bytes it measured. Which machine each one runs on is no part of
this table: `containers` in the deployment file says it (The machines, and the containers on
them, above):

| Container | CPU | Memory | Other | What it reads off its machine's disk |
| --- | --- | --- | --- | --- |
| `dispatch` | 16 | 32 GiB | `DISPATCH_PPROF_PORT`, host networking, the entrypoint `envoy-dispatch` | `paths.cert` read-only at `/etc/ssl/stub-embed.pem`, mode 644, as its own user; its environment file, mode 600, read by `docker` as root |
| `auth-proxy` | 200m | 256 MiB | | nothing: its arguments are addresses alone |
| `dispatch-listener` | 500m | 512 MiB | | its environment file, mode 600, read by `docker` as root |
| `nats` | none | none | JetStream, its store on its machine's disk | `paths.nats_store` at `/data`, mode 755, written as its own user |
| `hub-listener` | none | none | | its environment file, mode 600, read by `docker` as root |
| `load-listener-1` to `-4` | 500m | 512 MiB | The listeners the loop's sessions register on: the unit sessions round-robin over the first three and the driver takes the fourth | its environment file, mode 600, read by `docker` as root |

NATS and the hub listener have no limit, as production's hub VM gives its two processes the whole
machine. Dispatch's container names its own entrypoint because the Envoy image carries several
programs and its entrypoint is `envoy-listener`: without `--entrypoint envoy-dispatch` that
container runs a second listener, which on a machine with host networking binds the port the
real listener already holds and exits "address already in use".

Production's 8 GiB ephemeral limit — the setting that exists because Autopilot's 1Gi default
evicted production's Dispatch — has no form here. `docker` takes such a limit as `--storage-opt
size=`, which the daemon on these machines refuses ("`--storage-opt` is supported only for
overlay over xfs with 'pquota' mount option": their overlay is over ext4), so Dispatch's
writable layer is bounded by the machine's own disk instead. That is a difference from
production, and the report names it; `check` reads back the network mode alone.

Dispatch's identity is `DISPATCH_IDENTITY=header:X-Dispatch-User` with
`DISPATCH_IDENTITY_HEADER_TRUSTED=1` and a shared agent token, as `stack.sh` sets them: the
deployment has no front door, no Tailscale and no OAuth, and the report says so. Its embedder is
`loadgen stub-embed` on the load machine, which `up` starts **before** Dispatch, because Dispatch
reads the stub's certificate at startup (`SSL_CERT_FILE`) and a Dispatch started before it has
nothing to trust (The embedding gate and the stub embedder, above). `check` proves every endpoint
setting of every container, and a setting whose value is a credential by its presence alone, so no
token reaches its table.

Dispatch's own environment carries `ENVOY_MACHINE_ID=dispatch` and `ENVOY_ALLOW_REMOTE_NATS=1`
too, because NATS runs on a machine of its own here: without that variable every connect
refuses a NATS server that is not this machine's and the process exits
(`internal/bus/reach.go`). The wait on `/healthz` that follows reads `.ok and .nats`, as
`stack.sh`'s `dispatch_healthy` does — the body carries no `status` field, and a Dispatch whose
database is up but whose NATS is not would serve the API while every notification of a step went
nowhere. Each poll reads the container's state first and refuses at once, printing the last 20
lines of its log, when it is no longer running: that log is where every reason Dispatch refuses
to start is written, and waiting out the bound tells a reader nothing it does not already know.

### The reset

Every step starts from the same state. `reset` stops Dispatch and the listeners, drops the
database and makes it again from the template, restarts NATS on an emptied JetStream store, then
starts the four load listeners, the Dispatch listener and Dispatch, and waits on `/healthz`. The
NATS and listener restart is part of it because the listener keeps interests, sessions and role
claims in NATS KV, and every unit session leaves a durable consumer with a 72-hour inactivity
threshold: without it, step N+1 would start with step N's consumers.

Stopping those containers does not detach what they left on the instance. Dispatch and the
listeners reach it through the Cloud SQL Auth Proxy container on their own machine, which the
reset leaves running, and `docker rm -f` takes a container's sockets with it without sending the
server a Terminate, so every session the proxy opened for that container stays attached, idle,
until the proxy notices that its client has gone. PostgreSQL drops and renames no database while
a session is attached to it (`database "dispatch" is being accessed by other users`), and `with
(force)` is no answer to that on its own: it signals the attached backends and then waits five
seconds of the server's own, and refuses the whole statement when they outlast those seconds.
That is what ended this issue's series at its 3x step, with 274 sessions still attached
(dispatch://INFRA-988).

So the reset's drop, and the seed's rename of that same database to the template, clear the way
before the statement: up to `DB_FREE_SECONDS` (60 s) for the sessions to go by themselves, read
from `pg_stat_activity` every 2 s, since a session the proxy closes ends tidily; then a
`pg_terminate_backend` pass over that database for whatever outlasted the wait, and
`DB_TERMINATED_SECONDS` (15 s) for the backends it signalled to go; then the statement itself,
the drop still `with (force)` for a session that attached behind the pass. A drop or a rename
the instance refuses even then refuses the command by name, with the number of sessions it read
for that database at that moment, rather than leaving a series to die halfway through its grid.
The template needs none of this before a step's database is copied from it: no container of the
deployment is ever given its name.

The store is the NATS container's to write and the driver's to clear: that container makes
`jetstream/` inside it as root at mode 700, which the ssh user cannot descend into, so `reset`
removes the store with `sudo` and makes it again as the ssh user at the mode `up` leaves it at
(dispatch://INFRA-988).

### The profiling tunnel

Dispatch's profiling port binds `127.0.0.1` only (`cmd/dispatch/pprof.go`), and Dispatch runs with
host networking, so that port answers on its own machine's loopback and nowhere else. What a step
reads there:

- The CPU profile of a step's window (`cpu.pprof`) is `loadgen run`'s own, taken through the
  tunnel below at its window's start. The driver asks for none: Go serves **one CPU profile at
  a time** (`cpu profiling already in use`), so a second request beside loadgen's is answered
  `500`, and a driver that got in first would take the profiler and leave loadgen's
  window-exact profile refused instead. A step whose tunnel died under it therefore keeps no
  CPU profile at all.
- The three state snapshots (`goroutines.txt`, `heap.pprof`, `heap.txt`) are `loadgen run`'s
  own too, read through the same tunnel at the end of its own window, directly after the CPU
  profile of that window (`run.go` `step.profile`). The driver reads none of them either, and
  that is what leaves the window one owner. Its clock starts when it forks the load's `ssh`,
  and `loadgen` opens its window seconds later — after its stack check, its dashboard probe,
  a 5 s `box_busy` read and the registration of every session — so a driver reading "at the
  window's end" read inside the window it was measuring: a stop-the-world goroutine dump and
  a 500 MB `heap?debug=1` render inside `loadgen`'s own CPU profile, and three files a healthy
  step then dropped for `loadgen`'s own, which are the ones it keeps (dispatch://INFRA-988).
  `profiles.txt` in the step directory names the writer of each of the four files and what it
  covers, and names `none` with the reason for one the step does not hold.
- The 5 s sampler inside `loadgen run` reads Dispatch's goroutines, its pool acquire waiters and
  its heap **while the step runs**, and it runs on the load machine.

So `step` opens a tunnel for the life of the load — `ssh -N -L <ports.pprof_tunnel>:127.0.0.1:
<ports.pprof> <the machine Dispatch runs on>`, run on the load machine — and gives `loadgen run
-pprof http://127.0.0.1:<ports.pprof_tunnel>`. It is proven before any load, with a read of
`/debug/pprof/goroutine?debug=1` through it, and a step whose tunnel does not answer is **refused
by name**, its directory removed so it can run again under it: without that read the sampler
measures no pool acquire waiters, pass criterion (e) is FAIL for want of a measurement, and the
step is worth nothing. The tunnel is closed when the step ends, however it ends, and leaves no
process and no pid file on the load machine.

That `ssh` is the generator's own, not this pod's, so the identity it presents is the run's own
OS Login private key, which `step` puts on the load machine in a file of mode 600 under the
run's directory there and names with `-i`, the host key going into a `known_hosts` of the run's
own there under `accept-new`: with no identity that `ssh` is refused `publickey` — the machines
carry `block-project-ssh-keys` and the load machine has no `~/.ssh` of its own — and
`ExitOnForwardFailure` then leaves no tunnel at all, which refused all four steps of the first
rehearsal on the deployment. `down` removes that key with the run's other credential files.

The tunnel is the harness's, not the deployment's: `up` starts none, `down` stops none, and no row
of `check`'s table reads it — `check` says so under its table, naming the ports it runs between,
so a reader is not left looking for it among the deployment's own readings.

### What a step records of Postgres

R6 asks each step for the instance's CPU and memory, its slowest statements and its lock waits,
and the database's size at the start and at the end of the step. The CPU and the memory are
`loadgen cloudsql-cpu`'s, from Cloud Monitoring, in the step's `cloudsql-cpu.json`. The other
three are two collectors of the step's own, which run on this pod and read the instance directly,
as `cloudsql-cpu` does, over the database's URL in a file of mode 600 under the run's directory
here that the step removes when it ends. What each of them reads and writes is The step's
Postgres readings, above; when the step runs them is here:

| When | What runs | What it writes |
| --- | --- | --- |
| after the reset of the deployment, before any load | `loadgen pg-size -phase start` | `<step>/pg-size.json`, `start_bytes` |
| the same moment, for the length of the step | `loadgen pg-statements` | `<step>/pg-statements.json` when the step stops it: `statements`, slowest first, and `lock_waits` |
| when the load has ended | `loadgen pg-size -phase end` | `end_bytes` in the same file |

Both run **after** the reset, so what a step's statements show is the step's own writes and not
the reset's: `pg-statements` resets `pg_stat_statements` at its start, then samples `pg_locks`
while the load runs. A collector that ran and found nothing writes its file with an empty array;
one that never ran leaves no file, and `loadgen step-check` reads the difference, so neither file
is written to be tidy. Each one failing is a note and never a step failure, as `cgroup-merge` and
`cloudsql-cpu` are: what the step measured stands without it.

Before either of them, the step runs `create extension if not exists pg_stat_statements` in the
step's database. `pg_stat_statements.track` and `.max` are flags of the instance, but the view
itself belongs to the database the extension was made in, and every reset makes the step's
database again from the template, so without that statement `pg-statements` refuses at its start
and the step keeps no statement at all. It is idempotent: a template that already carries the
extension pays one statement a step.

### Stopping a step

A step stopped before its window is out — an operator's `SIGTERM` or `SIGINT`, a refusal, a
failure anywhere in it — takes its remote work with it: the `loadgen run` on the load machine,
the profiling tunnel there, the VM sampler and the Postgres collector on this pod, and the pid
file of each. Before this, a `series` stopped with a `TERM` left all of it running — the load
with its whole window to go, loading the deployment the next step would measure — to be killed by
hand on both machines ([INFRA-988](dispatch://INFRA-988)). Two things do it, because either alone
leaves half:

- `ssh` carries no signal to the command it runs, so killing the local `ssh` is nothing to the
  load. The load is started through a small `sh` that records the pid of the `loadgen run`
  itself on the load machine before it `exec`s it, and the step's stop kills that pid over a
  connection of its own — `TERM`, then `KILL` after 10 s — and removes the file.
- A bash script with no trap for a signal dies of it and never runs its `EXIT` trap, so `step`
  traps `INT` and `TERM` beside `EXIT`, and ends with the status a shell killed by that signal
  has (130 and 143). The load is waited on in the background, so the trap runs the moment the
  signal arrives rather than when that `ssh` returns, which for a step's load is an hour away.

## What this harness does not do

- A run of `loadgen run -allow-foreign` against another stack, with every endpoint and token flag
  and its own seed, gets:
  - no `/proc` CPU or RSS columns, because it has no pids,
  - no Pools and admission metric readings unless `-metrics` points to an endpoint that serves #2402's metrics,
  - no committed counts, issue-topic receipts, delivery latencies or recovery verdicts at all when
    its database lacks `public.loadtest_event_commits`. The read of the commit rows fails, every
    cell that depends on them shows `-` with the mark `(commit rows not read)` (The tables,
    above), and `loadgen run` exits non-zero naming the read (`events.commits_error`). Such a
    database needs `commit-trigger.sql` (`loadgen trigger-sql` prints it) installed before the
    run, and `track_commit_timestamp = on`,
  - no delivery latency from commit when its database has the trigger but
    `track_commit_timestamp` is off: `commit_times_missing` counts those events, and the
    committed counts, receipts and the other latencies stay,
  - no editors' durable latency, store waits or paired markers when its database has
    `track_commit_timestamp` off or lacks `commit-trigger.sql`'s `doc_updates` trigger: the durable
    probe does not start, `editors.durable_note` names what is missing, and the Hold check reads
    judgments 2 and 3 `UNKNOWN`, or `FAIL` on failing delivery limits, never `PASS`,
  - no reset per step. `cluster.sh` resets its copy before each step (Running on a cluster copy,
    above).
- `cluster.sh` runs the 10-minute steps, the hour with its trend, and INFRA-639's replay of
  LINUX's log on the 16 and the 4 vCPU database.
  Sampling of the production database is not in this package.
  Restarts during load are: `--restart-at` restarts Dispatch on the local stack (The restart
  scenario, above), and `restart-step.sh` restarts the listener (The listener restart, above).
- The editors type only into paragraphs of specs, one word at a time, and send user and cursor awareness.
  They neither format nor delete, and each editor keeps one document.
- The replay of LINUX's write log is this package's second request source (`-source replay`). The
  route-mix file and `routes.go` stay its GET generator.
- `run-series.sh` passes no `-replay-*` flag: a replay step is one `run-step.sh <name> --replay`
  (The replay, above).
