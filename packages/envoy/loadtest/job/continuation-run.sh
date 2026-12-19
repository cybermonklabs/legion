#!/usr/bin/env bash
# continuation-run.sh: the heavy checks of dispatch://INFRA-7641 (the continued /api/v2 issue lists)
# in a Kubernetes Job (continuation-job.yaml), which clones the public repository at
# CONTINUATION_COMMIT and runs this script from that tree in one mode; and the render of that Job,
# which its submitter runs. It is INFRA-7548's issue-list-run.sh made for this run.
#
# Modes (the first argument):
#   cost              c-continuation-cost on the seed. stack.sh setup with LOADTEST_DISPATCH_COMMIT
#                     at the head and LOADTEST_PG_BINDIR at the image's PostgreSQL 18, start, and
#                     seed --corpus issue-list-scale with LOADTEST_ISSUE_LIST_ISSUES at
#                     CONTINUATION_ISSUES (178,440: issuelistseed.ProductionAt, production's 25
#                     projects scaled, with no other seed beside it). Then issues_rank_list_order is
#                     built again on the seeded template by its migration's own statement, its size
#                     and the build's time and WAL bytes to rank-index-build.tsv (rank_index_build).
#                     With CONTINUATION_SQL_BEFORE, its SQL file then runs on the seeded template (the
#                     SQL hooks, below). Then
#                     TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServer of cmd/dispatch
#                     at the head, against the Job's own PostgreSQL 18 (an initdb of its own, started
#                     with the settings of CI's Postgres services), beside a base server built from a
#                     git archive of the pinned commit f7f505871338dfc9b4a39771776c6cbdf2920f12
#                     (DISPATCH_BASE_SERVER) and with ISSUE_CONTINUATION_CAPTURE_DIR, so the fixtures
#                     it captures reach the bucket too: the place the tester runs section 10's test
#                     where the issue pod cannot compile it. Then stack.sh reset, which starts
#                     Dispatch on a clone of the seeded template, and loadgen continuation-cost as
#                     person-0's personal agent token from seed-tokens: its preflight (the first
#                     page's total of GET /api/v2/issues?limit=250 exactly CONTINUATION_ISSUES and of
#                     GET /api/v2/projects/P01/issues?limit=250 exactly P01's count by SQL, before any
#                     timing), its wait until the database Dispatch serves is quiet (no other backend
#                     active in pg_stat_activity at 30 reads in a row 1 s apart before the first
#                     timed request, 5 before each later timed phase and each dirty group; all its
#                     waits together within -quiet-wait, 45 minutes by default, past which it ends
#                     with no verdict and the mode with 4), its timed phases at the head's
#                     migrations with autovacuum on and no manual vacuum, each list's first
#                     phase after a reading of relpages and relallvisible of public.issues, one
#                     more first-page group a list (first-issues-dirty10, first-project-dirty10)
#                     once a tenth of issues' heap pages are dirtied with autovacuum off on issues
#                     alone (put back after each group, also when it failed; a share of pages not
#                     all-visible outside 9% to 12% ends the run with 4), the wait of at most 10
#                     minutes for one autovacuum of issues after the last group (its start, its
#                     wait and the pages after it in summary.json; its elapsed time in the
#                     PostgreSQL log, log_autovacuum_min_duration being 0 on issues meanwhile), its
#                     measurements of the server's own executions and its judge over Dispatch's
#                     access log, into cost/ (summary.json, report.md, table-counters.tsv,
#                     pg-stat-wal.tsv, sizes.tsv), which reaches the bucket within a minute of
#                     each write. Then the run's updates of issues on dispatch and how many of them
#                     were heap-only, to issues-updates.tsv (issues_updates). With
#                     CONTINUATION_SQL_AFTER, its SQL file then runs on dispatch (the SQL hooks,
#                     below), before the verdict.
#   negative-control  the same as cost, its SQL hooks among it, without the built-server test, after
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
#                     verdict names the last page of the largest list reading 714 key rows where the
#                     second page reads 2, while its latency groups are judged as any run's.
#   tests             the internal/dispatch/api test binary and the cmd/dispatch test binary built at
#                     the head, each run against the Job's own PostgreSQL 18 with the tests that
#                     CONTINUATION_API_TESTS and CONTINUATION_CMD_TESTS name (space-separated names,
#                     one -test.run expression a package), the cmd/dispatch run with
#                     DISPATCH_BASE_SERVER at the pinned base's server, as issue-list-run.sh's
#                     check-stream runs a test binary: so tests too heavy for the issue pod run here.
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
# SKIP or no verdict, a SQL hook's file the run could not copy or whose statement failed). The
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
#   CONTINUATION_WORK        default /scratch, the build scratch claim
#   CONTINUATION_TEST_TIMEOUT  each test run's timeout, default 2h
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
hex40='^[0-9a-f]{40}$'
# A gs:// URI of one object: the bucket, then the object's path of one part or more; no spaces.
gs_object='^gs://[a-z0-9][a-z0-9._-]*[a-z0-9](/[A-Za-z0-9._-]+)+$'
pg_bin=/usr/lib/postgresql/18/bin
# How long each start of Dispatch waits for its /healthz (setup_stack): the boot of the reset's
# copy of the 178,440-issue seed states the rows SQL wrote before it listens, [placeholder] 30 min
# at most, since no run has timed it (negative-control-4's waited out stack.sh's 120 s).
continuation_healthz=1800
# The base of the built-server test's base server: this branch's base on the INFRA-7548 branch,
# which declares no continuation (plan section 17's capture command pins it).
base_commit=f7f505871338dfc9b4a39771776c6cbdf2920f12
built_test=TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServer
test_name='^Test[A-Za-z0-9_]+$'
api_rel=packages/envoy/internal/dispatch/api
cmd_rel=packages/envoy/cmd/dispatch

