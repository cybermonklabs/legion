#!/bin/bash
# runs in the pod: each named test file alone, on one or both trees; prints the red rows
H=$(pwd); O=$(mktemp -d)
for T in $H $RT_SECOND_ROOT; do (cd $T && /work/bin/rt-npm-cache bun install --frozen-lockfile > $O/install.log 2>&1) || { tail -20 $O/install.log; exit 1; }; done
run() { # tree name file
  local p=${3#packages/}; p=${p%%/*}; local f=${3#packages/$p/}; local l=$O/$2-$(echo $3 | tr / _).log
  (cd $1/packages/$p && timeout 1500 bun test --timeout 60000 --preload @legion/test-fixtures/row-deadline $f > $l 2>&1; echo "$2 $3 exit $? $(grep -E '^ *[0-9]+ (pass|fail)$' $l | tr -s ' ' | tr '\n' ' ')" >> $O/ends)
}
export -f run; export O
for T in $H:head ${RT_SECOND_ROOT:+$RT_SECOND_ROOT:base}; do for f in $FILES; do echo "${T%:*} ${T#*:} $f"; done; done | xargs -P ${JOBS:-8} -L 1 bash -c 'run "$0" "$1" "$2"'
sort $O/ends
for l in $O/*.log; do n=$(basename $l .log); grep "^(fail)" $l | sed "s/ \[[0-9.]*m*s\]$//; s/^/RED $n /"; done
if [ -n "$DETAIL" ]; then for l in $O/head-*.log; do grep -q "^(fail)\|^error:" $l && { echo "== $l"; grep -vE '^\s*[0-9]+ \||^\(pass\)' $l | cut -c1-400; }; done | head -${DETAIL}; fi
