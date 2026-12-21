#!/usr/bin/env bash
# continuation-run.sh: the heavy checks of dispatch://INFRA-7641 (the continued /api/v2 issue lists)
# in a Kubernetes Job (continuation-job.yaml), which clones the public repository at
# CONTINUATION_COMMIT and runs this script from that tree in one mode; and the render of that Job,
# which its submitter runs. It is INFRA-7548's issue-list-run.sh made for this run.
#
# Modes (the first argument):
#   cost              c-continuation-cost on the seed, its scratch (the stack's root) on an
#                     emptyDir of the node's local SSD and PostgreSQL's data directory and WAL on
#                     the network-attached data volume /pgdata (render, pg_disk).
#                     stack.sh setup with LOADTEST_DISPATCH_COMMIT at the head,
#                     LOADTEST_PG_BINDIR at the image's PostgreSQL 18, and
#                     LOADTEST_PG_LOCALE=en_US.UTF-8 (libc), start; the data directory's device,
#                     its storage class, the node's block devices, the machine's CPU and
#                     pg_test_fsync on that device to disk.txt and pg_test_fsync.txt, a device
#                     other than the data volume's ending the run with 4 (disk_reading); and
#                     seed --corpus issue-list-scale with LOADTEST_ISSUE_LIST_ISSUES at
#                     CONTINUATION_ISSUES (178,440: issuelistseed.ProductionAt, production's 25
#                     projects scaled, with no other seed beside it). Then issues_rank_list_order is
#                     built again on the seeded template by its migration's own statement, its size
#                     and the build's time and WAL bytes to rank-index-build.tsv (rank_index_build).
#                     With CONTINUATION_SQL_BEFORE, its SQL file then runs on the seeded template (the
#                     SQL hooks, below). Then
#                     TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServer of cmd/dispatch
#                     at the head, against the Job's own PostgreSQL 18 (an initdb of its own, started
#                     with the settings of CI's Postgres services), with ISSUE_CONTINUATION_CAPTURE_DIR,
#                     so the fixtures it captures reach the bucket too: the place the tester runs
#                     section 10's test where the issue pod cannot compile it. Then stack.sh reset,
#                     which starts Dispatch on a clone of the seeded template, and loadgen
#                     continuation-cost as person-0's personal agent token from seed-tokens: its
#                     preflight (the first page's total of GET /api/v2/issues?limit=250 exactly
#                     CONTINUATION_ISSUES and of
#                     GET /api/v2/projects/P01/issues?limit=250 exactly P01's count by SQL, before any
#                     timing), its wait until the database Dispatch serves is quiet (no other backend
#                     active in pg_stat_activity at 30 reads in a row 1 s apart before the first
#                     timed request, 5 before each later timed phase and each dirty group; all its
#                     waits together within -quiet-wait, 45 minutes by default, past which it ends
#                     with no verdict and the mode with 4). Then, for the largest list and then
#                     P01's, its timed phases at the head's migrations with autovacuum on, each
#                     list's first phase after a reading of relpages and relallvisible of
#                     public.issues, the largest list's first pages in sort=rank
#                     (first-issues-rank), and one more first-page group of the list
#                     (first-issues-dirty10, first-project-dirty10) once a tenth of issues' heap
#                     pages are dirtied with autovacuum off on issues alone (put back after each
#                     group, also when it failed; a share of pages not all-visible outside 9% to
#                     12% ends the run with 4); after the last group, the wait of at most 10
#                     minutes for one autovacuum of issues (its start, its wait and the pages after
#                     it in summary.json; its elapsed time in the PostgreSQL log,
#                     log_autovacuum_min_duration being 0 on issues meanwhile); its filtered groups
#                     and the dirty groups of the time windows that keep at least half of the
#                     largest list (README.md, "The continuation cost run in a Job"). Only then its
#                     measurements of the server's own executions, each window of which vacuums the
#                     two continuation tables first, so no manual VACUUM of any table comes before a
#                     timed phase or a dirty group; and its judge over Dispatch's access log. All of
#                     it goes into cost/ (summary.json, report.md, table-counters.tsv,
#                     pg-stat-wal.tsv, sizes.tsv), which reaches the bucket within a minute of
#                     each write; pg_stat_io's WAL rows, read every 15 s while continuation-cost
#                     runs, go to wal-io.tsv (wal_watch_start). Then the run's updates of issues on
#                     dispatch and how many of them were heap-only, to issues-updates.tsv
#                     (issues_updates). With CONTINUATION_SQL_AFTER, its SQL file then runs on
#                     dispatch (the SQL hooks, below). Then, where the judge gave a verdict, loadgen
#                     continuation-writes on dispatch: each kind's 1,000 writes without the triggers
#                     of issue_list_times, with them and without them again, into writes/
#                     (measure_writes), whose figures no term judges. The
#                     stack's PostgreSQL log, whose checkpoints the judge names on each group they
#                     fell in, then goes to pg-log.tar.gz, before the verdict.
#   negative-control  the same as cost, its SQL hooks among it, without the built-server test and the
#                     write phases, after
#                     `git apply` of job/continuation-negative-control.patch onto the cloned head
#                     before anything is built: a later page reads its key rows from chunk 0 (a
#                     prefix read). The patch is checked first (git apply --check), and a patch that
#                     does not apply cleanly ends the mode with 4 before any build, so no run
#                     measures the unpatched code as the control. envoy-dispatch is built from the
#                     patched checkout (no LOADTEST_DISPATCH_COMMIT, whose build would be a git
#                     archive of the unpatched commit), and loadgen from the same checkout, so both
#                     carry it; the build record must name the head with a dirty tree. The run
#                     writes the head it cloned and the patch's diff as applied (git diff of the
#                     clone) to the bucket. Its expected end is `fail` (3): the judge's growth
#                     verdict of the largest list fails (summary.json's judge.growth), naming its
#                     last page reading 714 key rows where the second page reads 2, while its
#                     latency groups are judged as any run's. Any other verdict, a pass or a
#                     failure of other groups alone, ends the mode with 4: the control then did not
#                     show the growth it is there to show.
#   tests             the internal/dispatch/api test binary and the cmd/dispatch test binary built at
#                     the head, each run against the Job's own PostgreSQL 18 with the tests that
#                     CONTINUATION_API_TESTS and CONTINUATION_CMD_TESTS name (space-separated names,
#                     one -test.run expression a package), as issue-list-run.sh's check-stream runs
#                     a test binary: so tests too heavy for the issue pod run here.
#                     Each named test must report PASS.
#   copy              c-continuation-cost on INFRA-7159's copy of production's data, in namespace
#                     dispatch-scratch of cluster dispatch: stack.sh setup with
#                     LOADTEST_DISPATCH_COMMIT at the head (the same builds as cost; its own Postgres
#                     stays unused), then envoy-dispatch started on CONTINUATION_DATABASE_URL, the
#                     copy's database as its postgres user, which the copy's instructions name and
#                     the manifest takes from the copy's Secret, whose boot runs the head's
#                     migrations on it; no seed. The caller the copy's instructions name
#                     (CONTINUATION_COPY_CALLER, one that reads every project) gets a personal agent
#                     token through POST /api/v1/me/agent-tokens, sent as that person in the identity
#                     header, as seed-tokens mints the seed's. Then the same loadgen continuation-cost
#                     on the same database: its preflight holds each list's first-page total to the
#                     copy's own SQL count under the caller's access, the project's list is the
#                     copy's largest project, and it measures the copy's own largest list and last
#                     page, whose place and chunk summary.json names. Only the data's source and the
#                     preflight's expectations differ from cost.
#   render MODE       the submitter's, in its own pod: prints the Job of MODE (below). Touches no
#                     cluster.
#   help              prints this header.
#
# cost and negative-control read pg_database's datcollate, datctype and datlocprovider of
# template1 before the seed, of dispatch_seed before the rank index build and of dispatch before
# timing (check_stack_collation): each must be libc en_US.UTF-8, production's collation, or the run
# ends with 4.
#
# The SQL hooks, of cost and negative-control alone (render refuses either for tests and copy):
# CONTINUATION_SQL_BEFORE and CONTINUATION_SQL_AFTER each name one SQL file in the bucket by its
# gs://<bucket>/<object> URI. The run copies each with the pod's own Google identity (gcloud
# storage cp, as its uploads) before anything is built, so a URI that names no object it can read
# ends the run with 4 before the seed rather than after it, and writes each file's URI and sha256
# to sql-hooks.txt in the bucket. Each runs as `psql -X -v ON_ERROR_STOP=1 -f FILE` on the stack's
# Postgres as its postgres user, so each statement is a transaction of its own unless the file
# opens one (create index concurrently works); its output goes to sql-before.log or sql-after.log
# in the bucket, and a statement that fails ends the run with 4, naming the file and the log.
#   before  on the template dispatch_seed, once the seed is done and checked, before the
#           built-server test and stack.sh reset, whose clone of it is the database every timed
#           phase reads: what the file makes (a candidate index, say) is there in every timed phase.
#   after   on dispatch, the database the timed phases ran on, once continuation-cost has returned
#           and every output of the cost run is in the bucket, before the verdict: a quiet database
#           that holds the run's continuations, for EXPLAIN (ANALYZE, BUFFERS) of its statements. A
#           failure here ends the run with 4 in place of the verdict.
# A run with either hook is a measurement of a candidate, not c-continuation-cost's run at the
# head. A run with neither writes no sql-* file and says nothing of them.
#
# Every mode prints its last line as `continuation-run: <mode> pass` and exits 0, or as
# `continuation-run: <mode> fail: <why>` and exits 3 when the check ran and failed (a judge's
# verdict that failed, which the negative control's growth verdict must; a test that failed) or 4
# when the harness could not run it, which it reads from the text its tools print as well as from
# their status (a build or a seed that did not say it was done, a patch that does not apply, a
# preflight that refused the data, a database that did not go quiet within continuation-cost's
# -quiet-wait, a dirty group whose share of pages not all-visible lay outside 9% to 12% or whose
# statement on issues failed, a window measured three times in vain, a named test that reported
# SKIP or no verdict, a SQL hook's file the run could not copy or whose statement failed, a
# negative control whose judge did not fail the largest list's growth verdict). The
# manifest's podFailurePolicy ends the Job on 3 and 4; a reclaimed pod (any other status, a
# signal's among them) runs again from the start. It writes each result to
# CONTINUATION_BUCKET/CONTINUATION_RUN/ as it is made, with the pod's own Google identity (gcloud
# storage cp, and gcloud storage rsync of cost/ each minute while continuation-cost runs), and every
# log it wrote as logs.tgz at its end, a signal's end among them: the script is the container's PID
# 1 (exec bash), which ignores a signal it has no handler for, so it traps TERM and INT and exits
# 143, which runs that end on a Spot reclaim.
#
# The Job's environment (the manifest sets each):
#   CONTINUATION_COMMIT      the 40-hex pushed head whose tree runs: this script, the harness, the server
#   CONTINUATION_RUN         the run's name, the bucket prefix's last part: letters, digits, '.', '_', '-'
#   CONTINUATION_BUCKET      the build bucket's output prefix for this issue, gs://<build bucket>/out/infra-7641
#   CONTINUATION_ISSUES      cost and negative-control: the seed's issues, 178440
#   CONTINUATION_SQL_BEFORE, CONTINUATION_SQL_AFTER  cost and negative-control, optional: the SQL
#                            hooks' files (above), each a gs://<bucket>/<object> URI; else empty
#   CONTINUATION_API_TESTS, CONTINUATION_CMD_TESTS  tests: the tests of each package, by name
#   CONTINUATION_COPY_CALLER copy: the caller's login; CONTINUATION_DATABASE_URL, from the copy's
#                            Secret, its database's URL, which this script never prints
#   CONTINUATION_CPUS        the container's CPU limit: Dispatch's GOMAXPROCS (LOADTEST_GOMAXPROCS)
#   CONTINUATION_CPU_REQUESTED, CONTINUATION_MEMORY_BYTES  the CPU request and the memory limit, recorded
#   CONTINUATION_WORK        default /scratch: the build scratch claim, or for cost and
#                            negative-control an emptyDir of the node's local SSD (render)
#   CONTINUATION_PG_DISK, CONTINUATION_PG_CLASS  cost and negative-control: the data volume's mount
#                            point and its storage class, where PostgreSQL's data directory goes
#                            (render, pg_disk)
#   CONTINUATION_TEST_TIMEOUT  each test run's timeout, default 2h
#   CONTINUATION_NODE        the node the pod runs on (the downward API's spec.nodeName), which
#                            run.txt and cost/summary.json name
#
# The submitter renders the Job with yq (render reads the environment below and the mode's row of
# render_mode, fills each ${NAME} string of continuation-job.yaml with yq's envsubst, and prints the
# Job), dry-runs it and creates it, one Job a run: in builds on the MultiKueue manager, and the
# copy's in dispatch-scratch of cluster dispatch, where INFRA's controller submits it. The session
# is ${OMP_SESSION_ID:-${DISPATCH_SESSION_ID:-$PI_SESSION_ID}}, 36 characters, and
# OMP_SESSION_TITLE its title (default "INFRA-7641 continuation <mode> <run>"); the image and the
# bucket are the deployment's, named at render and never in this public repository:
#
#   cd packages/envoy/loadtest/job
#   export CONTINUATION_IMAGE=<the worker image the issue pod runs, by digest>
#   export CONTINUATION_BUCKET=gs://<build bucket>/out/infra-7641
#   export CONTINUATION_COMMIT=<the pushed head, 40 hex>
#   CONTINUATION_RUN=cost-1 bash continuation-run.sh render cost >"$TMPDIR/infra-7641-cost-1.yaml"
#   CONTINUATION_RUN=negative-control-1 bash continuation-run.sh render negative-control >"$TMPDIR/infra-7641-negative-control-1.yaml"
#   CONTINUATION_RUN=explain-1 CONTINUATION_SQL_BEFORE=gs://<build bucket>/in/infra-7641/<index>.sql \
#     CONTINUATION_SQL_AFTER=gs://<build bucket>/in/infra-7641/<explain>.sql \
#     bash continuation-run.sh render cost >"$TMPDIR/infra-7641-explain-1.yaml"
#   CONTINUATION_RUN=tests-1 CONTINUATION_API_TESTS='<TestA TestB>' CONTINUATION_CMD_TESTS='<TestC>' \
#     bash continuation-run.sh render tests >"$TMPDIR/infra-7641-tests-1.yaml"
#   KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds create --dry-run=server -f "$TMPDIR/infra-7641-<run>.yaml" -o jsonpath='{.spec.managedBy}'
#   KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds create -f "$TMPDIR/infra-7641-<run>.yaml"
#
# and the copy's, from the names the copy's instructions on dispatch://INFRA-7159 give:
#
#   CONTINUATION_RUN=copy-1 CONTINUATION_COPY_SECRET=<its Secret> CONTINUATION_COPY_SECRET_KEY=<its key> \
#     CONTINUATION_COPY_CALLER=<its caller's login> bash continuation-run.sh render copy >"$TMPDIR/infra-7641-copy-1.yaml"
#   kubectl -n dispatch-scratch create --dry-run=server -f "$TMPDIR/infra-7641-copy-1.yaml"   # INFRA's controller, on cluster dispatch
#   kubectl -n dispatch-scratch create -f "$TMPDIR/infra-7641-copy-1.yaml"
#
# Create a builds Job only after the dry run prints kueue.x-k8s.io/multikueue, and follow the Job as
# the deployment's heavy-work page says: the worker deletes the pod and its log seconds after the
# Job ends, so the bucket and Cloud Logging keep what it said.
set -Eeuo pipefail

