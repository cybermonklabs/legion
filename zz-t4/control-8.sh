#!/usr/bin/env bash
# control-8.sh: "let new text of the server take the comment of the text before it, and (6) fails", in two forms.
# 8a breaks both steps that keep a comment off new text. 8b also lets the trial writer go on where the server's own copy reads wrong,
# so that the comparison of the 6,000 trials judges it.
set -uo pipefail
root=$(cd "$(dirname "$0")/.." && pwd) here=$root/zz-t4/control-8 second=${RT_SECOND_ROOT:?}
echo "HEAD $(git -C "$root" rev-parse HEAD) of $(git -C "$root" rev-parse HEAD^), BASE $(git -C "$second" rev-parse HEAD)"
sed 's/^for set in first edges second; do$/for set in first; do/' "$root/packages/envoy/scripts/comment-trials.sh" >"$root/packages/envoy/scripts/one-set.sh"
[[ $(grep -c '^for set in first; do$' "$root/packages/envoy/scripts/one-set.sh") == 1 ]] || { echo 'BAD: no single set'; exit 5; }
trials() { # <label>
  local out=/work/out/$1 rc
  mkdir -p "$out"
  OUT=$out bash "$root/packages/envoy/scripts/one-set.sh" >"$out.log" 2>&1; rc=$?
  echo "RESULT control $1 | the trials of the set first | want exit 1, got $rc"
  grep -vE '^ +(worse|better) |^\+ |^$' "$out.log" | grep -vE 'packages installed|postinstall' | tail -45 | cut -c1-300
}
page() { # <label>
  local out rc
  out=$(cd "$root/packages/envoy" && go test $([[ ! -x scripts/nats-server-stamp.sh ]] || scripts/nats-server-stamp.sh) -tags testhooks -count=1 -v -timeout 25m -run '^TestPagesKeepTheirTextAfterFiftyRewrites$' ./internal/dispatch/docs 2>&1 </dev/null); rc=$?
  echo "RESULT $1 | TestPagesKeepTheirTextAfterFiftyRewrites | exit $rc"
  grep -E '^\s*--- |_test\.go:[0-9]+|^panic|build failed|\.go:[0-9]+:[0-9]+' <<<"$out" | cut -c1-420 | awk 'NR<=14'
}
page 'head'
git -C "$root" apply "$here/8a.patch" || { echo 'BAD: 8a does not apply'; exit 5; }
page 'control 8a'
trials 8a
git -C "$root" apply "$here/8b-guard-off.patch" || { echo 'BAD: 8b does not apply'; exit 5; }
trials 8b
echo 'CONTROL 8 done'
