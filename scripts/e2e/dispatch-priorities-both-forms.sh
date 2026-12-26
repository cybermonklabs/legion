#!/usr/bin/env bash
# c-both-forms: the Dispatch server built at this checkout answers each form of GET
# /api/v1/priorities within 200 ms at p90 on the corpus of production's counts, under each plan
# Postgres gives its statements. It is a build Job's proof, never CI's: it builds the corpus, some
# 780,000 events, into a Postgres of the Job's own, and the bound holds on the machine kind the
# check names.
#
# One Job's run, on one C4D machine kind with its CPU request equal to its limit, beside a
# Postgres sidecar that preloads pg_stat_statements and pg_textsearch:
#
#   MACHINE_KIND=<the node's machine kind> bash scripts/e2e/dispatch-priorities-both-forms.sh \
#     --database-url 'postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable'
#
# and the step that reads three such Jobs' logs, run once the three have run, one after another:
#
#   bash scripts/e2e/dispatch-priorities-both-forms.sh --read <log> <log> <log>
#
# A Job's run takes, in order:
#
#   prerequisites  the database --database-url names is on a loopback host (lib/loopback-dsn.sh's
#                  require_loopback_dsn) and holds no table; its server preloads
#                  pg_stat_statements and pg_textsearch, whose library the migration that creates
#                  the extension needs loaded (20261208053027_pg_textsearch); the URL's role is a
#                  superuser, or the database already holds vector and pg_textsearch, which on
#                  plain PostgreSQL only a superuser creates; the URL names no pool parameter,
#                  since store.Open refuses pool_max_conns and the server's shared pool is fixed at
#                  64 connections (sharedPoolSize, packages/envoy/internal/dispatch/store/pool.go);
#                  the machine kind is MACHINE_KIND, which the Job sets from its node's label, or
#                  else the metadata server's machine type; go, git, curl, psql and python3 are on
#                  PATH.
#   build          envoy-dispatch built at the checkout, stamped with its commit
#                  (-ldflags -X main.buildCommit=<git rev-parse HEAD>, as the image build stamps
#                  it), so each request line it writes carries commit=<that commit>.
#   seed           TestBuildThePrioritiesReadCorpusInto migrates the database, builds the corpus
#                  into it (DISPATCH_PRIORITIES_CORPUS_URL), runs the three fills of
#                  priority_members to done, keeps it, and prints its census, which it holds to
#                  the corpus's counts.
#   settings       pg_stat_statements created in the database, and jit = off set on it
#                  (alter database ... set), as production's Cloud SQL runs, with
#                  pg_stat_statements.track_planning = on, so each statement's row counts its
#                  planning beside its execution.
#   serve-<plan>   plan_cache_mode = force_<plan>_plan set on the database, generic first and
#                  custom second, and the server started on a port held for it (lib/rig.sh's
#                  start_held) with these settings and nothing else of this shell's environment,
#                  each through the environment, so the database's URL and the agent token are in
#                  no process's arguments: DATABASE_URL, which names no pool parameter, so it
#                  reads over its own shared pool, a fresh DISPATCH_AGENT_TOKEN, NATS off, an empty
#                  web app, PATH, and a HOME, XDG directories and TMPDIR under the work directory,
#                  where the server keeps the signing key it makes at its first start; each new
#                  connection takes the database's settings, which a psql session reads back.
#                  It then waits until the record of each boot fill that writes over the corpus
#                  reads done: the three of priority_members, which the seed ran, and
#                  issue_resolved's, which the server's boot runs; and until the boot's
#                  reconciliation of each issue's task counts (docs.RunTaskProgressReconciliation),
#                  which updates issues over the fresh corpus and writes nothing once no count is
#                  drift, leaves no issue's count drift (docs.TaskProgressDrift holds for none).
#   read-<plan>    for each form, full (GET /api/v1/priorities) and summary (?summary=true), with
#                  no project named: 10 warm reads, then pg_stat_statements_reset(), then 200
#                  reads, one at a time, over HTTP with the agent bearer, each sent with
#                  the header "User-Agent: c-both-forms/<run id>/<form>" (".../warm" for a warm
#                  read), where the run id is 16 random hex digits and the plan; then the
#                  database's pg_stat_statements rows. Every read must answer 200. Then the
#                  server's /metrics, which the series check (--series, below) holds to the reads
#                  sent. The server is then stopped, so its log holds every request line.
#   answers-<plan> the first answer of each form, saved as one JSON object {"full": ...,
#                  "summary": ...}, held to the counts the seed was built to answer by
#                  TestThePrioritiesReadCorpusAnswerFileHoldsItsCounts
#                  (DISPATCH_PRIORITIES_ANSWER_FILE).
#   reading-<plan> for each form, the reading (--reading, below) of the server's request lines and
#                  of that form's pg_stat_statements rows.
#
# A reading takes every request line of the server's log (msg="dispatch: request"), and fails the
# run, naming the line, on one that carries no commit or another commit than the one built: so the
# run proves on a real server that the server hands each request line its commit (accesslog.WithCommit,
# packages/envoy/cmd/dispatch/conn_age.go). Of them it takes the lines whose user_agent is
# c-both-forms/<run id>/<form>, which no warm read and no read of the other form or plan carries,
# and needs exactly 200, each GET /api/v1/priorities answered 200. Each read's time is the server's
# own, its elapsed_ms. The p50 and the p90 are the values at ranks ceil(0.5 n) and ceil(0.9 n) of
# those times, sorted. Of the pg_stat_statements rows it takes the statements called exactly once a
# read, the read's own, and db is their execution and planning time over the 200 reads. It prints
#
#   c-both-forms: reading: form=<full|summary> plan=<generic|custom> p50=<ms> p90=<ms> db=<ms> machine=<kind> run=<run id> commit=<commit>
#
# and one `c-both-forms: statement:` line for each statement it took, with its calls, its mean
# execution and planning times and its text, and one `c-both-forms: beside:` line for each
# statement called more often than the reads, which ran beside them and is not in db. The reads
# run on the server's shared pool, not on one connection, and nothing here holds how many
# connections served them: a p90 within 200 ms over the pool is within 200 ms on one connection,
# since more connections only add plan builds and cold caches.
#
# The series check reads envoy_dispatch_priorities_request_duration_seconds_count from the server's
# /metrics once a plan's reads are sent, and passes where api=v1 code=2xx of each form counts the
# plan's 210 reads of that form, warm reads included, and no other api, form or code counts any; it
# prints a `c-both-forms: series:` line for each form and exits 1 naming each count that differs.
# The server process is the plan's own, so its series counts that plan's reads alone. So the run
# proves on a real server that cmd/dispatch times each priorities read under its form
# (accesslog.NewObserver, startup_http.go).
#
# --read passes where the logs hold readings of one machine kind and one commit, each form under
# each plan has three readings, one in each log, of three runs, and the median of its three p90s is
# at most 200 ms; it prints a `c-both-forms: verdict:` line for each form and plan and exits 1
# naming each form and plan that fails, and 0 with `c-both-forms: PASS ...`, which names the
# commit. So one Job's log given three times, or the logs of Jobs of two commits, fail. A line of
# a log is read wherever it holds `c-both-forms: reading:`, so a log with a time prefix on each
# line reads as one without.
#
# --reading FORM PLAN RUN_ID COMMIT MACHINE SERVER_LOG STATEMENTS is a Job's reading step on its own
# files, STATEMENTS being the rows psql prints of pg_stat_statements (calls, total execution ms,
# total planning ms and the text, tab-separated), and --series PLAN METRICS the series check on a
# saved /metrics text: dispatch-priorities-both-forms.test.sh beside this script runs both, and
# --read, on fixture lines.
#
# Its negative control is a scratch copy of the head whose summary statement adds pg_sleep(0.25):
# the three Jobs' readings of the summary then pass 250 ms under both plans, and --read fails,
# naming form=summary under each plan. The series check's is a scratch copy of the head whose
# cmd/dispatch serves its routes with a nil Observer (newHTTPServer, conn_age.go): its first plan's
# series check fails, naming each form's count of 0.
#
# The work directory, under TMPDIR, holds the binary, the logs of the corpus builder, of the
# answers' test and of the server, the saved answers and the pg_stat_statements rows: removed when
# the run passes, and kept but for the binary, its path printed, when it fails.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
check=setup