job_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=run-common.sh
. "$job_dir/run-common.sh" continuation-run CONTINUATION
hex40='^[0-9a-f]{40}$'
# A gs:// URI of one object: the bucket, then the object's path of one part or more; no spaces.
gs_object='^gs://[a-z0-9][a-z0-9._-]*[a-z0-9](/[A-Za-z0-9._-]+)+$'
pg_bin=/usr/lib/postgresql/18/bin
# How long each start of Dispatch waits for its /healthz (setup_stack): the boot of the reset's
# copy of the 178,440-issue seed states the rows SQL wrote before it listens, [placeholder] 30 min
# at most, past stack.sh's default of 120 s.
continuation_healthz=1800
built_test=TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServer
test_name='^Test[A-Za-z0-9_]+$'
api_rel=packages/envoy/internal/dispatch/api
cmd_rel=packages/envoy/cmd/dispatch

usage() { awk 'NR == 1 { next } /^#/ { sub(/^# ?/, ""); print; next } { exit }' "${BASH_SOURCE[0]}"; }

# ---- render: the submitter's side ---------------------------------------------------------------

# render_mode MODE: the mode's compute class, disk, deadline and size, which render fills the
# manifest with. A number no run of its kind has measured is [placeholder], with the figures it was
# estimated from; a measured number is [measured], with the run it was read from
# (references/sizing.md).
render_mode() {
  case $1 in
    cost | negative-control)
      # class: build-nosandbox, the on-demand class without gVisor whose machines with local SSD
      # come first: the run cannot resume, and one rerun from scratch would cost its whole run
      # (references/sizing.md, "Which class").
      # disk: network, PostgreSQL's data directory on network-attached SSD, the disk class
      # production's database writes to. A first page extends issue_continuation_keys and flushes
      # the WAL inside its key statement, so the disk's sync time is the first page's own cost, and
      # a node-local SSD (pg_test_fsync's one 8 kB fdatasync 25 us) would hide it. The builds
      # namespace admits an ephemeral claim of the build-scratch classes alone, so no pd-ssd
      # claim: build-scratch's disk is Hyperdisk Balanced on a machine that attaches it, which
      # every C4D machine does. The rest of the scratch stays on the node's local SSD and the
      # 550Gi request keeps the pod on C4D's local-SSD shapes, the family of the local-SSD runs
      # (levers-9/run9r). disk_reading refuses a data directory on any other device.
      # deadline: 5 h for negative-control and 8 h for cost, under the class's 43,200 s, for the
      # builds (envoy-dispatch, the listener,
      # loadgen, nats-server; [placeholder] about 10 min, estimated from INFRA-7548's load runs);
      # the seed of 178,440 issues by SQL with seed-finish's vacuum analyze, [measured] 4,372 s in run
      # negative-control-1 and 6,288 s in negative-control-4, whose events also keep
      # issue_last_event; for cost the base server's build and the built-server test; the reset's
      # copy of the template and the boot of Dispatch on it, at most continuation_healthz (30 min);
      # continuation-cost's waits for a quiet database, at most -quiet-wait (45 min) in all; the
      # timed phases: 400 first pages and the largest list's 200 in the one board order, each
      # writing up to 714 key rows, [measured] at up to about 1.8 s in negative-control-1, 400 later
      # pages and two walks of up to 714 pages per list; the two
      # dirty first-page groups (an update of a tenth of issues' pages, an analyze, a wait and 200
      # first pages each) and the wait of at most 10 minutes for one autovacuum of issues; the
      # filtered groups and the window dirty groups, about 100 groups of a quiet wait and 50 first
      # pages each; four windows of up to three tries, each up to a minute's wait for a pass and 22 s
      # or more of settled readings; and for cost the write phases, five kinds of three phases of
      # 1,000 writes, each after a checkpoint and a quiet minute, [measured] about 95 minutes on the
      # local-SSD class (runs levers-9/run9w and run10c, setup and seed taken off).
      # cpu: a timed run, whose CPU request equals its limit (references/timing.md): Postgres,
      # NATS, the listener, Dispatch and loadgen share the pod, and loadgen sends one request at a
      # time.
      # memory: [placeholder] 32 GiB: Postgres's 1 GB of shared buffers, the seed's one
      # transaction of 178,440 issues and their events, the page cache of the corpus and of the
      # continuation tables, and the Go builds.
      class=build-nosandbox disk=network deadline=18000 cpu_request=16 cpu_limit=16 memory=32Gi
      [ "$1" != cost ] || deadline=28800
      ;;
    copy)
      # class, cpu and memory: as cost, a timed run on the same builds; the database is the copy's.
      # deadline: [placeholder] as cost without the seed, with the head's migrations on the copy and
      # its largest list of up to about 178,000 issues read by the same phases: 4 h.
      class=default disk=claim deadline=14400 cpu_request=16 cpu_limit=16 memory=32Gi
      ;;
    tests)
      # class: Spot: the run is cheap to rerun and ends well inside the time the Spot class's use
      # rule gives a pod that cannot resume.
      # deadline: [placeholder] about 1 h estimated: the internal/dispatch/api and cmd/dispatch test
      # binaries, a few minutes each, the base server's build, and the named tests, each seeding its
      # own database; 4 h is the most the Spot class's use rule gives a pod that cannot resume.
      # cpu: [placeholder] 4 requested and 8 at most, as INFRA-7548's check-stream: the compiles,
      # then the tests and the Job's Postgres.
      # memory: [placeholder] check-stream's 16 GiB: the internal/dispatch/api test binary's compile
      # (killed near the issue pod's 8 GiB limit without -N -l; about 2.5 GiB with them),
      # the tests' servers and Postgres with gVisor's page cache.
      class=spot disk=claim deadline=14400 cpu_request=4 cpu_limit=8 memory=16Gi
      ;;
    *) return 1 ;;
  esac
}

