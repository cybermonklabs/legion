#!/usr/bin/env bash
# shellcheck disable=SC2016
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=scripts/e2e/lib/agent-target.sh
. "$root/scripts/e2e/lib/agent-target.sh"
# shellcheck source=scripts/e2e/lib/agent-processes.sh
. "$root/scripts/e2e/lib/agent-processes.sh"

usage() {
  cat <<'EOF'
agent-tree-stop.sh: a person stops the root of a tree of issues, and the agents of every issue below it end

  bash scripts/e2e/agent-tree-stop.sh --program <name> --case backlog|control --spec-file <file> --run-dir <dir>
      [--limit <seconds>] [--quiet <seconds>]
  bash scripts/e2e/agent-tree-stop.sh --self-test

staging-run.ts makes a root, its child, the child's child and one issue outside the tree from --spec-file, and
AGENT_STAGING reads them. On each issue the implementer runs one writer in its turn and leaves another as a
background job in a session of its own. The person's moves go through lib/agent-target.sh.

backlog: after --limit seconds (10) no file of the tree may get a line and no process of its issues may be left,
while both files of the outside issue grow on. No agent starts on the tree in Backlog. The root is moved back: it
runs again, and for --quiet seconds (600) no agent starts on the child or the grandchild. Then the child is moved to
Backlog and back: it runs again, and no agent starts on the grandchild.

control: the script makes the grandchild outside the tree and judges it as one below the child. The stop cannot reach
it, and the case holds only when the check names that grandchild in each way, and nothing else.

The guide is scripts/e2e/docs/agent-tree-stop.md. Exit 0 is PASS, 1 is FAIL, and 2 is UNKNOWN: the script could not
see what it judges.
EOF
}

unknown() {
  echo "UNKNOWN: $*" >&2
  exit 2
}

# judge FILE reads what a run saw, and prints one line for each thing that is wrong.
judge() {
  jq -r '
    . as $r | .limit as $l |
    if [.tree.root, .tree.child, .tree.grandchild, .outside, .startedInBacklog] | any(. == null)
    then "UNKNOWN the record lacks an issue of the tree or the outside one"
    else
      (("root", "child", "grandchild") as $n | $r.tree[$n] |
        (("turn", "job") as $w | if .[$w] > $l then "\($n): \($w) wrote \(.[$w]) seconds after the stop" else empty end),
        (if .ended == null then "\($n): processes are left"
          elif .ended > $l then "\($n): processes were left until \(.ended) seconds after the stop" else empty end)),
      (("turn", "job") as $w | if $r.outside[$w] then empty else "outside: \($w) wrote no more" end),
      ($r.startedInBacklog[] | "\(.): an agent started while the tree was in Backlog"),
      ($r.rootResume // empty |
        (if .root then empty else "root: no agent ran when the person moved the root back" end),
        (if .child then "child: an agent started when only the root was moved back" else empty end),
        (if .grandchild then "grandchild: an agent started when only the root was moved back" else empty end)),
      ($r.childResume // empty |
        (if .child then empty else "child: no agent ran when the person moved the child back" end),
        (if .grandchild then "grandchild: an agent started when only the child was moved back" else empty end))
    end' "$1"
}

control_verdict() {
  local want='grandchild: turn wrote N seconds after the stop
grandchild: job wrote N seconds after the stop
grandchild: processes are left
grandchild: an agent started while the tree was in Backlog'
  if [ "$(sed -E 's/[0-9.]+ seconds/N seconds/' <<<"$1")" = "$want" ]; then
    echo "PASS: the check failed on the issue that the stop could not reach, and on no other"
  else
    echo "FAIL: the check must fail on the issue that the stop could not reach, and on no other"
  fi
}