begin() {
  check=$1
  echo "== $check"
}
note() { echo "   $*"; }
pass() { echo "ok $check"; }
fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}
usage() {
  echo "usage: $0 --database-url <loopback PostgreSQL URL> | --read <log>... | --reading FORM PLAN RUN_ID COMMIT MACHINE SERVER_LOG STATEMENTS | --series PLAN METRICS" >&2
  exit 2
}
# What lib/rig.sh reads of its caller: start_process and await_start log under $evidence/logs.
work=''
evidence=''
timeout_hook=''
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"

# The check's numbers: the timed and the warm reads of each form, the bound on the median p90,
# and the forms and plans in the order a Job reads them.
reads=200
warm_reads=10
bound_ms=200
forms=(full summary)
plans=(generic custom)

# reading FORM PLAN RUN_ID COMMIT MACHINE SERVER_LOG STATEMENTS prints the reading of one form under
# one plan (the header says what it takes and prints), and exits 1 naming what it lacks.
reading() {
  [ $# -eq 7 ] || usage
  python3 - "$reads" "$@" <<'PY'
import re
import sys

reads, form, plan, run_id, commit, machine, log_path, statements_path = sys.argv[1:]
reads = int(reads)
# A field of a line slog's text handler writes: a key, and a value bare or quoted as Go quotes it.
FIELD = re.compile(r'(?:^|\s)([^\s="]+)=("(?:[^"\\]|\\.)*"|[^\s"]*)')


def fail(message):
    print(f"FAIL reading form={form} plan={plan}: {message}", file=sys.stderr)
    sys.exit(1)


def fields(line):
    found = {}
    for key, value in FIELD.findall(line):
        if value.startswith('"'):
            value = re.sub(r'\\(.)', r'\1', value[1:-1])
        found.setdefault(key, value)
    return found


def rank(percent, values):
    """The value at rank ceil(percent/100 n) of values, sorted, in whole numbers alone."""
    return values[(percent * len(values) + 99) // 100 - 1]


agent = f"c-both-forms/{run_id}/{form}"
elapsed = []
with open(log_path, encoding="utf-8", errors="replace") as log:
    for line in log:
        line = line.rstrip("\n")
        attributes = fields(line)
        if attributes.get("msg") != "dispatch: request":
            continue
        if "commit" not in attributes:
            fail(f"a request line carries no commit, where this run's build is stamped commit={commit}: {line}")
        if attributes["commit"] != commit:
            fail(f"a request line carries commit={attributes['commit'] or chr(34) * 2}, where this run's build is stamped commit={commit}: {line}")
        if attributes.get("user_agent") != agent:
            continue
        if attributes.get("method") != "GET" or attributes.get("route") != "/api/v1/priorities" or attributes.get("status") != "200":
            fail(f"a read of user_agent={agent} is no GET /api/v1/priorities answered 200: {line}")
        if not re.fullmatch(r"\d+", attributes.get("elapsed_ms", "")):
            fail(f"a read of user_agent={agent} carries no elapsed_ms in whole milliseconds: {line}")
        elapsed.append(int(attributes["elapsed_ms"]))
if len(elapsed) != reads:
    fail(f"the server's request lines hold {len(elapsed)} reads of user_agent={agent}, want {reads}")
elapsed.sort()

statements, beside = [], []
with open(statements_path, encoding="utf-8", errors="replace") as rows:
    for row in rows:
        row = row.rstrip("\n")
        if not row:
            continue
        parts = row.split("\t", 3)
        if len(parts) != 4:
            fail(f"a row of pg_stat_statements is not calls, execution ms, planning ms and text, tab-separated: {row}")
        calls, executing, planning, text = parts
        if int(calls) == reads:
            statements.append((int(calls), float(executing), float(planning), text))
        elif int(calls) > reads:
            beside.append((int(calls), float(executing), float(planning), text))
if not statements:
    fail(f"pg_stat_statements holds no statement this database ran exactly {reads} times while the form was read, so the database's time of a read is not read")
database_ms = sum(executing + planning for _, executing, planning, _ in statements) / reads

print(f"c-both-forms: reading: form={form} plan={plan} p50={rank(50, elapsed)} p90={rank(90, elapsed)} "
      f"db={database_ms:.2f} machine={machine} run={run_id} commit={commit}")
for kind, taken in (("statement", statements), ("beside", beside)):
    for calls, executing, planning, text in taken:
        print(f"c-both-forms: {kind}: form={form} plan={plan} calls={calls} mean_ms={executing / calls:.3f} "
              f"plan_ms={planning / calls:.3f} query={text[:300]}")
PY
}

# series PLAN METRICS checks the server's /metrics text, saved in METRICS once a plan's reads are
# sent (the header says what it holds), and exits 1 naming each count that differs.
series() {
  [ $# -eq 2 ] || usage
  python3 - "$((warm_reads + reads))" "${forms[*]}" "$@" <<'PY'
import re
import sys

sent, forms, plan, metrics_path = sys.argv[1:]
sent, forms = int(sent), forms.split()
COUNT = re.compile(r'^envoy_dispatch_priorities_request_duration_seconds_count\{([^}]*)\}\s+(\S+)\s*$')
LABEL = re.compile(r'(\w+)="((?:[^"\\]|\\.)*)"')

counted = {}
with open(metrics_path, encoding="utf-8", errors="replace") as metrics:
    for line in metrics:
        match = COUNT.match(line.rstrip("\n"))
        if match is None:
            continue
        labels = dict(LABEL.findall(match.group(1)))
        key = (labels.get("api", ""), labels.get("form", ""), labels.get("code", ""))
        counted[key] = counted.get(key, 0) + int(float(match.group(2)))

problems = []
for form in forms:
    got = counted.pop(("v1", form, "2xx"), 0)
    print(f"c-both-forms: series: plan={plan} api=v1 form={form} code=2xx count={got}")
    if got != sent:
        problems.append(f"/metrics counts {got} reads of api=v1 form={form} code=2xx in envoy_dispatch_priorities_request_duration_seconds, want the {sent} this plan sent")
for (api, form, code), got in sorted(counted.items()):
    if got:
        problems.append(f"/metrics counts {got} reads of api={api} form={form} code={code}, which this plan sent none of")
for problem in problems:
    print(f"FAIL series plan={plan}: {problem}", file=sys.stderr)
sys.exit(1 if problems else 0)
PY
}

# read_logs LOG... prints the verdict over three Jobs' logs (the header says what passes), and exits
# 1 naming each form and plan that fails.
read_logs() {
  [ $# -gt 0 ] || usage
  python3 - "$bound_ms" "${forms[*]}" "${plans[*]}" "$@" <<'PY'
import re
import sys

bound, forms, plans, *logs = sys.argv[1:]
bound, forms, plans = int(bound), forms.split(), plans.split()
READING = re.compile(r"c-both-forms: reading: form=(\S+) plan=(\S+) p50=(\d+) p90=(\d+) db=(\S+) machine=(\S+) "
                     r"run=(\S+) commit=(\S+)\s*$")

problems = []
readings = {(form, plan): [] for form in forms for plan in plans}
for path in logs:
    seen = set()
    try:
        with open(path, encoding="utf-8", errors="replace") as log:
            lines = log.readlines()
    except OSError as error:
        problems.append(f"{path} cannot be read ({error.strerror})")
        continue
    for line in lines:
        match = READING.search(line)
        if match is None:
            continue
        form, plan, _, p90, _, machine, run, commit = match.groups()
        if (form, plan) not in readings:
            problems.append(f"{path} holds a reading of form={form} plan={plan}, a form and plan this check reads none of")
            continue
        if (form, plan) in seen:
            problems.append(f"form={form} plan={plan}: {path} holds two readings of it, where one Job's log holds one")
            continue
        seen.add((form, plan))
        readings[(form, plan)].append((int(p90), machine, path, run, commit))

commits = {}
for got in readings.values():
    for _, _, path, _, commit in got:
        commits.setdefault(commit, set()).add(path)
if len(commits) > 1:
    built = "; ".join(f"{commit} in {', '.join(sorted(paths))}" for commit, paths in sorted(commits.items()))
    problems.append(f"the readings are of {len(commits)} commits, want one: {built}")

for (form, plan), got in readings.items():
    kinds = sorted({machine for _, machine, _, _, _ in got})
    if len(kinds) > 1:
        ran = "; ".join(f"{kind} in {', '.join(path for _, machine, path, _, _ in got if machine == kind)}" for kind in kinds)
        problems.append(f"form={form} plan={plan}: its readings ran on {len(kinds)} machine kinds, want one: {ran}")
    runs = {}
    for _, _, path, run, _ in got:
        runs.setdefault(run, []).append(path)
    for run, paths in sorted(runs.items()):
        if len(paths) > 1:
            problems.append(f"form={form} plan={plan}: {len(paths)} readings are of one run, {run}, in {', '.join(paths)}, where each Job's run is its own")
    if len(got) != 3:
        lacking = [path for path in logs if path not in {path for _, _, path, _, _ in got}]
        problems.append(f"form={form} plan={plan}: {len(got)} readings, want 3, one in each Job's log"
                        + (f"; none in {', '.join(lacking)}" if lacking else ""))
        continue
    p90s = [p90 for p90, _, _, _, _ in got]
    median = sorted(p90s)[1]
    within = median <= bound
    print(f"c-both-forms: verdict: form={form} plan={plan} p90s={','.join(map(str, p90s))} median={median} "
          f"machine={','.join(kinds)}: {'at most' if within else 'over'} {bound} ms")
    if not within:
        problems.append(f"form={form} plan={plan}: the median of its three p90s is {median} ms, over {bound} ms")

if problems:
    for problem in problems:
        print(f"c-both-forms: FAIL: {problem}", file=sys.stderr)
    sys.exit(1)
kind = next(machine for got in readings.values() for _, machine, _, _, _ in got)
print(f"c-both-forms: PASS: three Jobs of commit {next(iter(commits))} on {kind}, each form under each plan at most "
      f"{bound} ms at the median of its p90s")
PY
}

case "${1:-}" in
  --read)
    shift
    read_logs "$@"
    exit 0
    ;;
  --reading)
    shift
    reading "$@"
    exit 0
    ;;
  --series)
    shift
    series "$@"
    exit 0
    ;;
  --database-url)
    [ $# -eq 2 ] || usage
    database_url=$2
    ;;
  --database-url=*)
    [ $# -eq 1 ] || usage
    database_url=${1#--database-url=}
    ;;
  *) usage ;;
esac

# Nothing the run starts inherits a Legion pane's Dispatch, Envoy or NATS, nor a libpq service
# that could name another host than the DSN's own (require_loopback_dsn in lib/loopback-dsn.sh
# says why a caller of the loopback guard clears PGHOSTADDR, PGSERVICE and PGSERVICEFILE).
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
  esac
done

# The server's pid, port and URL, which start_server sets (start_held assigns the port and each
# plan's server_<plan>_pid), and the database's host, which require_loopback_dsn assigns.
server_pid=''
server_generic_pid=''
server_custom_pid=''
server_port=''
server_url=''
db_host=''
# cleanup stops the server and prints the run's last line through lib/run-verdict.sh, which exits
# with rc: the script's own status for EXIT, 128 plus the signal's number for INT and TERM. The
# work directory goes with a pass, and its binary with a failure.
cleanup() {
  local rc=$1
  trap - EXIT INT TERM
  set +e
  stop_pid "$server_pid"
  if [ -n "$work" ]; then
    if run_passed "$rc"; then
      rm -rf "$work"
    else
      rm -f "$work/envoy-dispatch"
    fi
  fi
  run_verdict "$rc" \
    "dispatch priorities both forms e2e: PASS in $((SECONDS - started))s" \
    "dispatch priorities both forms e2e: FAIL at $check after $((SECONDS - started))s${work:+ (logs: $work)}"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

# psql_on ARG... runs psql on the run's database, quietly, stopping at the first error.
psql_on() { psql "$database_url" -X -q -v ON_ERROR_STOP=1 "$@"; }

# set_on_database SETTING VALUE sets SETTING to VALUE for every session that connects to the run's
# database from then on (alter database ... set), the database being the one the URL names.
set_on_database() {
  psql_on -c "do \$\$ begin execute format('alter database %I set $1 = %s', current_database(), '$2'); end \$\$;"
}

# machine_kind prints the node's machine kind: MACHINE_KIND, which the Job sets from its node's
# label, or else the last part of the machine type the metadata server answers.
machine_kind() {
  local type
  if [ -n "${MACHINE_KIND:-}" ]; then
    printf '%s\n' "$MACHINE_KIND"
    return
  fi
  type=$(curl -fsS --max-time 2 -H 'Metadata-Flavor: Google' \
    http://metadata.google.internal/computeMetadata/v1/instance/machine-type 2>/dev/null) || return 1
  printf '%s\n' "${type##*/}"
}

# read_once FORM AGENT OUT sends one read of FORM as the agent bearer, with User-Agent AGENT, writes
# its body to OUT, and fails the check on any answer but 200. The bearer reaches curl on standard
# input, in no command line.
read_once() {
  local form=$1 agent=$2 out=$3 path=/api/v1/priorities status
  [ "$form" = full ] || path='/api/v1/priorities?summary=true'
  status=$(printf 'Authorization: Bearer %s' "$agent_token" |
    curl -sS -o "$out" -w '%{http_code}' --max-time 60 -H @- -A "$agent" "$server_url$path") || status=000
  [ "$status" = 200 ] || fail "GET $path answered $status: $(head -c 300 "$out" 2>/dev/null)"
}

# fills_sql reads whether the record of each boot fill that writes over the corpus reads done (the
# header's serve-<plan> says which): each record is one row.
fills_sql="select bool_and(done) from (
  select done from priority_members_fill union all select done from priority_members_fields_fill
  union all select done from priority_members_order_fill union all select done from issue_resolved_fill) as fills"

# counts_sql reads whether no issue's task count is drift: docs.TaskProgressDrift's predicate, with
# its rule label, which the boot's reconciliation writes counts under until it holds for no issue.
# Where that predicate or label changes and this copy does not, the wait below fails at its bound,
# naming the reconciliation.
counts_sql="select not exists (select 1 from issues i where
  i.tasks_version is distinct from (
    select coalesce(max(v.number), 0) from artifacts a join artifact_versions v on v.artifact_id = a.id
    where a.issue_key = i.key and a.is_primary)
  or not exists (
    select 1 from issue_task_progress_rules r
    where r.issue_key = i.key and r.counted_version = i.tasks_version and r.rule = 'paragraph-task-markers-v1'))"

# fills_done succeeds once fills_sql answers that every record reads done, and counts_done once
# counts_sql answers that no count is drift.
fills_done() { [ "$(psql_on -tAc "$fills_sql")" = t ]; }
counts_done() { [ "$(psql_on -tAc "$counts_sql")" = t ]; }

# start_server PLAN starts the server built at the checkout on a port held for it
# (lib/rig.sh's start_held), with exactly the settings the header names, waits for it to answer
# /healthz, and then for the boot fills over the corpus to read done (fills_done) and the boot's
# reconciliation of task counts to leave none drift (counts_done).
start_server() {
  local name=server_$1
  start_held "$name" server_port DISPATCH_LISTEN_FD \
    --setting PATH="$PATH" \
    --setting HOME="$work/home" \
    --setting XDG_CONFIG_HOME="$work/home/.config" \
    --setting XDG_DATA_HOME="$work/home/.local/share" \
    --setting TMPDIR="$work" \
    --setting DATABASE_URL="$database_url" \
    --setting DISPATCH_AGENT_TOKEN="$agent_token" \
    --setting DISPATCH_NATS_DISABLED=1 \
    --setting DISPATCH_LISTEN_HOST=127.0.0.1 \
    --setting DISPATCH_WEB_DIST="$work/web" \
    -- "$work/envoy-dispatch"
  case $1 in
    generic) server_pid=$server_generic_pid ;;
    custom) server_pid=$server_custom_pid ;;
  esac
  server_url=http://127.0.0.1:$server_port
  await_start "$name" "$server_pid" 300 "the server under the $1 plan to answer /healthz" \
    curl -fsS --max-time 2 "$server_url/healthz"
  await_start "$name" "$server_pid" 1800 "the boot fills over the corpus to read done under the $1 plan" fills_done
  await_start "$name" "$server_pid" 1800 "the boot reconciliation of task counts to leave none drift under the $1 plan" counts_done
}