# render MODE: prints the Job of MODE: continuation-job.yaml with each string that holds a ${NAME}
# filled by yq's envsubst from the environment (an unset name is refused) and the mode's row of
# render_mode, and its two deadlines made integers. For a timed mode (cost, negative-control, copy)
# the same expression gives the pod template the label theorem.dev/cpu-qos "guaranteed", so the
# manager's CPU-burst policy keeps the request its row sets equal to its limit, and deletes its
# runtimeClassName, so Postgres and Dispatch are timed without gVisor's syscall cost
# (references/timing.md); tests keeps gVisor. For a mode whose row sets disk=network (cost and
# negative-control) it puts the volume scratch on a 200Gi disk-backed emptyDir in place of the
# build-scratch claim and asks 550Gi of ephemeral storage, as INFRA-7548's issue-list-run.sh does
# for its timed modes: build-nosandbox takes a machine without local SSD when its local-SSD shapes
# cannot be had, and such a machine's boot disk holds at most 500 GiB, while a 32-vCPU local-SSD
# shape holds about 737 GB, on which the kubelet keeps emptyDirs. GKE refuses a node selector on
# the local-SSD label, the machine type or the family beside a ComputeClass, so the request is what
# picks the machine. It adds the volume pgdata, a 200Gi build-scratch claim mounted at /pgdata,
# and the container's CONTINUATION_PG_DISK and CONTINUATION_PG_CLASS naming it, where
# PostgreSQL's data directory goes (pg_disk). For copy it sets the namespace
# dispatch-scratch and adds the container's CONTINUATION_DATABASE_URL from the copy's Secret by
# name and key. The container's own script names its variables without braces, so the render
# leaves it alone; a ${NAME} left in the printed Job is refused. The SQL hooks
# (CONTINUATION_SQL_BEFORE, CONTINUATION_SQL_AFTER) reach the container's env as given, empty where
# unset; render refuses a hook that is not a gs:// URI of one object, and either hook for tests and
# copy.
render() {
  local mode=${1:-} class disk deadline cpu_request cpu_limit memory session title rendered issues="" api="" cmd="" caller="" sql_before="" sql_after="" hook
  render_mode "$mode" || {
    printf 'continuation-run: render: the mode %q is none of cost, negative-control, tests and copy\n' "$mode" >&2
    return 2
  }
  session=${OMP_SESSION_ID:-${DISPATCH_SESSION_ID:-${PI_SESSION_ID:-}}}
  title=${OMP_SESSION_TITLE:-INFRA-7641 continuation $mode ${CONTINUATION_RUN:-}}
  local -a refused=()
  [[ $session =~ ^[0-9a-f-]{36}$ ]] || refused+=("the session '$session' (OMP_SESSION_ID, DISPATCH_SESSION_ID or PI_SESSION_ID) is not a 36-character id")
  [[ ${CONTINUATION_IMAGE:-} =~ ^[a-z0-9.-]+(/[A-Za-z0-9._-]+)+@sha256:[0-9a-f]{64}$ ]] || refused+=("CONTINUATION_IMAGE='${CONTINUATION_IMAGE:-}' is not an image by digest")
  [[ ${CONTINUATION_BUCKET:-} =~ ^gs://[a-z0-9][a-z0-9._-]*[a-z0-9](/[A-Za-z0-9._-]+)*$ ]] || refused+=("CONTINUATION_BUCKET='${CONTINUATION_BUCKET:-}' is not a gs://<bucket>/<prefix>")
  [[ ${CONTINUATION_COMMIT:-} =~ $hex40 ]] || refused+=("CONTINUATION_COMMIT='${CONTINUATION_COMMIT:-}' is not a 40-hex commit")
  [[ ${CONTINUATION_RUN:-} =~ ^[A-Za-z0-9._-]+$ ]] || refused+=("CONTINUATION_RUN='${CONTINUATION_RUN:-}' may hold only letters, digits, '.', '_' and '-'")
  case $mode in
    cost | negative-control)
      issues=${CONTINUATION_ISSUES:-178440}
      [[ $issues =~ ^[1-9][0-9]*$ ]] || refused+=("CONTINUATION_ISSUES='$issues' is not a positive count of issues")
      sql_before=${CONTINUATION_SQL_BEFORE:-} sql_after=${CONTINUATION_SQL_AFTER:-}
      ;;
    tests)
      api=${CONTINUATION_API_TESTS:-} cmd=${CONTINUATION_CMD_TESTS:-}
      local t
      for t in $api $cmd; do
        [[ $t =~ $test_name ]] || refused+=("'$t' (CONTINUATION_API_TESTS, CONTINUATION_CMD_TESTS) is no test's name")
      done
      [ -n "$api$cmd" ] || refused+=("tests needs CONTINUATION_API_TESTS or CONTINUATION_CMD_TESTS, a test's name or more")
      ;;
    copy)
      caller=${CONTINUATION_COPY_CALLER:-}
      [[ $caller =~ ^[A-Za-z0-9._@+-]+$ ]] || refused+=("CONTINUATION_COPY_CALLER='$caller' is not the login of the copy's caller")
      [[ ${CONTINUATION_COPY_SECRET:-} =~ ^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$ ]] || refused+=("CONTINUATION_COPY_SECRET='${CONTINUATION_COPY_SECRET:-}' is not the name of the copy's Secret")
      [[ ${CONTINUATION_COPY_SECRET_KEY:-} =~ ^[A-Za-z0-9._-]+$ ]] || refused+=("CONTINUATION_COPY_SECRET_KEY='${CONTINUATION_COPY_SECRET_KEY:-}' is not a key of a Secret")
      ;;
  esac
  for hook in CONTINUATION_SQL_BEFORE CONTINUATION_SQL_AFTER; do
    [ -n "${!hook:-}" ] || continue
    case $mode in
      cost | negative-control) [[ ${!hook} =~ $gs_object ]] || refused+=("$hook='${!hook}' is not the gs://<bucket>/<object> URI of one SQL file") ;;
      *) refused+=("$hook applies to cost and negative-control alone, not to $mode") ;;
    esac
  done
  if ((${#refused[@]} > 0)); then
    printf 'continuation-run: render: %s\n' "${refused[@]}" >&2
    return 2
  fi
  command -v yq >/dev/null || {
    printf 'continuation-run: render: no yq on PATH (mikefarah/yq v4, whose envsubst fills the manifest)\n' >&2
    return 2
  }
  # shellcheck disable=SC2016 # the ${NAME} words are yq's, which its envsubst fills
  rendered=$(
    OMP_SESSION_ID=$session OMP_SESSION_TITLE=$title CONTINUATION_MODE=$mode CONTINUATION_CLASS=$class CONTINUATION_DISK=$disk \
      CONTINUATION_DEADLINE=$deadline CONTINUATION_CPU_REQUEST=$cpu_request CONTINUATION_CPU_LIMIT=$cpu_limit \
      CONTINUATION_MEMORY=$memory CONTINUATION_ISSUES=$issues CONTINUATION_API_TESTS=$api CONTINUATION_CMD_TESTS=$cmd \
      CONTINUATION_SQL_BEFORE=$sql_before CONTINUATION_SQL_AFTER=$sql_after \
      CONTINUATION_COPY_CALLER=$caller CONTINUATION_COPY_SECRET=${CONTINUATION_COPY_SECRET:-} \
      CONTINUATION_COPY_SECRET_KEY=${CONTINUATION_COPY_SECRET_KEY:-} \
      yq '(.. | select(tag == "!!str" and test("\$\{[A-Z_]+\}"))) |= envsubst(nu) |
        (.spec.activeDeadlineSeconds, .spec.template.spec.activeDeadlineSeconds) tag = "!!int" |
        with(select(strenv(CONTINUATION_MODE) != "tests");
          .spec.template.metadata.labels["theorem.dev/cpu-qos"] = "guaranteed" |
          del(.spec.template.spec.runtimeClassName)) |
        with(select(strenv(CONTINUATION_DISK) == "network");
          (.spec.template.spec.volumes[] | select(.name == "scratch")) = {"name": "scratch", "emptyDir": {"sizeLimit": "200Gi"}} |
          (.spec.template.spec.containers[0].resources.requests["ephemeral-storage"],
           .spec.template.spec.containers[0].resources.limits["ephemeral-storage"]) = "550Gi" |
          .spec.template.spec.volumes += [{"name": "pgdata", "ephemeral": {"volumeClaimTemplate": {"spec": {
            "accessModes": ["ReadWriteOnce"], "storageClassName": "build-scratch", "resources": {"requests": {"storage": "200Gi"}}}}}}] |
          .spec.template.spec.containers[0].volumeMounts += [{"name": "pgdata", "mountPath": "/pgdata"}] |
          .spec.template.spec.containers[0].env += [{"name": "CONTINUATION_PG_DISK", "value": "/pgdata"},
            {"name": "CONTINUATION_PG_CLASS", "value": "build-scratch"}]) |
        with(select(strenv(CONTINUATION_MODE) == "copy");
          .metadata.namespace = "dispatch-scratch" |
          .spec.template.spec.containers[0].env += [{"name": "CONTINUATION_DATABASE_URL",
            "valueFrom": {"secretKeyRef": {"name": strenv(CONTINUATION_COPY_SECRET), "key": strenv(CONTINUATION_COPY_SECRET_KEY)}}}])' \
      "$job_dir/continuation-job.yaml"
  ) || return 2
  # shellcheck disable=SC2016 # yq's regular expression
  if ! yq -e '[.. | select(tag == "!!str" and test("\$\{[A-Z_]+\}"))] | length == 0' >/dev/null <<<"$rendered"; then
    printf 'continuation-run: render: the rendered Job still holds a ${NAME}\n' >&2
    return 2
  fi
  printf '%s\n' "$rendered"
}

# ---- the Job's side: its end, its logs, its bucket ---------------------------------------------

# stop_own_dispatch: stops the copy mode's own Dispatch, where it started one.
stop_own_dispatch() {
  [ -n "${own_dispatch:-}" ] || return 0
  kill "$own_dispatch" 2>/dev/null || true
  wait "$own_dispatch" 2>/dev/null || true
  own_dispatch=""
}

# stop_syncer: stops the minute-by-minute copy of cost/ to the bucket, where it runs.
stop_syncer() {
  [ -n "${syncer:-}" ] || return 0
  kill "$syncer" 2>/dev/null || true
  wait "$syncer" 2>/dev/null || true
  syncer=""
}

# wal_watch_start PORT, wal_watch_stop: through continuation-cost, pg_stat_io's WAL rows every 15 s
# into wal-io.tsv (stack.sh turns track_wal_io_timing on), so the WAL's writes and fsyncs, each
# with its time, sit beside the run's latencies.
wal_sampler=""
wal_watch_start() {
  local sql="select to_char(now() at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.MS\"Z\"'), backend_type, context,
  coalesce(writes, 0), coalesce(write_time, 0), coalesce(fsyncs, 0), coalesce(fsync_time, 0)
  from pg_stat_io where object = 'wal'"
  printf 'at\tbackend_type\tcontext\twrites\twrite_ms\tfsyncs\tfsync_ms\n' >"$out/wal-io.tsv"
  (
    trap - EXIT ERR
    while :; do
      "$pg_bin/psql" -X -q -A -t -F $'\t' -d "postgres://postgres@127.0.0.1:$1/postgres?sslmode=disable" -c "$sql" >>"$out/wal-io.tsv" 2>/dev/null || true
      sleep 15
    done
  ) &
  wal_sampler=$!
}
wal_watch_stop() {
  [ -n "$wal_sampler" ] || return 0
  kill "$wal_sampler" 2>/dev/null || true
  wait "$wal_sampler" 2>/dev/null || true
  wal_sampler=""
}

# pg_disk: where CONTINUATION_PG_DISK names a volume (render's disk=network), the stack's Postgres
# directory, $LOADTEST_ROOT/pg, is a link to pg/ on it, made before stack.sh setup, so initdb puts
# the data directory and its WAL there and everything else of the stack stays on the scratch.
pg_disk() {
  [ -n "${CONTINUATION_PG_DISK:-}" ] || return 0
  findmnt --mountpoint "$CONTINUATION_PG_DISK" >/dev/null || fail "CONTINUATION_PG_DISK=$CONTINUATION_PG_DISK is no mount point: the Job holds no data volume there"
  mkdir -p -- "$CONTINUATION_PG_DISK/pg" "$LOADTEST_ROOT"
  if [ ! -L "$LOADTEST_ROOT/pg" ]; then
    [ ! -e "$LOADTEST_ROOT/pg" ] || fail "$LOADTEST_ROOT/pg exists and is no link to $CONTINUATION_PG_DISK/pg: use a fresh LOADTEST_ROOT"
    ln -s -- "$CONTINUATION_PG_DISK/pg" "$LOADTEST_ROOT/pg"
  fi
}

# disk_reading: the stack's data directory before the seed, into disk.txt and pg_test_fsync.txt
# (in the bucket): the directory, the device and filesystem under it, the data volume's storage
# class (CONTINUATION_PG_CLASS), the node's block devices, the machine's CPU, and pg_test_fsync
# there. render puts cost's and negative-control's data directory on the volume pgdata, a
# build-scratch claim (render_mode's disk), so a data directory on any other device fails here
# rather than time first pages on another disk than the network-attached SSD the check names.
disk_reading() {
  local pgdata=$LOADTEST_ROOT/pg/data dev want
  dev=$(findmnt -no SOURCE --target "$pgdata" 2>/dev/null || true)
  {
    printf 'data directory: %s\n' "$(readlink -f -- "$pgdata")"
    findmnt -no SOURCE,FSTYPE,OPTIONS --target "$pgdata" || true
    df -h "$pgdata" || true
    printf 'data volume: %s, storage class %s\n' "${CONTINUATION_PG_DISK:-none}" "${CONTINUATION_PG_CLASS:-none}"
    lsblk -o NAME,MODEL,SIZE,ROTA,MOUNTPOINTS || true
    printf 'cpu: %s, %s vCPUs on the node\n' "$(awk -F': ' '/^model name/ { print $2; exit }' /proc/cpuinfo)" "$(grep -c '^processor' /proc/cpuinfo)"
  } >"$out/disk.txt" 2>&1
  "$pg_bin/pg_test_fsync" -s 5 -f "$pgdata/../pg_test_fsync.out" >"$out/pg_test_fsync.txt" 2>&1 ||
    note "pg_test_fsync failed (pg_test_fsync.txt)"
  rm -f -- "$pgdata/../pg_test_fsync.out"
  upload "$out/disk.txt" "$out/pg_test_fsync.txt"
  note "the data directory's disk: $(sed -n 2p "$out/disk.txt"); pg_test_fsync, one 8 kB write: $(grep -m1 '^ *fdatasync ' "$out/pg_test_fsync.txt" | tr -s ' ')"
  [ -n "${CONTINUATION_PG_DISK:-}" ] || return 0
  want=$(findmnt -no SOURCE --target "$CONTINUATION_PG_DISK" 2>/dev/null || true)
  if [ -z "$dev" ] || [ "$dev" != "$want" ]; then
    fail "the stack's data directory is on '$dev', not the data volume $CONTINUATION_PG_DISK ('$want') (disk.txt)"
  fi
}

# stop_started: what the run started that its end stops (run-common.sh's finish and on_exit).
stop_started() {
  stop_syncer
  wal_watch_stop
  stop_own_dispatch
  stop_test_pg
}

# sync_outputs DIR DEST: DIR to DEST (gcloud storage rsync) every minute until it is stopped, so each
# file loadgen continuation-cost writes reaches the bucket within a minute of its write. Its sleep
# is waited on, so a TERM ends it at once.
sync_outputs() {
  trap - EXIT ERR
  trap 'exit 0' TERM
  while :; do
    sleep 60 &
    wait $!
    gcloud storage rsync --quiet "$1" "$2" >/dev/null 2>&1 || note "could not copy $1 to $2 this minute"
  done
}

# ---- tests: the Job's own Postgres, the base server, test binaries, verdicts --------------------

# run_tests BIN DIR NAME TEST...: TEST... in one run of the test binary BIN, from the package
# directory DIR, against the Job's Postgres; its -test.v output to $out/NAME.test.log and the
# bucket, and each test's verdict to $verdicts as "NAME<TAB>TEST<TAB>VERDICT".
run_tests() {
  local bin=$1 dir=$2 name=$3 re t rc=0
  shift 3
  re="^($(
    IFS='|'
    echo "$*"
  ))\$"
  note "$name: $*"
  # shellcheck disable=SC2154 # start_test_pg (run-common.sh) sets test_db
  (cd -- "$dir" && DISPATCH_TEST_DATABASE_URL=$test_db \
    "$bin" -test.count=1 -test.v -test.timeout="$test_timeout" -test.run "$re") >"$out/$name.test.log" 2>&1 || rc=$?
  upload "$out/$name.test.log"
  for t in "$@"; do
    printf '%s\t%s\t%s\n' "$name" "$t" "$(test_verdict "$out/$name.test.log" "$t")" >>"$verdicts"
  done
  note "$name: the test binary exited $rc; $(awk -F '\t' -v n="$name" '$1 == n { printf "%s %s; ", $2, $3 }' "$verdicts")"
}

