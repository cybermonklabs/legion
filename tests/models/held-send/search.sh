#!/bin/bash
# usage: tlc4.sh <module> [seconds] [workers] [heap]: search one instance whole for `safe`
cd "$(dirname "$0")"; export QUINT_HOME="$PWD/quint-home" BUN_INSTALL_CACHE_DIR="$PWD/bun" JAVA_HOME=${JAVA_HOME:?a Java 21 runtime}; export PATH="$JAVA_HOME/bin:$PATH" JVM_ARGS="-Xmx1g"
w="tla/v4-$1"; rm -rf "$w"; mkdir -p "$w"; cp tla/Apalache.tla tla/Variants.tla "$w/"
flock "$PWD/compile.lock" bunx @informalsystems/quint@0.35.0 compile v4/exhaustive.qnt --main $1 --target tlaplus --invariant safe > "$w/$1.tla" 2>"$w/err" || { echo "$1 COMPILE $(tail -1 $w/err)"; exit 1; }
printf 'INIT q_init\nNEXT q_step\nINVARIANT q_inv\n' > "$w/$1.cfg"; cd "$w"
timeout ${2:-600} java -XX:+UseParallelGC -Xmx${4:-4g} -cp ../tla2tools.jar tlc2.TLC -workers ${3:-3} -deadlock -metadir meta -config $1.cfg $1.tla > out.txt 2>&1; rc=$?
n=$(grep -oE '[0-9,]+ distinct states found' out.txt | tail -1); dep=$(grep -oE 'depth of the complete state graph search is [0-9]+' out.txt | grep -oE '[0-9]+$')
if grep -q 'No error has been found' out.txt; then v="HOLDS, whole (depth $dep)"; elif grep -q 'is violated' out.txt; then v="FAILS in $(grep -c '^State ' out.txt) states"; else v="UNFINISHED rc=$rc"; fi
echo "$1 $v, $n"; rm -rf meta