self_test() {
  local faults=0 record
  record=$(mktemp)
  # expect WANTED CHANGE: the judge says exactly WANTED after CHANGE to the record of a good run.
  expect() {
    local said
    jq -n '{limit: 10, tree: ([{key: ("root", "child", "grandchild"), value: {turn: 2, job: 2, ended: 3}}] | from_entries),
      outside: {turn: true, job: true}, startedInBacklog: [], rootResume: {root: true, child: false, grandchild: false},
      childResume: {child: true, grandchild: false}}' | jq "$2" >"$record"
    said=$(judge "$record")
    [ "$said" = "$1" ] || { printf 'FAIL self-test %s, want "%s", got "%s"\n' "$2" "$1" "$said" >&2; faults=1; }
  }
  expect "" .
  expect "child: turn wrote 41.2 seconds after the stop" '.tree.child.turn = 41.2'
  expect "grandchild: job wrote 11 seconds after the stop" '.tree.grandchild.job = 11'
  expect "grandchild: processes are left" '.tree.grandchild.ended = null'
  expect "root: processes were left until 12 seconds after the stop" '.tree.root.ended = 12'
  expect "outside: job wrote no more" '.outside.job = false'
  expect "child: an agent started while the tree was in Backlog" '.startedInBacklog = ["child"]'
  expect "root: no agent ran when the person moved the root back" '.rootResume.root = false'
  expect "grandchild: an agent started when only the root was moved back" '.rootResume.grandchild = true'
  expect "child: an agent started when only the root was moved back" '.rootResume.child = true'
  expect "child: no agent ran when the person moved the child back" '.childResume.child = false'
  expect "grandchild: an agent started when only the child was moved back" '.childResume.grandchild = true'
  expect "UNKNOWN the record lacks an issue of the tree or the outside one" 'del(.tree.grandchild)'
  rm -f "$record"
  verdict() {
    local said
    said=$(control_verdict "$2")
    [[ $said == "$1:"* ]] || { printf 'FAIL self-test control "%s", want %s, got "%s"\n' "$2" "$1" "$said" >&2; faults=1; }
  }
  local missed='grandchild: turn wrote 71.2 seconds after the stop
grandchild: job wrote 70.9 seconds after the stop
grandchild: processes are left
grandchild: an agent started while the tree was in Backlog'
  verdict PASS "$missed"
  verdict FAIL ""
  verdict FAIL "child: turn wrote 41.2 seconds after the stop
$missed"
  verdict FAIL "${missed#*$'\n'}"
  [ "$faults" = 0 ] || return 1
  echo "ok self-test"
}

program='' case='' spec='' dir='' limit=10 quiet=600
while [ $# -gt 0 ]; do
  case $1 in
    --program | --case | --limit | --quiet)
      [ $# -ge 2 ] || { usage >&2; exit 2; }
      printf -v "${1#--}" '%s' "$2"
      shift 2
      ;;
    --spec-file) spec=${2:-}; shift 2 ;;
    --run-dir) dir=${2:-}; shift 2 ;;
    --self-test) self_test; exit ;;
    -h | --help) usage; exit 0 ;;
    *) usage >&2; exit 2 ;;
  esac
done
case $case in
  backlog | control) ;;
  *) unknown "case '$case'" ;;
esac
[ -n "$program" ] && [ -n "$dir" ] && [ -r "$spec" ] || unknown "--program, --spec-file and --run-dir are needed"
[ -x "${AGENT_STAGING:-}" ] || unknown "AGENT_STAGING names no executable"
can_stop || unknown "STAGING_RUN_STOP_COMMAND names no executable by its absolute path"
can_move_back || unknown "STAGING_RUN_BACK_COMMAND names no executable by its absolute path"
[ -x "${STAGING_RUN_DISPATCH_BIN:-}" ] && [ -n "${STAGING_RUN_DISPATCH_URL:-}" ] ||
  unknown "STAGING_RUN_DISPATCH_BIN and STAGING_RUN_DISPATCH_URL are needed to read the issues"
