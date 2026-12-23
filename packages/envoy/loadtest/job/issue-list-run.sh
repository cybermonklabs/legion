#!/usr/bin/env bash
# issue-list-run.sh: every heavy check of dispatch://INFRA-7548 (the issue list) in a Kubernetes Job
# (issue-list-job.yaml), which clones the public repository at ISSUE_LIST_COMMIT and runs this
# script from that tree in one mode; and the render of that Job, which its submitter runs.
#
# Modes (the first argument):
#   load          c-limits. stack.sh setup with LOADTEST_DISPATCH_COMMIT at the side's commit
#                 (ISSUE_LIST_SIDE: base or head), LOADTEST_PG_BINDIR at the image's PostgreSQL
#                 18 and LOADTEST_PG_LOCALE=en_US.UTF-8, production's collation, start, and seed
#                 --corpus issue-lists; the run fails unless the seeded template is in libc
#                 en_US.UTF-8 (locale.txt, which also gives 'a' < 'B' in it, true there and false
#                 under C), and each report names its locale. Then each boot fill its reads take the
#                 stored path by (fills_load: priority_members', its fields', its order's and
#                 issue_resolved's) must read done in the seeded template, which every reset clones,
#                 or the run fails naming the fill (fills_done, fills.txt; v2-explain and v2-tenfold
#                 read fills_v2 alike). Before the load, on a clone of the seeded
#                 template that this Dispatch serves, it sends one request of each form of
#                 routes-INFRA-7548.txt, one at a time, as loadgen issue-list-forms renders it over the
#                 seeded corpus (the load client's own code: its path, identity, encoding and trees
#                 header), and reads the statements each sent from the stack Postgres's own log: for
#                 that phase alone log_min_duration_statement = 0 and log_destination adds jsonlog.
#                 A form's statements are the "execute" lines of database dispatch the log gained
#                 from the request's start to 2 s after its answer (the bytes between the files'
#                 sizes then) that are reads (after leading whitespace and comments the text starts
#                 with select, with and no insert, update or delete in it, declare, or fetch) and
#                 name issues or fetch; less each whose text, without its parameters, the same
#                 filter read in a request-free window of 10 s before the forms (Dispatch's own
#                 loops); each text with its parameters kept once. Each kept statement (a stream's
#                 declared cursor standing for its fetches) is prepared and run under EXPLAIN
#                 (ANALYZE, BUFFERS) with those parameters, once under plan_cache_mode
#                 force_custom_plan and once under force_generic_plan, at the work_mem its read's
#                 transaction set where it set one (a plain /api/v2 read's), in a transaction it
#                 rolls back, and its time and shared buffers are recorded; a form the build refuses is
#                 recorded with its status, its error code and the count of listing statements it
#                 sent. Then run-step.sh issue-lists --probe with the mix at the sum of its rates
#                 (10.98 requests a second, which the mix's header names), 1,000 sessions, writes at
#                 20.6 a second (ten times production's ~177,700 a day), a 5-minute warm-up and a
#                 30-minute window, and loadgen accesslog -judge over the window with the step's
#                 summary.json and samples.json (-expect-head on the head side). It records select
#                 version() and the extensions of the running database, the container's CPU and
#                 memory (its cgroup, at the start and at the end of the step), both commits and
#                 the runtime, which report.md's head names: the Go release that built Dispatch's
#                 server and the one that built loadgen (go version of each binary) and the kernel
#                 (uname -sr: gVisor's or the node's). It writes the request lines the judge's
#                 group test reads from the step's dispatch.log,
#                 hosts and addresses made placeholders: at the base the priority page's lines, as
#                 issue-list-base-advances.txt; at the head the forms' lines with first_byte_ms,
#                 stream_end, status=499 or query_keys, as issue-list-stack.txt.
#                 Its Job runs on build-nosandbox with its scratch on an emptyDir of the node's local
#                 SSD (render_mode's disk). After stack.sh setup, disk.txt names the data
#                 directory's device and pg_test_fsync.txt holds pg_test_fsync on it, and a device
#                 other than an md array fails the run (disk_reading). Through the step, a 1 s
#                 sampler of the backends that hold or wait for PostgreSQL's NOTIFY commit lock
#                 writes notify-lock.tsv and pg_stat_io's WAL rows every 15 s write wal-io.tsv (stack.sh
#                 turns track_wal_io_timing on), and report.md's last section counts both over the
#                 window beside the disk (disk_report).
#   heap-only     c-heap-only. load's setup, seed and step at ISSUE_LIST_SIDE's commit (the same Job
#                 shape, mix, sessions, writes and warm-up) with a 10-minute window, no EXPLAIN of
#                 the forms and no judge, and with LOADTEST_STATS_SNAPSHOT=1: run-step.sh vacuums and
#                 analyzes the step's database after its reset and the probe and writes
#                 stats-before.json, and writes stats-after.json once the load is over and Dispatch
#                 has stopped (pg_stat_user_tables, with the autovacuum and autoanalyze runs and
#                 time, and pg_relation_size of issues and of issue_last_event,
#                 pg_stat_user_indexes of each of their indexes with its pg_get_indexdef,
#                 pg_stat_wal and pg_current_wal_lsn()), and, where the image's PostgreSQL has
#                 pg_walinspect, stats-wal.json, all record-type counts in the snapshots' exact
#                 LSN range, including workload and background writes, whose WAL a replication
#                 slot kept (step.tgz carries them).
#                 Then the kinds phase: stack.sh start-dispatch starts Dispatch again on the
#                 step's database as the load left it (no clone of the template, whose rows a new
#                 boot states again), and with no load each kind of write runs alone,
#                 ISSUE_LIST_KIND_WRITES times (default 200), one kind after another, through
#                 Dispatch's HTTP API with person-0's identity header, as the mix's writes by a
#                 person send it, on issues of the corpus's largest project: append, a comment on
#                 an issue (an event append and its update of issues); create, an issue; status,
#                 an open issue's status back and forth between todo and backlog; rank, an issue's
#                 rank after and then before another's, the move the web app's board sends.
#                 Without pg_walinspect it first turns autovacuum off on issues and on
#                 issue_last_event (where the build has it), so that the whole records its report
#                 then gives for each kind hold none of theirs. Then the quiet gate: a reading
#                 every 10 s until no row of issues, issue_last_event or events is inserted,
#                 updated or deleted over a 30 s span, for at most 10 minutes, past which the run
#                 fails, naming the counts that moved. Then
#                 it reads pg_stat_wal (wal_records, wal_fpi, wal_bytes), pg_current_wal_lsn(),
#                 the autovacuum and autoanalyze counts and time of issues and of
#                 issue_last_event, the rows inserted, updated and HOT-updated in each of them
#                 (n_tup_ins, n_tup_upd, n_tup_hot_upd) and the rows inserted in events, around a
#                 quiet window of 60 s with no request, and around each kind: just before its first
#                 write and 12 s after its last, once every backend has reported its counts, and
#                 then every 5 s until two readings in a row hold the same row counts, for at most
#                 60 s, past which the run fails, naming the counts that moved. Each kind reports
#                 its LSN range and operation count. Records, full-page images and bytes per
#                 operation are raw and corrected by subtracting the quiet-window rate over the
#                 kind's span, beside the cluster's WAL records a second in the quiet window. With
#                 pg_walinspect, a replication slot keeps the phase's WAL until
#                 pg_get_wal_stats has read every span by resource manager and by record type, and
#                 pg_get_wal_block_info by relation and record type: each record once for each
#                 relation it holds a block of, a relation by its tablespace, database and
#                 relfilenode, resolved in the measured database while it has it, and kept by
#                 those numbers where it is not (another database's, or one dropped).
#                 No grouping identifies the emitting process.
#                 A write not answered 2xx fails the run, naming its kind. From the snapshots, the step's
#                 dispatch.log and the kinds phase it writes heap-only.json, one object: the run,
#                 the side, the commits, the PostgreSQL version, the
#                 container's CPUs and kernel (gVisor's or the node's), the snapshots' times and
#                 span, the write requests (POST, PUT, PATCH and DELETE) and the read requests of
#                 the access log's msg="dispatch: request" lines between them, the WAL bytes (the
#                 LSN difference) and records, each per write request too, its full-page images
#                 and all its records by record type (null without pg_walinspect), for each table
#                 its updates, its heap-only (HOT) updates and their share, its measured
#                 autovacuum and autoanalyze counts and time, its heap's, its indexes' and each
#                 index's size at both snapshots and each index's definition (null for a table
#                 the build has not), and kinds, the kinds phase's object (kinds.json: the quiet
#                 gate, whether pg_walinspect read the phase, the tables it turned autovacuum off
#                 on, the quiet window, and each kind's request, issues, writes, answers, span,
#                 LSN range, WAL, resource-manager counts, records by relation and record type,
#                 measured autovacuum and autoanalyze counts and time of issues and of
#                 issue_last_event, and its rows inserted, updated and HOT-updated in issues and
#                 in issue_last_event and inserted in events, read after its requests stop, and
#                 the row counts of its last two readings with the seconds since its driver
#                 stopped (row_readings), with each phase's record types and the append's updates
#                 and HOT updates of issues per
#                 append); and heap-only.md, the same as tables. It passes once both are in the
#                 bucket; heap-only-judge, below, gives the check's verdict.
#   v2-explain    R7's measurement, before c-v2-tenfold's run. load's setup at ISSUE_LIST_SIDE's
#                 commit (the same Job shape) with routes-INFRA-7548-v2-tenfold.txt, every /api/v2
#                 form that c-v2-tenfold names, each of the three-reader forms as each reader,
#                 seeded with --corpus issue-lists at the profile tenfold
#                 (LOADTEST_ISSUE_LIST_PROFILE, which stack.sh hands loadgen seed-issue-lists as
#                 -profile: issuelistseed.Tenfold, 163,710 issues, the largest project of 75,580,
#                 its walk reader person-11, a restricted member on that project's access list
#                 alone, then the restricted reader person-10 and the private project, whose list
#                 names person-7 alone); and after it routes-INFRA-7548-v2-priority-gate.txt, the
#                 query-plan gate's priority forms: GET /api/v2/issues and the largest project's
#                 route, each with priority=none, with every priority level (priority=0, 1, 2, 3
#                 and none), with the four levels without none (priority=0, 1, 2 and 3), with
#                 priority=3 and with advances=none, as the v2 mix's three readers (person-10 on
#                 its own project's route) and as the walk reader, whom the seeded template must
#                 hold as the corpus names it (v2_walk_reader_check, walk-reader.txt); a form both
#                 mixes name is the same line in each and is read once. Then load's EXPLAIN of the
#                 forms of both mixes, each form at its first page and at its last:
#                 the last as a form of its own, <form>-last, at offset= the last multiple of the
#                 page's limit below the first page's total, or, where the total is null
#                 (changed_after), at changed_after= the first page's changed_through, while it
#                 says changed_complete false; a form of one page has no last. The boot fills of
#                 priority_members and issue_resolved read done there, as the seeded template holds
#                 them. Then the gate's forms so again with those fills not done
#                 (v2_gate_not_done): Dispatch stopped, each fill's progress row set done false, a
#                 session of this script holding the rows for update from then until after the
#                 pass, so no batch of the fills can move them (a select of each for update nowait
#                 must be refused), and Dispatch booted again on them (stack.sh start-dispatch);
#                 each fill's done and cursor are read after that boot and after the pass, and the
#                 run fails unless each reads done false with its cursor unmoved. It writes
#                 explain-v2.md and explain-v2.json: for each form and page of each pass its status,
#                 bytes and server time (elapsed_ms, db_ms and db_calls of its line in Dispatch's
#                 log); for each of its statements, custom and generic, the execution and planning
#                 time, the shared hit and read buffers and the rows; each top-level term's share
#                 of the execution time (plan_terms: each CTE, InitPlan and SubPlan off the main
#                 plan's tree, and the main plan, by its actual total time times its loops); each
#                 hash node's buckets, batches and peak memory (Hash, HashAggregate and hashed
#                 SubPlan), from which work_mem is sized, and the file of the whole plan in
#                 explain.tgz or explain-not-done.tgz; and each gate read's server time by reader
#                 and fill state beside the gate's bound, 300 ms of server time at rest, with the
#                 fills' readings: after each pass's requests, with the statement log off, each
#                 page of a gate form is read once as a warm-up and then three times, one at a
#                 time (v2_gate_reads), and judged by the median of the three. No step: it passes
#                 once both files are in the bucket, every statement EXPLAINed within
#                 explain_statement_timeout, and every gate read with the fills done answered 200
#                 on each of its three reads with their median within the bound, with each form's
#                 first page read in both passes; such a read over the bound, or not answered 200,
#                 fails the run (3). The reads with the fills not done are reported, not judged.
#   v2-tenfold    c-v2-tenfold, R7's run of the /api/v2 list at ten times the data, at
#                 ISSUE_LIST_SIDE's commit in load's Job shape: v2-explain's setup and seed
#                 (routes-INFRA-7548-v2-tenfold.txt over the Tenfold corpus), no EXPLAIN, and
#                 load's step at the mix's 53 requests a second (each form at 1 a second, the plain
#                 forms too, as the mix's header says), load's sessions, writes and 5-minute
#                 warm-up, and a 30-minute window. Each form pages through its whole answer at
#                 limit 250, a page a request in its own slots, and then from its first page again
#                 (loadtest/issuelist.go, formPager): by offset, as the deployed readers page it,
#                 and the changed_after forms by changed_through to changed_complete. Every form
#                 reads with a person's token, the reader who sees every project but the seed's
#                 private one (a token that lists no project, as every one the harness mints,
#                 sees the public projects alone), but the pinned forms, as person-0, who owns
#                 every project; the changed_after, priority, advances and
#                 advances with own forms read twice more, as person-7, on the private project's
#                 list, who sees every project, and as person-10, whom the seed lists on one small
#                 project alone. The priority and advances forms also read as person-11, who sees
#                 the largest project alone. Priority values rotate [0,none,0,all,0,levels,0,3];
#                 advances values rotate [id,none], with independent pagers. Original values page
#                 in order and added values stride over their offsets, first and last included.
#                 The step's --before-window script, job/v2-tenfold-start-state.sh, makes the start state of
#                 issues after the step's reset and before its probe and warm-up (v2-start-state,
#                 below): updates that leave its heap pages not all-visible, read right after them,
#                 before any autovacuum, and each build's own settings of issues back; with
#                 ISSUE_LIST_V2_START_STATE=skip, which the base side alone may take (render and the
#                 Job refuse it at ISSUE_LIST_SIDE=head, whose run judges the start state and its
#                 recovery), it makes no update and refuses nothing, and takes its reading alone,
#                 named "start state skipped", which report.md and v2-tenfold.json name the start
#                 state skipped by.
#                 Beside the step, a reader in the background reads, at the window's start and at
#                 its end, the share of the heap pages of issues that are all-visible (relallvisible
#                 over relpages of pg_class, each read just after an analyze (skip_locked) of
#                 issues, asked again while an autovacuum holds the table) with its
#                 autovacuum_count of pg_stat_user_tables and the tries its analyze took. Then
#                 loadgen accesslog -judge -v2-forms over the window with the step's summary.json
#                 and samples.json and the three readings (-visibility; -expect-head on the head
#                 side): for each /api/v2 route,
#                 filter and form, its offered and completed counts, the p50, p95 and p99 of its
#                 server time and of its db_ms, and its 5xx count, over the whole window and,
#                 beside them, over its last 5 minutes alone, each form judged on the read limits
#                 over both (p95 at most 300 ms, p99 at most 1 s, at most one 5xx in 1,000); each
#                 form's pages, last pages and pager faults over the whole window (summary.json's
#                 cursor of its line), a form whose pager reached no last page in the window
#                 failing, its faults not judged; and the all-visible share after the updates and
#                 at the window's start and end, with the autovacuum runs on issues from the first
#                 reading to the window's start and in the window, the judge holding the visibility
#                 recovery of issues as a verdict of its own beside latency: at least 50% of its
#                 heap pages not all-visible at the reading after the updates, at least one
#                 autovacuum of issues completed from that reading to the window's start, and at
#                 least 90% of its heap pages all-visible at the window's start (a skipped start
#                 state's recovery is not judged). The judge refuses the readings, giving no
#                 verdict, where the window-start reading's analyze took more than one try (an
#                 autovacuum held issues at each but the last, so the reading waited for it) or
#                 that reading gives no tries, and at the head where the start state was skipped.
#                 No manual vacuum follows the reading after the updates. Then the totals after
#                 the window (v2_totals): stack.sh start-dispatch starts Dispatch again, which the
#                 step stopped, on the step's database as the window's writes left it, with no
#                 write, so the totals read the rows the window's writes left and no total moves
#                 while it is read; NATS and the listener keep running, with the sessions the
#                 window's load registered. It reads the listener's roster (the sessions it lists
#                 live or unresponsive, and the roles they hold, as Dispatch judges a route by
#                 them), and psql runs loadtest/routes-INFRA-7548-v2-tenfold.counts.sql, each form's
#                 count by SQL as its own reader, with its variables from the corpus and from that
#                 roster, which route_status=no_holder's count takes; the run fails on its checks
#                 of the readers (a private project other than the seed's, a token person who is
#                 not a full member or is on a private project's list, person-0 or person-7 not
#                 seeing every project, person-10 not a restricted member who reads one project,
#                 person-11 not a restricted member who reads the largest project alone).
#                 Each form is then read one request at a time as the load client sends it, as its
#                 own reader, the route_status forms first, after which the roster is read again
#                 and must not have moved: by offset at up to 20 pages spread evenly over the pages
#                 of its count, the first and the last among them, and a
#                 changed_after form along its whole chain from the corpus's cursor; and then the
#                 first page past its end: by offset, at the first multiple of the limit at or past
#                 its count, and a changed_after form from its chain's last changed_through.
#                 loadgen issue-list-totals then holds each page's total to its form's count (null
#                 for changed_after), and fails a form that did not read the page past its end. It
#                 writes report.md (the issues of the seeded template every reset clones, the
#                 corpus's and the stack's own seed's, read by select count(*), then the judge's
#                 report, then the totals' table) and v2-tenfold.json (the run, the commits, the
#                 corpus, the database's issues, the window, the all-visible readings, the judge's
#                 command, rows and verdict, and each form's count, pages and totals), and passes
#                 only when the judge passes (every row within
#                 the read limits over both spans, each form's pager at a last page in the window,
#                 and the visibility recovered) and every page's total is its count; a failed
#                 run's last line names each verdict that failed, from the judge's error.
#                 Its negative controls run the same Job at ISSUE_LIST_SIDE=base: with
#                 ISSUE_LIST_BASE_COMMIT=aefc0ed54a9338aef5fd6de168e4e93dbca59c5d, the head of
#                 #6938 when R7 was written, whose page statement gathers, sorts and counts the
#                 whole filtered list in one statement (the base side builds that commit's Dispatch
#                 with this tree's harness, as load's base side does), and
#                 ISSUE_LIST_V2_START_STATE=skip, since that build's step refused the start state,
#                 it must fail GET /api/v2/issues's plain form on the read limits; with
#                 ISSUE_LIST_BASE_COMMIT a scratch commit of the head with
#                 job/v2-tenfold-count-cap.patch applied (git apply), pushed and never merged, whose
#                 totals count at most 1,000 issues, the totals must differ on each form whose count
#                 is above 1,000; and with ISSUE_LIST_BASE_COMMIT a scratch commit of the head
#                 without the migration that sets the autovacuum settings of issues, pushed and
#                 never merged, no autovacuum completes before the window and at least 50% of its
#                 pages remain not all-visible, so the judge fails its visibility recovery and the
#                 run fails on it; report.md gives its three visibility readings, autovacuum
#                 counts and plain-list latency percentiles beside the head's. This control need
#                 not fail latency; the head keeps every latency limit.
#                 Its Job, its disk reading, its two samplers and its report's last section are
#                 load's (build-nosandbox, local SSD, disk_reading, disk_report).
#   check-stream  c-stream. Builds the D/api test binary at ISSUE_LIST_COMMIT and runs it against
#                 the Job's own PostgreSQL 18 (an initdb of its own, with pgvector, collating under
#                 en_US.UTF-8 with the libc provider as CI's does (start_test_pg), started with the
#                 settings of CI's Postgres services, .github/scripts/postgres-service-settings.sh
#                 --command) with DISPATCH_ISSUE_LIST_SCALE_TESTS=1, without which the five scale
#                 tests skip: the nine stream tests in one run, the heap test in a run of its own,
#                 and the four priority-list harness tests in a third. Then the block B at 250, 500
#                 and 1,000 on the 7,558-issue listing: for each B but the tree's own default
#                 (defaultIssueStreamBlockSize), the same binary runs the first-row test and the heap
#                 test again, each in a run of its own, with DISPATCH_ISSUE_STREAM_TEST_BLOCK=B, which
#                 those two tests serve their streams with (setIssueStreamBlockSize); the heap run's
#                 streamed 7,558-issue listing gives the first byte (first_byte_ms) and the summed
#                 db_ms of its request line and the heap it adds (the test's "streamed heap delta"),
#                 and the report names the B that the plan's rule takes (the smallest whose db_ms is
#                 within 5% of the largest B's). With
#                 ISSUE_LIST_BASE_COMMIT set it also runs the same three runs in a base tree (git
#                 archive of the base's packages/envoy) into which each named test's file that the
#                 base lacks is copied, with issuelistseed/ and, for the stream tests' seams, a shim
#                 of issue_list_stream_seams_test.go whose functions set nothing and answer false; it
#                 records each verdict beside the one the test's doc comment names ("Base verdict:"),
#                 or passes where it names none (the priority-list harness tests).
#   v1-same       c-v1-same. Builds the base server from a git archive of the base's packages/envoy,
#                 records both commits and the server's sha256, and runs TestEveryChanged
#                 V1IssueListFormAnswersTheBaseBytes and TestTheV1CompareMatrixCoversEveryIssueList
#                 QueryKey in cmd/dispatch at the head with DISPATCH_BASE_SERVER at that server,
#                 DISPATCH_TEST_DATABASE_URL at the Job's own Postgres and ISSUE_LIST_V1_SCALE=1,
#                 which turns on the Scale(7558) and Scale(75580) part, under go test -timeout of
#                 3 h 20 min (ISSUE_LIST_TEST_TIMEOUT), which one pod's run fits under, inside the
#                 mode's deadline, so a test that hangs prints its panic and its log reaches the
#                 bucket.
#   lint-counts   c-quality's counts. golangci-lint at the quality adapter's pin
#                 (tools/quality/internal/tools/golangci.go, GolangciVersion), installed as the
#                 adapter installs it, with the base's .golangci.yml, over ./internal/dispatch/... and
#                 ./cmd/dispatch/... of packages/envoy at the base (a worktree) and at the head, under
#                 the GOWORK the adapter gives the module; each count, by linter, and each head
#                 finding that the base has fewer of (by linter, file and text) are printed and
#                 written to the bucket. With ISSUE_LIST_QUALITY_REPORT=1 it also builds
#                 tools/quality/cmd/quality and runs its report --tools golangci-lint on the two
#                 commits, and reads its golangci-lint row.
#   render MODE   the submitter's, in its own pod: prints the Job of MODE (below). Touches no cluster.
#   heap-only-judge RUN RUN RUN RUN
#                 the submitter's, in its own pod, after four heap-only runs: two at the base, then
#                 two at the head, four different runs, each a run's name under ISSUE_LIST_BUCKET,
#                 whose heap-only.json it reads with gcloud storage cat. It prints the four runs'
#                 tables and c-heap-only's verdict term by term, for each head run on its own: (a)
#                 its HOT share of issues updates at least the lower base share less 0.02
#                 percentage point; (b) the heap of issues and each index of issues the base has
#                 at its first snapshot at most the larger base value plus the larger of the two
#                 base runs' difference of it and one 8 KiB page (8,192 bytes), its line giving the
#                 base values, which allowance it took and each head run's value (a head run that
#                 lacks such an index fails (c) and is not judged on its size); (c) its
#                 indexes of issues the base's and issues_list_order and issues_project_list_order
#                 and no other, and each index of issues the base lacks reported at both snapshots
#                 and failed when its definition names a column the append writes (last_seq,
#                 last_event_at, last_event_at_seq or updated_at); and (d) for each kind of the
#                 kinds phase (append, create, status, rank), per write over the kind's range, as
#                 pg_stat_user_tables counts rows at least 10 s after the kind's driver stops and
#                 again, the two readings equal: (1) the inserts plus updates of issues, for every
#                 kind, and (2) its updates that are not heap-only, for the append and the create,
#                 each at most the higher base value plus the larger of the two base values'
#                 difference and 0.5, and (3) the inserts plus updates of issue_last_event at most
#                 the inserts of events (none for a run without issue_last_event). No term judges
#                 WAL: the WAL records per write request of the mixed window, its exact LSN range
#                 and all its resource-manager and record-type counts, each kind's records by
#                 resource manager, by record type and by relation, and the measured autovacuum
#                 and autoanalyze counts and time are reported in the tables, without attributing
#                 any record to an operation or a process. Its last line
#                 is `heap-only-judge: pass` (exit 0) or `heap-only-judge: fail: <the terms that
#                 fail>` (exit 1); four runs it cannot read, one run given twice, a run whose side
#                 is not its place's, two base runs that name two dispatch_commits, two head runs
#                 that do, head runs that name the base runs' (or a run that names none), a run
#                 with no write request or no update of issues to judge, a run without the kinds
#                 phase's object (any run before the phase), a run without the row counts of a
#                 kind (any run before those readings), a kind whose counts were not read at least
#                 10 s after its driver stopped and again with the two readings equal, a head run
#                 whose snapshots hold no definition of an index the base lacks, a run with no size
#                 at its first snapshot of the heap of issues, a base run with none of an index of
#                 issues the base has, and a head run with none of such an index it has, are
#                 refused (exit 2), each naming its run (and kind or size). Touches no cluster.
#   v2-start-state STEP_DIR
#                 run-step.sh's, through job/v2-tenfold-start-state.sh, in v2-tenfold's Job,
#                 with STEP_DIR the step's directory and the stack that LOADTEST_ROOT's stack.json
#                 names: c-v2-tenfold's start state of issues (v2_start_state). It sets
#                 autovacuum_enabled = off on issues; in one repeatable-read transaction it updates
#                 one row of each of three heap pages in five, spread evenly over the heap, with an
#                 update that changes no value (updated_at set to itself, a column no trigger of
#                 issues names), and holds the hash of every row of issues after it to the hash
#                 before it; it analyzes issues and reads the all-visible share with its
#                 autovacuum_count while autovacuum is still off (STEP_DIR/visibility-start.jsonl,
#                 the reading "after the updates"); it resets autovacuum_enabled, so each build
#                 keeps its own settings; and it writes STEP_DIR/start-state.json, with the share
#                 of the heap pages not all-visible at that reading, which the judge's visibility
#                 recovery holds to at least 50%. It exits 0, or non-zero with its reasons on
#                 stderr, which stops the step before its window, when a value of issues moved, an
#                 autovacuum or a vacuum of issues ran between the updates and that reading, the
#                 dead rows then reach autovacuum's trigger without the table's settings (50 plus a
#                 fifth of the rows, as the server's settings give it), or the storage parameters
#                 of issues did not come back. With ISSUE_LIST_V2_START_STATE=skip, which the base
#                 side alone may take, it makes no update and refuses nothing: it reads the
#                 all-visible share alone (the reading "start state skipped"), writes
#                 start-state.json as that reading with skipped true, and exits 0; any other value
#                 but empty exits 2.
#   help          prints this header.
#
# Every mode prints its last line as `issue-list-run: <mode> pass` and exits 0, or as
# `issue-list-run: <mode> fail: <why>` and exits 3 when the check ran and failed (a route over the
# read limits, which the base load run's GET /api/v1/issues line must be: c-limits' negative
# control; a form over the read limits, a form whose pager reached no last page, a visibility of
# issues that did not recover before the window or a page whose total is not its form's count by
# SQL, which v2-tenfold's controls must give; a read of the query-plan gate's forms with the fills
# done over its bound in v2-explain; a test that failed; a base verdict other than the test's
# doc names; a new lint finding) or 4 when the harness could not run it, which it reads from the
# text its tools print as well as from their status (a build that failed, a seed or a step that did
# not say it was done, a probe that did not pass, a step set aside, a named test that reported SKIP
# or no verdict, a report that gave no verdict, a statement that did not EXPLAIN, a write of the
# kinds phase not answered 2xx, a kinds phase whose quiet gate never found its rows unchanged
# or whose row counts after a kind never stopped moving, a count v2-tenfold's totals cannot
# compare with).
# The manifest's podFailurePolicy ends the Job on 3 and 4; a reclaimed pod (any other status, a
# signal's among them) runs again from the start. It writes each result to
# ISSUE_LIST_BUCKET/ISSUE_LIST_RUN/ as it is made, with the pod's own Google identity (gcloud
# storage cp), and every log it wrote as logs.tgz at its end, a signal's end among them: the script
# is the container's PID 1 (exec bash), which ignores a signal it has no handler for, so it traps
# TERM and INT and exits 143, which runs that end on a Spot reclaim.
#
# The Job's environment (the manifest sets each):
#   ISSUE_LIST_COMMIT       the 40-hex pushed head whose tree runs: this script, the harness, the tests
#   ISSUE_LIST_BASE_COMMIT  the 40-hex base. Required by load, heap-only, v2-explain, v2-tenfold,
#                           v1-same and lint-counts; check-stream runs the base tree only when it is
#                           set; v2-tenfold's base side builds Dispatch at it (its controls' commits)
#   ISSUE_LIST_SIDE         load, heap-only, v2-explain and v2-tenfold alone: base or head, the commit Dispatch is built at
#   ISSUE_LIST_RUN          the run's name, the bucket prefix's last part: letters, digits, '.', '_', '-'
#   ISSUE_LIST_BUCKET       the build bucket's output prefix for this issue, gs://<build bucket>/out/infra-7548
#   ISSUE_LIST_QUALITY_REPORT  lint-counts alone: 1 runs the quality report too
#   ISSUE_LIST_V2_START_STATE  v2-tenfold alone: skip, at ISSUE_LIST_SIDE=base alone, makes the start
#                           state a reading of issues with no update and no refusal (v2-start-state);
#                           else empty
#   ISSUE_LIST_CPUS         the container's CPU limit: Dispatch's GOMAXPROCS (LOADTEST_GOMAXPROCS)
#   ISSUE_LIST_CPU_REQUESTED, ISSUE_LIST_MEMORY_BYTES  the CPU request and the memory limit, recorded
#   ISSUE_LIST_WORK         default /scratch: the build-scratch claim, or for load and v2-tenfold an
#                           emptyDir of the node's local SSD (render_mode's disk)
#   ISSUE_LIST_TEST_TIMEOUT each test run's -test.timeout and v1-same's go test -timeout. Unset, it
#                           is 2h, and 3h20m for v1-same, which one pod's run fits under, inside
#                           its deadline; set, it is every mode's
#   ISSUE_LIST_EVENTS, ISSUE_LIST_SESSIONS, ISSUE_LIST_WARMUP, ISSUE_LIST_DURATION
#                           load's, heap-only's and v2-tenfold's writes a second, sessions, warm-up
#                           and window: 20.6, 1000, 5m, and 30m for load and v2-tenfold and 10m for
#                           heap-only
#   ISSUE_LIST_KIND_WRITES  heap-only alone: each kind's writes in the kinds phase, default 200
#   LOADTEST_MAX_BUSY_BEFORE  default 1: the Job's node is shared, so the quiet-box gate would read
#                           the node's other pods (loadtest/README.md, "A quiet box before each step");
#                           the step still records box_busy_before in meta.json
#
# The submitter renders the Job with yq (render reads the environment below and the mode's row of
# render_mode, fills each ${NAME} string of issue-list-job.yaml with yq's envsubst, and prints the
# Job), dry-runs it on the MultiKueue manager and creates it there, one Job a run. The session is
# ${OMP_SESSION_ID:-${DISPATCH_SESSION_ID:-$PI_SESSION_ID}}, 36 characters, and OMP_SESSION_TITLE
# its title (default "INFRA-7548 issue list <mode> <run>"); the image and the bucket are the
# deployment's, named at render and never in this public repository:
#
#   cd packages/envoy/loadtest/job
#   export ISSUE_LIST_IMAGE=<the worker image the issue pod runs, by digest>
#   export ISSUE_LIST_BUCKET=gs://<build bucket>/out/infra-7548
#   export ISSUE_LIST_COMMIT=<the pushed head, 40 hex> ISSUE_LIST_BASE_COMMIT=<the base, 40 hex>
#   ISSUE_LIST_SIDE=base ISSUE_LIST_RUN=load-base-1 bash issue-list-run.sh render load >"$TMPDIR/infra-7548-load-base-1.yaml"
#   ISSUE_LIST_SIDE=head ISSUE_LIST_RUN=load-head-1 bash issue-list-run.sh render load >"$TMPDIR/infra-7548-load-head-1.yaml"
#   ISSUE_LIST_SIDE=base ISSUE_LIST_RUN=heap-only-base-1 bash issue-list-run.sh render heap-only >"$TMPDIR/infra-7548-heap-only-base-1.yaml"
#   ISSUE_LIST_SIDE=base ISSUE_LIST_RUN=heap-only-base-2 bash issue-list-run.sh render heap-only >"$TMPDIR/infra-7548-heap-only-base-2.yaml"
#   ISSUE_LIST_SIDE=head ISSUE_LIST_RUN=heap-only-head-1 bash issue-list-run.sh render heap-only >"$TMPDIR/infra-7548-heap-only-head-1.yaml"
#   ISSUE_LIST_SIDE=head ISSUE_LIST_RUN=heap-only-head-2 bash issue-list-run.sh render heap-only >"$TMPDIR/infra-7548-heap-only-head-2.yaml"
#   ISSUE_LIST_SIDE=head ISSUE_LIST_RUN=v2-explain-head-1 bash issue-list-run.sh render v2-explain >"$TMPDIR/infra-7548-v2-explain-head-1.yaml"
#   ISSUE_LIST_SIDE=base ISSUE_LIST_RUN=v2-explain-base-1 bash issue-list-run.sh render v2-explain >"$TMPDIR/infra-7548-v2-explain-base-1.yaml"
#   ISSUE_LIST_SIDE=head ISSUE_LIST_RUN=v2-tenfold-head-1 bash issue-list-run.sh render v2-tenfold >"$TMPDIR/infra-7548-v2-tenfold-head-1.yaml"
#   ISSUE_LIST_SIDE=base ISSUE_LIST_BASE_COMMIT=aefc0ed54a9338aef5fd6de168e4e93dbca59c5d ISSUE_LIST_V2_START_STATE=skip ISSUE_LIST_RUN=v2-tenfold-base-1 bash issue-list-run.sh render v2-tenfold >"$TMPDIR/infra-7548-v2-tenfold-base-1.yaml"
#   ISSUE_LIST_SIDE=base ISSUE_LIST_BASE_COMMIT=<the count-cap scratch commit, 40 hex> ISSUE_LIST_RUN=v2-tenfold-cap-1 bash issue-list-run.sh render v2-tenfold >"$TMPDIR/infra-7548-v2-tenfold-cap-1.yaml"
#   ISSUE_LIST_RUN=check-stream-1 bash issue-list-run.sh render check-stream >"$TMPDIR/infra-7548-check-stream-1.yaml"
#   ISSUE_LIST_RUN=v1-same-1 bash issue-list-run.sh render v1-same >"$TMPDIR/infra-7548-v1-same-1.yaml"
#   ISSUE_LIST_QUALITY_REPORT=1 ISSUE_LIST_RUN=lint-counts-1 bash issue-list-run.sh render lint-counts >"$TMPDIR/infra-7548-lint-counts-1.yaml"
#   KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds create --dry-run=server -f "$TMPDIR/infra-7548-<run>.yaml" -o jsonpath='{.spec.managedBy}'
#   KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds create -f "$TMPDIR/infra-7548-<run>.yaml"
#
# Create only after the dry run prints kueue.x-k8s.io/multikueue, and follow the Job as the
# deployment's heavy-work page says: the worker deletes the pod and its log seconds after the Job
# ends, so the bucket and Cloud Logging keep what it said. Once the four heap-only runs have passed,
# c-heap-only's verdict is, with ISSUE_LIST_BUCKET as above:
#
#   bash issue-list-run.sh heap-only-judge heap-only-base-1 heap-only-base-2 heap-only-head-1 heap-only-head-2
set -Eeuo pipefail

job_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
hex40='^[0-9a-f]{40}$'
bucket_re='^gs://[a-z0-9][a-z0-9._-]*[a-z0-9](/[A-Za-z0-9._-]+)*$'
run_re='^[A-Za-z0-9._-]+$'
pg_bin=/usr/lib/postgresql/18/bin

# The named tests of check-stream, in their three runs, and the two of v1-same.
stream_tests=(
  TestTheUnpagedListingWritesItsFirstRowsBeforeItReadsItsLast
  TestAStreamedListingReadsTheListOnce
  TestABrokenStreamEndsItsBodyAndItsLineCountsAsAFault
  TestABrokenScaleStreamEndsBeforeItsLastByte
  TestAStreamAnswersTheSnapshotItStarted
  TestTwoStreamsHoldOneConnectionEachAndGiveItBack
  TestAStalledReaderEndsAtTheStreamsBound
  TestEveryUnpagedListingFormStreams
  TestEveryStreamedListingAnswersTheUnpagedStatementsBytes
)
heap_test=TestTheUnpagedListingsHeapDoesNotGrowWithTheProject
first_row_test=TestTheUnpagedListingWritesItsFirstRowsBeforeItReadsItsLast
harness_tests=(
  TestAPriorityListAnswersWithinItsBoundOnEveryPlan
  TestAPriorityListAnswersAsTheMergeBaseAnswers
  TestNoListingRequestReadsMoreOnTheGenericPlan
  TestNoListingShapeReadsMoreThanMainsText
)
v1_tests=(TestEveryChangedV1IssueListFormAnswersTheBaseBytes TestTheV1CompareMatrixCoversEveryIssueListQueryKey)
blocks=(250 500 1000)
api_rel=packages/envoy/internal/dispatch/api

