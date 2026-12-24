set -u
# Measurement on the heavy-run route, not the manifest's check: TLC over one configuration module of
# follow_intent_checks.qnt, with the runner's JVM flags and wrapper shapes (q_inv for the combined
# invariants, q_temporalProps for one temporal property). Usage: config-sweep.sh <configuration module>
#  1. Budgets 0 upward: the combined invariants, until one does not finish within SWEEP_INV_CAP or an
#     invariant is violated.
#  2. At the largest budget that finished: each temporal property, capped at SWEEP_TEMPORAL_CAP.
#  3. At that budget: faults 17 and 20 against unknownEventuallyResolves, capped at SWEEP_FAULT_CAP; for a
#     fault caught there, the same run at budgets 0 upward until one catches it, the smallest that does.
# TLC exits 0 when the search completes, 12 on an invariant violation, 13 on a temporal one; timeout
# exits 124. SWEEP_DIR names the model's directory (default tests/models/follow-intent), SWEEP_BUDGETS the
# budgets, SWEEP_LEAVE_OUT invariants the combined run leaves out, and SWEEP_INVARIANTS_ONLY=1 stops after
# step 1.
config=$1
out=/work/fi-out
dir=${SWEEP_DIR:-tests/models/follow-intent}
mkdir -p "$out" /work/tmp
export TMPDIR=/work/tmp
{
  echo "ref=$(git rev-parse HEAD)"
  echo "config=$config"
  echo "nproc=$(nproc)"
  date -u +%FT%TZ
  uname -a
  free -m
  df -m /work
} > "$out/host.txt" 2>&1
sha256sum "$dir/follow_intent.qnt" "$dir/follow_intent_checks.qnt" $(ls "$dir"/faults/*.patch 2>/dev/null) "$0" | tee "$out/sources.sha256"
installed=$(bash .github/actions/install-model-tools/install.sh --java /work/tmp/model-tools 2> "$out/install-tools.log") || { cat "$out/install-tools.log" >&2; exit 90; }
printf '%s\n' "$installed" > "$out/installed-tools.txt"
while IFS='=' read -r name value; do
  [ -n "$name" ] && export "$name=$value"
done <<< "$installed"
jar=$QUINT_HOME/apalache-dist-$APALACHE_VERSION/apalache/lib/apalache.jar
export PATH=$JAVA_HOME/bin:$PATH
"$JAVA_HOME/bin/java" -version > "$out/java-version.txt" 2>&1
"$QUINT" --version > "$out/quint-version.txt" 2>&1
names=$(python3 - "$dir" "$config" "${SWEEP_LEAVE_OUT:-}" <<'PY'
import re, sys
model = open(f'{sys.argv[1]}/follow_intent.qnt').read()
checks = open(f'{sys.argv[1]}/follow_intent_checks.qnt').read()
body = re.search(r'^  val allSafety =(.*?)\n\n', model, re.M | re.S).group(1)
inv = [n for n in re.findall(r'\w+', body) if n != 'and']
if not set(sys.argv[3].split()) <= set(inv):
    sys.exit(f'SWEEP_LEAVE_OUT names no invariant: {sorted(set(sys.argv[3].split()) - set(inv))}')
temporal = [n for n in re.findall(r'^  temporal (\w+)', model, re.M) if not n.startswith('fair')]
block = re.search(r'^module ' + sys.argv[2] + r' \{\n(.*?)\n\}', checks, re.M | re.S).group(1)
missing = [n for n in inv if f'  val {n} = M::{n}' not in block] + \
    [n for n in temporal if f'  temporal {n} = M::{n}' not in block]
if missing:
    sys.exit(f'{sys.argv[2]} does not re-export {missing}')
print(' /\\ '.join(n for n in inv if n not in sys.argv[3].split()))
print(' '.join(temporal))
PY
) || exit 91
inv=$(sed -n 1p <<< "$names")
temporal=$(sed -n 2p <<< "$names")
echo "config: $config" | tee "$out/sweep.txt"
echo "invariants: $inv" | tee -a "$out/sweep.txt"
echo "temporal: $temporal" | tee -a "$out/sweep.txt"

(
  while :; do
    echo "$(date -u +%FT%TZ) memory.current=$(cat /sys/fs/cgroup/memory.current 2>/dev/null) memory.peak=$(cat /sys/fs/cgroup/memory.peak 2>/dev/null) work_tmp_mib=$(du -sm /work/tmp 2>/dev/null | cut -f1)"
    sleep 60
  done
) > "$out/resources.log" 2>&1 &
sampler=$!
"$QUINT_HOME/apalache-dist-$APALACHE_VERSION/apalache/bin/apalache-mc" server --port=8822 > "$out/apalache-server.log" 2>&1 &
apalache=$!
trap 'kill "$apalache" "$sampler" 2>/dev/null' EXIT
for _ in $(seq 120); do (echo > /dev/tcp/127.0.0.1/8822) 2>/dev/null && break; sleep 1; done

compile() {  # compile <dir> <file> <module>: transpile <module> of <dir>/<file> to <dir>/<module>.tla
  "$QUINT" compile --target=tlaplus --main "$3" --invariant true --verbosity=0 \
    --apalache-version "$APALACHE_VERSION" --server-endpoint=127.0.0.1:8822 \
    "$1/$2" > "$1/$3.tla" 2> "$1/$3.compile.err"
  local code=$?
  if [ "$code" != 0 ] || [ "$(head -c 4 "$1/$3.tla")" != "----" ]; then
    echo "compile $3 of $1/$2: exit $code" >&2
    cat "$1/$3.compile.err" >&2
    return 1
  fi
}

# The main module, at the model's own sizes, still transpiles for the manifest's exhaustive stage.
main=/work/tmp/main/$dir
mkdir -p "$main"
cp "$dir/follow_intent.qnt" "$main/"
if compile "$main" follow_intent.qnt follow_intent; then
  echo "main module follow_intent: transpiled, $(wc -c < "$main/follow_intent.tla") bytes" | tee -a "$out/sweep.txt"
else
  echo "main module follow_intent: transpile failed" | tee -a "$out/sweep.txt"
fi

tree() {  # tree <budget> [patch]: a copy of the model whose configuration module has that budget (and patch), transpiled
  local d=/work/tmp/sweep/b$1${2:+-$(basename "$2" .patch)}
  mkdir -p "$d/$dir"
  cp "$dir/follow_intent.qnt" "$d/$dir/"
  python3 - "$dir/follow_intent_checks.qnt" "$d/$dir/follow_intent_checks.qnt" "$config" "$1" <<'PY' || return 1
import re, sys
text = open(sys.argv[1]).read()
block = re.search(r'^module ' + sys.argv[3] + r' \{\n.*?\n\}', text, re.M | re.S)
changed, count = re.subn(r'BUDGET = \d+\)', f'BUDGET = {sys.argv[4]})', block.group(0))
if count != 1:
    sys.exit(f'budget {sys.argv[4]}: BUDGET appears {count} times in {sys.argv[3]}')
open(sys.argv[2], 'w').write(text[:block.start()] + changed + text[block.end():])
PY
  if [ -n "${2:-}" ]; then
    (cd "$d" && git apply -p1 "$OLDPWD/$2") || { echo "budget $1: $2 does not apply" >&2; return 1; }
  fi
  compile "$d/$dir" follow_intent_checks.qnt "$config" || return 1
  (cd "$d/$dir" && sha256sum follow_intent.qnt follow_intent_checks.qnt "$config.tla") | sed "s|^|$(basename "$d") |" >> "$out/trees.sha256"
  echo "$d/$dir"
}

tlc() {  # tlc <tree> <label> <cfg body> <definitions> <cap seconds>
  local d=$1 name=$2 cfg=$3 defs=$4 cap=$5 start end code
  printf -- '---- MODULE %s ----\nEXTENDS %s\n%s\n====\n' "$name" "$config" "$defs" > "$d/$name.tla"
  printf 'INIT q_init\nNEXT q_step\n%s\n' "$cfg" > "$d/$name.cfg"
  rm -rf "$d/meta-$name"
  mkdir -p "$d/meta-$name"
  start=$(date +%s)
  (cd "$d" && timeout "$cap" "$JAVA_HOME/bin/java" -Xmx16G -Xss515m -XX:+UseParallelGC -Djava.io.tmpdir="$d/meta-$name" \
    '-Dutil.ExecutionStatisticsCollector.domain=[' -cp "$jar" tlc2.TLC -deadlock -workers 8 -metadir "$d/meta-$name" "$name.tla") \
    2>&1 | tee "$out/$label.txt" | sed -u "s/^/$label| /"
  code=${PIPESTATUS[0]}
  end=$(date +%s)
  rm -rf "$d/meta-$name"
  python3 - "$out/$label.txt" "$label" "$code" "$((end - start))" <<'PY' | tee -a "$out/sweep.txt"
import re, sys
text = open(sys.argv[1]).read()
code = int(sys.argv[3])
done = re.findall(r'([\d,]+) states generated, ([\d,]+) distinct states found, ([\d,]+) states left on queue\.\n', text)
progress = re.findall(r'Progress\((\d+)\) at .*?: [\d,]+ states generated.*?, ([\d,]+) distinct states found', text)
depth = re.findall(r'The depth of the complete state graph search is (\d+)\.', text)
verdict = {0: 'holds (search complete)', 12: 'invariant violated', 13: 'temporal property violated',
           124: 'no result (cap reached)'}.get(code, f'error (exit {code})')
if done:
    distinct, at = done[-1][1], f'depth {depth[-1]}' if depth else 'depth -'
elif progress:
    distinct, at = progress[-1][1], f'level {progress[-1][0]} when stopped'
else:
    distinct, at = '-', 'depth -'
errors = ' | '.join(l.strip() for l in text.splitlines() if l.startswith('Error:'))[:400]
print(f'{sys.argv[2]} exit={code} seconds={sys.argv[4]} distinct={distinct} {at} verdict={verdict}' + (f' errors: {errors}' if errors else ''))
PY
  return "$code"
}

largest=
for budget in ${SWEEP_BUDGETS:-0 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20 21 22 23 24}; do
  d=$(tree "$budget") || exit 92
  label=b$budget.invariants tlc "$d" inv_run 'INVARIANT q_inv' "q_inv == $inv" "${SWEEP_INV_CAP:-3600}"
  code=$?
  [ "$code" = 0 ] || [ "$code" = 12 ] || break
  [ "$code" = 0 ] || { echo "budget $budget: an invariant is violated; the sweep stops" | tee -a "$out/sweep.txt"; break; }
  largest=$budget
done
[ -n "$largest" ] || { echo 'no budget finished' | tee -a "$out/sweep.txt"; exit 0; }
echo "largest budget that finished: $largest" | tee -a "$out/sweep.txt"
[ -z "${SWEEP_INVARIANTS_ONLY:-}" ] || { echo '--- sweep.txt'; cat "$out/sweep.txt"; exit 0; }

d=$(tree "$largest") || exit 92
for prop in $temporal; do
  label=b$largest.$prop tlc "$d" "t_$prop" 'PROPERTY q_temporalProps' "q_temporalProps == $prop" "${SWEEP_TEMPORAL_CAP:-1800}"
done
fault_run() {  # fault_run <budget> <fault>: unknownEventuallyResolves on the patched tree at that budget
  local f
  f=$(tree "$1" "$dir/faults/$2.patch") || return 1
  label=b$1.fault-$2 tlc "$f" f_run 'PROPERTY q_temporalProps' 'q_temporalProps == unknownEventuallyResolves' "${SWEEP_FAULT_CAP:-1800}"
}
for fault in 17-waits-on-retired-missing-text 20-only-entry-settle-clears-unknown; do
  fault_run "$largest" "$fault"
  if [ "$?" != 13 ]; then
    echo "fault $fault: not caught at budget $largest" | tee -a "$out/sweep.txt"
    continue
  fi
  smallest=0
  while [ "$smallest" -lt "$largest" ]; do
    fault_run "$smallest" "$fault"
    [ "$?" = 13 ] && break
    smallest=$((smallest + 1))
  done
  echo "fault $fault: the smallest budget that catches it is $smallest" | tee -a "$out/sweep.txt"
done
echo '--- sweep.txt'
cat "$out/sweep.txt"
exit 0