namespace=${AGENT_STAGING_NAMESPACE:-}
[ -n "$namespace" ] || unknown "AGENT_STAGING_NAMESPACE names no namespace"
cluster_of "${AGENT_STAGING_CONTEXT:-}"
[ ! -e "$dir" ] || unknown "$dir is there already"
self_test >/dev/null || unknown "the script does not see its own faults"

tree=(root child grandchild)
names=("${tree[@]}" outside)
declare -A issue=() pod=() turn=() job=() seen=() ended=() followed=()
followers=()
mkdir -p "$dir"
evidence=$dir/stop
mkdir "$evidence"

runner() { bun "$root/scripts/e2e/staging-run.ts" "$2" --run-dir "$dir/$1" "${@:3}"; }
staging() { env STAGING_RUN_MANIFEST="$dir/$1/manifest.json" "$AGENT_STAGING" read "${issue[$1]}" "$2"; }
cluster() { kubectl "${reach[@]}" --namespace "$namespace" "$@"; }

# there NAME COMMAND [ARGUMENT]... runs a shell command in the pod of an issue. It takes the place of its subshell, so
# that the end of a follower ends what it runs.
there() { exec kubectl "${reach[@]}" --namespace "$namespace" exec "${pod[$1]}" -c roles -- sh -c "$2" sh "${@:3}"; }

pod_is_gone() {
  local found
  found=$(cluster get pod "${pod[$1]}" --ignore-not-found -o name 2>>"$evidence/errors") && [ -z "$found" ]
}

finish() {
  local status=$? name
  trap '' INT TERM HUP
  [ ${#followers[@]} -eq 0 ] || kill "${followers[@]}" 2>/dev/null || true
  # A parent stays open while its child is, so the children go first.
  for name in grandchild child root outside; do
    [ -e "$dir/$name/manifest.json" ] || continue
    timeout --signal=KILL 120 bun "$root/scripts/e2e/staging-run.ts" capture --run-dir "$dir/$name" --label end >/dev/null || true
    runner "$name" cleanup --abort || echo "cleanup of the issue in $dir/$name/manifest.json failed" >&2
  done
  echo "evidence: $evidence" >&2
  exit "$status"
}
trap finish EXIT

list_issue() {
  local name=$1
  shift
  there "$name" "$list_processes" "${issue[$name]}" '^LEGION_ROLE=' "$@" 2>>"$evidence/errors"
}

# processes NAME [PROCESS]... prints the processes of the issue, and which of the given ones still run.
processes() {
  local name=$1 listed
  shift
  if listed=$(list_issue "$name" "$@"); then
    [ -z "$listed" ] || printf '%s\n' "$listed"
  elif ! pod_is_gone "$name"; then
    unknown "the processes of ${issue[$name]} could not be listed; see $evidence/errors"
  fi
}

# agents NAME prints the agents of the issue that run, one on each line. Nobody can enter a pod that starts or ends.
agents() {
  local running until=$((SECONDS + 180))
  until running=$(staging "$1" agents 2>>"$evidence/errors") && jq -c '.[]' <<<"$running"; do
    [ "$SECONDS" -lt "$until" ] || unknown "nobody can read which agents of ${issue[$1]} run; see $evidence/errors"
    sleep 3
  done
}
runs() {
  local running
  running=$(agents "$1") || exit
  [ -n "$running" ]
}

within() {
  local until=$((SECONDS + $1)) what=$2
  shift 2
  until "$@"; do
    [ "$SECONDS" -lt "$until" ] || return 1
    sleep 5
  done
  echo "$(date -u +%FT%TZ) $what"
}

# writers_found says yes when each issue has an implementer on the program and its two writers, and tells what is new.
running_then=''
writers_found() {
  local name roles running='' all=yes
  for name in "${names[@]}"; do
    roles=$(staging "$name" agents 2>>"$evidence/errors" | tee "$evidence/$name.agents" |
      jq -r --arg program "$program" '[.[] | .role + (if .program == $program then "" else " on \(.program)" end)] | join(", ")') || return 1
    pod[$name]=$(staging "$name" pod 2>>"$evidence/errors" | jq -r '.name // empty') || return 1
    turn[$name]='' job[$name]=''
    if [ -n "${pod[$name]}" ] &&
      (list_issue "$name") >"$evidence/$name.processes-start"; then
      turn[$name]=$(writer_of agent-stop-turn <"$evidence/$name.processes-start")
      job[$name]=$(writer_of agent-stop-job <"$evidence/$name.processes-start")
    fi
    running+="; $name: ${roles:-no agent}${turn[$name]:+, writes in its turn}${job[$name]:+, writes in the background}"
    [[ $roles =~ (^|, )implementer(,|$) && -n ${turn[$name]} && -n ${job[$name]} ]] || all=''
  done
  [ "$running" = "$running_then" ] || echo "$(date -u +%FT%TZ) ${running#; }"
  running_then=$running
  [ -n "$all" ]
}

follow() {
  # shellcheck disable=SC2016
  there "$1" 'exec tail -n 1 -F "$1"' "$3" >"$evidence/$1.$2" 2>>"$evidence/errors" &
  followers+=($!)
  followed[$!]=$1
}
lines() { wc -l <"$evidence/$1"; }
seconds_after() { awk -v a="$1" -v b="$2" 'BEGIN { printf "%.1f", a - b }'; }

# moved stop_as_person|back_as_person NAME moves the issue. Another write can change its sequence in between.
moved() {
  local name=$2 attempt
  for attempt in 1 2 3 4 5; do
    "$1" "${issue[$name]}" >>"$evidence/errors" 2>&1 && return 0
    echo "attempt $attempt to move ${issue[$name]} failed" >>"$evidence/errors"
    sleep 1
  done
  unknown "Dispatch did not move ${issue[$name]}; see $evidence/errors"
}

for name in "${names[@]}"; do
  parent=()
  case $name in
    child) parent=(--parent "${issue[root]}") ;;
    grandchild) [ "$case" = control ] || parent=(--parent "${issue[child]}") ;;
  esac
  runner "$name" create --case "agent-tree-stop-$program-$case-$name" --spec-file "$spec" "${parent[@]}" ||
    unknown "the $name issue was not made"
  issue[$name]=$(jq -er .issue "$dir/$name/manifest.json") || unknown "the $name issue was not made"
  runner "$name" start || unknown "${issue[$name]} was not started"
  echo "$name: ${issue[$name]}"