usage() { awk 'NR == 1 { next } /^#/ { sub(/^# ?/, ""); print; next } { exit }' "${BASH_SOURCE[0]}"; }
note() { printf 'issue-list-run: %s\n' "$*" >&2; }

# ---- render: the submitter's side ---------------------------------------------------------------

# render_mode MODE: the mode's compute class, deadline and size, which render fills the manifest
# with, timed, true for a mode whose runs are timed in c-limits' shape (load, heap-only,
# v2-explain and v2-tenfold), whose Job render gives a guaranteed CPU and no gVisor, and disk,
# local-ssd for a mode whose scratch render puts on an emptyDir of the node's local SSD (load and
# v2-tenfold), else claim, the manifest's build-scratch claim. A number no run of its kind has
# measured is [placeholder], with the figures it was estimated from; a measured number is
# [measured], with the run it was read from (references/sizing.md).
render_mode() {
  disk=claim
  case $1 in
    load)
      # class: build-nosandbox, the on-demand class without gVisor whose machines with local SSD
      # come first: the run cannot resume, and one rerun from scratch would cost its whole run
      # (references/sizing.md, "Which class").
      # disk: local-ssd, a disk no slower than production's SSD persistent disk. Each event write's
      # commit holds PostgreSQL's NOTIFY commit lock through its WAL flush, so the flush's time sets
      # every writer's: [measured] pg_test_fsync's one 8 kB fdatasync took 504 and 546 us on the
      # build-scratch claim and 30 us on a local SSD emptyDir, and pgbench -c 20 of a row insert and
      # a pg_notify in one transaction committed 1,559 and 23,352 times a second on them
      # (disk-probe-scratch-1, -scratch-2 and -localssd-1). disk_reading refuses a data directory on
      # any other device.
      # deadline: [placeholder] about 1 h estimated: the builds (envoy-dispatch, the listener,
      # loadgen, nats-server), the stack's own seed (37 to 50 min on 2 vCPU, loadtest/README.md "The
      # seed"; less on 8) with the issue list's corpus by SQL, the EXPLAIN of each form, the step's
      # 5-minute warm-up, 30-minute window, grace and tables, and the judge. 4 h is twice that with
      # room for one rerun, under the class's 43,200 s.
      # cpu: a timed run, whose CPU request equals its limit (references/timing.md): the base and
      # the head are compared by their latency, which must not move with the pods beside it.
      # [measured] at 8 requested it did, in the runs load-head-1 and load-head-2: load-head-2 was
      # slower than load-head-1 on every form, the /api/v2 filters among them, whose code had not
      # changed. render also gives this mode's pod template the label theorem.dev/cpu-qos
      # "guaranteed", so the CPU-burst policy keeps the request, and deletes its runtimeClassName.
      # The limit is 16, so Dispatch's GOMAXPROCS (ISSUE_LIST_CPUS) is the same in every load run
      # of a base and a head; [placeholder] Postgres, NATS, the listener, Dispatch and loadgen share
      # the pod (loadtest/README.md, "Requirements"). INFRA-7293's 8-CPU-quota Job peaked at 3.3 to
      # 3.4 cores of the server side and 1.4 to 1.5 of loadgen at 60 requests a second; this run
      # sends 10.98 requests a second, among them unpaged listings of 5 MB and more at about 1,250
      # bytes an issue, and 20.6 writes a second.
      # memory: [placeholder] Postgres's 1 GB of shared buffers and up to 800 connections (stack.sh
      # initdb), Dispatch holding the largest listings (the base buffers each whole), the Go builds,
      # and the page cache of the corpus, which, with no gVisor, the kernel can evict.
      class=build-nosandbox disk=local-ssd deadline=14400 cpu_request=16 cpu_limit=16 memory=32Gi timed=true
      ;;
    heap-only)
      # class: the on-demand class, as load: the run cannot resume, and one rerun from scratch would
      # cost its whole run (references/sizing.md, "Which class").
      # deadline: [measured] in the four heap-only runs at 37796d38 (heap-base-1, heap-base-2,
      # heap-head-1 and heap-head-2), 33.5 to 36.7 min from run.txt to logs.tgz, of which the
      # kinds phase, from step.tgz to kinds-dispatch.log, took 4.3 to 4.5 min: its reset, a 30 s
      # settle, the 60 s quiet window and four kinds of 200 writes with each kind's 12 s wait. This
      # mode's phase starts Dispatch without the reset's clone, its quiet gate waits 30 s at least
      # and 10 min at most in place of the settle, and each kind's row counts take 5 s at least and
      # 60 s at most more to settle, so a run takes at most about 51 min; 2 h holds two such runs,
      # the first and one rerun, with the node's start and the clone, under the class's 43,200 s.
      # cpu: load's, since c-heap-only runs in c-limits' Job shape: a CPU request equal to its limit
      # of 16, the label theorem.dev/cpu-qos "guaranteed" and no runtimeClassName (render), so the
      # updates and the WAL it counts are those of the build c-limits times.
      # memory: [measured] in the four hot-* runs (hot-base-1, hot-base-2, hot-head-1, hot-head-2:
      # load runs in this shape), a cgroup memory peak of 19.4 to 20.0 GiB at the step's end
      # (cgroup-end.txt), the page cache of the corpus among it; 32 GiB as load.
      class=default deadline=7200 cpu_request=16 cpu_limit=16 memory=32Gi timed=true
      ;;
    v2-explain)
      # class: the on-demand class, as load: the run cannot resume, and one rerun from scratch would
      # cost its whole run (references/sizing.md, "Which class").
      # deadline: [measured] the head's run 33 to 41 min, a base side's about 90 min.
      # The head (v2-explain-head-gate2 and -gate3, run.txt's start to logs.tgz): the setup, the
      # build and the seed 25 min (seed.meta.json's seed_seconds 1,104 to 1,384), the EXPLAIN of the
      # 73 forms of both mixes they read and their last pages with the fills done about 6.5 min,
      # and the gate's 24 forms with them not done and the report about 6 min. The base side
      # (v2-explain-before-gate1, 07:04Z to 08:34Z): the same seed, and an EXPLAIN whose 28 plans
      # each ran to explain_statement_timeout. [placeholder] The mix enumerates 93 concrete paths,
      # including all 40 gate paths: at the head's rates, about 2 min more of the EXPLAIN and
      # 4 min more of the pass with the fills not done. A base-side plan that reaches its timeout
      # adds 1 min.
      # 4.5 h holds two base runs, the first and one rerun, with the node's start and the clone,
      # under the class's 43,200 s.
      # cpu: load's, since R7 measures in c-limits' Job shape: a CPU request equal to its limit of
      # 16, the label theorem.dev/cpu-qos "guaranteed" and no runtimeClassName (render), so the
      # plans it times are those of the build c-v2-tenfold times.
      # memory: [placeholder] load's 32 GiB: Postgres's 1 GB of shared buffers, the seed's layout
      # of 163,710 issues and about 590,000 events in loadgen, and the page cache of the corpus.
      class=default deadline=16200 cpu_request=16 cpu_limit=16 memory=32Gi timed=true
      ;;
    v2-tenfold)
      # class and disk: load's, build-nosandbox and local-ssd, for load's reasons: the run cannot
      # resume, and c-v2-tenfold's commits flush the WAL as c-limits' do.
      # deadline: about 2 h 25 min estimated, from: the setup and start, [measured] 2.3 min in
      # v2-explain-1 (run.txt's start at 10:57:46Z to envoy-dispatch.json at 11:00:05Z); the seed,
      # [measured] 4,095 s in v2-explain-1 (seed.meta.json's seed_seconds: the Tenfold corpus
      # about 57 min of it, then the stack's own seed, references, tokens and seed-finish); the
      # step, [placeholder] about 40 min: 36.4 min in load-head-3 over Production's corpus (its
      # explain-dispatch.log at 02:47:09Z to its step.log at 03:23:35Z: the reset, the probe, the
      # 5-minute warm-up, the 30-minute window, the grace and the tables), and more here for the
      # reset's clone of a template ten times as large; the judge and its uploads, [measured] 32 s
      # in load-head-3 (step.log to report.md); and the totals, [placeholder] about 30 min: a
      # second reset, the counts by SQL (a few seconds over Production's corpus, in
      # TestTheV2TenfoldCountsCountWhatTheFormsKeep), and 87 concrete offset paths' 20 pages and the page past
      # each one's end, and the six changed_after chains (at most a few hundred pages each, the
      # restricted reader's two a page or two) and the page past each one's end, read one at a
      # time, each in about 1 s at most (the base's plain list's p95 was 1,081 ms in INFRA-7641's
      # run). 5 h holds two such runs, the first and one rerun, with the node's start and the
      # clone, under the class's 43,200 s.
      # cpu: load's, since c-v2-tenfold runs in c-limits' Job shape: a CPU request equal to its
      # limit of 16, the label theorem.dev/cpu-qos "guaranteed" and no runtimeClassName (render),
      # so a base and a head, and each control, are timed alike.
      # memory: [placeholder] v2-explain's 32 GiB: Postgres's 1 GB of shared buffers, the seed's
      # layout of 163,710 issues in loadgen, the step's 1,000 sessions and its pages of 250 issues,
      # whose bodies the pagers read, and the page cache of the corpus.
      class=build-nosandbox disk=local-ssd deadline=18000 cpu_request=16 cpu_limit=16 memory=32Gi timed=true
      ;;
    check-stream)
      # class: native Spot, so handler and PostgreSQL schedstat measure CPU rather than skip.
      # One pod ends inside the Spot class's four-hour use rule.
      # deadline: [measured] 2 h 44 min (9,840 s) with the base in the run check-stream-3, from its
      # pod's start to its end (03:33Z to 06:17Z on 2026-12-04): one D/api test binary at the head
      # and one at the base, each a few minutes, and the Scale(7558) and Scale(75580) corpora
      # seeded by each scale test of each run, the two other B's runs among them (about ten of
      # 75,580 issues). A reclaim starts the pod again from the start, and the Job's
      # activeDeadlineSeconds counts from the Job's start, so the deadline holds the first run, a
      # reclaim at its end, the start of the new pod's node and one full rerun: twice the run plus
      # 30 min, 2 x 9,840 s + 1,800 s = 21,480 s, rounded up to the next 1,800 s: 21,600 s (6 h),
      # under the class's 43,200 s. At 4 h, a reclaim after the first 1 h 16 min (14,400 s less
      # the run) left the rerun too little time: [measured] the run check-stream-5's first pod was
      # reclaimed at 1 h 51 min (its node's shutdown), and the Job failed with DeadlineExceeded at
      # 4 h.
      # cpu: all eight CPUs requested and limited for reproducible scheduler CPU accounting.
      # One compile or test runs at a time beside the Job's Postgres.
      # memory: [placeholder] the D/api test binary's compile (about 2.5 GiB at -N -l in the issue
      # pod, more optimized and with parallel packages), the heap test's process with the 75,580
      # listing buffered by its control, and PostgreSQL's page cache of the corpora.
      # Native schedstat is required for the handler and PostgreSQL CPU bounds.
      class=build-nosandbox-spot deadline=21600 cpu_request=8 cpu_limit=8 memory=16Gi timed=true
      ;;
    v1-same)
      # class: Spot, as check-stream: one pod of it ends inside the 4 h the Spot class's use rule
      # gives a pod that cannot resume.
      # deadline: [measured] 2 h 56 min (10,560 s) in the run v1-same-2, on 8 CPUs, from its pod's
      # start to its end (03:23Z to 06:20Z on 2026-12-04): the clone, the Job's Postgres, the base
      # server's build and the cmd/dispatch test binary's, then each corpus with its own seed,
      # Production, Scale(7558) and Scale(75580), whose 16 reads at a cut take about 4 to 6.5 min
      # each ([measured] 261 to 383 s on either build in the run v1-same-1: such a read stays
      # buffered on both, so its time is the base's). As check-stream's, the deadline holds the
      # first run, a reclaim at its end, the start of the new pod's node and one full rerun: twice
      # the run plus 30 min, 2 x 10,560 s + 1,800 s = 22,920 s, rounded up to the next 1,800 s:
      # 23,400 s (6 h 30 min), under the class's 43,200 s. At 4 h, a reclaim after the first
      # 1 h 4 min (14,400 s less the run) leaves the rerun too little time, and a reclaim comes at
      # any time: [measured] the run v1-same-4's first pod was reclaimed at 28 min. go test has
      # 3h20m of one pod (test_timeout), which v1-same-2's run fits under, so Go's own timeout
      # prints the goroutines before Kubernetes ends the pod.
      # cpu: [placeholder] 4 requested and 8 at most: the builds, then two servers and Postgres.
      # memory: [placeholder] the builds, two servers each answering the 75,580-issue listing (the
      # base buffers it whole), and Postgres with gVisor's page cache.
      class=spot deadline=23400 cpu_request=4 cpu_limit=8 memory=16Gi timed=false
      ;;
    lint-counts)
      # class: Spot, as check-stream.
      # deadline: [placeholder] about 40 min estimated: golangci-lint's install, and two runs over
      # internal/dispatch/... and cmd/dispatch/... with a cold cache, then the quality report's two;
      # 2 h is three times that.
      # cpu: [placeholder] 4 requested and 8 at most: golangci-lint's type-checking and linters
      # run in parallel.
      # memory: [placeholder] golangci-lint loads every package of the two prefixes with its
      # dependencies' types at once, the largest Go program of the run.
      class=spot deadline=7200 cpu_request=4 cpu_limit=8 memory=24Gi timed=false
      ;;
    *) return 1 ;;
  esac
}