statements_sql="select calls, round(total_exec_time::numeric, 3), round(total_plan_time::numeric, 3),
       regexp_replace(query, '\\s+', ' ', 'g')
from pg_stat_statements
where dbid = (select oid from pg_database where datname = current_database()) and toplevel
order by total_exec_time desc"

begin prerequisites
[ -n "$database_url" ] || usage
case "$database_url" in
  postgres://* | postgresql://*) ;;
  *) fail "--database-url must be a postgres:// or postgresql:// URL" ;;
esac
if [[ "$database_url" == *\?* ]] && [[ "&${database_url#*\?}" =~ \&pool_[a-z_]*= ]]; then
  fail "--database-url names a pool parameter, which store.Open refuses: the server reads over its own shared pool"
fi
for tool in go git curl psql python3; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
require_loopback_dsn db_host DATABASE_URL "$database_url" "this run builds the corpus into the database and sets its plan mode" ||
  fail "$db_host"
[ "$(psql_on -tAc "select count(*) from pg_tables where schemaname = 'public'")" = 0 ] ||
  fail "the database --database-url names holds tables: the corpus builder migrates an empty database"
preloaded=$(psql_on -tAc 'show shared_preload_libraries') || fail "could not read the database server's shared_preload_libraries"
[[ "$preloaded" == *pg_stat_statements* ]] ||
  fail "the database's server does not preload pg_stat_statements, from which the database's time of a read is read"