done
within 3600 "the implementer of each issue runs $program and started its two writers" writers_found ||
  unknown "not each issue has an implementer on $program with its two writers; see $evidence"

for name in "${names[@]}"; do
  follow "$name" turn "${turn[$name]}"
  follow "$name" job "${job[$name]}"
done
sleep 3
declare -A before=()
for name in "${names[@]}"; do before["$name.turn"]=$(lines "$name.turn") before["$name.job"]=$(lines "$name.job"); done
sleep 3
for name in "${names[@]}"; do
  for writer in turn job; do
    [ "$(lines "$name.$writer")" -gt "${before["$name.$writer"]}" ] ||
      unknown "the $writer file of ${issue[$name]} gets no lines, so its end would show nothing"
  done
  processes "$name" >"$evidence/$name.processes-before"
  seen[$name]=$(cut -d ' ' -f 1 "$evidence/$name.processes-before")
  [ -n "${seen[$name]}" ] || unknown "the script sees no process of ${issue[$name]}"
done

stopped=$(there root 'date +%s.%N' 2>>"$evidence/errors") || unknown "the clock where the agents run could not be read"
began=$(date +%s.%N)
moved stop_as_person root
echo "the person moved the root ${issue[root]} to Backlog at $stopped"
while :; do
  left=''
  for name in "${tree[@]}"; do
    [ -z "${ended[$name]:-}" ] || continue
    # shellcheck disable=SC2086
    still=$(processes "$name" ${seen[$name]})
    if [ -z "$still" ]; then
      ended[$name]=$(seconds_after "$(date +%s.%N)" "$began")
    else
      printf '%s\n' "$still" >"$evidence/$name.processes-left"
      seen[$name]=$(cut -d ' ' -f 1 <<<"$still")
      left=yes
    fi
  done
  [ -n "$left" ] || break
  awk -v a="$(date +%s.%N)" -v b="$began" -v l="$((limit + 60))" 'BEGIN { exit !(a - b > l) }' && break
  sleep 0.5
