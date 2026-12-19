#!/usr/bin/env bash
# outputs.test.sh: the control of common.sh's own_outputs (README.md). Two runs whose names share
# a prefix, w1b and w1b-resize, write into one OUT: each keeps its files after the other starts,
# and a run that starts again empties only its own directory. The same check over the files a
# run named by prefix in one flat OUT would remove (the cleanup own_outputs replaced) finds the
# other run's file gone, so the check can see the loss it guards against. A name that is a path
# refuses. Runs anywhere bash, git and jq run, in a directory of its own; exits 1 on any wrong
# answer.
set -u
root=$(mktemp -d "${TMPDIR:-/tmp}/cilane-outputs.XXXXXX")
trap 'rm -rf -- "$root"' EXIT
export OUT=$root/out DATA=$root/data BIN=$root/bin TOOLS=$root/tools
# shellcheck source=common.sh
source "$(dirname "$0")/common.sh"
failed=0
judge() {
  if [ "$2" = "$3" ]; then
    echo "CHECK $1: PASS"
  else
    echo "CHECK $1: FAIL (got $2, want $3)"
    failed=1
  fi
}
# kept DIR FILE...: how many of FILE... exist under DIR.
kept() {
  local dir=$1 n=0 f
  shift
  for f in "$@"; do [ -f "$dir/$f" ] && n=$((n + 1)); done
  echo "$n"
}

(own_outputs w1b && echo one > "$OUT/w1b-a-check1.txt")
(own_outputs w1b-resize && echo two > "$OUT/w1b-resize-a-check1.txt")
judge both-runs-keep-their-files "$(kept "$root/out" w1b/w1b-a-check1.txt w1b-resize/w1b-resize-a-check1.txt)" 2
(own_outputs w1b)
judge a-run-again-empties-only-its-own "$(kept "$root/out" w1b/w1b-a-check1.txt w1b-resize/w1b-resize-a-check1.txt)" 1
judge a-run-again-starts-its-checks-afresh "$(wc -c < "$root/out/w1b/checks.jsonl")" 0

flat=$root/flat
mkdir -p "$flat"
echo one > "$flat/w1b-a-check1.txt"
echo two > "$flat/w1b-resize-a-check1.txt"
rm -f -- "$flat/w1b"-*
judge control-a-flat-prefix-cleanup-loses-the-other-runs-file "$(kept "$flat" w1b-resize-a-check1.txt)" 0

for name in "" null . .. a/b ../out; do
  if (own_outputs "$name") > /dev/null; then got=accepted; else got=refused; fi
  judge "a-name-that-is-no-directory-refuses-[$name]" "$got" refused
done
exit "$failed"
