#!/usr/bin/env bash
# One case of "an agent goes on after a part of Legion was lost" on staging, with a real agent.
#
#   agent-recovery.sh --program omp|claude-code --case CASE --spec-file FILE --run-dir DIR
#   agent-recovery.sh --self-test
#
# CASE is lost-disk, kept-disk or suspended-pod; the guide scripts/e2e/docs/agent-recovery.md says what each does.
#
# The issue is made, started, read and cleaned up by staging-run.ts, with its STAGING_RUN_* settings.
#
# Exit 0: the case holds. Exit 1: it does not. Exit 2: UNKNOWN, the run did not show the case. Exit 3: the project cannot
# show the case.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=scripts/e2e/lib/agent-run.sh
. "$root/scripts/e2e/lib/agent-run.sh"

# Claude Code writes a message of its own for a call that was cut off, and an answer of its own when it loads a
# conversation or when a request failed. Neither is a word of Legion or of the model. A message that Oh My Pi wrote by
# itself has a name.
# shellcheck disable=SC2016
talk='
  def said: .kind == "message" and (.name // "") == "" and (.text | test("^The user doesn.t want to proceed with this tool use|^\\[Request interrupted by user") | not);
  def acts: .kind == "call" or .kind == "answer" and (.text | test("^(No response requested[.]$|API Error)") | not);
  def commits: [.[] | select(.kind == "result") | .text | capture("agent-recovery-commit (?<sha>[0-9a-f]{40})") | .sha];
  def open_calls: [.[] | select(.kind == "result") | .id] as $done
    | [.[] | select(.kind == "call" and (.text | contains(": agent-recovery-call;")) and (.id | IN($done[]) | not))];'

# disk_reading DIR: what the readings before and after the fault say, for judge_disk.
disk_reading() {
  local file files=()
  for file in work-before agents-before pod-before talk-before commit-before pushed fault \
    work-after agents-after pod-after talk-after commit-after; do
    files+=(--slurpfile "${file//-/_}" "$1/$file.json")
  done
  jq -n "${files[@]}" "$talk"'
    def agent($work; $agents; $pod): ([$agents[]? | select(.role == "implementer")] | first) as $agent |
      {pod: $pod.uid, restarts: $pod.restarts, conversation: $agent.conversation,
        task: ([$work.attempts[] | select(.definition.role == "implementer" and .report == null) | .id] | first)};
    def line: [.at, .kind, .id, .text];
    $fault[0] as $from | $talk_after[0] as $talk |
    ([$talk | to_entries[] | select(.value | .at > $from and said) | .key] | first) as $told |
    ([$talk | to_entries[] | select($told != null and .key > $told and (.value | acts)) | .key] | first) as $next |
    agent($work_before[0]; $agents_before[0]; $pod_before[0]) as $before |
    {commit: {sha: ($talk_before[0] | commits | last), before: $commit_before[0].held, pushed: $pushed[0], after: $commit_after[0].held},
      ran: ($talk_before[0] | open_calls != []),
      before: $before,
      lost: ($talk_before[0] | map(line) - ($talk | map(line)) | length),
      after: (agent($work_after[0]; $agents_after[0]; $pod_after[0]) + {reported: any($work_after[0].attempts[]; .id == $before.task and .report != null)}),
      prompts: [$talk[:$next // ($talk | length)][] | select(.at > $from and said) | .text],
      early: ([$talk[:$told][] | select(.at > $from and acts) | .at - $from] | max),
      goes_on: ($next != null and any($talk[$next:][]; .kind == "call"))}'
}

judge_disk() {
  jq -r --arg case "$1" '
    ($case == "lost-disk") as $lost | (.prompts | join("\n")) as $first |
    [
      (if any(.before.pod, .before.task, .before.conversation, .commit.sha; . == null) then "UNKNOWN the agent or its commit before the fault is missing" else empty end),
      (if .ran | not then "UNKNOWN no command of the agent ran when the fault began" else empty end),
      (if .early != null and .early <= 10 then "UNKNOWN the agent did something within 10 seconds of the fault, and nobody can say whether the old program or the new one did it" else empty end),
      (if .commit.before != true then "UNKNOWN the disk did not hold the commit before the fault" else empty end),
      (if .commit.pushed != false then "UNKNOWN GitHub has the commit, or nobody could say whether it has it" else empty end),
      if $lost then
        (if .after.pod == .before.pod then "UNKNOWN the pod was not lost" else empty end),
        (if .after.pod != null and .commit.after != false then "UNKNOWN the new pod holds the commit, or nobody could read its disk" else empty end)
      else
        (if .after.pod != null and .after.pod != .before.pod then "UNKNOWN the pod was replaced, so its disk did not stay"
          elif .after.pod != null and .after.restarts == .before.restarts then "UNKNOWN the launcher did not start again" else empty end),
        (if .after.pod == .before.pod and .commit.after != true then "UNKNOWN the disk does not hold the commit any more, or nobody could read it" else empty end)
      end
    ] as $missing |
    if $missing != [] then $missing[] else
      (if .after.pod == null then "no pod of the issue runs after the fault" else empty end),
      (if .after.conversation != .before.conversation then "the conversation of the agent was \(.before.conversation) and is \(.after.conversation)" else empty end),
      (if .lost > 0 then "the conversation has lost \(.lost) of the lines that it had before the fault" else empty end),
      (if .after.task != .before.task and (.after.reported | not) then "the task of the agent was \(.before.task) and is \(.after.task)" else empty end),
      (if .early != null then "the agent worked before Legion told it anything" else empty end),
      (if .prompts == [] then "no new turn of the agent began, so it stays idle"
        elif $lost then
          (if $first | contains("Your workspace was made anew at ") | not then "the first request to the model does not say that the workspace is new" else empty end),
          (if $first | contains("commits that you had not pushed before are gone") | not then "the first request to the model does not say that the unpushed work is lost" else empty end)
        elif $first | test("workspace was made anew|had not pushed before are gone") then "the first request to the model says that the workspace is new, and the disk stayed" else empty end),
      (if .goes_on then empty else "the agent ran no command after the fault" end)
    end' "$2"
}

# plant CASE: the same run in which Legion made the fault of the case: it said nothing of a new disk, or it spoke of one
# that is not there. judges_plant CASE DIR says whether the judge names that fault in the readings of this run.
plant() {
  jq --arg case "$1" '.prompts |= if $case == "lost-disk" then map(select(contains("workspace was made anew") | not)) + ["Go on with your work."]
    else . + ["Your workspace was made anew at 2027-01-01T00:00:00Z. The files and commits that you had not pushed before are gone."] end'
}
judges_plant() {
  local said
  plant "$1" <"$2/run.json" >"$2/planted.json" && said=$(judge_disk "$1" "$2/planted.json") || return 1
  case $1 in
    lost-disk) [[ $said == *"does not say that the workspace is new"*"does not say that the unpushed work is lost"* ]] ;;
    kept-disk) [[ $said == *"says that the workspace is new, and the disk stayed"* ]] ;;
  esac
}

self_test() {
  local faults=0 each sha=0123456789abcdef0123456789abcdef01234567
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
  put() { printf '%s' "$2" >"$work/$1.json"; }
  local note='Your workspace was made anew at 2027-01-02T03:00:00Z. The files and commits that you had not pushed before are gone, whatever this conversation says of them.'
  local cut='{"at":1100,"id":"2","kind":"result","text":"[Request interrupted by user for tool use]"},{"at":1101,"kind":"answer","text":"No response requested."}'
  local told='{"at":1102,"kind":"message","text":"A turn of yours was interrupted: the program that runs you ended in the middle of it."}'
  local goes='{"at":1110,"id":"3","kind":"call","text":"{\"command\":\"dispatch task start\"}"}' later='{"at":1120,"kind":"message","text":"Your workspace was made anew at"}'
  local before='{"at":10,"kind":"message","text":"a task waits"},{"at":20,"id":"1","kind":"result","text":"agent-recovery-commit '$sha'"},{"at":900,"id":"2","kind":"call","text":"{\"command\":\": agent-recovery-call; for\"}"}'
  good() {
    put fault 1000
    put work-before '{"attempts":[{"id":"T","definition":{"role":"implementer"},"report":null}]}'
    put agents-before '[{"role":"architect","conversation":"A"},{"role":"implementer","conversation":"C"}]'
    put pod-before '{"uid":"P","restarts":0}'
    put talk-before "[$before]"
    put commit-before '{"held":true}'
    put pushed false
    cp "$work/work-before.json" "$work/work-after.json"
    cp "$work/agents-before.json" "$work/agents-after.json"
    if [ "$1" = lost-disk ]; then
      put pod-after '{"uid":"Q","restarts":0}'
      put commit-after '{"held":false}'
      put talk-after "[$before,$cut,$(jq -cn --arg text "$note" '{at: 1102, kind: "message", $text}'),$told,$goes]"
    else
      put pod-after '{"uid":"P","restarts":1}'
      put commit-after '{"held":true}'
      put talk-after "[$before,$cut,$told,$goes,$later]"
    fi
  }
  # expect CASE WANTED-WORDS [FILE CONTENT]...: the judge says the words, or nothing where they are empty.
  expect() {
    local said of=$1 want=$2
    good "$of"
    shift 2
    while [ $# -gt 0 ]; do
      put "$1" "$2"
      shift 2
    done
    said=$(disk_reading "$work" >"$work/run.json" && judge_disk "$of" "$work/run.json") || said='the judge does not run'
    if { [ -z "$want" ] && [ -n "$said" ]; } || [[ $said != *"$want"* ]]; then
      printf 'FAIL self-test %s, want "%s", got "%s"\n' "$of" "$want" "$said" >&2
      faults=1
    fi
  }
  for each in lost-disk kept-disk; do
    expect "$each" ""
    judges_plant "$each" "$work" || { printf 'FAIL self-test %s: the judge does not see its planted fault\n' "$each" >&2; faults=1; }
    expect "$each" "" work-after '{"attempts":[{"id":"T","definition":{"role":"implementer"},"report":{"id":"r"}}]}'
    expect "$each" "UNKNOWN the agent or its commit" agents-before '[]'
    expect "$each" "UNKNOWN the agent or its commit" talk-before '[{"at":900,"id":"2","kind":"call","text":"{\"command\":\": agent-recovery-call; for\"}"}]'
    expect "$each" "UNKNOWN no command of the agent ran" talk-before "[$before,{\"at\":950,\"id\":\"2\",\"kind\":\"result\",\"text\":\"1\"}]"
    expect "$each" "UNKNOWN the disk did not hold the commit before" commit-before '{"held":false}'
    expect "$each" "UNKNOWN GitHub has the commit" pushed true
    expect "$each" "UNKNOWN GitHub has the commit" pushed null
    expect "$each" "no pod of the issue runs" pod-after null commit-after null agents-after '[]'
    expect "$each" "the conversation of the agent was C and is D" agents-after '[{"role":"implementer","conversation":"D"}]'
    expect "$each" "the task of the agent was T and is U" work-after '{"attempts":[{"id":"U","definition":{"role":"implementer"},"report":null}]}'
    expect "$each" "so it stays idle" talk-after "[$before,$cut]"
    expect "$each" "the agent ran no command after the fault" talk-after "[$before,$cut,$told]"
    expect "$each" "the agent ran no command after the fault" talk-after "[$before,$cut,$told,{\"at\":1110,\"kind\":\"answer\",\"text\":\"I wait.\"}]"
    expect "$each" "the conversation has lost 3 of the lines" talk-after "[$cut,$told,$goes]"
    expect "$each" "the task of the agent was T and is null" work-after '{"attempts":[{"id":"U","definition":{"role":"implementer"},"report":{"id":"r"}}]}'
    good "$each"
    expect "$each" "the agent worked before Legion told it anything" talk-after "$(jq -c '[.[:3][], {at: 1101, id: "9", kind: "call", text: "{}"}, .[3:][]]' "$work/talk-after.json")"
    good "$each"
    expect "$each" "UNKNOWN the agent did something within 10 seconds" talk-after "$(jq -c '[.[:3][], {at: 1001, id: "9", kind: "call", text: "{}"}, .[3:][]]' "$work/talk-after.json")"
  done
  expect lost-disk "does not say that the workspace is new" talk-after "[$before,$cut,$told,$goes]"
  expect lost-disk "does not say that the workspace is new" talk-after "[$before,$cut,$told,$goes,$later]"
  expect lost-disk "does not say that the workspace is new" talk-after "[$before,${told/\"kind\"/\"name\":\"agent\",\"kind\"},$(jq -cn --arg text "$note" '{at: 1103, kind: "message", name: "developer", $text}'),${told/1102/1104},$goes]"
  expect lost-disk "so it stays idle" talk-after "[$before,$(jq -cn --arg text "$note" '{at: 1103, kind: "message", name: "agent", $text}')]"
  expect lost-disk "does not say that the unpushed work is lost" talk-after "[$before,${later/1120/1102},$goes]"
  expect lost-disk "UNKNOWN the pod was not lost" pod-after '{"uid":"P","restarts":0}'
  expect lost-disk "UNKNOWN the new pod holds the commit" commit-after '{"held":true}'
  expect lost-disk "UNKNOWN the new pod holds the commit" commit-after null
  expect kept-disk "says that the workspace is new, and the disk stayed" talk-after "[$before,$cut,${later/1120/1102},$goes]"
  expect kept-disk "UNKNOWN the pod was replaced" pod-after '{"uid":"Q","restarts":0}'
  expect kept-disk "UNKNOWN the launcher did not start again" pod-after '{"uid":"P","restarts":0}'
  expect kept-disk "UNKNOWN the disk does not hold the commit any more" commit-after '{"held":false}'
  rm -rf "$work"
  [ "$faults" = 0 ] || return 1
  echo "ok self-test"
}

program='' case='' spec='' dir=''
while [ $# -gt 0 ]; do
  case $1 in
    --self-test) self_test; exit ;;
    --program) program=$2; shift 2 ;;
    --case) case=$2; shift 2 ;;
    --spec-file) spec=$2; shift 2 ;;
    --run-dir) dir=$2; shift 2 ;;
    *) unknown "argument $1" ;;
  esac