# verdicts_of: the tests $verdicts holds sorted into failed (FAIL) and skipped (any other verdict
# but PASS, with it), and a Markdown row for each into rows.
verdicts_of() {
  local name t v
  while IFS=$'\t' read -r name t v; do
    rows+=("| $t | $name | $v |")
    case $v in
      PASS) ;;
      FAIL) failed+=("$t") ;;
      *) skipped+=("$t $v") ;;
    esac
  done <"$verdicts"
}

run_tests_mode() {
  local -a api_names cmd_names rows=() failed=() skipped=()
  read -r -a api_names <<<"$api_tests"
  read -r -a cmd_names <<<"$cmd_tests"
  ((${#api_names[@]} + ${#cmd_names[@]} > 0)) || fail "tests names no test (CONTINUATION_API_TESTS, CONTINUATION_CMD_TESTS)"
  verdicts=$out/verdicts.tsv
  : >"$verdicts"
  start_test_pg
  mkdir -p -- "$work/bin"
  if ((${#api_names[@]} > 0)); then
    logged api-build env GOWORK=off go -C "$src/packages/envoy" test -c -o "$work/bin/api.test" ./internal/dispatch/api/ ||
      fail "the internal/dispatch/api test binary did not build at $head_commit (api-build.log)"
    run_tests "$work/bin/api.test" "$src/$api_rel" api "${api_names[@]}"
  fi
  if ((${#cmd_names[@]} > 0)); then
    logged cmd-build env GOWORK=off go -C "$src/packages/envoy" test -c -o "$work/bin/cmd.test" ./cmd/dispatch/ ||
      fail "the cmd/dispatch test binary did not build at $head_commit (cmd-build.log)"
    run_tests "$work/bin/cmd.test" "$src/$cmd_rel" cmd "${cmd_names[@]}"
  fi
  verdicts_of
  {
    printf '# The named tests, run %s\n\nHead %s; the Job'"'"'s Postgres: %s; %s.\n\n' "$run" "$head_commit" "$(sed -n 1p "$out/testpg.txt")" "$(cgroup_reading)"
    printf '| Test | Package | Verdict |\n| --- | --- | --- |\n'
    printf '%s\n' "${rows[@]}"
  } >"$out/tests.md"
  upload "$out/tests.md"
  printf '\n========== tests ==========\n' >&2
  cat -- "$out/tests.md" >&2
  local why=""
  ((${#failed[@]} == 0)) || why="${failed[*]} failed"
  if ((${#skipped[@]} > 0)); then
    [ -z "$why" ] || why="$why; "
    why="${why}these gave no pass and no failure: ${skipped[*]}"
  fi
  [ -n "$why" ] || finish 0
  ((${#failed[@]} == 0)) || finish 3 "$why (tests.md)"
  finish 4 "$why (tests.md)"
}

# ---- cost, negative-control and copy ------------------------------------------------------------

# apply_negative_control: job/continuation-negative-control.patch onto the clone, before anything
# is built: refused by git apply --check, the mode ends with 4 and builds nothing. The head it
# cloned, the patch's sha256 and the clone's git diff after the apply go to the bucket.
apply_negative_control() {
  local patch=$job_dir/continuation-negative-control.patch
  [ -f "$patch" ] || fail "the head $head_commit holds no $patch"
  if ! git -C "$src" apply --check "$patch" >"$out/negative-control-apply.log" 2>&1; then
    upload "$out/negative-control-apply.log"
    fail "continuation-negative-control.patch does not apply cleanly to the head $head_commit (negative-control-apply.log), so nothing was built"
  fi
  git -C "$src" apply "$patch" >>"$out/negative-control-apply.log" 2>&1 || fail "git apply of continuation-negative-control.patch failed after its check (negative-control-apply.log)"
  git -C "$src" diff >"$out/negative-control.diff"
  [ -s "$out/negative-control.diff" ] || fail "continuation-negative-control.patch applied and changed nothing"
  printf 'cloned_head=%s\npatch=%s\npatch_sha256=%s\nchanged=%s\n' "$(git -C "$src" rev-parse HEAD)" "loadtest/job/continuation-negative-control.patch" \
    "$(sha256sum "$patch" | awk '{ print $1 }')" "$(git -C "$src" diff --name-only | tr '\n' ' ')" >"$out/negative-control.txt"
  upload "$out/negative-control.txt" "$out/negative-control.diff" "$out/negative-control-apply.log"
}

# run_built_test: the built-server test of cmd/dispatch at the head against the Job's own Postgres
# (the header says how), its fixtures captured into the bucket as continuation-fixtures.tgz, and
# its verdict into built_verdict. The Job's Postgres stops after it.
run_built_test() {
  local rc=0
  start_test_pg
  mkdir -p -- "$out/continuation-fixtures"
  (cd -- "$src/packages/envoy" && DISPATCH_TEST_DATABASE_URL=$test_db \
    ISSUE_CONTINUATION_CAPTURE_DIR=$out/continuation-fixtures GOWORK=off \
    go test -count=1 -v -timeout "$test_timeout" -run "^$built_test\$" ./cmd/dispatch/) >"$out/built-test.log" 2>&1 || rc=$?
  upload "$out/built-test.log"
  tar -C "$out" -czf "$out/continuation-fixtures.tgz" continuation-fixtures
  upload "$out/continuation-fixtures.tgz"
  built_verdict=$(test_verdict "$out/built-test.log" "$built_test")
  note "$built_test: $built_verdict (go test exited $rc)"
  stop_test_pg
}

# measure_cost URL PGFILE TOKENFILE CALLER LOG [ARG...]: loadgen continuation-cost against the
# Dispatch at URL, the database PGFILE names, as the caller whose token TOKENFILE holds, judging the
# access log LOG, into $out/cost, which reaches the bucket each minute while it runs and once at its
# end, naming the node the pod runs on; its output in $out/cost.log. It sets cost_rc to its status.
measure_cost() {
  local url=$1 pgfile=$2 tokenfile=$3 caller=$4 log=$5
  shift 5
  mkdir -p -- "$out/cost"
  sync_outputs "$out/cost" "$bucket/cost" &
  syncer=$!
  cost_rc=0
  logged cost "$lt/stack.sh" loadgen continuation-cost -url "$url" -pg-file "$pgfile" -token-file "$tokenfile" \
    -caller "$caller" -log "$log" -out "$out/cost" -node "$node" "$@" || cost_rc=$?
  stop_syncer
  gcloud storage rsync --quiet "$out/cost" "$bucket/cost" >/dev/null || fail "could not copy $out/cost to $bucket/cost"
  gzip -1 -c "$log" >"$out/dispatch.log.gz"
  upload "$out/cost.log" "$out/dispatch.log.gz"
  [ ! -f "$out/cost/report.md" ] || {
    printf '\n========== the report ==========\n' >&2
    cat -- "$out/cost/report.md" >&2
  }
}

# measure_writes URL PGFILE PORT: cost's write phases after its reads, on the database the reads
# ran on (loadgen continuation-writes): each kind's 1,000 writes without the triggers of
# issue_list_times, with them and without them again, into writes/, which reaches the bucket within
# a minute of each write. First it installs pg_walinspect, which gives each write's WAL by relation,
# and moves the time and WAL size of a timed checkpoint past the run, so the only checkpoints are
# the CHECKPOINT each phase starts with. Its figures are reports, which no term judges; a run that
# does not end with its `continuation-writes: done` line ends the mode here with 4.
measure_writes() {
  local url=$1 pgfile=$2 port=$3
  logged writes-setup "$pg_bin/psql" -X -q -v ON_ERROR_STOP=1 -d "postgres://postgres@127.0.0.1:$port/dispatch?sslmode=disable" \
    -c 'create extension if not exists pg_walinspect' -c "alter system set checkpoint_timeout = '30min'" \
    -c "alter system set max_wal_size = '16GB'" -c 'select pg_reload_conf()' ||
    fail "could not install pg_walinspect or set the write phases' checkpoint settings (writes-setup.log)"
  mkdir -p -- "$out/writes"
  sync_outputs "$out/writes" "$bucket/writes" &
  syncer=$!
  writes_rc=0
  logged writes "$lt/stack.sh" loadgen continuation-writes -url "$url" -pg-file "$pgfile" -out "$out/writes" -node "$node" || writes_rc=$?
  stop_syncer
  gcloud storage rsync --quiet "$out/writes" "$bucket/writes" >/dev/null || fail "could not copy $out/writes to $bucket/writes"
  upload "$out/writes.log"
  if ((writes_rc != 0)) || ! grep -qx 'continuation-writes: done' "$out/writes.log"; then
    fail "loadgen continuation-writes exited $writes_rc: $(grep -v '^[[:space:]]*$' "$out/writes.log" | tail -n 1) (writes.log)"
  fi
}

# cost_verdict [WHY...]: the end of a mode that measured: 3 with the judge's failure, or with each
# WHY (a failed test) beside a passing judge; 4 where continuation-cost gave no verdict, naming its
# last words; else a pass. The negative control ends with 3 only where the judge failed the growth
# verdict of the largest list (cost/summary.json's judge.growth), and with 4 on any other verdict.
cost_verdict() {
  local judge why
  judge=$(grep -E '^continuation-judge: (PASS|FAIL)' "$out/cost.log" | tail -n 1 || true)
  if [ -z "$judge" ]; then
    fail "loadgen continuation-cost exited $cost_rc and gave no verdict: $(grep -v '^[[:space:]]*$' "$out/cost.log" | tail -n 1) (cost.log)"
  fi
  if [ "$mode" = negative-control ] &&
    ! jq -e '.judge.growth | any(.list == "issues" and (.failures | length) > 0)' "$out/cost/summary.json" >/dev/null 2>&1; then
    fail "the negative control's judge did not fail the growth verdict of the largest list (cost/summary.json): ${judge#continuation-judge: }"
  fi
  why=$(printf '%s; ' "$@")
  why=${why%; }
  if [[ $judge == "continuation-judge: FAIL"* ]]; then
    finish 3 "${judge#continuation-judge: FAIL: }${why:+; $why} (cost/report.md)"
  fi
  ((cost_rc == 0)) || fail "loadgen continuation-cost exited $cost_rc after a passing verdict (cost.log)"
  [ -z "$why" ] || finish 3 "$why"
  finish 0
}

# fetch_sql_hooks: the SQL files CONTINUATION_SQL_BEFORE and CONTINUATION_SQL_AFTER name, where
# either is set, copied with the pod's own Google identity to $work/sql/before.sql and after.sql
# before anything is built, so a URI that names no object the pod can read ends the run with 4
# within a minute rather than after the seed; each file's URI and sha256 to $out/sql-hooks.txt and
# the bucket. A run with neither writes nothing and says nothing.
fetch_sql_hooks() {
  [ -n "$sql_before$sql_after" ] || return 0
  local name uri file
  mkdir -p -- "$work/sql"
  : >"$out/sql-hooks.txt"
  for name in before after; do
    uri=sql_$name
    uri=${!uri}
    [ -n "$uri" ] || continue
    file=$work/sql/$name.sql
    gcloud storage cp --quiet "$uri" "$file" >/dev/null || fail "could not copy CONTINUATION_SQL_${name^^}, $uri, to the pod"
    printf 'sql_%s=%s\nsql_%s_sha256=%s\n' "$name" "$uri" "$name" "$(sha256sum "$file" | awk '{ print $1 }')" >>"$out/sql-hooks.txt"
    note "CONTINUATION_SQL_${name^^}: copied $uri"
  done
  upload "$out/sql-hooks.txt"
}

# run_sql_hook NAME PORT DB: the SQL hook NAME (before or after), where its variable is set: the
# file fetch_sql_hooks copied, run by the image's psql on the database DB of the stack's Postgres at
# PORT as its postgres user, with no psqlrc, ON_ERROR_STOP and -f, so each statement is a
# transaction of its own unless the file opens one (create index concurrently works); its output
# to $out/sql-NAME.log and the bucket. A statement that fails ends the run with 4, naming the file
# and the log.
run_sql_hook() {
  local name=$1 port=$2 db=$3 uri=sql_$1 rc=0
  uri=${!uri}
  [ -n "$uri" ] || return 0
  note "CONTINUATION_SQL_${name^^}: running $uri on $db"
  logged "sql-$name" "$pg_bin/psql" -X -v ON_ERROR_STOP=1 -d "postgres://postgres@127.0.0.1:$port/$db?sslmode=disable" \
    -f "$work/sql/$name.sql" || rc=$?
  upload "$out/sql-$name.log"
  ((rc == 0)) || fail "CONTINUATION_SQL_${name^^}, $uri, failed on $db: psql exited $rc (sql-$name.log)"
  note "CONTINUATION_SQL_${name^^}: $uri ran on $db (sql-$name.log)"
}

# rank_index_build PORT: issues_rank_list_order built again on the seeded template dispatch_seed by
# its migration's own statement, concurrently as a boot builds it. The migration built it at setup,
# over an empty issues; the seed then wrote 178,440 issues into it, so the build a deployed
# database runs at that size is measured here. A checkpoint first, so the WAL bytes count each
# page's first write after it, as a build on a database in service writes it. The index's bytes,
# the build's milliseconds and its WAL bytes to rank-index-build.tsv and the bucket.
rank_index_build() {
  local port=$1 migration=$src/packages/envoy/internal/dispatch/store/migrations/20261218234549_issues_rank_list_order.up.sql
  local sql=$work/sql/rank-index-build.sql
  [ -f "$migration" ] || fail "the tree at $head_commit holds no migration $(basename -- "$migration")"
  mkdir -p -- "$work/sql"
  {
    printf 'drop index concurrently if exists issues_rank_list_order;\ncheckpoint;\n'
    printf 'select pg_current_wal_lsn() as lsn0, clock_timestamp() as t0 \\gset\n'
    grep -v '^--' "$migration"
    printf "select round(extract(epoch from clock_timestamp() - :'t0'::timestamptz) * 1000) as build_ms,\n"
    printf "  pg_wal_lsn_diff(pg_current_wal_lsn(), :'lsn0') as wal_bytes \\\\gset\n"
    printf "select pg_relation_size('issues_rank_list_order') as bytes, :build_ms as build_ms, :wal_bytes as wal_bytes,\n"
    printf "  count(*) as issues from issues;\n"
  } >"$sql"
  "$pg_bin/psql" -X -v ON_ERROR_STOP=1 -q -A -F $'\t' -P footer=off \
    -d "postgres://postgres@127.0.0.1:$port/dispatch_seed?sslmode=disable" -f "$sql" >"$out/rank-index-build.tsv" 2>"$out/rank-index-build.log" ||
    fail "the build of issues_rank_list_order on dispatch_seed failed (rank-index-build.log)"
  upload "$out/rank-index-build.tsv"
  note "issues_rank_list_order built again on dispatch_seed: $(tail -n 1 "$out/rank-index-build.tsv")"
}

# issues_updates PORT: the run's updates of issues on dispatch, the database the timed phases ran
# on, and how many of them were heap-only (pg_stat_user_tables' n_tup_upd and n_tup_hot_upd), to
# issues-updates.tsv and the bucket. A backend reports its counters within PGSTAT_IDLE_INTERVAL
# (10 s) of going idle, so the counters are read 11 s apart until two readings agree.
issues_updates() {
  local port=$1 last="" reading try
  local query="select n_tup_upd as updates, n_tup_hot_upd as heap_only, round(100.0 * n_tup_hot_upd / nullif(n_tup_upd, 0), 2) as heap_only_percent from pg_stat_user_tables where relid = 'public.issues'::regclass"
  for try in 1 2 3 4 5 6; do
    reading=$("$pg_bin/psql" -X -v ON_ERROR_STOP=1 -q -A -F $'\t' -P footer=off \
      -d "postgres://postgres@127.0.0.1:$port/dispatch?sslmode=disable" -c "$query") ||
      fail "could not read the counters of issues on dispatch"
    [ "$reading" != "$last" ] || break
    last=$reading
    ((try == 6)) || sleep 11
  done
  printf '%s\n' "$reading" >"$out/issues-updates.tsv"
  upload "$out/issues-updates.tsv"
  note "the run's updates of issues: $(tail -n 1 "$out/issues-updates.tsv")"
}

# setup_stack: stack.sh setup with the image's PostgreSQL 18 and Dispatch's GOMAXPROCS at the CPU
# limit; envoy-dispatch at LOADTEST_DISPATCH_COMMIT, the head, for cost and copy, and from the
# patched checkout for the negative control, whose build record must name the head and a dirty
# tree. The build record goes to the bucket. Every start of Dispatch waits up to
# continuation_healthz seconds for its /healthz (LOADTEST_DISPATCH_HEALTHZ_SECONDS): the reset's
# copy of the seed holds 178,440 issues that SQL wrote, whose rows Dispatch's boot states before it
# listens, which takes longer than stack.sh's default of 120 s. cost and negative-control set
# LOADTEST_PG_LOCALE=en_US.UTF-8, production's collation; tests and copy leave it unset.
setup_stack() {
  local built dirty want_dirty=false
  export LOADTEST_ROOT=$work/root LOADTEST_SRC=$src LOADTEST_PG_BINDIR=$pg_bin LOADTEST_GOMAXPROCS=$cpus
  export LOADTEST_DISPATCH_HEALTHZ_SECONDS=$continuation_healthz
  case $mode in
    cost | negative-control) export LOADTEST_PG_LOCALE=en_US.UTF-8 ;;
    *) unset LOADTEST_PG_LOCALE ;;
  esac
  unset LOADTEST_SERVER_CPUS LOADTEST_GENERATOR_CPUS LOADTEST_DISPATCH_ENV LOADTEST_ENVOY_RTT LOADTEST_DISPATCH_SRC LOADTEST_PG_DIRECT
  if [ "$mode" = negative-control ]; then
    unset LOADTEST_DISPATCH_COMMIT
    want_dirty=true
  else
    export LOADTEST_DISPATCH_COMMIT=$head_commit
  fi
  lt=$src/packages/envoy/loadtest
  stack_json=$LOADTEST_ROOT/stack.json
  [ -x "$lt/stack.sh" ] || fail "the tree at $head_commit holds no loadtest/stack.sh"
  pg_disk
  logged setup "$lt/stack.sh" setup || fail "stack.sh setup failed (setup.log)"
  built=$(jq -r '.dispatch_commit // ""' "$LOADTEST_ROOT/bin/envoy-dispatch.json")
  # `// ""` would read false as absent, so the value is read as its JSON text: true, false or null.
  dirty=$(jq -r '.build_dirty | tostring' "$LOADTEST_ROOT/bin/envoy-dispatch.json")
  [ "$built" = "$head_commit" ] || fail "stack.sh built Dispatch at '$built', not $head_commit (bin/envoy-dispatch.json)"
  [ "$dirty" = "$want_dirty" ] || fail "stack.sh built Dispatch with build_dirty $dirty, not $want_dirty (bin/envoy-dispatch.json)"
  cp -- "$LOADTEST_ROOT/bin/envoy-dispatch.json" "$out/envoy-dispatch.json"
  upload "$out/setup.log" "$out/envoy-dispatch.json"
}

# check_stack_collation PORT DB: DB's datcollate, datctype and datlocprovider on the stack's Postgres
# at PORT, to collation-DB.tsv and the bucket; anything but en_US.UTF-8 with the libc provider ends
# the run with 4. A root reused from another run can hold a cluster or a seed made in another
# locale, which setup does not rewrite, so each database a phase reads is checked, not the request.
check_stack_collation() {
  local port=$1 db=$2 collation collate ctype provider file=$out/collation-$2.tsv
  collation=$("$pg_bin/psql" -X -v ON_ERROR_STOP=1 -At -F $'\t' \
    -d "postgres://postgres@127.0.0.1:$port/$db?sslmode=disable" \
    -c 'select datcollate, datctype, datlocprovider from pg_database where datname = current_database()') ||
    fail "could not read the collation of $db"
  IFS=$'\t' read -r collate ctype provider <<<"$collation"
  printf 'database\tdatcollate\tdatctype\tdatlocprovider\n%s\t%s\n' "$db" "$collation" >"$file"
  upload "$file"
  collate=${collate//-/}
  ctype=${ctype//-/}
  [[ ${collate,,} = en_us.utf8 && ${ctype,,} = en_us.utf8 && $provider = c ]] ||
    fail "$db must use en_US.UTF-8 for collation and ctype with the libc provider (collation-$db.tsv); use a fresh LOADTEST_ROOT and reseed; existing databases are not changed"
}

# limited_caller PORT: person-2 made a restricted member on P01's access list alone in the template
# dispatch_seed, as access.AddPrincipal stores the row, so the filtered groups have a caller who
# may read only the largest project: fewer issues than it may not. Its output to limited-caller.log.
limited_caller() {
  "$pg_bin/psql" -X -v ON_ERROR_STOP=1 -q -d "postgres://postgres@127.0.0.1:$1/dispatch_seed?sslmode=disable" -c "
    update people set member_kind = 'restricted' where email = 'person-2';
    insert into project_access (project_key, principal_kind, principal, added_by, added_at)
    values ('P01', 'person', 'person-2', '{\"kind\": \"user\", \"id\": \"person-0\"}'::jsonb, now());" >"$out/limited-caller.log" 2>&1 ||
    fail "could not make person-2 a restricted member of P01 (limited-caller.log)"
}

# run_cost: cost and negative-control (the header says each step).
run_cost() {
  local pg_port dispatch_port pgfile=$work/secrets/pg-url tokenfile=$work/secrets/token limitedfile=$work/secrets/limited
  fetch_sql_hooks
  [ "$mode" != negative-control ] || apply_negative_control
  setup_stack
  logged start "$lt/stack.sh" start || fail "stack.sh start failed (start.log)"
  pg_port=$(jq -er .ports.postgres "$stack_json") || fail "stack.json records no Postgres port"
  check_stack_collation "$pg_port" template1
  disk_reading
  LOADTEST_ISSUE_LIST_ISSUES=$issues logged seed "$lt/stack.sh" seed --corpus issue-list-scale ||
    fail "stack.sh seed --corpus issue-list-scale failed (seed.log)"
  grep -q 'seed done in' "$out/seed.log" || fail "stack.sh seed --corpus issue-list-scale did not say the seed was done (seed.log)"
  grep -q '^seed-issue-lists: the corpus in ' "$LOADTEST_ROOT/logs/seed-issue-lists.log" ||
    fail "loadgen seed-issue-lists did not say it wrote the corpus (root/logs/seed-issue-lists.log)"
  grep -q '^seed-tokens: 7 personal agent tokens in ' "$LOADTEST_ROOT/logs/seed-tokens.log" ||
    fail "loadgen seed-tokens did not say it minted the seven people's tokens (root/logs/seed-tokens.log)"
  cp -- "$LOADTEST_ROOT/seed.meta.json" "$out/seed.meta.json"
  cp -- "$LOADTEST_ROOT/issue-list-corpus.json" "$out/issue-list-corpus.json"
  cp -- "$LOADTEST_ROOT/logs/seed-issue-lists.log" "$out/seed-issue-lists.log"
  upload "$out/seed.log" "$out/seed.meta.json" "$out/issue-list-corpus.json" "$out/seed-issue-lists.log"
  jq -e --argjson n "$issues" '.profile == "production-at(\($n))" and .issues == $n and .largest_project == "P01"' "$out/issue-list-corpus.json" >/dev/null ||
    fail "the seeded corpus is not ProductionAt($issues) with P01 its largest project (issue-list-corpus.json)"
  # dispatch_seed: the template stack.sh seed leaves and stack.sh reset copies to dispatch.
  check_stack_collation "$pg_port" dispatch_seed
  rank_index_build "$pg_port"
  limited_caller "$pg_port"
  run_sql_hook before "$pg_port" dispatch_seed

  local -a why=()
  if [ "$mode" = cost ]; then
    run_built_test
    case $built_verdict in
      PASS) ;;
      FAIL) why+=("$built_test failed (built-test.log)") ;;
      *) fail "$built_test gave $built_verdict, no pass and no failure (built-test.log)" ;;
    esac
  fi

  logged reset "$lt/stack.sh" reset "$out/dispatch.log" || fail "stack.sh reset failed (reset.log)"
  check_stack_collation "$pg_port" dispatch
  dispatch_port=$(jq -er .ports.dispatch "$stack_json") || fail "stack.json records no Dispatch port"
  mkdir -p -- "$work/secrets"
  printf 'postgres://postgres@127.0.0.1:%s/dispatch?sslmode=disable\n' "$pg_port" >"$pgfile"
  jq -er '."person-0"' "$LOADTEST_ROOT/tokens.json" >"$tokenfile" 2>/dev/null || fail "the people's tokens hold none of person-0 ($LOADTEST_ROOT/tokens.json)"
  jq -er '."person-2"' "$LOADTEST_ROOT/tokens.json" >"$limitedfile" 2>/dev/null || fail "the people's tokens hold none of person-2 ($LOADTEST_ROOT/tokens.json)"
  cgroup_reading >"$out/cgroup-start.txt"
  wal_watch_start "$pg_port"
  measure_cost "http://127.0.0.1:$dispatch_port" "$pgfile" "$tokenfile" person-0 "$out/dispatch.log" -project P01 -expect-total "$issues" \
    -limited-token-file "$limitedfile" -limited-caller person-2 -pg-log-dir "$LOADTEST_ROOT/pg/log"
  wal_watch_stop
  cgroup_reading >"$out/cgroup-end.txt"
  upload "$out/cgroup-start.txt" "$out/cgroup-end.txt" "$out/wal-io.tsv"
  issues_updates "$pg_port"
  # dispatch: the database the timed phases ran on, quiet now, holding the run's continuations.
  run_sql_hook after "$pg_port" dispatch
  if [ "$mode" = cost ] && grep -qE '^continuation-judge: (PASS|FAIL)' "$out/cost.log"; then
    measure_writes "http://127.0.0.1:$dispatch_port" "$pgfile" "$pg_port"
  fi
  tar -czf "$out/pg-log.tar.gz" -C "$LOADTEST_ROOT/pg" log
  upload "$out/pg-log.tar.gz"
  cost_verdict "${why[@]}"
}

# run_copy: copy (the header says each step). The copy's database URL and the caller's token stay
# in files of mode 600 and in the processes that read them; no line prints either.
run_copy() {
  local port token_answer pgfile=$work/secrets/pg-url tokenfile=$work/secrets/token log=$out/dispatch.log started=$SECONDS
  [ -n "${CONTINUATION_DATABASE_URL:-}" ] || fail "the Job holds no CONTINUATION_DATABASE_URL: the copy's Secret did not reach it"
  [[ $caller =~ ^[A-Za-z0-9._@+-]+$ ]] || fail "CONTINUATION_COPY_CALLER='$caller' is not the login of the copy's caller"
  setup_stack
  mkdir -p -- "$work/secrets" "$work/dispatch-home"
  printf '%s\n' "$CONTINUATION_DATABASE_URL" >"$pgfile"
  port=$(jq -er .ports.dispatch "$stack_json") || fail "stack.json records no Dispatch port"
  # The Dispatch of the stack's own launch on the copy: the identity header, no NATS, nothing of this
  # shell's environment; its boot runs the head's migrations on the copy.
  env -i HOME="$work/dispatch-home" TMPDIR="$work/dispatch-home" XDG_CONFIG_HOME="$work/dispatch-home" \
    XDG_DATA_HOME="$work/dispatch-home" PATH=/usr/bin:/bin GOMAXPROCS="$cpus" \
    DATABASE_URL="$CONTINUATION_DATABASE_URL" DISPATCH_AGENT_TOKEN="$(head -c 24 /dev/urandom | base64 | tr -d '/+=')" \
    DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_LISTEN_HOST=127.0.0.1 \
    DISPATCH_PORT="$port" DISPATCH_WEB_DIST="$work/dispatch-home" DISPATCH_NATS_DISABLED=1 \
    "$LOADTEST_ROOT/bin/envoy-dispatch" >"$log" 2>&1 &
  own_dispatch=$!
  until curl -sf -o /dev/null "http://127.0.0.1:$port/healthz"; do
    kill -0 "$own_dispatch" 2>/dev/null || fail "Dispatch exited before it served /healthz on the copy (dispatch.log)"
    ((SECONDS - started < 3600)) || fail "Dispatch did not serve /healthz on the copy within an hour (dispatch.log)"
    sleep 2
  done
  curl -sf "http://127.0.0.1:$port/healthz" >"$out/healthz.json" || fail "GET /healthz of Dispatch on the copy failed"
  upload "$out/healthz.json"
  token_answer=$(curl -sf -X POST -H "X-Dispatch-User: $caller" -H 'Content-Type: application/json' \
    -d '{"name":"INFRA-7641 continuation cost"}' "http://127.0.0.1:$port/api/v1/me/agent-tokens") ||
    fail "POST /api/v1/me/agent-tokens as $caller was refused on the copy"
  jq -er .token <<<"$token_answer" >"$tokenfile" 2>/dev/null || fail "POST /api/v1/me/agent-tokens as $caller answered no token"
  token_answer=""
  cgroup_reading >"$out/cgroup-start.txt"
  measure_cost "http://127.0.0.1:$port" "$pgfile" "$tokenfile" "$caller" "$log"
  cgroup_reading >"$out/cgroup-end.txt"
  upload "$out/cgroup-start.txt" "$out/cgroup-end.txt"
  cost_verdict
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
  cost | negative-control | tests | copy) ;;
  *)
    printf 'continuation-run: the mode %q is none of cost, negative-control, tests, copy, render and help\n\n' "$mode" >&2
    usage >&2
    exit 2
    ;;
esac

set_end_traps

head_commit=${CONTINUATION_COMMIT:-}
run=${CONTINUATION_RUN:-}
issues=${CONTINUATION_ISSUES:-}
api_tests=${CONTINUATION_API_TESTS:-}
cmd_tests=${CONTINUATION_CMD_TESTS:-}
sql_before=${CONTINUATION_SQL_BEFORE:-}
sql_after=${CONTINUATION_SQL_AFTER:-}
caller=${CONTINUATION_COPY_CALLER:-}
cpus=${CONTINUATION_CPUS:-}
node=${CONTINUATION_NODE:-}
work=${CONTINUATION_WORK:-/scratch}
test_timeout=${CONTINUATION_TEST_TIMEOUT:-2h}
syncer="" own_dispatch="" built_verdict="" cost_rc=0 writes_rc=0 lt="" stack_json=""

# Everything the run writes is on the scratch volume: Go's caches, the stack's root, the trees, the
# Job's Postgres and gcloud's configuration, so nothing fills the container's own layer.
export HOME=$work/home TMPDIR=$work/tmp GOCACHE=$work/go-build GOMODCACHE=$work/go-mod CLOUDSDK_CONFIG=$work/gcloud GOTOOLCHAIN=local
mkdir -p -- "$HOME" "$TMPDIR" "$GOCACHE" "$GOMODCACHE" "$CLOUDSDK_CONFIG" "$work/out"
out=$work/out
umask 077

[[ $run =~ ^[A-Za-z0-9._-]+$ ]] || fail "CONTINUATION_RUN='$run' may hold only letters, digits, '.', '_' and '-'"
[[ ${CONTINUATION_BUCKET:-} =~ ^gs://[a-z0-9][a-z0-9._-]*[a-z0-9](/[A-Za-z0-9._-]+)*$ ]] ||
  fail "CONTINUATION_BUCKET='${CONTINUATION_BUCKET:-}' is not a gs://<bucket>/<prefix> to write the results under"
bucket=$CONTINUATION_BUCKET/$run
[[ $head_commit =~ $hex40 ]] || fail "CONTINUATION_COMMIT='$head_commit' is not a 40-hex commit"
[[ $cpus =~ ^[1-9][0-9]*$ ]] || fail "CONTINUATION_CPUS='$cpus' is not a whole number of CPUs"
[[ $node =~ ^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$ ]] ||
  fail "CONTINUATION_NODE='$node' is not a node's name: the Job gives the container its node through the downward API (spec.nodeName)"
case $mode in
  cost | negative-control)
    [[ $issues =~ ^[1-9][0-9]*$ ]] || fail "CONTINUATION_ISSUES='$issues' is not a positive count of issues, which $mode needs"
    [[ -z $sql_before || $sql_before =~ $gs_object ]] || fail "CONTINUATION_SQL_BEFORE='$sql_before' is not the gs://<bucket>/<object> URI of one SQL file"
    [[ -z $sql_after || $sql_after =~ $gs_object ]] || fail "CONTINUATION_SQL_AFTER='$sql_after' is not the gs://<bucket>/<object> URI of one SQL file"
    ;;
  *) [ -z "$sql_before$sql_after" ] || fail "CONTINUATION_SQL_BEFORE and CONTINUATION_SQL_AFTER apply to cost and negative-control alone, not to $mode" ;;
esac
src=$(git -C "$job_dir" rev-parse --show-toplevel) || fail "this script's directory $job_dir is in no git tree"
[ "$(git -C "$src" rev-parse HEAD)" = "$head_commit" ] || fail "the tree $src is at $(git -C "$src" rev-parse HEAD), not $head_commit"
if [ ! -x "$pg_bin/postgres" ] || [ ! -x "$pg_bin/psql" ]; then fail "the image has no PostgreSQL 18 in $pg_bin"; fi
command -v gcloud >/dev/null || fail "the image has no gcloud, which copies the results to $bucket"

note "run $run: $mode at $head_commit on the node $node, $cpus CPUs, results to $bucket"
printf 'run=%s\nmode=%s\nhead_commit=%s\ncloned_head=%s\nnode=%s\nissues=%s\napi_tests=%s\ncmd_tests=%s\ncopy_caller=%s\nstarted=%s\n%s\n' \
  "$run" "$mode" "$head_commit" "$(git -C "$src" rev-parse HEAD)" "$node" "$issues" "$api_tests" "$cmd_tests" "$caller" "$(date -u +%FT%TZ)" "$(cgroup_reading)" >"$out/run.txt"
upload "$out/run.txt"

case $mode in
  cost | negative-control) run_cost ;;
  tests) run_tests_mode ;;
  copy) run_copy ;;
esac
