#!/usr/bin/env bash
# Reads the logs run.sh leaves in its out directory into summary.md, which it also prints:
#
#   summarize.sh <out directory> <head> <names file> [<controls file>]
#
# For each named test: the shard api_test_shards_test dealt it to, the target whose log holds its
# own --- PASS line at the head, that target's status, and whether its wrapper's shard-tests.txt
# lists it; for a test that does not hold, why, with its target's first error lines. For each other
# target that did not pass: whether its shard holds none of the named tests and it failed for that
# alone, or else its first error lines. For each control: each named test's outcome under the
# patch, and for each test the control names, its --- FAIL line and its own output lines that match
# the control's regex. Exit 0 when each named test passed once, in the target its shard falls to,
# no target failed otherwise, and each control's tests fail as it names; else 1.
set -uo pipefail
export LC_ALL=C

usage='usage: summarize.sh <out directory> <head> <names file> [<controls file>]'
out=${1:?$usage}
head=${2:?$usage}
names_file=${3:?$usage}
controls_file=${4:-}
pkg=packages/envoy/internal/dispatch/api
name=$(basename "$out")
mapfile -t names < <(awk -F'\t' 'NF { print $1 }' "$names_file")
mapfile -t labels < <(cat "$out/targets.txt" 2>/dev/null)
shards=${#labels[@]}
error_re='--- (FAIL|SKIP): |^FAIL|panic: |fatal error: |WARNING: DATA RACE|database_skips=|database-skips.sh: |wrapper.sh: the inner|wrapper.sh: .*fail|case cap: |; cap [0-9]+([.][0-9]+)? s( |$)|Encountered error|^ERROR: '

label_of() { awk -F'\t' -v t="$1" '$1 == t { print ($2 == "" ? "named" : $2); exit }' "$names_file"; }
# status <run> <target>: what bazel test's summary said of the target in that run.
status() {
  tr -d '\r' 2>/dev/null <"$out/$1.log" | awk -v l="//$pkg:$2" '$1 == l { s = ($2 == "(cached)") ? $3 : $2; if (s == "NO") s = "NO STATUS"; if (s == "FAILED" && $3 == "TO") s = "FAILED TO BUILD" }
    END { print (s == "" ? "no status" : s) }'
}
plain() { tr -d '\026\r' <"$1"; }
first_lines() { awk -v n="$1" 'NR <= n'; }
logs() { compgen -G "$out/$1/api_test*/test.log" || true; }
# output <run> <target>: the target's test.log, or else the output bazel test printed for it.
output() {
  if [[ -f $out/$1/$2/test.log ]]; then
    plain "$out/$1/$2/test.log"
  else
    plain "$out/$1.log" 2>/dev/null | awk -v head="==================== Test output for //$pkg:$2:" '
      $0 == head && !done { p = 1; next } p && /^=+$/ { p = 0; done = 1 } p { print }'
  fi
}
# error_lines <run> <target>: the target's first error lines, joined on one line.
error_lines() {
  local lines
  lines=$(output "$1" "$2" | awk -v re="$error_re" '
    /^=== (RUN|CONT|NAME|PAUSE) / { current = $3; next }
    {
      text = $0
      framed = active[current] || index(text, "\017")
      if (index(text, "\017")) active[current] = 1
      if (index(text, "\016")) delete active[current]
      gsub(/[\017\016]/, "", text)
      sub(/^[[:space:]]*/, "", text)
      if (framed) { if (na < 5) assertion[++na] = "Go assertion: " text }
      else if (text ~ re) { if (nt < 5) target[++nt] = "target: " text }
      else if (text ~ /_test[.]go:[0-9]+: / &&
        text !~ /^[^[:space:]]+_test[.]go:[0-9]+: storetest: dispatch_test_run_[0-9a-f]+_[0-9a-f]+ cloned from (dispatch_template_run_[0-9a-f]+_[0-9a-f]+|dispatch_shared_v1_[0-9a-f]+_[0-9a-f]+) in ([0-9]+([.][0-9]+)?(h|m|s|ms|µs|ns))+$/)
        if (nd < 5) diagnostic[++nd] = "diagnostic: " text
    }
    END {
      for (i = 1; i <= nt && shown < 5; i++) { print target[i]; shown++ }
      for (i = 1; i <= na && shown < 5; i++) { print assertion[i]; shown++ }
      for (i = 1; i <= nd && shown < 5; i++) { print diagnostic[i]; shown++ }
    }' | cut -c1-300 | paste -sd '|' - | sed 's/|/ ⏎ /g')
  if [[ -n $lines ]]; then
    printf '%s' "$lines"
  elif [[ ! -f $out/$1/$2/test.log ]]; then
    printf 'no test.log of %s was copied to %s/, and %s.log holds no output of it' "$2" "$1" "$1"
  else
    printf 'its test.log holds no error line'
  fi
}
empty_target() {
  plain "$1" | awk -v re="$error_re" '
    $0 == "database_skips=UNKNOWN" { next }
    /^database-skips[.]sh: / && index($0, "holds no test of github.com/sjawhar/envoy/internal/dispatch/api that passed or failed, so no skip was counted") { empty = 1; next }
    /^wrapper[.]sh: the inner passed, and its check packages\/envoy\/scripts\/database_skips_check failed [(]status 1[)] over / { next }
    /Encountered error during test run: exit status 1$/ { next }
    $0 ~ re || /_test[.]go:[0-9]+: |^[[:space:]]*=== (RUN|CONT|NAME|PAUSE) / { bad = 1 }
    END { exit !empty || bad }'
}
pass_targets() {
  local f
  for f in $(logs "$1"); do
    plain "$f" | grep -E "^[[:space:]]*--- PASS: $2 \(" | first_lines 0 && basename "$(dirname "$f")"
  done
}
own_line() {
  local f line
  for f in $(logs "$1"); do
    if line=$(plain "$f" | grep -E "^[[:space:]]*--- $3: $2 \(" | first_lines 1); then
      printf '%s\n' "$line"
      return 0
    fi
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
      { sub(/^\017/, ""); sub(/\016$/, "") }
      cur == t && $0 ~ re { print }'
  done
}
deal_log=$out/deal/api_test_shards_test/test.log
deal_shard() { plain "$deal_log" 2>/dev/null | awk -v t="$1" '$1 == "shard-partition-check:" && $2 == "deal" && $4 == t { print $3 }'; }
target_of() { if (($1 == 1)); then echo api_test; else echo "api_test_shard_$1"; fi; }
step_exit() { awk -F'\t' -v n="$1" '$1 == n && $2 ~ /^exit / { e = $2 } END { print (e == "" ? "not run" : e) }' "$out/steps.tsv" 2>/dev/null; }

verdict=0
positive_rows="" why=""
for test in "${names[@]}"; do
  shard=$(deal_shard "$test")
  dealt="not dealt"
  [[ -n $shard ]] && dealt=$(target_of "$shard")
  mapfile -t passed < <(pass_targets positive "$test")
  listed=no
  grep -qx "$test" "$out/positive/$dealt/test.outputs/shard-tests.txt" 2>/dev/null && listed=yes
  line="" target_status="-"
  if ((${#passed[@]} == 1)); then
    line=$(plain "$out/positive/${passed[0]}/test.log" | grep -E "^[[:space:]]*--- PASS: $test \(" | first_lines 1)
    target_status=$(status positive "${passed[0]}")
  fi
  ok=no
  [[ ${#passed[@]} == 1 && ${passed[0]} == "$dealt" && $listed == yes && $target_status == PASSED ]] && ok=yes
  positive_rows+="| \`$test\` | ${shard:-?} of $shards | \`$dealt\` (its shard-tests.txt lists it: $listed) | ${passed[*]:-none} | $target_status | \`${line:-no --- PASS line}\` | $ok |"$'\n'
  [[ $ok == yes ]] && continue
  verdict=1
  if [[ -z $shard ]]; then
    if [[ -f $deal_log ]]; then
      why+="- \`$test\`: the deal names no shard for it. "
    else
      why+="- \`$test\`: no deal: deal/api_test_shards_test/test.log was not copied (deal step $(step_exit deal)). "
    fi
  else
    why+="- \`$test\`: its target \`$dealt\` is $(status positive "$dealt"): $(error_lines positive "$dealt"). "
  fi
  ((${#passed[@]} <= 1)) || why+="Its --- PASS line is in ${#passed[@]} targets. "
  why+=$'\n'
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
  if [[ $st == FAILED && -f $log && -f $list ]] &&
    ! grep -xF -f <(printf '%s\n' "${names[@]}") "$list" | first_lines 0 && empty_target "$log"; then
    reason=$(plain "$log" | grep -oE 'holds no test of [^ ]+ that passed or failed' | first_lines 1)
    quiet+="\`$target\` ($reason); "
  else
    unexpected+="| \`$target\` | $st | $(error_lines positive "$target") |"$'\n'
    verdict=1
  fi
done

control_sections=""
control_dirs=""
if [[ -n $controls_file ]]; then
  while IFS= read -r patch; do
    stem=${patch##*/}
    stem=control-${stem%.patch}
    control_dirs+=", \`$stem/\`, $(step_exit "$stem")"
    patch_path=$(dirname "$controls_file")/$patch
    heading=$(awk -F'\t' -v p="$patch" '$1 == p { print $2; exit }' "$controls_file")
    what=$(awk -F'\t' -v p="$patch" '$1 == p { print $3; exit }' "$controls_file")
    shown=$(awk -F'\t' -v p="$patch" '$1 == p { print $5; exit }' "$controls_file")
    section="### Control: $heading"$'\n\n'"\`${patch##*/}\` (sha256 \`$(sha256sum "$patch_path" | cut -d' ' -f1)\`):"$'\n\n''```diff'$'\n'"$(cat "$patch_path")"$'\n''```'$'\n\n'
    if [[ -z $(logs "$stem") ]]; then
      section+="No test log of this run was copied; its build's first errors: $(plain "$out/$stem.log" 2>/dev/null | grep -E '^ERROR: ' | first_lines 5 | cut -c1-300 | paste -sd '|' - | sed 's/|/ ⏎ /g')"$'\n\n'
      verdict=1
    fi
    for test in "${names[@]}"; do
      regex=$(awk -F'\t' -v p="$patch" -v t="$test" '$1 == p && $4 == t { print $5; exit }' "$controls_file")
      failed=$(own_line "$stem" "$test" FAIL)
      passed_line=$(own_line "$stem" "$test" PASS)
      lines=$(own_lines "$stem" "$test" "${regex:-$shown}" | sed 's/^[[:space:]]*//' | first_lines 6 | cut -c1-600)
      outcome="did not run"
      [[ -n $passed_line ]] && outcome=PASS
      [[ -n $failed ]] && outcome=FAIL
      held="-"
      if [[ -n $regex ]]; then
        held=no
        [[ -n $failed && -n $lines ]] && held=yes
        [[ $held == yes ]] || verdict=1
      fi
      section+="#### \`$test\` ($(label_of "$test")): $outcome; fails on $what: $held"$'\n\n'
      [[ -z $failed ]] || section+="\`$failed\`"$'\n\n'
      [[ -z $lines ]] || section+='```'$'\n'"$lines"$'\n''```'$'\n\n'
      if [[ $held == no ]]; then
        shard=$(deal_shard "$test")
        [[ -z $shard ]] || section+="Its target \`$(target_of "$shard")\` under this control: $(status "$stem" "$(target_of "$shard")"): $(error_lines "$stem" "$(target_of "$shard")")"$'\n\n'
      fi
    done
    control_sections+=$section
  done < <(awk -F'\t' 'NF && !seen[$1]++ { print $1 }' "$controls_file")
fi
controls_note=""
[[ -z $control_dirs ]] || controls_note="; then with each control's patch applied$control_dirs"
{
  printf '## %s at %s\n\n' "$name" "$head"
  printf -- '- Command, run in the head'\''s checkout (`positive/`, %s%s):\n\n  `%s`\n\n' \
    "$(step_exit positive)" "$controls_note" "$(cat "$out/command.txt" 2>/dev/null)"
  printf -- '- The shard targets of the race binary, from `bazel query`: %s; `api_test_shards_test` dealt the binary'\''s tests to them (`deal/api_test_shards_test/test.log`, %s%s).\n\n' \
    "$shards" "$(step_exit deal)" "$([[ -f $deal_log ]] || echo ', not copied')"
  printf '### Each named test at the head\n\n| Test | Shard (deal) | Target it falls to | Target(s) with its --- PASS | Target status | Its own line | Holds |\n| --- | --- | --- | --- | --- | --- | --- |\n%s\n' "$positive_rows"
  [[ -z $why ]] || printf 'Named tests that do not hold:\n\n%s\n' "$why"
  printf 'Targets that ran none of the named tests and failed for that alone: %s\n\n' "${quiet:-none}"
  [[ -z $unexpected ]] || printf 'Targets that failed otherwise:\n\n| Target | Status | First error lines |\n| --- | --- | --- |\n%s\n' "$unexpected"
  printf '%s' "$control_sections"
  if ((verdict == 0)); then
    printf 'Verdict: pass: each named test passed in the target its shard falls to%s.\n' "${controls_file:+, and under each control each test it names fails on what it names}"
  else
    printf 'Verdict: FAIL: see the tables above.\n'
  fi
} >"$out/summary.md"
cat "$out/summary.md"
exit "$verdict"
