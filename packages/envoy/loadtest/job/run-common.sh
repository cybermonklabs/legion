# shellcheck shell=bash
# shellcheck disable=SC2154 # the script that sources this file sets each variable it reads (below)
# run-common.sh: the Job's side that issue-list-run.sh and continuation-run.sh share: the run's
# end, its logs and its bucket, the container's cgroup, the Job's own Postgres and a test's
# verdict. Each script sources it as `. run-common.sh NAME PREFIX [EXCLUDE...]`: NAME is the
# script's own name, which begins each line it prints; PREFIX the prefix of its Job's environment
# (ISSUE_LIST or CONTINUATION); each EXCLUDE a path under $work that logs.tgz leaves out beside the
# data directory and the archives. The script defines stop_started (what the run started and stops
# at its end before its logs are copied), and the functions read its mode, work, out, bucket, src,
# pg_bin and cpus as it sets them.

job_name=$1 env_prefix=$2
logs_exclude=("${@:3}")

note() { printf '%s: %s\n' "$job_name" "$*" >&2; }

finished=false
err_line="" err_cmd=""

# copy_logs: every log the run has written so far (the script's, the stack's and the Job's
# Postgres's) to the run's prefix as logs.tgz, so the run's own words outlive the pod, whose disk
# goes with it. A copy that fails is said and changes nothing else.
copy_logs() {
  [ -n "${bucket:-}" ] && [ -d "${work:-}" ] || return 0
  local dirs=() d excludes=() x
  for d in out root/logs root/pg/log testpg; do [ ! -d "$work/$d" ] || dirs+=("$d"); done
  ((${#dirs[@]} > 0)) || return 0
  for x in "${logs_exclude[@]}"; do excludes+=("--exclude=$x"); done
  # The results already in the bucket (the archives, the gzipped access log) and the data
  # directories stay out.
  if tar -C "$work" --exclude='testpg/data' "${excludes[@]}" --exclude='*.tgz' --exclude='*.gz' -czf "$work/logs.tgz" "${dirs[@]}" 2>/dev/null &&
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

# finish STATUS [WHY]: the run's end: stops what the run started (stop_started), copies the logs,
# and prints the last line, `pass` with STATUS 0, or `fail: WHY` with STATUS 3 (the check ran and
# failed) or 4 (the harness could not run it), and exits STATUS.
finish() {
  local status=$1 why=${2:-}
  finished=true
  stop_started
  copy_logs
  if ((status == 0)); then
    printf '%s: %s pass\n' "$job_name" "$mode"
  else
    printf '%s: %s fail: %s\n' "$job_name" "$mode" "$why"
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
  stop_started
  copy_logs
  printf '%s: %s fail: the run stopped at line %s (%s) with status %s\n' "$job_name" "$mode" "${err_line:-?}" "${err_cmd:-?}" "$rc"
  ((rc >= 128)) || rc=4
  exit "$rc"
}

# set_end_traps: the traps that bring every end of the Job's side through on_exit, a signal's
# among them, and record where a command failed.
set_end_traps() {
  trap 'err_line=$LINENO err_cmd=$BASH_COMMAND' ERR
  trap on_exit EXIT
  # The script is the container's PID 1 (exec bash), which ignores a signal it has no handler for:
  # a Spot reclaim's SIGTERM ends it through on_exit, which copies logs.tgz, with 128 + 15, once the
  # command it is running returns (bash runs a trap between commands).
  trap 'exit 143' TERM INT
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

# cgroup_reading: one line of the container's CPU quota and memory limit and peak as its cgroup
# gives them (v2, else v1, which gVisor serves), beside what the manifest asked for (the Job's
# <env_prefix>_CPU_REQUESTED and <env_prefix>_MEMORY_BYTES), and the size of /dev/shm, where the
# stack's Postgres keeps the dynamic shared memory of its parallel queries.
cgroup_reading() {
  local cpu mem peak c=/sys/fs/cgroup requested=${env_prefix}_CPU_REQUESTED memory=${env_prefix}_MEMORY_BYTES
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
    "$(date -u +%FT%TZ)" "${!requested:-?}" "$cpus" "${!memory:-?}" "$cpu" "$mem" "$peak" \
    "$(nproc)" "$(awk '/^MemTotal:/ { print $2, $3 }' /proc/meminfo)" "$(df -B1 --output=size /dev/shm 2>/dev/null | tail -n 1 | tr -d ' ' || echo -)"
}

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

# $job_name.sh: on 127.0.0.1 alone, no socket path; CI's settings are pg_ctl's -o.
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

# test_verdict LOG TEST: TEST's verdict from its own top-level line of the -test.v output LOG: PASS,
# FAIL or SKIP; SKIP too for a pass when a subtest of it skipped; none when the run printed no
# verdict of it (a panic, a timeout, or no such test).
test_verdict() {
  awk -v t="$2" '
    $1 == "---" && $2 == "SKIP:" && index($3, t "/") == 1 { sub_skip = 1 }
    $1 == "---" && $3 == t { v = $2; sub(/:$/, "", v) }
    END { if (v == "") v = "none"; else if (sub_skip && v == "PASS") v = "SKIP"; print v }' "$1"
}
