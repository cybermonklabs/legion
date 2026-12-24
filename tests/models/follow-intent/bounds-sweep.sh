set -u
# Measurement on the heavy-run route, not the manifest's check: TLC over the bound options of
# follow_intent_checks.qnt, with the runner's JVM flags and wrapper shapes (q_inv for the combined
# invariants, q_temporalProps for one temporal property).
#   bounds-sweep.sh split <config> <hostBudget> <envBudget>
#     follow_intent_<config> at those budgets: the combined invariants; if they finish, each temporal
#     property in TEMPORAL's order, then faults 17 and 20 against unknownEventuallyResolves.
#   bounds-sweep.sh guided <config> <cases>...
#     follow_intent_guided_<config> with CASES = Set(<cases>) for each argument (cases joined by commas):
#     the combined invariants, a search for the case (exit 12 when TLC reaches it), the case's temporal
#     property (all five for more than one case), and faults 17 and 20 where the cases hold 1 or 2.
#   bounds-sweep.sh depth <config> <D>...
#     follow_intent_depth_<config> with DEPTH = D for each argument: the combined invariants.
# Each run is capped at CAP seconds (default 3600). TLC exits 0 when the search completes, 12 on an
# invariant violation, 13 on a temporal one; timeout exits 124. OUT names the output directory (default
# /work/fi-out); INVARIANTS_ONLY=1 stops a split run after its invariants, NO_FAULTS=1 leaves out its
# faults, TEMPORAL names its temporal properties in order, CASE_ONLY=1 stops a guided run after its case
# search (INVARIANTS_ONLY=1 after its invariants), and LEAVE_OUT names invariants that the combined run
# leaves out; after a violation whose last state names failure bits, the run repeats without them. DIAG
# names a TLA+ expression that a split or guided run checks as its one invariant instead, ONLY_FAULTS
# names catalog faults that it runs instead, each against the property it violates, PROPS names the
# temporal properties that a guided run checks in place of its case's, and TEMPORAL_ONLY=1 makes a split
# run check only its temporal properties, whatever its invariant run would give.
kind=$1 config=$2
shift 2
out=${OUT:-/work/fi-out}
dir=tests/models/follow-intent
cap=${CAP:-3600}
mkdir -p "$out" /work/tmp
export TMPDIR=/work/tmp
{
  echo "ref=$(git rev-parse HEAD)"
  echo "args=$kind $config $*"
  echo "nproc=$(nproc)"
  date -u +%FT%TZ
  uname -a
  free -m
  df -m /work
} > "$out/host.txt" 2>&1
sha256sum "$dir/follow_intent.qnt" "$dir/follow_intent_checks.qnt" "$dir"/faults/*.patch "$0" | tee "$out/sources.sha256"
installed=$(bash .github/actions/install-model-tools/install.sh --java /work/tmp/model-tools 2> "$out/install-tools.log") || { cat "$out/install-tools.log" >&2; exit 90; }
printf '%s\n' "$installed" > "$out/installed-tools.txt"
while IFS='=' read -r name value; do
  [ -n "$name" ] && export "$name=$value"
done <<< "$installed"
jar=$QUINT_HOME/apalache-dist-$APALACHE_VERSION/apalache/lib/apalache.jar
export PATH=$JAVA_HOME/bin:$PATH
"$JAVA_HOME/bin/java" -version > "$out/java-version.txt" 2>&1
"$QUINT" --version > "$out/quint-version.txt" 2>&1
case $kind in
  split) module=follow_intent_$config ;;
  guided) module=follow_intent_guided_$config ;;
  depth) module=follow_intent_depth_$config ;;
  *) echo "unknown kind $kind" >&2; exit 64 ;;
esac
names=$(python3 - "$dir" "$module" "${LEAVE_OUT:-}" <<'PY'
import re, sys
model = open(f'{sys.argv[1]}/follow_intent.qnt').read()
checks = open(f'{sys.argv[1]}/follow_intent_checks.qnt').read()
body = re.search(r'^  val allSafety =(.*?)\n\n', model, re.M | re.S).group(1)
inv = [n for n in re.findall(r'\w+', body) if n != 'and']
if not set(sys.argv[3].split()) <= set(inv):
    sys.exit(f'LEAVE_OUT names no invariant: {sorted(set(sys.argv[3].split()) - set(inv))}')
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
echo "module: $module; args: $*" | tee "$out/sweep.txt"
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

tree() {  # tree <name> <patch or ""> <pattern=replacement>...: a copy of the model whose module has those values, transpiled
  local name=$1 patch=$2
  shift 2
  local d=/work/tmp/sweep/$name
  rm -rf "$d"
  mkdir -p "$d/$dir"
  cp "$dir/follow_intent.qnt" "$d/$dir/"
  python3 - "$dir/follow_intent_checks.qnt" "$d/$dir/follow_intent_checks.qnt" "$module" "$@" <<'PY' || return 1
import re, sys
text = open(sys.argv[1]).read()
block = re.search(r'^module ' + sys.argv[3] + r' \{\n.*?\n\}', text, re.M | re.S)
changed = block.group(0)
for rule in sys.argv[4:]:
    pattern, replacement = rule.split('=>', 1)
    changed, count = re.subn(pattern, replacement, changed)
    if count != 1:
        sys.exit(f'{pattern} appears {count} times in {sys.argv[3]}')
open(sys.argv[2], 'w').write(text[:block.start()] + changed + text[block.end():])
PY
  if [ -n "$patch" ]; then
    (cd "$d" && git apply -p1 "$OLDPWD/$patch") || { echo "$name: $patch does not apply" >&2; return 1; }
  fi
  local start=$(date +%s)
  compile "$d/$dir" follow_intent_checks.qnt "$module" || return 1
  echo "$name transpile seconds=$(($(date +%s) - start))" >> "$out/sweep.txt"
  (cd "$d/$dir" && sha256sum follow_intent.qnt follow_intent_checks.qnt "$module.tla") | sed "s|^|$name |" >> "$out/trees.sha256"
  echo "$d/$dir"
}

tlc() {  # tlc <tree> <label> <cfg body> <definitions>
  local d=$1 name=$2 cfg=$3 defs=$4 start end code
  printf -- '---- MODULE %s ----\nEXTENDS %s\n%s\n====\n' "$name" "$module" "$defs" > "$d/$name.tla"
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

temporal_run() {  # temporal_run <tree> <label prefix> <property>
  label=$2.$3 tlc "$1" "t_$3" 'PROPERTY q_temporalProps' "q_temporalProps == $3"
}

fault_runs() {  # fault_runs <label prefix> <faults> <pattern=replacement>...: each fault's patched tree against the property it violates
  local prefix=$1 faults=$2 fault f prop
  shift 2
  for fault in $faults; do
    prop=$(grep -m1 -o 'Violates [A-Za-z]*' "$dir/faults/$fault.patch" | cut -d' ' -f2)
    f=$(tree "$prefix-${fault%%-*}" "$dir/faults/$fault.patch" "$@") || { echo "$prefix.fault-$fault: no tree" | tee -a "$out/sweep.txt"; continue; }
    if [[ " $temporal " == *" $prop "* ]]; then
      label=$prefix.fault-$fault tlc "$f" f_run 'PROPERTY q_temporalProps' "q_temporalProps == $prop"
    else
      label=$prefix.fault-$fault tlc "$f" f_run 'INVARIANT q_inv' "q_inv == $prop"
    fi
    case $? in
      12|13) echo "$prefix: fault $fault caught ($prop)" | tee -a "$out/sweep.txt" ;;
      0) echo "$prefix: fault $fault not caught ($prop; search complete)" | tee -a "$out/sweep.txt" ;;
      *) echo "$prefix: fault $fault not decided ($prop)" | tee -a "$out/sweep.txt" ;;
    esac
  done
}
unknown_faults='17-waits-on-retired-missing-text 20-only-entry-settle-clears-unknown'

inv_runs() {  # inv_runs <tree> <label prefix>: the combined invariants; after a violation whose last state names failure
  # bits, the same run without the invariants they name, until a run ends otherwise. inv_code is the last exit.
  local d=$1 prefix=$2 left=${LEAVE_OUT:-} now bits l
  for _ in 1 2 3 4 5 6; do
    now=$(for n in ${inv//\/\\/}; do [[ " $left " == *" $n "* ]] || printf '%s /\\ ' "$n"; done)
    l=$prefix.invariants${left:+-without-$(echo $left | tr ' ' '+')}
    label=$l tlc "$d" inv_run 'INVARIANT q_inv' "q_inv == ${now% /\\ }"
    inv_code=$?
    [ "$inv_code" = 12 ] || return
    bits=$(python3 - "$out/$l.txt" <<'PY'
import re, sys
text = open(sys.argv[1]).read()
found = re.findall(r'failures \|-> (\{[^}]*\})', text)
print(' '.join('idPoolNeverExhausted' if b == 'idPoolExhausted' else b for b in re.findall(r'"(\w+)"', found[-1])) if found else '')
PY
)
    if [ -z "$bits" ]; then
      echo "$l: the last state names no failure bit (a state-predicate invariant is violated)" | tee -a "$out/sweep.txt"
      return
    fi
    echo "$l: violated $bits" | tee -a "$out/sweep.txt"
    left="$left $bits"
  done
}

case $kind in
  split)
    hb=$1 eb=$2
    prefix=h${hb}e${eb}
    rules=("pure val HOST_BUDGET = \\d+=>pure val HOST_BUDGET = $hb" "pure val ENV_BUDGET = \\d+=>pure val ENV_BUDGET = $eb"
      "BUDGET = \\d+\\)=>BUDGET = $((hb + eb)))")
    d=$(tree "$prefix" "" "${rules[@]}") || exit 92
    if [ -n "${DIAG:-}" ]; then
      label=$prefix.diag tlc "$d" diag_run 'INVARIANT q_inv' "q_inv == $DIAG"
      exit 0
    fi
    if [ -n "${ONLY_FAULTS:-}" ]; then
      fault_runs "$prefix" "$ONLY_FAULTS" "${rules[@]}"
      exit 0
    fi
    if [ -n "${TEMPORAL_ONLY:-}" ]; then
      for prop in ${TEMPORAL:-$temporal}; do
        temporal_run "$d" "$prefix" "$prop"
      done
      exit 0
    fi
    inv_runs "$d" "$prefix"
    if [ "$inv_code" != 0 ] && [ "$inv_code" != 12 ]; then
      echo "$prefix: the invariant run did not finish; no temporal run" | tee -a "$out/sweep.txt"
    elif [ -z "${INVARIANTS_ONLY:-}" ]; then
      for prop in ${TEMPORAL:-$temporal}; do
        temporal_run "$d" "$prefix" "$prop"
      done
      [ -n "${NO_FAULTS:-}" ] || fault_runs "$prefix" "$unknown_faults ${FAULTS:-}" "${rules[@]}"
    fi
    ;;
  guided)
    for cases in "$@"; do
      prefix=g${cases//,/}
      rule="pure val CASES = Set\\([^)]*\\)=>pure val CASES = Set(${cases//,/, })"
      d=$(tree "$prefix" "" "$rule") || exit 92
      if [ -n "${ONLY_FAULTS:-}" ]; then
        fault_runs "$prefix" "$ONLY_FAULTS" "$rule"
        continue
      fi
      if [ -n "${CASE_ONLY:-}" ]; then
        label=$prefix.case tlc "$d" case_run 'INVARIANT q_inv' 'q_inv == ~caseReached'
        continue
      fi
      if [ -n "${DIAG:-}" ]; then
        label=$prefix.diag tlc "$d" diag_run 'INVARIANT q_inv' "q_inv == $DIAG"
        continue
      fi
      inv_runs "$d" "$prefix"
      [ -z "${INVARIANTS_ONLY:-}" ] || continue
      label=$prefix.case tlc "$d" case_run 'INVARIANT q_inv' 'q_inv == ~caseReached'
      case $cases in
        1|2|9) props=unknownEventuallyResolves faults=$unknown_faults ;;
        3) props=droppedTopicEventuallyLeavesHead faults= ;;
        4) props=erasedTransferSignalled faults= ;;
        5) props= faults=16-resolved-read-drops-deltas ;;
        6) props= faults=f7-second-store-fault-signal ;;
        7) props= faults=28-rollback-as-forward ;;
        8) props= faults=f8-ask-new-over-lost ;;
        *) props=$temporal faults="$unknown_faults 16-resolved-read-drops-deltas f7-second-store-fault-signal 28-rollback-as-forward f8-ask-new-over-lost" ;;
      esac
      [ -z "${PROPS:-}" ] || props=$PROPS
      for prop in $props; do
        temporal_run "$d" "$prefix" "$prop"
      done
      fault_runs "$prefix" "$faults ${FAULTS:-}" "$rule"
    done
    ;;
  depth)
    for depth in "$@"; do
      d=$(tree "d$depth" "" "pure val DEPTH = \\d+=>pure val DEPTH = $depth") || exit 92
      inv_runs "$d" "d$depth"
    done
    ;;
esac
echo '--- sweep.txt'
cat "$out/sweep.txt"
exit 0
