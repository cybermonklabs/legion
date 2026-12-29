#!/usr/bin/env bash
# Every test of internal/daemon and internal/workflow that goes through a listing or a reconcile, on this
# tree and on its parent: both run the same names, and the difference is what this change does.
set -u
ROOT=$PWD; mkdir -p "${TMPDIR:=/tmp}"; W=$(mktemp -d -p "$TMPDIR"); P=$(git log -1 --format=%P)
git fetch -q --depth 1 https://github.com/cybermonklabs/legion.git "$P" || exit 2
mkdir "$W/base" && git archive "$P" | tar -x -C "$W/base" || exit 2
K='reconcile|[lL]isting|ListIssues|board\.lists|newBusRig|newLiveProof|OpenConsumers|openWorkflow|bootClaimConsumers|writeBoard|repositoryRig|DispatchPosition|DispatchTarget|catchUp|holdRelease|pollHold|startDaemon|bootsOn|booted'
one() { # <tree name> <tree> <package>
  local t=$2/packages/daemon/internal/$3 o=$W/$1-$3; mkdir "$o"
  (cd "$2/packages/daemon" && go test -vet=off -c -o "$o/bin" "./internal/$3") || { echo "== $1 $3 does not build"; exit 2; }
  (cd "$t" && grep -lE "$K" *_test.go | xargs grep -hoE '^func Test[A-Za-z0-9_]+' | sed 's/^func //' | grep -v '^TestMain$' | sort -u) > "$o/names"
  (cd "$t" && "$o/bin" -test.list '.*') 2>/dev/null | grep '^Test' | sort -u | comm -12 - "$o/names" > "$o/run"
  split -n r/${PARTS:-24} "$o/run" "$o/part-"
  ls "$o"/part-* | xargs -P ${PAR:-6} -I{} bash -c 'cd "$1"; [ -s "{}" ] || exit 0; "$2/bin" -test.v -test.timeout 900s -test.parallel 4 -test.run "^($(paste -sd"|" "{}"))\$" > "{}.out" 2>&1; echo $? > "{}.exit"' _ "$t" "$o"
  cat "$o"/part-*.out | tr -d '\026' | grep -aE '^--- (PASS|FAIL|SKIP): ' | awk '{print $2, $3}' | tr -d ':' | sort -u > "$o/result"
  cat "$o"/part-*.out | tr -d '\026' | grep -aE '^ *--- FAIL: ' | awk '{print $3}' | sort -u > "$o/fails"
  echo "== $1 $3: $(wc -l < "$o/run") tests asked for, $(grep -c ^PASS "$o/result") pass, $(grep -c ^FAIL "$o/result") fail, $(grep -c ^SKIP "$o/result") skip; processes that ended by a panic or their deadline: $(grep -laE '^panic:' "$o"/part-*.out | wc -l)"
}
for p in workflow daemon; do one h1 "$ROOT" $p; one base "$W/base" $p
  echo "== $p: fails on h1 alone"; comm -23 "$W/h1-$p/fails" "$W/base-$p/fails"
  echo "== $p: fails on the base alone"; comm -13 "$W/h1-$p/fails" "$W/base-$p/fails"
  echo "== $p: fails on both"; comm -12 "$W/h1-$p/fails" "$W/base-$p/fails"
  echo "== $p: tests of h1 alone"; comm -23 "$W/h1-$p/run" "$W/base-$p/run"; echo "== $p: tests of the base alone"; comm -13 "$W/h1-$p/run" "$W/base-$p/run"
  echo "== $p: not decided on h1"; awk '{print $2}' "$W/h1-$p/result" | sort -u | comm -23 "$W/h1-$p/run" -
  # A test that fails on this tree alone runs five times by itself on each tree.
  comm -23 "$W/h1-$p/fails" "$W/base-$p/fails" | cut -d/ -f1 | sort -u | while read -r n; do for w in h1 base; do T=$W/$w; [ $w = h1 ] && T=$ROOT
    (cd "$T/packages/daemon/internal/$p" && "$W/$w-$p/bin" -test.v -test.count=5 -test.timeout 600s -test.run "^$n\$") > "$W/again" 2>&1
    echo "again $n on $w: $(grep -acE '^--- PASS' "$W/again") of 5 pass"; [ $w = h1 ] && grep -aE '_test.go:[0-9]+: ' "$W/again" | sort | uniq -c | sort -rn | head -3 | cut -c1-400; done; done
done