[[ "$preloaded" == *pg_textsearch* ]] ||
  fail "the database's server does not preload pg_textsearch, whose library the migration that creates the extension needs loaded (20261208053027_pg_textsearch)"
[ "$(psql_on -tAc "select (select rolsuper from pg_roles where rolname = current_user)
    or (select count(*) = 2 from pg_extension where extname in ('vector', 'pg_textsearch'))")" = t ] ||
  fail "the role --database-url names is no superuser and the database does not hold both vector and pg_textsearch, which the migrations create and on plain PostgreSQL only a superuser can"
machine=$(machine_kind) || fail "MACHINE_KIND is unset and the metadata server answers no machine type: the Job sets MACHINE_KIND from its node's label"
[[ "$machine" =~ ^[A-Za-z0-9._-]+$ ]] || fail "the machine kind '$machine' is no machine type's name"
commit=$(git -C "$root" rev-parse --verify HEAD) || fail "the checkout has no HEAD commit to stamp the build with"
run_base=$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')
agent_token=$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
note "database host $db_host (URL not printed), machine kind $machine, commit $commit, run id $run_base"
pass

begin build
work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-priorities-both-forms.XXXXXXXX")
evidence=$work
mkdir -p "$work/logs" "$work/web" "$work/home"
note "work directory $work"
go -C "$root/packages/envoy" build -ldflags "-X main.buildCommit=$commit" -o "$work/envoy-dispatch" ./cmd/dispatch ||
  fail "this checkout's ./cmd/dispatch did not build"
