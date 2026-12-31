#!/usr/bin/env bash
# search.sh <seconds each> <setting>...: the states of each setting of every.qnt, four searches at a time
here=$(cd "$(dirname "$0")" && pwd); root=$(git -C "$here" rev-parse --show-toplevel); w=$(mktemp -d); each=$1; shift
row() { awk -v n="$1" -v k="$2" '$0=="  - name: "n{p=1} p&&/^$/{exit} p&&$1==k":"{print $2; exit}' "$root/.github/ci-tools.yaml"; }
get() { curl -fsSL --retry 5 -o "$w/$1" "$(row "$1" primary)" && echo "$(row "$1" digest)  $w/$1" | sha256sum -c - || exit 9; }
for t in quint quint-evaluator apalache temurin-jre; do get $t; done
h=$w/home; mkdir -p $w/bin "$h/rust-evaluator-v$(row quint evaluator_version)" "$h/apalache-dist-$(row quint apalache_version)" $w/jre
install -m755 $w/quint $w/bin/quint
tar xzf $w/quint-evaluator -C "$h/rust-evaluator-v$(row quint evaluator_version)"; tar xzf $w/apalache -C "$h/apalache-dist-$(row quint apalache_version)"; tar xzf $w/temurin-jre -C $w/jre --strip-components=1
export QUINT_HOME=$h JAVA_HOME=$w/jre PATH=$w/bin:$w/jre/bin:$PATH NO_COLOR=1; nproc
jar=$h/apalache-dist-$(row quint apalache_version)/apalache/lib/apalache.jar
s=$(date +%s); mkdir $w/tla; cd "$here/.."
JVM_ARGS="-Xmx4g -Xss16m" quint compile --target=tlaplus --main every --invariant true --apalache-version "$(row quint apalache_version)" --verbosity=0 scratch/every.qnt > $w/tla/every.tla 2> $w/compile.err; echo "compile exit $? in $(($(date +%s)-s)) s"; head -c 600 $w/compile.err
now=$(grep -A8 '^VARIABLE' $w/tla/every.tla | grep -o '^  [A-Za-z0-9_]*now$' | head -1 | tr -d ' ')
one() {
  d=$w/run-$1; mkdir -p $d/meta; cp $w/tla/every.tla $d/; cd $d || exit 9
  printf -- '---- MODULE 1_run ----\nEXTENDS every\none_init == q_init /\\ %s["setting"]["name"] = "%s"\nq_inv == noMessageIsLost /\\ noMessageComesLate /\\ oneHolder /\\ noMessageAtAFormerHolder /\\ noMessageEndsAndGoesOn /\\ noMessageEndsDuringAMove\n====\n' "$now" "$1" > 1_run.tla
  printf 'INIT\none_init\nNEXT\nq_step\nINVARIANT q_inv\nVIEW view\n' > 1_run.cfg
  b=$(date +%s)
  timeout $each java -Xmx8g -Xss515m -XX:+UseParallelGC -Djava.io.tmpdir=$d/meta -cp $jar tlc2.TLC -deadlock -workers 4 -metadir $d/meta 1_run.tla > tlc.txt 2>&1
  x=$?
  echo "SETTING $1: exit $x in $(($(date +%s)-b)) s; $(grep "distinct states found" tlc.txt | tail -1 | grep -o "[0-9,]* states generated.*") $(grep -o "depth of the complete.*\|Invariant.*violated" tlc.txt | tail -1)"
  if grep -q "is violated" tlc.txt; then sed -n '/is violated/,$p' tlc.txt | head -c 60000 > trace.txt; echo "TRACE $1"; cat trace.txt; echo "END $1"; fi
  rm -rf $d/meta
}
export -f one; export w now jar each
printf '%s\n' "$@" | xargs -P 4 -I{} bash -c 'one {}'