done
case $case in
  lost-disk | kept-disk | suspended-pod) ;;
  *) unknown "case '$case'" ;;
esac
[ -n "$program" ] && [ -n "$dir" ] && [ -r "$spec" ] || unknown "--program, --spec-file and --run-dir are needed"
case $program in
  omp | claude-code | codex) ;;
  *) unknown "only the conversations of omp, claude-code and codex can be read, not those of $program" ;;
esac
[ -x "${AGENT_STAGING:-}" ] || unknown "AGENT_STAGING names no executable"
self_test >/dev/null || unknown "the judges do not see their own faults"
trap - EXIT

# keep NAME READING...: writes a reading to DIR/NAME.json, and leaves the last one there when it fails.
keep() {
  staging read "$issue" "${@:2}" >"$dir/reading.json" && mv "$dir/reading.json" "$dir/$1.json"
}
# github PATH: the status of GitHub's answer, or of the answer of the stand-in that a copy of the system has.
github() {
  if [ "${STAGING_RUN_TARGET:-}" = scratch ]; then
    curl --silent --output /dev/null --write-out '%{http_code}' "$STAGING_RUN_GITHUB_URL/$1"
  else
    gh api --hostname github.com --include "$1" 2>/dev/null | sed -n '1s/^HTTP[^ ]* \([0-9]*\).*/\1/p'
  fi
}
# pushed_now SHA: true or false, and nothing when GitHub does not say it. The repository itself must be readable, since
# GitHub answers 404 for one that is hidden too.
pushed_now() {
  [ "$(github "repos/$repo")" = 200 ] || return 1
  case $(github "repos/$repo/commits/$1") in
    200) echo true ;;
    404 | 422) echo false ;;
    *) return 1 ;;
  esac
}
# committed: the implementer has printed its commit and runs its long command since 5 seconds or more.
committed() {
  keep talk-before conversation && jq -e --argjson now "$(date +%s)" "$talk"'
    commits != [] and any(open_calls[]; $now - .at >= 5 and $now - .at <= 150)' "$dir/talk-before.json" >/dev/null
}
went_on() {
  keep talk-after conversation && jq -e --slurpfile fault "$dir/fault.json" "$talk"'
    ([to_entries[] | select(.value | .at > $fault[0] and said) | .key] | first) as $told | $told != null and any(.[$told:][]; .kind == "call")' "$dir/talk-after.json" >/dev/null
}
after_fault() {
  keep pod-after pod && keep work-after work && keep agents-after agents && keep talk-after conversation && keep commit-after commit "$commit"
}