usage() { awk 'NR == 1 { next } /^#/ { sub(/^# ?/, ""); print; next } { exit }' "${BASH_SOURCE[0]}"; }
note() { printf 'continuation-run: %s\n' "$*" >&2; }

# ---- render: the submitter's side ---------------------------------------------------------------

# render_mode MODE: the mode's compute class, deadline and size, which render fills the manifest
# with. No run of these kinds has been measured, so each number is [placeholder], with the figures
# it was estimated from; a figure measured elsewhere is [measured], with where it was read
# (references/sizing.md).
render_mode() {
  case $1 in
    cost | negative-control)
      # class: the on-demand class: the run cannot resume, and one rerun from scratch would cost
      # its whole run (references/sizing.md, "Which class").
      # deadline: about 4 h at most: the builds (envoy-dispatch, the listener, loadgen,
      # nats-server; about 10 min in INFRA-7548's load runs); the seed of 178,440 issues by SQL with
      # seed-finish's vacuum analyze, [measured] 4,372 s in run negative-control-1 and 6,288 s in
      # negative-control-4, whose events also keep issue_last_event; for cost the base server's
      # build and the built-server test (about 50 s once compiled in the issue pod); the reset's copy
      # of the template and the boot of Dispatch on it, at most continuation_healthz (30 min);
      # continuation-cost's waits for a quiet database, at most -quiet-wait (45 min) in all; the two
      # dirty first-page groups (an update of a tenth of issues' pages, an analyze, a wait and 200
      # first pages each) and the wait of at most 10 minutes for one autovacuum of issues; the
      # timed phases: 400 first pages and the largest list's 200 in the one board order, each
      # writing up to 714 key rows, [measured] at up to about 1.8 s in negative-control-1, 400 later
      # pages and two walks of up to 714 pages per list; and
      # four windows of up to three tries, each up to a minute's wait for a pass and 22 s or more
      # of settled readings. 5 h holds that, under the class's 43,200 s.
      # cpu: a timed run, whose CPU request equals its limit (references/timing.md), as INFRA-7548's
      # load mode, whose 16 it takes: Postgres, NATS, the listener, Dispatch and loadgen share the
      # pod, and loadgen sends one request at a time. render also gives the pod template the label
      # theorem.dev/cpu-qos "guaranteed" and deletes its runtimeClassName.
      # memory: [placeholder] INFRA-7548's load mode's 32 GiB: Postgres's 1 GB of shared buffers,
      # the seed's one transaction of 178,440 issues and their events, the page cache of the corpus
      # and of the continuation tables, and the Go builds.
      class=default deadline=18000 cpu_request=16 cpu_limit=16 memory=32Gi
      ;;
    copy)
      # class, cpu and memory: as cost, a timed run on the same builds; the database is the copy's.
      # deadline: [placeholder] as cost without the seed, with the head's migrations on the copy and
      # its largest list of up to about 178,000 issues read by the same phases: 4 h.
      class=default deadline=14400 cpu_request=16 cpu_limit=16 memory=32Gi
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
      # ([measured] killed near the issue pod's 8 GiB limit without -N -l; about 2.5 GiB with them),
      # the tests' servers and Postgres with gVisor's page cache.
      class=spot deadline=14400 cpu_request=4 cpu_limit=8 memory=16Gi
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
# (references/timing.md); tests keeps gVisor. For copy it sets the namespace dispatch-scratch and
# adds the container's CONTINUATION_DATABASE_URL from the copy's Secret by name and key. The
# container's own script names its variables without braces, so the render leaves it alone; a
# ${NAME} left in the printed Job is refused. The SQL hooks (CONTINUATION_SQL_BEFORE,
# CONTINUATION_SQL_AFTER) reach the container's env as given, empty where unset; render refuses a
# hook that is not a gs:// URI of one object, and either hook for tests and copy.
render() {
  local mode=${1:-} class deadline cpu_request cpu_limit memory session title rendered issues="" api="" cmd="" caller="" sql_before="" sql_after="" hook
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
    OMP_SESSION_ID=$session OMP_SESSION_TITLE=$title CONTINUATION_MODE=$mode CONTINUATION_CLASS=$class \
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

finished=false
err_line="" err_cmd=""

# copy_logs: every log the run has written so far (this script's, the stack's and the Job's
# Postgres's) to the run's prefix as logs.tgz, so the run's own words outlive the pod, whose disk
# goes with it. A copy that fails is said and changes nothing else.
copy_logs() {
  [ -n "${bucket:-}" ] && [ -d "${work:-}" ] || return 0
  local dirs=() d
  for d in out root/logs root/pg/log testpg; do [ ! -d "$work/$d" ] || dirs+=("$d"); done
  ((${#dirs[@]} > 0)) || return 0
  # The results already in the bucket (the archives, the gzipped access log) and the data
  # directories stay out.
  if tar -C "$work" --exclude='testpg/data' --exclude='*.tgz' --exclude='*.gz' -czf "$work/logs.tgz" "${dirs[@]}" 2>/dev/null &&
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

# finish STATUS [WHY]: the run's end: stops what it started, copies the logs, and prints the last
# line, `pass` with STATUS 0, or `fail: WHY` with STATUS 3 (the check ran and failed) or 4 (the
# harness could not run it), and exits STATUS.
finish() {
  local status=$1 why=${2:-}
  finished=true
  stop_syncer
  stop_own_dispatch
  stop_test_pg
  copy_logs
  if ((status == 0)); then
    printf 'continuation-run: %s pass\n' "$mode"
  else
    printf 'continuation-run: %s fail: %s\n' "$mode" "$why"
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
  stop_syncer
  stop_own_dispatch
  stop_test_pg
  copy_logs
  printf 'continuation-run: %s fail: the run stopped at line %s (%s) with status %s\n' "$mode" "${err_line:-?}" "${err_cmd:-?}" "$rc"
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

# cgroup_reading: one line of the container's CPU quota and memory limit and peak as its cgroup
# gives them (v2, else v1, which gVisor serves), beside what the manifest asked for.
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
  printf 'at=%s cpu_requested=%s cpu_limit=%s memory_limit_bytes=%s cgroup_cpu="%s" cgroup_memory_limit=%s cgroup_memory_peak=%s nproc=%s mem_total="%s"\n' \
    "$(date -u +%FT%TZ)" "${CONTINUATION_CPU_REQUESTED:-?}" "$cpus" "${CONTINUATION_MEMORY_BYTES:-?}" "$cpu" "$mem" "$peak" \
    "$(nproc)" "$(awk '/^MemTotal:/ { print $2, $3 }' /proc/meminfo)"
}

# ---- tests: the Job's own Postgres, the base server, test binaries, verdicts --------------------

test_pg_port=5432

# start_test_pg: the Job's own PostgreSQL 18, an initdb of its own on 127.0.0.1 alone, started with
# the settings every CI Postgres service starts with: the command line that
# .github/scripts/postgres-service-settings.sh --command prints, whose -c words reach the server
# through pg_ctl -o. It sets test_db, the DISPATCH_TEST_DATABASE_URL of every test run, and records
# the server's version, its extensions and its command line's settings. Dispatch's migrations
# create vector, so a server without pgvector is refused.
start_test_pg() {
  local version extensions settings ci=$src/.github/scripts/postgres-service-settings.sh options
  options=$(bash "$ci" --command) || fail "$ci --command printed no command line"
  [[ $options == "postgres -c "* ]] || fail "$ci --command printed '$options', not a postgres command line"
  options=${options#postgres }
  test_pgdata=$work/testpg/data
  mkdir -p -- "$work/testpg"
  "$pg_bin/initdb" -D "$test_pgdata" -U postgres --auth=trust -E UTF8 --locale=C >"$work/testpg/initdb.log" 2>&1 ||
    fail "initdb of the Job's Postgres failed (testpg/initdb.log)"
  cat >>"$test_pgdata/postgresql.conf" <<EOF

# continuation-run.sh: on 127.0.0.1 alone, no socket path; CI's settings are pg_ctl's -o.
listen_addresses = '127.0.0.1'
port = $test_pg_port
unix_socket_directories = ''
EOF
  "$pg_bin/pg_ctl" -D "$test_pgdata" -o "$options" -l "$work/testpg/postgres.log" -w -t 120 start >/dev/null ||
    fail "the Job's Postgres did not start (testpg/postgres.log)"
  test_db="postgres://postgres@127.0.0.1:$test_pg_port/postgres?sslmode=disable"
  version=$("$pg_bin/psql" -X -At -d "$test_db" -c 'select version()') || fail "the Job's Postgres answers no select version()"
  [[ $version == "PostgreSQL 18"* ]] || fail "the Job's Postgres is '$version', not PostgreSQL 18"
  extensions=$("$pg_bin/psql" -X -At -d "$test_db" -c "select name || ' ' || default_version from pg_available_extensions where name in ('vector', 'btree_gin', 'pg_stat_statements') order by name") ||
    fail "the Job's Postgres lists no extensions"
  grep -q '^vector ' <<<"$extensions" || fail "the Job's Postgres has no pgvector (vector), which Dispatch's migrations create"
  settings=$("$pg_bin/psql" -X -At -d "$test_db" -c "select string_agg(name || '=' || setting, ' ' order by name) from pg_settings where source = 'command line'") ||
    fail "the Job's Postgres lists no settings"
  printf "version: %s\navailable extensions:\n%s\nstarted with: pg_ctl -o '%s' (.github/scripts/postgres-service-settings.sh --command)\nsettings from its command line: %s\n" \
    "$version" "  ${extensions//$'\n'/$'\n  '}" "$options" "$settings" >"$out/testpg.txt"
  upload "$out/testpg.txt"
}

# build_base_server: the base server of the built-server test, from a git archive of the pinned base
# commit's packages/envoy, stamped with that commit (plan section 17's capture command), into
# base_server, with the base, its sha256 and the build's log in the bucket.
build_base_server() {
  local tree=$work/base-tree
  fetch_commit "$base_commit"
  rm -rf -- "$tree"
  mkdir -p -- "$tree"
  git -C "$src" archive "$base_commit" packages/envoy | tar -x -C "$tree" || fail "could not export packages/envoy at $base_commit"
  base_server=$tree/envoy-dispatch
  logged base-build env GOWORK=off go -C "$tree/packages/envoy" build -ldflags "-X main.buildCommit=$base_commit" -o "$base_server" ./cmd/dispatch ||
    fail "the base server did not build at $base_commit (base-build.log)"
  printf 'base=%s\nbase_server_sha256=%s\n' "$base_commit" "$(sha256sum "$base_server" | awk '{ print $1 }')" >"$out/base-server.txt"
  upload "$out/base-server.txt" "$out/base-build.log"
}

# run_tests BIN DIR NAME TEST...: TEST... in one run of the test binary BIN, from the package
# directory DIR, against the Job's Postgres, with DISPATCH_BASE_SERVER at the base server where one
# was built; its -test.v output to $out/NAME.test.log and the bucket, and each test's verdict to
# $verdicts as "NAME<TAB>TEST<TAB>VERDICT".
run_tests() {
  local bin=$1 dir=$2 name=$3 re t rc=0
  shift 3
  re="^($(
    IFS='|'
    echo "$*"
  ))\$"
  note "$name: $*"
  (cd -- "$dir" && DISPATCH_TEST_DATABASE_URL=$test_db DISPATCH_BASE_SERVER=${base_server:-} \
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
    build_base_server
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
  build_base_server
  mkdir -p -- "$out/continuation-fixtures"
  (cd -- "$src/packages/envoy" && DISPATCH_BASE_SERVER=$base_server DISPATCH_TEST_DATABASE_URL=$test_db \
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
# end; its output in $out/cost.log. It sets cost_rc to its status.
measure_cost() {
  local url=$1 pgfile=$2 tokenfile=$3 caller=$4 log=$5
  shift 5
  mkdir -p -- "$out/cost"
  sync_outputs "$out/cost" "$bucket/cost" &
  syncer=$!
  cost_rc=0
  logged cost "$lt/stack.sh" loadgen continuation-cost -url "$url" -pg-file "$pgfile" -token-file "$tokenfile" \
    -caller "$caller" -log "$log" -out "$out/cost" "$@" || cost_rc=$?
  stop_syncer
  gcloud storage rsync --quiet "$out/cost" "$bucket/cost" >/dev/null || fail "could not copy $out/cost to $bucket/cost"
  gzip -1 -c "$log" >"$out/dispatch.log.gz"
  upload "$out/cost.log" "$out/dispatch.log.gz"
  [ ! -f "$out/cost/report.md" ] || {
    printf '\n========== the report ==========\n' >&2
    cat -- "$out/cost/report.md" >&2
  }
}

# cost_verdict [WHY...]: the end of a mode that measured: 3 with the judge's failure, or with each
# WHY (a failed test) beside a passing judge; 4 where continuation-cost gave no verdict, naming its
# last words; else a pass.
cost_verdict() {
  local judge why
  judge=$(grep -E '^continuation-judge: (PASS|FAIL)' "$out/cost.log" | tail -n 1 || true)
  if [ -z "$judge" ]; then
    fail "loadgen continuation-cost exited $cost_rc and gave no verdict: $(grep -v '^[[:space:]]*$' "$out/cost.log" | tail -n 1) (cost.log)"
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
# listens, and that took longer than stack.sh's default of 120 s in run negative-control-4.
setup_stack() {
  local built dirty want_dirty=false
  export LOADTEST_ROOT=$work/root LOADTEST_SRC=$src LOADTEST_PG_BINDIR=$pg_bin LOADTEST_GOMAXPROCS=$cpus
  export LOADTEST_DISPATCH_HEALTHZ_SECONDS=$continuation_healthz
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
  logged setup "$lt/stack.sh" setup || fail "stack.sh setup failed (setup.log)"
  built=$(jq -r '.dispatch_commit // ""' "$LOADTEST_ROOT/bin/envoy-dispatch.json")
  # `// ""` would read false as absent, so the value is read as its JSON text: true, false or null.
  dirty=$(jq -r '.build_dirty | tostring' "$LOADTEST_ROOT/bin/envoy-dispatch.json")
  [ "$built" = "$head_commit" ] || fail "stack.sh built Dispatch at '$built', not $head_commit (bin/envoy-dispatch.json)"
  [ "$dirty" = "$want_dirty" ] || fail "stack.sh built Dispatch with build_dirty $dirty, not $want_dirty (bin/envoy-dispatch.json)"
  cp -- "$LOADTEST_ROOT/bin/envoy-dispatch.json" "$out/envoy-dispatch.json"
  upload "$out/setup.log" "$out/envoy-dispatch.json"
}

# run_cost: cost and negative-control (the header says each step).
run_cost() {
  local pg_port dispatch_port pgfile=$work/secrets/pg-url tokenfile=$work/secrets/token
  fetch_sql_hooks
  [ "$mode" != negative-control ] || apply_negative_control
  setup_stack
  logged start "$lt/stack.sh" start || fail "stack.sh start failed (start.log)"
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
  pg_port=$(jq -er .ports.postgres "$stack_json") || fail "stack.json records no Postgres port"
  # dispatch_seed: the template stack.sh seed leaves and stack.sh reset copies to dispatch.
  rank_index_build "$pg_port"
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
  dispatch_port=$(jq -er .ports.dispatch "$stack_json") || fail "stack.json records no Dispatch port"
  mkdir -p -- "$work/secrets"
  printf 'postgres://postgres@127.0.0.1:%s/dispatch?sslmode=disable\n' "$pg_port" >"$pgfile"
  jq -er '."person-0"' "$LOADTEST_ROOT/tokens.json" >"$tokenfile" 2>/dev/null || fail "the people's tokens hold none of person-0 ($LOADTEST_ROOT/tokens.json)"
  cgroup_reading >"$out/cgroup-start.txt"
  measure_cost "http://127.0.0.1:$dispatch_port" "$pgfile" "$tokenfile" person-0 "$out/dispatch.log" -project P01 -expect-total "$issues"
  cgroup_reading >"$out/cgroup-end.txt"
  upload "$out/cgroup-start.txt" "$out/cgroup-end.txt"
  issues_updates "$pg_port"
  # dispatch: the database the timed phases ran on, quiet now, holding the run's continuations.
  run_sql_hook after "$pg_port" dispatch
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

trap 'err_line=$LINENO err_cmd=$BASH_COMMAND' ERR
trap on_exit EXIT
# The script is the container's PID 1 (exec bash), which ignores a signal it has no handler for: a
# Spot reclaim's SIGTERM ends it through on_exit, which copies logs.tgz, with 128 + 15, once the
# command it is running returns (bash runs a trap between commands).
trap 'exit 143' TERM INT

head_commit=${CONTINUATION_COMMIT:-}
run=${CONTINUATION_RUN:-}
issues=${CONTINUATION_ISSUES:-}
api_tests=${CONTINUATION_API_TESTS:-}
cmd_tests=${CONTINUATION_CMD_TESTS:-}
sql_before=${CONTINUATION_SQL_BEFORE:-}
sql_after=${CONTINUATION_SQL_AFTER:-}
caller=${CONTINUATION_COPY_CALLER:-}
cpus=${CONTINUATION_CPUS:-}
work=${CONTINUATION_WORK:-/scratch}
test_timeout=${CONTINUATION_TEST_TIMEOUT:-2h}
syncer="" own_dispatch="" base_server="" built_verdict="" cost_rc=0 lt="" stack_json=""

# Everything the run writes is on the claim: Go's caches, the stack's root, the trees, the Job's
# Postgres and gcloud's configuration, so nothing fills the node's disk or the container's own.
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

note "run $run: $mode at $head_commit, $cpus CPUs, results to $bucket"
printf 'run=%s\nmode=%s\nhead_commit=%s\ncloned_head=%s\nissues=%s\napi_tests=%s\ncmd_tests=%s\ncopy_caller=%s\nstarted=%s\n%s\n' \
  "$run" "$mode" "$head_commit" "$(git -C "$src" rev-parse HEAD)" "$issues" "$api_tests" "$cmd_tests" "$caller" "$(date -u +%FT%TZ)" "$(cgroup_reading)" >"$out/run.txt"
upload "$out/run.txt"

case $mode in
  cost | negative-control) run_cost ;;
  tests) run_tests_mode ;;
  copy) run_copy ;;
esac