done
sleep "$limit"

# The end of a container kills what follows a file there, and nothing can write in it any more.
for each in "${followers[@]}"; do
  kill -0 "$each" 2>/dev/null && continue
  status=0
  wait "$each" || status=$?
  [ "$status" = 137 ] || unknown "the script no longer follows a file of ${issue[${followed[$each]}]}; see $evidence/errors"
done
record=$evidence/record.json
jq -n --argjson limit "$limit" '{limit: $limit, tree: {}, startedInBacklog: []}' >"$record"
amend() { jq "$@" "$record" >"$record.new" && mv "$record.new" "$record"; }
for name in "${tree[@]}"; do
  amend --arg name "$name" --argjson ended "${ended[$name]:-null}" \
    --argjson turn "$(seconds_after "$(tail -n 1 "$evidence/$name.turn")" "$stopped")" \
    --argjson job "$(seconds_after "$(tail -n 1 "$evidence/$name.job")" "$stopped")" \
    '.tree[$name] = {turn: $turn, job: $job, ended: $ended}'
done
until=$((SECONDS + 60))
while [ "$SECONDS" -lt "$until" ]; do
  for name in "${tree[@]}"; do
    running=$(agents "$name")
    [ -z "$running" ] || amend --arg name "$name" '.startedInBacklog |= (. + [$name] | unique)'
  done
  sleep 5
done
for writer in turn job; do before["outside.$writer"]=$(lines "outside.$writer"); done
sleep 3
for writer in turn job; do
  amend --arg writer "$writer" --argjson on "$([ "$(lines "outside.$writer")" -gt "${before["outside.$writer"]}" ] && echo true || echo false)" \
    '.outside[$writer] = $on'
done

if [ "$case" = backlog ]; then
  moved back_as_person root
  echo "$(date -u +%FT%TZ) the person moved the root back"
  back=false
  within 900 "an agent of the root runs again" runs root && back=true
  amend --argjson back "$back" '.rootResume = {root: $back, child: false, grandchild: false}'
  until=$((SECONDS + quiet))
  while [ "$SECONDS" -lt "$until" ]; do
    for name in child grandchild; do
      running=$(agents "$name")
      [ -z "$running" ] || amend --arg name "$name" '.rootResume[$name] = true'
    done
    sleep 5
  done

  moved stop_as_person child
  sleep "$limit"
  moved back_as_person child
  echo "$(date -u +%FT%TZ) the person moved the child to Backlog and back"
  back=false
  within 900 "an agent of the child runs again" runs child && back=true
  amend --argjson back "$back" '.childResume = {child: $back, grandchild: false}'
  until=$((SECONDS + 60))
  while [ "$SECONDS" -lt "$until" ]; do
    running=$(agents grandchild)
    [ -z "$running" ] || amend '.childResume.grandchild = true'
    sleep 5
  done
fi

jq -c . "$record"
wrong=$(judge "$record") || unknown "the record cannot be judged: $record"
[[ $wrong != UNKNOWN* ]] || unknown "${wrong#UNKNOWN }"
[ -z "$wrong" ] || printf '%s\n' "$wrong" >&2

if [ "$case" = control ]; then
  said=$(control_verdict "$wrong")
  echo "$said"
  [[ $said == PASS* ]]
  exit
fi
[ -z "$wrong" ] || {
  echo "FAIL: $(paste -sd ';' <<<"$wrong")" >&2
  exit 1
}
echo "PASS: the stop of ${issue[root]} ended the agents of its child and grandchild too, and none of them started again by itself"
