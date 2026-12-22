#!/usr/bin/env bash
# Capture the failed synthetic D7 run after Dispatch and its load writers stop.
# Read the runner's local URI from the environment. Do not put it in argv or the artifacts.
set -euo pipefail
set +o posix # bash ulimit -f uses KiB outside POSIX mode.

out=${1:?artifact directory}/d7-replay
db=${2:?synthetic database name}
original_rc=${3:?original repair.sh exit code}
mkdir "$out"
umask 077
state() {
  printf 'state\t%s\nreason\t%s\noriginal_exit\t%s\nat_utc\t%s\n' "$1" "$2" "$original_rc" "$(date -u +%FT%T.%NZ)" > "$out/status.tmp"
  mv "$out/status.tmp" "$out/status.tsv"
  printf 'D7 replay snapshot: %s (%s); original exit %s\n' "$1" "$2" "$original_rc"
}
abort() { state "$1" "$2"; exit 1; }
state started capture-started
[[ $db =~ ^ci_repair_[0-9]+$ && $original_rc =~ ^[1-9][0-9]*$ ]] || abort missing not-a-failed-synthetic-run
for cmd in psql pg_dump pg_restore timeout python3; do
  command -v "$cmd" > /dev/null || abort missing "$cmd-not-installed"
done
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
source "$here/d7-replay-libpq.sh"
d7_replay_libpq "$db" || abort missing invalid-synthetic-database-uri
unset D7_REPLAY_PG_URL
# The allowlist contains the frontier's facts, receipt/position evidence and replay state.
# It excludes all account, token, and application data. Match every named relation strictly.
tables=(ci_check_runs ci_check_suites ci_workflow_runs ci_workflow_jobs ci_commit_statuses
  pull_request_heads pull_request_former_heads ci_receipt_debts applied_deliveries ci_event_held
  ci_event_positions ci_event_gaps ci_event_gaps_id_seq ci_event_parked ci_lane_controls ci_lane_covers
  ci_repair_dirty ci_repair_dirty_id_seq ci_repair_frontier ci_repair_frontier_id_seq
  ci_repair_frontier_refreshed ci_repair_frontier_waits)
for i in "${!tables[@]}"; do tables[$i]="--table=public.${tables[$i]}"; done

# Export one committed snapshot for the metadata and both archives. It is the terminal
# replay cohort, not the historical MVCC snapshot of a transaction that already rolled back.
coproc SOURCE_SNAPSHOT { exec timeout -k 5s 12m psql -XqAt -v ON_ERROR_STOP=1 2>/dev/null; }
holder=${SOURCE_SNAPSHOT_PID:-}
[[ -n $holder ]] || abort missing could-not-start-exporter
finish() {
  kill "$holder" 2>/dev/null || :
  wait "$holder" 2>/dev/null || :
  rm -f -- "$out/schema.dump.part" "$out/facts.dump.part" "$out/cohort.json.part"
}
trap finish EXIT
snapshot_in=${SOURCE_SNAPSHOT[1]:-}
snapshot_out=${SOURCE_SNAPSHOT[0]:-}
[[ -n $snapshot_in && -n $snapshot_out ]] || abort missing exporter-pipes-closed
printf 'begin isolation level repeatable read read only;\nselect pg_export_snapshot();\n' >&"$snapshot_in" ||
  abort missing could-not-start-exporter
snapshot_rc=0
read -r -t 30 snapshot <&"$snapshot_out" || snapshot_rc=$?
if ((snapshot_rc > 128)); then abort timeout snapshot-export; fi
((snapshot_rc == 0)) || abort missing no-exported-snapshot
[[ $snapshot =~ ^[a-fA-F0-9-]+$ ]] || abort missing invalid-exported-snapshot

meta_rc=0
timeout -k 5s 60s psql -XqAt -v ON_ERROR_STOP=1 -v snap="$snapshot" -v db="$db" > "$out/cohort.json.part" 2>/dev/null <<'SQL' || meta_rc=$?
begin isolation level repeatable read read only;
set transaction snapshot :'snap';
set local timezone = 'UTC';
-- Refuse anything but the expected isolated database; foreign servers and subscriptions
-- can carry connection settings in schema, so refuse those too before calling pg_dump.
select (current_database() = :'db' and not exists (select from pg_foreign_server)
  and not exists (select from pg_subscription where subdbid = (select oid from pg_database where datname = current_database()))) as safe \gset
\if :safe
with picked as materialized (select id, repo_lower, head_sha from ci_repair_dirty order by id limit 200000)
select json_build_object(
  'clock_utc', clock_timestamp(), 'transaction_started_at', transaction_timestamp(),
  'server_version', current_setting('server_version'), 'database_bytes', pg_database_size(current_database()),
  'mark_limit', 200000, 'picked_marks', (select count(*) from picked),
  'picked_distinct_heads', (select count(distinct (repo_lower, head_sha)) from picked),
  'first_mark_id', (select min(id) from picked), 'last_mark_id', (select max(id) from picked),
  'stored_waits', (select row_to_json(wait_config) from ci_repair_frontier_waits wait_config),
  'snapshot_scope', 'terminal committed rows, not the canceled pass transaction');
