#!/usr/bin/env bash
# tests/poller-race-test.sh [tools dir]: poller.sh of <tools dir> (default: this script's parent)
# against a stub manager, with job b submitted right after a pass listed the manager's Jobs. b's line
# is 600 s old by the time the pass judges it, as it is in a pass that reads long logs first.
#   running  b runs at the next list and has ended at the one after: no pass may end or delete it
#            before the manager reports its end;
#   last     b is the run's last Job, submitter.done is written with it, and every Job before it has
#            its end file: the poller may not stop before b has one.
# In both, b's end file says Complete and its manager record is kept.
# Prints PASS or each FAIL; exits non-zero on any.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(cd "${1:-$(dirname "$here")}" && pwd)
T=$(mktemp -d)
fails=()
f() { fails+=("$*"); }
mkdir -p "$T/bin"
# The manager: `get jobs` answers list.<n> for its nth call, the last one again past the end, and
# then runs after-list.<n>; `delete job` is recorded with the list it followed.
# shellcheck disable=SC2016
printf '%s\n' '#!/usr/bin/env bash' \
  'case "$*" in' \
  '  *"get jobs"*)' \
  '    n=$(($(cat "$S/calls") + 1)); echo "$n" > "$S/calls"' \
  '    file=$S/list.$n; [ -f "$file" ] || file=$(ls "$S"/list.* | sort -V | tail -1)' \
  '    cat "$file"; [ ! -f "$S/after-list.$n" ] || . "$S/after-list.$n" ;;' \
  '  *"delete job"*) echo "$(cat "$S/calls") $5" >> "$S/deletes" ;;' \
  'esac' > "$T/bin/kubectl"
# shellcheck disable=SC2016
printf '%s\n' '#!/usr/bin/env bash' 'echo END > "$2"' > "$T/bin/reader"
chmod +x "$T/bin/kubectl" "$T/bin/reader"
job() { # job <name> [Complete]: the manager's object, ended where a type is given
  jq -nc --arg n "$1" --arg t "${2:-}" '{metadata: {name: $n}, status: {startTime: "2026-12-27T07:00:00Z",
    conditions: (if $t == "" then [] else [{type: $t, status: "True", lastTransitionTime: "2026-12-27T07:30:00Z"}] end)}}'
}
list() { jq -nc '{items: [inputs]}'; }
line() { # line <name>: the submitter's line, 600 s old
  jq -nc --arg n "$1" --arg at "$(date -u -d '600 seconds ago' +%FT%TZ)" '{id: $n, job: $n, log: "cloudlog", end_re: "^END$", submitted_at: $at}'
}
start() { # start <case>: a run whose job a is submitted, and b's line for after-list.1
  S=$T/$1
  mkdir -p "$S/run/ends"
  : > "$S/run/manifest.jsonl"
  printf 'LABEL=race\nCAP=1\nUNTIMED_CAP=1\nHEAD=h\nBASE=b\n' > "$S/run/run.conf"
  printf '%s' example-frozen-bucket | sha256sum | cut -c1-64 > "$S/run/copy-bucket.sha256"
  echo 0 > "$S/calls"
  : > "$S/deletes"
  line a > "$S/run/submitted.jsonl"
  line b > "$S/line-b"
  echo "cat '$S/line-b' >> '$S/run/submitted.jsonl'" > "$S/after-list.1"
}
run() { # run <case>: the poller to its own end, or stopped after 30 s
  PATH=$T/bin:$PATH S=$S COPY_BUCKET=example-frozen-bucket CLOUDLOG=$T/bin/reader MANAGER_KUBECONFIG=/dev/null \
    POLL_SECONDS=0.2 LOG_SETTLE_SECONDS=0 timeout 30 bash "$tools/poller.sh" "$S/run" > "$S/out" 2>&1 ||
    f "$1: the poller exits $?: $(tail -n 1 "$S/out" | cut -c1-200)"
  local conditions
  conditions=$(jq -r .conditions "$S/run/ends/b.json" 2> /dev/null)
  [ "$conditions" = Complete ] || f "$1: b's end file says [$conditions], want Complete"
  [ -s "$S/run/keep/b/manager.json" ] || f "$1: b has no manager record"
}

start running
job a Complete | list > "$S/list.1"
job b | list > "$S/list.2"
job b Complete | list > "$S/list.3"
echo "touch '$S/run/submitter.done'" > "$S/after-list.2"
run running
early=$(awk '$2 == "b" && $1 < 3 { print $1; exit }' "$S/deletes")
[ -z "$early" ] || f "running: b was deleted while it ran, after list $early"

start last
echo '{"job": "a", "conditions": "Complete"}' > "$S/run/ends/a.json"
list < /dev/null > "$S/list.1"
job b Complete | list > "$S/list.2"
echo "touch '$S/run/submitter.done'" >> "$S/after-list.1"
run last

if [ "${#fails[@]}" = 0 ]; then
  echo "PASS poller-race-test"
  rm -rf "$T"
  exit 0
fi
printf 'FAIL %s\n' "${fails[@]}"
echo "work dir $T"
exit 1
