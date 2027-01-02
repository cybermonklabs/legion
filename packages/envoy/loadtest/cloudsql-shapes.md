# Shape runs on scratch Cloud SQL instances

`scratch.sh` and `shapes.sh` ship beside `cluster.sh`, which sources them in the same shell.
Each module is linted independently under the unchanged ShellCheck memory bound.

A shape run replays the ten-times mix ([README](README.md#ten-times-run)) on one candidate Cloud SQL shape, on a scratch clone of a prepared copy at ten times.
`cluster.sh prepare` makes that copy, `derive` a changed clone of it for the shapes of `--shapes` (derive.json), and `shape` one shape's run with its headroom and prewarm steps, recording its `--wave`, `--run-kind` and replay start in run.json; each one Job of `run-job` whose `--help` gives its steps and flags.
When replay arguments set `--registered-session-multiple` below `--session-multiple`, Dispatch reads its enlarged roster through the `session-list` proxy.
Headroom steps increase the session multiple and keep the registered multiple unchanged.
Each replay creates a new shared roster, while the driver and probes retain the real listener.
The record states how many sessions Dispatch sees and how many are registered, so the result does not claim bus or listener capacity at the enlarged count.
prepare.json records each step of the copy with its time, whether each `--before-multiply-sql` blocks writes, the copy's settings (a hash of `SHOW ALL`) and extensions, and the largest meaning graph's build time.
`prepare --scope-questions-sql FILE` (named in a campaign's `-prepare-args` file) runs the SQL that gives each document its row in `document_scope_questions`, after the multiply and its search fill and before the copy's first server starts; prepare.json's `scope_questions` holds the file's SHA-256, its times and its own counts of documents, then, once that server's builds are done, the table's rows and how many documents have one.
A file that fails ends `prepare` before the copy is ready; one that leaves documents without a row does not.
`prepare` also waits, at most 30 minutes, until the copy's `search_items_unwritten` is empty, and refuses a copy on which it is not.
Where a Dispatch server of the copy runs the job `search index write-out` and its pod has `DISPATCH_SEARCH_INDEX_JOINS=steps`, the job sets `compaction = manual` on the keyword indexes of `search_items`, and `prepare` waits at most 90 minutes for it on all of them; otherwise, as with the default `writes`, it waits for nothing. prepare.json's `keyword_index_option` records which.
`prepare --expect-keyword-option` (named in a campaign's `-prepare-args` file) waits so whatever jobs the servers name, and also refuses a copy whose `search_items` has no keyword index.
copy.json's or copy-fills.json's `index_workers` gives for each keyword index the parallel workers that the server started for its build, such as `5 of 5`, or `none`.
Where the server can start none of the workers it planned, the build is tried at most five times, a minute apart, and then runs without any (`without_workers`), which takes longer.
`loadgen restore` empties that table of the rows that came with a dump or a seed: they carry the source server's transaction numbers, so the copy's worker might never clear them, and the restore builds the keyword indexes after their rows.
shape.json records the same settings and the measured warm-up, which lasts at least 30 minutes on every shape.
The warm-up ends at the first minute whose last 10 minutes' mean disk reads are under 5% of the highest minute since load began, and whose mean CPU is within 5 percentage points of the preceding 10 minutes.
The campaign reads `database/disk/read_ops_count` with `ALIGN_SUM` and `database/cpu/utilization` with `ALIGN_MEAN`, in Cloud Monitoring's full minutes.
A missing minute is waited for, never read as zero.
The campaign touches `/work/steps/shape/warmup-done` once; replay and neighbour drive use the same file's time for their window.
The warm-up ends at 2 hours in any case and the record then says `not settled`.
Headroom replays, including the run at 1.2 times, keep their own warm-up and never use the measured replay's end file.
run.json, report.json and the shapes report keep `harness_image_ref`, the load-test image reference with its digest, and `harness_commit`, the commit stamped into that image at build time.
The stamp is the image's `LOADTEST_CLUSTER_COMMIT`; a binary outside the image can instead read its own embedded `vcs.revision`.
The server's commit is separate, and an absent image or commit is reported as absent, including in stored runs.
Dispatch deletes each vector whose identity, the `azure:HOST/DEPLOYMENT` of the embedder that made it, is not its own embedder's.
So a run reads that host and deployment from the copy (`loadgen copy-vectors`), and its servers name them, with an alias in each pod that leads the host to the run's stand-in.
A pod whose host leads elsewhere ends before its server starts, and no load is sent until every running pod answers the stand-in's address.
That holds for each server given an embedder: a run's own, each build of `--fleet`, and on a seed's copy dispatch-fill, dispatch-m1 and dispatch-rank.
On a dump's copy those three get no embedder setting, and Dispatch deletes no vector before its embedder has answered once.
A copy whose vectors carry more than one identity is refused with the count of each, an identity named by a hash since it holds a host.
The vectors are counted before the servers get the embedder (vectors-before.json) and after the measured hour, once the servers stopped (vectors-after.json):
`void.embed.vectors_dropped` gives how many were cleared or stand under another identity, and any voids the run.
A run at the head's build starts its servers with the settings production's deployment sets for its shape, each by production's rule from the shape's table entry, on the first start and on each restart: `DISPATCH_MEANING_GRAPH_BUILD_MEMORY` the smaller of a quarter of the tier's memory R and 7/12 of R less its `shared_buffers` (Cloud SQL's default, taken as a third of R), `DISPATCH_MEANING_GRAPH_BUILD_CPUS` an eighth of its vCPUs (at least 1), `DISPATCH_MEANING_GRAPH_BUILD_WORKERS` 0, `DISPATCH_MEANING_PREWARM_SCOPE` the shape's scope and `DISPATCH_MEANING_PREWARM_SESSIONS` the largest count whose reads stay within a quarter of the disk's read IOPS and a quarter of its read throughput.
`shape` sets each only where the build's `envoy-dispatch settings` lists it (`--production-env`); shape.json's `production_env` and run.json's `production_settings` record each value, its rule, whether it was set, and why not. A shape's table entry sets none of them itself, and the base's control takes none.
Every run, the base's control too, and every prepared copy also take `DISPATCH_VERSION_PASS=off`, so that no server packs stored versions in a measured hour: the campaign's `-version-pass` has no default and takes no other value.
run.json's rule for it is *the value given with -version-pass*, followed by the reason that `-version-pass-reason` gives or, without one, by the rehearsal's reason or that the campaign is a dry run.
Each replay step's layout.json records that value as `version_pass`, with the flag that gave it.
A copy prepared by hand, `failover` and `tenfold` take it with `--production-env` or `--dispatch-env`: `cluster.sh` starts no run without it or at another value.
A run whose run.json holds no value of it, or whose build at the head did not take it, does not count, and SHAPES.md's *Version pass* column shows each run's value, with `not taken` for a build that lists no such setting and `not confirmed` for a run that ended before its shape.json.
Each shape's table entry sets `DISPATCH_MEANING_VECTOR_ARMS` to `on` in its `dispatch_env`, and the campaign refuses a table that does not: without it the server's searches read none of the `meaning_vectors` tables a run measures.
shape.json's `index_upkeep`, which run.json carries, records what the server's index upkeep did over the whole run, from every step's Dispatch pod logs, each line once (`loadgen upkeep-lines`): the pods whose upkeep loop started, whether its rebuilder started, each statement started and each rebuild ended with the table and graph it names, the refusals by guard with the last one's reading, the pods that had no gauge, and the gauge's last state (read with its reading, failing since when, or never read), with whether the run set the upkeep's tables; a build that lists no `DISPATCH_INDEX_UPKEEP_TABLES` is recorded as having no index upkeep. It changes no verdict.
`loadgen shapes-report` posts beside each run's lines (shapes.json's `index_upkeep`, SHAPES.md's index upkeep table) each rebuild the index upkeep started in the run's measured hour, the judge's window of those lines (report.json's `run.window`, the measured step's meta.json `window_start` to `window_end`), with the table, the graph, the pod and the end that pod logged before it started that graph again, if any; a run that names none says why: no rebuild started in that hour, the build has no index upkeep, the run set no upkeep tables, the record was lost, or shape.json holds none.
Where the run set the tables, the same text says that the check does not show R20's "at a chosen multiple of today's" for the index upkeep, since no copy starts with the work the upkeep owes: the restore carries no pg_stat counters, and each graph is built fresh at the multiple. None of it changes a verdict, a limit or a price.
`prepare` stops its fill server, dispatch-fill, only once no search index build runs on dispatch (no session holds the build's advisory lock, no index of search_items builds, and dispatch-fill's log holds the background build's end line after its start), at most `--graph-build-timeout` after the fill, or at the first reading whose log holds the build's third failure line after its last end line with no build running, which ends the wait at once (the server tries again a minute after each failure, so one or two failures followed by the end line are a build that ended); prepare posts each failure line, and prepare.json's `search_index_build` records the outcome (built or failed, with the line that decided it, or none) and `failures`, each failure line, its `search_items_search` that index as `pg_get_indexdef` writes it before the freeze, null where dispatch holds none, and its `search_items_search_next` and `search_items_search_old` whether a swap of definitions left those indexes.

For a dump, `prepare` requires the target image's migrate Job to finish before the copy writes.
It records that proof by image, host, port and database, then uses image-migrated copy mode without running the harness's compiled migrations.
The separate `restore; copy` workflow runs that migrate Job before any copy write unless the database already has its successful migration record.
`restore` only loads the dump and clears previous migration records.
`copy` refuses a dump whose image has no enabled migrate step.
A failed migrate Job stops `copy` before ranking or multiplication.
A paused `meaning_vectors_fill` is resumed with `backup_ref` set to the restored dump reference and `paused = false`, before filling at multiple 1 and before starting the multiplied server if its fill is paused again.
Each resume is recorded in state.json and prepare.json under `fill_resumes`, with the reference and time.
The immutable seed path retains its paused-fill refusal and its third-search-build-failure record.

After the migrate step and the fill, each readiness wait is bounded by `--graph-build-timeout` and names the work still owed.
The live catalog determines whether each project's partition needs one HNSW graph or five per-kind graphs; all required graphs and all indexes on those partitions must be valid, ready and live.
Where residency tables exist, their rows must name the current partition and graph files under the epoch of `pg_postmaster_start_time()`.
Search indexes must be valid, ready and live, with no `_next` or `_old` twin left; the current GIN key columns must match the live schema.
The search word count and BM25 waits read their persisted completion state, corresponding to `dispatch: the search word counts walk finished` and `dispatch: BM25 count fill finished`.
An absent table is reported as absent, never as a measured zero.

The preparation report reads its growing JSON values and name lists through files or standard input, not command arguments.
An unreadable input or a value that is not one JSON document stops the report with its cause.

Neither supported target server runs the old `search_items` fill loop.
An old `search_items_fill.done` row does not rebuild multiplied data.
Before any multiplied server starts, `loadgen copy-fills` rebuilds search_items with the harness's fill and requires each of its five kind counts to equal the saved source census times the multiple.
It records source, multiple, live, expected and actual counts in copy-fills.json and the copy's progress ledger.
The shell refuses a missing record, another copy's record, a missing kind or unequal expected and actual counts.
The target server then drains its count work before readiness succeeds.

`start --reuse-copy` reads image mode from copy.json rather than a version number or an operator flag.
It refuses a copy that other privacy rules, or other private projects than its `--private-projects`, scrubbed, or that holds a project which is not public in production by `--public-projects`; `shape` and `failover` hold their copy to the same.
A campaign takes `--private-projects none` alone, in `-prepare-args`, and gives it to each shape run.
It takes the public projects' file as `-public-projects`, required with a dump, keeps it as `inputs/public-projects.json` and gives it to each `prepare`, `derive` and `shape` Job.
A Job is not made, and the campaign exits 5, where the file's 24 hours end before that Job's last window as planned (a preparation's last check, 12 hours or `-copy-time` on, whichever is less): read the file again and give it with `-resume -public-projects FILE`, best beside every other `-resume`.
The projects that a copy may keep though production has closed them go into `-up-args`, as `--accept-private-projects FILE` and `--accept-private-reason TEXT` ([the copy](README.md#ten-times-run)); the campaign keeps FILE, which names them, under `inputs/up-args` and in each such Job's Secret, and `-resume` does not change the list.
Each dump, and the seed, comes with `-title-check-accept`, the columns that the [title check](README.md#ten-times-run) of its copies may pass: a list holds for one dump, and a column that it lacks stops the copy after its restore, so the campaign refuses a dump without one.
Where the new file lacks a project of the dump's copies that this list does not hold either, the dump makes no further move or run, each instance is named with the command that deletes it, and the campaign exits 4 for the next dump. A Job already made goes on with the file that it was given.
Full image-mode seed-finish keeps the outbox, block and settlement waits but leaves residency to the bounded graph wait.
`seed-finish -image-migrated -only meaning_vectors` and `-only server_work` include residency.
Measured and restart graph waits read the reused copy.json with `-copy-meta`.
They require fresh residency after a database restart; a previous-start epoch is not warm.
On a server without residency records, graph-walkable stops at its first reading with exit 5, `gave_up: "unmeasured"` and “not measured: this server keeps no such record”; it records no warm time and starts no measured replay.

`shape --prewarm-past-60 ID` runs that prewarm step, a restart or a stop and start with its settings (`--prewarm stop:NAME=VALUE[,…]`), past `--prewarm-duration` until the prewarm's end, its yield file `/work/steps/<step>/yield`, its fix-room file `/work/steps/<step>/fix-room` (a named fix to the recall check would no longer fit after step 5), the cut of the hub's store watch or the instance's life, and records how it ended in `prewarm-end-<id>.json`; its early end skips the prewarm steps after it.
`prewarm-report` checks arrivals.json from the step's first planned second through the end of its recovery reading.
Ten consecutive seconds without a new offer, or a missing second, make recovery unmeasured and name the first missing time.
Offers dropped at the driver's in-flight cap still count as offered, even when the database restart prevents answers.
Every other prewarm step ends its restart window at `/work/steps/<step>/window-end` and within 10 s of its yield or fix-room file; a yield before its restart fires no restart, and a yield or a fix-room end skips every later prewarm step (`yield_at` or `fix_room_at`, `skip_reason`), as does a hub store whose room below the stop line cannot hold the step's warm-up and restart window at the run's growth so far.
Where `loadgen prewarm-rate` wrote no record, or one that cannot be read, `prewarm-end-<id>.json` holds null for `bytes_read`, `bytes_left` and `projected_end`, never 0, and says why in `bytes_missing`.
As each prewarm step ends, each file of its directory in the runner whose name is on the list of files that may go to the Job's log, and that the log does not hold yet, goes there as `steps/<step>/<file>`, by `loadgen job-files -tree`.
A `shape` that fails in any step hands over the files below `/work/steps` in the runner (`steps/<step>/<file>`) and then the Job's own (`steps-job/<step>/<file>`) before it tears its run down and deletes its instance, and it exits with the first failure's status.
Each of these handovers writes the smallest files first, at most 16 MiB of them, and ends within 120 s; its `files.json` names every file with its size and its sha256 and, where it was not written, the name under which the log holds the same bytes (`held_as`) or why it was left out (`left_out`), and the Job's log names each file of the list that was left out.
The list is `stepFilesForLog` in `step_files.go`: the files that the scripts also write to the log by name, and records of numbers, times and the run's own pods and stand-ins, with Kubernetes's words on a pod that it lost.
Nothing of any other file goes out, since a step's directory on a copy of production can hold what people wrote; `stepFilesKeptBack` beside it says what each file kept back holds.
A Dispatch pod's whole log (`final-metrics-<pod>.log`) is one of them: Cloud Logging keeps its lines under the pod's own name, and `prewarm-rate-<id>.json`, `summary.json` and `judge-input.json` hold the counts and times that a restart's diagnosis reads.
The Job's readings of its pods and its hub go as `cgroup-readings.jsonl.gz` and `hub-store-readings.jsonl.gz`, in which a reading that failed says only that it did.
The limit counts the files' own bytes: 16 MiB of them are 22.4 MB of log in base64, or 24.4 MB with `files.json` where they are 4,096 files of 4 KiB, and each line is under 66 KB, a quarter of the 256 KiB that Cloud Logging takes in one entry.
A handover that fails or runs out of time is said and stops nothing.
A pod that dies at once hands nothing more over, so the log then holds the files of the steps that had ended.
`--hub-claim-bytes N` makes each hub claim N bytes in whole GiB, of which the store watch stops at 80%; without it the claims hold every byte sent (a past-60 step's over `--prewarm-past-60-size D`), and shape.json's `hub_claim` records the basis and its inputs.
hub-store.json gives each stream's growth an hour within the step's restart window, with its `max_bytes` and `discard`, and the hub's `max_file_store`.
`--pause-after-measured --pause-max D` writes `/work/steps/paused` once run-measured.json is in the Job's log, and goes on at `/work/steps/resume` or after D (shape.json's `pause`); item 2 below runs inside the pause, whose D counts from its start, so the recall check starts beside item 2 and never waits for it.
`--after-hour-bound D`, which the campaign gives each run at INFRA-7302's head's build and refuses with `--base-build`, runs item 2 after the measured step's collection, `replay_db_cpu`, judging and the broker's restart, so each judged reading is read as before: `loadgen after-hour` counts `search_items_queue` and `search_term_queue`, the head's servers start again with no load (the stub embedder and the Legion daemons' stand-in, which publishes nothing, `-hold`, up), it counts both again at the first ready pod, then until `search_items_queue` drains and the first related-terms pass that started after the first restarted pod started has ended (its `dispatch: search term statistics refreshed` line's `time` less its `duration`), for at most D from that pod's readiness; at D each count is read as it stands and marked `not_drained` or `read_before_pass_ended`.
Each restarted pod's log goes to `after-<pod>.log`, apart from the `final-metrics-*.log` that the collection and the judge read. A restart with no ready pod within the start's own bound (900 s) loses item 2 with that cause, stops the servers it started and goes on; the servers stop again either way, so step 3 starts them itself. after-hour.json holds the counts, marks, the counted pass and the times the dry run posts (`collection_s`, `scale_down_s`, `restart_s`, `drain_s`, `pass_s`, `pass_wait_s`), with after-ready.json and queue-count.json beside it.
Each step keeps every Dispatch pod's whole log as `final-metrics-<pod>.log`, a gzip file under that name in the Job's pod and in the runner, and loadgen tells a gzip log from a plain one by its first two bytes and refuses, by name, a gzip log that was cut off.
A follow of a pod's log that ends before `loadgen server-log-read` says that the server ended, as one whose connection dropped, or that brings no line for 3 s while the pod logs on, starts again from its last line; the log keeps each line once, and a note of the step says how often each pod's follow started again.
Before the step stops its servers it brings each copy up to the pod's last line, and a note that begins `LOGS INCOMPLETE` names each pod whose copy is still short after 300 s, with the bytes it can lack.
Three hours at 1.3 MB of log a second are 14 GB, about 620 MB compressed; the Job's pod has 5Gi of ephemeral storage and the runner's `/work` 8Gi.
Item 4: before down, each run at the head's build keeps from its Dispatch pods' logs the lines `cb-keyword-upkeep` and `cb-create-steps` read, by `msg` with only their fields, and the related-terms end line, for each period of kept-periods.json: the counted hour, the drain to the planned stop and item 2's restart from its planned start (a list, so a later step adds itself as one more period). `loadgen kept-lines` reads each log once, line by line, and writes kept-lines.jsonl.gz and kept-lines.json (the number of lines and their size, raw and compressed, and each pod's coverage of each period: a log that starts or ends more than 2 minutes inside it, a container restart, or, in the counted hour of a pod whose log holds `dispatch: request` lines there, a silence over a minute is a gap; each pod's `request_lines` and longest silence are posted, so a pod that serves no requests may be silent with nothing missed; the planned stop and restart are named as planned), and job-files ships both.
Each run keeps two files of single searches, with no words and no caller: search-records.csv, the window's rows of `search_records` with the reason and the cause of a degraded answer, which pg-statements writes, and search-times.csv, the request lines of the search routes, which the campaign reads from Cloud Logging (`loadgen search-times`).
pg-statements.json's `writes` holds the rows written in the window and its WAL bytes, of the instance and of the database's own statements.
A server deletes, folds or compacts old rows because time has passed, and on a copy much of that can be due at once.
So `shape` counts what is due for each such job on the clone before its servers start (*late-jobs-before.json*, `loadgen late-jobs`, and one line in the Job's log), and `pg-statements` counts it again at the start of the measured hour and at its end (*late-jobs-start.json*, *late-jobs-end.json*).
The judge's report and SHAPES.md name each job that had work left, with its number, near the CPU lines; it voids and fails nothing.
They also say how long the keyword index took to hold a new text, against INFRA-7302 R4's 2 s at p95 and 10 s at p99, and beside each search line that misses its limit they name the minutes in which a join of that index ran, and whether the line misses only in them.
They give the speed of the first join that made a part over 512 MB, from the warm-up on, as the least and the most that such a part's size allows, since no login may read the size; beside it stands the log that all join steps of the window wrote for each second, from `pg_stat_statements`.
SHAPES.md and the campaign's result count the parts of each keyword index of `search_items` and those over 512 MB: before the servers start (*keyword-parts-before.json*, `loadgen keyword-parts`), at the start and the end of the measured hour, at the start and the end of the window of each restart step, and at the end of the run (*keyword-parts-after.json*).
A part that the index's build made is not at the level of its size, so it counts by the size of the index's file before the servers start, until a join has taken it; above 4,095 MB none can.
The server logs a join only where it took over 5 s, and the search part is worked out from the request lines of the pods' logs, not from the counters that the verdict uses; neither moves a verdict.
kept-lines.jsonl.gz holds the minutes of the three jobs that find old work on a copy: each `dispatch duty: leased pass ran` line has its `lease`, `due` (the pass's start) and `time` (its end).
Item 3, the index swap under load: `--swap-index swap --swap-index-bytes N` (with `--hub-claim-bytes`), which the campaign gives a first or second run of n4-48-inrow at the head's build while the swap is owed, never a control or `--base-build`, runs after the run's last step. Every step before it leaves N bytes of each hub claim free (the store watch's stop line, and its cut of step 4, that much lower), so step 4 never uses them. It writes `/work/steps/swap-index/asked` and waits up to an hour for the campaign's `/work/steps/swap-index/answer`, go, or skip with why, which runs no swap. The head's servers start again with no load (the stub embedder and a holding Legion stand-in up), and the swap goes on only once each is ready and has logged no build; a server not ready within the start's own bound (900 s), or one that logs a build, ends it with that cause before its bound starts. Main's `gin (search)` goes back as `search_items_search` from one SQL file in the SQL pod behind the copy's guard, timed by psql's `\timing`, its read checked against main's definition, valid; the swap's 2 hours count from that file's start. The replay then runs at the measured step's rates with no schedule, `--duration 100m --kill-at 5m --kill dispatch-pod`, and the killed pod's replacement builds the head's index under load. The swap ends at the build's end line, at its first failure line (the server would try again a minute later and start a second build), at its 2 hours, at its yield or fix-room file, at the store watch's cut or at the replay's end; at any end the replay stops first, then the run reads `pg_get_indexdef` of `search_items_search` and whether `search_items_search_next` or `search_items_search_old` is left, and swap-index.json posts the build's start, end or failure line, when main's index went back with psql's times, the reads, the end and its cause, and, for any end but the end line, the build's lower bound from its start line to the stop. Each Dispatch pod's log from the servers' start goes to `swap-<pod>.log`, and item 4 keeps the step as one more period, `swap_index`, the killed pod's stop planned (`planned_kill`), with the swap's own lines. `--swap-index first-commands`, the dry run's, runs the ask, the servers' start, main's index back and the reads with no replay. The instance is then deleted as for every run.
The swap's log of a pod, `swap-<pod>.log` here and in the runner, leaves out each request line that carries no `near_copy_step`, in its text and its JSON form, since at ten times production's load those lines alone fill the disk of the Job's pod.
A line with their count, at the last one's time, stands in for them at least every ten seconds, and `loadgen kept-lines` reads from it how far the log goes and how many requests it holds.
Item 2's `after-<pod>.log` stays whole.
`shape` and `prepare` read the instance's `track_io_timing` flag from the tool's answer before up, set it on through the tool where it is off, and refuse a flag still off (`track_io_flag`).
Each other flag of the instance, given as `--flag NAME=VALUE` to `prepare`, `shape` and `calibrate`, is held to the database's own setting before anything is filled or driven: one that the database does not run with stops the run, and the records list both (`settings.flags`; `flags` in `calibrate.json`).
A clone keeps its source's flags, so production's `max_wal_size` and `wal_compression` go to `prepare`, and to the calibration's own instance.

Every instance that measures something is held to production's database flags as they are now, since a comparison is fair only between instances that run with the same ones.
`loadgen production-flags -project "$project" -instance "$production_instance" -out FILE` reads them from the Cloud SQL Admin API as the caller's Google identity, with the instance's tier, edition and version.
`prepare`, `shape` and `calibrate` need that file as `--production-flags FILE`, and `derive` and `failover` take it; a reading over 24 hours old is refused when the command starts.
Before any load, a flag of production that the instance's own database runs without or with another value, and a flag of the instance that production does not have, stops the run, which names each with both values (16384 and 16GB are one value, and so are on and true).
`--flag-differs NAME=REASON` admits the difference of one flag, and is refused for a flag that does not differ.
A dry run that compares none says why with `--production-flags-no-record WHY`.
shape.json, prepare.json and derive.json (`settings.production_flags`) and calibrate.json (`production_flags`) hold the reading and the admitted differences, and SHAPES.md posts them for each run.
`loadgen campaign` reads the flags again for each Job that makes an instance, keeps every reading in `state.json`, and names in its result each change between two of them.
The Admin API lists only the flags that were set, so no record holds production's values of the settings that Cloud SQL sets by tier (`shared_buffers`, `effective_cache_size`, `work_mem` and the like), and none is compared.

In a `run-job` Job, `prepare`, `derive`, `shape` and `calibrate` give their runner, SQL pods and restore that Job's own deadline; other runs keep 12 and 24 hours.
There each of the four also checks every flag `up` takes before it makes its instance, so a flag `up` refuses makes none.
Before the clone's delete, `shape` stores the time, the outcome and the cross-project readings of the related checks created in the measured hour as related-checks.json, without their words, issues and actors, since the file goes to the Job's log.
Last, with nothing else running on the instance, it times one fixed computation three times as *server-speed.json* (`loadgen server-speed`), and the campaign's result posts those times.
It also times 1,000 calls of `SELECT 1`, one after another on one open connection, as *round-trip-after.json* (`loadgen server-round-trip`), as it did before the measured step's load, once the meaning graphs were walkable, as *round-trip-before.json*.
Both readings leave the opening of the connection out and go the way that the servers' connections go, through the Auth Proxy where the run has one, from the driving pod while it sends no load.
The campaign's result posts each reading's median, p95 and number of calls, and says of a median above 1 ms that it must be looked at before the run's response times count, since every statement of a server waits for that round trip.
It voids nothing, and a reading that fails is named and ends nothing.
Each replay of the run, the measured one and every later step, also times the fixed calculation on the instance and on each Dispatch server, before its load and after it, as *fixed-calculation.json* ([README.md](README.md#the-limits-the-judge-holds)), and the campaign's result posts every time.
The calculation on the instance writes about 270 MB of temporary files each time at the default `work_mem`, so it reads the disk as well as the processor.
With `--after-hour-bound`, the measured step's count of `search_items_queue` once a second goes on beside its second reading.
A server build that lists `DISPATCH_SEARCH_KEYWORD_LIST` among its settings gets it at `one`, unless `--dispatch-env` gives another value, and its search worker starts before its other servers.
Neither those servers nor the load start while `search_items_unwritten` holds more than 500 rows: after 30 minutes the run ends with the table named (`loadgen start-tables`).
It ends at once where `search_items` holds rows while the fill of their stored words is not done or `search_items_bm25`, the index over every kind, is missing, since the server would then read a keyword list for each kind and say nothing.
`prepare` also stops at a finished copy with a long text that has no stored words.
In such a run *search-records.csv* tells which list each search read, and `search.kind_lists_without_reason` counts those that read the lists of each kind: one is no pass.
A search of a past time reads neither, and a restricted member who names no project has the lists of each kind by rule: the line gives both with their share, as it gives the searches that read no keywords.
A session of a restricted member counts as without a reason, since its record does not name the member.
Before the worker starts, here and in `prepare`, a table that came from another text of its migration than `legion-envoy-v79.6.0`'s, or that holds another server's rows, ends the run too.
A server build before legion#10962 runs the decisions step, which walks whole tables in the first tick of each worker.
So no load starts before each server whose log line `dispatch: jobs` names that step has logged `dispatch: decisions step finished tick` with `succeeded=true` since its start: after 30 minutes the run ends with the server named, and a build without the step is not waited for.
The first object pass of a worker walks every issue, document, ask and message.
So no load starts before `object_nodes_finished_at`, in the row of `block_index_event_cursors` of the commit that the worker's `/healthz` names, is later than the worker's start or less than ten minutes old: after 30 minutes the run ends with the column and the build named, and at once where no worker names its commit.
A database without that column, the base's control build and `--fleet` are not waited for.
*start-tables.json*'s `object_pass` says which of the two it was, the age of that end in seconds, and the count and sums of the workers' lines `dispatch: object pass`: on a finished copy no pass writes, so a line before the run's first load says that a fill is missing.
*start-tables.json* holds each such server's seconds from its start to that line, the time from the worker's start until the count was reached, the count before the load, and how many documents have a row in `document_scope_questions`, which holds no run.
Its `settings` name `DISPATCH_MEANING_SLOTS`, `DISPATCH_POOL_SIZE_SHARED`, `DISPATCH_SEARCH_INDEX_JOINS`, `DISPATCH_SEARCH_ITEMS_WRITERS` and `DISPATCH_SEARCH_PAGES_WARM_BYTES` of each Dispatch Deployment as the cluster holds them, "not set" where it names none, and the database's answer for `pg_textsearch.memtable_pages_threshold`.
SHAPES.md gives them in the run's first row under "Tables that a run's server starts from".
A Deployment that holds another value of these five than the run was given, or that can't be read where the run was given one, ends the run before its load.
Between that count and the first request `loadgen run` makes its lists from the copy, which takes up to an hour.
So with the lists made it counts `search_items_unwritten` once more, waiting at most 60 s for 500 rows, and times about 200 single blocks of `search_items` and its indexes, chosen at random by size (`-load-start-tables`).
*meta.json*'s `load_start_tables` holds what stood then and each time in microseconds, and no value of it stops or voids a run.
The blocks are read past shared buffers, as the server's own read does it, so they show whether the machine's memory still holds the table.
With `--expect-search-read TEXT`, the message that a server logs once it has read the pages of `search_items` into the database machine's memory, the load also waits for that line: a worker reads them once after each start of the database.
A line from before the database's start does not count, and after 2 hours the run ends with the line named, or at once where a server says that no read will come, which a worker's last failed try says only for itself, so each worker must have logged it; the campaign takes those 2 hours from a run's life.
They hold an hour for the prewarm of the meaning graphs and, beside it, the read at 40 MB/s, the slowest rate that the worker allows itself: 29 minutes for 65 GiB, 80 minutes for 178 GiB.
A worker that read 178 GiB only after the graphs would need 140 minutes, more than the limit.
A shape's `search_pages_warm_bytes` in the table is the most that this read takes into memory; without it the server goes by `effective_cache_size`, as on a ladder's tier, which is another machine than its shape.
The campaign sets it on the servers at the head's build and prices the longer of the graphs' wait and that read at 40 MB/s.
The shapes report names it beside the shape's search times, and voids a run whose servers did not have it.
A shape's `later_steps` in the table names the runs that take the headroom and restart steps after the judged hour, `first`, `second` or both; without it each first run takes them and no second run does.
Its `second_run_last_restart` names the last of its `restarts` as one that the second run alone takes, after the steps of the other hours too, so nothing that a run measures stands behind it.
A shape's `fleet_args` in the table take the place of the same flags of the `fleet` and of its `larger` fleet in the shape's runs, as `["--api-replicas", "4", "--api-pools", "DISPATCH_POOL_SIZE_SHARED=64"]`; each run's record names the flags that it took.
A shape's `max_connections` takes the place of the up arguments' `--flag max_connections`; where it differs from production's, the up arguments give `--flag-differs max_connections=WHY`.
The line alone is no proof of the read.
It counts with `complete=true`, and with `complete=false` where every part of `left_out` ends in `, no room in memory`: then the shapes report names `left_out` and the machine beside the shape's search times, and says so where the table or its index by words is part of it, since those times do not compare with others.
With another reason, as `, out of time`, the run ends with the line's own text.
A line without the field `complete` counts where its `bytes` reach `expected_bytes`, the main forks of the relations that the worker reads, in its order and as far as `effective_cache_size` has room for them; else the run ends.
At most 256 MB, and at most a tenth, may be missing, since the table can grow between the read and the check: that is about 38,000 rows of 6.8 KB.
Google can start the database, stop it and start it again within one start or restart of an instance.
A prewarm step counts from the first connection to the last of those starts (`accepting_at`): what failed before it belongs to the outage, which `restart_to_accepting_s` and `outage_count_5xx` hold.
Each step's record names how many starts there were (`database_starts`), the first connection to any of them (`first_accepting_at`) and the search answers 5xx from there on (`between_starts_count_5xx`).
The graphs and the read of `search_items` are read after the tool's return, so they count from the last start too.
The step's stream of the prewarm's lines begins at the restart's request, and `loadgen prewarm-rate` waits at most 120 s for the first line of each worker's read since the last start, as a worker writes it at its pass's end.
A worker without one stands in the record's `no_line_from`, and `to_prewarm_end` is then unmeasured.
After the restart inside a prewarm step the load goes on without that wait, as production's does, and *prewarm-restart.json*'s `search_read` gives the seconds from the database's start to the line, or no `read_at` where none came.
Beside it `searches_by_read` counts the searches over 15 s that ended until the read was done and those after it. A restart's read is judged by the sizes before the step's load, and the next step does not start on one that does not count.
Both records hold the server's whole line, and the reports give its fields.
For a build without that setting, and at another value than `one`, nothing waits; for a database without a table the file says so. The campaign's result and the shapes report post these lines.
Then it measures the most bytes the instance sends as *network-limit.json* (`loadgen server-network`): one pod takes rows that the server makes itself on 32 connections for a minute.
The measured step also gives what one of Dispatch's database sessions takes of the instance's memory, and how much is left for the file cache ([below](#what-one-database-session-takes)).
`loadgen run` and `neighbour-drive` end that warm-up at the file that the campaign, or a person for a run without one, touches (`-warmup-end-file`, looked for every 10 s from `-warmup-min` on, `-warmup` at the latest), and the measured hour and the neighbour hour start at that end, which summary.json's and neighbour.json's `warmup` record.
Beside a neighbour load both windows open on the first full clock minute after it, since Cloud Monitoring reads an instance's CPU in full clock minutes: `neighbour-drive -full-minute` logs the time its warm-up counts from, and `loadgen run -warmup-from` counts from the same.
`neighbour-cpu` refuses a run whose window opens within a minute.
`cluster.sh instance` runs one verb of the deployment's scratch-instance tool in a Job of `run-job`, for example to delete an instance a failed run left.
`cluster.sh calibrate --tier TIER --profile-wait D` calibrates the neighbour load alone on a scratch instance of its own: a tier of production's series (32, 48, 64 or 96 vCPUs at 6,656 MiB each), Enterprise, zonal, on PD-SSD that holds the profile's relations with 30% free.
Behind the target guard on its `postgres`, it seeds the neighbour databases as `prepare` does and drives a trial: the whole load on the profile as given, for the warm-up and the ten minutes that the profile names (`trial_window`; `neighbour-trial.json`), which hold the hour's judged minutes.
It then waits at `/work/steps/calibrate/paused` until the issue pod copies in `/work/steps/calibrate/profile.json`, which `neighbour-profile -trials … -ran …` makes from that trial's `neighbour-cpu` file.
Where that is the profile that the trial ran, it drives the hour on it (`neighbour.json`), ships it with `calibrate.json`, and deletes the instance unless `--keep-instance`.
Where it is another profile, which must name the trial, it drives the trial again on that one and waits again.
A file with `stop`, a reason, in place of the profile ends the calibration there, with no hour: `neighbour-profile` writes one where no hour may run, and one of a reason alone can be written by hand.
`--no-trial`, in place of `--profile-wait`, drives the hour at once on the profile as given: a control beside a calibration whose hour ran that profile.
The Job's log prints the stop's reason and each database's figures, `calibrate.json` records and ships them (`stop`), and the instance is deleted as on any other end.
The trial proves nothing: `neighbour-cpu` judges it against no target, and the hour is judged on its own minutes.
`cluster.sh recall --deadline D --check-commit SHA` runs the recall check on a kept scratch instance in a Job of its own that holds only that instance's DSN, under `--check-dsn-env` (default `DATABASE_URL`), and deletes no instance.
The check is either the psql reference (`--command-file`, with each `--check-input` beside it under its own name) or a test binary (`--check-binary`), copied into the waiting pod; the binary route runs only outside `run-job`, whose files ride one Secret.
Each `--check-arg` goes after the script or binary, so the psql reference's options and depths are passed as `--check-arg -v --check-arg <name>=<value>`; each `--check-env NAME=VALUE` is in the check's env, and recall.json records `depths_passed`.
Go checks pass those depths as `CB_RECALL_<KIND>_L`, `_D`, `_ONE` and `_X` environment variables; the same normalized `depths_passed` map is checked against each `K` reading.
recall.json's `outcome` comes from the check's one `V|` line: pass, miss, invalid or control_never_falls; it is no_result, with a `reason`, for a cut Job, a non-zero exit, no verdict line, or an `M` or `K` line that does not match the run it was given.
Before a counted check, the Job waits up to `--ready-max` (default 30m) for the copy's `search_items_fill` and its pass indexes, matched by their key columns, never by name: the check starts only once they are ready, and a copy not ready by then runs no check and is no_result with `not_ready` naming what is missing.
On a dry run (`--dry-run`), a check that stops at its setup (`STOPPED|not_ready|<what>`, exit 4), on a head without those indexes or on a server that has not read a large meaning graph since PostgreSQL's last start (`graphs`), is `setup_stop`, neither a pass nor a failure of the dry run; on a counted copy the same end is no_result.
`prepare --mark-sql FILE --guard-sql FILE --neighbour-prefix P` marks each restored copy before anything else connects: the guard, the mark, then the guard again; prepare.json records `mark`, `guard_before`, `guard_after` and `frozen_at`, the copy server's own `now()` taken after VACUUM and CHECKPOINT.
`prepare` makes its instance with the flags that keep statements, parameters and rows out of Cloud SQL's log and that turn Google sign-in off (`SCRATCH_LOG_FLAGS` in `cluster/scratch.sh`).
The restore reads them on the instance before it makes `dispatch`, so before the first row, and `prepare` reads them again on `dispatch` after the migration.
The 1x clone, `derive`, `shape` and `failover` read them in the tool's answer before anything connects to the clone.
A flag that is missing or differs stops the command, which names it; these flags need no `--flag-differs`.
Query Insights is off on a prepared copy, its 1x clone and a derived copy.
`shape`, `failover` and `calibrate` turn it on for the instance that they measure, with 0 plans a minute and no client address, since `neighbour-cpu` reads the other databases' work from it, and stop where the tool answers another form.
The sweeper deletes each instance at its `--delete-after` time, at most 36 hours on, or 85 for a prepared copy, whose `--instance-part` starts with `prepared-`.
A copy's build starts at its restore, at most 24 hours after the dump's snapshot, and ends at its freeze, when `prepare` writes copy.json's `ready_at` once (`loadgen copy -mark-ready`; its ranking runs with `-defer-ready`); each run on that copy starts sending load at most 24 hours after it is ready (the run's window).
`prepare` refuses to freeze a copy that holds a private project, naming it, or a limited member (`loadgen copy -check-visibility public`), and has no flag that lets one through.
`shape` holds its clone to the same before it starts a server and before each of its replays; with `--probe` it makes the clone's `PROBEA` and `PROBEB` private first, and each replay needs them private.
A copy prepared with its probe projects private takes runs without `--probe` once `cluster.sh probe-visibility --namespace <ns> public` has run on it, on a run whose `up` names its instance.
`shape` copies the copy's build start and ready time from its `--reuse-copy` copy.json into shape.json beside `--start-by` and the run's start (the replay's warm-up start), and changes no copy.json; a run whose warm-up would begin after its start-by, its measured graph wait included, sends no load, records `late` with cause `own_steps` and exits 75, so its `run-job` Job ends Failed.
n4-48's Hyperdisk copy is made once on a dump for its runs and is part of their start: their window runs from the prepared copy's ready time, the copy lives 36 hours from its own create, and its death or a failed move makes those runs late from their own steps.
The move holds the prepared copy only until its own clone stands, which the campaign reads in the move's log: runs are cloned from the prepared copy while Google changes the moved one.
Run the judge in the issue pod with `-instance`, the clone's name: Cloud SQL's CPU, memory, read IOPS and data cache come from Cloud Monitoring there.
`loadgen hnsw-count`, `graph-walkable`, `prewarm-rate`, `prewarm-report`, `shape-price` and `campaign-plan` serve these runs, as does a shared run's neighbour load: `neighbour-profile` (from the stored series of the replayed hour and the catalog snapshot pair, `-catalog-snapshots`: each mix scaled to its database's work, every database's writes at ten times; `-trials` sets each database's reads by minute from a calibration's trials; `-check` recomputes it, and with `-tier` the neighbours' instance tier) and `neighbour-schema` in the issue pod, `neighbour-seed` on the prepared copy, `neighbour-drive` beside the replay, and `neighbour-cpu` in the issue pod, whose `meets` judges the calibration's hour (the CPU of all the databases together at least its target and at most 10% above it over the hour and in the minutes where the target is at its p95 and at its highest, both posted with their timestamps; each database's blocks for each call within 25% of production's), whose `tier` is the neighbours' own instance, and whose `neighbour-cpu.md` beside its JSON is the comparison each shared run posts; each has `-h`.
A catalog snapshot, which agent-infra's tenancy CronJob publishes once a run as `snapshots/<start>.json`, is one JSON object: `started`, `ended`, `complete`, the run's `statement_ms` and `databases`.
Each database holds its `name`, its `state` (`read`, `not_readable` or `missed`), its `reason` where not read (`cloud_sql_own`, `private` or `no_connect` for `not_readable`; `read_failed` for `missed`), its `size`, its `statement_ms` where read, and `sqlstate` and `exit_status` where a read failed.
A database read holds its `relations` (each table, partitioned table and materialized view by `kind`, with its schema, name, `size`, `inserts`, `updates` and `deletes`, columns with their `format_type` and not-null, and a partitioned table's `partition_key`, a partition's `partition_of` and `partition_bound`), `indexes` (`size` and `pg_get_indexdef`) and `constraints` (`pg_get_constraintdef`); a field the run did not read is absent.
A snapshot that does not decode, or holds any other field, is not usable and is named with the decode error; so is one with no start or a start in the future, a state, reason or kind outside the form, a database named twice or with no name, a relation or index named twice in one schema, a negative size or counter, or a database holding what its state does not hold; `template0` and `template1` are ignored.
A snapshot is usable where it is complete, names no database missed, and gives each relation of a database read its size and counters and each index its size; one that names a database as not readable is usable.
The pair is the newest usable snapshot with a usable one started 50 to 70 minutes before it and no counter fallen between them, and the newest such one: a relation's `inserts`, `updates` or `deletes` lower in the newer snapshot, as after a restart or a statistics reset, passes that pair over for the next, named with the database, the relation and the counter; each snapshot that is not usable is skipped and named with why.
`neighbour-profile` refuses a pair either of whose snapshots is more than 7 days old when it starts, records each one's start and SHA-256 with its rule (`sizes`), and logs each snapshot's start, end, statement time, completeness, hash and databases, each with its state, reason and statement time; `-check` refuses another pair than the one the profile records, naming both hashes, and never a pair for its age.
The neighbour databases are the newer snapshot's but `dispatch` and the system databases; a database the series name and the snapshot does not hold is excluded as not in the catalog snapshot.
A database is idle in the replayed hour where its series count no tuple inserted, updated or deleted and at most 1.1 times `postgres`'s statements, a profile whose series hold no statement of `postgres` being refused: an idle database carries no load and no target, takes no part of any group's targets or of any source's share, and posts its own transactions, statements and blocks read by source at one times in each minute (`idle_series`), and `replayed_series` records whether a database's series exist in the hour at all.
A database the newer snapshot reads takes its sizes from it (`measured`), a materialized view sized as a table.
One it names as not readable for want of CONNECT (`no_connect`) and idle in the replayed hour takes none (`empty`, built as an empty database).
Any other database it names as not readable, for another reason even where idle or for `no_connect` where it is not idle, is held: it takes no relation (`unreadable`, built as an empty database), or the dry run's `-seed-sizes` where they hold it (`seed`), and `held` gives the reason and whether it is idle; the profile is never refused for it, and `-check` compares it.
With `-seed-sizes` alone, a dry run's, the profile records no pair and carries the databases of the series and the seed sizes.
`neighbour-schema -catalog-snapshots DIR` gives a database whose schema no repository holds the DDL of the newer snapshot as one migration: its schemas other than `public`, its tables and materialized views with their columns, a materialized view built as a plain table of its columns since the form holds no view's definition, partition keys, each partition after its parent, each constraint, keys and unique constraints before foreign keys, and each index but one a constraint of its table makes.
A constraint whose table already holds one of its name, as a partition holds its parent's or a column its not-null, is not added again, and a column type the database does not know fails the apply, naming the type.
A database the snapshot names as not readable takes a set of no migration, which `neighbour-seed` makes as an empty database, records as `empty` and fills with nothing.
The exception is a repository-backed database sized from a dry run's seed sizes (`size_source: seed`): it takes its repository's migrations and `neighbour-seed` fills it to those sizes, without clearing its hold.
`neighbour-seed` gives each table production's live rows, the newer snapshot's inserts less its deletes, and its measured size: where those rows alone do not reach it, the rest is dead space spread among them, as production's updates leave it, and a table whose key takes no more rows reaches it the same way.
A table that took fewer than 100 updates and deletes for each of its rows holds its size in wide rows instead: in one long text column, or a JSON one where it has no such text, the first that the fewest statements of its schema's databases name, where they name any.
A column read by a statement whose mean call touches fewer than two blocks for each row it returns is not one of them, since such a statement cannot fetch a wide value.
That text is one part random to four parts fixed, which Postgres stores in about a quarter of its length, since a read of a stored row unpacks and sends the whole of it.
A column that is true or false and has a default holds it in all but one of 199 rows, unless a check asks for the other value.
Nobody reads production's rows, so both of these are assumptions, and a run's result says so.
In a daemon's database a row that names an issue names one of `issues`, at that issue's generation, and a row that refers to an issue's plan refers to its latest.
Plans belong to as many of its issues as production's statement for the issues with a running task returns (`mean_rows`).
A column whose index on its rows that are not null takes under 32 bytes for each row of the table is null in all but one of 199.
Times that a name such as `expires_at` says lie ahead do lie ahead.
The writes' deletes take at most 5% of a table's rows beyond its inserts, and the rest go to the database's largest table: the snapshot pair's hour shares out the replayed hour's totals, and would otherwise empty a table whose rows production deletes and writes again.
Before the load starts, `neighbour-drive` explains each statement and records the blocks it touches (`probed_mean_blocks`) beside production's.
Its databases run with `vacuum_truncate` off, since an autovacuum would cut the dead space that ends a table.
It also sends the calls that production's records count and name no statement of (`unnamed`), so that each database makes production's calls in each minute (`calls_target`).
Production counts the start and the end of each transaction that a program opens as utility calls (`utility_calls`), so as many of these calls run as starts and ends, around reads of one row by its key.
Where production has more transactions than those and the load's own statements, a read runs alone for each.
The load's own statements each run as a transaction of their own, so a database can have more transactions than production's, and the comparison posts both numbers.
What the unnamed calls read, and how they are grouped, is an assumption, and a run's result says so.
A table takes its rows without the checks and foreign keys that no row the fill makes meets, each named in `neighbour-seed.json` (`dropped_constraints`, `gaps`): a constraint adds next to nothing to a statement's work, and an empty table would take all of it away.
Each row of a daemon's database is of one project, as production's are, so a read by project reads the whole table.
Query Insights holds the first 4,500 bytes of a statement, which no server runs: `neighbour-profile -statement-texts` takes the whole texts by query hash, each refused unless it starts with the one held.
It tells no list's length either: `neighbour-drive` probes each statement that takes a list from a known column and whose blocks production's records give before the warm-up, and gives the list as many values, 2,000 at most, as make a call touch production's mean blocks (`list_values`, `production_mean_blocks` and `probed_mean_blocks` in `neighbour.json`).
Where the rows that a call returns grow with its list and production's calls return one or more, a length that returns up to 1.2 times production's rows goes before each that returns more (`production_mean_rows`, `probed_mean_rows`), since a row costs time and few blocks.
The hour and every shape's run keep the lengths of the newest trial, since its times hold for calls of those lengths.
A call on synthetic data does not cost what production's call costs, so ten times production's calls do not cost ten times its CPU.
`neighbour-profile -trials` therefore sets the reads of each minute from earlier trials of the load, and the writes keep ten times their calls (`setting` in the profile).
`neighbour-profile -cpu-per-work DATABASE=SECONDS` sets a database's CPU target to its aggregate statement work times that coefficient and the load multiple.
Repeat it for each measured database and give `*=SECONDS` for every other database.
The profile records the coefficients as `instance.cpu_per_work`, and `-check` uses those recorded values unless given others.
Without coefficients, a database's target remains its share of production's instance CPU, by its share of statement work.
Statement work is execution time without I/O and lock waits.
The reads and writes together aim at 1.03 times the target in each minute.
The acceptance limits remain 1.00 to 1.10 on the sum of the databases' CPU.
Those reads run at another number of calls than ten times production's, and the comparison says so in one sentence.
The calls above production's own (`production_calls` in the profile: ten times the series' calls of the minute, before the reads are set, or for a borrowed mix the lender's calls scaled to the database's work) send rows that production never sends, and those of a read with large rows can pass what the instance's network carries.
`neighbour-profile -read-forms` takes what a call of each read sends, costs and touches in both forms, and marks `serialize` one of more than 64 kB that touches the same blocks in both, within 10%.
Postgres plans a read inside an explain for its values, while a prepared one runs on the general plan as production's do, so a read that touches other blocks there stays plain.
`neighbour-drive` sends production's own calls of such a read plain and has the server run the others inside `explain (analyze, serialize binary, …)`: Postgres reads each row whole, writes it as for a client and throws it away.
Every other call is sent plain and prepared, as production sends it: Postgres plans a read inside an explain at each call, and a prepared one only at a connection's first few.
`pg_stat_statements` counts no read inside an explain, so `neighbour.json` takes those from each explain's answer (`added_calls`, `added_mean_ms`, `added_blocks` and the fields beside them) and keeps `server_calls` and `server_mean_ms` for the plain ones; `sent` and `errors` hold both.
Query Insights does count the reads inside an explain, so a database's work and blocks from there hold both forms already.
The `warmup_` fields give a statement's calls and time in the warm-up, for one that runs in no measured minute.
The load of a minute is the time that the server's statements take in it, each call at its statement's mean time in the newest trial that ran it, the planning of a read inside an explain included.
A server takes longer over a read the busier it is, so what a second of load costs is a line through the minutes of the newest trial (`cpu_rise`), kept flat above the highest of them.
The trial's ten minutes hold the hour's highest minute and its p95 minute, start two minutes before the first of them where the hour allows it, and of such parts they are the one whose mean target is nearest the hour's, so that the line reaches down to the usual load.
A trial takes the minutes from the first one from which on every minute reads at most 1% of the neighbour databases' blocks from disk, all of them together, since production's single databases read far more than that from disk in some minutes; under 5 such minutes refuse it, and so does one that sent under 95% of its calls.
The hour runs the trial's own reads where the CPU measured in the trial forecasts the hour, its p95 minute and its highest minute each from the target to 10% above it.
Else the reads are set again from that trial, which runs once more on them, and a second miss stops the calibration.
The calibration also stops before its hour where a database's reads cost under 0.65 times what ten times production's reads cost there; where those of one with a tenth or more of the neighbours' work cost over 2.5 times that; where the work of all together is over 1.3 times ten times production's; and where a call of a database is forecast to touch over 25% more or fewer blocks than production's.
`-setting-ruling LIMIT=VALUE,REFERENCE` records INFRA-7170's architect's ruling on one of them: how far that limit may be passed, and where the ruling is written.
A ruling on `forecast` counts for each of the three figures by itself, and where it allows all that miss, `-ran` answers the profile that the trial ran, so the hour starts.
A limit passed further still stops the calibration.
The setting also holds the forecast with ten times production's calls alone and with ten times its work, each statement that no trial ran, which keeps ten times production's calls, and each trial's own figures.
`loadgen server-speed` times one fixed computation on the server, over no table: on an idle instance it compares two instances' processors, and under a load it shows what the load costs one connection.
`loadgen link-load` and `loadgen link-cost` show what the Cloud SQL Auth Proxy costs an instance that does nothing else.
The first sends 1 MB answers, 1 kB answers or plain arithmetic at a steady rate, directly or through the proxy, and the second reads the CPU of the whole instance in those minutes and solves it for a gigabyte, a thousand calls and a second of work.
The proxy's process on the instance stands in no session, so `pg_stat_statements` does not show its cost.
`neighbour-drive` times it three times before its load and once in minutes 45, 46 and 49, and counts in each minute the sessions that wait for their client to take their rows, which grow where a network limit and not the processor holds the load back.
A database's blocks for each call are those of its reads that ran, ours (`server_mean_blocks`, and `added_mean_blocks` of the calls run inside an explain) and production's (`production_mean_blocks`), each statement weighted in both by the calls the run sent of it, so that they compare what a call reads and not the mix.
The post sets that share in the hour's last 15 minutes over its first 15 beside it (`last_of_first_quarter`), which leaves 1 where the load fills or empties its tables.
A database that runs another's statements is not judged by them, since production's records hold what they touch in the lender alone: the post says so beside its total of block accesses.
Above 5% of the neighbours' work, such databases together are judged as every other.
`neighbour-profile -stat-blocks` takes production's mean blocks a call of such a database, from its `pg_stat_statements`, and the post sets the run's mean over every statement beside it.
A statement whose blocks one side does not give stays out of both, and the file gives the share of the work that leaves out (`call_blocks` in `neighbour-cpu.json`).
A group's total of blocks is posted beside production's and not judged, since the setting changes how many calls run.
A table left under 95% of its size ends the seed naming it, unless `neighbour-schema -accept-short SCHEMA.TABLE` put it in the schema file.
A table whose keys take fewer rows than production's keeps those it takes, and the seed's record names it among the database's `gaps` with both counts.
A stored series' intervals are split over the clock minutes they cover, by the seconds in each, with slot 0 at the replayed hour's start; Cloud Monitoring aligns a run's own series to the minute.
Cumulative counters contribute differences between adjacent sample ends; a reset contributes its new count over its new interval.
Google gives CPU at the full minute and the statement counters some seconds past it, so a 60-second Query Insights increment ending 32 seconds past the minute gives 32/60 of itself to that minute and 28/60 to the one before.
`neighbour-cpu` therefore reads a window only once a sample of the CPU and one of Query Insights end after it and both hold each of its minutes, and waits for them for at most 10 minutes past the window's end.
`judge` waits the same for each minute of the instance's CPU, and both ask Cloud Monitoring again for 10 minutes where it gives no answer.
A run whose neighbour CPU cannot be read is judged without it, since no verdict reads it, and the campaign says how to read it later.
A load that sent under 95% of its calls in a minute of the hour misses, however near its target the CPU is.
A minute of a stored series with a part that no interval covers is no reading.
When an operation has tuples but no statements in a minute, the tuple target is divided across the measured table shares and sent with one synthetic statement per table receiving tuples.
The profile and run retain the zero production count beside `synthetic_statements`, the additional calls needed only in tuple-only minutes; the comparison names the affected minute without attributing a cause.
A write asks for the mean tuples a statement of its operation in that minute, on each of the operation's tables alike, but on the daemon's three tables that it upserts (`consumer_positions`, `state_publication` and `state_published`).
Postgres counts a row that `insert … on conflict do update` updates among the table's updates, and its statement is an `INSERT`: so each of those tables takes one such insert of one row for each row that the snapshot pair counts, at the multiple (`upserts` in the profile), and no `UPDATE`.
Those statements and rows come out of the `INSERT` operation's own, in each minute by the lesser of its statements and tuples, and the other tables share the rest by their counts.
A table that the daemon upserts seldom, `admission_rank` or `state_admission_blocks`, still takes a share of the `UPDATE` statements.
An insert makes rows until enough of them meet the table's checks, a delete or an update reads on from the table's first row past its last, and both pass over the rows that another write holds.
An update still writes fewer on a table of fewer rows than it asks for, as in a daemon's other tables of one row.
The comparison names each write that wrote under 95% of the tuples it asked for.
`neighbour-drive -start-minute S -minutes W` measures profile minutes S through S+W−1, with minute m running at window minute m−S; its arrays and `schedule_minutes` keep the replayed hour's minute labels.
`shape --neighbour-start-minute S` selects that start for the neighbour load, with its measured length taken from the step's duration; the schedule's sent-share check and the CPU and block comparison use only those measured minutes.
`shape --schedule FILE --schedule-start-minute M` runs that schedule in the measured step alone, from minute M; its headroom, restart, prewarm and past-60 steps run at the hour's mean rate, so a headroom step's multiple means what it says. `shape` refuses before its clone a `--neighbour-start-minute` other than M, and shape.json's `schedule` names the file, M and the steps it ran in.
The calibration's hour keeps all 60 minutes from minute 0, and a shorter window, such as its trial's, supplies no instance-tier measurement.

Google Cloud copies a disk, or any clone of it, once in 30 seconds.
Cloud SQL refuses a clone asked for sooner with 409, or takes it and leaves the new instance `FAILED`.
The campaign therefore starts a run only when each run before it that cloned the same copy has its shape, which its runner Job shows.
`prepare`, `derive` and `shape` delete an instance that a clone left `FAILED`, and ask every five minutes for a clone, or for a change of an instance's tier, disk or flags, that Google refused.
They fail after three tries, a move of `derive` after 12 tries or an hour, and a preparation after 72 tries, six hours or a quarter of the instance's life, whichever comes first.
Each refusal is one line in the Job's log, `GOOGLE REFUSED`, with Google's words and the time of the next try.

`loadgen campaign` runs the whole campaign from the issue pod: each dump's copies and shape runs as Jobs of `cluster.sh run-job --create`, keeping every Job in its `-state` directory and off its pod before its create, so that `-resume` after a replaced or lost pod makes none twice ([The campaign's records](#the-campaigns-records-off-its-pod)).
No deadline ends the pods that a run brings up: its Dispatch, listeners, hub and stand-ins stand until something deletes them, which is the run's own end while its Job lives.
So the campaign makes a second Job for each copy and each run, `<name>-end`, before the first (`cluster.sh end-run`): at a time fixed at its create, 20 minutes after the instance's `--delete-after`, it deletes the run's Job where that still runs, and then what is left of the run.
The campaign waits at most ten minutes for that cleanup Job to have one ready pod and log its run's exact name and deletion time before it creates the run Job.
If that wait fails, it requests deletion of the cleanup Job and creates no run Job.
After a crash between those creates, it applies the same wait to the matching cleanup Job it finds.
It fails, naming them, where parts named as the run's carry no run label, and ends early once the run has ended and cleared itself.
It never deletes recall evidence, the campaign's records or a part of another run.
The sweeper deletes a copy's and a run's instance `-copy-life` and `-run-life` after its create, 72 and 35 hours where they are not given, so each at its price is the most that a copy or a run costs.
`-copy-life` takes at most 191 hours, and a copy made from the prepared one, a clone, lives 35 at most.
The campaign deletes a prepared copy itself, once every run of its dump has its verdict and no other can follow, and at the latest 26 hours after the copy was ready.
It deletes a copy made from the prepared one sooner: once each of its shapes is out of its case or holds the passing runs that it needs, or in a dry run has its one run. A void run keeps that copy for the run that follows it, which the campaign says.
A process with `-google-later` deletes both by the instance's name in the copy's record, since it can list none, and leaves one past its delete time to the sweeper.
A campaign that stops or waits for an input leaves the copy, and a `-resume` after those 26 hours deletes it.
`-keep-copy d<dump>-c<copy>` names the one prepared copy that another issue clones, `d2-c1` for the second dump's. The campaign neither deletes it nor waits for it.
Who clones it deletes it with `cluster.sh instance delete`, and the sweeper deletes it at its delete time at the latest.
Its create fixes that time, so give a `-copy-life` at the start that reaches past the last clone; a second name is refused.
Start the campaign's clean-up Job with the same name ([The end of a campaign without its pod](#the-end-of-a-campaign-without-its-pod)).
A multiply still ends at most 78 hours after the prepare began, however long the copy lives.
A counted campaign also stops a preparation for its money, in one place: after the first replica, while little is spent, where the forecast of the whole preparation passes `-prepare-stop-first`. Before the fill of `search_items` the log says the forecast again, and nothing stops.
The forecasts take each part's hours from `-prepare-hours` and the copy's list price. The log also says when the first runs end against `-first-runs-by`, for which nothing stops.
`-prepare-hours` also gives five parts a limit. A part that is over its limit goes on, and the log of the copy's Job says `STEP AT ITS LIMIT`: what the step waits for, how far it is, whether the database works, and what the whole will cost. It says so again half an hour later, and then after each further half of the limit. Whoever reads it decides; the command that ends the whole campaign is at the top of `cluster/end-job.sh`. The start is refused where a copy whose parts all end at their limits costs more than `-prepare-stop-first`.
A preparation that stops, fails or reaches its Job's 85 hours writes the steps that ended to its log and deletes the copy and its 1x clone at once, also the copy that `-keep-copy` names.
A run reads its own clone, and so does the recall check that it hosts, so a copy needs to live only until its last run has cloned it.
Preparation gives its clone at multiple 1 a separate life with `-m1-life`, passed as `prepare --m1-life`.
It defaults to 12h, accepts whole minutes or hours from 30m, and never ends after the prepared copy's `--delete-after`.
Preparation prints that clone's delete time and records it as `m1_delete_after` in `prepare.json`.
If its meaning-graph build reaches five minutes before that time, preparation stops and names `--m1-life`, the time and the unfinished build.
After each replica of the copy's own multiply, `loadgen copy` posts the time at which the multiply will end.
It stops there where that time leaves less than `-after-multiply` (10 hours, for prepare's later steps) and the hours that the copy's runs take before its delete time.
`-index-allowance` (15 hours) is what that forecast adds for the multiply's own steps after the last replica.
Before each index build but the first ones, `loadgen copy` logs when the builds left will end, and stops for none.
`prepare` repeats the newest of these lines, with a line that begins with `!!!!!` where that time is after its own stop of the multiply.
The campaign refuses a `-run-life` that ends before a shape's planned steps do.
For a run that `run-job` starts by hand, start its `end-run` Job with it.
With `run-job --own-names`, output-file frames use the Job's name, which `job-files-fetch -run` takes; the generated run ID still labels the workloads for teardown.
The campaign takes a failed run's files from its log as it takes a good run's, into the run's directory below `runs/`, and so into its records.
It reads a failed run's log again at each poll while a file of it is not whole, at most 10 times, and then goes on, naming in the run's failure what did not come.
A run that ended well waits for its steps' own files alone: a file that it handed over beside them (`steps/`, `steps-job/`) and that is not whole in its log is said, and `loadgen job-files-fetch` can read it again.
`run-job` labels its pod with the caller's session and gives the session to the copy's pods, so the run's compute is charged to it.
The campaign gives every copy and head run its server's commit and the base's control the base's (`--dispatch-commit`), and refuses at its start a run whose files, such as the mix, the schedule and the neighbour profile, do not fit the Job's one Secret.
It keeps the neighbour profile gzipped, since today's one and the mix do not fit it together as plain JSON; a profile's SHA-256 is that of its JSON, gzipped or not.
The gzip schema from `neighbour-schema` is mounted byte-for-byte through the Job Secret's `data`, as base64; text inputs use `stringData`, and their combined decoded size stays within one Secret's limit.
It takes each run's verdict as it comes, once the run's measured step is done, and decides then, without waiting for other runs or for a recall check.
The base control reads `ghcr.io/cybermonklabs/legion/envoy:<base-commit>` first and reads `envoy:test-<base-commit>` only if the bare tag is not found.
Other registry failures refuse the campaign.
`checks.json`, the campaign state and the result record the selected tag and digest; the control serves that digest.
The dry run (`campaign -dry-run -seed-manifest FILE -seed-issue KEY`) fetches the replay manifest's seed, whose parts are Dispatch file artifacts of KEY, into its state through Dispatch's API with the issue pod's own credential, so no scratch identity reads a production bucket.
It carries the parts into each copy's restore pod (`cluster.sh seed-carry`, each part copied whole before the restore's `/work/seed/ready`), and the restore, which waits for them up to prepare's `--seed-wait`, checks each part and the joined dump against the manifest's `seed.dump_sha256` again before it loads them; the seed is copied at multiple 1, no copy of it is void for its snapshot, and each run's window from its copy's ready time holds as on a dump.
A campaign whose `-up-args` gives `--github-fake` starts only with `--github-fake-graphql-costs` there too, a cost table the fake can read: without it, every run would leave GitHub's GraphQL budgets unmeasured.
A run on a seed's copy stages stored pull requests for delivery reconcile's attribution pass (`replay-mix` on a copy of source kind `seed`), so the dry run on a seed starts only with `--github-fake` in `-up-args` and `--merges-per-day` in `-replay-args`, and each run's shape.json names the fake's latency and image (`github_fake`) and the rate (`merges_per_day`), each null on a run without them.
The campaign reads `-schedule FILE`, `loadgen mix-fetch -schedule-hours`'s schedule of the hour, once at its start and keeps it under its own name. Every run's measured step replays it from one start minute, which also starts a shared run's neighbour load: the minute that makes the busiest minute the window's eighth, or its last in a shorter window, with the window kept inside the hour. That gives minutes 39 to 53 for a 15-minute window whose busiest minute is 46, and minute 0 for the whole hour. The result posts the schedule's counts beside `-schedule-full-count`, where the hour's full count is posted.
The replay arguments may also name `--mix-top-up FILE`, a file from `loadgen mix-top-up` of another day's hour.
The campaign retains it with its replay inputs, and every run records its hash, source day and hour, rates and counts.
The original mix alone determines the rate multiple and load floors.
Added requests do not meet those floors and remain subject to their own route and family limits.
The shape results list each route's mix rate, given rate, offered rate, offered count and sent count.
The replay arguments may name `--mix-items FILE`, the items that production read in the measured hour.
The campaign records the file's SHA-256, and a run's Job carries it in a Secret of its own, so it is not counted with the run's other files.
The headroom steps of the measured hour take it. A step of another hour takes the file of its own hour, `--headroom-mix-items 1-07=FILE`, in a Secret of its own too, and runs without items where it has none.
A headroom step is left out where the run's runner holds `/work/steps/leave-out-headroom-F` as the step would start: write the reason into that file. `shape.json` lists it in `left_out_steps`, and the campaign's result names it with its reason.
The measured step waits before its load where the run's runner holds `/work/steps/hold-load` once the graphs are in memory and the search texts are ready: until `/work/steps/start-load` is there, and for 25 minutes at most.
The replay arguments may name `--search-profile FILE`; the campaign pins its SHA-256 and `run-job` carries the file into every runner.
Search plans and reports identify its version, observation interval, population and exclusions, retain the named day's route rates and recorded search scopes, and disclose that the newer text profile models what the replayed day does not record.
The copy supplies the words, document frequencies and real issue keys; missing classes and project-size groups are reported with their shares and stay unsent by default.
Dry runs alone add `--search-replace-missing`, replacing unavailable classes or groups while counting wanted classes separately; counted campaigns refuse this switch.
Search preparation writes its replaced and unsent estimates before neighbours or warm-up, then the driver reads a private copy/profile-bound pool file rather than scanning in the measured load.
Reports place form, scope, kinds, space-word count and maximum-lexeme-class production shares and offered and sent counts beside search times, with no new automatic verdict rule.
Each project-size group shows its wanted share, its selected copy project's actual share and its offered and sent searches.
Numeric sizes use the nearest positive project without a new tolerance, and absent small or empty groups alone require explicit replacement.
Without this file, plans and reports identify search text as a diagnostic model rather than production's workload.
A dry run with no schedule starts only as a rehearsal (`-rehearsal WHY`, with `-dry-run`). It writes no counted run, and its result and shapes reports say why it is a rehearsal, so none of its records is the dry run's.
No campaign runs a recall check: `loadgen campaign` refuses each flag of one and names it, and the result and the shapes reports say that none ran. `-no-recall-check` is still accepted, and changes nothing.
A campaign at ten times starts with two reports: the rehearsal's (`-rehearsal-report SHAPES_JSON`) and `seed-shared`'s (`-dry-run-shared SHAPES_JSON`). A table that holds `seed-shared` starts with the rehearsal's alone.
The rehearsal's report must say that it is a rehearsal's and hold a judged run, in the form of whichever commit ran it.
Whether that run was good enough is a person's reading, so the start prints the run's name, its commits and the file's SHA-256, and the campaign keeps the file under its inputs.
`seed-shared`'s report names its counted run, whose directory supplies its own report.json.
The campaign keeps that report and its run's judge report under its inputs, so a resume needs no source directory.
`seed-shared`'s shapes.json must have the campaign's completed instances-after.json beside it.
The listing must follow every run's window and the campaign's last instance step, including a copy's delete.
A missing or failed listing, or a listed instance made by that campaign, refuses dry-run completeness and names the instance's delete time.
While an instance remains, resume the finished campaign after its delete time to list again without starting a Job.
A completed listing with none of the campaign's instances left is kept unchanged.
Reports show every replay or neighbour minute above 105% of its schedule, with its sent count, scheduled count and share.
Such a minute refuses dry-run completeness alone and never voids a run.
The campaign's result compares `seed-shared`'s image, commits, servers, rate multiple and proxies beside an empty first-paid-run column for a person.
A missing report, an uncounted run or a missing deciding or void-list reading refuses the start, naming the run and the line.
The campaign posts that run's search-route degraded counts and shares by cause.
Where a cause outside the shape alone fills a route's 1% there, the campaign makes nothing until `-resume -degraded-ruling REFERENCE` records the architect's ruling.
The want of a search slot (`busy`), the stub embedder's timing and a missing or cold meaning graph count outside the shape.
The ruling can accept evidence that the shape alone caused the want of a slot; a smaller share on a different shape does not settle the original share.
A dry run makes one run of each shape, makes a void or failed one again, and ends with exit 0 once each is judged, unless no case has a shape that met its limits (exit 3).
It chooses no shape: the outcome that opens `shapes-result.md`, `post-database.md` and `post-storage.md` says so, and that no recall check ran.
`loadgen campaign` reads the catalog snapshot pair at its start, from `-catalog-store gs://BUCKET[/PREFIX]` with the issue pod's own Google identity (Cloud Storage's JSON API: the objects `snapshots/<start>.json` under it, read from the newest backwards until the pair is read) or from `-catalog-snapshots DIR`, one of the two, and keeps only the pair's two files, in its state's `inputs/catalog-snapshots`, with the source and each snapshot's time, completeness and hash in state.json; no Job takes a file of the pair, and `neighbour-schema -catalog-snapshots` builds the neighbour schema from it in the issue pod, which only the prepared copy's prepare Job takes.
A counted campaign with no usable pair, or with a pair either of whose snapshots is more than 7 days old when it starts, makes nothing and keeps no state, posting what the store or directory holds for the campaign's architect; a dry run with no usable pair runs on the profile's seed sizes, and its result says so.
`-neighbour-profile` must record the pair the campaign holds (`sizes`), or seed sizes in a dry run with none: a profile of another pair, or of seed sizes beside a usable pair, is refused naming both; `-resume` keeps the pair, however old it is by then.
Outside the dry run, each advance from 165 s after the first dump's snapshot until the read holds reads production's `transaction_count`, `statements_executed_count` and `tuples_processed_count` by database from Cloud Monitoring over the hour that ends at that snapshot, with the issue pod's own identity, and stores each page as it came (`database-*.jsonl`) with `fetch.json` in its `inputs/instance-load`; until it holds, copies are made but no counted run, and a run that waits past its 24 hours is late from its own steps.
It lists each database of the pair's newer snapshot and each other one the series name, judged by the profile's idle rule: idle where it wrote no tuple and ran at most 1.1 times `postgres`'s statements in that hour, a reading whose series hold no statement of `postgres` being refused and read again.
A neighbour database that is not idle there and had no series in the replayed hour (the profile records no `replayed_series` for it, or does not hold it), and each database the profile holds (`held`), holds every counted run until `-resume -load-ruling REFERENCE`, one ruling for every such database, which the state records with each database it covers and the result posts with why each was held; a run that wait made late goes to the next dump late for that ruling (`for_load_ruling`), counting toward no stop and no hold as one late for want of a place does, and the dry run and a rehearsal wait for neither.
The result posts the pair's source and each snapshot's time, completeness and hash, each database the newer snapshot names with its state and reason, each database's sizes and each operation's per-table write shares as the profile took them, each idle database with its series, each database the profile holds with why, and each database of the first dump's hour with its load and whether it is idle, and no column, index or constraint definition; it and `post-database.md` name the stored pages and `fetch.json` to attach to the issue.
A held shape the database owner sends to the window's ruling (`-held-ruling SHAPE=window:REFERENCE`) posts a question with each step's start and end at multiple 1 (`-dry-run-steps`) and at ten times (`-ten-times-steps`, else the dump's prepared copy's); `-resume -window-ruling SHAPE=first|stop:REFERENCE` answers it.
What this guide says below of a recall check in a campaign describes code that no campaign's start or resume reaches.
Its checks take `-recall-launcher` with `-recall-command`, its three original `-recall-input` files and `-recall-commit`.
The prepared writer passes the copy's DSN, its address, production's address, the head and main commits, the copy's multiple, the depths and constants, the neighbour and instance prefixes, the copy's `frozen_at` and each `-recall-value` through `CB_RECALL_*` environment variables.
`-depth-constant` maps each value from the server build: a `PKG.NAME` constant or a field such as `store.MeaningGraphKinds[issue].L`, read by `loadgen meaning-bounds -constant` at the dump's server commit.
A campaign starts only with a check version whose every input a dry run passed.
A counted copy's check waits up to `-ready-max` (default 30 minutes, counted in its host's pause and the check's bound) for the copy's fill and pass indexes; a counted copy found not ready is posted to the architect as an order fault on its host and takes the no-result route.
The campaign takes each copy's ready time from its copy.json, passes each shape run its own copy's copy.json (the A' copy's for its runs, the prepared copy's for every other) and `--start-by`, and stops no campaign on a late dump: a copy whose restore would start past its 24 hours makes nothing and its runs move, and a copy the sweeper deleted before it was ready or before a run's clone moves the runs that depend on it (`-copy-died` to shapes-report); two such dumps in a row for one copy wait for `-resume -copy-ruling KEY@SNAPSHOT=REFERENCE`.
A copy `prepare` made (the prepared copy, the A' copy or a restore straight onto a disk, each of which runs the fill and the wait above) whose prepare.json shows its search index build failed, a `search_items_search` that does not end with the head's `USING gin (project_key, kind, search) WITH (fastupdate=off)`, or `search_items_search_next` or `search_items_search_old` left makes no clone: the campaign posts it with that read for the head's architect and the database's architect, in its output and its result, and holds its derives and runs, unplaced, until `-resume -search-index-fix COPY@SNAPSHOT=REFERENCE`; a run that wait makes late goes to the next dump late for that fix (`for_search_index_fix`), counting toward no stop and no hold.
Where a copy's prepare.json holds `graph_reads`, the depth of the graph walk that it chose goes into each run of the campaign at the server's commit as `--dispatch-env`: one depth for all, since the shapes are compared with each other. Where no depth passed on a copy, none was read, or it chose another than the campaign's, every queued run waits until `-resume -walk-depth REFERENCE[,NAME=VALUE]...`, and a run that wait makes late counts the same way (`for_walk_depth`).
Each `derive` and `shape` takes the prepare.json of the copy it clones from (a derived copy's runs, its prepared copy's) as `--prepare-record` and refuses, naming the copy, one that breaks that rule unless it is given the fix as `--search-index-fix`.
The result posts each run's `shape.json` steps with both times and each shared run's `neighbour-cpu.md`; `-job-deadline` must outlast an instance's 35-hour life, and `-ten-times-steps` takes only a record whose steps each give `step`, `started_at` and `ended_at`.
A fix that the check's owner names (`-resume -recall-fix COPY@SNAPSHOT=REFERENCE`) runs after its host's last step, on the instance the host kept for it while its life holds a full bound; a fix that is a later version of the check (`-recall-version-command`, `-recall-version-input` and `-recall-version-commit`; with `-server-commit`, a server-code fix) runs from then on, bounded at its own `-recall-version-time`, each record naming its `check_version` and `fix`.
A version that takes a new input runs no attempt until `-resume -recall-version-dry-run` brings the record of `-dry-run -recall-only`, the dry run's recall part alone.
A failed recall-part record cannot start a campaign.
An input refusal in the recall part is emitted for the campaign's architect; a waiting fix remains unproved until the corrected-input dry run passes.
A no-result check emits its `E` and error diagnostics before the campaign creates its retry.
A check that missed voids the runs of its copy and of that copy's clones on its dump; the runs of a copy whose own check passed count.
While a miss stands at the campaign's server commit, the campaign names no shape: the runs under way end and are judged, no queued run starts, and the campaign stops (exit 3), naming the copies that missed, those that passed and the commit.
The architect and the check's owner decide by hand which of the two stands.
`-resume -recall-decision COPY@SNAPSHOT=pass:REFERENCE` on the missed check takes it as a pass, and the campaign goes on on the same dump; `miss:REFERENCE` records that the miss stands, and the campaign stays stopped.
The campaign asks for no new server commit: a next dump takes one only where they give it, as `-server-commit`, `-base-commit` and `-dispatch-image` beside that dump's flags, at whatever depths it has.
The runs of the commit before it then count no more, and none of its queued runs is made, since every run goes again at the new commit.
Each run's hub claims are sized stream by stream from the dry run's measured growth, and a run starts only where its stores fit the namespace's storage and claim quota as read before each start, and [every other line of the quota](#the-room-a-run-asks-for) has room for it.
A stream that is smaller at its last read than at its first counts as growth 0.
A stream read only once has no growth reading: the dry run goes on and marks it `unmeasured` in `hub-growth.json`, a run's store holds the stream's whole `max_bytes`, and a campaign whose `-hub-growth` holds an unmeasured stream with no `max_bytes` is refused at its start.
A dry run fails where one of its runs measured the growth of no stream.
`loadgen shapes-report` decides the shared and alone cases apart, each with its own ladder, gives each case's second run to its cheapest first-run pass with a verdict (a shape still pending, late or held gets its own once it passes, at no more than the shape holding the case's second run), and breaks a tie at one price on the highest CPU p95 of the counted runs.
It moves late runs to the next dump and holds a shape late on two dumps in a row, each time not for want of a place.
A run is late for want of a place only where every place it could take, with room for its store, was held by runs ahead of it in the order until too late for its clone and patch while its own steps would have fitted with a place free; otherwise it is late from its own steps (its verdict wait, n4-48's move, its clone, its patch or its prewarm), whether or not a place was free, except that a second run late only because its case's verdicts wait on a recall check that counts toward no hold counts toward no hold.
It voids a run whose report leaves a deciding line unmeasured (the database's CPU lines, which need every minute of the window, or a gated search line) where no other deciding line misses its limit; beside a missed limit, that run counts as a fail.
It voids a run that started sending load more than 24 hours after its copy was ready, and a copy whose build (its restore) started more than 24 hours after the dump's snapshot, whose runs move to the next dump with no stop and no hold, as do the runs of a copy the sweeper deleted before it was ready or before their clone.
It reads both bounds from the judge's `copy.snapshot_to_build_hours` and `run.ready_to_start_hours`, checked against shape.json's times: a run start more than 60 s apart is a harness fault posted for the architect, the run pending until it is resolved, and a seed's unmeasured lines leave the decision to shape.json's times.
A run that has not written its shape.json yet is judged by copy.json's `ready_at` and run.json's `replay_start`: with no such time it is pending while its Job runs and its copy.json is not read, and void once its record is whole.
It makes a case wait on any stop until its resolution is posted (a counted rerun, the database owner's `-held-ruling SHAPE=stop|first|window:REFERENCE`, the window's `-window-ruling SHAPE=first|stop:REFERENCE` on a hold the owner sent there, or `-stop-resolution`), and keeps the verdict of a run whose Job ended after its step 2 (`-job-ended`), posting the readings it lost and owing the taken shape one run of that kind on steps 1, 2 and the lost steps (`next_dump`'s `steps`).
shapes.json and SHAPES.md post what the named shape is worked out from: each case's shapes in the order the choice reads them and its named shape's price, the alone case's with the other databases' own instance, each run's `counted` with its pass or fail, each shape's state with its posted resolution, and each shape's `cpu_p95`, the highest of its counted runs, all unrounded.
For every run they also post when its warm-up ended and by what, with the disk-read and CPU readings that decided it (state.json's and run.json's `warmup`).
The end is `settled`, `limit`, which SHAPES.md marks in bold as not settled, or `by_hand` for a file that no campaign touched.
Where the campaign kept no end, the replay's own record gives it (summary.json's `warmup`), without invented disk-read or CPU readings.
Each shared run's `disk_reads` adds to what its disk read in each minute what the other databases read below their target, since a load whose tables lie in memory reads less than production's databases do at the multiple, and sets the sum beside the disk's limits on operations and bytes.
It changes no verdict: a minute past a limit in a run that passes is the database owner's to read.
It names the cheaper case's shape and its layout, marks the shape whose runs are the layout and search-load runs (`-taken`), and holds no verdict for a recall check: where it is given no record of one, shapes.json's `recall_check` and SHAPES.md say that none ran.
A record given by hand (`-recall`, `-host-lost`) still decides for its copy's runs: no result moves them to the next dump, and no pass on two dumps in a row stops them, and the campaign for the prepared copy (`copies_stopped`).
It names no shape while a check that missed stands at the campaign's server commit, and counts the runs of each copy whose own check passed (`recall_missed`).
It counts the runs of a copy whose check was stopped at its limit with no form below its floor, where no check at that server commit missed, and calls the named shape provisional ([the check's limit](#prepared-recall-binding-and-retained-claims)).
With `-recall-not-gating`, which a dry run gives it, no shape is chosen and a record given by hand gates no verdict either: SHAPES.md's first lines and its decision say so, and shapes.json's `named` is only the shape at which the rule ended.
`campaign-plan` clones each run once a place is free and its copy is ready (`-copy`), recording `copy_fits` and `clone_fits`, takes n4-48's move as `-move COPY=NAME[,NAME...]@END` (the move holds no place, and its runs' window runs from the prepared copy's ready time), puts the first runs ahead of other runs among runs that can start (`-wave NAME:KIND`), and plans an owed run on its steps alone. Run by hand, it holds a copy's recall check after its host run where `-recall-time` and `-recall-copy` are given, which a campaign does not.

The campaign reserves up to 2h for the initial warm-up of every shape.

With `-after-hour D` it puts item 2's time between the measured hour and step 3 of each run but the base's control, so the waves and the headroom steps' fit to each later replay's start-by count it. The campaign gives it item 2's bound (`-after-hour-bound`, default 20m, recorded in the state; a higher one needs INFRA-7170's architect) plus the dry run's times of the collection and the restart (`-after-hour-collection`, `-after-hour-restart`, each required but with `-dry-run`), and each run at the head's build `--after-hour-bound`.
With `-connection-memory-split NAME=DURATION` it adds the split's step after the headroom steps of that run's first run, and of no other; the campaign's flag of that name takes the shape alone and works out the time.
Once a run's files are in, the campaign posts item 2's times and how long the related-terms pass waited after the first restarted pod started, or that item 2 was lost or did not run and why; a dry run fails on a mark at the bound. shapes-result.md posts, for each run, item 1's count (seconds counted, the largest, missed and failed, to its end), item 2's counts before the restart and at the first ready pod, its two reads with any mark and its times, and item 4's lines, size, each pod's coverage and each write taken after a restart with both times, each or that it was lost and why; none of them changes a verdict or the named shape.
While the index swap is owed (once, and once more for each `-resume -swap-again REFERENCE`, a request of INFRA-7302's architect), a first or second run of n4-48-inrow at the head's build takes the swap's bytes, the hub growth's 2 hours beside its full store, only where the room holds both after the running runs' stores and the waiting runs' least stores, and only then is given `--swap-index swap`; a run that cannot take them is no host, and the dry run's such run is given `--swap-index first-commands`. The campaign answers a host's ask go only where no run waits for a place, the host's own recall attempt is done, no recall result of its copy waits for a fix or a decision, and the host's instance's life less an hour holds the servers' start's 15 minutes and the swap's 2 hours; otherwise skip with why, and the next such run takes it. A started swap's yield and fix-room files end it as they end step 4. shapes-result.md posts each host's swap-index.json, or why it ran none; none of it changes a verdict or the named shape.
A dry run that ends with no host having run the swap's first commands fails, naming each host and its refusal or end, as it fails on a mark at item 2's bound; since a dry run's checks gate nothing, no recall result of its copy waits for a fix or a decision there, and none refuses its host.
A dry run fails too where a shape has no run that holds its run.json, its shape.json and the report of every restart step (`prewarm-<id>.json`), whatever the measured hour's verdict; the failure names each run with what it lacks.
shapes.json carries the same: each run's `planned_records` and `planned_records_lacking`, with a decision that calls the dry run not complete while no counted run of a shape holds them all, and a campaign that starts with such a report of `seed-shared` (`-dry-run-shared`) is refused.
shapes-result.md lists, for each run that ended, the files of its last steps that it did not keep, each as missing or as not applicable with the reason: run.json, verbs.json, shape.json, related-checks.json, round-trip-after.json, server-speed.json, network-limit.json, kept-lines.json, kept-lines.jsonl.gz and each restart step's report.
shapes-report reads `neighbour.json` and `neighbour-cpu.json` strictly as their writers write them: a shared run with no `neighbour.json` lacks a deciding reading, it is short where its lowest minute sent less than its floor of the schedule, and SHAPES.md's neighbour rows give the hour's CPU ratio and the ratios in the target's p95 and highest minutes, with their times, and the ratio of the total of blocks, which no line judges.
It copies each run's summary.json `mix.schedule` (each source minute's factor, offered, dropped and sent, as the replay counted them) and `mix_sha256` into shapes.json, and a run is short where its replay sent under 0.95 of what any minute of its schedule offered, which the judge's whole-window `load.sent_over_offered` lets pass. With `-schedule` and `-schedule-start-minute`, the campaign's, it voids a run (class `replay_not_spread`), whatever its lines say, whose record is missing, is of another schedule or start, or planned over 5% more or fewer requests in a minute than that minute's factor gives. With `-rehearsal WHY`, shapes.json carries `rehearsal` and SHAPES.md opens with a line saying the report is a rehearsal's; a rehearsal may give no `-schedule`, and then a run on a copy of the replay seed is not held to one.
`cluster.sh catalog` runs `loadgen catalog-fetch` in a Job whose Google identity the Cloud Billing Catalog API accepts, which writes the Cloud SQL SKUs of us-west1 and us-central1 (`-regions`) to one file; `loadgen shape-price -catalog` prices each shape from that file, regional in us-west1 at 730 hours with the zonal, committed-use and us-central1 prices beside it, and prices the neighbours' own instance at the calibration's tier for a shape that runs Dispatch alone.
A calibration that missed a limit is refused there and by the campaign.
`-neighbour-tier-ruling VALUE,REFERENCE` lets one miss stand, the CPU of the target's highest minute up to VALUE times its target, and the campaign's state and result page then name the miss and where the ruling is written.

`-first-alone SHAPE[,SHAPE]` starts only those shapes' first runs and the copy moves they need.
Every other run and copy move waits for `-resume -first-passed REFERENCE`.
The reference may arrive while the first runs still run.
Without `-first-auto`, this hold has no time limit.

For a counted campaign, `-first-auto -first-alone SHAPE` starts one shape first, including a shape on a derived copy.
The campaign makes only that shape's move before its first run.
It records and prints a review cutoff before creating the first run's Job.
The cutoff uses the actual copy ready times, the planned remaining runs, their maximum initial warm-ups, their freshness windows and the copies' deletion times.
`-first-cutoff RFC3339` can only shorten it, at start or with `-resume` before the first run's Job exists.
The cutoff remains in the state across a restart.
The state names the first Job that freezes the cutoff.
Recreating that Job does not permit a later cutoff.
The gate belongs to that dump.
If its first run counted or its gate released, a later dump has no first-run gate.
Otherwise a later dump gets a new cutoff from its own times and no earlier freeze.
A `-first-cutoff` applies only to the dump for which it was given.
The other planned runs start on a pass, or at the cutoff after a failed or still-unjudged window.
A void run, failed Job or missing result releases them immediately, with `ep-32-cache` first.
The campaign does not invent a replay or replace a failed run's copy.

Before the cutoff, `-resume -first-pause REFERENCE -first-review RFC3339` records one concrete repair pause with a fixed future review time.
At that review the campaign starts only the planned runs that still fit this dump's copies and their unchanged lives.
A planned run costs at most its instance life times its price, already included in the launch forecast.
This rule needs no separate dollar flag.
Runs that need another dump, another copy or a longer life wait by name for a new forecast.
The review time cannot move later.
`-resume -first-defect REFERENCE -first-review RFC3339` instead records a common defect.
Its review time never releases runs automatically.
`-resume -first-passed REFERENCE` ends that hold once the defect is fixed or the runs are shown to count.
A common defect remains held across dumps until that word.
An expired copy's queued runs become late under the existing rules and can move to the next dump.
Neither a cutoff nor that reference bypasses a known invalid copy.

The first-run hold limits the cost of faults in a new image or dump to the first runs' instances.
`-leave-instance SHAPE[,SHAPE]` leaves the instance of those shapes' first runs up when they end well, for a test of the operator's; each is deleted at its delete-after unless the operator deletes it sooner, and a failed run's goes as any other's does.

A case names no shape, adds no ladder tier and names none until a run of each of its shapes is judged.

## What one database session takes

Cloud SQL shows no process's memory: it refuses `pg_log_backend_memory_contexts` to the run's login and gives no `/proc`.
So a run divides what the whole instance's memory in use falls by, once sessions have gone, by how many went.

Google gives an instance's memory by component, in percent of the whole and once a minute, as `cloudsql.googleapis.com/database/memory/components` ([the metric](https://docs.cloud.google.com/sql/docs/postgres/admin-api/metrics), [each component](https://docs.cloud.google.com/sql/docs/postgres/optimize-high-memory-usage)):

- `usage`: what PostgreSQL's processes hold, `shared_buffers` among it.
  It is the memory in use here.
  `shared_buffers` stays in use while no server runs, so it cancels out of each difference.

- `cache`: the operating system's page cache, which is the file cache here.

- `free`: memory in no use.

`loadgen connection-memory` takes each component's part of the three together times `database/memory/quota`.
It writes *connection-memory.json*, with a reason in place of each figure it cannot give.
The campaign runs it beside `neighbour-cpu`, waits as that does for samples Cloud Monitoring does not hold yet, and goes on without it where it fails.

**Every run** gives one figure for all sessions.
The measured step only looks: it ends no session and holds no state.

- As the drain starts, with the neighbour load gone and every Dispatch process up, `loadgen connection-memory-states` counts Dispatch's sessions by pool, each with its `backend_start`.

- *connection-memory-states.json* holds that count and two states: `drain`, to the servers' stop, and `stopped`, from their stop to the next read of the instance.

- The mean for one session is the fall from the first state to the second over the sessions counted.
  The drain lasts 70 s and holds one or two of the metric's samples, so the samples are read as they are, 5 s or more inside each state, and the file says how many there were.

- The file also holds the instance's `huge_pages_status`, read once after that count (`huge_pages`), or why it could not be read.
  Without huge pages the page tables of each session are part of what one session takes.

- The file cache is the last sample in the window's last 2 minutes.

**One run** tells the shared pool's sessions from the others: the first run of the shape that `loadgen campaign -connection-memory-split SHAPE` names, which gets `shape --connection-memory-split`.
After the headroom steps it replays once more, as the step `memory`, at the measured rate for `--headroom-duration` and with no neighbour load.
That step waits for no meaning graph and has no judge's input, so it can void neither the run nor a later step.
Three states of three whole clock minutes follow its drain, and *connection-memory-states-memory.json*, the one file it ships, holds each one's times and its sessions at both ends:

1. `step_end`: Dispatch as it stands.

2. `shared_ended`: after `pg_terminate_backend` of each session of the shared pool.

3. `stopped`: after the servers' stop, once no session of Dispatch is left.

Only the whole minutes inside a state count.

- One shared session is the first fall over the shared sessions that went, told by pid and `backend_start`.

- One other session is the second fall over the sessions there at the end of `shared_ended`: the other pools' and the fresh shared ones.

- Dispatch opens fresh shared sessions during the second state, which hide some of the first fall.
  So the figure for one is a little low, and `shared_mib_at_most` takes each fresh one for a session of the others.

- Where the fresh ones come to more than a quarter of those ended, only the mean over all sessions is given.

The split is a step of its own because ending sessions in the measured step could change its verdict: the judge takes each server's last figures from the lines it logs as it stops, after the window, so the errors of ended sessions would count.

A session's pool is its `application_name`, and the shared pool's sessions have none.
A server that leaves other pools without a name too gives one group, `unnamed`, for all of them.
The harness's own sessions, `loadgen-*` and `psql`, are left out.

SHAPES.md posts for each run its sessions by pool, the MiB for one, whether its instance has huge pages, and the file cache, and for the run with the split its two figures.
It names each of these that a run lacks, with why.
Beside each run's own fall it sets what those two figures give for that run's sessions, which is the check on them.
No verdict reads any of this.

The split adds a warm-up, the headroom step's length and 15 minutes (three states, each of at most a partial minute, three whole ones and a minute for the sessions to go) to its run: 1 hour with the 30-minute warm-up and a 15-minute step.
`campaign-plan`, the room the run's life leaves for a pause or a recall check, and the hub's claims all count it.
The clone's `--delete-after` stays 35 hours after its create, and `-job-deadline` must still outlast that.

## The room a run asks for

Before the campaign makes a run's instance, in a dry run too, it holds the run to every line of the namespace's ResourceQuota: CPU, memory, ephemeral storage, volumes, claims, pods and Services.
A run that lacks room on any line waits, and one line on stdout names the line, what is free and what the run needs, once each time the line changes.
A run that the whole quota could not hold is refused before anything is made, or before its wave.

A run that waits for room counts as one that waits for a place.
So a run under way ends its prewarm step early and skips its later ones for it, and a run of n4-48-inrow refuses the index swap while one waits.
A dry run whose table has n4-48-inrow fails where no run did the swap's first commands: give it the quota and the `places` that no run still waits when n4-48-inrow reaches its swap.

What a run asks for comes from the manifests that it applies: `cluster.sh shape --print-requests` renders them at the run's flags and adds up their requests, with no call to the cluster, and counts the run's `end-run` Job with them.
It counts a run's most: every standing pod, the Job that runs `cluster.sh`, one more Dispatch pod with its proxy, which a roll or a killed pod's replacement starts, and one pod of each Job that comes and goes (the migrate probe, the SQL pod and the scratch-instance tool).
A pod below 500m of CPU or 512Mi of memory counts as that much, to which Autopilot raises it.
The host's recall check runs in the pause after the measured step, when no roll is under way, so its pod fits in the place of that one more Dispatch pod; its claim is counted apart.
`derive --print-requests` does the same for a move, whose request counts once its Job is made; a prepared copy's Job waits for no room, and what it has yet to take is not foreseen.

What is free is the quota's line less what it already counts, less what each Job under way asks for and has not taken yet.
Where several quotas set a line, the one that leaves the least decides; a quota of pods with a priority class is passed over, since no pod of a run names one.
`-room-reserve LINE=AMOUNT[,...]` (for example `cpu=21,memory=51Gi`) is taken off for the namespace's other tenants, whether or not their pods are running; `-resume` keeps it, or takes a new one.
`-campaign-storage-cap` still bounds the volumes of a counted campaign beside the quota.

## The servers of a run

The shape table's `fleet` gives every run's Dispatch servers: `args`, flags of `up`, `places`, how many runs go at once, `differences`, how these servers differ from production's and why, and `larger`, the fleet of the one run that repeats a run void for a server's CPU.
Each run's record and the Fleet column of the report carry `differences`.
For ten times production's requests:

```json
{"name": "three-web-two-workers", "places": 2,
 "args": ["--layout", "split", "--api-replicas", "3", "--api-cpu", "9", "--api-memory", "24Gi",
  "--worker-replicas", "2", "--worker-cpu", "16", "--worker-memory", "47Gi", "--sql-proxy-cpu", "4", "--sql-proxy-memory", "2Gi"],
 "differences": ["a worker has 16 CPU where production's has 9: a lease puts a loop's whole work on one worker, and a throttled worker would hide load from the database"],
 "larger": {"name": "three-web-two-workers-larger", "places": 2,
  "args": ["--layout", "split", "--api-replicas", "3", "--api-cpu", "16", "--api-memory", "24Gi",
   "--worker-replicas", "2", "--worker-cpu", "16", "--worker-memory", "47Gi", "--sql-proxy-cpu", "8", "--sql-proxy-memory", "2Gi"],
  "differences": ["a worker has 16 CPU where production's has 9: a lease puts a loop's whole work on one worker, and a throttled worker would hide load from the database",
   "a web server has 16 CPU where production's has 9: the run repeats one that was void for a server's CPU"]}}
```

As in production, the servers that answer requests run apart from the workers, and each has the memory of its role there: 24Gi for a web server and 47Gi for a worker.
Each web server has its own four search slots, connection pools and caches, so one server of the same CPUs makes searches wait that several servers answer at once.
9 CPUs are the size of each of production's web servers.
One server used 8.4 CPUs at its p95 minute at ten times, so three of 9 hold the load, and two of them do while the third is gone.
**Difference from production:** a worker has 16 CPUs and not production's 9, since a lease puts a loop's whole work on one of the two, and a throttled worker would hide load from the database.
A build without the roles is refused: each of its servers would run every role.

Two parts of a step show an uneven or a partial view of several servers.
Service `dispatch` gives each connection, not each request, to a server, so read each server's `void.dispatch.<pod>.cpu_p95` for an uneven share.
A step's `cpu.pprof`, `heap.pprof` and `goroutines.txt` hold one server, the one that Service `dispatch-pprof` gave the driver.

## The Cloud SQL Auth Proxy

Production's Dispatch reaches its database through Google's Cloud SQL Auth Proxy, a sidecar that encrypts each connection, so a run that connects directly on port 5432 leaves the proxy's part out of its CPU figures and the database's.
`shape` and `calibrate` take the proxy with `--sql-proxy-image`, `--sql-proxy-service-account` and `--sql-proxy-admin-address`, all three or none.
Each pod with a proxy runs it as production's does: a native sidecar on `127.0.0.1:5432` with `--private-ip`, its client connecting there without TLS and with the same login.

| Flag | What it gives |
| --- | --- |
| `--sql-proxy-image REF:<version>@sha256:<digest>` | The image. Its tag names the version that the campaign's report holds to production's. The sampler reads the proxy's CPU with a shell in its container, which `<version>-alpine` has and the plain `<version>` has not: with the plain image the run goes on, its proxies are unmeasured and it is void. |
| `--sql-proxy-service-account SA` | The ServiceAccount of the pods with a proxy. Its Google account needs the right to connect to the scratch instances, and its identity comes from the metadata server, so no token is mounted. |
| `--sql-proxy-admin-address IP` | Where those pods resolve `sqladmin.googleapis.com`, from which the proxy reads its instance. |
| `--sql-proxy-cpu N`, `--sql-proxy-memory NGi` | The proxy beside each Dispatch server: 12 CPUs and 4Gi by default. A fleet of several servers gives each one less in the shape table's `args`. |
| `--driver-sql-proxy-cpu N`, `--driver-sql-proxy-memory NGi` | The proxy beside the driver, which the neighbour load goes through: 16 CPUs and 4Gi by default. |

The namespace's egress must reach the instance on port 3307, where the proxy connects, beside 5432.
The driving pod asks for its own CPUs and its proxy's, more than the 30 that Autopilot's default class gives a pod, so a run with the proxy needs `--runner-compute-class`.
The connection name is made of the tool's line of the instance that the run made: the project of its `privateNetwork`, the region of its zone and its name. No flag gives it.
An instance on another project's network (a Shared VPC) would get that project's name, and the proof below would stop its run.

Dispatch's servers and `neighbour-drive` go through the proxy, and so does `server-round-trip`, which times the way that Dispatch's statements go.
Every other connection of the run stays direct, since none is part of the load it measures: the target guard, the migrate step, the seeding, the SQL pod, `seed-finish`, the graph waits, `pg-statements`, the GitHub fake, `server-network` and the recall check.

Each target guard of the run also proves that the driver's proxy reaches the server that the direct address does (`loadgen copy -check-target -proxy-address`), first in `up`, before Dispatch starts.
It compares the two servers' `pg_postmaster_start_time()` to the microsecond, and looks through the proxy for the session it holds on the direct address.
A system identifier would not tell the instances apart, since a clone keeps its source's.
A difference stops the run and names both, and the run deletes its instance.

The sampler reads both proxies as the roles `dispatch-sql-proxy` and `runner-sql-proxy` of cgroup.jsonl.
judge-input.json's `sql_proxies` keeps each one's cores and throttled seconds by minute, and the judge posts `sql_proxy.<pod>.cores.mean`, `.cores.p95_1m`, `.cores.max_1m`, `.cores.limit` and `.throttled_s`, none of them gated.
A run is void (class `sql_proxy`) where the CPU of a proxy, beside a server or beside the driver, is at 90% of its limit or more at p95 over the window's whole minutes, by the rule that holds for the servers' own CPU: `void.sql_proxy.<pod>.cpu_p95`.
That line is unmeasured, which voids the run too, for a proxy with no whole minute of good samples or no limit, and `judge-input -sql-proxy`, which a run with the proxy gives, names each Dispatch pod's proxy and the driver's that cgroup.jsonl holds no sample of.
A run without the proxy has no such line.
shape.json and calibrate.json record the proxy as `sql_proxy`: its image, its connection name and the CPUs and memory of the servers' and the driver's, or null.
For each proxied calibration trial and hour, `calibrate` ships `<neighbour-file>-cgroup.jsonl` beside its JSON.
`neighbour-drive -sql-proxy` records the connection path in that JSON.
`neighbour-cpu` reads those samples and applies the same Auth Proxy CPU rule as the shape judge.
Its `void`, `void_reasons` and `sql_proxies` record the result.
A void calibration supplies no tier, cannot serve as an earlier tier run and cannot set reads through `neighbour-profile -trials`.
A shape's run.json records the same, since it ships with the measured step: the campaign judges a run from then on, and its shape.json is written at the Job's end.

`loadgen campaign` takes the same values as `-sql-proxy-image` and so on, with `-sql-proxy-version`, the version that production runs, and is refused without them unless it is a dry run.
`loadgen shapes-report -sql-proxy-version` reads run.json, and voids a run (class `sql_proxy`) whose servers, or whose neighbour load, connected directly or through another version, whatever its lines say.
A dry run may connect directly: none of its CPU figures is used, no run of it is void for its connections, and its shapes-result.md says how it connected.

## The end of a campaign without its pod

`cluster/end-job.sh` makes the Job `clean-<campaign>`, which deletes everything that is named for a campaign, in the namespace and in Cloud SQL, with no process outside the cluster.
Start it before the campaign's leading Job, the Job with the label `dispatch-loadtest/role=campaign-lead`; with `--create` it returns once the Job's pod has read the namespace, and only then may the leading Job start:

```sh
cluster/end-job.sh --campaign ID --at 2027-01-02T18:00:00Z --namespace NS --image REF@sha256:DIGEST \
  --instance-prefix P --tool-configmap NAME --tool-key KEY --create
```

The deletion begins `--after-lead` (2 hours) after the last leading Job ended or failed, `--after-wait` (12 hours) after its `podFailurePolicy` ended it on a code that waits or after it went away, and at `--at` at the latest.
A leading Job that runs again takes the clock back.
Until then the Job deletes nothing, and its log names the claims it keeps and until when; the time kept ends at `--at` too, so set `--at` that long after the latest end you expect.
The records' claim and each evidence claim go as well, with no look at a recorded disposition: restore the records with `loadgen campaign-records -out` before.

The leading Job goes first, then what makes objects, then the rest with the claims last. Once no Job and no pod is left the instances go too, by the deployment's scratch-instance tool under the restore identity.
Before the first delete the log holds every name and each claim's disk.
A name is found by the pattern `<campaign>-`, alone or after `migrate-`, `dispatch-copy-`, `dispatch-copy-prepared-`, `word-` or `data-`, an instance's by the deployment's prefix and then `<campaign>-` or, a prepared copy, `prepared-<campaign>-`, and compared once more without a pattern before each delete; where one does not fit, the pod ends with an error and deletes none of them.
`--keep-copy d<dump>-c<copy>`, the campaign's own `-keep-copy`, leaves that prepared copy's instance and the Secret with its login, whichever rule began the deletion.
It leaves them only where the copy is ready: the campaign writes that on the copy's Job, as the annotation `dispatch-loadtest/ready-copy`, once it has read the copy's `prepare.json`. Any other copy goes with the rest.
Where the ready copy still has the large machine of its build, the Job tries again to bring it to the small one. While that fails, each pod ends with an error and a last line `LARGE MACHINE STAYS` with the copy, its machine and its price an hour, and after 20 such pods the Job is `Failed`.
Who clones the copy deletes both with `cluster.sh instance delete`, and the sweeper deletes both at the copy's delete time, which the log names.
Each pod has 55 minutes, and the next one goes on with the start that stands on the Job.
The last line of the log is `DONE <campaign>` with the start, the end and the seconds.
Where an instance, a Secret, a claim or a snapshot still carries the campaign's ID in its name, a label or the annotation `dispatch-loadtest/campaign` in another form, the pod deletes none of these, names each and ends with `NOT EVERYTHING IS GONE` instead; a later pod says `DONE` once they are gone.

## The campaign's records off its pod

`loadgen campaign` keeps its records on the PersistentVolumeClaim `<campaign>-records` of `-namespace`, 10 GiB, which its start makes, with a pod of the same name that mounts it, before anything else in the cluster.
Both are labelled `app.kubernetes.io/part-of=dispatch-loadtest` and `dispatch-loadtest/role=campaign-records` and carry no `dispatch-loadtest/run`, so no run's teardown selects them.
`-context` names the kubeconfig context of that namespace's cluster, and `state.json` keeps it. The program and `cluster.sh` name no context to `kubectl`, so a start and each `-resume` are refused, before they make or read anything in a cluster, where the current context is another.
The claim's annotations name the campaign, its issue, the absolute path of its `-state` and the pod's image.
Each save of `state.json` stores, before the campaign acts on it, `state.json` and every file of `inputs`, `dumps`, `runs`, `prices` and `reports` and the campaign's own files beside it: only the bytes the claim lacks, then a manifest of each path's SHA-256, size and mode under a new generation.
The claim takes a write only over the manifest the campaign last held, and the campaign goes on only once the claim answers with the new manifest's SHA-256.
A write with no such answer is tried once more, within 15 minutes for both, with the pod made again on the same claim where it is gone; a write that landed and lost its answer is recognised by the process's own name in the manifest.
Where that fails too, or another process wrote the claim since, the campaign stops before the act with that error.
No write makes the claim again: a missing claim is lost records, and an error.

These parts of `-state` are never stored, and a resume does without them:

- `seed-parts/`: fetched again from the seed's issue, each part's hash checked.

- `recall-private/` and `recall-local/`: an attempt's private files and its local recovery, taken again from its own evidence claim.

- `recall-stages/`: the prepared check's source tree and binary, built again; an attempt recorded and not yet made goes on only where the new binary has the recorded SHA-256.

- `inputs/catalog-snapshots/`: read again by name and SHA-256 from the campaign's own source, only where the neighbour schema is not made yet.

- the seed carriers' logs.

`-rules-seed-dsn-file` under `-state` is refused.
The files `-up-args`, `-replay-args` and `-prepare-args` name for the Jobs to carry are kept under `inputs/<flag>/`, each under its own name, and a stand-in's sample there holds only the fields the stand-in reads (`loadgen sample-filter`).

The start prints the claim's name and the command that takes the campaign up on another pod:

```sh
loadgen campaign -resume -state /absolute/campaign-state -namespace NS -context CONTEXT -campaign ID
```

With an empty or absent `-state` it restores the records there, all of them or none, each file's hash checked, and goes on as any resume does.
It refuses another path than the campaign's own, since the state holds absolute paths, and names each input outside `-state` that the pod lacks: `-repo`, `-cluster-sh`, `-harness-loadgen`, `-rules-seed-dsn-file` and the directory of `-recall-build-lock`.
A `-state` that holds a state is compared with the claim first: where the claim is ahead, the resume is refused, and the state must be moved away for the claim's to be restored.

The claim counts against the namespace's quota and `-campaign-storage-cap`, as a run's do.
At the campaign's end its pod is deleted and the claim stays, which `instances-after.json` and `shapes-result.md` name as left, with why.
`instances-after.json`'s `left` and the printed output also name each Cloud SQL instance the campaign leaves on purpose, with why, the time the sweeper deletes it (`delete_after`) and the `cluster.sh instance` command that deletes it sooner.
Those are each copy's instance that is still listed, a failed copy's among them, and a run's clone kept for a fix of its copy's recall check.
`loadgen campaign-records -namespace NS -campaign ID -out DIR` restores the records into an empty directory, to read or compare them, and changes nothing on the claim.
`loadgen campaign-records -namespace NS -campaign ID -delete -disposed OPERATOR-STATE` deletes the records' pod and claim alone, and refuses, naming each, while an attempt's evidence claim the records name is in the namespace or has no published deletion among the `recall-dispose` operator directories given.

## A campaign carried by a process with no Google identity

A Job in the cluster can carry a campaign with Kubernetes alone, from the campaign's records, between two processes that read at Google:

1. `loadgen campaign ... -hand-over`, at the start or with `-resume`, does what needs Google and ends with exit 7 as soon as the campaign waits for the cluster alone: the seed's parts are in their copy's pod, each ended Job is read, and a counted campaign has production's load. It writes production's database flags into the state with their time.
2. `loadgen campaign -resume -google-later` takes it up within 24 hours of those flags. A Job has no kubeconfig and gives no `-context`: `kubectl` reaches the Job's own cluster with its ServiceAccount, which the output says. It makes the Jobs, holds each new instance to the handed-over flags, or to newer ones of the same instance in the ConfigMap `<campaign>-production-flags` (key `production-flags.json`, the file of `loadgen production-flags`), which a process with a Google identity writes again while the campaign goes on, and reads a copy's files from the pod's own log. It judges and counts no run.
3. It ends with exit 6 where the campaign goes on only with a reading at Google: a verdict, an index swap's answer, the campaign's end, flags over 24 hours old, a failed copy, or a copy's log that is not whole. `loadgen campaign -resume` then makes the readings and judges, and with `-hand-over` it hands over again.

The state's `left_readings` names each reading left out with its Job, its instance and its exact times: a run's files and verdict, its warm-up's disk reads and CPU, and a copy's memory in each step. `shapes-result.md` and the last line of output name those not read yet, and no campaign ends with one of them.
The warm-up of a measured step runs to its 2-hour limit in such a process, since its end is decided from the instance's disk reads and CPU.
A kubelet serves only the newest file of a container's log. `job-files` therefore ends with a line that names every file it wrote, and a copy's files are taken from the log only where each is whole.

## Prepared recall binding and retained claims

No campaign runs a recall check, so `loadgen campaign` refuses the flags that this section names; its code and its tests are kept.
`campaign -recall-command` requires `-recall-launcher`, which runs the unchanged four-file launcher's `stage`, `build` and `run` operations through the command/input and version-fix routes.
It requires `-recall-root-issue`, the key of the root issue whose architect records each retained attempt's last use, and `-issue`, the campaign's own issue, which must differ; the campaign state keeps both, and `recall-dispose` refuses an attestation that names another root.
Hand-run `cluster.sh recall` commands keep their existing forms; campaigns refuse the direct command route.
The ordered raw-content version and the campaign's sorted basename/SHA-256 map are separate identities.
Both measure-tagged Go files keep their runtime names, and the static Linux build takes the target `-recall-goarch` under `-recall-build-lock`.
The original source directory, recorded absolute stage path, API working directory and executable receipt remain valid in the recall pod.
The target-image non-database `contract` operation must pass before copy preparation; compilation alone proves no runtime compatibility.

Each attempt owns `<attempt>-evidence`, labelled `app.kubernetes.io/part-of=dispatch-loadtest`, `dispatch-loadtest/role=recall-evidence`, `dispatch-loadtest/run=<attempt>` and `dispatch-loadtest/recall-attempt=<attempt>`.
The claim has no Job owner reference.
Its annotations bind the content version, filename-map version, binary hash and head/main commits.
The tokenless writer keeps `/work/recall-private/output/evidence.jsonl`, the original four files in `source/`, the executable and identity receipts in `executable/`, and private stdout, stderr, exit and timestamp receipts in `outcome/`.
Early refusals may leave no evidence file; absence is recorded rather than fabricated.
Only filtered protocol lines and collection receipts enter public output.
Before deleting the writer Job, `recall` stores an at-most-8-KiB `dispatch-loadtest/recall-terminal` annotation on the claim with the actual Job, pod and container identities, exit and times, and log status, but no protocol or raw output.
`--recover` rebuilds a provisional no-result receipt from that annotation with no local source, stage or instance file, and creates no second writer.
After private collection, a local reconstruction reads the collected output, filters the complete protocol without an aggregate size cap, and judges it with the same outcome parser.
The campaign keeps each attempt's arguments in state, so a replaced issue pod follows the same writer and claim.

The bounded tokenless collector mounts that claim read-only and verifies every existing retained artifact's byte count and SHA-256 before storing a mode-0600 local file.
It is read through the Kubernetes `exec` route that the issue pod already has, so no collection needs a grant on Cloud Storage or on the administration of Cloud SQL.
The campaign's `recall-private/<attempt>` directory is mode 0700 outside every working copy and is disposable staging, not custody.
An interrupted collection retries from the same named claim on resume and never repeats recall execution.
A prepared pass also requires the retained head, main, version and stage-bound binary receipts, ordered RFC3339 start and end receipts, one retained `V|pass`, and one `E` line whose exit and version match the actual run.
A full claim, an exceeded allowance, missing required evidence or an integrity mismatch permits no pass.
The claim survives every Job exit and ordinary `down` deletion and wait/list selectors; admission counts its requested bytes and claim count against both quota and the campaign cap after its Job ends.
An explicit claim or namespace deletion can still reach the storage class's reclaim policy; no automatic claim deletion or upload is implemented.
The explicit `loadgen recall-dispose` command below is separate from campaign execution, collection and ordinary teardown.

Every prepared attempt takes its `-recall-time` as the check's limit from the check's start (`cluster.sh recall --check-limit`) and 60 s from `SIGTERM` to `SIGKILL` after it (`--check-stop`, refused under 60 s).
Every prepared attempt takes a 5-minute bound for the confirmation of its check's database sessions (`--check-sessions`).
Every prepared attempt's Job deadline holds the 60 s before `SIGKILL` and the 5-minute session bound beside the recall time and its 30-minute margin.
The instance-life fit and `campaign-plan`'s `-recall-time` also hold the private collection's hour and its 30 s of cleanup, so an attempt's host is reserved for the recall time, 6 minutes and 1h0m30s.
The session bound is 5 minutes because the check's own stop ends its connections within 25 s, and the confirmation then reads, cancels, rechecks and terminates each of the check's sessions (its snapshot holder, its five queue connections and up to 16 exact-reference sessions) with guarded statements of at most 5 s and a 1 s pause after each signal; a session left when the bound runs out stays unknown.
The writer reads the limit and the 60 s from its ConfigMap's `recall.limit` key, and the session tag, scratch target and bound from `recall.sessions`, outside the check's environment.
At the limit it sends `SIGTERM` to the launched `meaning-recall-check.sh run` process, which `exec`s the check, and once more than 60 s have passed with the check still running it sends the check's process group `SIGKILL`.
It also passes the pod's own `SIGTERM` to that process, and the pod's termination grace period is 90 s, so a Job cut at its deadline gives the check its stop before Kubernetes' `SIGKILL`.
The writer keeps the raw output and receipts as for any attempt, appends `LIMIT|seconds|<limit>|elapsed|<check seconds>|stop_seconds|<60>|stop_elapsed|<seconds after SIGTERM>|stopped|<1, or 0 after SIGKILL>|units|<O|unit lines in state completed>` to `outcome/signal`, and prints that line to the public log; a check that ends before its limit is unchanged and has no such line.
On `SIGTERM` the check prints one `P|<kind>|<case>|<form>|<queries>|<mean>|<lowest>|<1 below its floor, 0 not below it, empty where a complete run would call the form invalid>` line for each form whose counted walks and exact references had all ended, and none for a form that it had read in part, so a check version that prints no such line reads as one that had read no form to the end.
recall.json keeps those forms in `read_forms`, with null for an empty field, and a `P|` line of another form in `unparsed`; `mean` and `lowest` are empty only together, where every answer of the form was marked, and such a line never says 1.
A form with an empty floor field decides nothing: it is no miss, it leaves the outcome as the other forms make it, and the outcome's reason names it as undecided.
A check stopped at its limit has the outcome `miss` where one of those forms is below its floor, also where that form's control had not run, with a reason that names each; else it has `incomplete_at_limit`, which is no pass.
Both carry a `limit` object of the `LIMIT` line's numbers, ahead of any exit or verdict reason, and local reconstruction reads the lines from the collected `outcome/stdout` and `outcome/signal`.
A counted check has either outcome only where its `M` and `E` lines are of the run it was given, and `incomplete_at_limit` only where it also exited 5 with its one `E` line and every protocol line parsed; else it has no result, since what it had read to the end is not known.
A check that ends without a `V` line, or with a non-zero exit, is incomplete: the collection receipt's `units` holds `check: incomplete`, each unit's state (`completed`, `incomplete`, `unstarted` or `refused`) where its `O|unit` line and its `unit` record in `evidence.jsonl` agree, and `incomplete` where either is missing, they differ, or the `manifest` record names the unit with neither.
`missing_records` counts those units, `counts` counts each state, a `counted` record alone completes no unit, and a check that `SIGKILL` ended before it wrote any unit record has none.
The dry run records a check stopped at its limit as incomplete, neither a pass nor a failure, also where a form was below its floor: its recall record's outcome and `dry-run-check.json` hold `incomplete_at_limit`, which no campaign starts from, with the forms below their floors in the reason.
No rerun starts there, the record is posted for the check's owner as a finding, and the dry run fails at its end, or at once with `-recall-only`.
A counted copy takes a check stopped at its limit as its result, and no run hosts that check again.
A `miss` at the limit does everything that a miss does: its copy's runs are void, nothing is named and the campaign stops.
With `incomplete_at_limit` the copy's runs count, unless the check of any copy at the same server commit missed, on that dump or on another; then they are void as a miss's runs are, and go to the next dump.
A shape that is then named is provisional, since the recall at ten times is not shown: `shapes-result.md`, `post-database.md` and `post-storage.md` say so in the first sentence under their title, the check's row says so beside it, and shapes.json's `provisional` names each such check.
Such a check counts toward no stop of its copy, and its dump neither counts nor breaks a row of dumps with no pass.

In `run` mode the check sets no `application_name` and records no backend identity, so the writer puts `application_name='a56-run:<the first 16 hexadecimal digits of the attempt name's SHA-256>'` into `CB_RECALL_COPY_DSN` and copies `recall.sessions`, which names that tag, to `outcome/monitor.json` before the check starts.
Once the check's process has ended, the writer runs `loadgen recall-sessions` through its scratch login, with the observation writer's guarded exact-backend code.
It reads `pg_stat_activity` on the guarded instance for the backends of database `dispatch`, the login's own user and exactly that tag, and no other selector.
It cancels, then terminates, each one still running, and rechecks its PID, `backend_start` and tag in the guarded statement before each signal.
It replaces `outcome/monitor.json` with its private per-backend receipt, which the collector reads with the attempt's other files.
The collection receipt's `sessions` gives the tag, the matched, terminal and unknown counts and the confirmation's elapsed and bound seconds, and its `collection_seconds` gives the private collection's elapsed time.
A backend still running, an unreadable `pg_stat_activity`, or a receipt that is still the tag's request because the writer was lost before it confirmed leaves the sessions unconfirmed; a claim with no `outcome/monitor.json` is an attempt whose check never started.
The campaign then stops on unconfirmed sessions and names them: the attempt stays pending, its host stays paused, the copy takes no other check or run, and the claim stays retained.

The default unmeasured allowance is 20 GiB for evidence and 1 GiB for source, executable and outcome bytes, with 30% free, rounded up to a 30 GiB claim.
Storage cost for the claim comes from the campaign's supplied pricing or the issue's evidence, not from this harness.
No actual A56 output-size or cold-time measurement follows from synthetic controls.
A campaign runs the prepared check on real instances only in a dry run whose every dump is the seed manifest's, which it reads from its own state, not from a flag; any other campaign that carries the check is refused before its contract, its first copy and each attempt, with no claim or Job created.

The campaign launches each attempt's writer as one `cluster.sh recall` process of the issue pod, which transfers the built stage, follows the Job and records its terminal receipt.
The launch counts as created once the attempt's claim exists; a launcher that ends before that is a create that failed, which a resume tries again under the same name.
The launcher holds `recall-local/<attempt>/launcher.lock` in the campaign's state while it lives, so a campaign resumed in the same pod follows it, and its output is `cluster-sh.log` beside the lock.
A launcher that is gone leaves the attempt to its Job and its claim: the campaign waits for the Job's own end and then recovers the attempt from the claim, and never runs the check again to recover it.
Before each launch the campaign takes the attempt's recorded stage, builds it again where it is missing, and refuses one whose path or executable is not the recorded one.
The root's recorded all-consumer last use, not a seven-day dump expiry, instance lifetime or producer acceptance, determines when an attempt may be disposed of.
The code's 35-hour instance life and recall time plus 30-minute fit remain separate from the rehearsal's 30-hour/$1500 disposition.

### Recorded last use and exact-volume disposition

This route applies to every retained attempt, including failed attempts and explicit evidence absence.
It does not authorize a real deletion or recall, widen the campaigns that may run the check on real instances, or establish that the existing worker or readers are authorized.
An existing authorized worker must first read the exact root last-use decision and every public record version through its existing Dispatch access.
The root decision must cover testing, review, diagnosis, comparison, collection retry and acceptance for this exact attempt.
If work stops before last use, preserve the claim and send the preservation-or-destruction question through the root to the person; this command does not implement that decision.

Before deletion, the worker uses the existing Dispatch document/artifact route to durably publish the four original public source files, an identity record, the complete non-private `recall.json` outcome, `recall-evidence.json` collection receipt and the retained-file digest inventory.
Only names, identities, byte/row counts, SHA-256 values and exact record references belong in these inputs.
Do not publish private rows, raw stdout/stderr or executable bytes.
An issue-pod staging copy is not a durable record.
The worker verifies each stored version's bytes and hash before supplying the attestation; the command checks the declared inventory against local campaign receipts, not the Dispatch server or the root's identity.

The interface is:

```sh
loadgen recall-dispose \
  -state /absolute/campaign-state \
  -attestation /absolute/last-use.json \
  -operator-state /absolute/persistent-worker/disposition-original-uid
```

Where the campaign's `-state` is gone, restore it at its own path with `loadgen campaign-records -out` first.
The attempt's private files are in no record, so the command then collects them again from the attempt's own claim through the read-only collector, once Dispatch names the root and the claim holds the attested UID and resourceVersion, and refuses unless each file has the size and SHA-256 of the collection receipt.
Use one persistent operator directory per original claim UID and keep it through receipt publication.
It must be on the existing worker's persistent storage, not disposable issue-pod staging.
The strict attestation object has these fields:

- `schema`: `recall-disposition-attestation-v1`.
- `identity`: `campaign`, `attempt`, `namespace`, `claim`, `uid`, `resource_version`, `content_version`, `file_version`, `binary_sha256`, `head_commit`, `main_commit`, and `source_files`.
  `source_files` maps the four original basenames to SHA-256 values; head/main use full commits.
  The claim UID and resourceVersion come from a fresh exact claim read.
- `root_issue`: the campaign's `-recall-root-issue`, which the existing worker verified; any other key is refused.
- `root_last_use`: `{"uri":"dispatch://<ROOT-ISSUE>/comment/<record>","content_sha256":"<64 lowercase hex>"}` or an exact root ask reference.
  The URI must belong to `root_issue`; the digest binds the content the worker read back.
  Before any deletion intent, and again before a resume sends the delete, `recall-dispose` reads Dispatch through `dispatch api`: the top of `-issue`'s tree, its project's highest issue with the `legion` label in any letter case on its chain of parents, must be `root_issue`, and the URI must name a comment on it that is not deleted, or an ask on it whose `state` is `answered` with its answer present.
  An open or resolved ask, and an ask state the command does not know, refuse.
  A root that is the campaign's own issue, and any failed or unexpected read, refuse.
  A resume after the delete was sent confirms the deletion and publishes its receipt without reading Dispatch.
  Comments and asks do not have artifact version numbers, so a root `version` is refused.
- `last_use`: `recorded-all-consumers`.
- `consumers`: an object with exactly `testing`, `review`, `diagnosis`, `comparison`, `collection_retry` and `acceptance`, all `true`.
  `true` means that use no longer needs this attempt's retained bytes.
- `stopped_before_last_use`: `false`.
- `worker_verified_authorization`, `worker_read_root_record`, `worker_verified_public_records`, `worker_verified_no_future_mounts`: all `true`, after the existing worker performs those checks.
  No JSON boolean authenticates that worker, proves root authority or proves publication.
- `artifact_inventory`: exactly the 19 retained artifact names below, each mapped to `present` or `absent`.
  The command checks this inventory against the collected file list and the digest-verified retained `outcome/artifacts` manifest in `-state/recall-private/<attempt>`.
  A completed or evidence-producing attempt requires every source and executable identity artifact; a completed attempt also requires its stdout, stderr, exit, start, end and free-space artifacts.
- `public_records`: exactly four source records and one each for `identities`, `outcome`, `collection` and `digests`.
  Every record has `kind`, `name`, `sha256`, `bytes`, and `record: {"uri":"dispatch://<ISSUE>/artifact/<artifact>","version":1}`.
  Source records use `kind: "source"` and the original basename as `name`; every other `name` equals its `kind`.
  Use the exact version and digest of each durable record, never a staging path.

The identity record is compact UTF-8 JSON of `identity`, with fields in the order listed above and `source_files` keys sorted, with no trailing newline.
The digests record is compact UTF-8 JSON of `{"files": [...], "artifacts": {...}}`.
Its `files` preserves the collection receipt's array order and each entry's `name`, `bytes`, `sha256` field order; `artifacts` is `artifact_inventory` with sorted keys.
It has no trailing newline.
The outcome and collection record digests cover the exact original file bytes, including their trailing newline if present.
For example, after writing the identity fields and fetching the local receipts, this local-only preparation writes the two canonical public records:

```sh
python3 - /absolute/last-use.json /absolute/campaign-state/runs/<attempt>/recall-evidence.json /absolute/public-records <<'PY'
import json, pathlib, sys
a = json.loads(pathlib.Path(sys.argv[1]).read_text())
c = json.loads(pathlib.Path(sys.argv[2]).read_text())
out = pathlib.Path(sys.argv[3])
out.mkdir(mode=0o700, parents=True, exist_ok=True)
keys = ("campaign", "attempt", "namespace", "claim", "uid", "resource_version",
        "content_version", "file_version", "binary_sha256", "head_commit",
        "main_commit", "source_files")
i = {k: a["identity"][k] for k in keys}
i["source_files"] = dict(sorted(i["source_files"].items()))
files = [{k: f[k] for k in ("name", "bytes", "sha256")} for f in c["files"]]
digests = {"files": files, "artifacts": dict(sorted(a["artifact_inventory"].items()))}
for name, value in (("identities", i), ("digests", digests)):
    (out / (name + ".json")).write_bytes(json.dumps(value, separators=(",", ":"), ensure_ascii=False).encode())
PY
```

The worker publishes these public records and the existing source/outcome/collection files through `dispatch artifact --issue <ISSUE> --name <unique-name>.json --path <path>` (keeping original source extensions for source files), reads back their exact versions and fills `public_records`.
A failed attempt need not have produced every private file; the collection and retained inventories must describe actual presence and explicit absence, not fabricate files.
The exact `artifact_inventory` keys are:

```text
source/meaning-recall-check.md
source/meaning-recall-check.sh
source/api__meaning_recall_check_test.go
source/meaning_recall_contract_test.go.txt
executable/meaning-recall.test
executable/recall-head.txt
executable/recall-main.txt
executable/recall-version.txt
executable/recall-binary.sha256
outcome/stdout
outcome/stderr
outcome/exit
outcome/started
outcome/ended
outcome/ready.log
outcome/signal
outcome/free_bytes
output/evidence.jsonl
outcome/monitor.json
```

The collector's file list also includes `outcome/artifacts` itself where produced.
An empty, never-started failed/lost attempt may have no retained manifest; it requires a complete all-absent inventory, successful collection showing no files, and no pod/start/end/exit receipt.
An uncollected outcome, an inconsistent inventory or a conflicting recorded identity refuses deletion.

The command compares the state-recorded attempt arguments and original source map with the outcome, collection and claim metadata.
It refuses an incorrect UID/resourceVersion, owner reference, terminal annotation or source/executable annotation.
It reads all pods and Jobs in the namespace and refuses any reference to the claim, including an idle collector or a Job that could recreate a writer.
It never deletes a writer or collector to make disposition succeed.
The existing worker must exclude new or future mounts under the existing authorization boundary; these two inventory reads are not an atomic admission lock.
Deletion uses the Kubernetes API's `DeleteOptions.preconditions.uid` and `resourceVersion`, not name-only `kubectl delete` or a selector.
Claim deletion confirmation means the original UID is absent; it does not prove physical disk erasure or that the storage class reclaimed the backing disk.

The persistent `journal.json` records deletion intent before the request, then confirmation before `receipt.json`.
Deletion refusal, conflict or transport failure returns an error and preserves recovery state.
Resume with the same command and attestation.
If Kubernetes still exposes the original UID after an accepted deletion, the command reports pending confirmation and sends no second delete.
If the original revision changed, it refuses rather than refreshing the precondition.
If the original UID disappeared after a lost response, resume records that observed absence honestly.
A same-name replacement is never deleted on resume.

Exit 5 means the confirmed deletion receipt exists locally but still needs durable publication.
The receipt binds the original UID and attempt, the root record's read-back digest, public artifact versions, terminal identity, file digests, artifact presence/absence and the manual verification boundary.
Publish only this non-private file through the existing route:

```sh
dispatch artifact --issue <ISSUE> --name <unique-deletion-receipt>.json \
  --path /absolute/persistent-worker/disposition-original-uid/receipt.json
```

Read back the exact stored version and verify its bytes and SHA-256.
Then write a strict publication attestation with `schema: "recall-disposition-publication-v1"`, `receipt_sha256`, `record: {"uri":"dispatch://<ISSUE>/artifact/<artifact>","version":1}`, and `worker_verified_record: true`.
Run the same command with `-publication /absolute/publication.json`.
Exit 0 records the worker's verified-publication assertion, not an independent Dispatch read.
If publication or writing the local receipt fails, keep the operator directory and resume; confirmation survives in the journal and no replacement is deleted.
No calendar expiry, new bucket, custodian, reader, token or grant follows from this route.


## Measurement-only recall observation

`loadgen recall-observe -state /absolute/persistent-worker/observation -request /absolute/request.json` prepares one standalone observation of an existing frozen ten-times copy.
It creates no database, clone, replay or campaign run and changes no qualifying recall result.
The production cluster adapter still returns `errRecallCustody` before staging, building, creating state or calling Kubernetes.
Source and synthetic support do not authorize a real observation.

The strict request has schema `recall-observe-command-v1`.
Its source inputs are `repo`, `command` (the original `meaning-recall-check.sh`), its three original `inputs`, `build_lock`, `head`, `main`, `goarch`, `content_version` and `file_version`.
The ordered four-file content digest and sorted basename map remain distinct.
The producer's executable receipt is not the executable identity built from this task's server commit for the target image.
Both `contract` and `observe-contract` must finish on that image and GOARCH; the writer explicitly invokes `observe`, never `run`.
Original basenames, staged Go names, absolute stage and API paths, and the exclusive shared build lock remain unchanged.

The target inputs are `instance_file`, `copy_file`, `prepare_file`, `derive_file`, `run_file`, `verbs_file` and `table`, each a saved harness/tool record, not a caller-provided shape assertion.
The table must name `n4-48`: Dispatch alone, layout A, Enterprise N4 48 vCPU/384 GiB, Hyperdisk Balanced and no data cache.
The actual instance record must match that entry's tier, edition, disk size, provisioned IOPS and throughput.
An Enterprise Plus cache row with layout A, a baseline tier or layout A′ is not shape A.
The saved copy must be ready at multiple exactly 10.
The saved prepare guards, derived-source chain, host clone verb and run source bind its original freeze and instance; `approved_until` cannot outlast the recorded host clone deadline.
`production_address`, `instance_prefix` and `neighbour_prefix` remain mandatory guards.
The scratch login is the existing instance Secret, never an extra reader, login or grant.

The remaining inputs are `attempt`, `namespace`, digest-pinned `image`, absolute `cluster_sh` and `loadgen`, `cache`, `claim_bytes`, `evidence_bytes`, `storage_class`, `values` and `bounds`.
`cache` is `unknown`, `cold_asserted` or `warm_asserted`, never a verified cache measurement.
`values` supplies all existing production-depth and filtered-search constants under their lower-case names.
The writer sets `CB_RECALL_OBSERVATION_ATTEMPT`, `CB_RECALL_OBSERVATION_CACHE` and duration-seconds `CB_RECALL_OBSERVE_DEADLINE`, together with the actual saved freeze and multiple.

Every `bounds` field is a positive Go duration string:

| Field | Interval |
| --- | --- |
| `staging_build` | Source staging, shared build-lock wait, build and both target-image contracts. |
| `transfer` | Submission and stage transfer. |
| `readiness` | The saved copy's fill and pass-index readiness. |
| `observation_work` | Producer observation work, between 1 ms and 1 hour. |
| `cooperative_stop` | Producer cancellation and connection/worker closure. |
| `escalation` | Bounded process-group INT, TERM and KILL when closure does not finish. |
| `backend_confirmation` | Existing-writer exact-identity activity reads, cancel, terminate and rechecks. |
| `terminal_persistence` | Private backend receipts and retained public terminal metadata. |
| `collection` | Existing bounded tokenless read-only collection. |
| `cleanup` | Writer and ConfigMap cleanup, never claim deletion. |

All rendered intervals must fit before `approved_until`.
The internal producer deadline precedes the outer Job deadline and reserves the later stop, backend and persistence intervals.
The five-second Kubernetes termination grace is not the stop protocol.
Sixty minutes of work and thirty minutes reserved for later operations are scheduling choices, not a measured cold-time prediction or a ninety-minute end-to-end guarantee.
Receipts distinguish declared limits, actual interval times and intervals that were not observed.
Each interval has nullable `started_at` and `ended_at`, its `limit`, `status` and observation source.
Unstarted or lost intervals keep null times; a running interval recovered after manager loss becomes incomplete rather than acquiring an invented end.
The retained writer interval file supplies writer times after collection; the manager journal keeps its actual waits even when collection fails.

Only the existing tokenless writer confirms PostgreSQL termination, using its already-mounted scratch login.
It reads its private `backend_identity` and pending `connection_opened` records after the producer stops.
Before each exact cancel and terminate it matches PID, `backend_start`, database, user and `application_name` in the guarded SQL statement.
Reused PIDs, pending/unmatched identities and refused activity reads receive no unmatched signal and remain unknown.
Private per-backend states are persisted as `outcome/monitor.json` on the same claim before writer exit.
There is no confirmation pod or database credential on the collector.
Writer or pod loss before confirmation leaves unknown backends, a retained host hold and claim, and no lifetime or mandatory deletion-deadline extension.

`-state` is persistent mode-0700 worker state outside every working copy.
`loadgen recall-observe -state /absolute/persistent-worker/observation -resume` follows that same attempt.
It never stages or submits a second observation to recover evidence.
Once writer terminal metadata is persisted, collection failures retry collection only.
Bounded collection and Kubernetes receipt/cleanup recovery remain possible after host approval expires; they never start a writer, run database work or authorize host resume.
The original PVC UID is pinned in the journal before writer submission and checked before terminal persistence, cleanup, collection and recovered reads.
The private manifest, stdout, stderr and backend records stay on the retained claim until approved all-consumer last use.
The existing collector may copy to disposable mode-0700 staging and checks every retained file's byte count and SHA-256 at source and destination.
That staging is not durable custody and authorizes no export.

Public observation, terminal and collection schemas are distinct from qualifying recall receipts.
Only validated `O|` protocol and non-private receipts are public; no `V` or qualifying `E` line is produced or accepted.
The public grammar permits only producer unit identifiers and count labels, numeric ranks/counts/finite seconds, fixed phases/states/outcomes, fixed reasons or five-character SQLSTATEs, and exact version hashes.
Each line is bounded to 4,096 bytes; arbitrary identifiers, reasons and count keys remain private.
Collected backend receipts must cover the identities parsed from the digest-verified private evidence, whose source map, work duration and cache assertion must match the request.
Exit 0 means the manifest finished, possibly with unavailable units; 5 means incomplete work, retained-output/cleanup failure or an unresolved host hold; 3 is preread refusal; 2 is identity/output setup failure.
Absent/null/unknown counts are not zero.
An `*_ordinary_filter_sample` unit's `rows` counts selected filter cases, not sampled rows and never a forecast row cardinality.
The grouped reference's timing is conditional on its owner-prewarm, inventory, sampling and forty-search prelude.
Required-case enumeration, other arm/filter references, worker contention, negative-control depth ladders and the separate four-hour diagnostic remain unmeasured obligations of the full check.

## What the judge adds

The database's reads are reported too: `db.io.*` (the searched relations' reads and mean read time apart), `db.statement.<queryid>.read_ms_per_block`, `db.search.*` (`pg-statements -search-statements`), `db.hot_set.*` beside memory and `shared_buffers`, the resource that limits the shape by minute (`db.limiting.*`, from `pg_stat_activity` by wait-event type), `run.extension.*`, `search.found_share` and, outside the pod, `db.disk.*` (each rate by minute against `-read-limit-*` and `-write-limit-*`, and the disk at ten times with `-projection-bytes`), `db.network.sent_bytes.*`, `db.memory.*` with its components and `db.data_cache.*` (*cloudsql-io.json*).
The disk can be a shape's limit where the CPU is not, so the log's bytes a second (`db.wal.bytes.mean`) and the hour's checkpoints (`db.checkpoints.requested`, which the log's size or a command asked for, and `db.checkpoints.timed`) are posted and not judged.
A minute is the network's (`db.limiting.network_minutes`) where the instance sends at least 95% of the window's most bytes a minute and more active backends wait to send (`ClientWrite`) than run on the CPU.
Google publishes no network limit for a Cloud SQL instance, so the run's own most stands for it there; a driver that reads too slowly gives the same picture, so read its pod's CPU and its node's network limit beside such a minute.
The campaign's result sets the hour's highest minute over the most the instance sent one pod after the run (*network-limit.json*).
The pod that took those bytes can be the lower limit of the two, so the instance may send more than that, never less.
*report.json*'s `readings` holds each reading's 1-minute series, and `void.disk.write_limit` voids a run whose writes passed the regional write limit in any minute.
The write-limit reading is unmeasured unless both write operations and write bytes exist for every whole minute of the run's window; it names each missing minute.
The deciding Cloud Monitoring CPU readings also require each minute by its timestamp, not merely the reported sample count.
Other minute series in cloudsql-io.json, including disk reads, network bytes, memory and data-cache readings, are diagnostics and decide no void or shape limit.
`void.server_metrics` voids a run when a Dispatch server has no metrics for more than two scrape intervals in a row, naming the server and the missing interval.
`void.search.<method> <pattern>.request_lines` posts each search route's read request lines over the driver's sent searches; at least 99.5% passes and less voids the reading.
A search line's p95 and p99, and `prewarm-report`'s, count each 2xx answer marked degraded (by `search_degraded`, else by `search_shape` and `search_fallback`) above every limit, and post the degraded counts by class and cause beside it; `void.search.graph_not_walkable` decides each graph's size by its kind's bound: the `ExactBound` of the kind's entry in `store.MeaningGraphKinds` at the dump's server commit, large at it or above it as the comparison that the store's residency read calls reads the kind exactly below it or up to it (`loadgen meaning-bounds`).
Each search request whose line the pods' logs do not hold counts as one more such answer ([Missing request lines](README.md#missing-request-lines)).
`loadgen meaning-bounds -out FILE` writes each kind's `key`, `column`, `predicate`, `bound` and `large_when` from `store.MeaningGraphKinds` at the dump's server commit.
`loadgen graph-walkable` and `loadgen pg-statements -meaning-graphs` require that record as `-graph-kinds FILE` (`--graph-kinds` in `cluster.sh`), read every usable (`indisvalid`, `indisready`, `indislive`) HNSW index of each `meaning_vectors` partition from the catalog with its own residency row by `graph_oid`, match each index's predicate or key column against the record (reporting an unmatched index as `unknown` and keeping a partition's lone unfiltered graph as `all`), and pass one entry per graph with its kind and bound to the judge, `prewarm-report` and `shapes-report`.
`pg-statements` counts `search_items_queue` once a second on a harness connection of its own, one count at a time, posting each second's count, the seconds it missed while a count ran, and a database without the table as such (`queue_count`); the judge posts the statement's calls and total time from the window's `pg_stat_statements` right after the CPU lines (`db.search_items_queue.count.*`), subtracting nothing from them, and the largest count, the missed seconds and their minute series, all ungated, with counts that are lost posted as lost.
The server recounts its search counts whatever the traffic is, the coverage counts about every ten minutes and the search upkeep's once a day in each worker process, so `pg-statements` keeps the statements of each recount apart (`recount_statements`), and the judge posts their calls, total time and blocks read after the queue count's (`db.search_coverage_recount.*`, `db.search_upkeep_recount.*`), ungated.
`pg_stat_statements` adds a statement when it ends, so a recount that crosses the window's edge is in the lines of the window where each statement ended; the report's Background work section gives each daily recount's pod, start and end from the pods' logs.
With `-queue-count-out FILE`, which a run at the head's build gives its measured step, the first SIGTERM ends the window and pg-statements.json holds the window's counts as before, and the count goes on through the drain, the collection and item 2's restart until a second SIGTERM after item 2's reads, writing every second from the window's start to FILE (queue-count.json, with `window_end` and `ended_at`); the base's control's count ends with its step's load.

## Catalog fixture

[testdata/catalog/](testdata/catalog/) holds two pages of Cloud Billing Catalog SKUs for Cloud SQL in us-west1 and us-central1, which `shape-price`'s tests price the spec's shapes from.