# render MODE: prints the Job of MODE: issue-list-job.yaml with each string that holds a ${NAME}
# filled by yq's envsubst from the environment (an unset name is refused) and the mode's row of
# render_mode, and its two deadlines made integers. For a mode whose row sets timed=true (load,
# heap-only, v2-explain and v2-tenfold, runs in c-limits' shape whose rows set the CPU request
# equal to the limit), the same expression gives the pod template the label theorem.dev/cpu-qos
# "guaranteed", so the manager's CPU-burst policy keeps that request, and deletes its
# runtimeClassName, so Postgres and Dispatch are timed without gVisor's syscall cost
# (references/timing.md); the other modes keep gVisor. For a mode whose row sets disk=local-ssd
# (load and v2-tenfold), it puts the volume scratch on a 200Gi disk-backed emptyDir in place of the
# build-scratch claim, and asks 550Gi of ephemeral storage: build-nosandbox takes a machine without
# local SSD when its local-SSD shapes cannot be had, and such a machine's boot disk holds at most
# 500 GiB, while a 32-vCPU local-SSD shape holds about 737 GB, on which the kubelet keeps emptyDirs
# (disk_reading checks it). GKE refuses a node selector on the local-SSD label, the machine type or
# the family beside a ComputeClass, so the request is what picks the machine. The container's own
# script names its variables without braces, so the render leaves it alone; a ${NAME} left in the
# printed Job is refused.
render() {
  local mode=${1:-} class disk deadline cpu_request cpu_limit memory timed session title rendered
  render_mode "$mode" || {
    printf 'issue-list-run: render: the mode %q is none of load, heap-only, v2-explain, v2-tenfold, check-stream, v1-same and lint-counts\n' "$mode" >&2
    return 2
  }
  session=${OMP_SESSION_ID:-${DISPATCH_SESSION_ID:-${PI_SESSION_ID:-}}}
  title=${OMP_SESSION_TITLE:-INFRA-7548 issue list $mode ${ISSUE_LIST_RUN:-}}
  local -a refused=()
  [[ $session =~ ^[0-9a-f-]{36}$ ]] || refused+=("the session '$session' (OMP_SESSION_ID, DISPATCH_SESSION_ID or PI_SESSION_ID) is not a 36-character id")
  [[ ${ISSUE_LIST_IMAGE:-} =~ ^[a-z0-9.-]+(/[A-Za-z0-9._-]+)+@sha256:[0-9a-f]{64}$ ]] || refused+=("ISSUE_LIST_IMAGE='${ISSUE_LIST_IMAGE:-}' is not an image by digest")
  [[ ${ISSUE_LIST_BUCKET:-} =~ $bucket_re ]] || refused+=("ISSUE_LIST_BUCKET='${ISSUE_LIST_BUCKET:-}' is not a gs://<bucket>/<prefix>")
  [[ ${ISSUE_LIST_COMMIT:-} =~ $hex40 ]] || refused+=("ISSUE_LIST_COMMIT='${ISSUE_LIST_COMMIT:-}' is not a 40-hex commit")
  [[ ${ISSUE_LIST_RUN:-} =~ $run_re ]] || refused+=("ISSUE_LIST_RUN='${ISSUE_LIST_RUN:-}' may hold only letters, digits, '.', '_' and '-'")
  case $mode in
    check-stream) [[ -z ${ISSUE_LIST_BASE_COMMIT:-} || ${ISSUE_LIST_BASE_COMMIT:-} =~ $hex40 ]] ;;
    *) [[ ${ISSUE_LIST_BASE_COMMIT:-} =~ $hex40 ]] ;;
  esac || refused+=("ISSUE_LIST_BASE_COMMIT='${ISSUE_LIST_BASE_COMMIT:-}' is not a 40-hex commit, which $mode needs")
  case $mode in
    load | heap-only | v2-explain | v2-tenfold)
      [[ ${ISSUE_LIST_SIDE:-} =~ ^(base|head)$ ]] || refused+=("ISSUE_LIST_SIDE='${ISSUE_LIST_SIDE:-}' is neither base nor head, which $mode needs")
      ;;
    *) [ -z "${ISSUE_LIST_SIDE:-}" ] || refused+=("ISSUE_LIST_SIDE is load's, heap-only's, v2-explain's and v2-tenfold's alone, and $mode was given '${ISSUE_LIST_SIDE}'") ;;
  esac
  if [ "$mode" = lint-counts ]; then
    [[ ${ISSUE_LIST_QUALITY_REPORT:-} =~ ^1?$ ]] || refused+=("ISSUE_LIST_QUALITY_REPORT='${ISSUE_LIST_QUALITY_REPORT}' is neither 1 nor empty")
  elif [ -n "${ISSUE_LIST_QUALITY_REPORT:-}" ]; then
    refused+=("ISSUE_LIST_QUALITY_REPORT is lint-counts' alone, and $mode was given '${ISSUE_LIST_QUALITY_REPORT}'")
  fi
  if [ "$mode" = v2-tenfold ]; then
    [[ ${ISSUE_LIST_V2_START_STATE:-} =~ ^(skip)?$ ]] || refused+=("ISSUE_LIST_V2_START_STATE='${ISSUE_LIST_V2_START_STATE}' is neither skip nor empty")
    [[ ${ISSUE_LIST_V2_START_STATE:-} != skip || ${ISSUE_LIST_SIDE:-} != head ]] ||
      refused+=("ISSUE_LIST_V2_START_STATE=skip is the base side's alone: the head's run judges the start state of issues and its recovery")
  elif [ -n "${ISSUE_LIST_V2_START_STATE:-}" ]; then
    refused+=("ISSUE_LIST_V2_START_STATE is v2-tenfold's alone, and $mode was given '${ISSUE_LIST_V2_START_STATE}'")
  fi
  if ((${#refused[@]} > 0)); then
    printf 'issue-list-run: render: %s\n' "${refused[@]}" >&2
    return 2
  fi
  command -v yq >/dev/null || {
    printf 'issue-list-run: render: no yq on PATH (mikefarah/yq v4, whose envsubst fills the manifest)\n' >&2
    return 2
  }
  # shellcheck disable=SC2016 # the ${NAME} words are yq's, which its envsubst fills
  rendered=$(
    OMP_SESSION_ID=$session OMP_SESSION_TITLE=$title ISSUE_LIST_MODE=$mode ISSUE_LIST_CLASS=$class \
      ISSUE_LIST_DEADLINE=$deadline ISSUE_LIST_CPU_REQUEST=$cpu_request ISSUE_LIST_TIMED=$timed \
      ISSUE_LIST_CPU_LIMIT=$cpu_limit ISSUE_LIST_MEMORY=$memory ISSUE_LIST_BASE_COMMIT=${ISSUE_LIST_BASE_COMMIT:-} \
      ISSUE_LIST_SIDE=${ISSUE_LIST_SIDE:-} ISSUE_LIST_QUALITY_REPORT=${ISSUE_LIST_QUALITY_REPORT:-} ISSUE_LIST_DISK=$disk \
      ISSUE_LIST_V2_START_STATE=${ISSUE_LIST_V2_START_STATE:-} \
      yq '(.. | select(tag == "!!str" and test("\$\{[A-Z][A-Z0-9_]*\}"))) |= envsubst(nu) |
        (.spec.activeDeadlineSeconds, .spec.template.spec.activeDeadlineSeconds) tag = "!!int" |
        with(select(strenv(ISSUE_LIST_TIMED) == "true");
          .spec.template.metadata.labels["theorem.dev/cpu-qos"] = "guaranteed" |
          del(.spec.template.spec.runtimeClassName)) |
        with(select(strenv(ISSUE_LIST_DISK) == "local-ssd");
          (.spec.template.spec.volumes[] | select(.name == "scratch")) = {"name": "scratch", "emptyDir": {"sizeLimit": "200Gi"}} |
          (.spec.template.spec.containers[0].resources.requests["ephemeral-storage"],
           .spec.template.spec.containers[0].resources.limits["ephemeral-storage"]) = "550Gi")' \
      "$job_dir/issue-list-job.yaml"
  ) || return 2
  # shellcheck disable=SC2016 # yq's regular expression
  if ! yq -e '[.. | select(tag == "!!str" and test("\$\{[A-Z][A-Z0-9_]*\}"))] | length == 0' >/dev/null <<<"$rendered"; then
    printf 'issue-list-run: render: the rendered Job still holds a ${NAME}\n' >&2
    return 2
  fi
  printf '%s\n' "$rendered"
}

# ---- the Job's side: its end, its logs, its bucket ---------------------------------------------

finished=false
err_line="" err_cmd=""

v2_retain_visibility() {
  [ "${mode:-}" = v2-tenfold ] && [ -n "${LOADTEST_ROOT:-}" ] || return 0
  local dir=$LOADTEST_ROOT/runs/issue-lists file
  mkdir -p -- "$out/visibility" || return
  if [ -f "$dir/start-state.json" ]; then
    cp -- "$dir/start-state.json" "$out/start-state.json" || return
    gcloud storage cp --quiet "$out/start-state.json" "$bucket/start-state.json" >/dev/null ||
      note "could not retain start-state.json"
  fi
  local -a readings=()
  for file in "$dir/visibility-start.jsonl" "$out/visibility/window.jsonl"; do
    [ ! -f "$file" ] || readings+=("$file")
  done
  if ((${#readings[@]} > 0)); then
    cat -- "${readings[@]}" >"$out/visibility/readings.jsonl" || return
    gcloud storage cp --quiet "$out/visibility/readings.jsonl" "$bucket/visibility/readings.jsonl" >/dev/null ||
      note "could not retain visibility/readings.jsonl"
  fi
}

# copy_logs: every log the run has written so far (this script's, the stack's and the Job's
# Postgres's) to the run's prefix as logs.tgz, so the run's own words outlive the pod, whose disk
# goes with it. A copy that fails is said and changes nothing else.
copy_logs() {
  [ -n "${bucket:-}" ] && [ -d "${work:-}" ] || return 0
  v2_retain_visibility
  local dirs=() d
  for d in out root/logs root/pg/log testpg; do [ ! -d "$work/$d" ] || dirs+=("$d"); done
  ((${#dirs[@]} > 0)) || return 0
  # The results already in the bucket (the archives, among them explain.tgz of out/explain, whose
  # bodies run to megabytes, and the gzipped access log) and the data directories stay out.
  if tar -C "$work" --exclude='testpg/data' --exclude='out/explain' --exclude='*.tgz' --exclude='*.gz' -czf "$work/logs.tgz" "${dirs[@]}" 2>/dev/null &&
    gcloud storage cp --quiet "$work/logs.tgz" "$bucket/logs.tgz" >/dev/null 2>&1; then
    note "the logs are at $bucket/logs.tgz"
  else
    note "the logs could not be copied to $bucket/logs.tgz"
  fi
}

# stop_test_pg: stops the Job's own Postgres, where the mode started one.
stop_test_pg() {
  [ -n "${test_pgdata:-}" ] || return 0
  "$pg_bin/pg_ctl" -D "$test_pgdata" -m fast -w stop >/dev/null 2>&1 || true
  test_pgdata=""
}

# finish STATUS [WHY]: the run's end: stops the Job's Postgres, copies the logs, and prints the last
# line, `pass` with STATUS 0, or `fail: WHY` with STATUS 3 (the check ran and failed) or 4 (the
# harness could not run it), and exits STATUS.
finish() {
  local status=$1 why=${2:-}
  finished=true
  stop_test_pg
  copy_logs
  if ((status == 0)); then
    printf 'issue-list-run: %s pass\n' "$mode"
  else
    printf 'issue-list-run: %s fail: %s\n' "$mode" "$why"
  fi
  exit "$status"
}

# fail WHY: the harness could not run the check.
fail() {
  note "FAILED: $*"
  finish 4 "$*"
}

# on_exit: a run that stopped before its finish: a command that failed outside a test of its
# status, or a signal. It says where, and keeps a signal's status, so a reclaimed pod still counts
# against backoffLimit rather than ending the Job.
on_exit() {
  local rc=$?
  [ "$finished" = false ] || return 0
  finished=true
  stop_test_pg
  copy_logs
  printf 'issue-list-run: %s fail: the run stopped at line %s (%s) with status %s\n' "$mode" "${err_line:-?}" "${err_cmd:-?}" "$rc"
  ((rc >= 128)) || rc=4
  exit "$rc"
}

# upload FILE...: each file to the run's prefix as it is made. A copy that fails ends the run: a run
# whose results cannot leave the pod has failed (the bucket is where they outlive it).
upload() {
  local f
  for f in "$@"; do
    gcloud storage cp --quiet "$f" "$bucket/$(basename -- "$f")" >/dev/null || fail "could not copy $f to $bucket"
  done
}

# logged NAME CMD...: CMD with its output on this log and in $out/NAME.log; its status is the
# caller's to read.
logged() {
  local name=$1
  shift
  "$@" 2>&1 | tee "$out/$name.log"
  return "${PIPESTATUS[0]}"
}

# fetch_commit COMMIT: COMMIT in the clone, whole and alone (--depth 1), unless the clone holds it.
fetch_commit() {
  git -C "$src" cat-file -e "$1^{commit}" 2>/dev/null && return 0
  local try
  for try in 1 2 3 4 5; do
    git -C "$src" fetch -q --depth 1 origin "$1" && return 0
    sleep $((try * 10))
  done
  fail "could not fetch $1 from $(git -C "$src" remote get-url origin)"
}

# export_base DIR: packages/envoy at the base commit, a git archive of it, into DIR, emptied first.
export_base() {
  rm -rf -- "$1"
  mkdir -p -- "$1"
  git -C "$src" archive "$base_commit" packages/envoy | tar -x -C "$1" || fail "could not export packages/envoy at $base_commit"
}

# cgroup_reading: one line of the container's CPU quota and memory limit and peak as its cgroup
# gives them (v2, else v1, which gVisor serves), beside what the manifest asked for, and the size
# of /dev/shm, where the stack's Postgres keeps the dynamic shared memory of its parallel queries.
cgroup_reading() {
  local cpu mem peak c=/sys/fs/cgroup
  if [ -r "$c/cpu.max" ]; then
    cpu=$(cat "$c/cpu.max")
    mem=$(cat "$c/memory.max" 2>/dev/null || echo -)
    peak=$(cat "$c/memory.peak" 2>/dev/null || echo -)
  else
    cpu="$(cat "$c/cpu/cpu.cfs_quota_us" 2>/dev/null || echo -) $(cat "$c/cpu/cpu.cfs_period_us" 2>/dev/null || echo -)"
    mem=$(cat "$c/memory/memory.limit_in_bytes" 2>/dev/null || echo -)
    peak=$(cat "$c/memory/memory.max_usage_in_bytes" 2>/dev/null || echo -)
  fi
  printf 'at=%s cpu_requested=%s cpu_limit=%s memory_limit_bytes=%s cgroup_cpu="%s" cgroup_memory_limit=%s cgroup_memory_peak=%s nproc=%s mem_total="%s" dev_shm_bytes=%s\n' \
    "$(date -u +%FT%TZ)" "${ISSUE_LIST_CPU_REQUESTED:-?}" "$cpus" "${ISSUE_LIST_MEMORY_BYTES:-?}" "$cpu" "$mem" "$peak" \
    "$(nproc)" "$(awk '/^MemTotal:/ { print $2, $3 }' /proc/meminfo)" "$(df -B1 --output=size /dev/shm 2>/dev/null | tail -n 1 | tr -d ' ' || echo -)"
}

# ---- tests: the Job's own Postgres, the D/api test binary, verdicts ----------------------------

test_pg_port=5432

# start_test_pg: the Job's own PostgreSQL 18, an initdb of its own on 127.0.0.1 alone, started with
# the settings every CI Postgres service starts with: the command line that
# .github/scripts/postgres-service-settings.sh --command prints (`postgres -c ...`, the one source
# each service's `command:` is held to), whose -c words reach the server through pg_ctl -o. It sets
# test_db, the DISPATCH_TEST_DATABASE_URL of every test run, and records the server's version, its
# extensions, the options it started with and each setting the server says came from its command
# line. Dispatch's migrations create vector, so a server without pgvector is refused.
# Its databases collate as CI's: the ci image's Postgres (a copy of pgvector's,
# .github/ci-images.yaml) makes its cluster under en_US.utf8 with the libc provider, and tests of
# the priority list read the order the database sorts in, which under C, byte order, puts web-ui
# before webapp and under en_US.UTF-8 after it, so they pass in CI and failed here under C. The
# image lists no en_US.UTF-8 among its locales, and its user cannot write /usr/lib/locale, so
# localedef compiles that locale from the image's own sources into $work/locale, and initdb and the
# server run with LOCPATH naming that directory, where glibc looks for it first. testpg.txt records
# the database's datcollate, datctype and datlocprovider beside its settings.
start_test_pg() {
  local version extensions settings collation ci=$src/.github/scripts/postgres-service-settings.sh options
  options=$(bash "$ci" --command) || fail "$ci --command printed no command line"
  [[ $options == "postgres -c "* ]] || fail "$ci --command printed '$options', not a postgres command line"
  options=${options#postgres }
  test_pgdata=$work/testpg/data
  mkdir -p -- "$work/testpg" "$work/locale"
  localedef -i en_US -f UTF-8 "$work/locale/en_US.UTF-8" >"$work/testpg/localedef.log" 2>&1 ||
    fail "localedef could not compile en_US.UTF-8 into $work/locale (testpg/localedef.log)"
  LOCPATH=$work/locale "$pg_bin/initdb" -D "$test_pgdata" -U postgres --auth=trust -E UTF8 --locale-provider=libc --locale=en_US.UTF-8 \
    >"$work/testpg/initdb.log" 2>&1 || fail "initdb of the Job's Postgres failed (testpg/initdb.log)"
  cat >>"$test_pgdata/postgresql.conf" <<EOF

# issue-list-run.sh: on 127.0.0.1 alone, no socket path; CI's settings are pg_ctl's -o.
listen_addresses = '127.0.0.1'
port = $test_pg_port
unix_socket_directories = ''
EOF
  LOCPATH=$work/locale "$pg_bin/pg_ctl" -D "$test_pgdata" -o "$options" -l "$work/testpg/postgres.log" -w -t 120 start >/dev/null ||
    fail "the Job's Postgres did not start (testpg/postgres.log)"
  test_db="postgres://postgres@127.0.0.1:$test_pg_port/postgres?sslmode=disable"
  version=$("$pg_bin/psql" -X -At -d "$test_db" -c 'select version()') || fail "the Job's Postgres answers no select version()"
  [[ $version == "PostgreSQL 18"* ]] || fail "the Job's Postgres is '$version', not PostgreSQL 18"
  extensions=$("$pg_bin/psql" -X -At -d "$test_db" -c "select name || ' ' || default_version from pg_available_extensions where name in ('vector', 'btree_gin', 'pg_stat_statements') order by name") ||
    fail "the Job's Postgres lists no extensions"
  grep -q '^vector ' <<<"$extensions" || fail "the Job's Postgres has no pgvector (vector), which Dispatch's migrations create"
  settings=$("$pg_bin/psql" -X -At -d "$test_db" -c "select string_agg(name || '=' || setting, ' ' order by name) from pg_settings where source = 'command line'") ||
    fail "the Job's Postgres lists no settings"
  collation=$("$pg_bin/psql" -X -At -d "$test_db" -c "select 'datcollate=' || datcollate || ' datctype=' || datctype || ' datlocprovider=' || datlocprovider::text from pg_database where datname = 'postgres'") ||
    fail "the Job's Postgres names no collation of its database postgres"
  printf "version: %s\navailable extensions:\n%s\nstarted with: pg_ctl -o '%s' (.github/scripts/postgres-service-settings.sh --command)\nsettings from its command line: %s\ndatabase postgres: %s\n" \
    "$version" "  ${extensions//$'\n'/$'\n  '}" "$options" "$settings" "$collation" >"$out/testpg.txt"
  upload "$out/testpg.txt"
}

# build_api_test TREE BIN NAME: the D/api test binary of TREE's packages/envoy into BIN, its output
# in $out/NAME.build.log; its status is the caller's to read.
build_api_test() {
  (cd -- "$1/packages/envoy" && GOWORK=off go test -c -o "$2" ./internal/dispatch/api/) >"$out/$3.build.log" 2>&1
}

# run_tests BIN DIR NAME TEST...: TEST... in one run of the test binary BIN, from the package
# directory DIR, against the Job's Postgres with the scale tests on, and with
# DISPATCH_ISSUE_STREAM_TEST_BLOCK at $test_block where the caller sets it (measure_block: the
# stream's block B of the first-row and heap tests); its -test.v output to $out/NAME.test.log and
# the bucket as the run ends, and each test's verdict to $verdicts as "NAME<TAB>TEST<TAB>VERDICT".
run_tests() {
  local bin=$1 dir=$2 name=$3 re t rc=0
  shift 3
  re="^($(
    IFS='|'
    echo "$*"
  ))\$"
  note "$name: $*${test_block:+ with DISPATCH_ISSUE_STREAM_TEST_BLOCK=$test_block}"
  (cd -- "$dir" && DISPATCH_TEST_DATABASE_URL=$test_db DISPATCH_ISSUE_LIST_SCALE_TESTS=1 DISPATCH_ISSUE_STREAM_TEST_BLOCK=${test_block:-} \
    "$bin" -test.count=1 -test.v -test.timeout="$test_timeout" -test.run "$re") >"$out/$name.test.log" 2>&1 || rc=$?
  upload "$out/$name.test.log"
  for t in "$@"; do
    printf '%s\t%s\t%s\n' "$name" "$t" "$(test_verdict "$out/$name.test.log" "$t")" >>"$verdicts"
  done
  note "$name: the test binary exited $rc; $(awk -F '\t' -v n="$name" '$1 == n { printf "%s %s; ", $2, $3 }' "$verdicts")"
}

# test_verdict LOG TEST: TEST's verdict from its own top-level line of the -test.v output LOG: PASS,
# FAIL or SKIP; SKIP too for a pass when a subtest of it skipped; none when the run printed no
# verdict of it (a panic, a timeout, or no such test).
test_verdict() {
  awk -v t="$2" '
    $1 == "---" && $2 == "SKIP:" && index($3, t "/") == 1 { sub_skip = 1 }
    $1 == "---" && $3 == t { v = $2; sub(/:$/, "", v) }
    END { if (v == "") v = "none"; else if (sub_skip && v == "PASS") v = "SKIP"; print v }' "$1"
}

# verdict_of NAME TEST: the verdict run_tests recorded for TEST in the run NAME.
verdict_of() { awk -F '\t' -v n="$1" -v t="$2" '$1 == n && $2 == t { v = $3 } END { print (v == "" ? "none" : v) }' "$verdicts"; }

# finish_tests REPORT AT: the end of a mode of named tests, from the caller's lists failed (the
# tests that failed), skipped (those that gave no pass and no failure, with what they gave) and
# mismatched (check-stream's base verdicts other than the tests' docs name), AT the words before
# the first two ("at the head, " or none): 3 when a test failed or a base verdict mismatched, 4
# when the rest gave no verdict alone, a pass when none of them holds a test.
finish_tests() {
  local report=$1 at=$2 why=""
  ((${#failed[@]} == 0)) || why="${at}${failed[*]} failed"
  if ((${#skipped[@]} > 0)); then
    [ -z "$why" ] || why="$why; "
    why="${why}${at}these gave no pass and no failure: ${skipped[*]}"
  fi
  if ((${#mismatched[@]} > 0)); then
    [ -z "$why" ] || why="$why; "
    why="${why}at the base, ${mismatched[*]}"
  fi
  [ -n "$why" ] || finish 0
  ((${#failed[@]} + ${#mismatched[@]} == 0)) || finish 3 "$why ($report)"
  finish 4 "$why ($report)"
}

# locate_test_files: into test_files, the file of $api_rel at the head that declares each named test
# of check-stream, from the repository's root.
declare -A test_files=()
locate_test_files() {
  local t f
  for t in "${stream_tests[@]}" "$heap_test" "${harness_tests[@]}"; do
    f=$(grep -l "^func $t(" "$src/$api_rel"/*_test.go || true)
    [ -n "$f" ] || fail "no _test.go file of $api_rel declares $t at $head_commit"
    [ "$(grep -c . <<<"$f")" = 1 ] || fail "more than one file of $api_rel declares $t: $(tr '\n' ' ' <<<"$f")"
    test_files[$t]=${f#"$src/"}
  done
}

# run_of TEST: the run of check-stream that holds TEST: stream, heap or harness.
run_of() {
  if [ "$1" = "$heap_test" ]; then
    echo heap
  elif [[ " ${harness_tests[*]} " == *" $1 "* ]]; then
    echo harness
  else
    echo stream
  fi
}

# doc_base_verdict FILE TEST: what TEST's doc comment in FILE names as its verdict at the base
# ("// Base verdict: fails" or "passes"), or nothing.
doc_base_verdict() {
  awk -v t="$2" '
    /^\/\// { if (sub(/^\/\/ Base verdict: /, "")) { split($0, w, " "); v = w[1] }; next }
    $0 ~ ("^func " t "\\(") { print v; exit }
    { v = "" }' "$1"
}

# field LINE KEY: the value of KEY=value in the request line LINE, or "-".
field() { awk -v k="$2" '{ for (i = 1; i <= NF; i++) if (index($i, k "=") == 1) { print substr($i, length(k) + 2); found = 1; exit } } END { if (!found) print "-" }' <<<"$1"; }

# ---- check-stream ------------------------------------------------------------------------------

# measure_block BIN: the block B at each of $blocks on the 7,558-issue listing (the header says
# how), into $out/block.tsv, a row each: B, the first-row test's verdict at that B, the heap test's,
# first_byte_ms, db_ms, elapsed_ms, bytes and stream_fetches of the streamed 7,558-issue listing,
# and the heap the 7,558 and the 75,580 listings added. The tree's own B ($block_default, which
# run_check_stream reads once) is the head's runs'; each other B is a run of the first-row test and
# one of the heap test of the head's test binary BIN with DISPATCH_ISSUE_STREAM_TEST_BLOCK=B.
measure_block() {
  local bin=$1 b first heap heap_log lines line small large h_small h_large
  printf 'B\tfirst-row test\theap test\tfirst_byte_ms\tdb_ms\telapsed_ms\tbytes\tstream_fetches\theap 7558\theap 75580\n' >"$out/block.tsv"
  for b in "${blocks[@]}"; do
    if [ "$b" = "$block_default" ]; then
      first=$(verdict_of head-stream "$first_row_test")
      heap=$(verdict_of head-heap "$heap_test")
      heap_log=$out/head-heap.test.log
    else
      test_block=$b run_tests "$bin" "$src/$api_rel" "head-b$b-first-row" "$first_row_test"
      test_block=$b run_tests "$bin" "$src/$api_rel" "head-b$b-heap" "$heap_test"
      first=$(verdict_of "head-b$b-first-row" "$first_row_test")
      heap=$(verdict_of "head-b$b-heap" "$heap_test")
      heap_log=$out/head-b$b-heap.test.log
    fi
    # The heap test reads the streamed 7,558-issue listing first and the 75,580 one second; its
    # buffered control's two follow.
    lines=$(awk 'index($0, "msg=\"dispatch: request\"") && index($0, " method=GET ") && index($0, " route=/api/v1/issues ") { print; if (++n == 2) exit }' "$heap_log")
    [ "$(grep -c . <<<"$lines")" = 2 ] || fail "the heap run at B=$b logged no two GET /api/v1/issues request lines ($(basename -- "$heap_log"))"
    line=$(sed -n 1p <<<"$lines")
    small=$(field "$line" bytes) large=$(field "$(sed -n 2p <<<"$lines")" bytes)
    if ! [[ $small =~ ^[0-9]+$ && $large =~ ^[0-9]+$ ]] || ((small >= large)); then
      fail "the heap run at B=$b logged its listings' bytes as $small and $large, not the 7,558-issue listing before the 75,580 one"
    fi
    read -r h_small h_large < <(sed -nE 's/.*streamed heap delta: Scale\(7558\)=([0-9]+) bytes, Scale\(75580\)=([0-9]+) bytes.*/\1 \2/p' "$heap_log" | awk 'END { print ($1 == "" ? "- -" : $0) }')
    printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$b" "$first" "$heap" "$(field "$line" first_byte_ms)" "$(field "$line" db_ms)" \
      "$(field "$line" elapsed_ms)" "$small" "$(field "$line" stream_fetches)" "$h_small" "$h_large" >>"$out/block.tsv"
  done
  upload "$out/block.tsv"
}

# block_rule: the B the plan's rule takes from $out/block.tsv: the smallest B whose db_ms is within
# 5% of the largest B's; "none" when a reading is missing.
block_rule() {
  awk -F '\t' 'NR > 1 { b[NR] = $1; d[NR] = $5; if ($5 !~ /^[0-9]+$/) missing = 1; if ($1 + 0 > maxb) { maxb = $1 + 0; maxd = $5 } ; n = NR }
    END {
      if (missing || n < 2) { print "none"; exit }
      best = ""
      for (i = 2; i <= n; i++) if (d[i] <= 1.05 * maxd && (best == "" || b[i] + 0 < best + 0)) best = b[i]
      print best
    }' "$out/block.tsv"
}

# base_tree_for_tests: the base tree of check-stream (the header says what it holds) under
# $work/base-tree, and the copies it took in $out/base-tree.txt.
base_tree_for_tests() {
  local tree=$work/base-tree t f seams=$api_rel/issue_list_stream_seams_test.go seed=packages/envoy/internal/dispatch/store/storetest/issuelistseed
  fetch_commit "$base_commit"
  export_base "$tree"
  : >"$out/base-tree.txt"
  for t in "${!test_files[@]}"; do
    f=${test_files[$t]}
    if [ ! -e "$tree/$f" ] && ! git -C "$src" cat-file -e "$base_commit:$f" 2>/dev/null; then
      cp -- "$src/$f" "$tree/$f"
      printf 'copied %s from the head\n' "$f" >>"$out/base-tree.txt"
    fi
  done
  if [ -e "$tree/$api_rel/issue_list_stream_test.go" ] && ! git -C "$src" cat-file -e "$base_commit:$seams" 2>/dev/null; then
    {
      printf '// The base tree'"'"'s shim of issue_list_stream_seams_test.go, written by issue-list-run.sh: each\n'
      printf '// seam sets nothing and answers false, since the base has no stream.\n\n'
      awk '/^func [A-Za-z0-9_]+\(.*\) bool \{$/ { print; print "\treturn false"; skip = 1; next }
        skip && /^}$/ { print; skip = 0; next }
        skip { next }
        { print }' "$src/$seams"
    } >"$tree/$seams"
    printf 'wrote %s as a shim of the head'"'"'s whose functions set nothing and answer false\n' "$seams" >>"$out/base-tree.txt"
  fi
  if ! git -C "$src" cat-file -e "$base_commit:$seed" 2>/dev/null; then
    cp -R -- "$src/$seed" "$tree/$seed"
    printf 'copied %s/ from the head\n' "$seed" >>"$out/base-tree.txt"
  fi
  upload "$out/base-tree.txt"
}

run_check_stream() {
  local t name got want at_base rule block_default rows=() failed=() skipped=() mismatched=()
  verdicts=$out/verdicts.tsv
  : >"$verdicts"
  locate_test_files
  [ -z "$base_commit" ] || fetch_commit "$base_commit"
  start_test_pg
  mkdir -p -- "$work/bin"
  block_default=$(sed -nE 's/^[[:space:]]*defaultIssueStreamBlockSize = ([0-9]+)[[:space:]]*$/\1/p' "$src/$api_rel/issue_list_stream.go")
  [[ $block_default =~ ^[0-9]+$ ]] || fail "$api_rel/issue_list_stream.go names no single defaultIssueStreamBlockSize at $head_commit"
  build_api_test "$src" "$work/bin/api-head.test" head-api || fail "the D/api test binary did not build at $head_commit (head-api.build.log)"
  run_tests "$work/bin/api-head.test" "$src/$api_rel" head-stream "${stream_tests[@]}"
  run_tests "$work/bin/api-head.test" "$src/$api_rel" head-heap "$heap_test"
  run_tests "$work/bin/api-head.test" "$src/$api_rel" head-harness "${harness_tests[@]}"
  measure_block "$work/bin/api-head.test"
  if [ -n "$base_commit" ]; then
    base_tree_for_tests
    build_api_test "$work/base-tree" "$work/bin/api-base.test" base-api ||
      fail "the base tree's D/api test binary did not build at $base_commit with the head's test files (base-api.build.log)"
    run_tests "$work/bin/api-base.test" "$work/base-tree/$api_rel" base-stream "${stream_tests[@]}"
    run_tests "$work/bin/api-base.test" "$work/base-tree/$api_rel" base-heap "$heap_test"
    run_tests "$work/bin/api-base.test" "$work/base-tree/$api_rel" base-harness "${harness_tests[@]}"
  fi
  rule=$(block_rule)
  for t in "${stream_tests[@]}" "$heap_test" "${harness_tests[@]}"; do
    name=$(run_of "$t")
    got=$(verdict_of "head-$name" "$t")
    case $got in
      PASS) ;;
      FAIL) failed+=("$t") ;;
      *) skipped+=("$t $got") ;;
    esac
    if [ -n "$base_commit" ]; then
      want=$(doc_base_verdict "$src/${test_files[$t]}" "$t")
      want=${want:-passes}
      at_base=$(verdict_of "base-$name" "$t")
      case $want:$at_base in
        fails:FAIL | passes:PASS) ;;
        *) mismatched+=("$t ($at_base at the base, whose doc says it $want)") ;;
      esac
      rows+=("| $t | $got | $want | $at_base |")
    else
      rows+=("| $t | $got | - | - |")
    fi
  done

  {
    printf '# c-stream run %s\n\n' "$run"
    printf 'Head %s%s; the Job'"'"'s Postgres: %s; %s.\n\n' "$head_commit" "${base_commit:+, base $base_commit}" "$(sed -n 1p "$out/testpg.txt")" "$(cgroup_reading)"
    printf '| Test | Head | Base (its doc'"'"'s verdict there) | Base |\n| --- | --- | --- | --- |\n'
    printf '%s\n' "${rows[@]}"
    printf '\n## The block B on the 7,558-issue listing\n\n'
    printf 'The tree'"'"'s default is B = %s. Each other B is the head'"'"'s test binary run with DISPATCH_ISSUE_STREAM_TEST_BLOCK=B, which the first-row and heap tests serve their streams with; each reading is one listing of the heap test, streamed: its request line'"'"'s first_byte_ms, db_ms (summed over the stream'"'"'s statements), elapsed_ms, bytes and stream_fetches, and the heap delta the test logs.\n\n' "$block_default"
    awk -F '\t' 'NR == 1 { h = "|"; s = "|"; for (i = 1; i <= NF; i++) { h = h " " $i " |"; s = s " --- |" } print h; print s; next }
      { r = "|"; for (i = 1; i <= NF; i++) r = r " " $i " |"; print r }' "$out/block.tsv"
    printf '\nThe plan'"'"'s rule (the smallest B whose db_ms is within 5%% of the largest B'"'"'s) takes B = %s.\n' "$rule"
  } >"$out/check-stream.md"
  upload "$out/check-stream.md"
  printf '\n========== check-stream ==========\n' >&2
  cat -- "$out/check-stream.md" >&2

  [ "$rule" != none ] || fail "a reading of the block B is missing (block.tsv)"
  finish_tests check-stream.md "at the head, "
}

# ---- v1-same -----------------------------------------------------------------------------------

run_v1_same() {
  local b=$work/v1base t v rc=0 failed=() skipped=() mismatched=() lines=() compare=packages/envoy/cmd/dispatch/issue_list_v1_compare_test.go
  verdicts=$out/verdicts.tsv
  : >"$verdicts"
  fetch_commit "$base_commit"
  [ -f "$src/$compare" ] || fail "the head $head_commit holds no $compare"
  start_test_pg
  export_base "$b"
  logged v1-base-build env GOWORK=off go -C "$b/packages/envoy" build -o "$b/envoy-dispatch" ./cmd/dispatch ||
    fail "the base server did not build at $base_commit (v1-base-build.log)"
  printf 'head=%s\nbase=%s\nbase_server_sha256=%s\n' "$head_commit" "$base_commit" "$(sha256sum "$b/envoy-dispatch" | awk '{ print $1 }')" >"$out/v1-same.txt"
  upload "$out/v1-same.txt" "$out/v1-base-build.log"
  (cd -- "$src/packages/envoy" && DISPATCH_BASE_SERVER=$b/envoy-dispatch DISPATCH_TEST_DATABASE_URL=$test_db ISSUE_LIST_V1_SCALE=1 \
    GOWORK=off go test -count=1 -v -timeout "$test_timeout" -run "^($(
      IFS='|'
      echo "${v1_tests[*]}"
    ))\$" ./cmd/dispatch/) >"$out/v1-same.test.log" 2>&1 || rc=$?
  upload "$out/v1-same.test.log"
  for t in "${v1_tests[@]}"; do
    v=$(test_verdict "$out/v1-same.test.log" "$t")
    case $v in
      PASS) ;;
      FAIL) failed+=("$t") ;;
      *) skipped+=("$t $v") ;;
    esac
    lines+=("- $t: $v")
  done
  {
    printf '# c-v1-same run %s\n\nHead %s, base %s (its server %s); the Job'"'"'s Postgres: %s; go test exited %s.\n\n' \
      "$run" "$head_commit" "$base_commit" "$(sed -n 3p "$out/v1-same.txt")" "$(sed -n 1p "$out/testpg.txt")" "$rc"
    printf '%s\n' "${lines[@]}"
    printf '\nWhat the compare test logged:\n\n```\n'
    grep -E '^[[:space:]]+issue_list_v1_compare_test\.go:[0-9]+:' "$out/v1-same.test.log" || true
    printf '```\n'
  } >"$out/v1-same.md"
  upload "$out/v1-same.md"
  printf '\n========== v1-same ==========\n' >&2
  cat -- "$out/v1-same.md" >&2
  finish_tests v1-same.md ""
}

# ---- lint-counts -------------------------------------------------------------------------------

# lint_gowork TREE: the GOWORK the quality adapter gives packages/envoy in TREE (golangciGoWork):
# the nearest go.work at or above it, when its use lines list it, else off.
lint_gowork() {
  local tree=$1 dir work use module
  module=$(cd -- "$tree/packages/envoy" && pwd -P)
  for dir in packages/envoy/ packages/ ""; do
    work=$tree/${dir}go.work
    [ -f "$work" ] || continue
    while IFS= read -r use; do
      [[ $use == /* ]] || use=$tree/$dir$use
      if [ "$(cd -- "$use" 2>/dev/null && pwd -P)" = "$module" ]; then
        printf '%s\n' "$work"
        return 0
      fi
    done < <(go work edit -json "$work" | jq -r '.Use[]?.DiskPath')
    echo off
    return 0
  done
  echo off
}

# lint_side SIDE TREE: golangci-lint over the two prefixes of TREE's packages/envoy into
# $out/lint-SIDE.json, its text in $out/lint-SIDE.log; refuses a run that could not read its input
# (an exit other than 0 or 1, no Issues list, a typecheck finding), as the adapter does.
lint_side() {
  local side=$1 tree=$2 gowork rc=0 typecheck
  gowork=$(lint_gowork "$tree")
  note "golangci-lint at the $side, GOWORK=$gowork"
  (cd -- "$tree/packages/envoy" && GOWORK=$gowork "$lint_bin" run --config "$lint_config" \
    --output.json.path "$out/lint-$side.json" --output.text.path stderr ./internal/dispatch/... ./cmd/dispatch/...) >"$out/lint-$side.log" 2>&1 || rc=$?
  upload "$out/lint-$side.log"
  ((rc == 0 || rc == 1)) || fail "golangci-lint exited $rc at the $side (lint-$side.log)"
  jq -e '.Issues | type == "array"' "$out/lint-$side.json" >/dev/null 2>&1 || fail "golangci-lint's JSON report at the $side holds no Issues list (lint-$side.json)"
  upload "$out/lint-$side.json"
  typecheck=$(jq -r '.Issues[] | select(.FromLinter == "typecheck") | "\(.Pos.Filename):\(.Pos.Line): \(.Text)"' "$out/lint-$side.json")
  [ -z "$typecheck" ] || fail "golangci-lint could not type-check the $side: $(tr '\n' ';' <<<"$typecheck")"
}

run_lint_counts() {
  local pin base_tree=$work/base-tree version new count_base count_head linters_base linters_head row qrc=0 why=""
  fetch_commit "$base_commit"
  pin=$(sed -nE 's/^const GolangciVersion = "(v[0-9]+\.[0-9]+\.[0-9]+)"$/\1/p' "$src/tools/quality/internal/tools/golangci.go")
  [ -n "$pin" ] || fail "tools/quality/internal/tools/golangci.go names no GolangciVersion at $head_commit"
  lint_dir=$work/golangci-lint-$pin lint_bin=$lint_dir/golangci-lint lint_config=$work/golangci.base.yml
  mkdir -p -- "$lint_dir"
  # As the adapter installs it (golangciInstall): go install outside any workspace, with no GOFLAGS.
  (cd -- "$lint_dir" && logged lint-install env GOBIN="$lint_dir" GOWORK=off GOFLAGS= go install "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$pin") ||
    fail "go install golangci-lint@$pin failed (lint-install.log)"
  version=$("$lint_bin" version --short) || fail "golangci-lint version --short failed"
  [ "${version#v}" = "${pin#v}" ] || fail "golangci-lint says it is $version, not $pin"
  git -C "$src" show "$base_commit:.golangci.yml" >"$lint_config" || fail "the base $base_commit holds no .golangci.yml"
  git -C "$src" worktree add -q --detach "$base_tree" "$base_commit" || fail "could not check out the base $base_commit as a worktree"
  lint_side base "$base_tree"
  lint_side head "$src"
  count_base=$(jq '[.Issues[] | select(.FromLinter != "typecheck")] | length' "$out/lint-base.json") || fail "could not count the base's findings"
  count_head=$(jq '[.Issues[] | select(.FromLinter != "typecheck")] | length' "$out/lint-head.json") || fail "could not count the head's findings"
  linters_base=$(jq -c '[.Issues[].FromLinter] | group_by(.) | map({(.[0]): length}) | add // {}' "$out/lint-base.json") || fail "could not count the base's findings by linter"
  linters_head=$(jq -c '[.Issues[].FromLinter] | group_by(.) | map({(.[0]): length}) | add // {}' "$out/lint-head.json") || fail "could not count the head's findings by linter"
  new=$(jq -n -r --slurpfile b "$out/lint-base.json" --slurpfile h "$out/lint-head.json" '
    def counted(r): [r.Issues[] | "\(.FromLinter)\t\(.Pos.Filename)\t\(.Text)"] | group_by(.) | map({key: .[0], value: length}) | from_entries;
    counted($b[0]) as $base | counted($h[0]) | to_entries[] | select(.value > ($base[.key] // 0)) | "\(.value - ($base[.key] // 0))\t\(.key)"') ||
    fail "could not compare the head's findings with the base's"
  {
    printf '# golangci-lint counts, run %s\n\n' "$run"
    printf 'golangci-lint %s with the base'"'"'s .golangci.yml over ./internal/dispatch/... and ./cmd/dispatch/... of packages/envoy.\n\n' "$version"
    printf '| Side | Commit | Findings | By linter |\n| --- | --- | --- | --- |\n'
    printf '| base | %s | %s | %s |\n' "$base_commit" "$count_base" "$linters_base"
    printf '| head | %s | %s | %s |\n' "$head_commit" "$count_head" "$linters_head"
    # shellcheck disable=SC2016 # Markdown's code fence, not a command substitution
    printf '\nThe head'"'"'s findings that the base has fewer of, by linter, file and text (count, linter, file, text):\n\n```\n%s\n```\n' "${new:-none}"
  } >"$out/lint-counts.md"
  upload "$out/lint-counts.md"
  printf 'lint-counts: base %s: %s findings; head %s: %s findings\n' "$base_commit" "$count_base" "$head_commit" "$count_head"

  if [ "$quality" = 1 ]; then
    (cd -- "$src" && logged quality-build go -C tools/quality/cmd/quality build .) || fail "the quality report did not build (quality-build.log)"
    (cd -- "$src" && logged quality tools/quality/cmd/quality/quality report --base "$base_commit" --head "$head_commit" --tools golangci-lint --out "$out/quality") || qrc=$?
    upload "$out/quality.log"
    [ -f "$out/quality/report.json" ] || fail "the quality report exited $qrc and wrote no report.json (quality.log)"
    cp -- "$out/quality/report.json" "$out/quality-report.json"
    upload "$out/quality-report.json"
    [ ! -f "$out/quality/summary.md" ] || { cp -- "$out/quality/summary.md" "$out/quality-summary.md" && upload "$out/quality-summary.md"; }
    row=$(jq -c '[.Rows[] | select(.Tool == "golangci-lint")] | .[0] // null' "$out/quality/report.json")
    printf '\nThe quality report (exit %s): Base %s, Head %s, its golangci-lint row: %s\n' "$qrc" \
      "$(jq -r .Base "$out/quality/report.json")" "$(jq -r .Head "$out/quality/report.json")" "$row" | tee -a "$out/lint-counts.md"
    upload "$out/lint-counts.md"
    jq -e --arg b "$base_commit" --arg h "$head_commit" '.Base == $b and .Head == $h' "$out/quality/report.json" >/dev/null ||
      fail "the quality report names other commits than $base_commit and $head_commit (quality-report.json)"
    [ "$(jq -r '.Status // ""' <<<"$row")" = ran ] || fail "the quality report's golangci-lint row is not ran: $row"
  fi
  printf '\n========== lint-counts ==========\n' >&2
  cat "$out/lint-counts.md" >&2
  [ -z "$new" ] || why="the head has findings the base has fewer of: $(wc -l <<<"$new") (lint-counts.md)"
  [ -z "$why" ] || finish 3 "$why"
  finish 0
}

# ---- load --------------------------------------------------------------------------------------

# stack_psql DB ARG...: psql on the stack's Postgres as postgres, unaligned and quiet, stopping at
# the first error.
stack_psql() {
  local db=$1
  shift
  "$pg_bin/psql" -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -p "$pg_port" -U postgres -d "$db" "$@"
}

# jsonlog_files: the stack Postgres's jsonlog files in the order they were written (their names
# hold the time they were opened).
jsonlog_files() {
  local files=()
  shopt -s nullglob
  files=("$LOADTEST_ROOT/pg/log"/*.json)
  shopt -u nullglob
  ((${#files[@]} == 0)) || printf '%s\n' "${files[@]}"
}

# jsonlog_sizes: each jsonlog file of the stack Postgres with its size in bytes now, a line
# "<bytes> <file>" each, in the order the files were written: a bound of a window of the log.
jsonlog_sizes() {
  local f
  while IFS= read -r f; do
    [ -z "$f" ] || printf '%s %s\n' "$(stat -c %s -- "$f")" "$f"
  done <<<"$(jsonlog_files)"
}

# statement_filter: the jq program that turns the stack Postgres's jsonlog lines into the
# statements that may be a listing's, one {ms, sql, args} a line: each "execute" line of database
# dispatch that psql did not send, whose statement is a read (after leading whitespace and
# comments its text starts with select; with, and no insert, update or delete in it, so no
# data-modifying CTE; declare; or fetch) and names issues or is a fetch. Dispatch's own loops'
# writes (update issues set tasks_done ...) are not reads, and its loops' reads are dropped by
# keep_form_statements.
# shellcheck disable=SC2016 # jq's program, whose $-words are its own
statement_filter='fromjson? // empty
  | select((.dbname // "") == "dispatch" and (.application_name // "") != "psql")
  | select(.message | test("^duration: [0-9.]+ ms  execute "))
  | {ms: (.message | capture("^duration: (?<ms>[0-9.]+) ms").ms | tonumber),
     sql: (.message | sub("^duration: [0-9.]+ ms  execute [^:]*: "; "")),
     args: ((.detail // "") | if startswith("Parameters: ") then sub("^Parameters: "; "") | gsub("(?<sep>^|, )\\$[0-9]+ = "; .sep) else "" end)}
  | (.sql | sub("^(\\s+|/\\*([^*]|\\*+[^*/])*\\*+/|--[^\\n]*)*"; "") | ascii_downcase) as $text
  | select(($text | test("^(select|declare|fetch)\\b"))
      or (($text | test("^with\\b")) and ($text | test("\\b(insert|update|delete)\\b") | not)))
  | select(($text | test("^fetch\\b")) or (.sql | test("\\bissues\\b"; "i")))'

# window_bytes BEFORE AFTER: the bytes the stack Postgres's jsonlog gained from the sizes BEFORE to
# the sizes AFTER (jsonlog_sizes before and after the window): of each file AFTER names, its bytes
# past the size BEFORE gives it (from its start for a file not yet written then) up to its size
# AFTER, so each window reads its own bytes and not the whole log.
window_bytes() {
  local size file from
  while read -r size file; do
    [ -n "$file" ] || continue
    from=$(awk -v f="$file" 'substr($0, index($0, " ") + 1) == f { print $1; exit }' <<<"$1")
    from=${from:-0}
    ((size > from)) || continue
    dd if="$file" iflag=skip_bytes,count_bytes skip="$from" count=$((size - from)) bs=1M status=none
  done <<<"$2"
}

# window_statements BEFORE AFTER: statement_filter over window_bytes.
window_statements() {
  window_bytes "$1" "$2" | jq -R -c "$statement_filter"
}

# window_work_mem BEFORE AFTER: the work_mem that the window's last statement of database dispatch
# that sets one for its own transaction names (set_config('work_mem', '<value>', true), as
# api's inPlainReadSnapshot sends it), or nothing where none does: the statements a request reads
# in that transaction run at that work_mem, so their EXPLAIN must too, where Postgres would
# otherwise plan them at the database's own and choose plans the server does not run.
# shellcheck disable=SC2016 # jq's program, whose $-words are its own
window_work_mem() {
  window_bytes "$1" "$2" | jq -R -r 'fromjson? // empty
    | select((.dbname // "") == "dispatch" and (.application_name // "") != "psql")
    | .message | capture("set_config\\(\\s*'"'"'work_mem'"'"'\\s*,\\s*'"'"'(?<v>[^'"'"']+)'"'"'\\s*,\\s*true\\s*\\)").v' | tail -n 1
}

# keep_form_statements WINDOW BACKGROUND: of the statements of a form's window (the file WINDOW,
# window_statements' lines), those whose text is none of the request-free window's (the file
# BACKGROUND), each text with its parameters once, in the order they were sent; printed as one
# object: the statements kept, the fetches among the window's statements before the text and its
# parameters were kept once (a stream's fetches share one text), and how many statements each
# step dropped.
keep_form_statements() {
  jq -s -c --slurpfile background "$2" '
    (reduce $background[] as $b ({}; .[$b.sql] = true)) as $loops
    | length as $read
    | map(select($loops[.sql] != true)) as $own
    | ($own | reduce .[] as $s ({seen: {}, out: []};
        ([$s.sql, $s.args] | tojson) as $key
        | if .seen[$key] then . else .seen[$key] = true | .out += [$s] end) | .out) as $kept
    | {statements: $kept,
       fetches: ($own | map(select(.sql | test("^\\s*fetch\\s"; "i"))) | length),
       window_reads: $read, dropped_as_loops: ($read - ($own | length)), dropped_as_repeats: (($own | length) - ($kept | length))}' "$1"
}

# mix_forms MIX FILE: each form of the route mix MIX as the load client sends it over the seeded
# corpus, from loadgen issue-list-forms (the client's own render of each form's path, identity,
# encoding and trees header, beside its rate and whether it is the priority page's), into FILE, one
# JSON line a form, uploaded; a mix or a corpus that loadgen refuses ends the run.
mix_forms() {
  local err=${2%.jsonl}.err
  "$lt/stack.sh" loadgen issue-list-forms -mix "$1" -issue-list-corpus "$LOADTEST_ROOT/issue-list-corpus.json" >"$2" 2>"$err" ||
    fail "loadgen issue-list-forms refused $(basename -- "$1") or the corpus: $(tr '\n' ' ' <"$err")"
  [ -s "$2" ] || fail "loadgen issue-list-forms printed no form of $1"
  upload "$2"
}

# plan_terms: the jq definition of terms, the top-level terms of one statement's EXPLAIN (ANALYZE,
# BUFFERS, FORMAT JSON) document's plan (its first element), each {term, ms, share}: each CTE,
# InitPlan and SubPlan that hangs off the main plan's tree (a node whose Parent Relationship is
# InitPlan or SubPlan, reached from the top node through no other such node: a CTE is always an
# InitPlan of the top node, named "CTE <name>"), and the main plan, the top node itself. A term's
# ms is its node's Actual Total Time times its Actual Loops (the subtree's time, its loops summed),
# and its share that as a percentage of the statement's Execution Time. A node's time holds the
# time of every node below it, and PostgreSQL runs a CTE's plan where its CTE Scan first reads it,
# so a CTE's time is also inside the time of the term that scans it (the main plan, or another
# CTE), and a term that is an InitPlan or SubPlan of a node is inside that node's: the shares are
# each of the whole execution, not parts of it, and do not add up to 100. With it, hashes: every
# hash node of the plan, InitPlans and SubPlans included, as EXPLAIN ANALYZE gives its memory, from
# which work_mem is sized: a Hash node's buckets and batches (now and as planned) and its peak memory
# in kB, a HashAggregate's (Strategy Hashed, or Mixed) planned partitions, batches, peak memory and
# disk use, and a hashed SubPlan's top node, whose memory EXPLAIN does not give; each with its
# rows (Actual Rows times Actual Loops) and loops. PostgreSQL 18 names a hashed SubPlan "SubPlan
# <n>" and marks it hashed only where an expression reads it, "(hashed SubPlan <n>)", where an
# older one names it "hashed SubPlan <n>": either way its subplan reads "hashed SubPlan <n>".
# shellcheck disable=SC2016 # jq's program, whose $-words are its own
plan_terms='def terms: ."Execution Time" as $exec
  | def term($name): (."Actual Total Time" * ."Actual Loops") as $ms
      | {term: $name, ms: ($ms * 1000 | round / 1000), share: (if $exec > 0 then ($ms / $exec * 10000 | round / 100) else null end)};
  [(.Plan | recurse(.Plans[]? | select(."Parent Relationship" != "InitPlan" and ."Parent Relationship" != "SubPlan"))
      | .Plans[]? | select(."Parent Relationship" == "InitPlan" or ."Parent Relationship" == "SubPlan") | term(."Subplan Name")),
    (.Plan | term("main plan"))];
  def hashes: ([.. | strings | match("hashed (SubPlan [0-9]+)"; "g") | .captures[0].string] | unique) as $hashed
    | [.Plan | recurse(.Plans[]?)
    | (."Subplan Name" as $n | if $n != null and any($hashed[]; . == $n) then "hashed " + $n else $n end) as $subplan
    | select(."Node Type" == "Hash" or ."Strategy" == "Hashed" or ."Strategy" == "Mixed" or (($subplan // "") | startswith("hashed ")))
    | {node: (if ."Node Type" == "Aggregate" and ."Strategy" == "Hashed" then "HashAggregate" elif ."Node Type" == "Aggregate" and ."Strategy" == "Mixed" then "MixedAggregate"
              elif ."Node Type" == "SetOp" and ."Strategy" == "Hashed" then "HashSetOp" else ."Node Type" end),
       subplan: $subplan, buckets: ."Hash Buckets", original_buckets: ."Original Hash Buckets",
       batches: (."Hash Batches" // ."HashAgg Batches"), original_batches: ."Original Hash Batches", planned_partitions: ."Planned Partitions",
       peak_memory_kb: ."Peak Memory Usage", disk_kb: ."Disk Usage", rows: (."Actual Rows" * ."Actual Loops"), loops: ."Actual Loops"}];'

# form_headers FORM WHO ENCODING TREES FILE: into FILE, the headers of one request of the form FORM
# as the load client sends it (routeForm.setHeaders and the identity of its line), its User-Agent
# apart: Accept, WHO's identity (token: person-0's own agent token, from the seed's tokens.json;
# agent: the stack's bearer; person and person:<login>: the identity header), and Accept-Encoding
# and Dispatch-Trees as ENCODING and TREES name them.
form_headers() {
  local form=$1 who=$2 encoding=$3 trees=$4 file=$5 ident tokens=$LOADTEST_ROOT/tokens.json
  case $who in
    token) ident="Authorization: Bearer $(jq -er '."person-0"' "$tokens")" || fail "the people's tokens $tokens hold none of person-0" ;;
    agent) ident="Authorization: Bearer $(jq -er .dispatch_token "$stack_json")" || fail "$stack_json holds no dispatch_token" ;;
    person) ident="X-Dispatch-User: person-0" ;;
    person:*) ident="X-Dispatch-User: ${who#person:}" ;;
    *) fail "the form $form names the identity $who, which this script does not send" ;;
  esac
  {
    printf 'Accept: application/json\n%s\n' "$ident"
    [ "$encoding" != gzip ] || printf 'Accept-Encoding: gzip\n'
    [ "$trees" != true ] || printf 'Dispatch-Trees: 1\n'
  } >"$file"
}

# explain_request MIX_FORM PAGE RATE PATH WHO ENCODING TREES: under explain_pass (its dir and the
# mix's form's line: RATE, WHO, ENCODING and TREES), one request of the form MIX_FORM at PATH: its
# first page (PAGE first), as the form's name, or its last (PAGE last), as MIX_FORM-last, with the
# form's headers (form_headers). It keeps the answer's body (<form>.body), the statements of the
# request's window of the stack Postgres's jsonlog and those kept as its own (<form>.window.jsonl
# and <form>.statements.json), the work_mem its read's transaction set (window_work_mem, null where
# it set none), and its line of forms.jsonl, and sends it with the User-Agent of its name, so its
# line of Dispatch's log is its own.
explain_request() {
  local mix_form=$1 page=$2 rate=$3 path=$4 who=$5 encoding=$6 trees=$7 form=$1 before after status bytes ttfb total code work_mem
  [ "$page" = first ] || form=$mix_form-last
  form_headers "$form" "$who" "$encoding" "$trees" "$work/tmp/explain-headers"
  before=$(jsonlog_sizes)
  read -r status bytes ttfb total < <(curl -sS --max-time 300 -H @"$work/tmp/explain-headers" -A "loadgen-issue-list/$form" \
    -o "$dir/$form.body" -w '%{http_code} %{size_download} %{time_starttransfer} %{time_total}\n' \
    "http://127.0.0.1:$dispatch_port$path" </dev/null 2>"$dir/$form.curl.err" || true)
  sleep 2
  after=$(jsonlog_sizes)
  window_statements "$before" "$after" >"$dir/$form.window.jsonl" ||
    fail "could not read the statements of the form $form from the stack Postgres's jsonlog"
  keep_form_statements "$dir/$form.window.jsonl" "$dir/background.statements.jsonl" >"$dir/$form.statements.json" ||
    fail "could not keep the form $form's own statements (explain/$form.window.jsonl)"
  work_mem=$(window_work_mem "$before" "$after") || fail "could not read the work_mem of the form $form's read from the stack Postgres's jsonlog"
  code=$({ gzip -dc <"$dir/$form.body" 2>/dev/null || cat -- "$dir/$form.body"; } | jq -r '.error.code // .code // empty' 2>/dev/null || true)
  jq -c --arg form "$form" --arg mix_form "$mix_form" --arg page "$page" --arg rate "$rate" --arg path "$path" --arg who "$who" \
    --arg encoding "$encoding" --arg trees "$trees" --arg status "${status:-000}" --arg bytes "${bytes:-0}" --arg ttfb "${ttfb:-0}" \
    --arg total "${total:-0}" --arg code "$code" --arg work_mem "$work_mem" \
    '{form: $form, mix_form: $mix_form, page: $page, rate: ($rate | tonumber), path: $path, identity: $who, encoding: $encoding,
      trees: ($trees == "true"), status: ($status | tonumber), bytes: ($bytes | tonumber), first_byte_s: ($ttfb | tonumber),
      total_s: ($total | tonumber), error_code: $code, work_mem: (if $work_mem == "" then null else $work_mem end)} + .' "$dir/$form.statements.json" >>"$dir/forms.jsonl" ||
    fail "could not record the form $form (explain/$form.statements.json)"
  note "explain: $form answered $status, $bytes bytes: $(jq -r '"\(.statements | map(select(.sql | test("^\\s*fetch\\s"; "i") | not)) | length) statements and \(.fetches) fetches of its own, of the window'"'"'s \(.window_reads) reads (\(.dropped_as_loops) dropped as the loops'"'"', \(.dropped_as_repeats) as repeats)"' "$dir/$form.statements.json")"
}

# path_with_def: the jq definition with($key; $value), the request path $path (a jq variable its
# caller binds) with each key= pair of its query left out and one key=value added at its end: the
# path of another page of a form, which last_page_path and v2_totals send.
# shellcheck disable=SC2016 # jq's definition, whose $-words are its own
path_with_def='def with($key; $value): ($path | index("?")) as $at
  | $path[:$at] + "?" + ([$path[$at + 1:] | split("&")[] | select(startswith($key + "=") | not)] + ["\($key)=\($value)"] | join("&"));'

# last_page_path BODY PATH: the path of the last page of the form whose first page, at PATH,
# answered BODY (gzipped or not): PATH with offset= the last multiple of the page's limit below its
# total, or, where its total is null (changed_after), with changed_after= its changed_through while
# it says changed_complete false (path_with_def). Nothing for a form whose first page is its last,
# or a body that is no page.
last_page_path() {
  { gzip -dc <"$1" 2>/dev/null || cat -- "$1"; } | jq -r --arg path "$2" "$path_with_def"'
    if (.total | type) == "number" and (.limit | type) == "number" and .limit > 0 and .total > .limit then
      with("offset"; ((.total - 1) / .limit | floor) * .limit)
    elif .total == null and (.changed_through | type) == "number" and .changed_complete == false then
      with("changed_after"; .changed_through)
    else empty end' 2>/dev/null || true
}

# explain_statement_timeout bounds each EXPLAIN (ANALYZE) of explain_pass. A statement that runs
# longer at rest cannot meet the read limits under load, so its plan is recorded as one that did
# not EXPLAIN, with the timeout as its error, rather than holding the run to its Job's deadline.
explain_statement_timeout=60s

# explain_forms PAGES MIXES FORMS...: the statements of one request of each form of the files FORMS
# (mix_forms' lines of the route mixes MIXES names), with PAGES last a second request of its last
# page (last_page_path) for each form whose first page is not its last, and EXPLAIN (ANALYZE,
# BUFFERS) of each, custom and generic (the header says how), on a reset of the stack from the
# seeded template (explain_pass), into $out/explain/ and explain.md.
explain_forms() {
  local pages=$1 mixes=$2 dir=$out/explain how_pages="" version extensions
  mkdir -p -- "$dir"
  logged explain-reset "$lt/stack.sh" reset "$out/explain-dispatch.log" || fail "stack.sh reset before the forms' EXPLAIN failed (explain-reset.log)"

  # The running database: the step's reset clones the same template.
  version=$(stack_psql dispatch -c 'select version()') || fail "the stack's database answers no select version()"
  extensions=$(stack_psql dispatch -c "select extname || ' ' || extversion from pg_extension order by extname") || fail "the stack's database lists no extensions"
  printf 'version: %s\nextensions:\n  %s\n' "$version" "${extensions//$'\n'/$'\n  '}" >"$out/database.txt"
  upload "$out/database.txt"

  explain_pass "$dir" "$pages" "${@:3}"

  jq -r -n --slurpfile forms "$dir/forms.jsonl" --slurpfile plans "$dir/plans.jsonl" '
      def cell($f; $i; $p): ([$plans[] | select(.form == $f and .statement == $i and .plan == $p)] | .[0]) as $r
        | if $r == null then "-" elif $r.error then "error: " + ($r.error | gsub("\\|"; "/")) else "\($r.execution_ms) ms, \($r.shared_hit + $r.shared_read) (\($r.shared_hit) + \($r.shared_read))" end;
      "| Form | Status | Bytes | Statements | Fetches | Statement | Custom plan | Generic plan |",
      "| --- | --- | --- | --- | --- | --- | --- | --- |",
      ($forms[] as $f
        | ($f.statements | to_entries | map(select(.value.sql | test("^\\s*fetch\\s"; "i") | not))) as $st
        | $f.fetches as $fetches
        | "\($f.status)\(if $f.error_code != "" then " " + $f.error_code else "" end)" as $status
        | if ($st | length) == 0 then "| \($f.form) | \($status) | \($f.bytes) | 0 | \($fetches) | - | - | - |"
          else $st[] | "| \($f.form) | \($status) | \($f.bytes) | \($st | length) | \($fetches) | \(.value.sql | gsub("\\s+"; " ") | .[0:100] | gsub("\\|"; "/")) | \(cell($f.form; .key; "custom")) | \(cell($f.form; .key; "generic")) |"
          end)' >"$dir/table.md" || fail "could not write the forms' table (explain/forms.jsonl, explain/plans.jsonl)"
  {
    if [ "$pages" = last ]; then
      printf '# The forms'"'"' statements at their first and last pages, run %s\n\n' "$run"
      how_pages=", and a second request of its last page where its first page is not its last, as a form of its own, <form>-last (offset= the last multiple of the page's limit below the first page's total, or, where the total is null, changed_after= the first page's changed_through)"
    else
      printf '# The forms'"'"' statements before the load, run %s\n\n' "$run"
    fi
    printf 'Dispatch %s (the %s), on a clone of the seeded template; %s.\n\n' "$dispatch_commit" "$side" "$version"
    printf 'How: one request of each form of %s%s, one at a time, with the form'"'"'s identity, encoding and trees header. A form'"'"'s statements are the "execute" lines of database dispatch in the stack Postgres'"'"'s jsonlog (log_min_duration_statement = 0 for this phase alone) from the request'"'"'s start to 2 s after its answer that are reads (after leading whitespace and comments the text starts with select, with and no insert, update or delete in it, declare, or fetch) and name issues or fetch; less each whose text, without its parameters, the same filter read in a request-free window of 10 s before the forms (Dispatch'"'"'s own loops); each text with its parameters kept once (Fetches counts a stream'"'"'s fetches before that). Each but a cursor'"'"'s fetch (the declared cursor'"'"'s query stands for them) is prepared and run under EXPLAIN (ANALYZE, BUFFERS) with the logged parameters, under plan_cache_mode force_custom_plan and force_generic_plan, at the work_mem the read'"'"'s transaction set where the window holds its set_config of work_mem (a plain /api/v2 read'"'"'s), in a transaction rolled back. Shared buffers are the plan'"'"'s hit + read. A refused form sent no listing statement where its count is 0. A loop'"'"'s read that the request-free window missed and that ran in a form'"'"'s window is listed with that form.\n\n' "$mixes" "$how_pages"
    cat -- "$dir/table.md"
    printf '\n%s statement plans did not EXPLAIN.\n' "$explain_errors"
  } >"$out/explain.md"
  cp -- "$dir/forms.jsonl" "$out/explain-forms.jsonl"
  cp -- "$dir/plans.jsonl" "$out/explain-plans.jsonl"
  tar -C "$out" -czf "$out/explain.tgz" explain
  upload "$out/explain.md" "$out/explain-forms.jsonl" "$out/explain-plans.jsonl" "$out/explain.tgz" "$out/explain-dispatch.log"
}

# explain_pass DIR PAGES FORMS...: on the stack's Dispatch as it runs, with the stack Postgres's
# statement log on for the pass alone, the request-free window of Dispatch's own loops, one request
# of each form of the files FORMS (explain_request), with PAGES last a second request of its last
# page, and EXPLAIN (ANALYZE, BUFFERS) of each of their statements but a cursor's fetches, custom
# and generic, into DIR: forms.jsonl, plans.jsonl and each request's and statement's files. The
# plans that did not EXPLAIN are added to explain_errors.
explain_pass() {
  local dir=$1 pages=$2 rate form who path encoding trees before after last item sql args plan i work_mem n=0
  shift 2
  mkdir -p -- "$dir"
  stack_psql postgres -c "alter system set log_destination = 'stderr,jsonlog'" -c 'alter system set log_min_duration_statement = 0' \
    -c 'select pg_reload_conf()' >/dev/null || fail "could not turn on the stack Postgres's statement log"
  for _ in $(seq 1 40); do
    stack_psql postgres -c 'select 1' >/dev/null
    [ -z "$(jsonlog_files)" ] || break
    sleep 0.25
  done
  [ -n "$(jsonlog_files)" ] || fail "the stack's Postgres wrote no jsonlog file in $LOADTEST_ROOT/pg/log"

  # The request-free window: what Dispatch's own loops read with no request, whose texts no form's
  # statements are taken from.
  before=$(jsonlog_sizes)
  sleep 10
  after=$(jsonlog_sizes)
  window_statements "$before" "$after" >"$dir/background.statements.jsonl" ||
    fail "could not read the request-free window's statements from the stack Postgres's jsonlog"
  note "explain: the request-free window of 10 s read $(grep -c . "$dir/background.statements.jsonl" || true) statements of the filter"

  : >"$dir/forms.jsonl"
  while IFS=$'\t' read -r form rate path who encoding trees; do
    explain_request "$form" first "$rate" "$path" "$who" "$encoding" "$trees"
    [ "$pages" = last ] || continue
    last=$(last_page_path "$dir/$form.body" "$path")
    if [ -n "$last" ]; then
      explain_request "$form" last "$rate" "$last" "$who" "$encoding" "$trees"
    else
      note "explain: $form has no last page of its own: its first page is its last, or it answered no page"
    fi
  done < <(jq -r '[.form, (.rate | tostring), .path, .identity, .encoding, (.trees | tostring)] | @tsv' "$@")
  stack_psql postgres -c 'alter system reset log_min_duration_statement' -c 'alter system reset log_destination' \
    -c 'select pg_reload_conf()' >/dev/null || fail "could not turn the stack Postgres's statement log off"

  # Each statement but a cursor's fetches, the declared cursor as its own query, with the work_mem
  # of its form's read where that read set one.
  jq -c '.form as $f | (.work_mem // "") as $w | .statements | to_entries[] | select(.value.sql | test("^\\s*fetch\\s"; "i") | not)
    | {form: $f, i: .key, args: .value.args, work_mem: $w,
       sql: (.value.sql | sub("^\\s*declare\\s+\\S+\\s+no\\s+scroll\\s+cursor\\s+for\\s+"; ""; "i"))}' "$dir/forms.jsonl" >"$dir/todo.jsonl" ||
    fail "could not list the forms' statements (${dir#"$out"/}/forms.jsonl)"
  : >"$dir/plans.jsonl"
  while IFS= read -r item; do
    form=$(jq -r .form <<<"$item") i=$(jq -r .i <<<"$item") args=$(jq -r .args <<<"$item") sql=$(jq -r .sql <<<"$item")
    work_mem=$(jq -r .work_mem <<<"$item")
    for plan in custom generic; do
      note "explain: $form statement $i, the $plan plan"
      {
        printf 'set plan_cache_mode = force_%s_plan;\n' "$plan"
        printf "set statement_timeout = '%s';\n" "$explain_statement_timeout"
        [ -z "$work_mem" ] || printf "set work_mem = '%s';\n" "$work_mem"
        printf 'prepare issue_list_form as %s;\n' "$sql"
        printf 'begin;\n'
        if [ -n "$args" ]; then
          printf 'explain (analyze, buffers, format json) execute issue_list_form(%s);\n' "$args"
        else
          printf 'explain (analyze, buffers, format json) execute issue_list_form;\n'
        fi
        printf 'rollback;\n'
      } >"$dir/$form.$i.$plan.sql"
      if stack_psql dispatch -f "$dir/$form.$i.$plan.sql" >"$dir/$form.$i.$plan.json" 2>"$dir/$form.$i.$plan.err"; then
        jq -c --arg form "$form" --argjson i "$i" --arg plan "$plan" --arg work_mem "$work_mem" --arg file "${dir#"$out"/}/$form.$i.$plan.json" "$plan_terms"' .[0] | {form: $form, statement: $i, plan: $plan,
          work_mem: (if $work_mem == "" then null else $work_mem end),
          execution_ms: ."Execution Time", planning_ms: ."Planning Time",
          shared_hit: .Plan."Shared Hit Blocks", shared_read: .Plan."Shared Read Blocks",
          planning_shared_hit: (.Planning."Shared Hit Blocks" // 0), planning_shared_read: (.Planning."Shared Read Blocks" // 0),
          rows: (.Plan."Actual Rows" * .Plan."Actual Loops"), terms: terms, hashes: hashes, plan_file: $file}' \
          "$dir/$form.$i.$plan.json" >>"$dir/plans.jsonl" || fail "the EXPLAIN of $form's statement $i ($plan) printed no plan"
      else
        n=$((n + 1))
        jq -n -c --arg form "$form" --argjson i "$i" --arg plan "$plan" --arg error "$(sed -n 1p "$dir/$form.$i.$plan.err")" \
          '{form: $form, statement: $i, plan: $plan, error: $error}' >>"$dir/plans.jsonl"
        # The plan that ran past explain_statement_timeout is kept as the planner chose it, planned
        # and not run (<form>.<i>.<plan>.shape.json), so the record names the plan that ran too long.
        sed 's/explain (analyze, buffers, format json)/explain (format json)/' "$dir/$form.$i.$plan.sql" >"$dir/$form.$i.$plan.shape.sql"
        stack_psql dispatch -f "$dir/$form.$i.$plan.shape.sql" >"$dir/$form.$i.$plan.shape.json" 2>>"$dir/$form.$i.$plan.err" ||
          note "explain: $form statement $i, the $plan plan, could not be planned either ($dir/$form.$i.$plan.err)"
      fi
    done
  done <"$dir/todo.jsonl"
  explain_errors=$((explain_errors + n))
}

# capture_fixture: the request lines of the step's dispatch.log that the judge's group test reads
# (loadtest/accesslog_issuelist_test.go, capturedFixture), each host, address and peer made the
# placeholder the committed fixtures carry, to the bucket, from which they are committed under
# loadtest/testdata/accesslog/: at the base, the first 20 lines of the priority page's forms
# (issue-list-base-advances.txt); at the head, of the forms' lines, the first 5 with each of
# first_byte_ms, stream_end, status=499 and query_keys (issue-list-stack.txt).
capture_fixture() {
  local file pages
  if [ "$side" = base ]; then
    file=$out/issue-list-base-advances.txt
    pages=$(jq -r 'select(.priority_page) | .form' "$forms" | paste -sd '|' -)
    [ -n "$pages" ] || fail "loadgen issue-list-forms names no form of the priority page ($forms)"
    grep -m 20 -E "msg=\"dispatch: request\".* user_agent=loadgen-issue-list/($pages)( |$)" "$step/dispatch.log" >"$file.raw" || true
  else
    file=$out/issue-list-stack.txt
    awk 'index($0, "msg=\"dispatch: request\"") && index($0, " user_agent=loadgen-issue-list/") {
        keep = 0
        if (index($0, " first_byte_ms=") && first++ < 5) keep = 1
        if (index($0, " stream_end=") && ended++ < 5) keep = 1
        if (index($0, " status=499 ") && left++ < 5) keep = 1
        if (index($0, " query_keys=") && keys++ < 5) keep = 1
        if (keep) print
      }' "$step/dispatch.log" >"$file.raw"
  fi
  sed -E 's/ host=[^ ]+/ host=<name>.<tailnet>.ts.net/; s/ address=[^ ]+/ address=192.0.2.1/; s/ peer=[^ ]+/ peer=192.0.2.1/' "$file.raw" >"$file"
  rm -f -- "$file.raw"
  [ -s "$file" ] || fail "the step's dispatch.log holds no line for $(basename -- "$file")"
  upload "$file"
}

# load_setup MIX PROFILE: load's, heap-only's, v2-explain's and v2-tenfold's part before the step.
# It builds Dispatch at the side's commit (dispatch_commit: the base commit on the base side, which
# it fetches, with this tree's harness) with stack.sh setup on the image's PostgreSQL 18 (pg, its
# version), its cluster in libc en_US.UTF-8 (LOADTEST_PG_LOCALE), the collation of production's
# database, starts the stack (pg_port, dispatch_port) and seeds it with --corpus issue-lists at the
# issue list's profile PROFILE (LOADTEST_ISSUE_LIST_PROFILE, which stack.sh hands loadgen
# seed-issue-lists), each checked by what it says, reads the locale of the seeded template every
# reset clones (pg_locale, locale.txt), and reads the forms of the route mix MIX, a file of
# loadtest/ (mix_forms), and its rate (requests, the forms' rates summed).
load_setup() {
  local named built
  # The head side reads the base commit's hash alone, which report.md names.
  [ "$side" != base ] || fetch_commit "$base_commit"
  case $side in
    base) dispatch_commit=$base_commit ;;
    head) dispatch_commit=$head_commit ;;
  esac
  lt=$src/packages/envoy/loadtest
  mix=$lt/$1
  if [ ! -x "$lt/stack.sh" ] || [ ! -x "$lt/run-step.sh" ] || [ ! -f "$mix" ]; then
    fail "the tree at $head_commit holds no loadtest/stack.sh, run-step.sh or $1"
  fi

  export LOADTEST_ROOT=$work/root LOADTEST_SRC=$src LOADTEST_DISPATCH_COMMIT=$dispatch_commit LOADTEST_ISSUE_LIST_PROFILE=$2
  export LOADTEST_PG_BINDIR=$pg_bin LOADTEST_GOMAXPROCS=$cpus LOADTEST_PG_LOCALE=en_US.UTF-8
  export LOADTEST_MAX_BUSY_BEFORE=${LOADTEST_MAX_BUSY_BEFORE:-1}
  unset LOADTEST_SERVER_CPUS LOADTEST_GENERATOR_CPUS LOADTEST_DISPATCH_ENV LOADTEST_ENVOY_RTT LOADTEST_DISPATCH_SRC LOADTEST_STATS_SNAPSHOT
  stack_json=$LOADTEST_ROOT/stack.json

  logged setup "$lt/stack.sh" setup || fail "stack.sh setup failed (setup.log)"
  pg=$(jq -r '.postgres_version // ""' "$stack_json")
  [[ $pg == *"(PostgreSQL) 18"* ]] || fail "the stack runs '$pg', not PostgreSQL 18"
  built=$(jq -r '.dispatch_commit // ""' "$LOADTEST_ROOT/bin/envoy-dispatch.json")
  [ "$built" = "$dispatch_commit" ] || fail "stack.sh built Dispatch at '$built', not $dispatch_commit (bin/envoy-dispatch.json)"
  go_server=$(go version "$LOADTEST_ROOT/bin/envoy-dispatch") || fail "go version reads no Go release from bin/envoy-dispatch"
  go_harness=$(go version "$LOADTEST_ROOT/bin/loadgen") || fail "go version reads no Go release from bin/loadgen"
  cp -- "$LOADTEST_ROOT/bin/envoy-dispatch.json" "$out/envoy-dispatch.json"
  upload "$out/setup.log" "$out/envoy-dispatch.json"
  case $mode in load | v2-tenfold) disk_reading ;; esac
  logged start "$lt/stack.sh" start || fail "stack.sh start failed (start.log)"
  pg_port=$(jq -er .ports.postgres "$stack_json") || fail "stack.json records no Postgres port"
  dispatch_port=$(jq -er .ports.dispatch "$stack_json") || fail "stack.json records no Dispatch port"

  logged seed "$lt/stack.sh" seed --corpus issue-lists || fail "stack.sh seed --corpus issue-lists failed (seed.log)"
  grep -q 'seed done in' "$out/seed.log" || fail "stack.sh seed --corpus issue-lists did not say the seed was done (seed.log)"
  grep -q '^seed-issue-lists: the corpus in ' "$LOADTEST_ROOT/logs/seed-issue-lists.log" ||
    fail "loadgen seed-issue-lists did not say it wrote the corpus (root/logs/seed-issue-lists.log)"
  grep -q '^seed-tokens: 7 personal agent tokens in ' "$LOADTEST_ROOT/logs/seed-tokens.log" ||
    fail "loadgen seed-tokens did not say it minted the seven people's tokens (root/logs/seed-tokens.log)"
  cp -- "$LOADTEST_ROOT/seed.meta.json" "$out/seed.meta.json"
  cp -- "$LOADTEST_ROOT/issue-list-corpus.json" "$out/issue-list-corpus.json"
  cp -- "$LOADTEST_ROOT/logs/seed-issue-lists.log" "$out/seed-issue-lists.log"
  upload "$out/seed.log" "$out/seed.meta.json" "$out/issue-list-corpus.json" "$out/seed-issue-lists.log"
  pg_locale=$(stack_psql postgres -c "select 'datlocprovider=' || datlocprovider::text || ' datcollate=' || datcollate || ' datctype=' || datctype from pg_database where datname = 'dispatch_seed'") ||
    fail "the stack's Postgres names no locale of the seeded template dispatch_seed"
  printf '%s\n%s\n' "$pg_locale" "'a' < 'B' in its collation: $(stack_psql dispatch_seed -c "select 'a' < 'B'")" >"$out/locale.txt"
  upload "$out/locale.txt"
  [ "$pg_locale" = "datlocprovider=c datcollate=en_US.UTF-8 datctype=en_US.UTF-8" ] ||
    fail "the seeded template is in $pg_locale, not libc en_US.UTF-8 (locale.txt)"

  # The step's request rate is the mix's rates summed (each form's weight is its rate a second),
  # which its header names as --requests, both to two decimals.
  forms=$out/issue-list-forms.jsonl
  scheduled_forms=$out/issue-list-scheduled-forms.jsonl
  mix_forms "$mix" "$scheduled_forms"
  "$lt/stack.sh" loadgen issue-list-forms -mix "$mix" -issue-list-corpus "$LOADTEST_ROOT/issue-list-corpus.json" -concrete-values >"$forms" ||
    fail "could not enumerate the mix's concrete value paths"
  upload "$forms"
  requests=$(jq -r .rate "$scheduled_forms" | awk '{ s += $1 } END { printf "%.2f", s }')
  named=$(grep -oE -- '--requests [0-9.]+' "$mix" | awk '{ printf "%.2f", $2; exit }')
  [ "$requests" = "$named" ] || fail "the mix's rates sum to $requests a second, and its header names --requests $named"
}

# The boot fills whose record a measured read takes its stored path by (internal/dispatch/api,
# fillRecordRead): until a fill's table reads done, a server reads the issues' chains by the walk.
# fills_v2 are those of the /api/v2 forms (priority= reads issue_resolved, issueResolvedFilled;
# advances= priority_members, priorityMembersFilled), and fills_load those of load's mix too, whose
# priority page of /api/v1 reads the fields and the order priority_members stores as well
# (priorityPageSource).
fills_v2=(priority_members_fill issue_resolved_fill)
fills_load=(priority_members_fill priority_members_fields_fill priority_members_order_fill issue_resolved_fill)

# fills_done TABLE...: the seeded template's record of each fill TABLE names, one line each into
# fills.txt (in the bucket): done, absent (a build whose schema has no such table reads no such
# fill), or the run fails, naming the fill. The seed's Dispatch ran each boot fill while it served
# the seed's database, and every reset after the seed (the EXPLAIN's, the step's, the totals')
# clones the template, so a fill done there reads done on each clone from Dispatch's first read of
# it, and the stored path serves from the first request. Its bound is one read: the seed's Dispatch
# has stopped, so no fill can move on the template, and a longer wait would only put off the
# failure, which names the fill that the seed stopped before it ended.
fills_done() {
  local table present state
  : >"$out/fills.txt"
  for table in "$@"; do
    present=$(stack_psql dispatch_seed -c "select to_regclass('public.$table') is not null") ||
      fail "could not read whether the seeded template holds $table"
    if [ "$present" != t ]; then
      printf '%s: absent from this build'"'"'s schema, which reads no such fill\n' "$table" >>"$out/fills.txt"
      continue
    fi
    state=$(stack_psql dispatch_seed -c "select done from $table") || fail "could not read $table.done in the seeded template"
    [ "$state" = t ] ||
      fail "the seeded template holds the fill $table not done ($table.done is '$state'): the seed's Dispatch stopped before that boot fill ended, so every clone a reset makes would run it again under the measurement, and its reads would walk the chains until it ended"
    printf '%s: done in the seeded template at its first read, a wait of 0 s\n' "$table" >>"$out/fills.txt"
  done
  upload "$out/fills.txt"
  cat -- "$out/fills.txt" >&2
}

# load_step [BEFORE_WINDOW]: load's, heap-only's and v2-tenfold's step, run-step.sh issue-lists
# --probe over the mix at its rate (step, its directory), with BEFORE_WINDOW, where given, as its
# --before-window script, and with the container's cgroup read at its start and at its end,
# checked by what it says; its tables, summary, meta.json, run.log, access log (gzipped) and
# archive (step.tgz, the access log left out) go to the bucket.
load_step() {
  local f
  local -a before=()
  [ -z "${1:-}" ] || before=(--before-window "$1")
  # The step: every form of the mix at its rate, the writes at ten times production's, behind the
  # probe, after its own reset of the database from the template.
  step=$LOADTEST_ROOT/runs/issue-lists
  case $mode in load | v2-tenfold) disk_watch_start ;; esac
  cgroup_reading >"$out/cgroup-start.txt"
  logged step "$lt/run-step.sh" issue-lists --events "$events" --sessions "$sessions" --requests "$requests" \
    --warmup "$warmup" --duration "$duration" --route-mix "$mix" --probe "${before[@]}" --out "$step" ||
    {
      disk_watch_stop
      [ ! -f "$step.not-run.json" ] || upload "$step.not-run.json"
      upload "$out/step.log"
      fail "run-step.sh failed (step.log)"
    }
  disk_watch_stop
  cgroup_reading >"$out/cgroup-end.txt"
  upload "$out/step.log" "$out/cgroup-start.txt" "$out/cgroup-end.txt"
  grep -q '^probe: PASS' "$out/step.log" || fail "the step's probe did not pass (step.log)"
  ! grep -q 'IS SET ASIDE' "$out/step.log" || fail "the step was set aside: its generator did not keep its schedule (step.log)"
  grep -q 'step issue-lists done in' "$out/step.log" || fail "run-step.sh did not say the step was done (step.log)"
  gzip -1 -c "$step/dispatch.log" >"$out/dispatch.log.gz"
  # The access log is in the bucket already, gzipped, so the step's archive leaves it out.
  tar -C "$LOADTEST_ROOT/runs" --exclude=issue-lists/dispatch.log -czf "$out/step.tgz" issue-lists
  for f in TABLES.md summary.json meta.json run.log; do
    [ ! -f "$step/$f" ] || cp -- "$step/$f" "$out/$f"
  done
  upload "$out/TABLES.md" "$out/summary.json" "$out/meta.json" "$out/run.log" "$out/dispatch.log.gz" "$out/step.tgz"
}

# disk_reading: load's and v2-tenfold's data volume before the seed, into disk.txt and
# pg_test_fsync.txt (in the bucket): the stack's data directory, the device and filesystem under
# it, and pg_test_fsync there. render puts these modes' scratch on an emptyDir of the node's local
# SSD array (render_mode's disk), and build-nosandbox may place the pod on a machine without local
# SSD, whose emptyDir is its boot disk, so a data directory on any device but an md array fails
# here rather than measure a disk slower than production's SSD persistent disk.
disk_reading() {
  local pgdata=$LOADTEST_ROOT/pg/data dev
  dev=$(findmnt -no SOURCE --target "$pgdata" 2>/dev/null || true)
  {
    printf 'data directory: %s\n' "$pgdata"
    findmnt -no SOURCE,FSTYPE,OPTIONS --target "$pgdata" || true
    df -h "$pgdata" || true
  } >"$out/disk.txt" 2>&1
  "$pg_bin/pg_test_fsync" -s 5 -f "$pgdata/../pg_test_fsync.out" >"$out/pg_test_fsync.txt" 2>&1 ||
    note "pg_test_fsync failed (pg_test_fsync.txt)"
  rm -f -- "$pgdata/../pg_test_fsync.out"
  upload "$out/disk.txt" "$out/pg_test_fsync.txt"
  [[ $dev == /dev/md* ]] ||
    fail "the stack's data directory is on '$dev', not the node's local SSD array (/dev/md*): the pod ran on a machine without local SSD (disk.txt)"
}

# disk_watch_start, disk_watch_stop: through load's and v2-tenfold's step, pg_stat_io's WAL rows
# every 15 s (stack.sh turns track_wal_io_timing on) into wal-io.tsv, and each second every backend
# that holds or waits for PostgreSQL's NOTIFY commit lock, with its wait event, into
# notify-lock.tsv. Every event write notifies, and that lock is held through each such commit's WAL
# flush, so a slow flush stalls every writer behind it (disk_report counts it).
notify_sampler="" wal_sampler=""
disk_watch_start() {
  local notify_sql wal_sql
  notify_sql="select to_char(now() at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.MS\"Z\"'), l.pid, l.granted,
  coalesce(a.state, ''), coalesce(a.wait_event_type, ''), coalesce(a.wait_event, ''),
  coalesce(extract(epoch from now() - a.xact_start)::numeric(10, 3)::text, ''),
  left(regexp_replace(coalesce(a.query, ''), '\s+', ' ', 'g'), 60)
  from pg_locks l left join pg_stat_activity a using (pid)
  where l.locktype = 'object' and l.classid = 'pg_database'::regclass and l.objid = 0"
  wal_sql="select to_char(now() at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.MS\"Z\"'), backend_type, context,
  coalesce(writes, 0), coalesce(write_time, 0), coalesce(fsyncs, 0), coalesce(fsync_time, 0)
  from pg_stat_io where object = 'wal'"
  printf 'at\tpid\tgranted\tstate\twait_event_type\twait_event\txact_s\tquery\n' >"$out/notify-lock.tsv"
  printf 'at\tbackend_type\tcontext\twrites\twrite_ms\tfsyncs\tfsync_ms\n' >"$out/wal-io.tsv"
  (while :; do stack_psql postgres -F $'\t' -c "$notify_sql" >>"$out/notify-lock.tsv" 2>/dev/null || true; sleep 1; done) &
  notify_sampler=$!
  (while :; do stack_psql postgres -F $'\t' -c "$wal_sql" >>"$out/wal-io.tsv" 2>/dev/null || true; sleep 15; done) &
  wal_sampler=$!
}
disk_watch_stop() {
  [ -n "$notify_sampler" ] || return 0
  kill "$notify_sampler" "$wal_sampler" 2>/dev/null || true
  wait "$notify_sampler" "$wal_sampler" 2>/dev/null || true
  notify_sampler="" wal_sampler=""
  upload "$out/notify-lock.tsv" "$out/wal-io.tsv"
}

# disk_report FROM TO: the report's section of what the commits waited on in the window FROM..TO:
# the seconds with a NOTIFY commit lock holder and with a waiter, each holder's wait event, the WAL
# fsyncs with their time, and the data volume with pg_test_fsync's fdatasync on it.
disk_report() {
  local from=$1 to=$2 window_s
  window_s=$(($(date -d "$to" +%s) - $(date -d "$from" +%s)))
  printf '\n## The WAL and the NOTIFY commit lock in the window\n\n'
  awk -F'\t' -v from="${from:0:19}" -v to="${to:0:19}" -v window_s="$window_s" 'NR > 1 && substr($1, 1, 19) >= from && substr($1, 1, 19) <= to {
      s = substr($1, 1, 19); seen[s] = 1; if ($3 == "f") waited[s] = 1; else if ($6 != "") holder[$5 ":" $6]++; else holder["no wait event"]++ }
    END { n = 0; w = 0; for (s in seen) { n++; if (s in waited) w++ }
      printf "Seconds of the %d s window with a backend holding the lock: %d; with a backend waiting for it: %d (%.1f%%).\n", window_s, n, w, 100 * w / window_s
      for (h in holder) printf "Samples of a holder waiting on %s: %d.\n", h, holder[h] }' "$out/notify-lock.tsv"
  awk -F'\t' -v from="${from:0:19}" -v to="${to:0:19}" 'NR > 1 { t = substr($1, 1, 19); if (t <= from) { first = t } if (t <= to) { last = t }
      f[t] += $6; ms[t] += $7 }
    END { if (first == "" || last == "" || f[last] == f[first]) { print "No WAL fsync was counted in the window."; exit }
      printf "WAL fsyncs from %s to %s: %d, %.1f ms in all, %.3f ms each.\n", first, last, f[last] - f[first], ms[last] - ms[first], (ms[last] - ms[first]) / (f[last] - f[first]) }' "$out/wal-io.tsv"
  printf '\nThe disk: %s; pg_test_fsync, one 8 kB write: %s.\n' "$(sed -n 2p "$out/disk.txt")" \
    "$(grep -m1 '^ *fdatasync ' "$out/pg_test_fsync.txt" | tr -s ' ')"
}

# report_head CHECK WINDOW_NOTE: the first two lines of a run's report: its title, the check CHECK,
# the run and its side, and the harness, the commits, the build, the runtime (the Go release that
# built Dispatch's server and the one that built the harness's loadgen, as go version reads each
# binary, and the kernel, gVisor's or the node's, as uname -sr names it), the PostgreSQL version and
# its template's locale and the load, whose window WINDOW_NOTE follows (its bounds, or nothing).
report_head() {
  printf '# %s run %s, the %s\n\n' "$1" "$run" "$side"
  printf 'Harness %s; base %s, head %s; Dispatch built at %s (the %s); the runtime: Dispatch'"'"'s server built with %s and the harness'"'"'s loadgen with %s, on the kernel %s; %s, its seeded template %s; %s sessions, %s writes/s and %s requests/s, %s warm-up and %s window%s.\n\n' \
    "$head_commit" "$base_commit" "$head_commit" "$dispatch_commit" "$side" "${go_server##* }" "${go_harness##* }" "$(uname -sr)" \
    "$pg" "$pg_locale" "$sessions" "$events" "$requests" "$warmup" "$duration" "$2"
}

run_load() {
  local from to verdict=0
  local -a judge
  load_setup routes-INFRA-7548.txt production
  fills_done "${fills_load[@]}"
  explain_forms "" "$(basename -- "$mix")" "$forms"
  load_step
  capture_fixture

  # The report: each route, filter, form and size class judged on the read limits, the run's shares
  # of the sizes, and the streams' cost beside the stack's Postgres cores.
  from=$(jq -er .window_start "$step/meta.json") || fail "the step's meta.json names no window_start"
  to=$(jq -er .window_end "$step/meta.json") || fail "the step's meta.json names no window_end"
  judge=(-log "$step/dispatch.log" -from "$from" -to "$to" -mix "$mix" -summary "$step/summary.json" -samples "$step/samples.json" -judge)
  [ "$side" != head ] || judge+=(-expect-head)
  logged report "$lt/stack.sh" loadgen accesslog "${judge[@]}" || verdict=$?
  {
    report_head c-limits " ($from to $to)"
    printf 'The running database: %s\n\n' "$(tr '\n' ' ' <"$out/database.txt")"
    printf 'The container at the start of the step: %s\nat its end: %s\n\n' "$(cat "$out/cgroup-start.txt")" "$(cat "$out/cgroup-end.txt")"
    printf 'The boot fills its reads depend on: %s\n\n' "$(paste -sd ';' "$out/fills.txt" | sed 's/;/; /g')"
    printf 'The forms'"'"' statements before the load: explain.md (%s plans did not EXPLAIN).\n\n' "$explain_errors"
    # shellcheck disable=SC2016 # Markdown's code span, not a command substitution
    printf '`loadgen accesslog %s`\n\n' "${judge[*]}"
    cat -- "$out/report.log"
    disk_report "$from" "$to"
  } >"$out/report.md"
  upload "$out/report.md"
  printf '\n========== the report ==========\n' >&2
  cat -- "$out/report.md" >&2

  local why_explain=""
  ((explain_errors == 0)) || why_explain="; $explain_errors statement plans did not EXPLAIN (explain.md)"
  if grep -qE '^PASS: every one of [0-9]+ rows of the issue list meets the read limits' "$out/report.log" && ((verdict == 0)); then
    ((explain_errors == 0)) || finish 4 "every row met the read limits$why_explain"
    finish 0
  fi
  if grep -q 'rows of the issue list fail the read limits' "$out/report.log"; then
    finish 3 "$(grep -oE '[0-9]+ of [0-9]+ rows of the issue list fail the read limits' "$out/report.log" | sed -n 1p) (report.md)$why_explain"
  fi
  if grep -q "size classes are outside production's" "$out/report.log"; then
    fail "the run's shares of GET /api/v1/issues's size classes are outside production's, so no latency was judged: set the forms' weights and run again (report.md)$why_explain"
  fi
  fail "loadgen accesslog -judge gave no verdict (report.log)$why_explain"
}

# ---- v2-explain --------------------------------------------------------------------------------

# v2_gate_mix is the route mix of the query-plan gate's priority forms (priority=none, every
# priority level, the four levels without none, priority=3 and advances=none, as four readers),
# which v2-explain reads after the v2 mix: each of its forms is read in explain_forms' pass with
# the boot fills of priority_members and issue_resolved done (once, beside the v2 mix's forms,
# where that mix names it too), and in v2_gate_not_done's with them not done. v2_gate_bound_ms is
# the gate's bound: the server time (the request line's elapsed_ms) of a read at rest, judged as the
# median of v2_gate_judged reads after one warm-up read (v2_gate_reads); v2_gate_refer_ms is the
# median at rest over which the report names a read apart: under the ten-times load a read's p95 ran
# 1.22 to 1.28 times its median at rest, so a read over about 235 ms at rest misses 300 ms there.
# v2_fill_hold is the application_name of the session that holds the fills' progress rows for
# update through the pass with the fills not done, and v2_fill_hold_pid its psql's pid.
v2_gate_mix=routes-INFRA-7548-v2-priority-gate.txt
v2_gate_bound_ms=300
v2_gate_judged=3
v2_gate_refer_ms=235
v2_fill_hold=issue-list-fill-hold
v2_fill_hold_pid=""

# v2_explain_how: how explain-v2.md and explain-v2.json read what they give, which both print.
v2_explain_how="How: one request of each form of routes-INFRA-7548-v2-tenfold.txt and of routes-INFRA-7548-v2-priority-gate.txt (a form both name once) at its first page, and one of its last page as a form of its own, <form>-last, where its first page is not its last (offset= the last multiple of the page's limit below the first page's total, or, where the total is null, changed_after= the first page's changed_through), one at a time, on a clone of the seeded template; then the forms of routes-INFRA-7548-v2-priority-gate.txt so again with the boot fills of priority_members and issue_resolved not done (The query-plan gate's priority forms, below); each statement of a request (explain.md says which are its own) but a cursor's fetches prepared and run under EXPLAIN (ANALYZE, BUFFERS) with its logged parameters, under plan_cache_mode force_custom_plan and force_generic_plan, at the work_mem the read's transaction set where the request's window holds its set_config of work_mem (a plain /api/v2 read's: the record's work_mem), in a transaction rolled back. The server time is elapsed_ms, db_ms and db_calls of the request's line of Dispatch's log (explain-dispatch.log, and explain-not-done-dispatch.log for the pass with the fills not done, by its User-Agent loadgen-issue-list/<form>). After each pass's requests, with the statement log off, each page of a gate form is read again on the same server as the same reader: one warm-up read, which is reported and not judged, then $v2_gate_judged reads, one at a time, each with the User-Agent loadgen-issue-list/<form>~<n> (0 the warm-up); the gate judges the median of their server times. Shared hit and read are the top node's buffers, which count every node below it, and the rows the top node's actual rows times its loops. A statement's terms are each CTE, InitPlan and SubPlan that hangs off its main plan's tree, and the main plan: a term's time is its node's actual total time times its actual loops, and its share that time as a percentage of the statement's execution time. A node's time holds every node's below it, and PostgreSQL runs a CTE's plan where its CTE Scan first reads it, so a CTE's time is also inside the time of the term that scans it, the main plan or another CTE: each share is of the whole execution, and the shares do not add up to 100."

# v2_walk_reader_check: the walk reader the Tenfold seed wrote (issue-list-corpus.json's
# largest_project_reader, issuelistseed.LargestProjectReader) is the person v2_gate_mix's
# v2-walk-priority-none reads as, and in the seeded template a restricted member on the access
# list of the corpus's largest project alone (walk-reader.txt); else the run fails, naming what it
# found.
v2_walk_reader_check() {
  local reader largest named found
  reader=$(jq -r '.largest_project_reader // ""' "$out/issue-list-corpus.json")
  largest=$(jq -r '.largest_project // ""' "$out/issue-list-corpus.json")
  named=$(jq -r 'select(.form == "v2-walk-priority-none") | .identity' "$gate_forms")
  if [ -z "$reader" ] || [ "$named" != "person:$reader" ]; then
    fail "the corpus names the walk reader '$reader', and $v2_gate_mix's v2-walk-priority-none reads as '$named'"
  fi
  found=$(stack_psql dispatch_seed -v reader="$reader" <<'SQL'
select coalesce((select member_kind from people where email = :'reader'), 'no person') || ' on '
  || coalesce((select string_agg(project_key, ',' order by project_key) from project_access
    where principal_kind = 'person' and principal = :'reader'), 'no project')
SQL
  ) || fail "could not read the walk reader $reader in the seeded template"
  [ "$found" = "restricted on $largest" ] ||
    fail "the walk reader $reader is $found in the seeded template, not a restricted member on $largest alone"
  printf 'The walk reader %s is a restricted member on the access list of %s alone in the seeded template.\n' "$reader" "$largest" >"$out/walk-reader.txt"
}

# v2_fill_states FILE WHEN: the cursor and done of each fill of fills_v2 that the stack's database
# dispatch holds, a JSON line each ({when, table, cursor, done}) appended to FILE.
v2_fill_states() {
  local table present reading
  for table in "${fills_v2[@]}"; do
    present=$(stack_psql dispatch -c "select to_regclass('public.$table') is not null") || fail "could not read whether the stack's database holds $table"
    [ "$present" = t ] || continue
    reading=$(stack_psql dispatch -c "select json_build_object('cursor', cursor, 'done', done) from $table") ||
      fail "could not read $table in the stack's database"
    jq -c --arg when "$2" --arg table "$table" '{when: $when, table: $table} + .' <<<"$reading" >>"$1" ||
      fail "could not write the reading of $table ($reading)"
  done
}

# v2_gate_not_done: the pass of the gate's priority forms ($gate_forms, explain_pass: each at its
# first and last pages, and their statements' EXPLAIN) with the boot fills of priority_members and
# issue_resolved not done, into $out/explain-not-done/. A server keeps a fill's record read done for
# the life of its process, and its boot runs each fill until the record reads done
# (internal/dispatch/api's fillRecordRead and runUnleasedFill), so the pass needs a Dispatch booted
# on records that read not done and a fill that cannot finish under it. It stops Dispatch, sets done
# false on each fill's progress row (completed_at null, the cursor where the seed's fill left it),
# and a session of its own (application_name v2_fill_hold) takes each row for update in one
# transaction, which it holds through the pass: each batch of a fill locks its row for update after
# the priority_members lock (store's CursorFill.batch), so the fill waits behind the session and
# writes nothing, and every write that fires the projections' triggers waits behind the fill, which
# a pass of reads alone never sends. A select of each row for update nowait, refused, shows the
# session holds it. stack.sh start-dispatch then boots Dispatch on the same database, and each
# fill's cursor and done are read after its boot and after the pass (explain-not-done/fills.jsonl):
# every one done false and each cursor unmoved, or the run fails. The session is then ended
# (pg_terminate_backend), which lets the fill go.
v2_gate_not_done() {
  local dir=$out/explain-not-done table present said held=0 try
  local -a tables=() hold=()
  mkdir -p -- "$dir"
  for table in "${fills_v2[@]}"; do
    present=$(stack_psql dispatch -c "select to_regclass('public.$table') is not null") || fail "could not read whether the stack's database holds $table"
    [ "$present" != t ] || tables+=("$table")
  done
  ((${#tables[@]} > 0)) || fail "the stack's database holds none of ${fills_v2[*]}, so no fill can be held not done"
  logged explain-not-done-stop "$lt/stack.sh" stop dispatch || fail "stack.sh stop dispatch before the pass with the fills not done failed (explain-not-done-stop.log)"
  for table in "${tables[@]}"; do
    stack_psql dispatch -c "update $table set done = false, completed_at = null" >/dev/null || fail "could not set $table not done"
    hold+=(-c "select 1 from $table for update")
  done
  (PGAPPNAME=$v2_fill_hold stack_psql dispatch -c begin "${hold[@]}" -c 'select pg_sleep(86400)' >/dev/null 2>"$dir/hold.err") &
  v2_fill_hold_pid=$!
  for ((try = 1; try <= 40; try++)); do
    held=$(stack_psql postgres -c "select count(*) from pg_stat_activity where application_name = '$v2_fill_hold' and query like 'select pg_sleep%'") ||
      fail "could not read whether the session that holds the fills' progress rows took them"
    [ "$held" != 1 ] || break
    sleep 0.25
  done
  [ "$held" = 1 ] || fail "the session that holds the fills' progress rows for update did not take them (explain-not-done/hold.err)"
  for table in "${tables[@]}"; do
    said=$(stack_psql dispatch -c begin -c "select 1 from $table for update nowait" -c rollback 2>&1) &&
      fail "a select of $table for update nowait took its row, so the session does not hold it"
    [[ $said == *"could not obtain lock"* ]] || fail "a select of $table for update nowait failed with '$said', not on the session's lock"
  done
  logged explain-not-done-start "$lt/stack.sh" start-dispatch "$out/explain-not-done-dispatch.log" ||
    fail "stack.sh start-dispatch for the pass with the fills not done failed (explain-not-done-start.log)"
  : >"$dir/fills.jsonl"
  v2_fill_states "$dir/fills.jsonl" "after Dispatch's boot"
  explain_pass "$dir" last "$gate_forms"
  v2_gate_reads "$dir"
  v2_fill_states "$dir/fills.jsonl" "after the pass"
  stack_psql postgres -c "select pg_terminate_backend(pid) from pg_stat_activity where application_name = '$v2_fill_hold'" >/dev/null ||
    fail "could not end the session that holds the fills' progress rows"
  wait "$v2_fill_hold_pid" || true
  jq -s -e --argjson n "${#tables[@]}" 'length == 2 * $n and (group_by(.table) | all(.[]; length == 2 and all(.[]; .done == false) and .[0].cursor == .[1].cursor))' \
    "$dir/fills.jsonl" >/dev/null ||
    fail "a fill held not done did not read done false with its cursor unmoved after Dispatch's boot and after the pass (explain-not-done/fills.jsonl)"
  tar -C "$out" -czf "$out/explain-not-done.tgz" explain-not-done
  upload "$out/explain-not-done.tgz" "$out/explain-not-done-dispatch.log"
}

# v2_gate_reads DIR: the gate's timed reads of the pass whose records DIR holds (v2_explain_how):
# for each page of a gate form that DIR/forms.jsonl records, its first and its last, on the same
# server and with the statement log off, one warm-up read and then v2_gate_judged reads of the same
# path as the same reader, one at a time, each with the User-Agent loadgen-issue-list/<form>~<n>
# (0 the warm-up), whose lines of Dispatch's log v2_explain_report reads.
v2_gate_reads() {
  local dir=$1 form path who encoding trees n
  while IFS=$'\t' read -r form path who encoding trees; do
    form_headers "$form" "$who" "$encoding" "$trees" "$work/tmp/gate-headers"
    for ((n = 0; n <= v2_gate_judged; n++)); do
      curl -sS --max-time 300 -H @"$work/tmp/gate-headers" -A "loadgen-issue-list/$form~$n" -o /dev/null \
        "http://127.0.0.1:$dispatch_port$path" </dev/null || fail "the gate's read $n of $form failed"
    done
  done < <(jq -r --slurpfile gate "$gate_forms" 'select(.mix_form as $f | any($gate[]; .form == $f))
    | [.form, .path, .identity, .encoding, (.trees | tostring)] | @tsv' "$dir/forms.jsonl")
  note "the gate's timed reads of ${dir#"$out"/} are done"
}

# v2_server_lines LOG FILE: the server time of each request line of a form in Dispatch's log LOG
# (elapsed_ms, db_ms and db_calls, by its User-Agent loadgen-issue-list/<form>) and its status, a
# JSON line each, into FILE.
v2_server_lines() {
  awk 'index($0, "msg=\"dispatch: request\"") && index($0, " user_agent=loadgen-issue-list/") {
      form = elapsed = db = calls = status = ""
      for (i = 1; i <= NF; i++) {
        if (index($i, "user_agent=loadgen-issue-list/") == 1) form = substr($i, 31)
        else if (index($i, "elapsed_ms=") == 1) elapsed = substr($i, 12)
        else if (index($i, "db_ms=") == 1) db = substr($i, 7)
        else if (index($i, "db_calls=") == 1) calls = substr($i, 10)
        else if (index($i, "status=") == 1) status = substr($i, 8)
      }
      print form "\t" elapsed "\t" db "\t" calls "\t" status
    }' "$1" |
    jq -R -c 'split("\t") | {form: .[0], elapsed_ms: (.[1] | tonumber? // null), db_ms: (.[2] | tonumber? // null), db_calls: (.[3] | tonumber? // null),
      status: (.[4] | tonumber? // null)}' \
      >"$2" || fail "could not read the forms' request lines from Dispatch's log ($(basename -- "$1"))"
}

# v2_explain_report: explain-v2.json and explain-v2.md from the two passes' records
# (explain/ and explain-not-done/: forms.jsonl and plans.jsonl), the fills' readings, the corpus the
# seed wrote and each request's line of Dispatch's logs (v2_explain_how): for each form and page of
# each pass its path, status, bytes and server time; for each of its statements but a cursor's
# fetches, custom and generic, the execution and planning time, the shared hit and read buffers, the
# rows, each top-level term's time and share and each hash node's buckets, batches and memory
# (plan_terms), and the file of its whole plan in explain.tgz or explain-not-done.tgz (plan_file);
# and the gate's priority forms' reads, each as its reader and with the fills done and not done,
# beside v2_gate_bound_ms: the server time of its pass's read, and its timed reads (v2_gate_reads),
# the warm-up and the judged ones with their median; with the gate's verdict: a pass where every
# read with the fills done answered 200 on each judged read with the median within the bound, and
# each form's first page was read in both passes. The reads with the fills not done are reported
# and not judged: the walk is the only answer then, and that state lasts only while a boot fill
# runs.
v2_explain_report() {
  v2_server_lines "$out/explain-dispatch.log" "$out/explain/server.jsonl"
  v2_server_lines "$out/explain-not-done-dispatch.log" "$out/explain-not-done/server.jsonl"
  jq -n --slurpfile forms "$out/explain/forms.jsonl" --slurpfile plans "$out/explain/plans.jsonl" --slurpfile server "$out/explain/server.jsonl" \
    --slurpfile nforms "$out/explain-not-done/forms.jsonl" --slurpfile nplans "$out/explain-not-done/plans.jsonl" \
    --slurpfile nserver "$out/explain-not-done/server.jsonl" --slurpfile gate "$gate_forms" \
    --slurpfile donefills "$out/explain-done-fills.jsonl" --slurpfile heldfills "$out/explain-not-done/fills.jsonl" \
    --slurpfile corpus "$out/issue-list-corpus.json" --arg run "$run" --arg side "$side" --arg dispatch "$dispatch_commit" \
    --arg harness "$head_commit" --arg postgres "$(sed -n 's/^version: //p' "$out/database.txt")" --arg locale "$pg_locale" --arg mix "$(basename -- "$mix")" \
    --arg gatemix "$v2_gate_mix" --argjson bound "$v2_gate_bound_ms" --argjson judged "$v2_gate_judged" --argjson refer "$v2_gate_refer_ms" --arg how "$v2_explain_how" '
    def plan($plans; $f; $i; $p): [$plans[] | select(.form == $f and .statement == $i and .plan == $p)] | .[0] | if . == null then null else del(.form, .statement, .plan) end;
    def entries($forms; $plans; $server): [$forms[] as $f | ([$server[] | select(.form == $f.form)] | last) as $s
      | {form: $f.form, mix_form: $f.mix_form, page: $f.page, path: $f.path, identity: $f.identity, status: $f.status, error_code: $f.error_code,
         bytes: $f.bytes, client_total_s: $f.total_s, server: (if $s == null then null else $s | del(.form) end),
         statements: [$f.statements | to_entries[] | select(.value.sql | test("^\\s*fetch\\s"; "i") | not)
           | {statement: .key, sql: .value.sql, args: .value.args, custom: plan($plans; $f.form; .key; "custom"), generic: plan($plans; $f.form; .key; "generic")}]}];
    def timed($server; $form): [$server[] | select(.form | startswith($form + "~")) | {n: (.form | ltrimstr($form + "~") | tonumber)} + del(.form)] | sort_by(.n);
    [$gate[] | .form] as $gateForms
    | entries($forms; $plans; $server) as $done
    | entries($nforms; $nplans; $nserver) as $notDone
    | [($done[] | select(.mix_form | IN($gateForms[])) | {fills: "done", timed: timed($server; .form)} + .),
       ($notDone[] | {fills: "not done", timed: timed($nserver; .form)} + .)]
    | map([.timed[] | select(.n > 0)] as $runs
        | ($runs | map(.elapsed_ms) | if length == $judged and all(type == "number") then sort | .[(length - 1) / 2 | floor] else null end) as $median
        | {form: .mix_form, page, fills, reader: .identity, path, status, error_code, server,
           warmup: ([.timed[] | select(.n == 0)] | .[0]), judged: $runs, median_ms: $median,
           within: ($median != null and all($runs[]; .status == 200) and $median <= $bound),
           referred: ($median != null and $median > $refer)}) as $reads
    | [$gateForms[] as $f | ("done", "not done") as $state
        | select(any($reads[]; .form == $f and .fills == $state and .page == "first") | not) | "\($f) with the fills \($state)"] as $missing
    | {run: $run, side: $side, dispatch_commit: $dispatch, harness_commit: $harness, postgres: $postgres, locale: $locale, mix: $mix,
       corpus: ($corpus[0] | {profile, issues, open, events, largest_project, largest_project_issues: .projects[0].issues, largest_project_reader}),
       how: $how, forms: $done, forms_fills_not_done: $notDone,
       fills: {done: $donefills, not_done: $heldfills},
       priority_gate: {mix: $gatemix, bound_ms: $bound, judged_reads: $judged, refer_ms: $refer, reads: $reads, missing: $missing,
         verdict: (if all($reads[] | select(.fills == "done"); .within) and $missing == [] then "pass" else "fail" end),
         said: ("\([$reads[] | select(.fills == "done" and .within)] | length) of \([$reads[] | select(.fills == "done")] | length) reads of the priority forms with the fills done answered 200 with the median of \($judged) reads after a warm-up within \($bound) ms of server time, \([$reads[] | select(.fills == "done" and .referred)] | length) of them with a median over \($refer) ms"
           + "; with the fills not done, reported and not judged, \([$reads[] | select(.fills == "not done" and .within)] | length) of \([$reads[] | select(.fills == "not done")] | length) did"
           + (if $missing == [] then "" else "; no first page read of \($missing | join(", "))" end))}}' \
    >"$out/explain-v2.json" || fail "could not write explain-v2.json (explain/ and explain-not-done/: forms.jsonl, plans.jsonl, server.jsonl, fills)"
  {
    printf '# R7: the /api/v2 issue list at ten times the data, run %s, the %s\n\n' "$run" "$side"
    jq -r '"Dispatch \(.dispatch_commit) (the \(.side)), harness \(.harness_commit); \(.postgres), its seeded template \(.locale). The corpus \(.corpus.profile): \(.corpus.issues) issues (\(.corpus.open) open) and \(.corpus.events) events, the largest project \(.corpus.largest_project) of \(.corpus.largest_project_issues), its walk reader \(.corpus.largest_project_reader). The mixes \(.mix) and \(.priority_gate.mix).\n\n\(.how)\n"' "$out/explain-v2.json"
    printf '## The query-plan gate'"'"'s priority forms\n\n'
    jq -r '"The query-plan gate'"'"'s bound: \(.priority_gate.bound_ms) ms of server time (the request line'"'"'s elapsed_ms) at rest, judged as the median of the server times of a page'"'"'s \(.priority_gate.judged_reads) judged reads, which follow one warm-up read of it on the same server with the statement log off; a median over \(.priority_gate.refer_ms) ms is named apart, since under the ten-times load a read'"'"'s p95 ran 1.22 to 1.28 times its median at rest. Each form of \(.priority_gate.mix) (priority=none; every priority level: priority=0, 1, 2, 3 and none; the four levels without none: priority=0, 1, 2 and 3; priority=3; and advances=none) at its first page and at its last, as its reader: with the boot fills of priority_members and issue_resolved done, after the pass of every form on a reset of the seeded template (\(.fills.done | map("\(.table) done \(.done) \(.when)") | join("; "))), which the gate judges; and with them not done, on a Dispatch booted on progress rows set done false, which a session of the harness held for update from before that boot until after the pass, so no batch of the fills moved them (\(.fills.not_done | map("\(.table) done \(.done), cursor \(.cursor), \(.when)") | join("; "))), which the gate reports and does not judge. The pass'"'"'s read is the one whose statements its EXPLAIN reads, with the statement log on.\n",
      "| Form | Reader | Page | Fills | Median server ms | Judged reads: server ms (db ms, db calls), status | Warm-up server ms | Pass'"'"'s read: server ms (db ms) | Within \(.priority_gate.bound_ms) ms |",
      "| --- | --- | --- | --- | --- | --- | --- | --- | --- |",
      (.priority_gate.refer_ms as $refer | .priority_gate.reads[] | "| \(.form) | \(.reader) | \(.page) | \(.fills) | \(.median_ms // "-") | \(.judged | map("\(.elapsed_ms // "-") (\(.db_ms // "-"), \(.db_calls // "-")), \(.status // "-")") | join("; ")) | \(.warmup.elapsed_ms // "-") | \(.server.elapsed_ms // "-") (\(.server.db_ms // "-")) | \(if .within then "yes" else "NO" end)\(if .referred then ", median over \($refer) ms" else "" end)\(if .fills == "done" then "" else " (not judged)" end) |"),
      "\n\(if .priority_gate.verdict == "pass" then "PASS" else "FAIL" end): \(.priority_gate.said).\n"' "$out/explain-v2.json"
    printf '## Each form and page\n\n'
    jq -r '"| Form | Page | Fills | Status | Bytes | Server ms | db ms | db calls | Statements | Path |", "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
      ((.forms[] | {fills: "done"} + .), (.forms_fills_not_done[] | {fills: "not done"} + .)
        | "| \(.mix_form) | \(.page) | \(.fills) | \(.status)\(if .error_code != "" then " " + .error_code else "" end) | \(.bytes) | \(.server.elapsed_ms // "-") | \(.server.db_ms // "-") | \(.server.db_calls // "-") | \(.statements | length) | \(.path | if length > 160 then .[0:160] + "…" else . end | gsub("\\|"; "/")) |")' "$out/explain-v2.json"
    printf '\n## Each statement\n\n'
    jq -r 'def terms: [.terms[]? | select(.share != null)] | sort_by(-.share) | map("\(.term) \(.share)%") | join("; ");
      "| Form | Page | Fills | Statement | Plan | Execution ms | Planning ms | Shared hit | Shared read | Rows | Terms: share of the execution time |",
      "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
      ((.forms[] | {fills: "done"} + .), (.forms_fills_not_done[] | {fills: "not done"} + .)) as $f | $f.statements[] as $s | ["custom", "generic"][] as $p | $s[$p] as $r
        | "| \($f.mix_form) | \($f.page) | \($f.fills) | \($s.statement): \($s.sql | gsub("\\s+"; " ") | .[0:80] | gsub("\\|"; "/")) | \($p) | "
          + (if $r == null then "- | - | - | - | - | - |"
             elif $r.error then "error: \($r.error | gsub("\\|"; "/")) | - | - | - | - | - |"
             else "\($r.execution_ms) | \($r.planning_ms) | \($r.shared_hit) | \($r.shared_read) | \($r.rows) | \($r | terms | gsub("\\|"; "/")) |" end)' "$out/explain-v2.json"
    printf '\n## Each hash node\n\n'
    jq -r 'def n: if . == null then "-" else tostring end;
      "Every hash node of each statement'"'"'s plan, largest peak memory first, as EXPLAIN ANALYZE gives it (a hashed SubPlan'"'"'s memory it does not give); the whole plan is the file Plan file names in explain.tgz (fills done) or explain-not-done.tgz (fills not done).\n",
      "| Form | Page | Fills | Statement | Plan | Node | Buckets (planned) | Batches (planned) | Planned partitions | Peak memory kB | Disk kB | Rows | Loops | Plan file |",
      "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
      ([((.forms[] | {fills: "done"} + .), (.forms_fills_not_done[] | {fills: "not done"} + .)) as $f | $f.statements[] as $s | ["custom", "generic"][] as $p
          | $s[$p] | select(. != null and .error == null) as $r | $r.hashes[]?
          | {f: $f, s: $s.statement, p: $p, file: $r.plan_file, h: .}] | sort_by(-(.h.peak_memory_kb // -1))[]
        | "| \(.f.mix_form) | \(.f.page) | \(.f.fills) | \(.s) | \(.p) | \(.h.node)\(if .h.subplan then " (" + .h.subplan + ")" else "" end) | \(.h.buckets | n) (\(.h.original_buckets | n)) | \(.h.batches | n) (\(.h.original_batches | n)) | \(.h.planned_partitions | n) | \(.h.peak_memory_kb | n) | \(.h.disk_kb | n) | \(.h.rows | n) | \(.h.loops | n) | \(.file) |")' "$out/explain-v2.json"
    printf '\n%s statement plans did not EXPLAIN.\n' "$explain_errors"
  } >"$out/explain-v2.md" || fail "could not write explain-v2.md (explain-v2.json)"
}

# run_v2_explain: v2-explain (the header): load's setup with the v2 mix over the corpus at ten
# times the data, the forms of v2_gate_mix and its walk reader (v2_walk_reader_check), the EXPLAIN
# of every form of both mixes at its first and last pages with the boot fills done, each form the
# two mixes name read once (the gate's form files less the v2 mix's names), the gate's pass with
# them not done (v2_gate_not_done), and explain-v2.md and explain-v2.json, uploaded beside
# explain_forms' plans (explain.tgz, explain-plans.jsonl). It fails (4) where a statement did not
# EXPLAIN, and else (3) where the gate fails: a read of its forms with the fills done over
# v2_gate_bound_ms of server time or answered other than 200, or a form's first page not read in a
# pass.
run_v2_explain() {
  load_setup routes-INFRA-7548-v2-tenfold.txt tenfold
  fills_done "${fills_v2[@]}"
  gate_forms=$out/issue-list-gate-forms.jsonl
  mix_forms "$lt/$v2_gate_mix" "$gate_forms"
  v2_walk_reader_check
  jq -c --slurpfile v2 "$forms" 'select(.form as $f | any($v2[]; .form == $f) | not)' "$gate_forms" >"$out/issue-list-gate-only-forms.jsonl" ||
    fail "could not leave the v2 mix's forms out of the gate's ($gate_forms)"
  explain_forms last "$(basename -- "$mix") and $v2_gate_mix" "$forms" "$out/issue-list-gate-only-forms.jsonl"
  v2_gate_reads "$out/explain"
  upload "$out/explain-dispatch.log"
  : >"$out/explain-done-fills.jsonl"
  v2_fill_states "$out/explain-done-fills.jsonl" "after the pass"
  v2_gate_not_done
  v2_explain_report
  upload "$out/explain-v2.md" "$out/explain-v2.json" "$out/walk-reader.txt" "$out/explain-done-fills.jsonl"
  printf '\n========== explain-v2.md ==========\n' >&2
  cat -- "$out/explain-v2.md" >&2
  ((explain_errors == 0)) || finish 4 "$explain_errors statement plans did not EXPLAIN (explain-v2.md)"
  [ "$(jq -r .priority_gate.verdict "$out/explain-v2.json")" = pass ] || finish 3 "the query-plan gate: $(jq -r .priority_gate.said "$out/explain-v2.json") (explain-v2.md)"
  finish 0
}

# ---- v2-tenfold --------------------------------------------------------------------------------

# v2_total_pages is how many pages of a form paged by offset the totals read at most (the check's
# 20), and v2_chain_pages how many pages of a changed_after form's chain they follow before they
# give up on it: a chain of pages of 250 over Tenfold's 163,710 issues and the stack's own seed is
# well under 1,000 pages.
v2_total_pages=20
v2_chain_pages=2000

# v2_totals_how: how the totals read what they give, which report.md and v2-tenfold.json print.
v2_totals_how="How: after the window, stack.sh start-dispatch starts Dispatch again, which the step stopped, on the step's database as the window's writes left it, with no write running, so no total moves while it is read; NATS and the listener keep running, with the sessions the window's load registered. The listener's roster is read (GET /v1/sessions?include=unresponsive): the sessions it lists live or unresponsive, and the roles they hold, as Dispatch judges a route by them. psql runs loadtest/routes-INFRA-7548-v2-tenfold.counts.sql, with its variables from the corpus as the load client renders its placeholders and from that roster, which counts by SQL the issues each form's filters keep that the form's own reader may read: a person's token, every project but the seed's private one, whose chains a count of priority=, advances= and own=true cuts at the first issue the reader may not read; person-0, who reads the pinned forms, and person-7, every project; and person-10, its one small project, and person-11, the walk reader, the largest project, their chains cut alike. Its checks fail the run on a private project other than the seed's, a token person who is not a full member or stands on a private project's list, person-0 or person-7 not seeing every project, person-10 not a restricted member who reads one project, and person-11 not a restricted member who reads the largest project alone. Each form is read one request at a time as the load client sends it (its identity, encoding and User-Agent), as its own reader, the route_status forms first, after which the roster is read again and must not have moved: a form paged by offset at up to $v2_total_pages pages spread evenly over the pages of its count, the first and the last among them, and a changed_after form along its whole chain of changed_through from the corpus's cursor to changed_complete; then each form's first page past its end, by offset at the first multiple of the limit at or past its count, and of a changed_after form from its chain's last changed_through. A page is equal when it answered 200 with its form's count as its total (null for changed_after), and a form passes when it read the first page past its end and every page it read is equal."

# v2_count_vars: into count_vars, psql's -v NAME=VALUE for each variable of the counts file: from
# the corpus the seed wrote (issue-list-corpus.json), each as the load client's placeholder renders
# it (issuelist.go, issueListValues) before its URL escape, a moment in RFC 3339 to the second, as
# Go's time.RFC3339 writes it, the private project's key (private_project, which loadgen
# seed-issue-lists writes at Tenfold) and the 100 keys as one text[] literal; and from the
# listener's roster before the pages (totals/roster-before.json), the sessions a route reaches and
# the roles a route reaches the holder of, each as one text[] literal. A corpus that names no
# private project gives none of its variable.
v2_count_vars() {
  local pair
  count_vars=()
  while IFS= read -r pair; do
    count_vars+=(-v "$pair")
  done < <(
    jq -r 'def second: sub("\\.[0-9]+"; "");
      "big_project=\(.largest_project)", "parent_20=\(.parent_of_20)", "leaf=\(.leaf)",
      "largest_subtree=\(.largest_subtree)", "largest_priority=\(.priorities[0].id)",
      "updated_from=\(.updated_window.from | second)", "updated_to=\(.updated_window.to | second)",
      "closed_from=\(.closed_window.from | second)", "closed_to=\(.closed_window.to | second)",
      "pinned_by=\(.pinned_by)", (.private_project // empty | "private_project=\(.)"),
      "keys={\(.keys | join(","))}"' "$LOADTEST_ROOT/issue-list-corpus.json"
    jq -r '"reached_sessions={\(.reached | map(@json) | join(","))}", "held_roles={\(.held | map(@json) | join(","))}"' "$out/totals/roster-before.json"
  )
  ((${#count_vars[@]} == 28)) || fail "the corpus and the roster gave ${#count_vars[@]} of the counts' 28 psql arguments (issue-list-corpus.json, totals/roster-before.json)"
}

# v2_listener_roster WHEN: the listener's roster as Dispatch judges a route by it (api's
# buildRouteRoster and routeRoster.reach), from the sessions the stack's listener lists, live and
# unresponsive (totals/listener-WHEN.json): into totals/roster-WHEN.json, reached, the ids of the
# sessions listed live or unresponsive, which a route to the session reaches, and held, each role
# whose holder, of the sessions that list it the one seen last and then the least id, is live or
# unresponsive, which a route to the role reaches. start-dispatch leaves the listener running with
# the sessions the window's load registered, which lapse once their heartbeats have stopped, so the
# roster is read before the route_status forms and after them. Before the pages, a listener that
# does not answer yet is asked again every 2 s for up to a minute.
v2_listener_roster() {
  local file=$out/totals/listener-$1.json try=1
  until printf 'Authorization: Bearer %s' "$(jq -r .listener_token "$stack_json")" |
    curl -fsS --max-time 10 -H @- "http://127.0.0.1:$listener_port/v1/sessions?include=unresponsive" >"$file" 2>>"$out/totals/curl.err"; do
    if [ "$1" != before ] || ((try >= 30)); then
      fail "the stack's listener did not answer its sessions $1 the route_status forms (totals/curl.err)"
    fi
    try=$((try + 1))
    sleep 2
  done
  jq -c 'if type != "array" then error("no list of sessions") else . end
    | {reached: ([.[] | select(.state == "live" or .state == "unresponsive") | .session_id] | unique),
       held: ([.[] | .session_id as $id | (.last_seen // 0) as $seen | .state as $state
           | .roles[]? | {role: ., id: $id, seen: $seen, state: $state}]
         | group_by(.role) | map(sort_by(-.seen, .id) | .[0] | select(.state == "live" or .state == "unresponsive") | .role))}' \
    "$file" >"$out/totals/roster-$1.json" 2>>"$out/totals/curl.err" ||
    fail "the stack's listener answered no list of sessions $1 the route_status forms (totals/listener-$1.json)"
}

# v2_total_page FORM K POSITION PATH COUNT PAST_END: the totals' request K of the form FORM at PATH
# (its offset or its cursor, POSITION; PAST_END true for the first page past the form's end, else
# false) with the headers form_headers wrote (totals-headers), recorded as one line of
# totals/pages.jsonl beside the form's COUNT (a number, or null for a changed_after form): its
# status, whether its answer held a total (has_total) and that total, its items, changed_through,
# changed_complete and error code, which loadgen issue-list-totals compares (v2_totals). It sets
# page_status, and page_complete and page_through to a changed_after page's (none where the answer
# holds none).
v2_total_page() {
  local form=$1 k=$2 position=$3 path=$4 count=$5 past_end=$6 body=$work/tmp/totals-page.body parsed
  page_status=$(curl -sS --max-time 300 -H @"$work/tmp/totals-headers" -A "loadgen-issue-list/$form" -o "$body" -w '%{http_code}' \
    "http://127.0.0.1:$dispatch_port$path" </dev/null 2>>"$out/totals/curl.err" || true)
  [[ $page_status =~ ^[0-9]{3}$ ]] || page_status=0
  parsed=$(jq -c 'if type == "object" then {total, has_total: has("total"), items: (.items | if type == "array" then length else null end),
      changed_through, changed_complete, error_code: (.error.code // .code // null)} else empty end' "$body" 2>/dev/null) || parsed=""
  [ -n "$parsed" ] || parsed='{}'
  jq -nc --arg form "$form" --argjson k "$k" --arg position "$position" --arg path "$path" --argjson past_end "$past_end" \
    --argjson count "$count" --argjson status "$((10#$page_status))" --argjson b "$parsed" '
    {form: $form, page: $k, position: $position, path: $path, past_end: $past_end, status: $status, count: $count} + $b' >>"$out/totals/pages.jsonl" ||
    fail "could not record the totals' page $k of $form (totals/pages.jsonl)"
  page_complete=$(jq -rn --argjson b "$parsed" '$b.changed_complete | if . == null then "none" else tostring end')
  page_through=$(jq -rn --argjson b "$parsed" '$b.changed_through | if . == null then "none" else tostring end')
}

# v2_total_form FORM PATH WHO ENCODING TREES: the totals' pages of the form FORM, whose first page
# is at PATH, as the load client sends it as its own reader (form_headers: a token line with
# person-0's own token, a line of one person in the identity header as that person), each beside
# the form's count in totals/counts.tsv (v2_total_page): a form paged by offset at up to
# v2_total_pages offsets spread evenly over the pages of its count, the first and the last among
# them, and a changed_after form along its chain of changed_through from the cursor PATH names to
# changed_complete; and then the first page past the form's end, by offset at the first multiple of
# the limit at or past its count, and of a changed_after form from the changed_through of its
# chain's last page, where that page answered 200 with changed_complete true.
v2_total_form() {
  local form=$1 path=$2 who=$3 encoding=$4 trees=$5 count limit offset offsets cursor k=0
  form_headers "$form" "$who" "$encoding" "$trees" "$work/tmp/totals-headers"
  count=$(awk -F '\t' -v f="$form" '$1 == f { print ($2 == "" ? "null" : $2); found = 1 } END { if (!found) print "missing" }' "$out/totals/counts.tsv")
  [ "$count" != missing ] || fail "routes-INFRA-7548-v2-tenfold.counts.sql holds no statement of the form $form (totals/counts.tsv)"
  if [[ $path == *changed_after=* ]]; then
    cursor=$(jq -rn --arg path "$path" '$path | capture("[?&]changed_after=(?<c>[0-9]+)").c')
    [[ $cursor =~ ^[0-9]+$ ]] || fail "the form $form's path $path names no changed_after cursor"
    while :; do
      v2_total_page "$form" "$k" "$cursor" "$(jq -rn --arg path "$path" --arg value "$cursor" "$path_with_def"' with("changed_after"; $value)')" "$count" false
      k=$((k + 1))
      if [ "$page_status" != 200 ] || [ "$page_complete" != false ] || [[ ! $page_through =~ ^[0-9]+$ ]]; then
        break
      fi
      ((k < v2_chain_pages)) || fail "the changed_after form $form's chain did not end within $v2_chain_pages pages (totals/pages.jsonl)"
      cursor=$page_through
    done
    if [ "$page_status" = 200 ] && [ "$page_complete" = true ] && [[ $page_through =~ ^[0-9]+$ ]]; then
      v2_total_page "$form" "$k" "$page_through" "$(jq -rn --arg path "$path" --arg value "$page_through" "$path_with_def"' with("changed_after"; $value)')" "$count" true
    fi
    return 0
  fi
  [[ $count =~ ^[0-9]+$ ]] || fail "routes-INFRA-7548-v2-tenfold.counts.sql answers $count for $form, which pages by offset (totals/counts.tsv)"
  limit=$(jq -rn --arg path "$path" '$path | capture("[?&]limit=(?<l>[0-9]+)").l')
  [[ $limit =~ ^[1-9][0-9]*$ ]] || fail "the form $form's path $path names no limit"
  # The page indexes: each page of the count where it has at most v2_total_pages, else that many
  # spread evenly from the first to the last.
  offsets=$(jq -rn --argjson count "$count" --argjson limit "$limit" --argjson most "$v2_total_pages" '
    ([1, (($count + $limit - 1) / $limit | floor)] | max) as $pages
    | [range(0; [$most, $pages] | min) | if $pages <= $most then . else (. * ($pages - 1) / ($most - 1) | round) end]
    | unique | .[] | . * $limit')
  [ -n "$offsets" ] || fail "no page offsets for the form $form, whose count is $count at limit $limit"
  while IFS= read -r offset; do
    v2_total_page "$form" "$k" "$offset" "$(jq -rn --arg path "$path" --arg value "$offset" "$path_with_def"' with("offset"; $value)')" "$count" false
    k=$((k + 1))
  done <<<"$offsets"
  offset=$(jq -rn --argjson count "$count" --argjson limit "$limit" '(($count + $limit - 1) / $limit | floor) * $limit')
  v2_total_page "$form" "$k" "$offset" "$(jq -rn --arg path "$path" --arg value "$offset" "$path_with_def"' with("offset"; $value)')" "$count" true
}

# v2_totals: the totals after the window (the header, v2_totals_how): stack.sh start-dispatch on the
# step's database as the window's writes left it, the listener's roster (v2_listener_roster), the
# counts by SQL (totals/counts.tsv) with their checks of the readers, and each form of the mix
# (mix_forms' lines) read at its pages (v2_total_form): the route_status forms first, between the
# roster's two reads, which must be the same, then the others. loadgen issue-list-totals then
# compares each page's total with its form's count and writes totals.json, each form's count, the
# pages it read, each with its verdict, how many were equal, the totals and statuses they answered
# and the form's verdict, and totals.md, the same as a table.
v2_totals() {
  local dir=$out/totals counts_file=$lt/routes-INFRA-7548-v2-tenfold.counts.sql checks form path who encoding trees
  local -a count_vars
  mkdir -p -- "$dir"
  : >"$dir/pages.jsonl"
  logged totals-start "$lt/stack.sh" start-dispatch "$out/totals-dispatch.log" ||
    fail "stack.sh start-dispatch before the totals failed (totals-start.log)"
  listener_port=$(jq -er .ports.listener "$stack_json") || fail "stack.json records no listener port"
  v2_listener_roster before
  v2_count_vars
  stack_psql dispatch -F $'\t' "${count_vars[@]}" -f "$counts_file" >"$dir/counts.tsv" ||
    fail "psql did not run routes-INFRA-7548-v2-tenfold.counts.sql (totals/counts.tsv)"
  checks=$(awk -F '\t' '$1 ~ /^check:/ && $2 != "0" { printf "%s %s; ", $1, $2 }' "$dir/counts.tsv")
  [ -z "$checks" ] || fail "the database holds readers the counts do not count for: ${checks}(totals/counts.tsv)"
  # Dispatch keeps one answer of the listener for 5 s (routeRosterTTL), so no page reads one older
  # than the roster read above.
  sleep 6

  while IFS=$'\t' read -r form path who encoding trees; do
    v2_total_form "$form" "$path" "$who" "$encoding" "$trees"
  done < <(jq -r 'select(.path | test("[?&]route_status=")) | [.form, .path, .identity, .encoding, (.trees | tostring)] | @tsv' "$forms")
  v2_listener_roster after
  cmp -s -- "$dir/roster-before.json" "$dir/roster-after.json" ||
    fail "the listener's roster moved while the route_status forms were read (totals/roster-before.json, totals/roster-after.json), so their counts by SQL are of another roster than the server's"
  while IFS=$'\t' read -r form path who encoding trees; do
    v2_total_form "$form" "$path" "$who" "$encoding" "$trees"
  done < <(jq -r 'select(.path | test("[?&]route_status=") | not) | [.form, .path, .identity, .encoding, (.trees | tostring)] | @tsv' "$forms")

  "$lt/stack.sh" loadgen issue-list-totals -forms "$forms" -pages "$dir/pages.jsonl" -json "$out/totals.json" >"$out/totals.md" ||
    fail "loadgen issue-list-totals could not compare the pages' totals with their counts (totals/pages.jsonl)"
}

# v2_judge_rows_def: the jq definition judge_rows, the rows of loadgen accesslog's issue list
# report (writeIssueListRows' tables in report.log) as objects, each cell read by its table's
# header (the line that starts "| row |"), since the forms' table holds the pager's columns that the
# routes' does not: each row's table, its name, its offered and completed counts, the p50, p95 and
# p99 of its judged server time and of its db_ms, its 5xx, 4xx and 499 counts and its verdict, over
# the whole window; where its table gives the pager (-summary), pager, its pages, last pages and
# faults; and, where the row's line goes on over the window's last 5 minutes (-v2-forms' last
# span), last_5_minutes, its completed count, judged server time, db_ms, 5xx and 4xx counts and
# verdict there.
# shellcheck disable=SC2016 # jq's definition, whose $-words are its own
v2_judge_rows_def='def judge_rows:
  def ms($cell): if $cell == null or $cell == "-" then null else ($cell | split(" / ") | map(tonumber) | {p50: .[0], p95: .[1], p99: .[2]}) end;
  def count($cell): $cell | tonumber? // null;
  def cells: ltrimstr("| ") | rtrimstr(" |") | split(" | ");
  reduce (split("\n")[]) as $line ({table: null, head: [], rows: []};
    if ($line | startswith("## ")) then .table = ($line | ltrimstr("## "))
    elif ($line | startswith("| row | ")) then .head = ($line | cells)
    elif ($line | startswith("| `")) then
      ([.head, ($line | cells)] | transpose | map({key: .[0], value: .[1]}) | from_entries) as $c
      | .rows += [{table: .table, row: ($c.row | ltrimstr("`") | rtrimstr("`")), offered: count($c.offered), completed: count($c.completed),
          server_ms: ms($c["judged ms p50 / p95 / p99"]), db_ms: ms($c["db_ms p50 / p95 / p99"]), faults_5xx: count($c["5xx"]),
          refused_4xx: count($c["4xx"]), client_left_499: count($c["499"]), verdict: $c.verdict}
        + if $c | has("pages") then {pager: {pages: count($c.pages), last_pages: count($c["last pages"]), faults: count($c["pager faults"])}} else {} end
        + if $c | has("last 5 minutes: completed") then {last_5_minutes: {completed: count($c["last 5 minutes: completed"]),
            server_ms: ms($c["last 5 minutes: judged ms p50 / p95 / p99"]), db_ms: ms($c["last 5 minutes: db_ms p50 / p95 / p99"]),
            faults_5xx: count($c["last 5 minutes: 5xx"]), refused_4xx: count($c["last 5 minutes: 4xx"]), verdict: $c["last 5 minutes: verdict"]}} else {} end]
    else . end)
  | .rows;'

# sleep_until_time TIME: waits until TIME (RFC 3339, as meta.json writes it); a time already past
# waits not at all.
sleep_until_time() {
  sleep "$(awk -v t="$(date -d "$1" +%s.%N)" -v n="$(date +%s.%N)" 'BEGIN { printf "%.3f", (t > n ? t - n : 0) }')"
}

# v2_visibility_every_s and v2_visibility_tries: how often, and how many times at most, a reading
# of the all-visible share asks again for its analyze of issues while an autovacuum holds the table
# (analyze (skip_locked) passes over it then, with a warning), so that a reading never cancels an
# autovacuum, as an analyze that waited for the table's lock would once deadlock_timeout had passed.
v2_visibility_every_s=2
v2_visibility_tries=30

# v2_visibility_reading FILE READING: one reading of the all-visible share of the heap pages of
# issues on the step's database, a JSON line appended to FILE, which loadgen accesslog -visibility
# reads: the reading's name READING, the time (at), and pg_class's relpages and relallvisible of
# issues, which an analyze writes, with its autovacuum_count of pg_stat_user_tables, read just
# after an analyze (skip_locked) of issues, asked again every v2_visibility_every_s while an
# autovacuum holds the table, and the tries that analyze took (tries): a window-start reading of
# more than one try waited for an autovacuum, which loadgen accesslog -judge refuses. It returns
# non-zero, saying why, where an autovacuum held it at every try or a psql failed.
v2_visibility_reading() {
  local file=$1 reading=$2 said try
  for ((try = 1; ; try++)); do
    said=$(stack_psql dispatch -c 'analyze (skip_locked) issues' 2>&1) || {
      printf 'issue-list-run: the %s reading: the analyze of issues failed: %s\n' "$reading" "$said" >&2
      return 1
    }
    [[ $said == *"skipping analyze"* ]] || break
    if ((try >= v2_visibility_tries)); then
      printf 'issue-list-run: the %s reading: an autovacuum held issues at each of %s tries, %s s apart, of its analyze\n' "$reading" "$try" "$v2_visibility_every_s" >&2
      return 1
    fi
    sleep "$v2_visibility_every_s"
  done
  stack_psql dispatch -c "select json_build_object('reading', '$reading', 'at', clock_timestamp(), 'relpages', c.relpages,
      'relallvisible', c.relallvisible, 'autovacuum_count', s.autovacuum_count, 'tries', $try)
    from pg_class c join pg_stat_user_tables s on s.relid = c.oid where c.oid = 'public.issues'::regclass" >>"$file"
}

# v2_visibility_reader: in the background beside the step (run_v2_tenfold), the all-visible share
# of issues at the window's start and at its end (v2_visibility_reading), into
# visibility/window.jsonl. loadgen run writes window_start and window_end into the step's
# meta.json as its warm-up starts, and common.sh's wait_for_window, the harness's wait for a moment
# of a window (README.md, "Acting at a moment of the window"), prints window_start as soon as it
# reads it there; the readings are taken at window_start, the judge's -from, and at window_end, its
# -to, during the step's grace. This script runs the step in the foreground, so wait_for_window
# watches this script's own process ($$); the step's directory holds no earlier run's meta.json,
# since run-step.sh refuses one that holds a step. It returns non-zero when the step opened no
# window or a reading failed, its reasons in its log (visibility/reader.log), and run_v2_tenfold
# then fails.
v2_visibility_reader() {
  # load_step sets step only once this reader runs beside it, so the reader names its directory.
  local file=$out/visibility/window.jsonl dir=$LOADTEST_ROOT/runs/issue-lists start end
  # shellcheck source=packages/envoy/loadtest/common.sh
  source "$lt/common.sh"
  start=$(wait_for_window "$dir" "$$")
  end=$(jq -er .window_end "$dir/meta.json")
  sleep_until_time "$start"
  v2_visibility_reading "$file" "window start"
  sleep_until_time "$end"
  v2_visibility_reading "$file" "window end"
}

# v2_start_pages_of_five: c-v2-tenfold's start state updates one row of each heap page of issues
# whose number, modulo 5, is below this: three pages in five, spread evenly over the heap. Each page
# an update touches loses its bit in the visibility map, so about 60% of the pages are then not
# all-visible, above the 50% that the judge's visibility recovery holds the reading after the
# updates to (recoveryStartNotVisiblePercent in accesslog_issuelist.go), with one dead row a page:
# about 17,800 at the Tenfold corpus's 29,654 pages, below autovacuum's default trigger of 50 plus
# a fifth of the rows (32,992 of the database's 164,710, the corpus's 163,710 and the stack's own
# seed's 1,000), so a build without the settings of issues does not vacuum it for them.
v2_start_pages_of_five=3
# v2_start_skipped: the name of the reading v2_start_state takes in place of the start state's
# updates under ISSUE_LIST_V2_START_STATE=skip, the base side's alone, which loadgen accesslog
# -visibility reads as a start state skipped (visibilitySkipped in accesslog_issuelist.go), judges
# no recovery of, and refuses under -expect-head.
v2_start_skipped="start state skipped"

# v2_start_stats: issues' autovacuum and vacuum counts and dead rows in pg_stat_user_tables, its
# reltuples in pg_class, and autovacuum's trigger without the table's own settings (the server's
# autovacuum_vacuum_threshold plus its autovacuum_vacuum_scale_factor times reltuples), as one JSON
# object.
v2_start_stats="select json_build_object('autovacuum_count', s.autovacuum_count, 'vacuum_count', s.vacuum_count,
    'n_dead_tup', s.n_dead_tup, 'reltuples', c.reltuples,
    'trigger', current_setting('autovacuum_vacuum_threshold')::float8
      + current_setting('autovacuum_vacuum_scale_factor')::float8 * greatest(c.reltuples, 0))
  from pg_class c join pg_stat_user_tables s on s.relid = c.oid where c.oid = 'public.issues'::regclass"
# v2_start_options: the storage parameters of issues (pg_class.reloptions), comma-separated.
v2_start_options="select coalesce(array_to_string(reloptions, ','), '') from pg_class where oid = 'public.issues'::regclass"

# v2_start_updates DIR: v2_start_state's part while autovacuum is off on issues: the counts before
# the updates (DIR/start-before.json); in one repeatable-read transaction, which sees its own
# writes and no other's, the hash of every row of issues, the updates, which set updated_at, a
# column no trigger of issues names, to itself on one row of each chosen heap page, and the hash
# again (DIR/start-update.json); the reading after the updates (v2_visibility_reading, into
# DIR/visibility-start.jsonl); and the counts at that reading (DIR/start-after.json).
v2_start_updates() {
  local dir=$1
  stack_psql dispatch -c "$v2_start_stats" >"$dir/start-before.json" || return 1
  stack_psql dispatch -v kept="$v2_start_pages_of_five" >"$dir/start-update.json" <<'SQL' || return 1
begin isolation level repeatable read;
select count(*) as rows_before, sum(('x' || left(md5(i::text), 15))::bit(60)::bigint) as hash_before from issues i \gset
with pages as (
  select min(ctid) as row, (ctid::text::point)[0]::bigint as page from issues group by page
), updated as (
  update issues set updated_at = updated_at
  where ctid = any (array(select row from pages where page % 5 < :kept)) returning 1
)
select count(*) as updated from updated \gset
select count(*) as rows_after, sum(('x' || left(md5(i::text), 15))::bit(60)::bigint) as hash_after from issues i \gset
commit;
select json_build_object('pages_of_five', :kept, 'updated', :updated, 'rows_before', :rows_before,
  'rows_after', :rows_after, 'hash_before', :'hash_before', 'hash_after', :'hash_after');
SQL
  v2_visibility_reading "$dir/visibility-start.jsonl" "after the updates" || return 1
  stack_psql dispatch -c "$v2_start_stats" >"$dir/start-after.json"
}

# v2_start_state STEP_DIR: v2-start-state (the header): c-v2-tenfold's start state of issues, as
# run-step.sh's --before-window script (job/v2-tenfold-start-state.sh), which run-step.sh runs with
# the step's directory after its reset of the database from the template and before its probe and
# warm-up. It sets autovacuum_enabled = off on issues, runs v2_start_updates, resets
# autovacuum_enabled whatever they did, so each build keeps its own settings, and writes
# STEP_DIR/start-state.json: the updates, the counts before them and at the reading after them,
# that reading, the storage parameters of issues before and after, and the share of its heap pages
# not all-visible, which the judge's visibility recovery holds to at least 50%. run_v2_tenfold puts
# STEP_DIR/visibility-start.jsonl ahead of the window's readings. It returns non-zero, saying why on
# stderr, which stops the step before its window, where a psql failed, a value of issues moved (the
# hashes differ), an autovacuum or a vacuum of issues ran between the counts before the updates and
# the reading after them, the dead rows at that reading reached autovacuum's trigger without the
# table's settings, or the storage parameters of issues did not come back to those it found. With
# ISSUE_LIST_V2_START_STATE=skip it makes no update and refuses nothing: it takes the reading
# alone, named v2_start_skipped, into STEP_DIR/visibility-start.jsonl, and writes
# STEP_DIR/start-state.json as that reading and skipped true; any other value but empty is refused
# (status 2).
v2_start_state() {
  local dir=${1:-} options back rc=0 why
  if [ ! -d "$dir" ]; then
    note "v2-start-state: no step directory '$dir'"
    return 2
  fi
  if [[ ! ${ISSUE_LIST_V2_START_STATE:-} =~ ^(skip)?$ ]]; then
    note "v2-start-state: ISSUE_LIST_V2_START_STATE='${ISSUE_LIST_V2_START_STATE}' is neither skip nor empty"
    return 2
  fi
  pg_port=$(jq -er .ports.postgres "$LOADTEST_ROOT/stack.json") || {
    note "v2-start-state: $LOADTEST_ROOT/stack.json records no Postgres port"
    return 1
  }
  if [ "${ISSUE_LIST_V2_START_STATE:-}" = skip ]; then
    v2_visibility_reading "$dir/visibility-start.jsonl" "$v2_start_skipped" || {
      note "v2-start-state: the reading where the start state was skipped failed (above)"
      return 1
    }
    jq -c '{skipped: true, reading: .}' "$dir/visibility-start.jsonl" >"$dir/start-state.json" || {
      note "v2-start-state: could not write start-state.json"
      return 1
    }
    note "v2-start-state: skipped (ISSUE_LIST_V2_START_STATE=skip), no update of issues: $(jq -r '"\(.reading.relallvisible) of its \(.reading.relpages) heap pages all-visible, autovacuum_count \(.reading.autovacuum_count)"' "$dir/start-state.json")"
    return 0
  fi
  options=$(stack_psql dispatch -c "$v2_start_options") || {
    note "v2-start-state: could not read the storage parameters of issues"
    return 1
  }
  stack_psql dispatch -c 'alter table issues set (autovacuum_enabled = off)' || {
    note "v2-start-state: could not set autovacuum_enabled = off on issues"
    return 1
  }
  v2_start_updates "$dir" || rc=$?
  stack_psql dispatch -c 'alter table issues reset (autovacuum_enabled)' || {
    note "v2-start-state: could not reset autovacuum_enabled on issues"
    return 1
  }
  if ((rc != 0)); then
    note "v2-start-state: the counts, the updates or the reading after them failed (above)"
    return 1
  fi
  back=$(stack_psql dispatch -c "$v2_start_options") || {
    note "v2-start-state: could not read the storage parameters of issues again"
    return 1
  }
  jq -n --slurpfile before "$dir/start-before.json" --slurpfile after "$dir/start-after.json" \
    --slurpfile update "$dir/start-update.json" --slurpfile reading "$dir/visibility-start.jsonl" \
    --arg options "$options" --arg back "$back" '
    $reading[0] as $r
    | $update[0] + {before: $before[0], after: $after[0], reading: $r, reloptions_before: $options, reloptions_after: $back,
        not_all_visible_percent: (if $r.relpages > 0 then 100 * ($r.relpages - $r.relallvisible) / $r.relpages else 0 end)}' >"$dir/start-state.json" || {
    note "v2-start-state: could not write start-state.json"
    return 1
  }
  why=$(jq -r '[
      (if .rows_before != .rows_after or .hash_before != .hash_after
        then "the updates moved a value of issues (rows \(.rows_before) and \(.rows_after), hashes \(.hash_before) and \(.hash_after))" else empty end),
      (if .after.autovacuum_count != .before.autovacuum_count or .after.vacuum_count != .before.vacuum_count
        then "a vacuum of issues ran between the updates and the reading after them (autovacuum_count \(.before.autovacuum_count) to \(.after.autovacuum_count), vacuum_count \(.before.vacuum_count) to \(.after.vacuum_count))" else empty end),
      (if .after.n_dead_tup >= .after.trigger
        then "the \(.after.n_dead_tup) dead rows of issues reach autovacuum'"'"'s trigger without its settings, \(.after.trigger)" else empty end),
      (if .reloptions_after != .reloptions_before
        then "the storage parameters of issues were \"\(.reloptions_before)\" and are \"\(.reloptions_after)\"" else empty end)
    ] | join("; ")' "$dir/start-state.json") || {
    note "v2-start-state: could not read start-state.json"
    return 1
  }
  if [ -n "$why" ]; then
    note "v2-start-state: c-v2-tenfold's start state does not hold: $why ($dir/start-state.json)"
    return 1
  fi
  note "v2-start-state: $(jq -r '"\(.updated) rows of issues updated with no value moved; \(.not_all_visible_percent)% of its \(.reading.relpages) heap pages not all-visible, no vacuum since the updates, \(.after.n_dead_tup) dead rows under the trigger of \(.after.trigger)"' "$dir/start-state.json")"
}

# run_v2_tenfold: v2-tenfold (the header): v2-explain's setup and seed with no EXPLAIN, the count of
# issues in the seeded template every reset clones (the corpus's and the stack's own seed's), load's
# step behind the start state of issues (job/v2-tenfold-start-state.sh, v2_start_state, which
# ISSUE_LIST_V2_START_STATE=skip makes a reading alone on the base side) with the reader of the
# all-visible share of issues beside it (v2_visibility_reader), the judge of each /api/v2 route,
# filter and form (-v2-forms) over the whole window and over its last 5 minutes, of each form's
# pager over the window and of the visibility recovery of issues, with the readings after the
# updates and at the window's start and end in its report (-visibility), the totals after the
# window (v2_totals), and report.md and v2-tenfold.json; it passes only when the judge passes (every
# row within the read limits over both spans, each form's pager at a last page in the window, and
# the visibility recovered where the start state made its updates) and every page of every form
# answered its form's count.
run_v2_tenfold() {
  local from to verdict=0 judged totals_failed why="" reader db_issues corpus_issues
  local -a judge
  load_setup routes-INFRA-7548-v2-tenfold.txt tenfold
  fills_done "${fills_v2[@]}"
  db_issues=$(stack_psql dispatch_seed -c 'select count(*) from issues') || fail "could not count the issues of the seeded template dispatch_seed"
  corpus_issues=$(jq -er .issues "$out/issue-list-corpus.json") || fail "issue-list-corpus.json names no count of issues"
  mkdir -p -- "$out/visibility"
  : >"$out/visibility/window.jsonl"
  v2_visibility_reader >"$out/visibility/reader.log" 2>&1 &
  reader=$!
  load_step "$lt/job/v2-tenfold-start-state.sh"
  wait "$reader" || fail "the reader of the all-visible share of issues at the window's start and end did not take both readings (visibility/reader.log in logs.tgz)"
  v2_retain_visibility
  from=$(jq -er .window_start "$step/meta.json") || fail "the step's meta.json names no window_start"
  to=$(jq -er .window_end "$step/meta.json") || fail "the step's meta.json names no window_end"
  judge=(-log "$step/dispatch.log" -from "$from" -to "$to" -mix "$mix" -summary "$step/summary.json" -samples "$step/samples.json"
    -visibility "$out/visibility/readings.jsonl" -judge -v2-forms)
  [ "$side" != head ] || judge+=(-expect-head)
  logged report "$lt/stack.sh" loadgen accesslog "${judge[@]}" || verdict=$?
  if grep -qE '^PASS: every one of [0-9]+ rows of the /api/v2 issue list meets the read limits' "$out/report.log" && ((verdict == 0)); then
    judged=pass
  elif grep -qE 'rows of the /api/v2 issue list fail the read limits|forms of the /api/v2 issue list reached no last page|the visibility of issues did not recover before the window' "$out/report.log"; then
    judged=fail
  else
    fail "loadgen accesslog -judge -v2-forms gave no verdict (report.log)"
  fi

  v2_totals
  totals_failed=$(jq '[.[] | select(.pass | not)] | length' "$out/totals.json") || fail "could not read the totals' verdicts (totals.json)"
  {
    report_head c-v2-tenfold " ($from to $to)"
    printf 'The database: the seeded template every reset clones holds %s issues (select count(*) from issues), the corpus'"'"'s %s (issue-list-corpus.json) and %s of the stack'"'"'s own seed.\n\n' \
      "$db_issues" "$corpus_issues" "$((db_issues - corpus_issues))"
    printf 'The container at the start of the step: %s\nat its end: %s\n\n' "$(cat "$out/cgroup-start.txt")" "$(cat "$out/cgroup-end.txt")"
    printf 'The boot fills its reads depend on: %s\n\n' "$(paste -sd ';' "$out/fills.txt" | sed 's/;/; /g')"
    # shellcheck disable=SC2016 # jq's string interpolation and Markdown's code spans
    jq -r 'if .skipped then "The start state of issues was skipped (ISSUE_LIST_V2_START_STATE=skip): no update of issues and no refusal; at its moment, after the step'"'"'s reset and before its probe and warm-up, \(.reading.relallvisible) of the \(.reading.relpages) heap pages of issues all-visible, autovacuum_count \(.reading.autovacuum_count); visibility recovery not judged.\n"
      else "The start state of issues (v2-start-state, after the step'"'"'s reset and before its probe and warm-up): \(.updated) rows updated with no value moved, one on each heap page whose number modulo 5 is below \(.pages_of_five) (the hash of all \(.rows_after) rows the same before and after); \(.not_all_visible_percent * 100 | round / 100)% of the \(.reading.relpages) heap pages not all-visible right after the updates, which the visibility recovery below judges; autovacuum_count \(.before.autovacuum_count) and vacuum_count \(.before.vacuum_count) before the updates and \(.after.autovacuum_count) and \(.after.vacuum_count) at that reading, with autovacuum off on issues between them; \(.after.n_dead_tup) dead rows then, below autovacuum'"'"'s trigger without the table'"'"'s settings, \(.after.trigger | floor); the storage parameters of issues `\(.reloptions_before)` before and `\(.reloptions_after)` after.\n" end' "$out/start-state.json"
    # shellcheck disable=SC2016 # Markdown's code span, not a command substitution
    printf '`loadgen accesslog %s`\n\n' "${judge[*]}"
    cat -- "$out/report.log"
    disk_report "$from" "$to"
    printf '\n## The totals after the window\n\n%s\n\n' "$v2_totals_how"
    cat -- "$out/totals.md"
  } >"$out/report.md"
  jq -n --arg run "$run" --arg side "$side" --arg dispatch "$dispatch_commit" --arg harness "$head_commit" --arg base "$base_commit" \
    --arg postgres "$pg" --arg locale "$pg_locale" --arg mix "$(basename -- "$mix")" --arg from "$from" --arg to "$to" --arg command "loadgen accesslog ${judge[*]}" \
    --arg judged "$judged" --arg how "$v2_totals_how" --rawfile report "$out/report.log" --slurpfile corpus "$out/issue-list-corpus.json" \
    --argjson database_issues "$db_issues" \
    --slurpfile totals "$out/totals.json" --slurpfile visibility "$out/visibility/readings.jsonl" --slurpfile start "$out/start-state.json" "$v2_judge_rows_def"'
    {run: $run, side: $side, dispatch_commit: $dispatch, harness_commit: $harness, base_commit: $base, postgres: $postgres, locale: $locale, mix: $mix,
     corpus: ($corpus[0] | {profile, issues, open, events, largest_project, largest_project_issues: .projects[0].issues, private_project}),
     database_issues: $database_issues,
     window: {from: $from, to: $to}, start_state: $start[0], visibility: $visibility,
     judge: {command: $command, verdict: $judged, rows: ($report | judge_rows),
       value_paging_report: ($report | split("\n") | map(select(startswith("| v2-") or startswith("### Value paging") or startswith("### Last five minutes: value paging"))))},
     totals: {how: $how, verdict: (if all($totals[0][]; .pass) then "pass" else "fail" end), forms: [$totals[0][] | .pages |= ((. // []) | map(del(.form)))]}}' \
    >"$out/v2-tenfold.json" || fail "could not write v2-tenfold.json (report.log, totals.json, visibility/readings.jsonl, start-state.json)"
  cp -- "$out/totals/pages.jsonl" "$out/totals-pages.jsonl"
  cp -- "$out/totals/counts.tsv" "$out/totals-counts.tsv"
  upload "$out/report.md" "$out/v2-tenfold.json" "$out/totals-pages.jsonl" "$out/totals-counts.tsv" "$out/totals-dispatch.log"
  printf '\n========== the report ==========\n' >&2
  cat -- "$out/report.md" >&2

  if [ "$judged" = pass ] && ((totals_failed == 0)); then
    finish 0
  fi
  # The judge's error, the line main prints after its report, joins by "; " each verdict that
  # fails: the rows over the whole window, over its last 5 minutes, the forms' pagers and the
  # visibility recovery.
  [ "$judged" = pass ] || why="$(sed -n 's/^loadgen accesslog: //p' "$out/report.log" | sed -n '$p') (report.md)"
  ((totals_failed == 0)) || why="${why:+$why; }$totals_failed forms' totals are not their count by SQL (report.md)"
  finish 3 "$why"
}

# ---- heap-only ---------------------------------------------------------------------------------

# heap_only_lsn: the jq definition lsn, a WAL location (two hexadecimal halves high/low) as bytes,
# which heap_only_summary and kinds_summary take WAL bytes from.
# shellcheck disable=SC2016 # jq's definition, whose $-words are its own
heap_only_lsn='
  def lsn: split("/") | map(ascii_downcase | explode | reduce .[] as $c (0; . * 16 + (if $c >= 97 then $c - 87 else $c - 48 end)))
    | .[0] * 4294967296 + .[1];'

# The columns the append's update of issues writes (QueueAppendWithLogins in
# internal/dispatch/events/broker.go: last_seq, last_event_at, last_event_at_seq and updated_at).
# An index that names one of them takes that update off the heap-only path, so heap_only_judge
# fails an index of issues the base lacks that names one.
heap_only_append_columns="last_seq last_event_at last_event_at_seq updated_at"
# The indexes of issues in the list's order that R7's page needs: the only indexes of issues that
# c-heap-only lets the head add to the base's (its term (c)).
heap_only_added_indexes="issues_list_order issues_project_list_order"

# The kinds phase (the header, heap-only): with no load, each kind of write alone through
# Dispatch's HTTP API, one kind after another, so that c-heap-only's judge tells their rows apart
# and its report their WAL. kind_writes is each kind's count, ISSUE_LIST_KIND_WRITES, default 200:
# the judge allows each kind 0.5 of a row a write more than the base, so a kind's mean must
# resolve less than one row a write, and any row a loop of Dispatch writes in a kind's range is
# shared among the kind's writes; 200 writes keep it a small part of one a write, and four kinds of
# them take a few minutes (render_mode's heap-only row).
kinds=(append create status rank)
# kinds_person is the person each write names in Dispatch's identity header, as the mix's writes
# by a person do (events.go, writer.do: X-Dispatch-User, person-N), with no idempotency key, as
# they send none; kinds_text is an append's comment, of about the length of the mix's (30 words).
kinds_person=person-0
kinds_text="The kinds phase writes this comment to read the write-ahead log of one event append and of its update of the issue row, alone, while Dispatch and Postgres carry no other load at all."
# The quiet gate, before the quiet window: a reading (kind_reading) every kinds_gate_every_s (10 s)
# from stack.sh start-dispatch's /healthz on, until no row of issues, of issue_last_event (where the
# build has it) or of events is inserted, updated or deleted over the last kinds_gate_span_s (30 s),
# as pg_stat_user_tables counts them (kinds_gate_rows). Each of those counters only grows, so equal
# counts at the two ends of the span mean that no row changed inside it. Past kinds_gate_limit_s
# (10 min) the run fails, naming the counts that moved, rather than measure a kind beside another
# writer of its rows. The gate waits on these rows, which c-heap-only's terms count, and not on the
# cluster's WAL rate: in the heap-only runs at 8ff55866 against 7939bd19, Dispatch's background
# work after the load (its leased passes, the event horizon's lag, the block index and the
# decision ticks) wrote 116 to 124 WAL records a second for the whole 10 minutes, at the base and
# at the head alike, a rate that work sets and the rows the terms count do not. The gate's last
# span and the quiet window give the cluster's WAL rate beside the rows, and kinds/settle.jsonl
# holds every reading.
# kinds_quiet_s: the quiet window, no request and Dispatch's own loops alone, longer than a kind's
# span so that its rate is the loops' mean over several of their ticks rather than whether one of
# them fell inside it; the report's correction scales that rate to each kind's span.
# kinds_flush_s: the wait after a kind's last write before its second reading. A backend adds its
# WAL counts to pg_stat_wal, and its rows' counts to pg_stat_user_tables, when it reports its
# statistics, at most once a second while it works and within 10 s once it is idle (PostgreSQL's
# PGSTAT_IDLE_INTERVAL), so a reading 12 s after the last write holds every write's records and
# rows; c-heap-only reads the row counts at least 10 s after the kind's driver stops, which 12 s
# holds, and again, and takes them only where the two readings are equal: kind_after reads again
# every kinds_rows_every_s until two readings in a row hold the same row counts, for at most
# kinds_rows_limit_s, past which the run fails, naming the counts that moved. The kind's span runs
# to its last reading, and the quiet window's rate is taken off over the whole of it.
kinds_gate_every_s=10
kinds_gate_span_s=30
kinds_gate_limit_s=600
# kinds_gate_rows: the jq definitions gate_rows, the row counts of a reading (kind_reading) the
# quiet gate holds unchanged, the inserts, updates and deletes of issues, of issue_last_event (null
# for a build without it) and of events; and gate_moved(B; A), the tables whose counts differ
# between the readings B and A, each with both counts, "" where none does.
# shellcheck disable=SC2016 # jq's definitions, whose $-words are its own
kinds_gate_rows='
  def gate_rows: {issues: [.n_tup_ins, .n_tup_upd, .n_tup_del],
    issue_last_event: (.issue_last_event | if . == null then null else [.n_tup_ins, .n_tup_upd, .n_tup_del] end),
    events: [.events_n_tup_ins, .events_n_tup_upd, .events_n_tup_del]};
  def gate_moved($b; $a): ($b | gate_rows) as $x | ($a | gate_rows) as $y
    | [$x | keys[] | select($x[.] != $y[.]) | "\(.) \($x[.] | tojson) to \($y[.] | tojson)"] | join(", ");'
kinds_quiet_s=60
kinds_flush_s=12
kinds_rows_every_s=5
kinds_rows_limit_s=60
# kinds_slot is the physical replication slot that keeps the kinds phase's WAL from its quiet
# gate's start until kinds_wal_stats has read each phase's records with pg_get_wal_stats and
# pg_get_wal_block_info, so that no checkpoint recycles a segment of a phase before it is read.
kinds_slot=heap_only_kinds

# kind_reading FILE PHASE WHEN: one reading, appended to FILE: pg_stat_wal and the WAL location;
# the rows inserted, updated, HOT-updated and deleted (n_tup_ins, n_tup_upd, n_tup_hot_upd,
# n_tup_del) and the autovacuum and autoanalyze counts and time of issues and of issue_last_event
# (null for a build without it); and the rows inserted, updated and deleted in events. Maintenance
# counters on either table do not identify the process that emitted WAL.
kind_reading() {
  stack_psql dispatch -c "select json_build_object('phase', '$2', 'when', '$3', 'at', c.t, 'epoch', extract(epoch from c.t),
      'lsn', pg_current_wal_lsn()::text, 'records', w.wal_records, 'fpi', w.wal_fpi, 'bytes', w.wal_bytes,
      'n_tup_ins', s.n_tup_ins, 'n_tup_upd', s.n_tup_upd, 'n_tup_hot_upd', s.n_tup_hot_upd, 'n_tup_del', s.n_tup_del,
      'autovacuum_count', s.autovacuum_count, 'autoanalyze_count', s.autoanalyze_count,
      'total_autovacuum_time', s.total_autovacuum_time, 'total_autoanalyze_time', s.total_autoanalyze_time,
      'issue_last_event', (select json_build_object('n_tup_ins', e.n_tup_ins, 'n_tup_upd', e.n_tup_upd,
        'n_tup_hot_upd', e.n_tup_hot_upd, 'n_tup_del', e.n_tup_del, 'autovacuum_count', e.autovacuum_count,
        'autoanalyze_count', e.autoanalyze_count, 'total_autovacuum_time', e.total_autovacuum_time,
        'total_autoanalyze_time', e.total_autoanalyze_time)
        from pg_stat_user_tables e where e.relid = to_regclass('public.issue_last_event')),
      'events_n_tup_ins', v.n_tup_ins, 'events_n_tup_upd', v.n_tup_upd, 'events_n_tup_del', v.n_tup_del)
    from (select clock_timestamp() as t) c, pg_stat_wal w, pg_stat_user_tables s, pg_stat_user_tables v
    where s.relid = 'public.issues'::regclass and v.relid = 'public.events'::regclass" >>"$1" ||
    fail "could not read pg_stat_wal $3 the kinds phase's $2"
}

# kind_write DIR KIND I: the I-th write (from 0) of KIND through Dispatch's HTTP API, on the issues
# kinds_pick chose, as kinds_person. It appends "KIND<TAB>I<TAB>STATUS<TAB>SECONDS" to
# DIR/writes.tsv, and a write not answered 2xx with the start of its body to DIR/refused.txt. The
# requests, as D/api's routes take them (route_api_v1_issues+post.go,
# route_api_v1_issues_{key}+patch.go, route_api_v1_issues_{key}_comments+post.go):
#   append  POST /api/v1/issues/{key}/comments {body}, a comment on kinds_append_key: an event
#           append and its update of issues.
#   create  POST /api/v1/issues {project, title}, an issue of kinds_project titled "Kinds create"
#           and a word of letters of its own, so that the near-copy gate finds no issue it copies
#           (api/duplicates.go: a text with fewer than three terms another issue holds is not
#           scored, and no issue holds the same words).
#   status  PATCH /api/v1/issues/{key} {status}, kinds_status_key from its status to the other of
#           todo and backlog and back, so each write changes it: two statuses of one group, of a
#           root with no open child, which no rule of a parent's status refuses.
#   rank    PATCH /api/v1/issues/{key} {rank: {after}} and then {rank: {before}}, kinds_rank_key
#           after kinds_rank_anchor and then before it, the request the web app's board sends for a
#           move (packages/dispatch/web, board-model.ts, moveIssue).
kind_write() {
  local dir=$1 kind=$2 i=$3 method=POST side=before path body status seconds
  case $kind in
    append)
      path=/api/v1/issues/$kinds_append_key/comments
      body=$(jq -n -c --arg b "kinds append $((i + 1)) of $kind_writes: $kinds_text" '{body: $b}')
      ;;
    create)
      path=/api/v1/issues
      body=$(jq -n -c --arg p "$kinds_project" --arg t "Kinds create $(printf 'kinds %s' "$i" | sha256sum | cut -c1-16 | tr 0-9a-f a-p)" \
        '{project: $p, title: $t}')
      ;;
    status)
      method=PATCH path=/api/v1/issues/$kinds_status_key
      body=$(jq -n -c --arg s "${kinds_statuses[$(((i + 1) % 2))]}" '{status: $s}')
      ;;
    rank)
      ((i % 2)) || side=after
      method=PATCH path=/api/v1/issues/$kinds_rank_key
      body=$(jq -n -c --arg side "$side" --arg k "$kinds_rank_anchor" '{rank: {($side): $k}}')
      ;;
  esac
  read -r status seconds < <(curl -sS --max-time 60 -X "$method" -H 'Accept: application/json' -H 'Content-Type: application/json' \
    -H "X-Dispatch-User: $kinds_person" -A "issue-list-run/kinds-$kind" --data-binary "$body" -o "$dir/body" \
    -w '%{http_code} %{time_total}\n' "http://127.0.0.1:$dispatch_port$path" </dev/null 2>>"$dir/curl.err" || true)
  printf '%s\t%s\t%s\t%s\n' "$kind" "$i" "${status:-000}" "${seconds:-0}" >>"$dir/writes.tsv"
  [[ ${status:-000} =~ ^2[0-9][0-9]$ ]] ||
    printf '%s write %s: %s %s\n' "$kind" "$((i + 1))" "${status:-000}" "$(head -c 300 "$dir/body" 2>/dev/null | tr '\n' ' ')" >>"$dir/refused.txt"
}

# kinds_pick CORPUS: the issues the kinds phase writes on, from the corpus that CORPUS
# (issue-list-corpus.json) names: kinds_project, its largest project, where every kind writes; and
# of that project's open issues without the label legion, the keys the corpus lists first and then
# the rest by number: kinds_status_key, the first that is todo or backlog, a root and with no open
# child, with kinds_statuses its status and the other of the two; then kinds_append_key,
# kinds_rank_key and kinds_rank_anchor, the next three. Each kind has issues of its own, so a kind
# finds its issue as the seed left it. A corpus or a project that holds none of them ends the run.
kinds_pick() {
  local keys picked from=""
  kinds_project=$(jq -r '.largest_project // ""' "$1")
  keys=$(jq -r '.keys // [] | join(",")' "$1")
  [[ $kinds_project =~ ^[A-Z][A-Z0-9]*$ ]] || fail "$1 names no largest project of the form [A-Z][A-Z0-9]*: '$kinds_project'"
  [[ $keys =~ ^[A-Z][A-Z0-9]*-[0-9]+(,[A-Z][A-Z0-9]*-[0-9]+)*$ ]] || fail "$1 lists no issue keys of the form <project>-<number>"
  picked=$(stack_psql dispatch -F ' ' -c "select key, status, parent_key is null and not exists (
        select 1 from issues c where c.parent_key = i.key and c.status <> 'done')
      from issues i where project_key = '$kinds_project' and status <> 'done' and not ('legion' = any(labels))
      order by key = any('{$keys}'::text[]) desc, number limit 1000") || fail "could not read the open issues of $kinds_project"
  kinds_status_key="" kinds_append_key="" kinds_rank_key="" kinds_rank_anchor=""
  read -r kinds_status_key from < <(awk '$3 == "t" && ($2 == "todo" || $2 == "backlog") { print $1, $2; exit }' <<<"$picked") || true
  case $from in
    todo) kinds_statuses=(todo backlog) ;;
    backlog) kinds_statuses=(backlog todo) ;;
    *) fail "of the open issues of $kinds_project, none is todo or backlog, a root and with no open child, whose status the kinds phase changes" ;;
  esac
  read -r kinds_append_key kinds_rank_key kinds_rank_anchor < <(awk -v s="$kinds_status_key" '$1 != s { k[n++] = $1 } n == 3 { print k[0], k[1], k[2]; exit }' <<<"$picked") || true
  [ -n "$kinds_rank_anchor" ] || fail "$kinds_project holds fewer than four open issues without the label legion, which the kinds phase writes on"
}

# kinds_wait_quiet DIR: the quiet gate (kinds_gate_*, above): a reading (kind_reading) every
# kinds_gate_every_s, appended to DIR/settle.jsonl, until the readings at the two ends of the last
# kinds_gate_span_s hold the same gate_rows; past kinds_gate_limit_s the run fails, naming the
# counts that moved over the last span.
kinds_wait_quiet() {
  local dir=$1 back=$((kinds_gate_span_s / kinds_gate_every_s)) started=$SECONDS state seconds rate moved
  while :; do
    kind_reading "$dir/settle.jsonl" settle reading
    state="" seconds="" rate="" moved=""
    IFS=$'\t' read -r state seconds rate moved < <(jq -s -r --argjson back "$back" "$kinds_gate_rows"'
      if length > $back then .[-1] as $a | .[-1 - $back] as $b | ($a.epoch - $b.epoch) as $s | gate_moved($b; $a) as $m
        | [(if $m == "" then "quiet" else "busy" end), ($s * 10 | round / 10), (($a.records - $b.records) / $s * 10 | round / 10), $m]
        | @tsv
      else empty end' "$dir/settle.jsonl") || true
    if [ "$state" = quiet ]; then
      note "kinds: quiet after $((SECONDS - started)) s: no row of issues, issue_last_event or events changed in the last $seconds s, while the cluster wrote $rate WAL records a second"
      return 0
    fi
    if [ -n "$state" ] && ((SECONDS - started >= kinds_gate_limit_s)); then
      fail "the kinds phase: rows of issues, issue_last_event or events still changed over each span of $kinds_gate_span_s s in $((SECONDS - started)) s of waiting; its last span, $seconds s, moved $moved (kinds/settle.jsonl in logs.tgz)"
    fi
    sleep "$kinds_gate_every_s"
  done
}

# kinds_row_counts: the jq definition row_counts, the row counts of a reading (kind_reading) that
# c-heap-only judges: the inserts, updates and HOT updates of issues and of issue_last_event (null
# for a build without it) and the inserts of events. kind_after compares two readings by them, and
# kinds_summary gives each kind's last two beside the time since its driver stopped.
kinds_row_counts='
  def row_counts: {issues: [.n_tup_ins, .n_tup_upd, .n_tup_hot_upd], events: .events_n_tup_ins,
    issue_last_event: (.issue_last_event | if . == null then null else [.n_tup_ins, .n_tup_upd, .n_tup_hot_upd] end)};'

# kind_after DIR KIND: KIND's second reading, kinds_flush_s after its last write and then once its
# row counts no longer move (kinds_rows_*, above). It notes when the kind's driver stopped, and
# then appends a reading (kind_reading) to DIR/after.jsonl every kinds_rows_every_s until two in a
# row hold the same row counts (kinds_row_counts); the second of them goes to DIR/readings.jsonl
# as the kind's reading after.
kind_after() {
  local dir=$1 kind=$2 started moved
  printf '{"phase": "%s", "when": "stopped", "epoch": %s}\n' "$kind" "$(date +%s.%N)" >>"$dir/after.jsonl"
  sleep "$kinds_flush_s"
  started=$SECONDS
  kind_reading "$dir/after.jsonl" "$kind" after
  while :; do
    sleep "$kinds_rows_every_s"
    kind_reading "$dir/after.jsonl" "$kind" after
    moved=$(jq -s -r --arg k "$kind" "$kinds_row_counts"'[.[] | select(.phase == $k and .when == "after")][-2:] | map(row_counts)
      | if .[0] == .[1] then "" else "\(.[0] | tojson) and then \(.[1] | tojson)" end' "$dir/after.jsonl") ||
      fail "could not read the row counts after the kinds phase's $kind (kinds/after.jsonl)"
    [ -n "$moved" ] || break
    ((SECONDS - started < kinds_rows_limit_s)) ||
      fail "the kinds phase: the row counts after its $kind still moved $((SECONDS - started)) s after its flush pause, $moved (kinds/after.jsonl in logs.tgz)"
  done
  tail -n 1 "$dir/after.jsonl" >>"$dir/readings.jsonl"
}

# kinds_measure DIR: the quiet gate (kinds_wait_quiet), the quiet window and then each kind alone
# (kind_write, kind_writes times), each between two readings (kind_reading) appended to
# DIR/readings.jsonl: the quiet window kinds_quiet_s long with no request; each kind's first
# reading just before its first write and its second once its row counts settle (kind_after).
kinds_measure() {
  local dir=$1 kind i
  kinds_wait_quiet "$dir"
  kind_reading "$dir/readings.jsonl" quiet before
  sleep "$kinds_quiet_s"
  kind_reading "$dir/readings.jsonl" quiet after
  for kind in "${kinds[@]}"; do
    kind_reading "$dir/readings.jsonl" "$kind" before
    for ((i = 0; i < kind_writes; i++)); do kind_write "$dir" "$kind" "$i"; done
    kind_after "$dir" "$kind"
  done
}

# kinds_wal_stats DIR: with pg_walinspect, each phase's records over its LSN range, appended to
# DIR/walstats.jsonl while kinds_slot still keeps its WAL: by resource manager and by record type
# (pg_get_wal_stats), and by relation and record type (pg_get_wal_block_info). The latter gives a
# row for each block a record holds, so a relation's records of a type are their distinct
# start_lsn: a record on two blocks of a relation counts once, a record on two relations counts on
# each, and a record that holds no block (a commit) is on none, which the record-type counts alone
# hold. A relation is its tablespace, database and relfilenode, resolved (pg_filenode_relation)
# now, while the measured database still has it, and only for that database or the shared
# catalogs (database 0); one of another database, or one the database no longer has, keeps those
# three numbers and no name. No breakdown identifies the emitting process or the API operation.
kinds_wal_stats() {
  local dir=$1 phase from to typed related
  $kinds_walinspect || return 0
  for phase in quiet "${kinds[@]}"; do
    read -r from to < <(jq -rs --arg p "$phase" '[.[] | select(.phase == $p)] as $r
      | "\([$r[] | select(.when == "before")][0].lsn) \([$r[] | select(.when == "after")][0].lsn)"' "$dir/readings.jsonl") || true
    [[ $from =~ ^[0-9A-F]+/[0-9A-F]+$ && $to =~ ^[0-9A-F]+/[0-9A-F]+$ ]] ||
      fail "the kinds phase's readings name no LSNs before and after its $phase (kinds/readings.jsonl): '$from' and '$to'"
    typed="(select coalesce(json_agg(json_build_object('record_type', \"resource_manager/record_type\", 'count', count,
        'record_size', record_size, 'fpi_size', fpi_size, 'combined_size', combined_size)
        order by \"resource_manager/record_type\"), '[]'::json) from pg_get_wal_stats('$from', '$to', true))"
    related="(select coalesce(json_agg(json_build_object('reltablespace', g.reltablespace::bigint,
        'reldatabase', g.reldatabase::bigint, 'relfilenode', g.relfilenode::bigint, 'database', d.datname,
        'relation', c.oid::regclass::text, 'relkind', c.relkind, 'table', coalesce(o.oid, t.oid)::regclass::text,
        'record_type', g.record_type, 'records', g.records, 'block_refs', g.block_refs)
        order by g.reltablespace, g.reldatabase, g.relfilenode, g.record_type), '[]'::json)
      from (select b.*, case when b.reldatabase in (0, (select oid from pg_database where datname = current_database()))
            then pg_filenode_relation(b.reltablespace, b.relfilenode) end as relid
          from (select reltablespace, reldatabase, relfilenode, resource_manager || '/' || record_type as record_type,
              count(distinct start_lsn) as records, count(*) as block_refs
            from pg_get_wal_block_info('$from', '$to', false) group by 1, 2, 3, 4) b) g
        left join pg_database d on d.oid = g.reldatabase
        left join pg_class c on c.oid = g.relid
        left join pg_index x on x.indexrelid = c.oid
        left join pg_class t on t.oid = coalesce(x.indrelid, c.oid)
        left join pg_class o on o.reltoastrelid = t.oid)"
    stack_psql dispatch -c "select json_build_object('phase', '$phase', 'from_lsn', '$from', 'to_lsn', '$to',
        'by_record_type', $typed, 'by_relation', $related, 'rows', coalesce(json_agg(json_build_object(
        'resource_manager', \"resource_manager/record_type\", 'count', count, 'record_size', record_size,
        'fpi_size', fpi_size, 'combined_size', combined_size) order by \"resource_manager/record_type\"), '[]'::json))
      from pg_get_wal_stats('$from', '$to')" >>"$dir/walstats.jsonl" ||
      fail "pg_get_wal_stats or pg_get_wal_block_info over the kinds phase's $phase ($from to $to) failed"
  done
}

# The quiet-window correction uses the same resource-manager population as the kind. Raw WAL
# rows, LSN bounds and measured maintenance counters remain available independently of it. Each
# phase's row counts are its two readings' difference, null for a table the build has not; each
# kind's row_readings are the row counts of its last two readings after (kind_after), each with
# the seconds since its driver stopped, which c-heap-only's judge holds equal. The quiet window and
# each kind give the cluster's WAL records a second in the quiet window (quiet_records_per_s), the
# rate its correction takes off; the gate's last span gives its gate_rows at both ends and the
# cluster's WAL records a second over it.
kinds_summary() {
  jq -n --slurpfile meta "$1/meta.json" --slurpfile settle "$1/settle.jsonl" --slurpfile readings "$1/readings.jsonl" \
    --slurpfile after "$1/after.jsonl" --slurpfile walstats "$1/walstats.jsonl" --rawfile writes "$1/writes.tsv" "$heap_only_lsn$kinds_row_counts$kinds_gate_rows"'
    (reduce $readings[] as $r ({}; .[$r.phase][$r.when] = $r)) as $at
    | (reduce $walstats[] as $w ({}; .[$w.phase] = $w)) as $stats
    | [$writes | split("\n")[] | select(. != "") | split("\t") | {kind: .[0], status: .[2]}] as $sent
    # wal(p): the span and the WAL between the two readings of the phase p.
    | def wal($p): $at[$p].before as $b | $at[$p].after as $a
        | {span_s: ($a.epoch - $b.epoch), records: ($a.records - $b.records), full_page_images: ($a.fpi - $b.fpi),
           bytes: ($a.bytes - $b.bytes), lsn_bytes: (($a.lsn | lsn) - ($b.lsn | lsn))};
    def beside($p): $at[$p].before as $b | $at[$p].after as $a
        | {from_lsn: $b.lsn, to_lsn: $a.lsn, wal_stats: ($stats[$p].rows // null),
           by_record_type: ($stats[$p].by_record_type // null),
           by_relation: ($stats[$p].by_relation // null),
           issues_autovacuum: ($a.autovacuum_count - $b.autovacuum_count),
           issues_autoanalyze: ($a.autoanalyze_count - $b.autoanalyze_count),
           issues_autovacuum_ms: ($a.total_autovacuum_time - $b.total_autovacuum_time),
           issues_autoanalyze_ms: ($a.total_autoanalyze_time - $b.total_autoanalyze_time),
           issues_inserts: ($a.n_tup_ins - $b.n_tup_ins),
           issues_updates: ($a.n_tup_upd - $b.n_tup_upd),
           issues_hot_updates: ($a.n_tup_hot_upd - $b.n_tup_hot_upd),
           issue_last_event_rows: (if $a.issue_last_event == null or $b.issue_last_event == null then null
             else {inserts: ($a.issue_last_event.n_tup_ins - $b.issue_last_event.n_tup_ins),
               updates: ($a.issue_last_event.n_tup_upd - $b.issue_last_event.n_tup_upd),
               hot_updates: ($a.issue_last_event.n_tup_hot_upd - $b.issue_last_event.n_tup_hot_upd)} end),
           events_inserts: ($a.events_n_tup_ins - $b.events_n_tup_ins),
           issue_last_event_maintenance: (if $a.issue_last_event == null or $b.issue_last_event == null then null
             else {autovacuum_runs: ($a.issue_last_event.autovacuum_count - $b.issue_last_event.autovacuum_count),
               autoanalyze_runs: ($a.issue_last_event.autoanalyze_count - $b.issue_last_event.autoanalyze_count),
               autovacuum_ms: ($a.issue_last_event.total_autovacuum_time - $b.issue_last_event.total_autovacuum_time),
               autoanalyze_ms: ($a.issue_last_event.total_autoanalyze_time - $b.issue_last_event.total_autoanalyze_time)} end)};
    wal("quiet") as $q
    | ($q.records / $q.span_s) as $quiet_rate
    | ($meta[0].gate.span_s / $meta[0].gate.every_s) as $back
    | ($meta[0] | del(.kinds))
      + {gate: ($meta[0].gate + {readings: ($settle | length), waited_s: ($settle[-1].epoch - $settle[0].epoch),
           last_span: ($settle[-1] as $a | $settle[-1 - $back] as $b
             | {span_s: ($a.epoch - $b.epoch), rows_before: ($b | gate_rows), rows_after: ($a | gate_rows), moved: gate_moved($b; $a),
                records: ($a.records - $b.records), records_per_s: (($a.records - $b.records) / ($a.epoch - $b.epoch))})}),
         quiet: ($q + beside("quiet") + {quiet_records_per_s: $quiet_rate})}
      + ($meta[0].kinds | with_entries(.key as $k | wal($k) as $w | [$sent[] | select(.kind == $k)] as $s | ($s | length) as $n
          | .value += {writes: $n, answers: ($s | group_by(.status) | map({key: .[0].status, value: length}) | from_entries),
              span_s: $w.span_s, wal: ($w | del(.span_s)),
              per_write: ($w | {records, full_page_images, bytes} | map_values(. / $n)),
              corrected_per_write: ($w | {records, full_page_images, bytes}
                | with_entries(.value = ((.value - $q[.key] / $q.span_s * $w.span_s) / $n))),
              quiet_records_per_s: $quiet_rate,
              row_readings: ([$after[] | select(.phase == $k and .when == "stopped")][-1].epoch as $stopped
                | [$after[] | select(.phase == $k and .when == "after")][-2:] | map(row_counts + {at, after_stop_s: (.epoch - $stopped)}))}
            + beside($k)))
    | .append += {issues_updates_per_append: (.append.issues_updates / .append.writes),
        issues_hot_updates_per_append: (.append.issues_hot_updates / .append.writes)}'
}

# heap_only_kinds: the kinds phase (the header), after the step, which stopped Dispatch. stack.sh
# start-dispatch starts it again on the step's database as the load left it (its log
# kinds-dispatch.log), which is what c-heap-only measures after the load. A reset would clone the
# seeded template instead, whose rows the new boot states again: at 37796d38 the boot's
# reconciliation of issue task progress updated every one of the corpus's 17,502 issues within
# the first 70 s, inside the quiet window, which read about 1,000 WAL records a second
# (heap-base-1's kinds-dispatch.log, "reconciled issue task progress"). The step's own Dispatch
# has stated them already. With pg_walinspect, which run-step.sh created in the step's database
# where the stack's PostgreSQL has it, kinds_slot keeps the phase's WAL until kinds_wal_stats has
# read each phase's records by resource manager, by record type and by relation, which the report
# gives and no term judges, while autovacuum keeps running as the build sets it. No manager is an
# emitting-process label. Without pg_walinspect the phase turns autovacuum off on issues and on
# issue_last_event (where the build has that table) before Dispatch starts, so that the whole
# records the report then gives for each kind hold no autovacuum or analyze (c-heap-only). The
# terms are row counts of pg_stat_user_tables, read the same way either way. kinds_pick picks the
# issues, and kinds_measure waits for the quiet gate and measures each
# kind alone; stack.sh stops Dispatch; and kinds.json (kinds_summary) and kinds.tgz (each reading,
# each phase's records by resource manager and by relation, each write's answer and each refusal)
# go to the bucket. A write not answered 2xx then fails the run, naming its kind and its first
# such write in the log.
heap_only_kinds() {
  local dir=$out/kinds kind n refused=() walinspect table exists
  local -a autovacuum_off=()
  mkdir -p -- "$dir"
  : >"$dir/settle.jsonl"
  : >"$dir/readings.jsonl"
  : >"$dir/writes.tsv"
  : >"$dir/after.jsonl"
  : >"$dir/walstats.jsonl"
  walinspect=$(stack_psql dispatch -c "select count(*) from pg_extension where extname = 'pg_walinspect'") ||
    fail "could not read whether the step's database has pg_walinspect"
  if [ "$walinspect" = 1 ]; then
    kinds_walinspect=true
    stack_psql dispatch -c "select pg_drop_replication_slot(slot_name) from pg_replication_slots where slot_name = '$kinds_slot'" \
      -c "select pg_create_physical_replication_slot('$kinds_slot', true)" >/dev/null ||
      fail "could not create the replication slot $kinds_slot that keeps the kinds phase's WAL"
  else
    kinds_walinspect=false
    for table in issues issue_last_event; do
      exists=$(stack_psql dispatch -c "select to_regclass('public.$table') is not null") || fail "could not read whether the build has $table"
      [ "$exists" = t ] || continue
      stack_psql dispatch -c "alter table $table set (autovacuum_enabled = false)" ||
        fail "could not turn autovacuum off on $table for the kinds phase, which the stack's PostgreSQL reads without pg_walinspect"
      autovacuum_off+=("$table")
    done
  fi
  logged kinds-start "$lt/stack.sh" start-dispatch "$out/kinds-dispatch.log" ||
    fail "stack.sh start-dispatch before the kinds phase failed (kinds-start.log)"
  kinds_pick "$LOADTEST_ROOT/issue-list-corpus.json"
  jq -n --arg person "$kinds_person" --argjson writes "$kind_writes" --argjson every "$kinds_gate_every_s" --argjson span "$kinds_gate_span_s" \
    --argjson limit "$kinds_gate_limit_s" --argjson quiet "$kinds_quiet_s" --argjson flush "$kinds_flush_s" \
    --argjson walinspect "$kinds_walinspect" --arg off "${autovacuum_off[*]}" \
    --arg project "$kinds_project" --arg append "$kinds_append_key" --arg status "$kinds_status_key" \
    --arg from "${kinds_statuses[0]}" --arg to "${kinds_statuses[1]}" --arg rank "$kinds_rank_key" --arg anchor "$kinds_rank_anchor" '
    {person: $person, writes: $writes, gate: {every_s: $every, span_s: $span, limit_s: $limit, unchanged: ["issues", "issue_last_event", "events"]}, quiet_s: $quiet, flush_s: $flush,
     walinspect: $walinspect, autovacuum_off: ($off | split(" ") | map(select(. != ""))),
     kinds: {append: {request: "POST /api/v1/issues/\($append)/comments", issue: $append},
             create: {request: "POST /api/v1/issues", project: $project},
             status: {request: "PATCH /api/v1/issues/\($status)", issue: $status, statuses: [$from, $to]},
             rank: {request: "PATCH /api/v1/issues/\($rank)", issue: $rank, after_and_before: $anchor}}}' >"$dir/meta.json"
  note "kinds: $kind_writes writes of each kind as $kinds_person: append on $kinds_append_key, create in $kinds_project, status of $kinds_status_key (${kinds_statuses[*]}), rank of $kinds_rank_key after and before $kinds_rank_anchor; $(if $kinds_walinspect; then echo "pg_walinspect reads each kind's records by resource manager and by relation"; else echo "no pg_walinspect, so autovacuum is off on ${autovacuum_off[*]}"; fi)"
  kinds_measure "$dir"
  logged kinds-stop "$lt/stack.sh" stop dispatch || fail "stack.sh stop dispatch after the kinds phase failed (kinds-stop.log)"
  kinds_wal_stats "$dir"
  if $kinds_walinspect; then
    stack_psql dispatch -c "select pg_drop_replication_slot('$kinds_slot')" >/dev/null || fail "could not drop the replication slot $kinds_slot"
  fi
  kinds_summary "$dir" >"$out/kinds.json" || fail "could not compute kinds.json from the kinds phase's readings (kinds.tgz)"
  tar -C "$out" -czf "$out/kinds.tgz" kinds
  upload "$out/kinds.json" "$out/kinds.tgz" "$out/kinds-start.log" "$out/kinds-dispatch.log"
  for kind in "${kinds[@]}"; do
    n=$(awk -F '\t' -v k="$kind" '$1 == k && $3 !~ /^2[0-9][0-9]$/ { n++ } END { print n + 0 }' "$dir/writes.tsv")
    ((n == 0)) && continue
    note "kinds: $kind: $n of its $kind_writes writes not answered 2xx; the first, $(grep -m 1 "^$kind write " "$dir/refused.txt")"
    refused+=("$kind ($n)")
  done
  ((${#refused[@]} == 0)) || fail "the kinds phase: writes not answered 2xx in ${refused[*]} (kinds.tgz, kinds/refused.txt)"
}

# heap_only_summary BEFORE AFTER LOG KINDS WAL: heap-only.json's object (the header) from the step's
# two stats snapshots (run-step.sh stats_snapshot), its access log LOG, the kinds phase's object
# KINDS (kinds.json, kinds_summary) and the step's records by record type between the snapshots
# (WAL, run-step.sh's stats-wal.json, or /dev/null for a run whose PostgreSQL has no pg_walinspect),
# with the run's own values from the globals run, side, head_commit, base_commit, dispatch_commit,
# pg and cpus, and the kernel from uname -sr. awk counts the request lines of LOG whose time is
# between the two snapshots' (each time made seconds since the epoch, its offset from UTC taken
# off), a POST, PUT, PATCH or DELETE as a write and any other method as a read; jq takes each
# counter's difference between the two snapshots, the autovacuum and autoanalyze runs and time of
# each table among them, the WAL bytes from the two LSNs, each table's and index's size at both,
# and each index's definition.
heap_only_summary() {
  local requests
  requests=$(awk -v from="$(jq -r .at "$1")" -v to="$(jq -r .at "$2")" '
    # epoch(T): the ISO 8601 time T (YYYY-MM-DDTHH:MM:SS, a fraction or none, then Z or an offset
    # +HH:MM or -HH:MM) as seconds since 1970-01-01T00:00:00Z, its date counted to days in eras of
    # 400 years, each of which has 146,097 days.
    function epoch(t,   y, m, d, s, z, era, yoe) {
      y = substr(t, 1, 4) + 0; m = substr(t, 6, 2) + 0; d = substr(t, 9, 2) + 0
      s = substr(t, 12, 2) * 3600 + substr(t, 15, 2) * 60 + substr(t, 18, 2)
      z = substr(t, 20)
      if (match(z, /^\.[0-9]+/)) { s += ("0" substr(z, 1, RLENGTH)) + 0; z = substr(z, RLENGTH + 1) }
      if (z != "Z") s -= (substr(z, 1, 1) == "-" ? -1 : 1) * (substr(z, 2, 2) * 3600 + substr(z, 5, 2) * 60)
      if (m <= 2) y--
      era = int(y / 400); yoe = y - era * 400
      return (era * 146097 + yoe * 365 + int(yoe / 4) - int(yoe / 100) + int((153 * (m > 2 ? m - 3 : m + 9) + 2) / 5) + d - 1 - 719468) * 86400 + s
    }
    BEGIN {
      iso = "^[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9](\\.[0-9]+)?(Z|[+-][0-9][0-9]:[0-9][0-9])$"
      if (from !~ iso || to !~ iso) {
        printf "heap_only_summary: the snapshots name no time of the form YYYY-MM-DDTHH:MM:SS[.f] then Z or an offset +HH:MM or -HH:MM: \"%s\" and \"%s\"\n", from, to >"/dev/stderr"
        failed = 1
        exit 1
      }
      t0 = epoch(from); t1 = epoch(to); key = "msg=\"dispatch: request\" method="
    }
    substr($1, 1, 5) == "time=" && (i = index($0, key)) > 0 {
      t = epoch(substr($1, 6))
      if (t < t0 || t > t1) next
      method = substr($0, i + length(key)); sub(/ .*/, "", method)
      if (method == "POST" || method == "PUT" || method == "PATCH" || method == "DELETE") writes++; else reads++
    }
    END { if (!failed) printf "{\"span_s\": %.3f, \"write_requests\": %d, \"read_requests\": %d}\n", t1 - t0, writes, reads }' "$3") || return 1
  jq -n --slurpfile before "$1" --slurpfile after "$2" --slurpfile kinds "$4" --slurpfile walstats "$5" --argjson requests "$requests" \
    --arg run "$run" --arg side "$side" --arg head "$head_commit" --arg base "$base_commit" --arg dispatch "$dispatch_commit" --arg postgres "$pg" \
    --arg cpu_requested "${ISSUE_LIST_CPU_REQUESTED:-}" --arg cpu_limit "$cpus" --arg runtime "$(uname -sr)" "$heap_only_lsn"'
    def per($n): if $n > 0 then . / $n else null end;
    # table(f; g): the table whose counters f and indexes g give in a snapshot: its updates, its
    # heap-only updates and their share, its autovacuum and autoanalyze runs and their time in ms,
    # its heap, its indexes and each index in bytes at the first snapshot and at the second, and
    # the definition of each index at the second, else at the first (null for a snapshot taken
    # before the snapshot read definitions); null where a snapshot has no such table.
    def table(f; g):
      ($before[0] | f) as $b | ($after[0] | f) as $a
      | if $b == null or $a == null then null else
          ($a.n_tup_upd - $b.n_tup_upd) as $updates
          | ($a.n_tup_hot_upd - $b.n_tup_hot_upd) as $hot
          | [($before[0], $after[0]) | g // [] | map({key: .name, value: .bytes}) | from_entries] as [$ib, $ia]
          | [($before[0], $after[0]) | g // [] | map({key: .name, value: .definition}) | from_entries] as [$db, $da]
          | {updates: $updates, hot_updates: $hot, hot_share: ($hot | per($updates)),
             newpage_updates: (($a.n_tup_newpage_upd // 0) - ($b.n_tup_newpage_upd // 0)),
             autovacuum_runs: ($a.autovacuum_count - $b.autovacuum_count), autoanalyze_runs: ($a.autoanalyze_count - $b.autoanalyze_count),
             autovacuum_ms: ($a.total_autovacuum_time - $b.total_autovacuum_time),
             autoanalyze_ms: ($a.total_autoanalyze_time - $b.total_autoanalyze_time),
             heap_bytes: [$b.heap_bytes, $a.heap_bytes], indexes_bytes: [$b.indexes_bytes, $a.indexes_bytes],
             indexes: ([($ib, $ia) | keys[]] | unique | map({key: ., value: [$ib[.], $ia[.]]}) | from_entries),
             index_definitions: ([($ib, $ia) | keys[]] | unique | map({key: ., value: ($da[.] // $db[.])}) | from_entries)}
        end;
    $before[0] as $b | $after[0] as $a
    | (($a.wal_lsn | lsn) - ($b.wal_lsn | lsn)) as $wal_bytes
    | ($a.wal.wal_records - $b.wal.wal_records) as $records
    | {run: $run, side: $side, head_commit: $head, base_commit: $base, dispatch_commit: $dispatch, postgres: $postgres,
       cpus: {requested: ($cpu_requested | tonumber? // $cpu_requested), limit: ($cpu_limit | tonumber? // $cpu_limit)},
       runtime: $runtime, snapshots: [$b.at, $a.at]}
      + $requests
      + {wal: {from_lsn: $b.wal_lsn, to_lsn: $a.wal_lsn,
               bytes: $wal_bytes, records: $records, full_page_images: ($a.wal.wal_fpi - $b.wal.wal_fpi),
               bytes_per_write_request: ($wal_bytes | per($requests.write_requests)),
               records_per_write_request: ($records | per($requests.write_requests)),
               by_resource_manager: ($walstats[0].by_resource_manager // null),
               by_record_type: ($walstats[0].by_record_type // null)},
         issues: table(.issues; .indexes),
         issue_last_event: table(.issue_last_event; .issue_last_event_indexes),
         kinds: $kinds[0]}'
}

# heap_only_formats: the jq definitions heap_only_tables and heap_only_judge write their numbers
# with: num a count or a size in bytes with its thousands marked, dec2 two decimals, pct a share as
# a percentage, mib and kib a size in MiB and in KiB, pair(f) a [first snapshot, second] pair; each
# "-" for null, a table or an index the run has not.
# shellcheck disable=SC2016 # jq's definitions, whose $-words are its own
heap_only_formats='
  def group: if length <= 3 then . else (.[0:-3] | group) + "," + .[-3:] end;
  def num: if . == null then "-" elif . < 0 then "-" + (-. | num) else round | tostring | group end;
  def dec2: if . == null then "-" elif . < 0 then "-" + (-. | dec2) else (. * 100 | round) as $c
    | "\($c / 100 | floor | num).\($c % 100 | tostring | if length < 2 then "0" + . else . end)" end;
  def pct: if . == null then "-" else (. * 100 | dec2) + "%" end;
  def mib: if . == null then "-" else (. / 1048576 * 10 | round) as $t | "\($t / 10 | floor | num).\($t % 10) MiB" end;
  def kib: if . == null then "-" else . / 1024 | num end;
  def pair(f): if . == null then "-" else "\(.[0] | f) / \(.[1] | f)" end;'

# heap_only_walstats: the jq definitions heap_only_tables and heap_only_judge read the records by
# resource manager and by record type with (pg_walinspect's pg_get_wal_stats, in heap-only.json's
# wal_stats of each phase of the kinds phase and the step's wal.by_record_type), the records by
# relation (pg_get_wal_block_info, each phase's by_relation) and the row counts of each phase.
# own_manager says a resource manager is one of Heap, Btree and Transaction, a population the
# report totals for each kind. The names own and own_per_write describe that selection only;
# they do not attribute records to an API operation or emitting process. Heap2 also includes
# on-access pruning and multi-insert. The mixed window reports every manager and record type
# without such attribution. relation_label names a row of by_relation: a relation the measured
# database resolved by its name (an index with its table, a TOAST table or its index by its
# table), any other by its tablespace/database/relfilenode, as pg_waldump writes them.
# changed_per_write and cold_per_write are the two row counts per write of the kinds terms: the
# inserts plus updates of issues, and its updates that were not heap-only; null for a phase without
# a count (the quiet window, or a run before the counts were read).
# shellcheck disable=SC2016 # jq's definitions, whose $-words are its own
heap_only_walstats='
  def own_manager: . == "Heap" or . == "Btree" or . == "Transaction";
  def own: if . == null then null else [.[] | select(.resource_manager | own_manager) | .count] | add // 0 end;
  def manager($m): if . == null then null else [.[] | select(.resource_manager == $m) | .count] | add // 0 end;
  def others_cell: if . == null then "-"
    else [.[] | select((.resource_manager | own_manager | not) and .count > 0) | "\(.resource_manager) \(.count | num)"]
      | if . == [] then "none" else join(", ") end end;
  def own_per_write($p; $q): (($p.wal_stats | own) - ($q.wal_stats | own) / $q.span_s * $p.span_s) / $p.writes;
  def typed($own): if . == null then null else [.[] | select(.record_type | split("/")[0] | own_manager == $own) | .count] | add // 0 end;
  def typed_own: typed(true);
  def typed_others: typed(false);
  def relation_id: "\(.reltablespace)/\(.reldatabase)/\(.relfilenode)";
  def relation_label: if .relation == null then "unresolved rel \(relation_id)\(if .database == null then "" else " in `\(.database)`" end)"
    elif .relkind == "t" then "`\(.table)` (TOAST)"
    elif .relkind == "i" and (.relation | startswith("pg_toast.")) then "`\(.table)` (TOAST index)"
    elif .relkind == "i" then "`\(.relation)` of `\(.table)`"
    else "`\(.relation)`" end;
  def changed_per_write: if .issues_inserts == null or .issues_updates == null or .writes == null then null
    else (.issues_inserts + .issues_updates) / .writes end;
  def cold_per_write: if .issues_updates == null or .issues_hot_updates == null or .writes == null then null
    else (.issues_updates - .issues_hot_updates) / .writes end;'

# Resource-manager membership is not process attribution. The mixed window and the separate kinds
# ranges include any background WAL emitted during those ranges; measured maintenance counters
# are reported beside the WAL counts, not used to assign records to maintenance processes.
heap_only_tables() {
  jq -r --arg kinds "${kinds[*]}" "$heap_only_formats$heap_only_walstats"'
    "| run | side | Dispatch built at | PostgreSQL | CPU request / limit | kernel | first snapshot | span |",
    "| --- | --- | --- | --- | --- | --- | --- | --- |",
    (.[] | "| \(.run) | \(.side) | \(.dispatch_commit[0:12]) | \(.postgres) | \(.cpus.requested) / \(.cpus.limit) | \(.runtime) | \(.snapshots[0]) | \(.span_s | dec2) s |"),
    "",
    "| run | write requests | read requests | updates of `issues` | HOT updates | HOT share | WAL bytes | WAL bytes per write request | WAL records | WAL records per write request | full-page images |",
    "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
    (.[] | "| \(.run) | \(.write_requests | num) | \(.read_requests | num) | \(.issues.updates | num) | \(.issues.hot_updates | num) | \(.issues.hot_share | pct) | \(.wal.bytes | num) | \(.wal.bytes_per_write_request | num) | \(.wal.records | num) | \(.wal.records_per_write_request | dec2) | \(.wal.full_page_images | num) |"),
    "",
    "The mixed window includes workload and background writes in the exact LSN range shown below. WAL records are the pg_stat_wal delta; resource-manager and record-type counts come from pg_get_wal_stats. Measured autovacuum and autoanalyze counts and time on `issues` are independent observations, not an attribution of WAL records. Without pg_walinspect, the breakdown is unavailable:",
    "",
    "| run | WAL records | Heap + Btree + Transaction records | remaining manager records | autovacuum runs of `issues` | autoanalyze runs of `issues` | autovacuum time of `issues` | autoanalyze time of `issues` |",
    "| --- | --- | --- | --- | --- | --- | --- | --- |",
    (.[] | "| \(.run) | \(.wal.records | num) | \(.wal.by_record_type | typed_own | num) | \(.wal.by_record_type | typed_others | num) | \(.issues.autovacuum_runs | num) | \(.issues.autoanalyze_runs | num) | \(.issues.autovacuum_ms | dec2) ms | \(.issues.autoanalyze_ms | dec2) ms |"),
    "",
    "| run | from_lsn | to_lsn |",
    "| --- | --- | --- |",
    (.[] | "| \(.run) | \(.wal.from_lsn) | \(.wal.to_lsn) |"),
    "",
    "Mixed-window resource-manager counts, including workload and background writes:",
    "",
    "| resource manager | \(map(.run) | join(" | ")) |",
    "| --- |\(map(" --- |") | join(""))",
    (. as $runs | [.[] | .wal.by_resource_manager // [] | .[].resource_manager] | unique[] as $manager
      | "| `\($manager)` | \([$runs[] | .wal.by_resource_manager | if . == null then "-" else [.[] | select(.resource_manager == $manager) | .count] | add // 0 | num end] | join(" | ")) |"),
    "",
    "Mixed-window record-type counts, including workload and background writes:",
    "",
    "| record type | \(map(.run) | join(" | ")) |",
    "| --- |\(map(" --- |") | join(""))",
    (. as $runs | [.[] | .wal.by_record_type // [] | .[].record_type] | unique[] as $type
      | "| `\($type)` | \([$runs[] | .wal.by_record_type | if . == null then "-" else [.[] | select(.record_type == $type) | .count] | add // 0 | num end] | join(" | ")) |"),
    "",
    "| run | `issues` heap, before / after | its indexes, before / after | updates of `issue_last_event` | HOT updates | HOT share | `issue_last_event` heap, before / after | its indexes, before / after |",
    "| --- | --- | --- | --- | --- | --- | --- | --- |",
    (.[] | "| \(.run) | \(.issues.heap_bytes | pair(mib)) | \(.issues.indexes_bytes | pair(mib)) | \(.issue_last_event.updates | num) | \(.issue_last_event.hot_updates | num) | \(.issue_last_event.hot_share | pct) | \(.issue_last_event.heap_bytes | pair(mib)) | \(.issue_last_event.indexes_bytes | pair(mib)) |"),
    "",
    "Each index, in KiB, at the first snapshot and at the second:",
    "",
    "| index | \(map(.run) | join(" | ")) |",
    "| --- |\(map(" --- |") | join(""))",
    (. as $runs
      | [.[] | ((.issues.indexes // {}) | keys[] | {table: "issues", index: .}), ((.issue_last_event.indexes // {}) | keys[] | {table: "issue_last_event", index: .})]
      | unique_by([.table != "issues", .index])[] as $x
      | "| `\($x.index)` of `\($x.table)` | \([$runs[] | .[$x.table].indexes[$x.index] | pair(kib)] | join(" | ")) |"),
    "",
    "Each index definition (pg_get_indexdef at the second snapshot, else at the first; - for a snapshot that read none), with the runs that have it:",
    "",
    "| index | definition | runs |",
    "| --- | --- | --- |",
    ([.[] | .run as $r | ("issues", "issue_last_event") as $t | (.[$t].index_definitions // {}) | to_entries[]
        | {table: $t, index: .key, definition: .value, run: $r}]
      | group_by([.table != "issues", .index, .definition])[]
      | "| `\(.[0].index)` of `\(.[0].table)` | \(if .[0].definition == null then "-" else "`\(.[0].definition | gsub("\\s+"; " ") | gsub("\\|"; "\\|"))`" end) | \(map(.run) | join(", ")) |"),
    "",
    "The quiet gate before the kinds phase: a reading at each interval until no row of issues, issue_last_event or events was inserted, updated or deleted over its last span, beside the WAL records of the cluster in that span (- for a run whose gate read no rows):",
    "",
    "| run | interval | readings | waited | last span | rows changed in it | its WAL records | a second |",
    "| --- | --- | --- | --- | --- | --- | --- | --- |",
    (.[] | .run as $run | .kinds.gate | select(. != null)
      | "| \($run) | \(.every_s | num) s | \(.readings | num) | \(.waited_s | dec2) s | \(.last_span.span_s | dec2) s | \(.last_span.moved | if . == null then "-" elif . == "" then "none" else . end) | \(.last_span.records | num) | \(.last_span.records_per_s | dec2) |"),
    "",
    "The kinds phase, after the load: the quiet window, with no request, and then each kind of write alone, each with the rows of every run together; for each write, its WAL raw / corrected (less the rate of the quiet window over the span of the kind), beside the WAL records a second of the cluster in the quiet window, the rate the correction takes off:",
    "",
    "| run | kind | request | writes | answers | span | WAL records | records per write | full-page images per write | WAL bytes per write | WAL records a second in the quiet window |",
    "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
    (. as $runs | ("quiet", ($kinds | split(" ")[])) as $kind | $runs[] | .run as $run | .kinds | select(. != null)
      | if $kind == "quiet" then
          "| \($run) | quiet | - | - | - | \(.quiet.span_s | dec2) s | \(.quiet.records | num) | - | \(.quiet.full_page_images | num) in all | \(.quiet.bytes | num) in all | \(.quiet.quiet_records_per_s | dec2) |"
        else .[$kind]
          | "| \($run) | \($kind) | `\(.request)` | \(.writes | num) | \(.answers | to_entries | map("\(.value) \(.key)") | join(", ")) | \(.span_s | dec2) s | \(.wal.records | num) | \(.per_write.records | dec2) / \(.corrected_per_write.records | dec2) | \(.per_write.full_page_images | dec2) / \(.corrected_per_write.full_page_images | dec2) | \(.per_write.bytes | num) / \(.corrected_per_write.bytes | num) | \(.quiet_records_per_s | dec2) |"
        end),
    "",
    "Separate kinds-phase resource-manager counts, reported and judged by no term: Heap, Btree and Transaction, raw and per operation less the same population at the quiet-window rate, and the remaining managers; membership does not identify autovacuum or analyze. The next table gives measured maintenance counters and time on issues beside each range and operation count:",
    "",
    "| run | phase | Heap | Btree | Transaction | Heap + Btree + Transaction | per operation, raw / less the quiet window | remaining manager records | autovacuum runs of `issues` | autoanalyze runs of `issues` |",
    "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
    (. as $runs | ("quiet", ($kinds | split(" ")[])) as $kind | $runs[] | .run as $run | .kinds | select(. != null) | . as $k | .[$kind] as $p
      | ($p.wal_stats) as $s
      | "| \($run) | \($kind) | \($s | manager("Heap") | num) | \($s | manager("Btree") | num) | \($s | manager("Transaction") | num) | \($s | own | num) | \(if $kind == "quiet" or $s == null then "-" else "\(($s | own) / $p.writes | dec2) / \(own_per_write($p; $k.quiet) | dec2)" end) | \(if $s != null then $s | others_cell elif $k.walinspect == true then "not read" else "no pg_walinspect: autovacuum off on \($k.autovacuum_off | join(", "))" end) | \($p.issues_autovacuum | num) | \($p.issues_autoanalyze | num) |"),
    "",
    "Each phase of the kinds phase: its exact LSN range, its operations, and the measured autovacuum and autoanalyze count and time deltas of `issues` and of `issue_last_event` (- where the build has no such table), each read once the request loop of that kind stopped and its row counts no longer moved:",
    "",
    "| run | phase | from_lsn | to_lsn | operations | autovacuum runs of `issues` | autoanalyze runs of `issues` | autovacuum time of `issues` | autoanalyze time of `issues` | autovacuum runs of `issue_last_event` | autoanalyze runs of `issue_last_event` | autovacuum time of `issue_last_event` | autoanalyze time of `issue_last_event` |",
    "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
    (. as $runs | ("quiet", ($kinds | split(" ")[])) as $phase | $runs[] | .run as $run | .kinds[$phase] | select(. != null)
      | .issue_last_event_maintenance as $e
      | "| \($run) | \($phase) | \(.from_lsn // "-") | \(.to_lsn // "-") | \(.writes // 0 | num) | \(.issues_autovacuum | num) | \(.issues_autoanalyze | num) | \(.issues_autovacuum_ms | dec2) ms | \(.issues_autoanalyze_ms | dec2) ms | \($e.autovacuum_runs | num) | \($e.autoanalyze_runs | num) | \($e.autovacuum_ms | dec2) | \($e.autoanalyze_ms | dec2) |"),
    "",
    "The separate append phase: its exact LSN range, its appends, and the updates and HOT updates of `issues` per append in that range (pg_stat_user_tables):",
    "",
    "| run | from_lsn | to_lsn | appends | updates of `issues` per append | HOT updates of `issues` per append |",
    "| --- | --- | --- | --- | --- | --- |",
    (.[] | .run as $run | .kinds.append | select(. != null)
      | "| \($run) | \(.from_lsn // "-") | \(.to_lsn // "-") | \(.writes | num) | \(.issues_updates_per_append | dec2) | \(.issues_hot_updates_per_append | dec2) |"),
    "",
    "Each phase of the kinds phase: the rows of `issues`, of `issue_last_event` and of `events` that it inserted, updated and HOT-updated (n_tup_ins, n_tup_upd and n_tup_hot_upd of pg_stat_user_tables, read before its first write and at least 10 s after its last, and again, the two readings equal), with the counts per operation of the terms: the inserts plus updates of `issues` for every kind and its non-HOT updates for the append and the create (- where the build has no such table, or for a run that read no such count):",
    "",
    "| run | phase | operations | inserts of `issues` | updates of `issues` | HOT updates of `issues` | inserts plus updates of `issues` per operation | non-HOT updates of `issues` per operation | inserts of `issue_last_event` | updates of `issue_last_event` | HOT updates of `issue_last_event` | inserts of `events` |",
    "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
    (. as $runs | ("quiet", ($kinds | split(" ")[])) as $phase | $runs[] | .run as $run | .kinds[$phase] | select(. != null)
      | .issue_last_event_rows as $e
      | "| \($run) | \($phase) | \(.writes | num) | \(.issues_inserts | num) | \(.issues_updates | num) | \(.issues_hot_updates | num) | \(changed_per_write | dec2) | \(cold_per_write | dec2) | \($e.inserts | num) | \($e.updates | num) | \($e.hot_updates | num) | \(.events_inserts | num) |"),
    "",
    "Each phase of the kinds phase by record type over its LSN range, and per operation of its kind, any background writes in it included; reported and judged by no term (- for a run that read no record types of the phase):",
    "",
    "| phase | record type | \(map(.run) | join(" | ")) |",
    "| --- | --- |\(map(" --- |") | join(""))",
    (. as $runs | ("quiet", ($kinds | split(" ")[])) as $p
      | [$runs[] | .kinds[$p].by_record_type // [] | .[].record_type] | unique[] as $type
      | "| \($p) | `\($type)` | \([$runs[] | .kinds[$p] as $k | $k.by_record_type | if . == null then "-"
          else ([.[] | select(.record_type == $type) | .count] | add // 0) as $c
            | if $k.writes == null then $c | num else "\($c | num) / \($c / $k.writes | dec2)" end end] | join(" | ")) |"),
    "",
    "Each phase of the kinds phase by relation (pg_get_wal_block_info over its LSN range): the relations that a record of the range holds a block of, each by its tablespace, database and relfilenode, resolved in the measured database after the kinds phase and before the replication slot that kept its WAL was dropped, and of them those it did not resolve (of another database, or one the database no longer had), which keep those three numbers:",
    "",
    "| run | phase | relations | unresolved relations |",
    "| --- | --- | --- | --- |",
    (. as $runs | ("quiet", ($kinds | split(" ")[])) as $phase | $runs[] | .run as $run | .kinds | select(. != null)
      | .walinspect as $walinspect | .[$phase] | select(. != null) | .by_relation as $b
      | if $b == null then "| \($run) | \($phase) | \(if $walinspect == true then "not read" else "no pg_walinspect" end) | - |"
        else "| \($run) | \($phase) | \([$b[] | relation_id] | unique | length | num) | \([$b[] | select(.relation == null) | relation_id] | unique | length | num) |" end),
    "",
    "Each phase of the kinds phase by relation and record type, and per operation of its kind: the records of its range that hold a block of the relation, each counted once for the relation however many of its blocks it holds (distinct start_lsn); a record with blocks of two relations counts on each, and a record with no block (a commit) on none, which the record-type counts above hold. They are reported and judged by no term, WAL that a write adds without adding rows (rows of other tables, a lock-only upsert) among them: any background write in the range, of any database, is among them too, and no relation or record type names the operation or the process that wrote a record (- for a run that read no relations of the phase):",
    "",
    "| phase | relation | record type | \(map(.run) | join(" | ")) |",
    "| --- | --- | --- |\(map(" --- |") | join(""))",
    (. as $runs | ("quiet", ($kinds | split(" ")[])) as $p
      | [$runs[] | .kinds[$p].by_relation // [] | .[] | {unresolved: (.relation == null), label: relation_label, type: .record_type}]
      | unique_by([.unresolved, .label, .type])[] as $x
      | "| \($p) | \($x.label) | `\($x.type)` | \([$runs[] | .kinds[$p] as $k | $k.by_relation
          | if . == null then "-"
            else ([.[] | select(relation_label == $x.label and .record_type == $x.type) | .records] | add // 0) as $c
              | if $k.writes == null then $c | num else "\($c | num) / \($c / $k.writes | dec2)" end end] | join(" | ")) |")'
}

# heap_only_report: heap-only.json (heap_only_summary, with the kinds phase's kinds.json and the
# step's stats-wal.json where run-step.sh wrote one) and heap-only.md (its tables, after the run's
# commits, its load and how the numbers were read) of the step and the kinds phase, in $out. A step
# whose snapshots are missing, or with no update of issues or no write request between them, ends
# the run.
heap_only_report() {
  local f walstats=/dev/null
  for f in stats-before.json stats-after.json; do
    [ -s "$step/$f" ] || fail "run-step.sh wrote no $f in the step directory with LOADTEST_STATS_SNAPSHOT=1 (step.log)"
  done
  if $kinds_walinspect; then
    walstats=$step/stats-wal.json
    [ -s "$walstats" ] || fail "run-step.sh wrote no stats-wal.json in the step directory, though the step's database has pg_walinspect (step.log)"
  fi
  heap_only_summary "$step/stats-before.json" "$step/stats-after.json" "$step/dispatch.log" "$out/kinds.json" "$walstats" >"$out/heap-only.json" ||
    fail "could not compute heap-only.json from the step's stats snapshots and its dispatch.log"
  jq -e '.issues.updates > 0 and .write_requests > 0' "$out/heap-only.json" >/dev/null ||
    fail "heap-only.json counts no update of issues or no write request between the snapshots, which c-heap-only judges"
  {
    report_head c-heap-only ""
    printf '%s\n\n' "How: run-step.sh issue-lists --probe with LOADTEST_STATS_SNAPSHOT=1 took the first snapshot after its reset, the probe and a vacuum (analyze), and the second after the load once Dispatch stopped. stats-before.json and stats-after.json in step.tgz retain pg_stat_user_tables, relation and index sizes, pg_stat_wal and pg_current_wal_lsn(). The mixed-window report gives the exact snapshot LSN range, total WAL records and all resource-manager and record-type counts from workload and background writes. pg_get_wal_stats reads a replication-slot-retained range into stats-wal.json; it cannot identify an API operation or emitting process. Heap2 also includes on-access pruning and multi-insert. The measured autovacuum and autoanalyze counts and time on issues are reported beside the WAL without attributing records to those processes. Without pg_walinspect the breakdown is unavailable. Write and read requests are the access-log lines between the snapshots; WAL bytes are their LSN difference."
    printf '%s\n\n' "Separate kinds phase (kinds.json, kinds.tgz): Dispatch starts on the database as the load left it. The quiet gate waits until no row of issues, issue_last_event or events is inserted, updated or deleted for ${kinds_gate_span_s} s (at most ${kinds_gate_limit_s} s), and the ${kinds_quiet_s} s quiet window follows, whose WAL records a second each kind reports beside its correction. Each of append, create, status and rank then makes ${kind_writes} API operations as $kinds_person. The report gives every kind's operation count and exact LSN range, all resource-manager counts, and measured autovacuum/autoanalyze count and time deltas for issues and issue_last_event. Each after-reading follows the stopped request loop and its ${kinds_flush_s} s flush pause, and is read again every ${kinds_rows_every_s} s until two readings in a row hold the same inserts, updates and HOT updates of issues and issue_last_event and inserts of events (at most ${kinds_rows_limit_s} s). Those row counts, per operation, are the kinds terms, and the judge takes them only where the last two readings are equal. The separate append range also reports record-type counts and issues updates and HOT updates per append. No term judges WAL: the Heap/Btree/Transaction totals, the quiet-window correction, the other managers and the records by record type and by relation are reported, not attributed to maintenance processes. $(if $kinds_walinspect; then echo "pg_walinspect reads the slot-retained WAL ranges: pg_get_wal_stats by resource manager and record type, and pg_get_wal_block_info by relation and record type, each record once per relation it holds a block of, the relations resolved in the measured database before the slot was dropped and any other kept by tablespace, database and relfilenode."; else echo "Without pg_walinspect, autovacuum is off on $(jq -r '.kinds.autovacuum_off | join(" and ")' "$out/heap-only.json"), the report gives each kind's whole WAL records, and no records by relation are read."; fi)"
    jq -s . "$out/heap-only.json" | heap_only_tables
  } >"$out/heap-only.md"
}

run_heap_only() {
  load_setup routes-INFRA-7548.txt production
  export LOADTEST_STATS_SNAPSHOT=1
  load_step
  heap_only_kinds
  heap_only_report
  upload "$out/heap-only.json" "$out/heap-only.md"
  printf '\n========== heap-only.md ==========\n' >&2
  cat -- "$out/heap-only.md" >&2
  finish 0
}

# heap_only_judge RUN RUN RUN RUN: c-heap-only's verdict (the header) over the heap-only.json of two
# base runs and then two head runs, read from ISSUE_LIST_BUCKET with gcloud storage cat: the four
# runs' tables (heap_only_tables); a line for each term, with what the base runs give and each head
# run's value against it; and the last line, `heap-only-judge: pass` (status 0) or
# `heap-only-judge: fail:` and each term that fails with its head runs (status 1). The terms are
# c-heap-only's (a) to (d): the HOT share, the sizes, the indexes of issues, and the row counts per
# write of each kind of the kinds phase, which need no pg_walinspect. No term judges WAL: each
# kind's records by resource manager, record type and relation, the measured maintenance counters
# and the mixed-window breakdown are reported only. Runs it cannot read or judge are refused
# (status 2): one run given twice, since the terms compare two runs of each side; a run whose side
# is not its place's; two base runs that name two dispatch_commits, two head runs that do, head runs
# that name the base runs' or a run that names none, since the terms compare one build with
# another; a run with no write request or no update of issues, a run without the kinds phase (no
# kinds object, as in any run before the phase), a run without the row counts of a kind (any run
# before those readings), a kind whose counts were not read at least 10 s after its driver stopped
# and again with the two readings equal, a head run whose snapshots hold no definition of an index
# the base lacks, and a run with no size at its first snapshot of the heap of issues, a base run
# with none of an index of issues the base has and a head run with none of such an index it has,
# which term (b) would read as 0. A head run that lacks an index of the base fails term (c), and
# term (b) does not judge that index in it.
heap_only_judge() {
  local r doc runs="" unjudged verdict dup
  if (($# != 4)); then
    printf 'issue-list-run: heap-only-judge takes four runs, two at the base and then two at the head, and was given %s\n' "$#" >&2
    return 2
  fi
  dup=$(printf '%s\n' "$@" | sort | uniq -d)
  if [ -n "$dup" ]; then
    while IFS= read -r r; do
      printf 'issue-list-run: heap-only-judge: the run %s is given more than once, and the terms compare four different runs, two at the base and then two at the head\n' "$r" >&2
    done <<<"$dup"
    return 2
  fi
  if [[ ! ${ISSUE_LIST_BUCKET:-} =~ $bucket_re ]]; then
    printf "issue-list-run: heap-only-judge: ISSUE_LIST_BUCKET='%s' is not the gs://<bucket>/<prefix> the runs are under\n" "${ISSUE_LIST_BUCKET:-}" >&2
    return 2
  fi
  for r in "$@"; do
    if [[ ! $r =~ $run_re ]]; then
      printf "issue-list-run: heap-only-judge: the run '%s' may hold only letters, digits, '.', '_' and '-'\n" "$r" >&2
      return 2
    fi
    doc=$(gcloud storage cat "$ISSUE_LIST_BUCKET/$r/heap-only.json") || {
      printf 'issue-list-run: heap-only-judge: could not read %s\n' "$ISSUE_LIST_BUCKET/$r/heap-only.json" >&2
      return 2
    }
    runs+=$doc$'\n'
  done
  runs=$(jq -c -s . <<<"$runs") || {
    printf 'issue-list-run: heap-only-judge: the four heap-only.json are not each one JSON object\n' >&2
    return 2
  }
  unjudged=$(jq -r '[to_entries[] | (if .key < 2 then "base" else "head" end) as $place | select(.value.side != $place)
      | "\(.value.run) is a run of the \(.value.side), given in the place of a \($place) run"] | join("; ")' <<<"$runs")
  if [ -n "$unjudged" ]; then
    printf 'issue-list-run: heap-only-judge: %s; give two base runs and then two head runs\n' "$unjudged" >&2
    return 2
  fi
  unjudged=$(jq -r 'map(.dispatch_commit) as [$b1, $b2, $h1, $h2]
    | if any(.[]; (.dispatch_commit | type) != "string" or .dispatch_commit == "") then "\(map(select((.dispatch_commit | type) != "string" or .dispatch_commit == "") | .run) | join(" and ")) name no dispatch_commit"
      elif $b1 != $b2 then "the two base runs name the dispatch_commit \($b1) and \($b2), and must name one"
      elif $h1 != $h2 then "the two head runs name the dispatch_commit \($h1) and \($h2), and must name one"
      elif $h1 == $b1 then "the head runs name the base runs'"'"' dispatch_commit \($b1), and must name another"
      else empty end' <<<"$runs")
  if [ -n "$unjudged" ]; then
    printf 'issue-list-run: heap-only-judge: %s, as the terms compare the base'"'"'s build with the head'"'"'s\n' "$unjudged" >&2
    return 2
  fi
  unjudged=$(jq -r '.[] | select((.issues.updates // 0) <= 0 or (.write_requests // 0) <= 0) | .run' <<<"$runs")
  if [ -n "$unjudged" ]; then
    printf 'issue-list-run: heap-only-judge: no update of issues or no write request to judge in %s\n' "$(paste -sd ' ' <<<"$unjudged")" >&2
    return 2
  fi
  unjudged=$(jq -r '.[] | select(.kinds == null) | .run' <<<"$runs")
  if [ -n "$unjudged" ]; then
    printf 'issue-list-run: heap-only-judge: no kinds phase to judge in %s: its heap-only.json holds no kinds object, as a heap-only run before the kinds phase wrote none; run it again at a tree with the phase\n' \
      "$(paste -sd ' ' <<<"$unjudged")" >&2
    return 2
  fi
  unjudged=$(jq -r --arg kinds "${kinds[*]}" '[.[] | . as $run | ($kinds | split(" "))[] as $k | $run.kinds[$k] as $p
      | select(any($p.writes, $p.issues_inserts, $p.issues_updates, $p.issues_hot_updates, $p.events_inserts; type != "number")
          or $p.writes <= 0 or ($run.issue_last_event != null and ($p.issue_last_event_rows | type) != "object"))
      | "\($run.run) \($k)"] | join(", ")' <<<"$runs")
  if [ -n "$unjudged" ]; then
    printf 'issue-list-run: heap-only-judge: no row counts of issues, issue_last_event and events in %s, which the kinds terms read (pg_stat_user_tables after each kind), as a heap-only run before those readings wrote none; run it again at a tree that reads them\n' "$unjudged" >&2
    return 2
  fi
  unjudged=$(jq -r --arg kinds "${kinds[*]}" '[.[] | .run as $r | .kinds as $k | ($kinds | split(" "))[] as $kind | $k[$kind].row_readings as $two
      | select(($two | type) != "array" or ($two | length) != 2 or ($two[0].after_stop_s // 0) < 10
          or ($two[0] | del(.at, .after_stop_s)) != ($two[1] | del(.at, .after_stop_s)))
      | "\($r) \($kind)"] | join(", ")' <<<"$runs")
  if [ -n "$unjudged" ]; then
    printf 'issue-list-run: heap-only-judge: the row counts of %s were not read at least 10 s after the driver of the kind stopped and again with the two readings equal (row_readings of its kind, kinds/after.jsonl); run it again\n' "$unjudged" >&2
    return 2
  fi
  unjudged=$(jq -r '([.[0:2][] | .issues.indexes // {} | keys[]] | unique) as $based
    | [.[2:4][] | .run as $r | .issues as $t | ($t.indexes // {}) | keys[]
       | select(. as $i | any($based[]; . == $i) | not) | select($t.index_definitions[.] == null) | "\($r): \(.)"] | join(", ")' <<<"$runs")
  if [ -n "$unjudged" ]; then
    printf 'issue-list-run: heap-only-judge: no definition of an index of issues that the base lacks, whose columns the judge reads, in %s (its snapshots were taken before run-step.sh read pg_get_indexdef)\n' "$unjudged" >&2
    return 2
  fi
  unjudged=$(jq -r '([.[0:2][] | .issues.indexes // {} | keys[]] | unique) as $based
    | [to_entries[] | .key as $place | .value.run as $r | .value.issues as $t
       | (select(($t.heap_bytes[0]? | type) != "number") | "\($r)'"'"'s heap of issues"),
         ($based[] as $i | select($place < 2 or ($t.indexes // {} | has($i))) | select(($t.indexes[$i][0]? | type) != "number")
           | "\($r)'"'"'s index \($i) of issues")] | join(", ")' <<<"$runs")
  if [ -n "$unjudged" ]; then
    printf 'issue-list-run: heap-only-judge: no size at the first snapshot of %s, which term (b) judges\n' "$unjudged" >&2
    return 2
  fi
  heap_only_tables <<<"$runs"
  printf '\n'
  verdict=$(jq -r --arg kinds "${kinds[*]}" --arg columns "$heap_only_append_columns" --arg added "$heap_only_added_indexes" "$heap_only_formats$heap_only_walstats"'
    .[0:2] as $base | .[2:4] as $head
    | ($columns | split(" ")) as $columns
    | ($added | split(" ")) as $added
    | ([$base[] | .issues.indexes // {} | keys[]] | unique) as $based
    # spread(f): the values of f in the two base runs, the lower, the higher and their difference.
    | def spread(f): [$base[] | f] as $v
        | {values: $v, low: ($v | min), high: ($v | max), diff: ($v[0] - $v[1] | if . < 0 then -. else . end)};
    # size(name; f): the term of a size at the first snapshot: at most the larger base value plus
    # the larger of the difference of the two base values and one 8 KiB page (8,192 bytes), since
    # a relation grows by whole pages and two equal base runs would otherwise allow a head not one
    # page more. Every base run holds the size, and so does every head run that has the relation
    # (the refusal above); a head run without an index of the base is not judged here, since (c)
    # fails it.
    def size($name; f): spread(f) as $s | ([$s.diff, 8192] | max) as $allow | ($s.high + $allow) as $bound
      | {name: $name,
         said: "the base runs \($s.values | map(num + " bytes") | join(" and ")), so at most \($bound | num) bytes, the larger base value plus \(if $s.diff >= 8192 then "the difference of the two, \($allow | num) bytes, which is at least one 8 KiB page" else "one 8 KiB page, 8,192 bytes, as the difference of the two, \($s.diff | num) bytes, is less" end)",
         heads: [$head[] | select(f != null) | {run, value: ((f | num) + " bytes"), pass: (f <= $bound)}]};
    # lacked: the indexes of issues of the run on its input that no base run has.
    def lacked: [(.issues.indexes // {}) | keys[] | select(. as $i | any($based[]; . == $i) | not)];
    # named($d): the columns of the append that the index definition $d names after its USING (its
    # keys, expressions, INCLUDE and predicate, not its name).
    def named($d): ($d | sub("^.*? USING "; "")) as $body | [$columns[] | . as $c | select($body | test("\\b" + $c + "\\b"))];
    # rows(name; f): a row-count term of (d): the value of f, a count per write, at most the higher
    # base value plus the larger of the two base values difference and 0.5, since a wrong head adds
    # about one row to each write it affects.
    def rows($name; f): spread(f) as $s | ([$s.diff, 0.5] | max) as $allow | ($s.high + $allow) as $bound
      | {name: $name,
         said: "pg_stat_user_tables read at least 10 s after the driver of the kind stopped and again, the two readings equal; the base runs \($s.values | map(dec2) | join(" and ")), so at most \($bound | dec2), the higher base value plus \(if $s.diff >= 0.5 then "the difference of the two, \($allow | dec2)" else "0.5, as the difference of the two, \($s.diff | dec2), is less" end)",
         heads: [$head[] | {run, value: (f | dec2), pass: (f <= $bound)}]};
    # (a) The HOT share passes within the spread of the base runs, above it, or below the lower base
    # share by at most 0.02 percentage point: six base runs spanned 0.0115 point, and the widest of
    # their 225 pairings needs 0.0084 (INFRA-7172 review of Verification v45).
    ([(spread(.issues.hot_share) as $s | ($s.low - 0.0002) as $bound
        | {name: "the HOT share of issues updates", said: "the base runs \($s.values | map(pct) | join(" and ")), so at least \($bound | pct), the lower base share less 0.02 percentage point",
           heads: [$head[] | {run, value: (.issues.hot_share | pct), pass: (.issues.hot_share >= $bound)}]}),
      # (b) The heap of issues and each index of issues that the base has.
      size("the heap of issues at the first snapshot"; .issues.heap_bytes[0]),
      ($based[] as $i | size("the index \($i) of issues at the first snapshot"; .issues.indexes[$i][0])),
      # (c) The indexes of issues are the base runs and the two that the list order of R7 needs, and
      # no other: with them, (1) and (2) of (d) bound every index entry of issues. Each added index
      # is reported at both snapshots and names no column that the append writes.
      (($based + $added | unique) as $want
        | {name: "the indexes of issues: those of the base and \($added | join(" and ")), and no other",
           said: "the base runs have \($based | join(", ")), and the list order of R7 needs \($added | join(" and "))",
           heads: [$head[] | ((.issues.indexes // {}) | keys) as $have | ($have - $want) as $more | ($want - $have) as $less
             | {run, value: "has \($have | join(", "))\(if $more == [] then "" else "; adds \($more | join(", "))" end)\(if $less == [] then "" else "; lacks \($less | join(", "))" end)",
                pass: ($more == [] and $less == [])}]}),
      (([$head[] | lacked[]] | unique)[] as $i
        | {name: "the index \($i) of issues, which the base lacks",
           said: "not judged on its size, and it may name none of the columns the append writes (\($columns | join(", ")))",
           heads: [$head[] | select(.issues.indexes[$i] != null) | .issues.index_definitions[$i] as $d | named($d) as $n
             | {run, value: "(\(.issues.indexes[$i] | pair(kib)) KiB at the two snapshots; \($d | gsub("\\s+"; " "))) names \(if $n == [] then "none of them" else $n | join(", ") end)",
                pass: ($n == [])}]}),
      # (d) Per write in the range of each kind: (1) the inserts plus updates of issues, for every
      # kind; (2) its updates that are not heap-only, for the append and the create alone, since a
      # status write updates issues off the heap-only path at both sides, which (1) holds, and the
      # second update of a rank write is heap-only only where its page has room; and (3) the
      # inserts plus updates of issue_last_event at most the inserts of events in the range, since
      # each event upserts at most one row of it.
      (($kinds | split(" "))[] as $k
        | rows("the inserts plus updates of issues per \($k) write"; .kinds[$k] | changed_per_write),
          (select($k == "append" or $k == "create") | rows("the updates of issues that are not heap-only per \($k) write"; .kinds[$k] | cold_per_write)),
          {name: "the inserts plus updates of issue_last_event in the \($k) range, at most the inserts of events",
           said: "pg_stat_user_tables read as above, since each event upserts at most one row of issue_last_event",
           heads: [$head[] | .kinds[$k] as $p | $p.issue_last_event_rows as $e
             | if $e == null then {run, value: "has no issue_last_event (\($p.events_inserts | num) inserts of events)", pass: true}
               else ($e.inserts + $e.updates) as $n
                 | {run, value: "\($n | num) (\($e.inserts | num) inserts and \($e.updates | num) updates) against at most \($p.events_inserts | num) inserts of events",
                    pass: ($n <= $p.events_inserts)} end]})]
     | (.[] | "heap-only-judge: \(.name): \(.said); \(.heads | map("\(.run) \(.value) \(if .pass then "passes" else "fails" end)") | join(", "))"),
       ([.[] | select(any(.heads[]; .pass | not)) | "\(.name) (\([.heads[] | select(.pass | not) | .run] | join(", ")))"] as $failed
        | if $failed == [] then "heap-only-judge: pass" else "heap-only-judge: fail: \($failed | join("; "))" end))' <<<"$runs") || {
    printf 'issue-list-run: heap-only-judge: jq could not judge the four runs\n' >&2
    return 2
  }
  printf '%s\n' "$verdict"
  [ "${verdict##*$'\n'}" = "heap-only-judge: pass" ] || return 1
}

# ---- main --------------------------------------------------------------------------------------

mode=${1:-}
case $mode in
  help | -h | --help)
    usage
    exit 0
    ;;
  render)
    shift
    render "$@"
    exit
    ;;
  heap-only-judge)
    shift
    heap_only_judge "$@"
    exit
    ;;
  v2-start-state)
    shift
    v2_start_state "$@"
    exit
    ;;
  load | heap-only | v2-explain | v2-tenfold | check-stream | v1-same | lint-counts) ;;
  *)
    printf 'issue-list-run: the mode %q is none of load, heap-only, v2-explain, v2-tenfold, check-stream, v1-same, lint-counts, render, heap-only-judge, v2-start-state and help\n\n' "$mode" >&2
    usage >&2
    exit 2
    ;;
esac

trap 'err_line=$LINENO err_cmd=$BASH_COMMAND' ERR
trap on_exit EXIT
# The script is the container's PID 1 (exec bash), which ignores a signal it has no handler for: a
# Spot reclaim's SIGTERM ends it through on_exit, which copies logs.tgz, with 128 + 15, once the
# command it is running returns (bash runs a trap between commands).
trap 'exit 143' TERM INT

head_commit=${ISSUE_LIST_COMMIT:-}
base_commit=${ISSUE_LIST_BASE_COMMIT:-}
side=${ISSUE_LIST_SIDE:-}
run=${ISSUE_LIST_RUN:-}
quality=${ISSUE_LIST_QUALITY_REPORT:-}
v2_start=${ISSUE_LIST_V2_START_STATE:-}
cpus=${ISSUE_LIST_CPUS:-}
work=${ISSUE_LIST_WORK:-/scratch}
# v1-same's go test reads its whole matrix, which outlasts 2 h (render_mode's row has the run that
# measured it), so its default is 3h20m, which one pod's run fits under, inside its deadline, and
# Go's own timeout prints its goroutines before Kubernetes ends the pod.
case $mode in
  v1-same) test_timeout=${ISSUE_LIST_TEST_TIMEOUT:-3h20m} ;;
  *) test_timeout=${ISSUE_LIST_TEST_TIMEOUT:-2h} ;;
esac
events=${ISSUE_LIST_EVENTS:-20.6}
sessions=${ISSUE_LIST_SESSIONS:-1000}
warmup=${ISSUE_LIST_WARMUP:-5m}
# c-heap-only's window is 10 minutes, c-limits' 30.
case $mode in
  heap-only) duration=${ISSUE_LIST_DURATION:-10m} ;;
  *) duration=${ISSUE_LIST_DURATION:-30m} ;;
esac
# heap-only's kinds phase: each kind's writes (the heap-only section, kind_writes).
kind_writes=${ISSUE_LIST_KIND_WRITES:-200}
explain_errors=0

# Everything the run writes is on the claim: Go's caches, the stack's root, the trees, the Job's
# Postgres and gcloud's configuration, so nothing fills the node's disk or the container's own.
export HOME=$work/home TMPDIR=$work/tmp GOCACHE=$work/go-build GOMODCACHE=$work/go-mod CLOUDSDK_CONFIG=$work/gcloud
export GOLANGCI_LINT_CACHE=$work/golangci-cache GOTOOLCHAIN=local
mkdir -p -- "$HOME" "$TMPDIR" "$GOCACHE" "$GOMODCACHE" "$CLOUDSDK_CONFIG" "$GOLANGCI_LINT_CACHE" "$work/out"
out=$work/out
umask 077

[[ $run =~ $run_re ]] || fail "ISSUE_LIST_RUN='$run' may hold only letters, digits, '.', '_' and '-'"
[[ ${ISSUE_LIST_BUCKET:-} =~ $bucket_re ]] ||
  fail "ISSUE_LIST_BUCKET='${ISSUE_LIST_BUCKET:-}' is not a gs://<bucket>/<prefix> to write the results under"
bucket=$ISSUE_LIST_BUCKET/$run
[[ $head_commit =~ $hex40 ]] || fail "ISSUE_LIST_COMMIT='$head_commit' is not a 40-hex commit"
[[ $cpus =~ ^[1-9][0-9]*$ ]] || fail "ISSUE_LIST_CPUS='$cpus' is not a whole number of CPUs"
case $mode in
  check-stream) [[ -z $base_commit || $base_commit =~ $hex40 ]] || fail "ISSUE_LIST_BASE_COMMIT='$base_commit' is not a 40-hex commit" ;;
  *) [[ $base_commit =~ $hex40 ]] || fail "ISSUE_LIST_BASE_COMMIT='$base_commit' is not a 40-hex commit, which $mode needs" ;;
esac
case $mode in
  load | heap-only | v2-explain | v2-tenfold) [[ $side =~ ^(base|head)$ ]] || fail "ISSUE_LIST_SIDE='$side' is neither base nor head, which $mode needs" ;;
esac
[[ $quality =~ ^1?$ ]] || fail "ISSUE_LIST_QUALITY_REPORT='$quality' is neither 1 nor empty"
case $mode in
  v2-tenfold)
    [[ $v2_start =~ ^(skip)?$ ]] || fail "ISSUE_LIST_V2_START_STATE='$v2_start' is neither skip nor empty"
    [[ $v2_start != skip || $side != head ]] ||
      fail "ISSUE_LIST_V2_START_STATE=skip is the base side's alone: the head's run judges the start state of issues and its recovery"
    ;;
  *) [ -z "$v2_start" ] || fail "ISSUE_LIST_V2_START_STATE is v2-tenfold's alone, and $mode was given '$v2_start'" ;;
esac
[[ $kind_writes =~ ^[1-9][0-9]*$ ]] || fail "ISSUE_LIST_KIND_WRITES='$kind_writes' is not a whole number of writes above 0"
src=$(git -C "$job_dir" rev-parse --show-toplevel) || fail "this script's directory $job_dir is in no git tree"
[ "$(git -C "$src" rev-parse HEAD)" = "$head_commit" ] || fail "the tree $src is at $(git -C "$src" rev-parse HEAD), not $head_commit"
if [ ! -x "$pg_bin/postgres" ] || [ ! -x "$pg_bin/psql" ]; then fail "the image has no PostgreSQL 18 in $pg_bin"; fi
command -v gcloud >/dev/null || fail "the image has no gcloud, which copies the results to $bucket"

note "run $run: $mode at $head_commit${base_commit:+, base $base_commit}${side:+, the $side}, $cpus CPUs, results to $bucket"
printf 'run=%s\nmode=%s\nhead_commit=%s\nbase_commit=%s\nside=%s\nquality_report=%s\nv2_start_state=%s\nstarted=%s\n%s\n' \
  "$run" "$mode" "$head_commit" "$base_commit" "$side" "$quality" "$v2_start" "$(date -u +%FT%TZ)" "$(cgroup_reading)" >"$out/run.txt"
upload "$out/run.txt"

case $mode in
  load) run_load ;;
  heap-only) run_heap_only ;;
  v2-explain) run_v2_explain ;;
  v2-tenfold) run_v2_tenfold ;;
  check-stream) run_check_stream ;;
  v1-same) run_v1_same ;;
  lint-counts) run_lint_counts ;;
esac
