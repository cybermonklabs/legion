#!/usr/bin/env bash
# tests/models/plan-workflow/tlc.sh [--heap <size>] [--workers <n>] <hold|violation> <module.qnt> <trace file> <property>...
#
# One TLC run of the deep run (README.md, "Run it"): the jobs of .github/workflows/ci-job-models.yaml call it, and a
# build Job calls it with the same arguments. Run it from the model's directory, or name the module by its path.
#
# It transpiles the main module once, as the old runner did (tools/models/internal/runner/tlc.go on main):
# `quint compile --target=tlaplus --main <module> --invariant true`, which calls the Apalache command that `quint
# verify --backend=tlc` calls and writes the same TLA+, and with `--invariant true` leaves Quint's own `q_inv` out. The
# module's name is its file's name, as Quint's default `--main` takes it, and each property the run checks is a
# definition of the module by its own name (`val <name> = wf::<name>`). It writes a wrapper module that extends the
# transpiled one, and the wrapper's .cfg beside it: `INIT q_init`, `NEXT q_step` and one `INVARIANT` line for each
# property, so that TLC's message names the property that broke. Then it runs TLC from Apalache's jar:
#   java -Xmx<heap> -Xss515m -cp <apalache.jar> tlc2.TLC -deadlock -workers <n> -metadir <dir> \
#     -dumpTrace json <trace file> <wrapper>
# with a heap of 12G and 4 workers unless --heap and --workers say otherwise (gen/deadends.ts's TLC settings, for
# GitHub's runner of 4 CPUs and 16 GB).
#
# It prints the module, the properties, each command, TLC's own output, the count of distinct states and the time.
# It passes only when TLC's exit status is the result the first argument names. TLC's exit statuses are those of
# tlc2.output.EC.ExitStatus (https://github.com/tlaplus/tlaplus, tlatools/org.lamport.tlatools/src/tlc2/output/EC.java):
# SUCCESS 0, the model checked to the end with no property broken; VIOLATION_SAFETY 12, an invariant broken. Any other
# status fails either way: 10, 11, 13 and 14 are another kind of violation (an assumption, a deadlock, which -deadlock
# turns off, a liveness property, an assertion), 75 to 77 a failed evaluation, 150 to 153 and 255 an error, and a run
# that a signal or a deadline ended has a status of its own too. Exit 0: the run gave the expected result. Exit 1: it
# did not, or a tool failed. Exit 2: the arguments or the environment.
#
# On a violation, TLC prints the trace in its output, which this script passes through to the log, and writes it as
# JSON to the trace file (TLC's -dumpTrace json), which stays at that path; the script names that path. A run that
# breaks nothing leaves no trace file. The trace file's path is made absolute, since TLC writes it relative to the
# directory Java runs in.
#
# TLC runs Java: set MODELS_JAVA=1 only in CI or in a build Job, never in a development pod, with the settings that
# `.github/actions/install-model-tools/install.sh --java <tools dir>` prints (QUINT, QUINT_HOME, JAVA_HOME,
# APALACHE_VERSION) in the environment.
set -euo pipefail

say() { printf 'tlc.sh: %s\n' "$*"; }
refuse() {
  printf 'tlc.sh: %s\n' "$*" >&2
  exit 2
}
usage() {
  refuse "usage: tlc.sh [--heap <size>] [--workers <n>] <hold|violation> <module.qnt> <trace file> <property>..."
}

