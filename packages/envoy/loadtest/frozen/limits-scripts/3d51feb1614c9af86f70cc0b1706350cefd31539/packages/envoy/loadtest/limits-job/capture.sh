# capture.sh: the statement-capture run, sourced by run.sh after copy.sh. STATEMENT_CAPTURE=1, with
# TEMPLATE_SNAPSHOT naming the base's copy, is a run labelled not-a-reading that restores the copy,
# boots the base and the head as the run does, and runs the base's and the head's dry passes (forms,
# forms-head) with the server's own text of every statement in the Postgres log
# (log_min_duration_statement = 0 for each pass alone, set back after it). That part of the log is
# kept in the phase's evidence, and each pass's texts are planned on the clone its server ran on
# (statement_plans), so the run writes the proof's scan list, scan-list.txt, from the plans of the
# texts both servers send. The run stops after forms-head, before any window (STOP_AFTER), and a
# timed run reads none of its files. A timed run's dry passes log as ever: none of these functions
# runs outside this mode.

# statement_log_begin: log_min_duration_statement = 0 from here, read back on dispatch until it reads
# 0, and the size of each Postgres log file, from which statement_log_end reads.
statement_log_begin() {
  local f now tries
  STATEMENT_LOG_BEFORE=$(q dispatch 'show log_min_duration_statement') || fail "read log_min_duration_statement"
  STATEMENT_LOG_FROM=$(for f in "$LOADTEST_ROOT"/pg/log/*; do [ ! -f "$f" ] || printf '%s %s\n' "$f" "$(stat -c %s "$f")"; done)
  q postgres 'alter system set log_min_duration_statement = 0' > /dev/null && q postgres 'select pg_reload_conf()' > /dev/null ||
    fail "set log_min_duration_statement = 0 for the $PHASE pass"
  for tries in $(seq 1 30); do
    now=$(q dispatch 'show log_min_duration_statement') && [ "$now" = 0 ] && break
    sleep 1
  done
  [ "$now" = 0 ] || fail "log_min_duration_statement reads '$now' after the reload, not 0"
  say "STATEMENT-LOG on for the $PHASE pass: log_min_duration_statement 0 (it read $STATEMENT_LOG_BEFORE)"
}

# statement_log_end OUT: log_min_duration_statement set back (alter system reset, read back until it
# reads what it read before), then what each Postgres log file gained since statement_log_begin, as
# OUT.log.zst, and each distinct statement text in it once, with its count, its total milliseconds
# and the parameters of its first logged execution, as OUT.jsonl; the texts plan_statements.py's
# plannable() leaves out (session, transaction and server-setting commands, and texts of comments
# alone) are counted as utility, not kept, since they scan nothing and EXPLAIN cannot wrap some of
# them. Prints a STATEMENT-LOG line.
statement_log_end() {
  local out=$1 f from now tries summary
  q postgres 'alter system reset log_min_duration_statement' > /dev/null && q postgres 'select pg_reload_conf()' > /dev/null ||
    fail "reset log_min_duration_statement after the $PHASE pass"
  for tries in $(seq 1 30); do
    now=$(q dispatch 'show log_min_duration_statement') && [ "$now" = "$STATEMENT_LOG_BEFORE" ] && break
    sleep 1
  done
  [ "$now" = "$STATEMENT_LOG_BEFORE" ] || fail "log_min_duration_statement reads '$now' after the reset, not $STATEMENT_LOG_BEFORE"
  # The logging collector writes behind the backends; its lines of the pass reach the files shortly.
  sleep 5
  for f in "$LOADTEST_ROOT"/pg/log/*; do
    [ -f "$f" ] || continue
    from=$(awk -v f="$f" '$1 == f { print $2 }' <<< "$STATEMENT_LOG_FROM")
    tail -c "+$((${from:-0} + 1))" "$f"
  done | zstd -q -T0 -c > "$out.log.zst" || fail "keep the $PHASE pass's statement log in $out.log.zst"
  summary=$(python3 - "$out.log.zst" "$out.jsonl" "$here" <<'STATEMENTS'
import json, re, subprocess, sys
sys.path.insert(0, sys.argv[3])
from plan_statements import plannable
# stack.sh's log_line_prefix, '%m [%p] %a ': a line that starts with it starts an entry; others continue one.
start = re.compile(r"^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d+ \S+ \[\d+\] ")
logged = re.compile(r"LOG:  duration: ([0-9.]+) ms  (statement|execute [^:]*): (.*)\Z", re.S)
params = re.compile(r"DETAIL:  [Pp]arameters: (.*)\Z", re.S)
seen, last, entry, entries, utility = {}, None, None, 0, 0

def take(text):
    global last, entries, utility
    entries += 1
    body = start.sub("", text, count=1).rstrip("\n")
    hit = logged.search(body)
    if hit and not plannable(hit.group(3)):
        utility += 1
        last = None
        return
    if hit:
        statement = hit.group(3)
        record = seen.setdefault(statement, {"text": statement, "kind": hit.group(2).split()[0], "count": 0, "total_ms": 0.0, "parameters": None})
        record["count"] += 1
        record["total_ms"] = round(record["total_ms"] + float(hit.group(1)), 3)
        last = record
        return
    detail = params.search(body)
    if detail and last is not None and last["parameters"] is None:
        last["parameters"] = detail.group(1)
    last = None

log = subprocess.Popen(["zstd", "-q", "-dc", sys.argv[1]], stdout=subprocess.PIPE, text=True, errors="replace")
for line in log.stdout:
    if start.match(line):
        if entry is not None:
            take(entry)
        entry = line
    elif entry is not None:
        entry += line
if entry is not None:
    take(entry)
if log.wait() != 0:
    sys.exit(f"zstd -dc {sys.argv[1]} exited {log.returncode}")
with open(sys.argv[2], "w") as out:
    for record in sorted(seen.values(), key=lambda r: -r["count"]):
        out.write(json.dumps(record, sort_keys=True) + "\n")
print(f"entries={entries} statements={sum(r['count'] for r in seen.values())} distinct={len(seen)} utility={utility}")
STATEMENTS
) || fail "read the statements of the $PHASE pass's log"
  say "STATEMENT-LOG off after the $PHASE pass: $summary; log $out.log.zst, distinct texts $out.jsonl; log_min_duration_statement $now"
}

# statement_plans STATEMENTS OUTDIR: plan_statements.py plan (CompareRule's, beside these scripts) of
# the pass's statement texts on the database dispatch, the clone the pass's server ran on: OUTDIR's
# scan-list.txt names every table and index their generic plans scan, with each table's TOAST table
# and TOAST index (toast:<table>, toast-index:<table>), and plan-relations.tsv and plan-failures.tsv
# lie beside it. A text that does not plan stops the run: the list would miss what it scans.
statement_plans() {
  mkdir -p "$2" || fail "make $2"
  PATH="$PGBIN:$PATH" python3 "$here/plan_statements.py" plan "$1" "$2" -h 127.0.0.1 -p "$(pg_port)" -U postgres -d dispatch > "$2/plan.log" 2>&1 ||
    { tail -n 20 "$2/plan.log"; fail "plan the $PHASE pass's statement texts (plan_statements.py; plan-failures.tsv in $2)"; }
  say "SCAN-LIST $PHASE: $(grep -vc '^#' "$2/scan-list.txt") relations from the generic plans of $(grep -c '' "$1") texts ($2/scan-list.txt)"
}

# scan_list_union OUT LIST...: the proof's scan list, OUT: a comment line, then each relation of the
# passes' scan lists once, sorted.
scan_list_union() {
  local out=$1
  shift
  { echo "# scan-list.txt: every table and index the generic plans of the base's and the head's dry-pass texts scan, with each table's TOAST table and TOAST index"
    grep -hv '^#' "$@" | sort -u; } > "$out" || fail "write the scan list $out"
  say "SCAN-LIST $(grep -vc '^#' "$out") relations, the union of $# passes' plans: $out"
}