pass

begin seed
(cd "$root/packages/envoy" && DISPATCH_PRIORITIES_CORPUS_URL="$database_url" \
  go test -count=1 -timeout 90m -run '^TestBuildThePrioritiesReadCorpusInto$' -v ./internal/dispatch/api/) \
  >"$work/logs/corpus.log" 2>&1 || fail "the corpus builder failed; see $work/logs/corpus.log"
missing=$(go_tests_passed "$work/logs/corpus.log" TestBuildThePrioritiesReadCorpusInto) ||
  fail "no --- PASS line for $missing in $work/logs/corpus.log"
note "$(grep -m1 -o 'corpus: .*' "$work/logs/corpus.log" || echo 'the builder printed no census')"
pass

begin settings
psql_on -c 'create extension if not exists pg_stat_statements' >/dev/null ||
  fail "could not create pg_stat_statements in the database"
set_on_database jit off || fail "could not set jit = off on the database"
set_on_database pg_stat_statements.track_planning on ||
  fail "could not set pg_stat_statements.track_planning = on on the database"
pass

for plan in "${plans[@]}"; do
  run_id=$run_base-$plan

  begin "serve-$plan"
  set_on_database plan_cache_mode "force_${plan}_plan" || fail "could not set plan_cache_mode on the database"
  start_server "$plan"
  settings=$(psql_on -tAc 'select current_setting($$plan_cache_mode$$) || $$ $$ || current_setting($$jit$$) || $$ $$ ||
    current_setting($$pg_stat_statements.track_planning$$)')
  [ "$settings" = "force_${plan}_plan off on" ] ||
    fail "a new session of the database reads plan_cache_mode, jit and pg_stat_statements.track_planning as '$settings', want 'force_${plan}_plan off on'"
  note "the server serves $server_url under plan_cache_mode = force_${plan}_plan, jit = off and pg_stat_statements.track_planning = on"
  pass

  begin "read-$plan"
  mkdir -p "$work/$plan"
  for form in "${forms[@]}"; do
    read_once "$form" "c-both-forms/$run_id/warm" "$work/$plan/$form.json"
    for ((i = 1; i < warm_reads; i++)); do
      read_once "$form" "c-both-forms/$run_id/warm" "$work/$plan/warm.out"
    done
    psql_on -tAc 'select pg_stat_statements_reset()' >/dev/null || fail "could not reset pg_stat_statements"
    for ((i = 0; i < reads; i++)); do
      read_once "$form" "c-both-forms/$run_id/$form" "$work/$plan/read.out"
    done
    psql_on -tA -F $'\t' -c "$statements_sql" >"$work/$plan/$form.statements" ||
      fail "could not read pg_stat_statements"
    note "$warm_reads warm reads and $reads reads of form=$form"
  done
  curl -fsS --max-time 10 "$server_url/metrics" >"$work/$plan/metrics.txt" || fail "GET /metrics did not answer 200"
  series "$plan" "$work/$plan/metrics.txt" || fail "/metrics does not count each priorities read the plan sent under its form"
  stop_pid "$server_pid"
  server_pid=''
  pass

  begin "answers-$plan"
  printf '{"full":%s,"summary":%s}\n' "$(cat "$work/$plan/full.json")" "$(cat "$work/$plan/summary.json")" >"$work/$plan/answers.json"
  (cd "$root/packages/envoy" && DISPATCH_PRIORITIES_ANSWER_FILE="$work/$plan/answers.json" \
    go test -count=1 -run '^TestThePrioritiesReadCorpusAnswerFileHoldsItsCounts$' -v ./internal/dispatch/api/) \
    >"$work/logs/answers-$plan.log" 2>&1 || fail "the first answers do not hold the seed's counts; see $work/logs/answers-$plan.log"
  missing=$(go_tests_passed "$work/logs/answers-$plan.log" TestThePrioritiesReadCorpusAnswerFileHoldsItsCounts) ||
    fail "no --- PASS line for $missing in $work/logs/answers-$plan.log"
  note "the first answer of each form holds the seed's counts"
  pass

  begin "reading-$plan"
  for form in "${forms[@]}"; do
    reading "$form" "$plan" "$run_id" "$commit" "$machine" "$work/logs/server_$plan.log" "$work/$plan/$form.statements" ||
      fail "the reading of form=$form plan=$plan failed"
  done
  pass
done
run_end
