#!/usr/bin/env bash
# production.test.sh - the production read's properties, against a scratch database migrated and
# seeded for it (README.md, "Production").
#
#   ENGINE_PARITY_DATABASE_URL=<url> ADMIN_DATABASE_URL=<url> bash production.test.sh --base <rev>
#
# ENGINE_PARITY_DATABASE_URL is the database the run reads; ADMIN_DATABASE_URL reaches the same
# database with writes, for the row that edits a text after the plan. Each row prints `ok <row>`
# or `FAIL <row>: <what>`; the script exits 1 where any row failed. It needs what run.sh
# --production needs, and flock. The runs build once, into a template scratch directory whose
# builds each row's scratch directory links. ENGINE_PARITY_TEST_ROWS names the numbered rows to
# run, space-separated (every row where unset), so two Jobs can split the rows under a Job's
# deadline; row 1, the whole run the other rows compare with, always runs, and a row whose files
# another selected row reads runs with it.
set -uo pipefail

base="" head=""
while [ $# -gt 0 ]; do
  case $1 in
    --base) base=$2; shift 2 ;;
    --head) head=$2; shift 2 ;;
    *) echo "production.test.sh: unknown argument $1" >&2; exit 2 ;;
  esac
done
[ -n "$base" ] || { echo "production.test.sh: --base <rev> is required" >&2; exit 2; }
: "${ENGINE_PARITY_DATABASE_URL:?}" "${ADMIN_DATABASE_URL:?}"
tool=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
head=${head:-$(git -C "$tool" rev-parse --show-toplevel)}
root=$(mktemp -d "${TMPDIR:-/tmp}/production-test.XXXXXX")
failed=0
ok() { echo "ok $1"; }
fail() { echo "FAIL $1: $2"; failed=1; }
row() { # <number>... - whether any of these rows is selected
  [ -z "${ENGINE_PARITY_TEST_ROWS:-}" ] && return 0
  local number
  for number in "$@"; do [[ " $ENGINE_PARITY_TEST_ROWS " == *" $number "* ]] && return 0; done
  return 1
}

export ENGINE_PARITY_CPU_COMMAND="echo 10"
# The scratch database holds no production text, so its steps' logs may be kept and shown here.
export ENGINE_PARITY_STEP_LOGS=$root/logs
mkdir -p "$ENGINE_PARITY_STEP_LOGS"

