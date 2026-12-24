#!/usr/bin/env bash
# Reads the logs run.sh leaves in its out directory into summary.md, which it also prints:
#
#   summarize.sh <out directory> <head>
#
# For each test of names.txt: the shard api_test_shards_test dealt it to, the target whose log holds
# its own --- PASS line at the head, that target's status, and whether its wrapper's
# shard-tests.txt lists it. For each other target that did not pass: whether its shard holds none
# of the named tests and it failed for that alone. Under cap-10000.patch: each named test's outcome,
# and for each test names.txt marks cap its --- FAIL line and its own assertion lines that name
# total. Exit 0 when each named test passed once, in the target its shard falls to, no target
# failed otherwise, and each cap test fails on total or total_capped under the patch; else 1.
set -uo pipefail
export LC_ALL=C

out=${1:?usage: summarize.sh <out directory> <head>}
head=${2:?usage: summarize.sh <out directory> <head>}
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
pkg=packages/envoy/internal/dispatch/api
patch=$here/cap-10000.patch
mapfile -t names < <(awk -F'\t' 'NF { print $1 }' "$here/names.txt")
mapfile -t caps < <(awk -F'\t' '$2 == "cap" { print $1 }' "$here/names.txt")
mapfile -t labels < <(cat "$out/targets.txt" 2>/dev/null)
shards=${#labels[@]}

# status <run> <target>: what bazel test's summary said of the target in that run.
status() {
  tr -d '\r' <"$out/$1.log" 2>/dev/null | awk -v l="//$pkg:$2" '$1 == l { s = ($2 == "(cached)") ? $3 : $2; if (s == "NO") s = "NO STATUS"; if (s == "FAILED" && $3 == "TO") s = "FAILED TO BUILD" }
    END { print (s == "" ? "no status" : s) }'
}
plain() { tr -d '\026\r' <"$1"; }
logs() { compgen -G "$out/$1/api_test*/test.log" || true; }
# pass_targets <run> <test>: each target whose log holds the test's own --- PASS line.
pass_targets() {
  local f
  for f in $(logs "$1"); do
    plain "$f" | grep -qE "^[[:space:]]*--- PASS: $2 \(" && basename "$(dirname "$f")"
  done
}
own_line() {
  local f
  for f in $(logs "$1"); do
    plain "$f" | grep -m1 -E "^[[:space:]]*--- $3: $2 \(" && return 0
  done
  return 1
}
# own_lines <run> <test> <regex>: the lines of the test's own output that match regex, attributed
# by go test -v's === RUN / CONT / NAME / PAUSE lines to the test at the root of their name.
own_lines() {
  local f
  for f in $(logs "$1"); do
    plain "$f" | awk -v t="$2" -v re="$3" '
      /^=== (RUN|CONT|NAME|PAUSE) / { n = $3; sub(/\/.*/, "", n); cur = n; next }
      cur == t && $0 ~ re { print }'
  done
}
deal_shard() { plain "$out/deal/api_test_shards_test/test.log" 2>/dev/null | awk -v t="$1" '$1 == "shard-partition-check:" && $2 == "deal" && $4 == t { print $3 }'; }
target_of() { if (($1 == 1)); then echo api_test; else echo "api_test_shard_$1"; fi; }

verdict=0
positive_rows=""
for name in "${names[@]}"; do
  shard=$(deal_shard "$name")
  dealt="not dealt"
  [[ -n $shard ]] && dealt=$(target_of "$shard")
  mapfile -t passed < <(pass_targets positive "$name")
  listed=no
  grep -qx "$name" "$out/positive/$dealt/test.outputs/shard-tests.txt" 2>/dev/null && listed=yes
  line="" target_status="-"
  if ((${#passed[@]} == 1)); then
    line=$(plain "$out/positive/${passed[0]}/test.log" | grep -m1 -E "^[[:space:]]*--- PASS: $name \(")
    target_status=$(status positive "${passed[0]}")
  fi
  ok=no
  [[ ${#passed[@]} == 1 && ${passed[0]} == "$dealt" && $listed == yes && $target_status == PASSED ]] && ok=yes
  [[ $ok == yes ]] || verdict=1
  positive_rows+="| \`$name\` | ${shard:-?} of $shards | \`$dealt\` (its shard-tests.txt lists it: $listed) | ${passed[*]:-none} | $target_status | \`${line:-no --- PASS line}\` | $ok |"$'\n'
done

# A target whose shard holds none of the named tests runs none, and its database_skips_check then
# finds no completed test and fails it: that failure is the method's, not a test's.
quiet="" unexpected=""
for label in "${labels[@]}"; do
  target=${label##*:}
  log=$out/positive/$target/test.log
  list=$out/positive/$target/test.outputs/shard-tests.txt
  st=$(status positive "$target")
  [[ $st == PASSED ]] && continue
  if [[ $st == FAILED && -f $log && -f $list ]] && ! grep -qxF -f <(printf '%s\n' "${names[@]}") "$list" &&
    ! plain "$log" | grep -qE '^[[:space:]]*--- FAIL: '; then
    reason=$(plain "$log" | grep -m1 -oE 'holds no test of [^ ]+ that passed or failed' ||
      plain "$log" | grep -m1 -oE 'case cap: [^.]*|wrapper.sh: the inner passed[^.]*' || echo 'see its log')
    quiet+="\`$target\` ($reason); "
  else
    unexpected+="| \`$target\` | $st | $(plain "$log" 2>/dev/null | grep -m3 -E -e '--- FAIL: |database_skips=|wrapper.sh: ' | tr '\n' ' ' | cut -c1-400) |"$'\n'
    verdict=1
  fi
done

control_rows=""
for name in "${names[@]}"; do
  kind=named
  for c in "${caps[@]}"; do [[ $c != "$name" ]] || kind="a 1,001-match test"; done
  failed=$(own_line control "$name" FAIL || true)
  passed_line=$(own_line control "$name" PASS || true)
  assertions=$(own_lines control "$name" '_test[.]go:[0-9]+: .*total' | sed 's/^[[:space:]]*//' | head -n 6 | cut -c1-600)
  outcome="did not run"
  [[ -n $passed_line ]] && outcome=PASS
  [[ -n $failed ]] && outcome=FAIL
  held="-"
  if [[ $kind != named ]]; then
    held=no
    [[ -n $failed && -n $assertions ]] && held=yes
    [[ $held == yes ]] || verdict=1
  fi
  control_rows+="#### \`$name\` ($kind): $outcome; fails on total or total_capped: $held"$'\n\n'
  [[ -z $failed ]] || control_rows+="\`$failed\`"$'\n\n'
  [[ -z $assertions ]] || control_rows+='```'$'\n'"$assertions"$'\n''```'$'\n\n'
done

step_exit() { awk -F'\t' -v n="$1" '$1 == n && $2 ~ /^exit / { e = $2 } END { print (e == "" ? "not run" : e) }' "$out/steps.tsv" 2>/dev/null; }
{
  printf '## cb-totals at %s\n\n' "$head"
  printf -- '- Command, run in the head'\''s checkout and then with `cap-10000.patch` applied (`positive/`, %s; `control/`, %s):\n\n  `%s`\n\n' \
    "$(step_exit positive)" "$(step_exit control)" "$(cat "$out/command.txt" 2>/dev/null)"
  printf -- '- The shard targets of the race binary, from `bazel query`: %s; `api_test_shards_test` dealt the binary'\''s tests to them (`deal/api_test_shards_test/test.log`, %s).\n\n' \
    "$shards" "$(step_exit deal)"
  printf '### Each named test at the head\n\n| Test | Shard (deal) | Target it falls to | Target(s) with its --- PASS | Target status | Its own line | Holds |\n| --- | --- | --- | --- | --- | --- | --- |\n%s\n' "$positive_rows"
  printf 'Targets that ran none of the named tests and failed for that alone: %s\n\n' "${quiet:-none}"
  [[ -z $unexpected ]] || printf 'Targets that failed otherwise:\n\n| Target | Status | Lines |\n| --- | --- | --- |\n%s\n' "$unexpected"
  printf '### Control: the count capped at 10,000\n\n`cap-10000.patch` (sha256 `%s`):\n\n```diff\n%s\n```\n\n%s' \
    "$(sha256sum "$patch" | cut -d' ' -f1)" "$(cat "$patch")" "$control_rows"
  if ((verdict == 0)); then
    printf 'Verdict: pass: each named test passed in the target its shard falls to, and each 1,001-match test fails on total or total_capped under the patch.\n'
  else
    printf 'Verdict: FAIL: see the tables above.\n'
  fi
} >"$out/summary.md"
cat "$out/summary.md"
exit "$verdict"