heap=12G
workers=4
while [[ $# -gt 0 && $1 == --* ]]; do
  case $1 in
    --heap)
      [[ $# -ge 2 && $2 =~ ^[1-9][0-9]*[mMgG]$ ]] || refuse "--heap takes a size such as 12G, got '${2-}'"
      heap=$2
      shift 2
      ;;
    --workers)
      [[ $# -ge 2 && $2 =~ ^[1-9][0-9]*$ ]] || refuse "--workers takes a count of at least 1, got '${2-}'"
      workers=$2
      shift 2
      ;;
    *) usage ;;
  esac
done
[[ $# -ge 4 ]] || usage
expected=$1
file=$2
trace=$3
shift 3
properties=("$@")

case $expected in
  hold | violation) ;;
  *) refuse "the expected result is hold or violation, got '$expected'" ;;
esac
module=$(basename -- "$file" .qnt)
[[ $file == *.qnt && -f $file ]] || refuse "no Quint module at '$file'"
[[ $module =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || refuse "'$file' names no Quint module: its name is the module's"
for property in "${properties[@]}"; do
  [[ $property =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || refuse "'$property' is no property's name"
done
# A violate property runs alone, so that its break is its own.
[[ $expected == hold || ${#properties[@]} == 1 ]] || refuse "a run that must break names one property"

if [[ ${MODELS_JAVA-} != 1 ]]; then
  refuse "tlc.sh runs TLC: set MODELS_JAVA=1 only in CI or in a build Job, never in a development pod"
fi
missing=()
for name in QUINT QUINT_HOME JAVA_HOME APALACHE_VERSION; do
  [[ -n ${!name-} ]] || missing+=("$name")
done
if [[ ${#missing[@]} -gt 0 ]]; then
  refuse "the environment lacks ${missing[*]}: export what" \
    "'.github/actions/install-model-tools/install.sh --java <tools dir>' prints (README.md, \"Run it\")"
fi
java=$JAVA_HOME/bin/java
jar=$QUINT_HOME/apalache-dist-$APALACHE_VERSION/apalache/lib/apalache.jar
[[ -x $java ]] || refuse "no Java at $java"
[[ -f $jar ]] || refuse "no Apalache jar at $jar"

work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/tlc.XXXXXX")
trap 'rm -rf -- "$work"' EXIT # TLC's states can be large; the log and the trace file hold what a reader needs.
trace=$(realpath -m -- "$trace")
mkdir -p -- "$(dirname -- "$trace")"
rm -f -- "$trace" # A trace file there is from an earlier run.

say "module $module ($file), expected $expected"
say "properties (${#properties[@]}): ${properties[*]}"

# Quint starts Apalache's server for the transpile, with the Java on PATH, and stops it when it exits. The TLA+ is
# Quint's standard output, which begins with its `---- MODULE` line; anything else there is Quint's notice of a
# failure or of a tool it tried to fetch.
compile=("$QUINT" compile --target=tlaplus --main "$module" --invariant true --apalache-version "$APALACHE_VERSION"
  --verbosity=0 "$file")
say "transpile: ${compile[*]}"
started=$SECONDS
if ! PATH="$JAVA_HOME/bin:$PATH" "${compile[@]}" >"$work/$module.tla"; then
  cat -- "$work/$module.tla"
  say "quint compile failed after $((SECONDS - started)) s; expected $expected: fail"
  exit 1
fi
if [[ $(head -c 4 -- "$work/$module.tla") != ---- ]]; then
  cat -- "$work/$module.tla"
  say "quint compile wrote no TLA+ module after $((SECONDS - started)) s; expected $expected: fail"
  exit 1
fi
say "transpiled in $((SECONDS - started)) s"

# A TLA+ module name may begin with a digit and a Quint module name may not, so the wrapper's name is no module's.
wrapper=1_run
printf -- '---- MODULE %s ----\nEXTENDS %s\n====\n' "$wrapper" "$module" >"$work/$wrapper.tla"
{
  printf 'INIT q_init\nNEXT q_step\n'
  printf 'INVARIANT %s\n' "${properties[@]}"
} >"$work/$wrapper.cfg"
mkdir -- "$work/meta"

tlc=("$java" "-Xmx$heap" -Xss515m -cp "$jar" tlc2.TLC -deadlock -workers "$workers" -metadir "$work/meta"
  -dumpTrace json "$trace" "$work/$wrapper.tla")
say "TLC: ${tlc[*]}"
started=$SECONDS
set +e
"${tlc[@]}" 2>&1 | tee -- "$work/tlc.out"
status=${PIPESTATUS[0]}
set -e
seconds=$((SECONDS - started))

states=$(grep -oE '[0-9,]+ distinct states found' -- "$work/tlc.out" | tail -n 1 | cut -d ' ' -f 1 || true)
broken=$(sed -n 's/^Error: Invariant \([^ ]*\) is violated.*/\1/p;T;q' -- "$work/tlc.out")
case $status in
  0) result=hold ;;
  12) result=violation ;;
  *) result="no result (TLC's exit status $status)" ;;
esac
say "TLC ended in $seconds s with exit status $status: $result; ${states:-no count of} distinct states"
if [[ $result == violation ]]; then
  say "broken: ${broken:-a property that the output does not name}"
  if [[ -f $trace ]]; then
    say "trace: $trace (TLC's error trace is in its output above)"
  else
    say "TLC wrote no trace file at $trace (its error trace is in its output above)"
  fi
fi
if [[ $result == "$expected" ]]; then
  say "expected $expected: pass"
  exit 0
fi
say "expected $expected: fail"
exit 1