# One invocation: run.sh --production with the given environment, into <name>.out and <name>.err.
invoke() { # <name> <scratch> [VAR=value]... -- [run.sh options]
  local name=$1 scratch=$2 settings=()
  shift 2
  while [ $# -gt 0 ] && [ "$1" != -- ]; do settings+=("$1"); shift; done
  shift
  env "${settings[@]}" bash "$tool/run.sh" --production --base "$base" --head "$head" --scratch "$scratch" "$@" \
    > "$root/$name.out" 2> "$root/$name.err"
}

# A scratch directory for a row, its builds linked from the template's.
scratch_for() { # <name>
  local scratch=$root/$1.scratch
  mkdir -p "$scratch"
  cp -al "$root/template.scratch/build" "$scratch/build"
  echo "$scratch"
}

# No line of a run's output names a text, a key or a hash.
clean() { # <name>
  ! grep -qiE '[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-|[0-9a-f]{32}|zebracornquux|plinthwobble|marmalogic|x\.y|span' \
    "$root/$1.out" "$root/$1.err"
}

# The texts' files of a scratch directory: none may stay after an invocation ends.
texts_left() { # <scratch>
  { [ -e "$1/work" ] && echo "$1/work"; find "$1" \( -name page.tsv -o -name inputs.jsonl -o -name dump-inputs.jsonl \) -print 2> /dev/null; } | head -n 1
}

# The template: the builds, made by an invocation that stops before the first chunk.
mkdir -p "$root/template.scratch"
invoke template "$root/template.scratch" ENGINE_PARITY_STOP_AFTER_CHUNKS=0 -- --budget 3000
[ -x "$root/template.scratch/build/base.test" ] || { fail template "the builds failed"; cat "$root/template.err" >&2; exit 1; }
rm -rf "$root/template.scratch/state"

# 1. The whole run: one chunk of every text, in one invocation.
whole=$(scratch_for whole)
invoke whole "$whole" ENGINE_PARITY_CHUNK_BYTES=1000000000 -- --budget 3000
status=$?
if [ "$status" = 0 ] && grep -q '^engine-parity compare' "$root/whole.out" && [ ! -e "$whole" ]; then
  ok "the whole run completes, prints the totals and removes its scratch directory"
else
  fail "whole run" "exit $status"
  grep -E '^production' "$root/whole.err" | tail -n 3
  for log in "$ENGINE_PARITY_STEP_LOGS"/*; do echo "== $log"; tail -n 5 "$log"; done
fi
clean whole && ok "the whole run prints no text, key or hash" || fail "whole run output" "a line names a text, key or hash"

# 2. The chunked run, paged by bytes, through a psql that counts its concurrent runs.
shim=$root/shim
mkdir -p "$shim"
real_psql=$(command -v psql)
printf '0\n' > "$root/psql.running"
printf '0\n' > "$root/psql.max"
cat > "$shim/psql" <<SHIM
#!/usr/bin/env bash
flock "$root/psql.lock" bash -c 'n=\$((\$(cat "$root/psql.running") + 1)); echo \$n > "$root/psql.running"; [ \$n -gt \$(cat "$root/psql.max") ] && echo \$n > "$root/psql.max"; true'
"$real_psql" "\$@"
status=\$?
flock "$root/psql.lock" bash -c 'echo \$((\$(cat "$root/psql.running") - 1)) > "$root/psql.running"'
exit \$status
SHIM
chmod +x "$shim/psql"
if row 2 13; then
  chunked=$(scratch_for chunked)
  invoke chunked "$chunked" PATH="$shim:$PATH" ENGINE_PARITY_CHUNK_BYTES=150000 ENGINE_PARITY_PAGE_BYTES=60000 \
    ENGINE_PARITY_TEXT_ROWS=40 ENGINE_PARITY_POPULATION_ROWS=100 ENGINE_PARITY_PAGE_LOG="$root/pages.tsv" -- --budget 3000
  status=$?
  chunks=$(grep -c '^production: chunk [0-9]' "$root/chunked.err")
  if [ "$status" = 0 ] && [ "$chunks" -ge 3 ] && cmp -s "$root/whole.out" "$root/chunked.out"; then
    ok "the chunked run ($chunks chunks) prints the whole run's totals"
  else
    fail "chunked run" "exit $status, $chunks chunks, totals $(cmp -s "$root/whole.out" "$root/chunked.out" && echo equal || echo differ)"
  fi
  if awk -F'\t' -v cap=60000 '$2 == 1 && $4 > cap { over = 1 } END { exit !over }' "$root/pages.tsv"; then
    ok "a text over the page bound is a page of its own"
  else
    fail "paging" "no page held one text over the bound"
  fi
  if awk -F'\t' '{ pages[$1]++ } END { for (c in pages) if (pages[c] > 1) found = 1; exit !found }' "$root/pages.tsv"; then
    ok "a page ends inside a class, and the next page goes on in it"
  else
    fail "paging" "no class took more than one page"
  fi
  if awk -F'\t' -v cap=60000 '$2 > 1 && $3 - $4 >= cap { bad = 1 } END { exit bad }' "$root/pages.tsv"; then
    ok "every page of more than one text ends within the bound and one text"
  else
    fail "paging" "a page passed the bound by more than its largest text"
  fi
  if [ "$(cat "$root/psql.max")" = 1 ]; then
    ok "the run holds one database connection at a time"
  else
    fail "connections" "$(cat "$root/psql.max") statements ran at once"
  fi
  if grep -q 'computed' "$root/chunked.err" && awk '/^production: chunk [0-9]/{ for (i = 1; i <= NF; i++) { if ($(i+1) == "texts,") t += $i; if ($(i+1) == "computed,") c += $i } } END { exit !(c < t) }' "$root/chunked.err"; then
    ok "a text that occurs again is computed once and counted at each occurrence"
  else
    fail "deduplication" "every occurrence was computed"
  fi
  grep -q '^distinct texts:' "$root/chunked.out" && ok "the totals give the distinct-text counts apart" || fail "distinct counts" "no distinct section"
  pipelines_started=$(grep -c '^production: started pipeline' "$root/chunked.err")
  if [ "$pipelines_started" = 1 ] && [ "$chunks" -ge 3 ]; then
    ok "one pipeline's processes, started once, answer all $chunks chunks"
  else
    fail "process reuse" "$pipelines_started pipelines started for $chunks chunks"
  fi
  if awk '/^production: released chunk cache bytes, peaks:/ {
    for (i = 1; i <= NF; i++) if ($i ~ /^(base|candidate|cutBase|cutHead)$/ && $(i+1)+0 > 0) found[$i] = 1
  } END { exit !(found["base"] && found["candidate"] && found["cutBase"] && found["cutHead"]) }' "$root/chunked.err"; then
    ok "the generic and cut steps release their chunks' cached trees while their processes survive"
  else
    fail "chunk cache release" "a generic or cut step reported no released cache"
  fi
fi

# 3. The space refusal: before any text is read, and leaving nothing.
if row 3; then
  space=$(scratch_for space)
  invoke space "$space" ENGINE_PARITY_SPACE_BYTES=1000 -- --budget 3000
  status=$?
  if [ "$status" = 1 ] && grep -q 'refuses to start' "$root/space.err" && ! grep -q '^production: chunk [0-9]' "$root/space.err" \
    && [ ! -e "$space/state" ] && [ -z "$(texts_left "$space")" ]; then
    ok "the run refuses to start where the scratch directory lacks the measured space"
  else
    fail "space refusal" "exit $status"
  fi
fi

# 4. The resume: a run stopped after two chunks goes on from its checkpoint.
if row 4 5; then
  resume=$(scratch_for resume)
  invoke resume1 "$resume" ENGINE_PARITY_CHUNK_BYTES=150000 ENGINE_PARITY_STOP_AFTER_CHUNKS=2 -- --budget 3000
  first=$?
  left=$(texts_left "$resume")
  mkdir -p "$root/stopped"
  cp -a "$resume/state" "$root/stopped/state"
  invoke resume2 "$resume" ENGINE_PARITY_CHUNK_BYTES=150000 -- --budget 3000
  second=$?
  if [ "$first" = 3 ] && [ -z "$left" ] && [ "$second" = 0 ] && grep -q 'resumes after chunk 2' "$root/resume2.err" \
    && cmp -s "$root/whole.out" "$root/resume2.out"; then
    ok "a stopped run resumes after its last chunk and prints the whole run's totals"
  else
    fail resume "exits $first and $second"
  fi
fi

# 5. A resume refuses a checkpoint whose population, build, policy or classifier differ.
if row 5; then
  for part in build policy classifier; do
    copy=$(scratch_for "refuse-$part")
    cp -a "$root/stopped/state" "$copy/state"
    jq --arg part "$part" '.identity[$part] = "other"' "$copy/state/checkpoint.json" > "$copy/state/checkpoint.edited"
    mv "$copy/state/checkpoint.edited" "$copy/state/checkpoint.json"
    invoke "refuse-$part" "$copy" ENGINE_PARITY_CHUNK_BYTES=150000 -- --budget 3000
    status=$?
    if [ "$status" = 2 ] && grep -q "refuses to resume: the $part differs" "$root/refuse-$part.err"; then
      ok "a resume refuses a checkpoint of another $part"
    else
      fail "refuse $part" "exit $status; $(grep '^production: ' "$root/refuse-$part.err" | tail -n 2 | tr '\n' ' ')"
    fi
  done
  copy=$(scratch_for refuse-population)
  cp -a "$root/stopped/state" "$copy/state"
  head -n 1 "$copy/state/population.tsv" >> "$copy/state/population.tsv"
  invoke refuse-population "$copy" ENGINE_PARITY_CHUNK_BYTES=150000 -- --budget 3000
  status=$?
  if [ "$status" = 2 ] && grep -q 'refuses to resume: the population differs' "$root/refuse-population.err"; then
    ok "a resume refuses a population that is not the planned one"
  else
    fail "refuse population" "exit $status; $(grep '^production: ' "$root/refuse-population.err" | tail -n 2 | tr '\n' ' ')"
  fi
fi

# 6. A chunk killed before its commit contributes nothing, and leaves no text.
if row 6; then
  kill_scratch=$(scratch_for kill)
  invoke kill1 "$kill_scratch" ENGINE_PARITY_CHUNK_BYTES=150000 ENGINE_PARITY_KILL_BEFORE_COMMIT=2 -- --budget 3000
  first=$?
  left=$(texts_left "$kill_scratch")
  invoke kill2 "$kill_scratch" ENGINE_PARITY_CHUNK_BYTES=150000 -- --budget 3000
  second=$?
  if [ "$first" != 0 ] && [ -z "$left" ] && [ "$second" = 0 ] && grep -q 'resumes after chunk 1' "$root/kill2.err" \
    && cmp -s "$root/whole.out" "$root/kill2.out"; then
    ok "a chunk killed before its commit is read again, and the totals are the whole run's"
  else
    fail "killed chunk" "exits $first and $second, texts left: ${left:-none}"
  fi
fi

# 7. A signal, then SIGKILL a second later, leaves no file that holds a text.
if row 7; then
  term=$(scratch_for term)
  setsid env ENGINE_PARITY_CHUNK_BYTES=150000 ENGINE_PARITY_CHUNK_PAUSE=30 \
    bash "$tool/run.sh" --production --base "$base" --head "$head" --scratch "$term" --budget 3000 > "$root/term.out" 2> "$root/term.err" &
  leader=$!
  inputs_of() { find "$1/work" -name dump-inputs.jsonl -print 2> /dev/null | head -n 1; }
  for _ in $(seq 1 600); do
    [ -n "$(inputs_of "$term")" ] && break
    sleep 0.5
  done
  held=$([ -n "$(inputs_of "$term")" ] && echo yes || echo no)
  # The signals go to run.sh's process group where setsid gave it one, else to run.sh alone.
  if [ "$(ps -o pgid= -p "$leader" | tr -d ' ')" = "$leader" ]; then target=(-- "-$leader"); else target=("$leader"); fi
  kill -TERM "${target[@]}" 2> /dev/null
  sleep 1
  kill -KILL "${target[@]}" 2> /dev/null
  pkill -KILL -f "production.ts --scratch $term" 2> /dev/null
  wait "$leader" 2> /dev/null
  if [ "$held" = yes ] && [ -z "$(texts_left "$term")" ]; then
    ok "SIGTERM then SIGKILL leaves no file that holds a text"
  else
    fail "signals" "texts held: $held, left: $(texts_left "$term")"
  fi
fi

# 8. The database's CPU: no read at or above 85%, a pause at 80% that goes on below it.
if row 8; then
  cpu=$(scratch_for cpu)
  invoke cpu-high "$cpu" ENGINE_PARITY_CPU_COMMAND="echo 90" -- --budget 3000
  status=$?
  if [ "$status" = 3 ] && grep -q 'stopped: the database reads 90% CPU' "$root/cpu-high.err" && ! grep -q 'planned' "$root/cpu-high.err"; then
    ok "the run reads nothing while the database is at or above 85% CPU"
  else
    fail "cpu stop" "exit $status"
  fi
  printf '0\n' > "$root/cpu.calls"
  invoke cpu-pause "$cpu" ENGINE_PARITY_CPU_COMMAND="n=\$((\$(cat $root/cpu.calls) + 1)); echo \$n > $root/cpu.calls; [ \$n = 1 ] && echo 82 || echo 10" \
    ENGINE_PARITY_CHUNK_BYTES=1000000000 -- --budget 3000
  status=$?
  if [ "$status" = 0 ] && grep -q 'paused: the database reads 82% CPU' "$root/cpu-pause.err" && cmp -s "$root/whole.out" "$root/cpu-pause.out"; then
    ok "the run pauses at 80% CPU and goes on below it"
  else
    fail "cpu pause" "exit $status"
  fi
fi

# 9. Each invocation within its budget: many short invocations give the whole run's totals. The
# budget leaves room after the commit margin and the pipelines' start for more than one text: at a
# 20 s budget the chunk target falls to the one text an invocation always reads, and the row takes
# an invocation per seeded text. Each invocation prints its committed chunk, and the row stops at a
# count of invocations that fits inside a Job's deadline.
if row 9; then
  bounded=$(scratch_for bounded)
  budget=60 invocations=0 longest=0 status=3
  while [ "$status" = 3 ] && [ "$invocations" -lt 30 ]; do
    invocations=$((invocations + 1))
    begun=$SECONDS
    invoke bounded "$bounded" ENGINE_PARITY_CHUNK_BYTES=150000 -- --budget "$budget"
    status=$?
    elapsed=$((SECONDS - begun))
    [ "$elapsed" -gt "$longest" ] && longest=$elapsed
    committed=none
    [ -f "$bounded/state/checkpoint.json" ] && committed=$(jq -r .chunk "$bounded/state/checkpoint.json")
    echo "production.test.sh: row 9 invocation $invocations: exit $status, $elapsed s, committed chunk $committed" >&2
  done
  if [ "$status" = 0 ] && [ "$invocations" -ge 2 ] && [ "$longest" -le $((budget + 20)) ] && cmp -s "$root/whole.out" "$root/bounded.out"; then
    ok "$invocations invocations of a $budget s budget, the longest $longest s, give the whole run's totals"
  else
    fail "invocation bound" "exit $status after $invocations invocations, the longest $longest s"
  fi
fi

# 11. Pipelines side by side: the same totals, the commits in chunk order whatever order the chunks
# finish in, each finished chunk's files gone at once, and still one database connection. Chunk 1
# waits 20 s, so later chunks finish first while its files are on disk.
if row 11; then
  parallel=$(scratch_for parallel)
  printf '0\n' > "$root/psql.running"
  printf '0\n' > "$root/psql.max"
  invoke parallel "$parallel" PATH="$shim:$PATH" ENGINE_PARITY_CHUNK_BYTES=150000 ENGINE_PARITY_CHUNK_DELAY=1:20 \
    ENGINE_PARITY_FILES_LOG="$root/parallel.files" -- --budget 3000 --workers 3
  status=$?
  pipelines_started=$(grep -c '^production: started pipeline' "$root/parallel.err")
  if [ "$status" = 0 ] && cmp -s "$root/whole.out" "$root/parallel.out" && [ "$pipelines_started" -ge 2 ] \
    && [ "$pipelines_started" -le 3 ]; then
    ok "3 workers ($pipelines_started pipelines) give the whole run's totals"
  else
    fail "parallel run" "exit $status, $pipelines_started pipelines"
  fi
  first_finished=$(grep -m 1 -oE '^production: finished chunk [0-9]+' "$root/parallel.err" | grep -oE '[0-9]+$')
  commits=$(grep -oE '^production: chunk [0-9]+' "$root/parallel.err" | grep -oE '[0-9]+$' | tr '\n' ' ')
  expected=$(seq 1 "$(grep -c '^production: chunk [0-9]' "$root/parallel.err")" | tr '\n' ' ')
  if [ -n "$first_finished" ] && [ "$first_finished" != 1 ] && [ "$commits" = "$expected" ]; then
    ok "chunk $first_finished finished first, and the commits went in chunk order"
  else
    fail "commit order" "first finished: ${first_finished:-none}; commits: $commits"
  fi
  if awk -F'\t' '$2 != 0 { bad = 1 } $3 > 0 { other = 1 } END { exit bad || !other }' "$root/parallel.files"; then
    ok "each chunk's files are gone when it finishes, while another chunk's are on disk"
  else
    fail "finished files" "a finished chunk's files stayed, or no two chunks were on disk at once"
  fi
  if [ "$(cat "$root/psql.max")" = 1 ]; then
    ok "3 workers hold one database connection at a time"
  else
    fail "parallel connections" "$(cat "$root/psql.max") statements ran at once"
  fi
fi

# 12. A kill at chunk 1's commit after later chunks finished: the resume reads those again and
# counts each once.
if row 12; then
  parallel_kill=$(scratch_for parallel-kill)
  invoke pkill1 "$parallel_kill" ENGINE_PARITY_CHUNK_BYTES=150000 ENGINE_PARITY_CHUNK_DELAY=1:20 \
    ENGINE_PARITY_KILL_BEFORE_COMMIT=1 -- --budget 3000 --workers 3
  first=$?
  left=$(texts_left "$parallel_kill")
  finished=$(grep -c '^production: finished chunk' "$root/pkill1.err")
  invoke pkill2 "$parallel_kill" ENGINE_PARITY_CHUNK_BYTES=150000 -- --budget 3000 --workers 3
  second=$?
  if [ "$first" != 0 ] && [ -z "$left" ] && [ "$finished" -ge 2 ] && [ "$second" = 0 ] \
    && grep -q 'resumes after chunk 0' "$root/pkill2.err" && cmp -s "$root/whole.out" "$root/pkill2.out"; then
    ok "$finished finished chunks lost to a kill at chunk 1's commit are read again and counted once"
  else
    fail "parallel kill" "exits $first and $second, $finished finished, texts left: ${left:-none}"
  fi
fi

# 13. The measured memory bounds the pipelines, and the measured space the chunks on disk.
if row 13; then
  memory=$(scratch_for memory)
  invoke memory "$memory" ENGINE_PARITY_CHUNK_BYTES=150000 ENGINE_PARITY_MEMORY_BYTES=1 -- --budget 3000 --workers 3
  status=$?
  if [ "$status" = 0 ] && cmp -s "$root/whole.out" "$root/memory.out" \
    && [ "$(grep -c '^production: started pipeline' "$root/memory.err")" = 1 ] \
    && grep -q 'pipelines: at most 1 at once' "$root/memory.err"; then
    ok "a memory limit that holds one pipeline runs one, with the whole run's totals"
  else
    fail "memory bound" "exit $status"
  fi
  needed=$(sed -nE 's/^production: space: [0-9]+ bytes free, ([0-9]+) needed.*/\1/p' "$root/chunked.err")
  bounded_space=$(scratch_for space-bound)
  invoke space-bound "$bounded_space" ENGINE_PARITY_CHUNK_BYTES=150000 ENGINE_PARITY_SPACE_BYTES=$((needed + 1000)) \
    ENGINE_PARITY_FILES_LOG="$root/space-bound.files" -- --budget 3000 --workers 3
  status=$?
  if [ "$status" = 0 ] && cmp -s "$root/whole.out" "$root/space-bound.out" \
    && awk -F'\t' '$3 > 0 { other = 1 } END { exit other || NR == 0 }' "$root/space-bound.files"; then
    ok "space for one chunk keeps one chunk's files on disk at a time, with the whole run's totals"
  else
    fail "space bound" "exit $status"
  fi
fi

# 14. A text edited after the plan is counted as changed, and no complete run is claimed. Last,
# since it edits the database.
if row 14; then
  edited=$(scratch_for edited)
  invoke edited1 "$edited" ENGINE_PARITY_CHUNK_BYTES=150000 ENGINE_PARITY_STOP_AFTER_CHUNKS=1 -- --budget 3000
  psql -X -q "$ADMIN_DATABASE_URL" -c "UPDATE public.messages SET body = body || ' edited'
    WHERE id = (SELECT id FROM public.messages ORDER BY id DESC LIMIT 1)" > /dev/null
  invoke edited2 "$edited" ENGINE_PARITY_CHUNK_BYTES=150000 -- --budget 3000
  status=$?
  if [ "$status" = 5 ] && grep -q 'message: .* 1 changed and 0 gone since the plan' "$root/edited2.err" \
    && grep -q 'incomplete: 1 texts changed or went away' "$root/edited2.err"; then
    ok "a text edited after the plan is counted as changed and no complete run is claimed"
  else
    fail "content revision" "exit $status"
  fi
fi

for name in chunked space resume2 kill2 cpu-pause bounded parallel pkill2 memory space-bound edited2; do
  [ -e "$root/$name.out" ] || continue
  clean "$name" || fail "output of $name" "a line names a text, key or hash"
done
if [ -n "${ENGINE_PARITY_TEST_ARTIFACTS:-}" ]; then
  mkdir -p "$ENGINE_PARITY_TEST_ARTIFACTS"
  cp "$root"/*.out "$root"/*.err "$ENGINE_PARITY_TEST_ARTIFACTS/"
fi
rm -rf "$root"
exit "$failed"
