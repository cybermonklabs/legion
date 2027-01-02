#!/usr/bin/env bash
# usage: system-case.sh --binaries DIR --program omp|claude-code --case [SCRIPT/]CASE [--run RUN] --evidence DIR
#   Runs one case of a file scripts/e2e/agent-*.runs, or `up`, on a copy of the whole system of its own, which
#   agent-system.ts starts on this machine, with the scripted model. --binaries is what agent-system-build.sh made.
#   The last line is "CASE PROGRAM PASS|FAIL|UNKNOWN scripted-model REASON", and it exits 0, 1 or 2.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)

binaries='' program='' case='' run='' evidence=''
while [ "$#" -gt 0 ]; do
  case $1 in
    --binaries) binaries=${2:-}; shift 2 ;;
    --program) program=${2:-}; shift 2 ;;
    --case) case=${2:-}; shift 2 ;;
    --run) run=${2:-}; shift 2 ;;
    --evidence) evidence=${2:-}; shift 2 ;;
    *) sed -n '/^# usage: /,/^set /{/^#/s/^# \{0,1\}//p}' "$0" >&2; exit 2 ;;
  esac
done

verdict=UNKNOWN closing='' judged='' model='' progress=''
undecided() { closing=$1; exit 2; }
finish() {
  local code
  trap - EXIT
  set +e
  for each in $model $progress; do kill "$each" 2>/dev/null; done
  if [ -s "$evidence/copy.log" ]; then
    copy=$(sed -n 1p "$evidence/copy.log")
    if [ -d "$copy" ]; then
      cp -r "$copy/logs" "$evidence/services"
      cp -r "$copy/node/logs" "$evidence/pods"
      cp "$copy/legion.yaml" "$evidence/legion.yaml"
    fi 2>/dev/null
  fi
  case $judged in
    0) verdict=PASS code=0 closing=${closing:-the case holds} ;;
    1) verdict=FAIL code=1 closing=${closing:-the case does not hold} ;;
    *) verdict=UNKNOWN code=2 closing=${closing:-a step of the system did not work} ;;
  esac
  printf '%s %s %s scripted-model %s\n' "$case${run:+:$run}" "$program" "$verdict" "$(tr '\n' ' ' <<<"$closing" | cut -c1-400)"
  exit "$code"
}
trap finish EXIT
trap 'closing="it was ended by a signal"; exit 2' INT TERM

case $program in omp | claude-code) ;; *) undecided "--program is omp or claude-code" ;; esac
[ -n "$case" ] || undecided "--case is needed"
[ -s "$binaries/commit" ] || undecided "--binaries is not what agent-system-build.sh made"
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd)

scripts='agent-*'
case $case in */*) scripts=${case%%/*} case=${case#*/} ;; esac
if [ "$case" = up ]; then
  steps=$root/scripts/e2e/kind-case/up.json
  command=("$root/scripts/e2e/kind-case/up.sh" "$evidence/case")
else
  # shellcheck disable=SC2086 # the pattern names several files
  line=$(sed -n "s/^\(alone\|kind\) //; / --program $program / { / --case $case\( \|\$\)/p; }" "$root"/scripts/e2e/$scripts.runs |
    { if [ -n "$run" ]; then grep -E -- " --run $run( |\$)"; else sed -n 1p; fi; } | sed -n 1p)
  [ -n "$line" ] || undecided "no file scripts/e2e/agent-*.runs has the case $case${run:+ with the run $run} for $program"
  script=${line%% *}
  spec=$(sed -n 's/.* --spec-file \([^ ]*\).*/\1/p' <<<"$line")
  for steps in "$root/scripts/e2e/${script%.sh}-steps/${run:-$case}-$program.json" "$root/scripts/e2e/${script%.sh}-steps/${run:-$case}.json" \
    "$root/scripts/e2e/${spec%.md}.model.json" "$root/scripts/e2e/${script%.sh}-steps/$(basename "${spec%.md}").json"; do
    [ ! -r "$steps" ] || break
  done
  [ -r "$steps" ] || undecided "no list of steps for the scripted model: $steps"
  command=("$root/scripts/e2e/$script" --program "$program" --case "$case" ${run:+--run "$run"}
    ${spec:+--spec-file "$root/scripts/e2e/$spec"} --run-dir "$evidence/case")
fi

settings=$evidence/settings.yaml
roles=implementer
[ "$run" != architect-hangs ] || roles='architect, implementer'
printf 'admission_cap: 10\nacp_roles: [%s]\n' "$roles" >"$settings"
if [ "$case" = hung-call ]; then
  printf 'tool_call_limit_seconds: 120\nmodel_call_limit_seconds: 240\nwait_call_limit_seconds: 480\n' >>"$settings"
fi

bun "$root/scripts/e2e/lib/scripted-model.ts" --listen 127.0.0.1:8790 --steps "$steps" --log "$evidence/model.jsonl" >"$evidence/model.log" 2>&1 &
model=$!
export KIND_CASE_MODEL_LOG=$evidence/model.jsonl MODEL_TOKEN_COMMAND='printf scripted'

ran() {
  local answered=0
  "$@" 2>&1 | tee "$evidence/case.log" || answered=$?
  printf '%s\n' "$answered" >"$evidence/answered"
  return "$answered"
}
export -f ran

# tell_progress prints one line each minute, since the evidence of a case leaves its machine only at the end.
tell_progress() {
  local copy logs
  while sleep 60; do
    copy=$(sed -n 1p "$evidence/copy.log" 2>/dev/null)
    logs=$copy/node/logs
    printf 'CASE-NOW %s model calls %s, pods %s; daemon: %s\n' "$(date -u +%H:%M:%S)" "$(wc -l <"$evidence/model.jsonl" 2>/dev/null)" \
      "$(find "$copy/node/running" -name '*.json' -printf '%f ' 2>/dev/null)" \
      "$(cat "$logs"/legion_legion-daemon-*/*.log 2>/dev/null | grep -E '"level":"(WARN|ERROR)"' | tail -n 1 | cut -c1-400)"
  done
}
tell_progress &
progress=$!
export evidence
# shellcheck disable=SC2016 # the inner shell reads its own arguments
bun "$root/scripts/e2e/agent-system.ts" --binaries "$binaries" --program "$program" --settings "$settings" \
  --model http://127.0.0.1:8790 -- bash -o pipefail -c 'ran "$@"' case "${command[@]}" 2>&1 | tee "$evidence/copy.log" || true
[ -s "$evidence/answered" ] || undecided "the copy did not start: $(grep -v '^$' "$evidence/copy.log" | tail -n 2)"
judged=$(<"$evidence/answered")
closing=$(awk '/^(ok|FAIL|UNKNOWN|skipped)[ :]/ { said = $0; next } said ~ /^FAIL/ && /^[^{]/ && length(said) < 300 { said = said "; " $0 } END { print said }' "$evidence/case.log")
[ -n "$closing" ] || closing=$(sed -n '$p' "$evidence/case.log")
