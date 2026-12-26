# kept-stats.sh (after the script's q, say and fail): the work of main's ask kept count worker
# (cybermonklabs/legion#10660, refs/kept_counts_worker.go), which runs in every server process, base
# and head alike, read beside a timed window. kept_begin <label> <db> and kept_end <label> <db> bound
# the window; kept_end prints, for db alone:
#   - each of the worker's statements that ran in the window, from pg_stat_statements read at both
#     ends (track = top, so a trigger's own statements are the write's, not listed here): its calls,
#     total and mean time and its text;
#   - every transaction of the worker's that was open while the window ran, from pg_stat_activity read
#     every 200 ms on one connection (psql's \watch), so the reader adds no connection per sample.
# A statement is the worker's where its text, blanks folded, starts as one of the statements the
# worker sends at cybermonklabs/legion f98ad18b and ccd91893 (refs/kept_counts_worker.go and
# kept_counts.go, the same at both): its setting, its locks, its read and delete of the pending rows
# and its expansion of them, its epoch,
# its read of the marks, its fill reads, its count, key and store statements, its delete of the
# marks, its storage read (the one that reads backlink_count_epochs) and its notify. Each form takes
# the normalized text pg_stat_statements keeps ($n for a constant) and the raw text pg_stat_activity
# shows. The worker's notify, select pg_notify($1, ''), is the one form another sender could share.
# Lines start <P>-KEPT-WORK.
KEPT_STATEMENT_RX='^ ?(set local dispatch\.backlink_counts_worker'\
'|select pg_try_advisory_xact_lock\(hashtext\((\$1|'"'"'backlink_counts'"'"')\), (\$2|0)\) ?$'\
'|select id, kind, key from backlink_pending order by id limit '\
'|with pending_taken \(kind, key\) as \( select \* from unnest\('\
'|update backlink_count_epochs set epoch'\
'|delete from backlink_pending where id = any\('\
'|select m\.target_id from \( select distinct target_id from backlink_marks '\
'|select a\.id::text from asks a where not exists \( select (\$[0-9]+|1) from backlink_counts c '\
'|insert into backlink_counts \(target_kind, target_id, definition, storage, count, keys, deltas, counted_at\)'\
'|delete from backlink_marks where target_kind = (\$1|'"'"'ask'"'"') and target_id = any\('\
'|with targets \(to_kind, to_id\) as \( select '\
'|select coalesce\(sum\(n\), (\$[0-9]+|0)\) from \('\
'|select coalesce\(\(.* from backlink_count_epochs epochs'\
'|select pg_notify\(\$1, ('"''"'|\$2)\) ?$)'
KEPT_SAMPLE_MS=${KEPT_SAMPLE_MS:-200}

kept_psql() { psql -X -q -tA -h 127.0.0.1 ${PGPORT_OWN:+-p "$PGPORT_OWN"} -U postgres "$@"; }

# kept_snapshot <db> <file>: the worker's statements in db so far, one per line:
# queryid|calls|total_ms|text.
kept_snapshot() {
  kept_psql -d postgres -c "select s.queryid, sum(s.calls), round(sum(s.total_exec_time)::numeric, 3),
      left(regexp_replace(min(s.query), '\s+', ' ', 'g'), 200)
    from pg_stat_statements s join pg_database d on d.oid = s.dbid
    where d.datname = '$1' and regexp_replace(s.query, '\s+', ' ', 'g') ~* \$rx\$$KEPT_STATEMENT_RX\$rx\$
    group by s.queryid" > "$2" || fail "read the kept count worker's statements in $1"
}

kept_begin() {
  local label=$1 db=$2 file=/work/kept-$1
  [ -d /work ] && [ -w /work ] || file=$W/kept-$1
  PGOPTIONS='-c client_min_messages=warning' kept_psql -d postgres -c 'create extension if not exists pg_stat_statements' > /dev/null || fail "pg_stat_statements"
  kept_snapshot "$db" "$file.before"
  # One line a sample: the time, how many of the worker's transactions were open in db, the oldest
  # one's age in ms, their pids and the last statement of each.
  printf '%s\n' "select to_char(clock_timestamp(), 'HH24:MI:SS.MS'), count(*), coalesce(max(round(extract(epoch from clock_timestamp() - xact_start) * 1000)), 0),
      coalesce(string_agg(pid::text, ','), ''), coalesce(string_agg(distinct left(regexp_replace(query, '\s+', ' ', 'g'), 60), ' / '), '')
    from pg_stat_activity where datname = '$db' and xact_start is not null and pid <> pg_backend_pid()
      and regexp_replace(query, '\s+', ' ', 'g') ~* \$rx\$$KEPT_STATEMENT_RX\$rx\$ \\watch $(python3 -c "print($KEPT_SAMPLE_MS / 1000)")" |
    psql -X -q -tA -h 127.0.0.1 ${PGPORT_OWN:+-p "$PGPORT_OWN"} -U postgres -d postgres -F '|' > "$file.xacts" 2> "$file.xacts.err" &
  KEPT_SAMPLER=$!
  KEPT_FILE=$file
}

kept_end() {
  local label=$1 db=$2 file=$KEPT_FILE
  kill "$KEPT_SAMPLER" 2> /dev/null
  wait "$KEPT_SAMPLER" 2> /dev/null
  kept_snapshot "$db" "$file.after"
  python3 - "$file" "$P-KEPT-WORK $label db=$db" << 'PYEOF'
import sys
path, head = sys.argv[1], sys.argv[2]
def read(name):
    rows = {}
    for line in open(path + name):
        parts = line.rstrip("\n").split("|", 3)
        if len(parts) == 4 and parts[0]:
            rows[parts[0]] = (int(parts[1]), float(parts[2]), parts[3])
    return rows
before, after = read(".before"), read(".after")
calls = total = 0
for qid, (c, t, text) in sorted(after.items(), key=lambda kv: -(kv[1][1] - before.get(kv[0], (0, 0.0, ""))[1])):
    c0, t0, _ = before.get(qid, (0, 0.0, ""))
    dc, dt = c - c0, round(t - t0, 3)
    if dc > 0:
        calls += dc; total += dt
        print(f"{head} statement calls={dc} total_ms={dt} mean_ms={round(dt / dc, 3)} query={text}")
samples = open_samples = 0
oldest = 0.0
pids, open_lines = set(), []
for line in open(path + ".xacts"):
    parts = line.rstrip("\n").split("|")
    if len(parts) < 5 or not parts[1].isdigit():
        continue
    samples += 1
    if int(parts[1]) > 0:
        open_samples += 1
        oldest = max(oldest, float(parts[2]))
        pids.update(p for p in parts[3].split(",") if p)
        open_lines.append(line.rstrip("\n"))
print(f"{head} summary statements_calls={calls} total_ms={round(total, 3)} samples={samples} "
      f"samples_with_an_open_worker_transaction={open_samples} oldest_open_ms={oldest:g} pids={','.join(sorted(pids)) or '-'}")
for line in open_lines[:20]:
    print(f"{head} open {line}")
PYEOF
  [ -s "$file.xacts.err" ] && sed "s/^/$P-KEPT-WORK $label sampler-error /" "$file.xacts.err" | head -5
  return 0
}
