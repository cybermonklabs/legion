INFRA-7290's Job scripts: the load run of Dispatch's issue reads (plan task 6 step 5; checks c-limits,
c-boot-read and c-v1-same), in one Job of the builds namespace on the MultiKueue manager
(theorem-labs/agent-infra legion/references/heavy-work.md; the build farm's skill running-heavy-jobs).
They name the build bucket, the manager and the namespace, so they travel as a tarball on INFRA-7290
and not in the repository, as INFRA-6776's did. The tools they call are the repository's (stack.sh
and loadgen of packages/envoy/loadtest, seed-issue-shape). The command interfaces are the
repository's; packages/envoy/loadtest/README.md describes the issue-read tools.

Corpus scope: before decisions conversion
---------------------------------------
This run measures the captured corpus BEFORE decisions conversion, on both BASE and HEAD.
The run log and each server report carry corpus=captured-before-decisions-conversion.
The approved method is dispatch://INFRA-7290/comment/6c4df6d4-c0be-43ea-8746-b580fed25f54.
It keeps all captured counts, targets, sizes, inputs and comparison rules unchanged.

DISPATCH_TEST_HOLD_DECISIONS_STEP=1 is set with DISPATCH_TEST_HOOKS=1 for both builds.
run.sh writes and exports the hold file before the first stack start or Postgres restart.
stack start starts no Dispatch today. Its cleaned spawn environment still gets the explicit file.
start_file_store keeps both settings when it writes the complete environment.
Every reset_on copies that file for its real or stub listener.
Coverage's direct restart-dispatch reads the base-real copy, including the hold.
Thus each actual Dispatch boot/reset/restart holds all decisions-step phases, not only document conversion.

The hold also prevents boot graph backfill and the catch-up of older writers' ask events.
After the SQL seed, Dispatch is stopped. backfill_graph_store runs the selected BASE binary's
supported backfill-graph-store command against the seeded database before the template swap.
Its exit and output are retained in the template phase's backfill-graph-store.log.
Any missing command, command error, skipped kind or remaining row stops before reads and clocks.
The command installs the store schema. No SQL replacement writes its graph or answer facts.
All later clones inherit the resulting facts.
seed-finish remains unchanged. wait_store_block_index preserves its document-index requirement:
version is null or store_owed_at is non-null. It also drains actionable document, comment, message
and ask windows, plus refs_grammar_owed. The existing block-index duty does that work.
The live/indexed requirement-ID check still runs before either clock.

The earlier nine-issue frozen-corpus proof is recorded at dispatch://INFRA-7290/artifact/infra-7290-frozen-corpus-proof-tar-gz.
That record is not a command against the changed helper interface (wait_store_block_index BUILD EVIDENCE).
Its driver calls the prior no-argument wait, and its source contract matches the prior frozen snapshot. Its files stay unchanged.
The current procedure is the window-readiness proof below. The complete production-shaped read-back remains required before either clock.
The frozen proof's procedure required a builds Job, not the issue pod.
Its root.sh installs pinned dependencies. Its entrypoint.sh stages inputs and runs that proof as uid 1000.
It required all seven programs from a successful external build at the exact BASE and HEAD commits.
It required keeping the original build archive, command log, source archive generation and SHA-256, and binary digests.
A supplied binary's hash alone is not source provenance.
The proof performs no compilation when FROZEN_PROOF_EXTERNAL=1.
BASE_COMMIT and HEAD_COMMIT select full commit IDs. The existing archive verifier checks every source blob.
The captured shapes, writes, skeletons and classification retain their original hashes.
Do not package the proof directory recursively. Its caches, databases, private credentials and previous runs are not inputs.

The proof retains safe commands, exits, API/SQL facts and a machine-readable result.json.
It compares legacy node, answer and follower facts with each build's real unheld boot before the nine captured cases.
Both modes wait for canonical ask-part and reference-index debt to drain before their API comparison.
The wait has a monotonic deadline. It removes no API field or graph comparison.
The nine cases then use their captured skeletons and the unchanged loadgen read-back logic.
Missing and failed backfill commands must stop before reads.
Seven held snapshots cover writes, resets, restarts and fixed-roster stub resets across both builds.
Three read-backs check counts, versions, skeletons and live/indexed requirement IDs.
Project totals in this bounded fixture cover its nine shapes.
Only the full Job checks the full captured project totals.
A fixture pass is not a pass of c-limits, c-v1-same or c-boot-read.
No full Job starts until the complete real-process proof passes and its evidence is reviewed.
The existing phase uploader retains safe evidence on success and failure.

The comparison uses the pinned deployed release's committed OpenAPI JSON files.
The BASE documents come from its actual binary: envoy-dispatch openapi --version N --out.
This also handles builds that commit OpenAPI entries instead of assembled JSON files.
The read-back still consumes single-file documents. No schema mask or comparison rule changes.

The later production check observes the actual deployed production state, not this frozen fixture.
Health's decisions_step_owed is total owed work across its parts, not proof that exactly 51 documents retired.
While the hold is active, the step never counts. Its health member remains absent.

Block/window readiness before compatibility capture
---------------------------------------------------
The approved condition is dispatch://INFRA-7290/comment/8591ce11-3aad-47fd-8907-7fe3308e0656:
both builds compare settled data; waiting is setup, not check timing.
After seed-finish and before the final dispatch_seed promotion, run.sh explicitly waits as
base-template. At each non-skipped comparison call site it explicitly waits as base or head,
then performs one read-only zero-debt check immediately before v1same_capture.
Each wait starts that build's one budget (readiness_budget): 7200 seconds, except the template's
wait (base-template), which gets TEMPLATE_READINESS_SECONDS=46000 from run.sh. The copy of R7 owes
about 1.43 million windows and about 84,000 texts; the census copy's worker drained windows at
about 35 a second once its text queue was empty (freeze-v1same3), about 41,000 s for the copy of
R7. A run that restores the base's stored copy ("The copy of the settled template" below) skips
this wait: the copy was taken after it read zero. A clone of the settled template
owes nothing, so each capture's wait keeps 7200 seconds. Every poll's read and the
build's pre-capture check spend it; nothing resets it. No wait was added to reset_on, HEAD-BOOT,
v1same_capture, the transport-only map proof, or a timed load window. A timed window's readings
of the same counts ("Owed windows in each load window" below) wait for nothing and spend
300-second budgets of their own, never a build's setup budget.
SKIP_V1SAME still captures nothing and obtains no compatibility verdict.

One SQL snapshot counts six named queues: document_index, document_windows, comment_windows,
message_windows, ask_windows and refs_grammar. Document windows count marked owners with either
an indexed version or a held document_blocks row. Item windows count marked owners with either
an indexed body_sha256 or a block whose position is non-null. The lateral probes preserve the
worker's indexed-empty and live-ahead semantics; an unindexed owner with no held block is not
impossible window work to wait for. This gate does not add unrelated reference-form queues.
It never waits for vectors: embedder-off leaves legitimate covering windows pending, while
legitimate nested blocks outside every window still read none.

Every observation prints READINESS build=<name> stage=<stage> seconds=<spent> limit_seconds=<budget>
and all six counts; seconds is time spent of the build's budget and limit_seconds is 7200 in run.sh
(36000 for base-template). The template's initial and final lines give its drain time and its counts
at the start and the end, which the report states.
The writes/v1same-base/v1same-head phase directories retain
block-window-readiness.txt, with initial, progress, final and pre-capture observations as applicable.

Each debt read is bounded by what remains of the budget, connection and statement alike. timeout
cannot run a shell function, so the read runs q and pg_port, unchanged, in a bash of their own
under GNU timeout. timeout puts that bash and its psql in a process group of their own and signals
only that group: SIGINT one second before the budget ends makes psql cancel its statement on the
backend (a connection attempt just ends), and SIGKILL at the end stops whatever is left. q's other
callers are unchanged. A read ended this way fails naming the build ("debt read cancelled"), and so
does a read that cannot start with at least two seconds left, or a nonzero poll that has fewer
than two seconds left for its sleep ("not read as zero within 7200 seconds"). A wait observation
completing at or after the end records stage=timeout and fails; a
pre-capture check completing then fails too. Query errors, anything other than six integer counts,
and new nonzero debt at the pre-capture check also fail naming the build. A standalone diagnostic
read has no wait before it: it must be given an explicit budget, never an unbounded fallback.
The pre-capture check does not retry or wait again. Capture requests, keys, credentials, query
parameters, trees headers, ordering, concurrency, comparisons and corpus inputs remain unchanged.

The external real-process proof is:
  /legion/scratch/tmp/infra-7290-window-readiness-proof.nmvtFd/external-entrypoint.sh
It replaces only entrypoint.sh in the parent's retained PG18.7 + pgvector root/lib template:
  /legion/scratch/tmp/infra-7290-headchecks-files.3CvVeF/template.json
The parent stages inputs and creates any new builds Job. Never modify run41 or a live Job.
The worker that prepared this repair ran no build, test, syntax check, formatter or proof.

Prepare the small proof bundle, without running the proof (the output directory must be new):
  python3 /legion/scratch/tmp/infra-7290-window-readiness-proof.nmvtFd/prepare-inputs.py \
    --job /legion/scratch/tmp/infra-7290-job \
    --run41 /legion/scratch/tmp/infra-7290-run41-v1same.G6N3iP \
    --output /legion/scratch/tmp/<new-proof-input-directory>
It includes the repaired scripts, the pre-readiness snapshots, executable proof code and only the
fourteen original embedding-failure pairs. Original body/status bytes are copied without edits;
their original failure diagnostics and build records accompany them. bundle-manifest.json records
every input's SHA-256. The snapshots are the post-map-repair, pre-readiness baseline, not a claim
that the already-approved map repair was absent from run41.

Stage exactly these five local input names with the existing generation/hash-checking stage.sh:
  proof.tar.gz
  base-source.tar.gz   git archive at 6ca92815b54f911aedaa2c14521377f41a752a48, including packages/envoy
  head-source.tar.gz   git archive at 819657052d7552c1544792cfbabc3772c5e29d6c, including packages/envoy
  tools-source.tar.gz  git archive at 41334061b05feee08732f99f8aa243d21019edf3, including packages/envoy
  loadgen             /legion/scratch/tmp/infra-7290-map-refusal-proof.jVkVAz/loadgen
Keep git archive's PAX commit header; do not retar extracted working-tree files.
For each source archive the parent's preparation command is:
  (set -o pipefail; git -C /legion/workspaces/cybermonklabs/legion/infra-7290 archive \
    --format=tar <the-exact-commit-above> packages/envoy | gzip -n > <the-corresponding-source.tar.gz>)
INPUTS must contain all five staged object names, generations and SHA-256 values.
Use the retained root.sh with PG18_VERSION=18.7-1.pgdg13+5 and
PGVECTOR_VERSION=0.8.7-2.pgdg13+1. Keep its image and setup pins.
Bundle external-entrypoint.sh as entrypoint.sh beside that root.sh and its uploader lib.sh.
The private repaired lib.sh is carried separately inside proof.tar.gz under job/lib.sh.

external-build.py verifies staged hashes and all three archive commit headers, then builds fresh
base/head Dispatch executables and a comparison loadgen from those exact exports. It uses no
mutable working-tree input and relabels no older executable. identity.json retains sources,
object generations, archive/binary hashes, build commands, statuses and Go build information.
The parent-supplied loadgen runs every comparison too; its digest alone is not claimed as source
linkage. The independently built reviewed comparator supplies that linkage.
Each external build command is bounded to 1800 seconds. The proof command has a 24000-second
outer guard; the parent must choose a Job deadline that also permits setup and build bounds.
The runner's per-command bounds (7240 seconds for a wait) are only its own harness backstops;
the private gate itself ends each debt read inside the build's budget.

After external-build.py, the exact real-process command is:
  WINDOW_READINESS_EXTERNAL=1 bash /work/window-readiness-proof/prove.sh \
    --identity /work/out/01-readiness-builds/identity.json \
    --output /work/out/02-window-readiness/evidence --pg-bin /usr/lib/postgresql/18/bin
The entrypoint runs it and preserves its exact status in proof.status before the phase upload.
The proof sources the actual gate, q and capture functions, not replacement implementations.
It boots real Dispatch processes on an owned PostgreSQL 18.7 cluster, using the fixture's existing
person identity, private shared agent credential, embedder-off and decisions-hold setup.
It promotes the fixture only after base-template reaches zero.

The fixture has three documents, an indexed empty spec, and a real comment, message and ask.
A connection holds the real block-index advisory lease while SQL constructs the old-window state:
it removes real window rows, marks the real state rows owed, and runs the build's exact grammar
seed migration statement. No response bytes are edited. The original gate must report ready
while each added queue is nonzero; each build's pre-capture check must refuse this state.
Dirty real HTTP responses must read none. Releasing the lease lets the real worker converge.
Each build's actual wait and pre-capture check run in one driver shell, in run.sh's order. The wait
records its own nonzero initial and zero final counts and elapsed time; the read-only check must
find zero inside what the wait left of the same 7200-second budget. Standalone diagnostic reads
(the base-template-final, dirty and predicate counts; the dirty and query-error checks) get an
explicit 60-second budget each.

Each capture reads all generic and issue-slug blocks/text?blocks=true routes, with and without
Dispatch-Trees: 1, for all three documents: exactly 24 pairs.
The dirty-versus-settled comparison must reject all 24 complete pairs, none versus pending.
The settled base/head pair must have identical raw status/type/body bytes for all 24, with no mask.
Both real comparison CLIs must agree. Nested blocks legitimately outside all windows remain none,
and the empty spec remains empty. No vector completion is required or simulated.

State-only SQL controls exercise document store-only debt, live-ahead held blocks, indexed-empty
and unindexed-empty document windows, and all three corresponding item-window predicates.
For each build, a real missing-table SQL error must fail both wait and pre-capture check.
A stopped-worker clock control makes one real debt read, then advances Bash SECONDS by 7200 at the
poll: the wait fails naming the build without a second read, and limit_seconds shows the unchanged
production 7200. A spent-budget control waits to zero with real SQL, then advances SECONDS by 7200
before the pre-capture check, which must fail naming the build without reading.
Two SQL-blocked controls per build hold a real ACCESS EXCLUSIVE lock on refs_grammar_owed from the
proof's own psql session: a standalone pre-capture check with an explicit 20-second budget, and a
wait whose poll, after its first real read, leaves 20 of its 7200 seconds (the clock stand-in) and
returns once the lock is granted. The private gate itself must cancel each blocked count read: psql
reports its statement cancelled, the command fails naming the build within 3 seconds of 20 and
records no new counts, and no process stays in the command's session, no other client backend on
the database and no lock request on the table. After the lock session ends, its backend and lock
must be gone too. A separate non-count parser control replaces only q's output. No stand-in
participates in positive convergence or HTTP.
Both real CLIs must still reject all fourteen original run41 embedding pairs with the original
raw-replay diagnostics. A diagnostic proof pass is not a full c-v1-same pass or a new run41 result.
The later full run remains required for full compatibility.

Evidence includes result.json, commands.json, SQL inputs, real-process logs, exact captures,
pair digests, source/binary identities, each build's readiness file and all negative-control exits.
Only the exact spawned PIDs and this proof's databases/scratch are stopped or removed.
The proof uses no live-session DSN, broker introspection stub, shared database or external write.
Private credentials and database files are removed; raw comparison bodies are never sanitized
into a passing result. The existing parent-owned phase uploader keeps safe evidence on failure too.

Owed windows in each load window
--------------------------------
The architect's first case holds (dispatch://INFRA-7290/comment/20cdd3cf-e5f0-4fa2-8e62-5b1c45472abc):
production's worker reconciles all the time, so a window on a copy that owes no windows is easier
than production. The plan is dispatch://INFRA-7290/comment/b2758d43-8279-4ef2-8dd5-0827d3505942,
agreed with its per-kind reading in dispatch://INFRA-7290/comment/77fc0d72-41bd-4aaa-8aec-f3cf232767d9.
The captures still wait for zero. No limit, timing or comparison rule changes.

Each load window (base, head and control) runs on its own fresh clone of the settled template.
Before its clock, load_window calls owe_production_windows. In one transaction, it makes the
clone's database dispatch owe production's count of each kind of window:
  documents=34706 comments=199041 messages=38593 asks=13383
This is run.sh's constant PRODUCTION_OWED_WINDOWS: the newest count of each kind that INFRA's
controller read (dispatch://INFRA-7290/comment/fd1d3aa0-fda9-4910-9446-b285e3004463 and
dispatch://INFRA-7290/comment/b830c3c9-9c15-458c-9d1e-32c473af48c0). Documents, messages and asks
are from 23:22Z to 23:23Z of 2026-12-09. Comments are from 22:58Z, because the 23:22Z read timed
out. An environment value overrides the constant only for a test. The run prints the value it
used in its first lines: IR-PRODUCTION-OWED-WINDOWS.

How a row is owed. A row is owed its windows while its state row's windows_owed_at is not null:
document_block_versions for documents, and comment_block_state, message_block_state and
ask_block_state for the items. The one statement that writes an owner's windows sets it to null
(refs.WriteDocumentWindows, refs.clearItemWindowsOwed). An owed row is the worker's work only if
it is also eligible: an indexed version (documents) or body sum (items), or a held block. lib.sh's
window_kind is the one home of each kind's table, owner column, held join and eligibility
condition. store_block_index_counts builds its statement from it, and the text that statement
sends is byte for byte the text it sent before.

The rule for each kind. The step owes the target less the rows already owed. It chooses these
rows among the eligible rows that are not owed, in the fixed order
md5(<owner id>::text || 'infra-7290-production-owed'), and sets their windows_owed_at to now().
So the three windows owe the same rows. A kind with fewer eligible rows than its target owes all
of them, and its shortfall is the rest of the target. An ineligible row is never owed. Every row
the step owes, and every row already owed, is kept with its marker in
loadtest.owed_windows (kind, owner, owed_at), in the clone's own database. The step creates the
schema there, and fails if the clone already holds a schema loadtest: the template never does.
The text queue is not owed (production's was 20). The step prints one line per kind, and keeps
it in the phase's window-debt.txt:
  IR-WINDOW-OWE build=<b> kind=<k> target=<n> eligible=<n> owed=<n> shortfall=<n>
eligible counts the kind's eligible rows, owed or not. owed counts the rows owed after the step.

The readings. After the owe step, load_window reads the counts once (READINESS stage
window-start, inside a 300-second budget of <build>-window's own) and notes the byte offset of
the step's Dispatch log. The copy's worker runs through the window. After the driver and the
statements' snapshot, load_window reads the counts again (stage window-end). Then it classifies
the rows of loadtest.owed_windows by their state rows, kind by kind, and reads the log since the
offset. Each window prints these lines, and keeps them in window-debt.txt:
  IR-WINDOW-DEBT build=<b> kind=<k> production=<n> start=<n> end=<n> fall=<n> windowed_cleared=<n> owed_again=<n> untouched=<n> new=<n>
  IR-WINDOW-PASSES build=<b> seconds=<n> passes=<n> lines=<n> windows=<n> texts=<n> production_per_hour="passes=56 windows=11200 texts=890"
  IR-WINDOW-TEXT-QUEUE build=<b> start=<n> end=<n> production=20
What each field means:
- production: production's count of the kind, the step's target.
- start, end: the copy's owed count of the kind at the two readings, as store_block_index_counts
  counts it (owed and eligible). fall is start less end.
- windowed_cleared: rows of the table that are not owed now. The worker wrote their windows, and
  that write cleared the marker. (An owner deleted since would count here too; the load only reads.)
- owed_again: rows of the table owed at a later time than their owed_at. The worker wrote their
  windows, and they were owed again after the owe step.
- untouched: rows of the table still owed at their owed_at.
- new: rows owed now (owed and eligible) that the table does not hold: new debt.
- passes: the log's msg="dispatch duty: leased pass ran" lines with lease=block-index, one each
  pass. lines: its msg="dispatch: block index" lines, one each pass that did work. windows and
  texts: the sums of those lines' windows= and texts=. That line names no kind, so these are
  totals over the four kinds. A last line not yet ended is left out. seconds is the time from the
  offset to the read of the log. production_per_hour is production's hour 22:00Z to 23:00Z of
  2026-12-09 (dispatch://INFRA-7290/comment/b2758d43-8279-4ef2-8dd5-0827d3505942), run.sh's
  PRODUCTION_BLOCK_INDEX_HOUR.
- IR-WINDOW-TEXT-QUEUE: the copy's refs_grammar_owed count at the two readings, beside
  production's 20 (run.sh's PRODUCTION_TEXT_QUEUE).
window-debt.json holds all of it, with each kind's owe figures, the six counts of both readings
and the log's offsets.

The architect's test. The load sends only reads, so no new debt arrives in the copy. Put the
windows the worker wrote beside the fall of the owed counts. If the owed counts fall by about the
windows written, production's flat counts come from new writes. If they fall much less, the
worker owes the same rows again (owed_again shows them): that is wasted work in production, and
a finding to post on the thread with the counts. windowed_cleared counts from the owe step, a few
seconds before the start reading, so it can be a little more than the fall.

Failures. A failed owe step or start reading fails load_window before its clock, as its other
pre-clock failures do (IR-VERDICT <b>-driver FAIL; the window has no report). A failed read prints
IR-WINDOW-DEBT-FAILED, never IR-FAILED, since the run goes on. A failed end reading records
IR-VERDICT <b>-window-debt FAIL, and the window's report and c-limits stand. Like every failed
check, it makes the run exit 1 at its end.

The worker's work now runs through each timed window, as production's does, so the window's
text_trees buffer counts and pg_stat_statements include it.

Coverage after base-load. The coverage phase reads task 5's statements on base-load's clone.
It must neither run beside nor log worker work that the owe step created (the parent's
decision). So, only when coverage runs (not under SKIP_COVERAGE, and not in COVERAGE_ONLY mode,
where no window owed anything), and before any auto_explain setting or Dispatch restart,
clear_owed_windows sets windows_owed_at to null on exactly the rows whose marker still equals
their loadtest.owed_windows owed_at. The worker never reached these rows. Their windows were
written before the owe and still stand, so this is their settled state again. (Rows already owed
before the step are kept in the table too, and this rule clears them as well; a clone of the
settled template holds none of them.) Every other row is left as it is: rows the worker windowed,
rows owed again, and new debt. It prints one line per kind, and keeps it in the coverage phase's
window-debt.txt:
  IR-WINDOW-CLEAR build=base kind=<k> recorded=<n> cleared=<n> windowed=<n> owed_again=<n>
Then it reads the counts once more (READINESS build=base-coverage stage=coverage-start, inside a
300-second budget of its own), and prints
  IR-COVERAGE-WINDOW-DEBT build=base owed_again=<n> <the six named counts> debt=zero|nonzero (...)
Coverage never required zero, so nonzero debt does not fail the run: the line names it. A failed
clear or read fails the run, as the phase's other setup failures do.

The files
---------
make-job.py <name> <script> [script args...] [--env K=V ...] [--deadline s] [--cpu n] [--memory Gi]
  [--storage Gi] [--ephemeral Gi] [--session id] [--timed-label K=V] [--label K=V ...] > job.json
  Writes the Job (JSON, which kubectl reads as YAML): generateName infra-7290-<name>-; the image
  golang:1.27.3-trixie by its index digest through mirror.gcr.io (Go 1.27.3 is every commit's go.mod,
  and stack.sh builds the servers with GOTOOLCHAIN=local); the PostgreSQL 18 stack.sh selects
  (/usr/lib/postgresql/18/bin): pgdg's postgresql-18, with its contrib modules (auto_explain,
  pg_stat_statements, btree_gin), postgresql-18-pgvector, and pg_textsearch 1.5.1 built at its
  commit fa142d04 as .github/pgvector-textsearch/pgvector-textsearch.Dockerfile builds it, apt's
  signing key checked by its sha256, no cluster made or started; uv 0.13.5 installed by its release
  sha256 for the file store; zstd for the copy of the settled template;
  the script run as uid 1000 (Postgres refuses root) from /work/job, where lib.sh, run.sh, copy.sh,
  capture.sh, parts.sh, unmeasured.sh, CompareRule's compare_carry.py, compare_physical.py and
  plan_statements.py, v1same_pair.py, relay_follow.py, stub-envoy.py and control-delay.patch arrive as
  one base64 tar.xz variable (JOB_FILES_BUNDLE, at most 127 KiB of base64, so JOB_FILES_BUNDLE=<base64>
  stays under the kernel's 128 KiB for one environment string; tar and xz carry no time, so the same
  commit makes the same bundle), and the image's name in JOB_IMAGE;
  labels owner sjawhar and project infra, each --label, the session label theorem.dev/omp-session (default the
  session that asked for the run, 01a23a5b-1079-749e-84dd-507769c2eaed: in a Legion pod PI_SESSION_ID
  names a subagent that ends before the Job) and its title annotation; theorem.dev/kind
  dispatch-issue-reads-load; theorem.dev/cpu-qos guaranteed with CPU request = limit (a timed run,
  which build-cpu-burst would otherwise lower); the compute class default with no runtimeClassName;
  activeDeadlineSeconds (default 86400, the class's ceiling; make-job.py's comment gives the sum of
  the phases a run fits in) refused above 86400; backoffLimit 0 (no automatic retry;
  another attempt is an explicit new run); an ephemeral
  build-scratch claim of --storage GiB at /work and --ephemeral GiB of the container's own disk.
lib.sh (sourced by run.sh): say/fail with the prefix $P (default IR); the stage-in of each input by
  its generation with its sha256 checked (stage_in, from INPUTS) and the upload of each phase's output
  (upload, phase_end), both through the JSON API with the metadata server's token on fd 3 (gcs_curl),
  never in an argument; an upload sends its file with curl -T (put_object), never through memory;
  the checkout of MEASURE, with BASE's and HEAD's commits beside it, from the
  public repository with no credential; quiet_diff (decision P1's guard, "The measuring commit" below);
  build_binary (stack.sh setup with LOADTEST_DISPATCH_COMMIT, the binary kept as bin/dispatch-<name>
  with its <binary>.json, refused unless its dispatch_commit is the commit asked for),
  build_control_binary (the isolated delayed head described below), judge_control and use_binary;
  Postgres through the stack (q, pg_url), every start of which preloads pg_stat_statements beside
  pg_textsearch (LOADTEST_PG_PRELOAD, the harness's stack.sh); the file store (moto 5.2.6's S3 server on port 0,
  read back from the port it reports; DISPATCH_FILE_STORE_BUCKET and AWS_ENDPOINT_URL_S3 passed to the
  stack's Dispatch through LOADTEST_DISPATCH_ENV, with DISPATCH_TEST_EMBEDDER_OFF=1 so the AWS region
  the store needs builds no Bedrock embedder); reset_on (stack.sh reset on one binary, with the stub
  listener or the stack's own); the block-index readiness counts and the owed windows of a load window
  (window_kind, owe_production_windows, window_debt_start, window_debt_end, clear_owed_windows; see
  "Owed windows in each load window"); the phase timer and the verdict lines.
run.sh BASE HEAD MEASURE: normally the phases, in order (its header lists them): builds, template,
  writes, head-boot, readback, forms, v1same-base, base-load, coverage, v1same-head, boot-read,
  forms-head, head-load, control-load. COVERAGE_ONLY=1 instead runs builds, template, writes,
  coverage (see below); HEAD_LOAD_ONLY=1 runs builds, template, writes, forms-head and head-load
  ("Head-load-only mode" below).
  Each phase prints "IR-PHASE <name> begin/end seconds=... disk_used=... disk_free=..." and uploads
  its directory as out/infra/infra-7290/<RUN_ID>/<pod>/<nn>-<name>.tar.gz, then verdicts-<nn>.txt.
  Python's tarfile writes the archive and copies each file up to the size it stats as it reaches
  it, so a log a running Dispatch still appends to is archived up to that size (GNU tar exits 1 on
  it: "file changed as we read it"); a file that shrinks or cannot be read fails the archive. A
  failed archive or upload prints IR-FAILED, uploads nothing after it and stops the run; in the
  exit trap it returns 1 instead, and the run keeps its own exit status and the trap's cleanup.
  Verdict lines include quiet-diff, builds, copy-gate (where a links read is staged), readback,
  dry-pass, dry-pass-head, c-v1-same, c-limits-negative-control, c-boot-read, c-boot-read-windows
  and c-limits ("IR-VERDICT <check> PASS|FAIL ..."), head-fill-driver FAIL where the fill window
  did not run or its fill did not end, and <build>-window-debt FAIL when a window's end reading of
  its owed windows fails.
  A failure of the quiet diff, the builds, the template, the writes (the copy's gate among them), the
  read-back or either dry pass stops the run.
  Read-back passes the exact timed WORKLOAD file with required -workload. It checks live coverage
  requirement IDs against document_blocks for every weighted coverage target, cohort issue and
  writes.json coverage target, even when writes.json holds no coverage of that cohort issue.
  A missing or stale indexed ID fails before either timed window; skeleton movement cannot hide it.
  The writes owe every replaced live history its canonical docs/refs index, and seed-finish drains
  that debt before dispatch_seed is promoted. No scratch graph address or index row is copied.
  Other failed checks remain recorded, and the run exits 1 at its end.
copy.sh (sourced by run.sh): the copy of the settled template, stored by a producing run
  (SNAPSHOT_TEMPLATE=1) and restored by a later run at the same base (TEMPLATE_SNAPSHOT); "The copy of
  the settled template" below. tests/: its script tests and their controls.
capture.sh (sourced by run.sh): the statement-capture run (STATEMENT_CAPTURE=1); "Statement capture"
  below.
parts.sh (sourced by run.sh and make-part.sh): the four Jobs of a frozen head (LIMITS_PART) and the
  diagnostic L-U; "The four Jobs of a frozen head" and "The diagnostic L-U" below.
unmeasured.sh (sourced by run.sh): L-U's steps; relay_follow.py, its live socket client (step 5-relay).
make-part.sh PART SNAPSHOT BASE HEAD MEASURE INPUTS_FILE RUN_ID [make-job.py option...] > job.json (in
  the issue pod): one of those Jobs, with today's one Job's resources and timing labels.
climits_report.py --part L-V=DIR ... --part L-C=DIR, or --one DIR (in the issue pod): the one report
  of c-limits, c-boot-read and c-v1-same over the four Jobs' kept outputs (or today's one Job's); "The
  four Jobs of a frozen head" below.
v1same_pair.py PLAN BASE HEAD OUT (run by L-6916's v1same-head phase): c-v1-same's #6916
  comparison of the two servers' captures; "The four Jobs of a frozen head" below.
compare_carry.py, compare_physical.py, plan_statements.py, test_carry_proof.py: CompareRule's carry
  proof tools, taken unchanged: the capture comparison and the plan shapes, the physical readings and
  the carry gate, the plan step that writes scan-list.txt, and their tests.
stub-envoy.py <roster.json>: the listener of c-v1-same, after INFRA-6776's: port 0, reported on its
  first line; GET /v1/sessions, /v1/registry/<id> and /v1/interests/ from a roster of each seeded
  claim's and route's session, alternately live and unresponsive, at one fixed last_seen.
stage.sh <run> <file>... (in the issue pod): each input to gs://theorem-build-io/in/infra/infra-7290/<run>/
  by the JSON API, refused if it exists; prints the INPUTS lines. It refuses map.json, a census and a
  ranking by name: they name production.
await-job.sh <job> <out file>, cloudlog.sh <job> <out file> (in the issue pod): wait for the Job's end
  on the manager, then its newest pod's whole log from Cloud Logging (heavy-work.md's logs function).

c-limits' isolated delay control
--------------------------------
Verification v13 defines this control:
dispatch://INFRA-7290/artifact/verification-md@v13
(approved in dispatch://INFRA-7290/comment/10c8a459-5c3e-4ba8-b6bc-935a28052bd3).
The normal dispatch-base and dispatch-head binaries, source exports and build records stay
unchanged and contain no delay. The base's unchanged load window and report are informational
beside the head. A base that meets the limits does not invalidate the control.

After building head, build_control_binary copies its complete export, including any pprof
overlay, into dispatch-src/<HEAD>-control-<first 12 hex of the patch sha256>. It applies the
Job's control-delay.patch only there, with git apply isolated from repositories above it.
It builds dispatch-control with stack.sh's GOWORK=off GOTOOLCHAIN=local command and derives its
record from dispatch-head.json, replacing patch, patch_sha256, dispatch_binary_sha256 and
go_version. A wrong head commit, inapplicable patch or binary identical to head fails the build.

The patch changes only accesslog.serveLogged: after the measured span starts, every request
whose User-Agent starts with loadgen-issue-reads/ sleeps 1,100 ms with time.Sleep before serving.
It selects no route or form, and a client cancellation does not interrupt the sleep.
Only dispatch-control contains it. No forms pass, writes capture, read-back or normal window
runs against that binary.

After head-load, and only if the head window ran, control-load resets dispatch-control onto a
fresh clone with the real listener, waits for the backlink fill, then runs the unchanged workload
and report with FORMS_HEAD. No project-artifacts-alone probe runs on the control.
The workload, cohort, rates, limits, window length, driver flags (max-in-flight remains 512)
and forms are unchanged. c-limits remains the normal head report's verdict.

judge_control HEAD_REPORT CONTROL_REPORT LOG REPORT_STATUS WORKLOAD is one standalone function
in lib.sh. It returns success only when all four conditions hold:
1. The unchanged control report exits nonzero.
2. Every p95, p99 and cohort-p99 verdict fails, with at least one latency verdict present.
3. Its latency (check, subject) keys match the current run's head report, including multiplicities:
   cohort-p99 has separate v1/all-read verdicts with the same key. A missing head report fails.
4. Every selected workload access line records elapsed_ms >= 1100, and each variant's selected
   count equals rates[].lines. Selection follows the reporter's inclusive completion-time interval
   [window_start, lines_until], not window_end; timestamps retain nanosecond precision.

The unchanged report's sample and completeness checks still apply. Every non-latency verdict
(including rate, lines, cohort-reads, status, read_shape and 5xx) must pass. The judge lists each
failure, checks missed against failed verdicts, rejects unreadable_log_lines, and fails on a
missing/unreadable report, malformed workload log line or inconsistent variant/count coverage.
Missing samples can never substitute for latency rejection. The judge's condition lines are
retained in control-judge.txt and included in c-limits-negative-control's detail on PASS or FAIL.
Any failed check still makes the whole run fail at its end.

What run.sh does that the plan leaves to the Job
------------------------------------------------
- Every timed or compared request waits for a settled ask kept count (cybermonklabs/legion#10660):
  every ask with its backlink_counts row, backlink_marks and backlink_pending empty, read by
  kept-settle.sh. The template waits before its swap (kept_settle_dispatch base-template, bound
  TEMPLATE_READINESS_SECONDS), since the seed, the backfill and the writes ran with #10660's
  triggers in place; every later reset_on waits after its server starts (bound KEPT_SETTLE_SECONDS,
  600 s: a clone of the settled template reads settled at once). The template's first two boots
  skip it (KEPT_SETTLE_AT_RESET=0). Each wait prints KEPT-SETTLED with the counts,
  count(distinct definition) and the seconds waited, KEPT-SETTLE each 60 s while it waits, and
  fails the run at its bound; each window prints KEPT-WINDOW as its clock starts.
- Readings beside the checks, none of which changes a read, its order, width, rate, window or bound
  (dispatch://INFRA-7290/comment/688026e5-4a69-416c-aa9d-12c99d3370a9):
  - Each side's c-v1-same capture, its warm reads included, resets pg_stat_statements before it
    (v1same_readings_begin) and snapshots them after it, before the comparison
    (<phase>/pg-stat-statements.json, v1same_readings_end), as each timed window does.
  - buffer_summary prints, for each of those snapshots and each window's, dispatch's statements summed
    and each closure statement and count statement with its shared blocks hit and read per call
    (BUFFERS lines). PostgreSQL 18's pg_stat_statements keeps no comment before a statement, so the
    closure's statements are told by their own starts (CLOSURE_STATEMENT_RX: the out and in
    statements and resolveNodes' loaders, which the graph read shares) and the count by
    backlinkCountSQL's (COUNT_STATEMENT_RX).
  - During each capture a sampler reads those statements' running totals and dispatch's sum each
    second on one connection (<phase>/buffer-samples.txt: UTC time|kind|queryid|toplevel|calls|hit|
    read|dirtied|written|rows|total ms), so a 503 is placed against what ran beside it; the
    snapshot gives each queryid's text, and pg-log/start.json's started_at is where the capture
    starts.
  - Each capture reads the buffer cache twice, at its start and at its end (buffercache_read; the
    architect, Envoy 1b0cc316): the shared buffers each of the closure's relations holds
    (BUFFERCACHE_TABLES and BUFFERCACHE_INDEXES: every table and index the closure's H9 plans scan,
    the indexes the count's plan adds, and graph_tuples), from pg_buffercache created in the
    database postgres, with the totals of shared_buffers, and each relation's pg_statio_user_tables
    and pg_statio_user_indexes counters (<phase>/buffercache.txt; BUFFERCACHE lines). Where the
    image holds no pg_buffercache, the run says so (BUFFERCACHE unavailable) and keeps the statio
    counters alone.
  - kept-stats.sh reads main's kept count worker (#10660) over each capture and each timed window
    (base, head-fill, head, control): its statements from pg_stat_statements at both ends, and its
    open transactions from pg_stat_activity every 200 ms on one connection (KEPT-WORK lines;
    <phase>/kept-<label>.before, .after, .xacts). A reading that fails prints KEPT-WORK-FAILED or
    BUFFERS-FAILED and the run goes on.
- stack.sh seed is not run: it writes the stack's own LG* projects, and no request of this run goes
  to them (P4). The template is the census's shapes alone: an empty dispatch_seed cloned by stack.sh
  reset and migrated by the BASE server's boot, the shapes seeded into it through the base's newest
  migration, then the API writes on a clone of that, settled by loadgen seed-finish (the stack seed's
  own last step), which becomes dispatch_seed for every later reset.
- Every Dispatch boot of the run may take LOADTEST_DISPATCH_HEALTHZ_SECONDS (run.sh sets 10800): the
  first boot of a freshly seeded copy ran past stack.sh's default 120 s in run 1. Each RESET line gives
  its boot's seconds, and HEAD-BOOT the HEAD server's first boot (its migrations and the version
  count's fill), measured before the base's hours.
- c-v1-same: the compared issues are the workload's cohort and at least ten more of the population
  (each key ranked by the sha256 of "<RNG_SEED>:<key>"), 30 at least; each one's deepest document
  and its file of the most versions among those whose newest version's bytes the seeded copy holds,
  and every project document and session file of targets.json. Each entry of v1-same-routes.txt is
  read for each applicable target with and without Dispatch-Trees: 1, with no cut and at a cut (a version route
  at half a second after the version it reads; another route of a document after its middle
  version; an issue's route after its deepest document's middle version, except a message by id
  uses half a second after that message's own created_at), in each form and version the entry
  names. Version cuts come from the artifact's version list (GET /api/v1/artifacts/{id}), read
  once; the plan reads no version route. A version route reads only a version whose bytes the
  seeded copy holds, which run.sh's v1same_readable takes from the shapes: seed-issue-shape writes
  the text of a Markdown version and the bytes of a served version and of one production keeps in
  the row, but an unserved version whose bytes production keeps in the file store gets a row with
  no object, and one whose bytes production holds nowhere gets neither; a read of either answers
  500. A file's newest is read where its bytes are held, and its older version is the newest below
  the newest whose bytes are held; a document's are its newest and its first version, each where
  held. A project's or a session's file that no shape holds stops the run.
  GET /api/v1/projects/{key}/artifacts is read for every project of the seeded copy (v1same_projects,
  from the stack's database), plain and with unlinked=true, at a cut half a second after the middle
  version, by its writing time, of every artifact whose project_key it is (one second after the
  project's creation where it holds none). The run stops where the copy holds no project. Its row
  of routes.tsv is the project lists' own count, and the c-v1-same verdict names it.
  Handoff-body reads use a real id from the issue's handoff list. Change-set reads use from/to
  for the first and last stored Markdown versions, read through q from the stack's database;
  these do not replace the separate newest/older mixed-representation version reads. The two
  subscriber routes use the existing person credential. Artifact asks/comments/events/subscribers
  read project-owned artifacts only; issue and conversation owners are not successful cases.
  Generic metadata, versions, references, reviews and /me/documents/{id}/read include session
  files as successful cases too; the last-read route answers a null marker where none was stored.
  A target with no sub-id, held version or pair of Markdown versions is reported in skipped.txt.
  The plan is made once on the base, with each target's owner kind, and reused unchanged at the
  head. required.tsv lists every supported entry/owner/trees/cut/form that needs a matching 200:
  each route's forms, with and without Dispatch-Trees, at the present and at a cut where the
  route answers one. A refused cut is an extra case, never successful coverage.
  The inventory derives the refusal from route.decoded(): as_of=undeclared emits
  expect=query-refusal, which capture metadata preserves and the comparator accepts only as
  400 QUERY_KEY_UNKNOWN naming key=as_of on both sides. Other refused cuts keep as_of=refuses
  and expect=refusal, requiring exactly 400 AS_OF_NOT_SERVED. Successes still require 200.
  It compares Content-Type and body bytes for both, masking only the top-level referenced_by_count
  in a successful GET /api/v1/issues/{key}. An identical unexpected error still fails.
  routes.tsv reports each entry's reads, identical successes, equal refusals and differences.
  coverage.tsv counts matching 200 pairs per required cell; missing.tsv names each empty cell,
  which fails c-v1-same even when the comparison alone passes. Missing capture statuses and an
  incomplete comparison supply no successful coverage. Legitimate individual skips remain
  reported; they never silently remove an entire required route/owner/form.
  After each stub-listener reset, reset_on expires only the cloned dispatch database's
  route_roster row and advances its sent_at. The seed's factual roster expires in year 9999,
  so ENVOY_URL alone would leave the stub unused. Advancing sent_at also replaces the metadata
  of a roster the running process already built; deleting the row can leave that cached answer
  newer than the missing row and skip the listener again. The next roster read fetches the
  fixed live/unresponsive list. A failed adjustment stops the harness before RESET reports
  success. dispatch_seed and every real-listener reset keep their factual roster unchanged.
  This changes no request, comparison mask, required success, concurrency or phase order.
  The bounded local roster proof is:
    bash /legion/scratch/tmp/infra-7290-roster-proof/prove.sh
  It retains the prior lib.sh, commands, output, exit statuses and raw captures under its
  proof directory. It runs exact BASE dff85414 and HEAD 68bc5d39 binaries on storetest database
  clones, with the archived fixed stub roster and the eight affected claim pairs. The unchanged
  comparator checks all eight issue bodies with and without trees, masking only its existing
  top-level referenced_by_count exception. Controls reproduce the old moving takeable_at,
  exercise an already-built process cache, preserve a real reset's factual roster and the
  seed roster, and make a real SQL error stop reset success. The proof runs the actual
  reset_on/q code and real psql, Dispatch processes and stub-envoy.py; only stack reset and
  binary-selection orchestration are simulated around the already-running processes.
  This small fixture is not the corpus, a full c-v1-same pass, a REFERENCES_TIMEOUT fix or a
  new result for either immutable live run.
  Operation-budgeted routes run one read at a time, with every earlier ordinary read drained
  before each one starts and no later read starting until it ends. The fifteen whole GET route
  patterns cover issue references/results/coverage/decisions, document text/blocks/block paths,
  and every artifact version route (generic, issue, project and agent). Cuts, cache hits, inline
  versions and file downloads take the same conservative serial lane. Artifact reference routes
  remain ordinary. V1SAME_PARALLEL keeps its existing default 8 and caller setting; set it to 128
  for the compatibility run's ordinary routes. Each capture prints ordinary=<width> budgeted=1.
  The ordered plan, credentials, trees headers, expected statuses, masks and required cells stay
  unchanged. A matching unexpected 503 still fails; no read is retried or relabelled.
  Each operation-budgeted read of each side's capture, L-V's and L-6916's alike, follows its own
  unrecorded warm reads, all with the same path, credential and trees header and nothing among them,
  in the budgeted read's serial lane: a warm read, then another while the last one answered 503
  REFERENCES_TIMEOUT (cut off at the references closure's 2 s bound before it had read all its data,
  so the next one starts warmer), at most ten, then the one recorded read. Any other answer, a 503 of
  another code included, ends the warming; a target whose ten warm reads all reach the bound is
  recorded anyway. Both servers follow the same rule with the same cap, and ordinary reads get no
  warm read. c-v1-same compares bodies between builds, so cache state is a condition both sides hold
  alike, not something the check measures (the architect, Envoy 739cb9ba, bbca60ca and 446f8ed1).
  Each warm read's status and body files go to the sibling directory <phase>/capture-warm as
  <key>.<attempt>.status and .body, which the phase archive keeps and no comparison or coverage
  reads, beside offsets.tsv: the Dispatch log's size before each target's first warm read and after
  its recorded read, and its count of warm reads. <phase>/capture/warm.tsv has a header and, for each
  budgeted read, a row for each warm read (read warm1 to warm10) and one for the recorded read (read
  recorded): key, entry, variant, target, read, status, elapsed_ms, db_ms, warm_reads (the target's
  count of warm reads) and match. The statuses are the client's. elapsed_ms and db_ms are those of
  the server's own line of each read (msg="dispatch: request" in the phase's dispatch.log), taken
  only where the request lines between the target's two offsets are exactly one for each of its
  reads, in order, each of the read's route, path and user agent loadgen-v1same, with the status its
  client read. Otherwise the target's rows keep their statuses, put - for the server's figures and
  say why in match ("refused: ..."). One line gives the counts, each count of warm reads with its
  number of targets:
    V1SAME warm reads: <n> budgeted, warm reads per target <count>×<targets> ..., warm statuses <status>×<n> ..., recorded statuses ...; the server's lines matched <m>, refused <r> (<capture>/warm.tsv)
  or V1SAME-WARM-FAILED where warm.tsv cannot be written; the capture and its comparison stand. The
  figures decide nothing. No bound, deadline, expected status or re-read rule changes; a warm read
  is never compared and never replaces a recorded read, the recorded read is never repeated, and a
  recorded read that answers 503 while warm still fails the comparison.
  Each side's capture starts after its settle (v1same_settle; the architect, Envoy c0b5a6c5): P1's
  fill wait on that side's server, after its reset and before the block index wait, so no backlink
  count fill reads beside one side's capture alone. The base's server holds no
  issue_backlink_count_definitions, so it has no fill, and its settle stays reset_on's kept count
  wait and the block index wait. One line per side:
    V1SAME-SETTLE head waited <s> s for the backlink count fill: definition <id> fill_started_at=<time> fill_ended_at=<time>
    V1SAME-SETTLE base holds no backlink count, so no fill: its settle is reset_on's kept count wait and the block index wait
  and the c-v1-same verdict (c-v1-same-6916 in L-6916) ends with both: "settled before each
  capture: <the base's>; <the head's>". A fill not ended within the wait's 2 h stops the run (P1).
  Right before its first references target (GET /api/v1/issues/{key}/references), after the drain
  before that target and before its first warm read, each side's capture reads the files of the
  comments loader's relations, comments, comments_id_text, graph_nodes and graph_nodes_pkey, into
  /dev/null once (the architect, Envoy b2294543): every segment of each one's main fork
  (data_directory/pg_relation_filepath, then .1, .2, ...), with cat and not pg_prewarm, so neither
  side's catalog gains an extension. Both sides run the same code. A relation that database
  dispatch's schema public lacks stops the run before the capture's first read. One line per side:
    V1SAME-PAGE-CACHE phase=<phase> before <key>, the first references target: <n> files, <bytes> bytes, <s> s: <relation> <file> <bytes>, ...
  Each capture retains complete PostgreSQL .log/.log.* files written during it under the phase's
  pg-log/files directory. Hard links made at capture start preserve rotated/unlinked logs;
  unchanged earlier files are removed from that directory before the existing phase archive.
  pg-log/start.json and end.json record UTC boundaries, source names, inode identities and sizes.
  Retained files include their earlier bytes and may keep growing until phase_end stats them.
  No records are sliced or silently truncated, and background SQL is not attributed to a request.
  Existing >=50 ms slow statements and SQL errors remain available without SQL/log-setting changes.
  The bounded scheduler/retention/Job proof is:
    bash /legion/scratch/tmp/infra-7290-scheduler-proof/prove.sh
  It retains original scripts, exact commands, statuses, loopback HTTP traces and actual phase
  archives. It checks all fifteen serial patterns, ordinary width 128, drain boundaries, sibling
  listener lifetime, all 7060 original plan rows, unchanged comparison/coverage, multiline SQL
  retention, phase modes and backoffLimit 0 with the exact three-file bundle. Mocked full-plan
  execution is request-preservation evidence only, not HTTP or database performance evidence.
  This does not establish that serial capture fixes the real REFERENCES_TIMEOUT failures.
- c-boot-read: the four credential cases with curl. The stack mints no token carrying a cut (Dispatch
  mints none; only the agent-secrets broker's token carries one), so that case is a read-only token
  (POST /api/v1/me/agent-tokens, scopes read, by the stack's person) with as_of on the query; the run
  prints a NOTE saying so.
- coverage: the same auto_explain settings (session_preload_libraries=auto_explain,
  log_min_duration=0, log_analyze=on, log_buffers=on, log_format=json, log_nested_statements=on,
  log_timezone=UTC), with Dispatch restarted to apply them. The ordinary full run reads every
  writes.json coverage target plus the workload cohort after the base load. COVERAGE_KEYS selects
  those named coverage targets instead, still unioned with the unchanged cohort. Each selected
  issue gets exactly three sequential agent GET /api/v1/issues/{key}/coverage reads and the existing
  one-second wait after each request. No extra query parameter or request header is added.
  The first snapshot skips existing Postgres log bytes. Every later scan captures all files' end
  offsets before reading, parses only [previous end, captured end), and retains the original UTC
  millisecond window filter. Renamed .log/.log.* files are followed by device/inode; new files
  start at zero. Missing prior inodes, shrinking/overwritten checkpoints, stat/read failures,
  incomplete or malformed in-window JSON plans, and reads without a plan fail the phase.
  A fixed 256-byte cursor checkpoint is checked separately, not parsed or counted as scanned_bytes.
  It detects a changed checkpoint after truncation/regrowth; it is not a full-file integrity hash.
  Each read prints status_and_seconds, valid, requirements, scan_seconds, scanned_bytes, log_bytes
  and checkpoint_bytes. scan_seconds includes bounded log I/O, parsing and response validation;
  log_bytes is the captured size of all tracked logs, not the amount scanned.
  <key>.read<i>.coverage.json keeps each response. <key>.read<i>.plans.log keeps complete selected
  log entries, and .plans.json keeps complete decoded plans plus issue/read, query text/SHA-256,
  duration_ms and root actual_rows/actual_loops (null when absent). .raw/ keeps every byte range
  scanned, including out-of-window/background entries; .scan.json records ranges, offsets,
  file identities, byte counts, status and failures. No statement is attributed to a route merely
  because it shares its time window. statements.txt is deterministic TSV by issue/read, then
  descending duration, with full escaped query text, identity, time, rows and loops (or missing).
  statements.json retains the same statements with every plan node for later attribution.
  A non-200 response, failed curl, invalid JSON body, mismatched issue or non-array requirements
  fails the read; it never increments completed-read progress.
  SKIP_COVERAGE=1 skips this phase's work for a run whose task 5 base plans come from another run:
  the phase still begins and ends (so later phases keep their numbers), prints "COVERAGE skipped
  (SKIP_COVERAGE)" and changes no database setting, restarts nothing and reads nothing. It changes
  no other phase, read, limit or check.
- Progress: each c-v1-same capture (v1same-base, v1same-head) prints at every 500th read it starts
  "IR-V1SAME-PROGRESS <time> phase=<phase> dir=<capture dir> submitted=<n> of <total> reads
  (started, not all completed)", <time> being date -u +%FT%TZ (2026-12-08T06:08:19Z). A submitted
  read may still be running, up to V1SAME_PARALLEL ordinary reads or one budgeted read and its warm
  reads; the capture's "IR-V1SAME captured ..." line, printed after the wait for every read, marks
  completion. The capture runs in a subshell of its own, so its waits wait for its reads alone:
  the stub listener (stub_listener) is no child of that subshell and keeps serving after it.
  Coverage prints each read's scan telemetry immediately. At every 500th valid read, after its
  complete plans are kept, it also prints "IR-COVERAGE-PROGRESS <time> phase=coverage dir=<phase dir>
  processed=<n> of <total> reads (each read done, its plans kept)", where total is three reads per
  issue of issues.txt. This is completed-read progress, unlike V1SAME's submitted-read progress.
- Each timed window uses its own build's slowest form per hidden-query target. The forms and
  forms-head phases each send two warm and five measured requests per candidate form.
  FORMS_PARALLEL controls concurrent targets (default 1). Each target's forms remain sequential.
  Use FORMS_PARALLEL=4 for the approved parallel pass. Increase it only after checking CPU headroom.
  The head pass writes choices.txt with both builds' choices for every target. It also logs differences.
  Each timed report states FORMS_PARALLEL and retains the forms file used by that window.
- pg_stat_statements is preloaded before the template starts. Each timed window resets its counters.
  approvals-at-cut.txt records openApprovalAsksAtCutStatement's calls, shared hit/read blocks per
  call and mean execution time. The collector matches normalized query syntax, not JSON key literals.
  The base and head reports each include this line.
  Immediately after each driver's requests drain, before other collectors or any later reset,
  pg-stat-statements.json keeps every pg_stat_statements row and installed-version column, full
  query text, database_name/role_name, the extension version and pg_stat_statements_info (dealloc
  and stats_reset). Even a failed driver gets a snapshot of its partial window. STATEMENTS-TOP
  prints the saved snapshot's top 10 by total execution time: calls, mean_ms, total_ms and
  share_pct of all rows' execution time. Only these log lines truncate query text (180 characters).
  Read, parse or save errors record a FAIL verdict; no complete filename is published on failure.
  The existing approval_cut_statements collector and approvals-at-cut.txt remain unchanged.
  After the head window's snapshot and report, project-artifacts-alone/ probes each distinct
  positive-weight project of the workload's v1-project-artifacts variant, in workload order,
  one GET at a time, without retries. requests.jsonl records the exact workload targets, the
  head forms.json choice (including its filled cut), credential, expected status and path.
  Projects present only in targets.json are not added. The request uses the driver's agent
  credential (or person-issue-reads for a person variant), Accept, user agent, 60 s total timeout
  and 5 s connection timeout. No diagnostic query parameter or header changes its form.
  Each numbered read directory keeps request.json, body.json, client.json (HTTP status and
  elapsed seconds), curl.exit/error log, the exact completion access.log and parsed access.json
  (status, elapsed_ms, db_ms, db_wait_ms, db_calls), result.json and pg-stat-statements.json.
  The counters reset before each probe only after the complete head-window snapshot is saved.
  A pre-request log inode/byte cursor and matching method/route/path/user agent identify the
  request, including a 499 completion after the client times out. The collector waits up to
  60 s after client end for that line before taking the per-read snapshot or sending another read.
  Log rotation/truncation, missing/ambiguous lines or missing metrics fail collection; if request
  completion is unverified, later projects are explicitly not_sent rather than risk overlap.
  A failed per-read snapshot also prevents later resets. HTTP/transport errors and timeouts
  remain errors (no retry, 000 is not a successful HTTP answer); results.jsonl and one
  PROJECT-ARTIFACTS-ALONE line per project retain them and the collector records a FAIL verdict.
  These snapshots include all databases and any background work in their interval; a statement
  in one is not by itself proof that this request executed it. Probe lines are outside the
  load window and sent after its report; neither collector changes the timed traffic or limits.
  The bounded, rerunnable private collector proof is:
    bash /legion/scratch/tmp/infra-7290-collectors-proof/prove.sh
  It sources the current lib.sh/run.sh function definitions, starts an isolated PostgreSQL with
  pg_stat_statements preloaded under its own proof directory, and uses a loopback HTTP stub with
  real-format access logs, including an actual 60 s client timeout. It retains exact commands,
  statuses, snapshots, request intervals, errors, assertions and syntax/self-check results there.
  Fixture times do not measure Dispatch performance and establish no production diagnosis.
- P1: where HEAD holds issue_backlink_count_definitions (the backlink count, #6552), the head's dry
  pass, the control's window and each side's c-v1-same capture (v1same_settle) each wait, after
  their own reset, for the fill-end record (fill_ended_at) of the definition the running head
  process holds. That reset's Dispatch log names it: the definition of its last "dispatch: backlink
  count definition registered" line, unless a later "... unverifiable" line dropped it. A completed
  fill of that definition counts at once; another definition's record never does. The wait reads
  every 10 s for up to 2 h and prints the definition, its fill_started_at and fill_ended_at, and the
  seconds waited. A failed query or log read fails the run. A server without the table has no fill
  to wait for.

The measuring commit (decision P1)
----------------------------------
run.sh takes three commits: BASE and HEAD, whose servers it builds (stack.sh setup with
LOADTEST_DISPATCH_COMMIT, each from a `git archive` export of that commit), and MEASURE, HEAD merged
with the harness branch, which it checks out: loadgen, stack.sh, the seed, the workload and the
lists come from MEASURE, and the BUILT line gives loadgen's sha256. Before any build, the builds
phase runs quiet_diff: `go list -deps -f '{{.Dir}} {{.GoFiles}} {{.CgoFiles}} {{.EmbedFiles}}'
./cmd/dispatch` in packages/envoy, with stack.sh's GOWORK=off GOTOOLCHAIN=local, at HEAD (an export of
its packages/envoy) and at MEASURE; the files of each that lie inside the repository; the union of
the two; and packages/envoy/go.mod and go.sum, packages/dispatch/web/, packages/dispatch/package.json
and bun.lock. `git diff --quiet HEAD MEASURE -- <that list>` must hold: a difference prints
IR-QUIET-DIFF-DIFFERS lines, records quiet-diff FAIL and stops the run. The phase's quiet-diff/
directory keeps the commands, both go lists, list.txt, `git diff --name-status HEAD MEASURE` (also
in the log as IR-QUIET-DIFF-NAME-STATUS lines) and instrument-paths.diff, the diff of the two
shipped paths only the instrument reads, loadtest/main.go and loadtest/stack.sh, which may differ.
The harness's _test.go files and testdata are in no list.

The copy of R7 and its gate
---------------------------
A staged links-read.jsonl (census-r7-jsonl@v2's links_by_rank and links_spread lines, and the three
issue lines, every key the shapes') makes the template phase's seed write the copy of R7
(ISSUE_SHAPE_LINKS_READ, seed-issue-shape's package doc), its filler record in filler.json
(ISSUE_SHAPE_FILLER_OUT). Once the writes phase has settled the template (dispatch_seed), loadgen
issue-reads-copy-gate reads it against that read with the read's own floors (the census.sql of
MEASURE): each count is a line of copy-gate.txt (IR-COPY-GATE), and a short count records
copy-gate FAIL and stops the run. The gate reads the template, not the seed's database, because the
SQL seed leaves out each newest version the writes upload and each ask their upload makes again.

The shapes must give the three issues at the read's sizes and arms, so build shapes.json with the
three's census-r7 issue lines as the first -census (a key two files name is read from the first):
  loadgen issue-reads-shapes -census r7-three.jsonl -census census-4.jsonl -map-out map.json \
    -shapes-out shapes.json -text-targets writes.json -skeletons skeletons.json
The filler's arm mix is then the read's first issue's arms, the mix the gate holds it to.

The copy of the settled template
--------------------------------
The template and writes phases (the census's shapes seeded, the writes, the block-index drain:
58,533 s at H9) depend on the base alone. copy.sh keeps their result once per base as a physical
copy of the whole Postgres directory, taken from a cleanly stopped cluster, and a later run at that
base restores it byte for byte in their place (INFRA-7172's conditions,
dispatch://INFRA-7290/comment/511ef38e-f89e-4344-a59c-c9bc4cd84de8). The tools that write the copy
are a pinned measuring commit's (MEASURE of the producing run), which meta.json records.

Producing (SNAPSHOT_TEMPLATE=1, with SCRIPTS_COMMIT the full commit of these scripts; STOP_AFTER=writes
for a run that builds the copy and reads nothing for any check): the writes phase runs as ever, its
copy gate and largest walk included. copy_produce then exports the file store's objects (moto keeps
them in memory) with each one's content type, metadata and SHA-256 checksum; keeps targets.json,
filler.json, c-v1-same's message and handoff, copy-gate.json, the template wait's readiness evidence
and its KEPT-SETTLED line; takes the physical reading (below); checkpoints and stops Postgres with
pg_ctl (a fast shutdown, waited for: stack.sh stop sends SIGKILL after 60 s); refuses a cluster that
pg_controldata does not read as "shut down"; writes meta.json; and writes one tar of copy/ and data/
(the whole data directory but postmaster.pid and postmaster.opts), zstd-compressed, then sends it to
  gs://theorem-build-io/results/INFRA-7290/copies/base-<BASE>/<RUN_ID>/<pod>/copy.tar.zst
with meta.json beside it: results/ has no age rule (in/ objects are deleted at 7 days, out/ at 60).
put_object sends the file with curl -T, never through memory, and the stored object's size and MD5
must be the file's. Postgres starts again. COPY-STORED prints the TEMPLATE_SNAPSHOT value, which
03-writes/copy-object.txt keeps.

meta.json: the key (the base commit and the base binary's sha256, every staged input's sha256, the
workload's first cohort issue, RNG_SEED); the tools (MEASURE, loadgen's sha256, the seed's and the
loadtest package's trees); these scripts (SCRIPTS_COMMIT and the sha256 of the Job's file bundle);
Postgres (version(), server_version_num, the postgresql-18 and postgresql-18-pgvector packages, the
pg_textsearch commit, the extensions of the databases postgres and dispatch_seed, and every setting
a configuration file, the command line or the environment sets); the image; the drain's evidence
(the READINESS initial and final lines, the drain's seconds, KEPT-SETTLED); the message and handoff
ids; the clean stop's pg_controldata; the file store's count and bytes; the producing run.

Restoring (TEMPLATE_SNAPSHOT="<object> <generation> <sha256>"): builds runs as ever. The template
phase starts the stack, fetches the object at that generation (another generation, or none, stops
the run), refuses it unless its sha256 is the one named, unpacks it beside the cluster, and refuses
it unless its key is the run's: the base commit and binary sha256; shapes.json, writes.json,
links-read.jsonl and workload.json (the same bytes, or staged in neither run); the workload's first
cohort issue; RNG_SEED (COPY-KEY-DIFFERS lines). skeletons.json and counted-relations.txt may differ.
It then stops Postgres, puts the copy's data directory in place of the cluster with the run's own
postgresql.conf, postgresql.auto.conf, pg_hba.conf and pg_ident.conf, starts it, checks
pg_stat_statements, and refuses the copy unless Postgres's version, packages, pg_textsearch commit,
extensions and settings read as meta.json's (COPY-POSTGRES-DIFFERS lines) and its schema is the base
binary's newest migration. It takes the physical reading and compares it with the copy's
(PHYSICAL-COMPARE: a record, never a gate), starts a new file store and loads the copy's objects
(a file whose sha256 is not its manifest's, or a bucket that then differs from the manifest, stops
the run), and writes the credentials. The writes phase restores targets.json, prints V1SAME-SUBIDS
from the copy's answers, reads the copy's kept count on dispatch_seed (KEPT-SETTLED at once, or the
run stops), prints TEMPLATE, runs the copy gate and the largest walk again, and sets the gate's
counts beside the producing run's (COPY-GATE-SOURCE equal, or each count that differs). Every later
phase is unchanged, in H9's order, on clones of the restored template. A failed gate stops the run
before its first window, with no reading.

The physical reading (copy_readings), at the producing run right before the stop and at each restore
right after the start, each with autovacuum off and no autovacuum worker running (autovacuum_hold;
on again before any later phase): the measures, by CompareRule's compare_physical.py read, which its
carry gate reads (physical-<stage>.txt), for each relation of schema public, each pg_catalog relation
that counted-relations.txt names (a staged input, so the list changes with no change here; lines
that start with # are comments; a statement-capture run's scan-list.txt is such a list), and each
such table's TOAST table and TOAST index (toast:<table>, toast-index:<table>, since their pg_toast
names differ between copies and no plan names them): pages and bytes from the relation's files, and
for a table its all-visible pages from its visibility map and its dead rows counted in the relation
(pgstattuple). physical-<stage>.jsonl holds one line per relation with those measures and, as
figures beside them, kind, access method, relpages, relallvisible, reltuples, n_live_tup, n_dead_tup
and the vacuums (pg_stat_all_tables, read on dispatch_seed itself, whose counters a clean stop
keeps). A listed relation the database does not hold is a line with present=false (the head-only
relations, at a base). The two extensions are installed only in a throwaway clone made by file copy
(the same pages, visibility map included), never in dispatch_seed or the stored copy; their
pg_catalog measures read the clone's catalogs after that install. A producing run stops in its
builds phase where the image lacks either extension; a restoring run names it (COPY-EXTENSIONS) and
leaves the measures out. Files: 03-writes/physical-source.{txt,jsonl} at the producing run (also in
the object's copy/), 02-template/physical-restored.{txt,jsonl} and physical-compare.txt at a
restore; each PHYSICAL-READING line names its files, and PHYSICAL-COMPARE holds pages, bytes,
all-visible pages and dead rows of each relation exactly to the copy's own source reading (a record,
never a gate). The copies of B1 (infra-7290-copy-b1-ccd91893-bf47z) and B2
(infra-7290-copy-b2-5b70d2ad-8cbxv) were made before the autovacuum hold and before these measures:
their source readings are in the older form (blocks, vm_all_visible, dead_tuple_count), which
PHYSICAL-COMPARE names and does not compare, and a relation autovacuum touched in their last seconds
before the stop can differ from its restore; that is no defect of the copy, whose restored reading
is what the carry gate uses. meta.json's lineage names the base the copy was seeded at and each base
that has migrated it since (none, for a copy as seeded; COPY-LINEAGE at each restore).

The plan shapes (clause 5 of the carry-proof rule). A restoring run with base-statements.jsonl staged
(the base server's dry-pass texts of this code pair, a statement-capture run's 0N-forms/
statements.jsonl) records, at the end of head-boot and before readback, the plan shape of each text
on the restored copy, dispatch_seed, by CompareRule's compare_carry.py plan-shapes (EXPLAIN
(GENERIC_PLAN, FORMAT JSON), which runs nothing): 04-head-boot/plan-shapes.jsonl and a PLAN-SHAPES
line. A figure in the Job; the carry proof compares two such files (compare_carry.py compare-plans).

To build a copy, run as "How to run it" says, with counted-relations.txt staged beside the other
inputs and
  --env SNAPSHOT_TEMPLATE=1 --env STOP_AFTER=writes --env SCRIPTS_COMMIT=<the commit of these scripts>
The tools are a pinned measuring commit (MEASURE, which meta.json records), replaced only when a
base's schema refuses it; the producing run that replaces it adds
  --env "TOOLS_REPLACES=<the replaced tools commit> <why, with the refusal's error line>"
which COPY-TOOLS prints and meta.json keeps as tools.replaces. --env "COPY_NOTE=<text>" keeps what the
maker records beside the inputs (an input that is gone, say) as meta.json's note.
To restore it, add --env "TEMPLATE_SNAPSHOT=<object> <generation> <sha256>" from the producing run's
COPY-STORED line, with the same shapes, writes, links read and workload staged (the same bytes: in/
objects are deleted at 7 days, so a later run stages them again).

Statement capture
-----------------
STATEMENT_CAPTURE=1, with TEMPLATE_SNAPSHOT naming the base's copy (capture.sh), is a run labelled
not-a-reading, once per code pair (a frozen head and its base), off the critical path and before the
frozen run: it restores the copy, boots the head (head-boot) and the base (readback) as the run does,
and runs the base's and the head's dry passes (forms, forms-head) with log_min_duration_statement =
0 for each pass alone, read back, then reset and read back (STATEMENT-LOG lines). It skips
v1same-base, base-load, coverage, v1same-head and boot-read and stops after forms-head (STOP_AFTER),
before any window; a timed run reads none of its files, and a timed run's dry passes log as ever.
Each pass keeps what the Postgres log gained during it (statements.log.zst) and each distinct text
the server logged once, with its count, total milliseconds and first parameters (statements.jsonl).
One predicate, plan_statements.py's plannable(), decides which texts are planned, for the pass's
statements.jsonl, for plan_statements.py extract and for its plan step: it leaves out session,
transaction and server-setting commands (UTILITY, ALTER SYSTEM among them, which capture.sh's own
reset logs) and a text that is wholly SQL comments once whitespace is stripped, an empty query, such
as pgx's ping "-- ping". A real statement that begins with a comment line is still planned. The pass
counts the texts it leaves out (utility=). CompareRule's plan_statements.py plan then plans each
pass's texts on the clone its server ran on (plans/scan-list.txt, plan-relations.tsv,
plan-failures.tsv, and plan-left-out.tsv for any text plannable() leaves out; a text that does not
plan stops the run), and forms-head's scan-list.txt is the union of both passes': every table and
index the generic plans scan, with each table's TOAST table and TOAST index, the carry proof's
relation list. To run it, as a restoring run with
  --env STATEMENT_CAPTURE=1 --env "TEMPLATE_SNAPSHOT=<object> <generation> <sha256>"
and the restoring run's inputs (skeletons.json included: readback runs).

The four Jobs of a frozen head
------------------------------
At a frozen head (plan v42, "The end shape"), c-limits, c-boot-read and c-v1-same run as four
concurrent Jobs, each restoring the base's copy (TEMPLATE_SNAPSHOT) in its template and writes phases
under every gate of the restore, then running its own phases in this file's order (parts.sh):
  L-V  readback, v1same-base, v1same-head (the head's capture and the comparison), boot-read (the
       API cases): c-v1-same and c-boot-read's cases, both captures on one node and one database
  L-B  readback, forms (the base's dry pass), base-load: the base's window, reported beside the head's
  L-H  head-boot, forms-head, head-load (the fill window, then 30 minutes): c-limits and c-boot-read's
       windows
  L-C  forms-head, control-load: c-limits' negative control, on the delayed control build (built only
       here), with its own dry pass, since every control request must take 1,100 ms whichever form
       the pass chose
  L-6916 readback, v1same-base, v1same-head on the copy built at #6916's parent 5ac82ddc (seeder
       e4054db2, never migrated), with BASE 5ac82ddc, HEAD #6916's merge 2fce6370 and MEASURE e4054db2:
       c-v1-same's #6916 sentence. Its route list is V1SAME_ROUTES_COMMIT's (the frozen head's
       measuring commit, read in the builds phase; V1SAME-ROUTES), so a route neither #6916 server
       serves is read too. v1same_pair.py compares the two captures in place of issue-reads-v1same
       compare: every read must have the same status, Content-Type and body on both sides (the
       top-level referenced_by_count of a 200 of GET /api/v1/issues/{key} alone masked); a pair of
       200s is an identical body, any other equal pair an equal refusal, compared, never inferred
       from a status; every required cell needs an equal read (verdict c-v1-same-6916). It times
       nothing, so its Job carries no timed label.
No Job runs coverage (task 5). The Job's environment names its part (LIMITS_PART) and that part's
phases (LIMITS_PHASES); a Job whose phases are not its part's, with no copy, or with another mode
(SNAPSHOT_TEMPLATE, STATEMENT_CAPTURE, COVERAGE_ONLY, HEAD_LOAD_ONLY, STOP_AFTER, SKIP_V1SAME) beside
its part stops before its builds. Its first lines name its copy and phases (LIMITS-PART), and its
template phase's evidence names the copy's object, generation, sha256 and lineage
(02-template/copy-restored.json, also the COPY-RESTORED line). L-C judges its control without a
head report: the control judge's condition c, the control's latency keys against the head report's,
is SKIP there, and a reader compares L-C's report with L-H's. make-part.sh writes each Job:
  bash make-part.sh L-V "<object> <generation> <sha256>" BASE HEAD MEASURE inputs.txt <run id>
  V1SAME_ROUTES_COMMIT=<measuring commit> bash make-part.sh L-6916 "<the 5ac82ddc copy>" 5ac82ddc… 2fce6370… e4054db2… inputs.txt <run id>
No Job holds every window now, so climits_report.py joins the four Jobs' kept outputs (each Job's
phase archives unpacked, its verdicts-NN.txt and its log, in one directory per Job) into one report:
each Job and the copy it restored (object, generation, sha256, lineage); each check's verdict line and
the Job that gave it; the base's window (L-B) beside the head's (L-H, its fill window and its 30
minutes), one line per report row with count, p50, p95, p99 and 5xx; and the control judge's
condition c over the two Jobs, L-C's control report's latency keys against L-H's head report's, with
its verdict (KEY-MATCH; the run exits 1 on a FAIL). Over today's one Job (--one) it prints the same
rows, key match and checks.

The script tests, in the issue pod with no database: tests/test-copy.sh runs the bucket functions,
the key and Postgres checks, the restore's gates (a damaged object, another copy's bytes under the
object, a wrong generation, a short copy-gate count, an unsettled kept count), a whole restore with
stubs for stack.sh and psql, the readings (measures on the clone, absent relations, a producing run
without the extensions) and the file store's round trip through two moto servers; tests/test-capture.sh
runs the statement log of a pass, the plan step and the plan shapes against a psql that answers as
Postgres would, comment-only texts and an ALTER SYSTEM among the texts left out; CompareRule's
test_carry_proof.py also tests plannable() through extract and plan; tests/test-parts.sh runs the
part check, run.sh's phase section for each part and for today's one Job in a sandbox of stubs (the
phases and their order, the control build, a failed gate stopping the Job in its template phase,
L-6916's route list and pair comparison, each side's settle after its reset and before its block
index wait, readings and capture, and the c-v1-same verdict naming both settles), the maker,
make-job.py's ceiling (a bundle of exactly 127 KiB of base64 made, the next length over it refused)
and the control judge with no head report;
tests/test-pair.sh runs v1same_pair.py on constructed captures
(equal bodies and refusals, a refusal with the same status and another body failing, statuses or
Content-Types that differ, the referenced_by_count mask, a missing side, a required cell with no
equal read); tests/test-v1same.sh runs run.sh's v1same_capture against tests/fake-dispatch.py (the
warm reads of each budgeted read: one more after each REFERENCES_TIMEOUT 503 and at most ten, none
after another 503 or a 200, nothing in flight or among them, the recorded read sent once; the warm
answers outside the capture, warm10 included; warm.tsv's rows, counts and refusals; v1same_pair.py
finding a recorded 503 beside a recorded 200 whatever the warm reads answered; the page cache read:
every segment of each of the four relations' main forks read once, on both sides, after every read
before the first references target ends and before its first warm read, and a relation the database
lacks stopping the capture's caller before any read; and each side's settle: the base waiting for no
fill, the head reading its definition's row each 10 s until fill_ended_at, and a fill not ended at
2 h stopping its caller);
tests/test-report.sh splits a constructed one-Job output into the four Jobs' outputs and requires
climits_report.py's report of the four to agree with its report of the one, and the key match to
fail where the control's keys differ from the head's;
tests/test-unmeasured.sh runs each step of the diagnostic L-U ("The diagnostic L-U" below) on stubs: its
statements, its lines from a constructed snapshot (the step's statements alone, a statement over 15 s
or a cancelled count statement making it over 15 s, another statement's cancellation not), its bounds,
the second timing of a step over 15 s while the sweep ran (and none otherwise, and the bound of the
wait for the sweep), the hold's batches, the settle, and relay_follow.py against tests/fake-live.py
(64 subscriptions a socket, a refusal, a first frame in two frames, each ping answered, and 1,025
sockets, past select()'s 1,024 descriptors); test-parts.sh holds L-U's phase, the order of its steps
and its Job's labels;
CompareRule's test_carry_proof.py tests its three tools (python3 -m unittest test_carry_proof, from
this directory); tests/controls.sh breaks each rule in a scratch copy of these scripts and requires
its cases to fail.

The diagnostic L-U
------------------
L-U is a Job of its own, not a reading (make-part.sh labels it infra-7290-reading=not-a-reading): it
times the backlink count's statements over many issues that no reading timed, against main's 30 s
role statement timeout. It restores the copy as every part does, builds, and in its one phase,
unmeasured, resets the head onto a clone of the template (reset_on head real), waits for the fill of
the definition the process holds (wait_backlink_fill, as v1same_settle waits) and no longer: the
first sweep, which starts at the fill's end, may run beside the steps, and a step timed under it is
an upper bound. It then holds every issue key from counting through the test hook
POST /api/v1/_test/backlink-hold (5,000 keys a request): the take still runs and a held issue keeps
its marks (refs.BacklinkWorker.count), so the debt stays whole through the steps and no count runs
beside them; the sweep skips a held issue (refs.BacklinkWorker.sweepIssue), so a sweep running at
the hold ends within seconds of it. Each step runs from a pg_stat_statements reset to a snapshot
($PHASE_DIR/<step>-t<timing>-pg-stat-statements.json); the harness's own statements run in sessions
pg_stat_statements does not track (uq):
  0-truncate  a truncate of refs (a counted relation that no foreign key names) in a transaction
            rolled back, in a session with pg_stat_statements.track = all, so the truncate trigger's
            mark of every issue (issue_backlink_mark_truncate's insert, which reads issues alone and
            so is not the SQL of 1-mark) has a row of its own beside the truncate's
  1-mark    envoy-dispatch mark-backlink-counts of the head's binary with DATABASE_URL (the docs'
            form), its wall time
  2-take    the mark loop's take of that mark (distribution, the expansion to an issue mark per
            issue, the queue delete), from the command's end until the inbox and the definition's
            queue are empty; in step 1's reset, with step 1's statement left out
  3-owed    with that whole debt pending: UNMEASURED_READS (5) rounds of the owed list and of the
            queue report's three reads (its repeatable read transaction, the fixed query read from the
            head), each the process's own text bound to the same parameters, so pg_stat_statements
            keeps them as the process's statements (unmeasured_sent finds each text in the head; a
            head that no longer sends one gets no read of the step's own, and the step names it);
            then a wait of up to 120 s for the process's own report, each minute; the process's
            passes run its owed list each 5 s meanwhile
  4-retire  one transaction writes a definition unseen for 8 days that holds a copy of every count
            and issue mark of the process's definition, so the pass that retires it deletes all its
            rows; a notice on the marks channel wakes the mark loop, whose next pass retires it
            (refs.retireBacklinkDefinitions, the two deletes that scan their tables); the step lasts
            until its row is gone
  5-relay   relay_follow.py subscribes every issue of the copy on the live socket, as the page
            subscribes, under the agent token: 64 a socket, a socket's most
            (contracts.LiveSocketMaxSubscriptions), on as many sockets as that takes (1,123 for
            71,846 issues), since nothing else bounds what one process follows: liveSocketSet admits
            any number of sockets (DISPATCH_MAX_LIVE_ROOMS and DISPATCH_MAX_DOC_CONNECTIONS bound
            document sockets alone), and the relay keeps one generation of subscriptions, by issue,
            for the whole process, so its generations read after a LISTEN names every followed issue.
            Once each subscription has its first frame or refusal, the relay's LISTEN connection
            (application_name dispatch-backlink-relay <process>) is ended with pg_terminate_backend,
            and the step lasts until the generations read of its next connection has run
Each timing prints, with the run's prefix:
  UNMEASURED <step> timing=<1|2> wall_ms=<n> statements=<k> sweep_running=<true|false>
  UNMEASURED-STATEMENT <step> max_ms=<n> mean_ms=<n> calls=<n> <first 120 characters of the text>
  UNMEASURED-CANCELLED <step> n=<k> <the first line>
and each step, once its timings end:
  UNMEASURED-VERDICT <step> over_15s=<true|false|unknown> timing=<the deciding timing> sweep_running=<true|false>
a statement line for each count statement of dispatch the timing ran (one whose text names
issue_backlink, or the count itself; step 0 the truncate and its trigger's insert, step 1 its one
statement, step 5 the generations read), the slowest first, and a cancelled line where a count line
of the server's log, or the step's own output, names a statement the role's timeout cancelled
(SQLSTATE 57014), which no snapshot holds. A timing is over 15 s where a statement's max_exec_time
passed 15,000 ms or a statement was cancelled. sweep_running is true where the definition's last
sweep was running when the timing ended, or started or ended after its start
(last_sweep_started_at, last_sweep_ended_at). Where a timing over 15 s ran beside the sweep,
unmeasured_steps prints UNMEASURED-RETIME, waits for the sweep to end (read each 10 s, for up to
UNMEASURED_SWEEP_SECONDS, 7200) and times its steps again; 1-mark and 2-take are timed again
together, since the take needs a new mark. Only the last timing decides the verdict; a sweep past
the bound leaves the first, and unmeasured-<step> FAIL. A step that could not run its statement, or
reach its end within UNMEASURED_STEP_SECONDS (600), records unmeasured-<step> FAIL (over_15s=unknown
where it has no lines), and the run exits 1. UNMEASURED-SETTLED, UNMEASURED-HELD, UNMEASURED-DEBT and
UNMEASURED-FOLLOWING give the settle (with whether the sweep runs), the hold, the debt of steps 2 to 4
and the subscriptions.
To make its Job:
  bash make-part.sh L-U "<object> <generation> <sha256>" BASE HEAD MEASURE inputs.txt <run id>

The fill window
---------------
c-limits and c-boot-read judge, at a head that carries the backlink count, a fill window before the
30 minutes. head-load resets the head onto a fresh clone of the template, which holds no stored
count, so the head's fill starts at its server's start. fill_window starts the driver at once, into
the phase's fill/ step, at the same workload, forms and rates as the window after it (-build head,
-duration FILL_SECONDS, default 7200 s), and reads the fill of the definition the process holds
each second (as the P1 wait reads it). When fill_ended_at is set it makes the driver's
-until-file: the driver sends no arrival after it, lets each request in flight finish and records
that moment as the window's end. The FILL-WINDOW line gives the definition, fill_started_at,
fill_ended_at, the passes the process runs (its "dispatch: backlink count fill passes" line; the
head runs its default, since run.sh sets no DISPATCH_BACKLINK_COUNT_PASSES) and the window's
seconds. Where a links read is staged, one FILL-COST line per issue of the read's three gives its
first-run cost per link in that fill: its first "dispatch: backlink count stored" line's
committed_at less claimed_at, over its links in the copy (copy-gate.json), beside production's
0.42 ms a link (fill-cost.txt). A fill not ended within FILL_SECONDS, or a driver that stops, records head-fill-driver
FAIL. loadgen issue-reads-report -fill judges the fill window by the same limits (R1's, the boot
read's 50 ms), and gives the definition, its passes and the time its fill ended (the log's "dispatch:
backlink count fill ended" line), which must lie inside the window; the report of the 30-minute
window after it, on the same server and log, holds that the fill ended before its start. c-limits
passes only where both reports hold every limit; c-boot-read-windows gives the boot read's p99 in
each window, each at most 50 ms. The fill window owes no windows (owe_production_windows): its load
starts at its server's start, before an owe step could run; the 30-minute window after it owes
production's windows before its clock, as every 30-minute window does. Each load window's driver
names its build (-build base or head; the control is a head), so each caller of the v1 issue read
sends the form of referenced_by_count it sends at that build (the workload's caller_forms).

The tools it calls
------------------
Every call marked "# needs:" in run.sh is in the measuring commit the Job checks out: loadgen
issue-reads-writes, issue-reads-readback, issue-reads-forms, issue-reads (with -build and
-until-file), issue-reads-report (with -fill, and its verdict line per cohort issue naming the key),
issue-reads-v1same compare, issue-reads-copy-gate, and seed-issue-shape's list of shapes,
ISSUE_SHAPE_MIGRATE_THROUGH, ISSUE_SHAPE_FILE_STORE, ISSUE_SHAPE_LINKS_READ and
ISSUE_SHAPE_FILLER_OUT (plan task 6 steps 2 to 4).

Coverage-only mode
------------------
Set COVERAGE_ONLY=1 and COVERAGE_KEYS to ten distinct, non-cohort issue keys from writes.json's
coverage targets. The workload must retain its 24 distinct cohort issues: the union must be
exactly 34 issues and the phase performs 102 coverage reads. The operator selects the extra
targets from the census; the harness does not invent a new ranking or alter the cohort.
Do not set SKIP_COVERAGE with this mode.

This mode still needs the real populated and settled census corpus. It stages the same shapes,
writes and workload (or HEAD's committed workload), checks out the same tool source, builds the
BASE Dispatch, installs the existing Postgres modules and file-store setup, migrates and seeds
the template through BASE's migration, performs issue-reads-writes, runs seed-finish, and promotes
that settled clone to dispatch_seed. It then resets BASE onto a clone of that template for
coverage. It does not reuse an unpopulated database or treat local fixtures as census evidence.
MEASURE remains the tool-source argument to checkout; no HEAD server is built or checked in this
mode. Skeletons and DEPLOYED_RELEASE are not required; compatibility schemas and compatibility-only
message/handoff writes are omitted. No head-boot/readback, hidden-query forms, compatibility
capture/comparison or timed load window runs. This is coverage evidence only, not a latency or
compatibility pass.

The mode sets the existing STOP_AFTER=coverage. phase_end archives and uploads coverage and its
verdict file before exiting; an archive/upload failure exits nonzero. The existing EXIT cleanup
stops the stack. Earlier phases use the same archive mechanism. The Python scanner is inline in
run.sh, already one of make-job.py's bundled runtime files.

To generate the private Job JSON locally (submission and live-run changes belong to the operator):
  python3 make-job.py coverage-only run.sh <BASE> <HEAD> <MEASURE> --env RUN_ID=<new run> \
    --env COVERAGE_ONLY=1 --env "COVERAGE_KEYS=<ten space-separated keys>" \
    --env "INPUTS=<the existing staged-input lines>" > <new run>.json

The bounded local proof is callable with:
  bash /legion/scratch/tmp/infra-7290-covscan-proof.eFVfMq/prove.sh
It prints PROOF_OUTPUT, retaining a proof.log, checks.json, each case's stdout/stderr/exit and
requests, actual phase archives, scanner range/plan/statement outputs and bundled-job.json there.
It uses actual coverage code, setup phase bodies, reset/archive/cleanup helpers and loopback HTTP.
Build/install/seed/database/file-store/upload and one-second waits are recorded simulations;
non-setup/non-coverage phase bodies are replaced with recorded boundaries for phase-order checks.
Fault injection tests captured-end appends, short/failed reads and truncation. No database,
build, install, live Job or external write is part of this proof. Fixture durations are not
database measurements and establish no cause of the production coverage slowdown.

A run with STOP_AFTER set (a rehearsal, coverage-only, or c-v1-same's comparison alone with
STOP_AFTER=v1same-head) builds no control: it never reaches control-load, and a head older than
the access log control-delay.patch is written against (#6916's merge 2fce6370) could not take it.

Head-load-only mode
-------------------
HEAD_LOAD_ONLY=1 runs builds (the quiet diff, base and head; no control build), template, writes,
forms-head and head-load, and stops: a small read's rehearsal of the fill window, the quiet diff and
loadgen's build at a measuring commit, not a check's run. It needs neither skeletons.json nor
DEPLOYED_RELEASE. Its inputs are a small read's shapes.json, a writes.json of no writes
({"documents":[],"coverage":[],"steps":[]}), its links-read.jsonl and a workload.json over the copy's
issues (the committed workload's issue variants at a tenth of their rates, say); LOAD_DURATION
shortens the window after the fill, FILL_SECONDS bounds the fill window. A workload with no
v1-project-artifacts variant skips head-load's project-artifacts-alone probe in this mode alone.
The fill of a small read can end within the driver's first second: on small read B (three issues
of 30,000 links ahead of the three) the head's fill took about 1.2 s, so a fill window may hold a
few reads or none, and its fill verdict then fails ("ended … before the window's start").

How to run it
-------------
Kubeconfigs: legion/references/reads.md, "The MultiKueue manager, for build Jobs"
($TMPDIR/multikueue-kubeconfig, $TMPDIR/central-kubeconfig). Choose RUN, a new name per run.

1. The inputs, in the issue pod (never the census or map.json in the bucket):
     loadgen issue-reads-shapes -census census.jsonl -map-out map.json -shapes-out shapes.json
     # writes.json and skeletons.json from the capture (contract, "writes.json"; issue-reads-skeleton capture)
     bash stage.sh "$RUN" shapes.json writes.json skeletons.json [workload.json] [links-read.jsonl] > "$TMPDIR/$RUN.inputs"
2. The Job. BASE, HEAD and MEASURE are full commits on GitHub, MEASURE pushed to
   legion/INFRA-7290.harness; DEPLOYED_RELEASE the full commit production ran
   at the capture (agent-infra dispatch/Pulumi.prod.yaml's release then). Size --storage from the
   template phase's SEEDED and TEMPLATE lines of a first run, or from seed-issue-shape's measured
   database size per 10,000 versions times the census's 610,853: twice the template (stack.sh reset
   clones it) plus 30 GiB for the Go caches, the stack and the captures; the default 200 holds even
   Markdown filler that did not compress.
     python3 make-job.py base-head run.sh <BASE> <HEAD> <MEASURE> --env RUN_ID="$RUN" \
       --env DEPLOYED_RELEASE=<release commit> --env FORMS_PARALLEL=4 \
       --env "INPUTS=$(cat "$TMPDIR/$RUN.inputs")" \
       --deadline 86400 --cpu 16 --memory 64 --storage 200 > "$TMPDIR/$RUN.json"
3. The server dry run on the manager, which must print kueue.x-k8s.io/multikueue (the PodSecurity
   "restricted" and "Cannot get compute class" lines are warnings the manager prints for every build
   Job), then the create, then the check that the CPU stayed Guaranteed (running-heavy-jobs
   references/timing.md):
     KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds create --dry-run=server -f "$TMPDIR/$RUN.json" -o jsonpath='{.spec.managedBy}'
     job=$(KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds create -f "$TMPDIR/$RUN.json" -o name) && echo "$job"
     KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds get "$job" -o jsonpath='{range .spec.template.spec.containers[*]}{.name} {.resources.requests.cpu} {.resources.limits.cpu}{"\n"}{end}'
4. Follow it with the skill's job_where (references/job-where.md; save its block once):
     gh api repos/theorem-labs/verification-skills/contents/plugins/engineering/skills/running-heavy-jobs/references/job-where.md \
       -H 'Accept: application/vnd.github.raw' | awk '/^```bash$/{f=1; next} /^```$/{f=0} f' > "$TMPDIR/job_where.sh"
     . "$TMPDIR/job_where.sh" && KUBECONFIG=$TMPDIR/multikueue-kubeconfig:$TMPDIR/central-kubeconfig job_where "${job#job.batch/}" builds
   A suspended Job is queued, not stuck. Once job_where names the worker, watch the pods and follow
   the log with the kubectl it prints (heavy-work.md, "Run a Job in builds", steps 4 and 5).
5. After the end (Complete or Failed on the manager): the whole log, then the outputs, then delete:
     bash await-job.sh "${job#job.batch/}" "$TMPDIR/$RUN.log"     # or cloudlog.sh once it has ended
     grep -E '^IR-(VERDICT|PHASE|FAILED|FILL-WINDOW|QUIET-DIFF-DIFFERS)' "$TMPDIR/$RUN.log"
     grep -E '^IR-(PRODUCTION-OWED-WINDOWS|WINDOW-|COVERAGE-WINDOW-DEBT)' "$TMPDIR/$RUN.log"   # the owed windows' readings
     # the phase tarballs: gs://theorem-build-io/out/infra/infra-7290/$RUN/<pod>/
     KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds delete "$job"