\endif
commit;
SQL
case $meta_rc in
  0) ;;
  124|137) abort timeout cohort-metadata ;;
  *) abort missing cohort-metadata-query-failed ;;
esac
database_bytes=$(jq -er '.database_bytes | select(type == "number" and . > 0)' "$out/cohort.json.part") ||
  abort missing no-safe-cohort-metadata
mv "$out/cohort.json.part" "$out/cohort.json"

# Limit the archive against measured database storage, eight GiB, and half the
# free work disk after a 1 GiB reserve. The runner packs the archive again at Job end.
free_bytes=$(df -B1 --output=avail "$out" | tail -1) || abort missing could-not-measure-artifact-space
cap_kib=$(((free_bytes - 1073741824) / 2048))
size_kib=$(((database_bytes + 67108864) / 1024))
if ((cap_kib > size_kib)); then cap_kib=$size_kib; fi
if ((cap_kib > 8388608)); then cap_kib=8388608; fi
printf 'database_bytes\t%s\nwork_free_bytes\t%s\nmax_dump_bytes\t%s\n' "$database_bytes" "$free_bytes" "$((cap_kib * 1024))" > "$out/bounds.tsv"
((cap_kib > 0)) || abort missing insufficient-artifact-space

# These are all run-owned artifacts; no raw flags or environment are exported.
root=${out%/d7-replay}
(
  cd "$root"
  sha256sum seed.json dispatch-revision.txt listener-revision.txt
) > "$out/run-inputs.sha256" || abort missing seed-or-revision-evidence
printf '%s\n' \
  'Rig invocation: bash packages/envoy/loadtest/cievents/repair.sh --d7-bench' \
  'Pins: ../dispatch-revision.txt, ../listener-revision.txt; seed inputs: ../seed.json.' \
  'Effective workload flags: ../d7bench/frontier-dispatch.json (if the simulator wrote its report).' \
  'Pass clock/deadline evidence: ../dispatch-frontier.log and ../phases.tsv.' \
  'Restore to an EMPTY synthetic database with the recorded PostgreSQL version and extensions:' \
  '  sha256sum -c dumps.sha256' \
  '  pg_restore --exit-on-error --no-owner --no-privileges --section=pre-data -d "$REPLAY_DB" schema.dump' \
  '  pg_restore --exit-on-error --no-owner --no-privileges -d "$REPLAY_DB" facts.dump' \
  '  pg_restore --exit-on-error --no-owner --no-privileges --section=post-data -d "$REPLAY_DB" schema.dump' \
  '  psql -X -v ON_ERROR_STOP=1 "$REPLAY_DB" -c ANALYZE' \
  'Profile in REPEATABLE READ: call ci_repair_frontier_configure with the pinned Dispatch waits,' \
  'then ci_repair_frontier_refresh(200000, pass_clock); ROLLBACK between trials.' \
  'Use the failed pass clock from its logged pass ID (Unix nanoseconds), or the explicit terminal' \
  'capture clock in cohort.json for terminal replay. The waits row may be absent after rollback;' \
  'in that case take defaults from the pinned Dispatch source. Restore rebuilds planner statistics;' \
  'it does not preserve the original heap layout, MVCC snapshot, or concurrent writer timing.' > "$out/replay.txt"

archive() {
  local name=$1 limit=$2 seconds=$3 rc=0
  shift 3
  (
    ulimit -f "$limit" || exit 125
    exec timeout -k 5s "${seconds}s" pg_dump --format=custom --compress=1 --snapshot="$snapshot" \
      --no-owner --no-privileges --no-security-labels --no-subscriptions -B \
      --file="$out/$name.dump.part" "$@"
  ) >/dev/null 2>&1 || rc=$?
  case $rc in
    0) ;;
    124|137) abort timeout "$name-dump" ;;
    153) abort missing "$name-dump-size-cap" ;;
    *) abort missing "$name-dump-failed-$rc" ;;
  esac
  [[ -s $out/$name.dump.part ]] || abort missing "$name-dump-empty"
  timeout -k 5s 20s pg_restore --list "$out/$name.dump.part" >/dev/null 2>&1 || rc=$?
  case $rc in
    0) ;;
    124|137) abort timeout "$name-archive-list" ;;
    *) abort missing "$name-dump-not-readable" ;;
  esac
}
archive schema "$cap_kib" 60 --schema-only
schema_bytes=$(stat -c %s "$out/schema.dump.part")
remaining_kib=$((cap_kib - ((schema_bytes + 1023) / 1024)))
((remaining_kib > 0)) || abort missing schema-exhausted-size-cap
archive facts "$remaining_kib" 540 --data-only --strict-names "${tables[@]}"
mv "$out/schema.dump.part" "$out/schema.dump"
mv "$out/facts.dump.part" "$out/facts.dump"
(cd "$out" && sha256sum schema.dump facts.dump > dumps.sha256) || abort missing dump-checksums
state complete both-archives-readable
