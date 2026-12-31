#!/usr/bin/env bash
# search.sh <seconds each> <setting>...: the states of each setting of every.qnt, four searches at a time
here=$(cd "$(dirname "$0")" && pwd); root=$(git -C "$here" rev-parse --show-toplevel); w=$(mktemp -d); each=$1; shift
. "$here/tools.sh"
jar=$h/apalache-dist-$(row quint apalache_version)/apalache/lib/apalache.jar
s=$(date +%s); mkdir $w/tla; every=${EVERY:-$here/every.qnt}; cd "$(dirname "$every")"
JVM_ARGS="-Xmx4g -Xss16m" quint compile --target=tlaplus --main every --invariant true --apalache-version "$(row quint apalache_version)" --verbosity=0 "$every" > $w/tla/every.tla 2> $w/compile.err; echo "compile exit $? in $(($(date +%s)-s)) s"; head -c 600 $w/compile.err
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