read_program='' agents=''
begin_run "agent-recovery-$program-$case"
if [ "$case" = suspended-pod ]; then
  staging read "$issue" setting >"$dir/setting.json" || unknown "the daemon's setting cannot be read"
  runtime=$(jq -er '.runtime | if type == "object" then keys[0] else . end | strings' "$dir/setting.json") || unknown "the daemon's setting names no runtime"
  [ "$runtime" != actors ] || unknown "the runtime actors can suspend a pod, and this case cannot read a suspended pod yet"
  printf 'skipped %s %s: the daemon runs its pods with the runtime %s, which suspends none\n' "$program" "$case" "$runtime"
  exit 3
fi

repo=$(jq -er .target.repo "$dir/manifest.json") || unknown "the run names no repository"
within 3600 "Dispatch has the start of an implementer" works_now || unknown "no implementer started"
within 900 "the implementer runs $program" runs || unknown "the implementer runs ${read_program:-no program that anybody saw}, not $program"
within 1800 "the implementer has a commit that it did not push, and runs a command" committed || unknown "the implementer made no commit, or ran no command after it"
commit=$(jq -er "$talk commits | last" "$dir/talk-before.json") || unknown "the commit has no ID"
{ keep pod-before pod && keep work-before work && keep agents-before agents && keep commit-before commit "$commit"; } || unknown "nobody can read the agent before the fault"
pushed_now "$commit" >"$dir/pushed.json" || unknown "GitHub does not say whether it has the commit $commit"
date +%s >"$dir/fault.json"
if [ "$case" = lost-disk ]; then
  staging "do" "$issue" lose-pod >/dev/null || unknown "the pod was not deleted"
else
  staging "do" "$issue" kill launcher >/dev/null || unknown "the launcher was not ended"
fi
within 1200 "the agent works again" went_on || true
if ! within 300 "the agent was read after the fault" after_fault; then
  keep pod-after pod || unknown "nobody can read the pod after the fault"
  jq -e '. == null' "$dir/pod-after.json" >/dev/null || unknown "nobody can read the agent after the fault"
  keep work-after work || unknown "nobody can read the work after the fault"
  echo '[]' | tee "$dir/agents-after.json" >"$dir/talk-after.json"
  echo null >"$dir/commit-after.json"
fi
disk_reading "$dir" >"$dir/run.json" || unknown "the readings cannot be joined"
jq -c . "$dir/run.json"
wrong=$(judge_disk "$case" "$dir/run.json") || unknown "the observations cannot be read"
if [ -z "$wrong" ]; then
  judges_plant "$case" "$dir" || unknown "the judge does not see the planted fault in the readings of this run"
  printf 'control %s %s: red with the planted fault\n' "$program" "$case"
fi
conclude "$program $case" "$wrong"
