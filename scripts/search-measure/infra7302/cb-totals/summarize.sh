#!/usr/bin/env bash
# Reads the logs run.sh leaves in its out directory into summary.md, which it also prints:
#
#   summarize.sh <out directory> <head> <names file> [<controls file>]
#
# For each named test: the shard api_test_shards_test dealt it to, the target whose log holds its
# own --- PASS line at the head, that target's status, and whether its wrapper's shard-tests.txt
# lists it; for a test that does not hold, why, with its target's first error lines.
# For each other executed target that did not pass: its first error lines.
# For each control: each named test's outcome under the patch, its --- FAIL line and its own
# output lines that match the control's regex. Exit 0 when each named test passed once in its
# dealt target, no target failed otherwise, and each control has only its prescribed failures
# with a clean restore; else 1.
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
mapfile -t universe < <(cat "$out/targets.txt" 2>/dev/null)
mapfile -t labels < <(cat "$out/positive/targets.txt" 2>/dev/null)
shards=${#universe[@]}
error_re='--- (FAIL|SKIP): |^FAIL|panic: |fatal error: |WARNING: DATA RACE|database_skips=([1-9]|UNKNOWN)|database-skips.sh: |wrapper.sh: the inner|wrapper.sh: .*fail|case cap: |; cap [0-9]+([.][0-9]+)? s( |$)|Encountered error|^ERROR: '

label_of() { awk -F'\t' -v t="$1" '$1 == t { print ($2 == "" ? "named" : $2); exit }' "$names_file"; }
# status <run> <target>: what bazel test's summary said of the target in that run.
status() {
  tr -d '\r' 2>/dev/null <"$out/$1.log" | awk -v l="//$pkg:$2" '$1 == l { s = ($2 == "(cached)") ? $3 : $2; if (s == "NO") s = "NO STATUS"; if (s == "FAILED" && $3 == "TO") s = "FAILED TO BUILD" }
    END { print (s == "" ? "no status" : s) }'
}
plain() { tr -d '\026\r' <"$1"; }
first_lines() { awk -v n="$1" 'NR <= n'; }
logs() {
  local label file
  while IFS= read -r label; do
    file=$out/$1/${label##*:}/test.log
    [[ ! -f $file ]] || printf '%s\n' "$file"
  done 2>/dev/null <"$out/$1/targets.txt"
}
manifest() {
  [[ -s $out/$1/targets.txt ]] &&
    awk 'NR == FNR { known[$0] = 1; next }
      !($0 in known) || seen[$0]++ { bad = 1 } END { exit bad }' "$out/targets.txt" "$out/$1/targets.txt"
}
event_count() {
  local log count total=0
  while IFS= read -r log; do
    count=$(plain "$log" | awk -v re="$2" '$0 ~ re { n++ } END { print n+0 }') || { echo unread; return 1; }
    total=$((total + count))
  done < <(logs "$1")
  printf '%s\n' "$total"
}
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
membership() {
  [[ -f $out/$1/$2/test.outputs/shard-tests.txt ]] &&
    [[ $(awk -v test="$3" '$0 == test { n++ } END { print n+0 }' "$out/$1/$2/test.outputs/shard-tests.txt") == 1 ]]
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
control_failures() {
  output "$1" "$2" | awk -F'\t' -v patch="$3" '
    NR == FNR {
      if ($1 == patch) { root[++rows] = $4; regex[rows] = $5; prescribed[$4] = 1 }
      next
    }
    /^=== (RUN|CONT|NAME|PAUSE) / { split($0, fields, /[[:space:]]+/); current = fields[3]; next }
    {
      text = $0
      owner = current
      sub(/\/.*/, "", owner)
      opening = index(text, "\017")
      framed = active[current] || opening
      if (opening) active[current] = 1
      if (index(text, "\016")) delete active[current]
      gsub(/[\017\016]/, "", text)
      if (opening) {
        expected = 0
        for (i = 1; i <= rows; i++)
          if (root[i] == owner && text ~ regex[i]) expected = 1
        if (!expected && shown++ < 5) print "assertion: " text
      }
      if (framed) next
      sub(/^[[:space:]]*/, "", text)
      if (text ~ /^--- FAIL: /) {
        split(text, fields, /[[:space:]]+/)
        failed = fields[3]
        sub(/\/.*/, "", failed)
        if (!(failed in prescribed) && shown++ < 5) print "test: " text
      } else if (text ~ /panic: |fatal error: |WARNING: DATA RACE|case cap: |; cap [0-9]+([.][0-9]+)? s( |$)|database_skips=([1-9]|UNKNOWN)|database-skips.sh: |wrapper.sh: the inner|wrapper.sh: .*fail|^ERROR: /)
        if (shown++ < 5) print "target: " text
    }' "$controls_file" -
}
deal_log=$out/deal/api_test_shards_test/test.log
deal_shard() { plain "$deal_log" 2>/dev/null | awk -v t="$1" '$1 == "shard-partition-check:" && $2 == "deal" && $4 == t { print $3 }'; }
target_of() { if (($1 == 1)); then echo api_test; else echo "api_test_shard_$1"; fi; }
step_exit() { awk -F'\t' -v n="$1" '$1 == n && $2 ~ /^exit / { e = $2 } END { print (e == "" ? "not run" : e) }' "$out/steps.tsv" 2>/dev/null; }

verdict=0
evidence=""
for run_name in deal positive; do
  if [[ $(cat "$out/$run_name/raw.exit" 2>/dev/null) != 0 || $(cat "$out/$run_name/collect.exit" 2>/dev/null) != 0 ]]; then
    evidence+="- \`$run_name\`: raw command or evidence collection did not succeed."$'\n'
    verdict=1
  fi
done
if ! manifest positive; then
  evidence+="- \`positive/targets.txt\`: missing, duplicate or outside the queried universe."$'\n'
  verdict=1
fi
for log in "$out/positive"/api_test*/test.log; do
  [[ -f $log ]] || continue
  target=${log%/test.log}
  target=${target##*/}
  if ! grep -qxF "//$pkg:$target" "$out/positive/targets.txt" 2>/dev/null; then
    evidence+="- Retained log for unrequested target \`$target\`."$'\n'
    verdict=1
  fi
done
positive_rows="" why=""
for test in "${names[@]}"; do
  shard=$(deal_shard "$test")
  dealt="not dealt"
  [[ $shard =~ ^[1-9][0-9]*$ ]] && dealt=$(target_of "$shard")
  mapfile -t passed < <(pass_targets positive "$test")
  listed=no
  membership positive "$dealt" "$test" && listed=yes
  runs=$(event_count positive "^[[:space:]]*=== RUN[[:space:]]+$test[[:space:]]*$")
  passes=$(event_count positive "^[[:space:]]*--- PASS: $test [(]")
  skips=$(event_count positive "^[[:space:]]*--- SKIP: $test(/|[[:space:]])")
  line="" target_status="-"
  if ((${#passed[@]} == 1)); then
    line=$(plain "$out/positive/${passed[0]}/test.log" | grep -E "^[[:space:]]*--- PASS: $test \(" | first_lines 1)
    target_status=$(status positive "${passed[0]}")
  fi
  if ((${#passed[@]} > 1)); then
    line="--- PASS in ${#passed[@]} executed targets"
    target_status=$(status positive "$dealt")
  fi
  [[ ! ( $passes =~ ^[0-9]+$ && $passes -gt 1 && ${#passed[@]} == 1 ) ]] || line="--- PASS appears $passes times in one executed target"
  ok=no
  [[ ${#passed[@]} == 1 && ${passed[0]} == "$dealt" && $listed == yes && $target_status == PASSED &&
    $runs == 1 && $passes == 1 && $skips == 0 ]] && ok=yes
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
    why+="- \`$test\`: its dealt target \`$dealt\` is $(status positive "$dealt"); membership: $listed; own RUN/PASS/SKIP counts: $runs/$passes/$skips. "
    [[ $(status positive "$dealt") == PASSED ]] || why+="$(error_lines positive "$dealt"). "
  fi
  ((${#passed[@]} <= 1)) || why+="Its --- PASS line is in ${#passed[@]} targets. "
  why+=$'\n'
done

unexpected=""
for label in "${labels[@]}"; do
  target=${label##*:}
  st=$(status positive "$target")
  [[ $st == PASSED ]] && continue
  unexpected+="| \`$target\` | $st | $(error_lines positive "$target") |"$'\n'
  verdict=1
done

control_sections=""
control_dirs=""
if [[ -n $controls_file ]]; then
  while IFS= read -r patch; do
    stem=${patch##*/}
    stem=control-${stem%.patch}
    if ! manifest "$stem" || [[ $(cat "$out/$stem/collect.exit" 2>/dev/null) != 0 ||
      $(cat "$out/$stem/raw.exit" 2>/dev/null) != 3 || $(cat "$out/$stem/restore.exit" 2>/dev/null) != 0 ]]; then
      evidence+="- \`$stem\`: invalid executed-target manifest, collection failure, non-test mutation exit or failed restore."$'\n'
      verdict=1
    fi
    for log in "$out/$stem"/api_test*/test.log; do
      [[ -f $log ]] || continue
      target=${log%/test.log}
      target=${target##*/}
      if ! grep -qxF "//$pkg:$target" "$out/$stem/targets.txt" 2>/dev/null; then
        evidence+="- \`$stem\`: retained log for unrequested target \`$target\`."$'\n'
        verdict=1
      fi
    done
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
        shard=$(deal_shard "$test")
        dealt="not dealt"
        [[ $shard =~ ^[1-9][0-9]*$ ]] && dealt=$(target_of "$shard")
        runs=$(event_count "$stem" "^[[:space:]]*=== RUN[[:space:]]+$test[[:space:]]*$")
        failures=$(event_count "$stem" "^[[:space:]]*--- FAIL: $test [(]")
        skips=$(event_count "$stem" "^[[:space:]]*--- SKIP: $test(/|[[:space:]])")
        [[ -n $failed && -n $lines && $runs == 1 && $failures == 1 && $skips == 0 &&
          $(status "$stem" "$dealt") == FAILED ]] && membership "$stem" "$dealt" "$test" && held=yes
        [[ $held == yes ]] || verdict=1
      fi
      section+="#### \`$test\` ($(label_of "$test")): $outcome; fails on $what: $held"$'\n\n'
      [[ -z $failed ]] || section+="\`$failed\`"$'\n\n'
      [[ -z $lines ]] || section+='```'$'\n'"$lines"$'\n''```'$'\n\n'
      if [[ $held == no ]]; then
        shard=$(deal_shard "$test")
        [[ ! $shard =~ ^[1-9][0-9]*$ ]] || section+="Its target \`$(target_of "$shard")\` under this control: $(status "$stem" "$(target_of "$shard")"): $(error_lines "$stem" "$(target_of "$shard")")"$'\n\n'
      fi
    done
    section+="Executed control targets and retained diagnostics:"$'\n\n'
    while IFS= read -r label; do
      target=${label##*:}
      st=$(status "$stem" "$target")
      section+="- \`$target\`: $st; $(error_lines "$stem" "$target")."$'\n'
      expected_failure=no
      while IFS= read -r test; do
        if output "$stem" "$target" | grep -E "^[[:space:]]*--- FAIL: $test [(]" | first_lines 0; then
          expected_failure=yes
        fi
      done < <(awk -F'\t' -v p="$patch" '$1 == p { print $4 }' "$controls_file")
      [[ $st == PASSED || ( $st == FAILED && $expected_failure == yes ) ]] || verdict=1
      if extra=$(control_failures "$stem" "$target" "$patch"); then
        if [[ -n $extra ]]; then
          section+="  Unprescribed control failure: $extra"$'\n'
          verdict=1
        fi
      else
        section+="  Could not read control failures."$'\n'
        verdict=1
      fi
    done 2>/dev/null <"$out/$stem/targets.txt"
    section+=$'\n'
    control_sections+=$section
  done < <(awk -F'\t' 'NF && !seen[$1]++ { print $1 }' "$controls_file")
fi
controls_note=""
[[ -z $control_dirs ]] || controls_note="; then with each control's patch applied$control_dirs"
{
  printf '## %s at %s\n\n' "$name" "$head"
  printf -- '- Command, run in the head'\''s checkout (`positive/`, %s%s):\n\n  `%s`\n\n' \
    "$(step_exit positive)" "$controls_note" "$(cat "$out/positive/command.txt" 2>/dev/null)"
  printf -- '- The shard targets of the race binary, from `bazel query`: %s; `api_test_shards_test` dealt the binary'\''s tests to them (`deal/api_test_shards_test/test.log`, %s%s).\n\n' \
    "$shards" "$(step_exit deal)" "$([[ -f $deal_log ]] || echo ', not copied')"
  printf -- '- Executed positive targets: %s of %s (`positive/targets.txt`); unexecuted targets have no verdict.\n\n' "${#labels[@]}" "$shards"
  [[ -z $evidence ]] || printf 'Incomplete command or collection evidence:\n\n%s\n' "$evidence"
  printf '### Each named test at the head\n\n| Test | Shard (deal) | Target it falls to | Target(s) with its --- PASS | Target status | Its own line | Holds |\n| --- | --- | --- | --- | --- | --- | --- |\n%s\n' "$positive_rows"
  [[ -z $why ]] || printf 'Named tests that do not hold:\n\n%s\n' "$why"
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
