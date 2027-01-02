#!/usr/bin/env bash
# The size report of a pod's work disk on staging, when one path is too large to measure in time.
#
#   disk-sizes.sh --spec-file FILE --run-dir DIR [--program NAME] [--case disk-sizes]
#   disk-sizes.sh --self-test
#
# The issue is made, started and cleaned up by staging-run.ts, with its STAGING_RUN_* settings.
# The script reaches the pod with DISK_SIZES_POD, an absolute executable of the environment. It is called as
#   POD run ISSUE     runs the bash script on its standard input in the pod of ISSUE, as a user that may write in /legion
#   POD told ISSUE    prints [VOLUME...]: the `volume` of each volume-near-full notice of ISSUE, as the daemon wrote it
# Both calls have STAGING_RUN_MANIFEST, the manifest of the issue. Without DISK_SIZES_POD it is lib/disk-sizes-pod.sh,
# which needs AGENT_STAGING and its settings.
# --program names the agent program of the run. The report does not depend on it.
#
# DISK_SIZES_DIRS (default 1000000) is the number of directories in the large path, and DISK_SIZES_PERCENT (default 92)
# how full the disk is made. It must be above the project's `high_percent`. The run writes nothing where /legion lies on
# a disk of more than DISK_SIZES_MAX_GIB GiB (default 16): it fills its disk, so the pod takes a disk of its own.
#
# Exit 0: the report is right. Exit 1: it is not. Exit 2: UNKNOWN, the run did not show the case, or NOT REMOVED, the
# report is right and something that the run made is still there.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
unknown() { printf 'UNKNOWN %s\n' "$*" >&2; exit 2; }

# judge DIR reads planted.json, what the run put on the disk: {"large": {path, bytes}, "free": [{path, bytes}...],
# "others": [{path, bytes}...]}, and volume.json, the report. It prints one line for each thing that is wrong.
judge() {
  jq -rn --slurpfile planted "$1/planted.json" --slurpfile volume "$1/volume.json" '
    $planted[0] as $p | $volume[0] as $v |
    def shown: .path as $path | first($v.sizes[]? | select(.path == $path)) // null;
    def cut: (.refused // "") | startswith("what was left when its time was over");
    ($p.large | shown) as $large |
    if ($v | type) != "object" or ($v.sizes | type) != "array" then "UNKNOWN the report has no list of sizes"
    elif ($p.free | length) != 4 or ([$p.large, $p.free[], $p.others[]] | length) != 13 then "UNKNOWN the disk does not have the 13 paths"
    elif any($p.free[], $p.others[]; .path < $p.large.path) then "UNKNOWN the name of the large path is not the first"
    elif $large != null and ($large | cut | not) then "UNKNOWN the large path was measured whole"
    else [
      ($p.free[] | shown as $s | if $s == null then "\(.path) can be freed and has no size"
        elif ($s | cut) then "\(.path) can be freed and is cut short"
        elif $s.bytes < .bytes then "\(.path) can be freed and shows \($s.bytes) bytes of \(.bytes)" else empty end),
      (if $large == null then "\($p.large.path) is too large to measure and shows no bytes"
        elif $large.bytes <= 0 then "\($p.large.path) is cut short and shows \($large.bytes) bytes" else empty end),
      ($p.others[] | shown as $s | if $s == null then "\(.path) has no size and is not cut short"
        elif ($s | cut) then (if $s.bytes <= 0 then "\(.path) is cut short and shows \($s.bytes) bytes" else empty end)
        elif $s.bytes < .bytes then "\(.path) shows \($s.bytes) bytes of \(.bytes)" else empty end)
    ] | .[]
    end'
}

# small BYTES: a disk of this size may be filled.
small() { [[ $1 =~ ^[1-9][0-9]*$ ]] && [ "$1" -le $((${DISK_SIZES_MAX_GIB:-16} << 30)) ]; }

runner() { bun "$root/scripts/e2e/staging-run.ts" "$1" --run-dir "$dir" "${@:2}"; }
pod() { env STAGING_RUN_MANIFEST="$dir/manifest.json" "$DISK_SIZES_POD" "$1" "$issue"; }
finish() {
  local status=$? left=''
  trap '' INT TERM HUP
  if [ -n "$full" ]; then
    echo 'rm -rf /legion/{aaa,zzz}-disk-sizes /legion/{scratch/tmp,go/build,scratch/cache,scratch/bun/install/cache}/disk-sizes.probe' |
      pod run || left="the files of this run in the pod of $issue"
  fi
  if [ -e "$dir/manifest.json" ]; then
    runner capture --label end >/dev/null || true
    runner cleanup --abort || left="${left:+$left, and }the issue in $dir/manifest.json"
  fi
  if [ -n "$left" ]; then
    printf 'NOT REMOVED %s\n' "$left" >&2
    [ "$status" != 0 ] || status=2
  fi
  exit "$status"
}

self_test() {
  local faults=0
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
  local cut='{refused: "what was left when its time was over", refusals: 1}'
  jq -n '{large: {path: "/legion/aaa/large", bytes: 1000}, free: [range(4) | {path: "/legion/f/\(.)", bytes: 7}], others: [range(8) | {path: "/legion/o/\(.)", bytes: 5}]}' >"$work/planted.json"
  # expect WANTED-WORDS CHANGE [CHANGE-OF-THE-DISK]: the judge says the words of a good report after CHANGE, or nothing.
  expect() {
    local said
    jq "{sizes: [(.free[], .others[]), (.large | .bytes = 20 | . += $cut)]} | $2" "$work/planted.json" >"$work/volume.json"
    cp "$work/planted.json" "$work/whole.json"
    jq "${3:-.}" "$work/whole.json" >"$work/planted.json"
    said=$(judge "$work")
    cp "$work/whole.json" "$work/planted.json"
    if { [ -z "$1" ] && [ -n "$said" ]; } || [[ $said != *"$1"* ]]; then
      printf 'FAIL self-test %s, want "%s", got "%s"\n' "$2" "$1" "$said" >&2
      faults=1
    fi
  }
  expect "" .
  expect "" '.sizes[0].bytes = 9'
  expect "" ".sizes[5] += ({bytes: 1} + $cut)"
  expect "" '.sizes[12].refused += ", and /legion/aaa/large/x"'
  expect "/legion/f/0 can be freed and has no size" '.sizes = []'
  expect "/legion/aaa/large is too large to measure and shows no bytes" '.sizes = []'
  expect "/legion/f/3 can be freed and has no size" 'del(.sizes[3])'
  expect "/legion/f/1 can be freed and is cut short" ".sizes[1] += $cut"
  expect "/legion/f/1 can be freed and shows 6 bytes of 7" '.sizes[1].bytes = 6'
  expect "/legion/o/0 has no size" 'del(.sizes[4])'
  expect "/legion/o/1 shows 4 bytes of 5" '.sizes[5].bytes = 4'
  expect "cut short and shows 0 bytes" '.sizes[12].bytes = 0'
  expect "/legion/o/1 is cut short and shows 0 bytes" ".sizes[5] += ({bytes: 0} + $cut)"
  expect "/legion/f/2 can be freed and has no size" '.sizes[12].bytes = 900 | del(.sizes[2])'
  expect "UNKNOWN the large path was measured whole" '.sizes[12] |= (.bytes = 1000 | del(.refused))'
  expect "UNKNOWN the large path was measured whole" '.sizes[12] |= (.bytes = 1000 | .refused = "/legion/aaa/large/x")'
  expect "/legion/o/7 shows 5 bytes of 90" . '.others[7].bytes = 90'
  expect "UNKNOWN the report has no list" 'null'
  expect "UNKNOWN the disk does not have the 13 paths" . 'del(.others[0])'
  expect "UNKNOWN the name of the large path" . '.large.path = "/legion/zzz"'
  local size
  for size in "yes 12884901888" "no 68719476736" "no "; do
    [ "$(small "${size#* }" && echo yes || echo no)" = "${size% *}" ] ||
      { echo "FAIL self-test, the disk of ${size#* } bytes: may it be filled? want ${size% *}" >&2; faults=1; }
  done
  for code in 0 1; do
    mkdir "$work/$code"
    printf '%s\n' '#!/bin/sh' "[ \"\$1\" != run ] || cat >/dev/null" "exit $code" >"$work/$code/bun"
    chmod +x "$work/$code/bun"
  done
  : >"$work/manifest.json"
  # ends WANTED-STATUS STATUS-OF-THE-RUN STATUS-OF-THE-POD STATUS-OF-THE-RUNNER
  ends() {
    local said=0 dir=$work issue=X full=yes DISK_SIZES_POD=$work/$3/bun PATH=$work/$4:$PATH
    (trap finish EXIT; exit "$2") 2>/dev/null || said=$?
    [ "$said" = "$1" ] || { printf 'FAIL self-test finish %s, got exit %s\n' "$*" "$said" >&2; faults=1; }
  }
  ends 0 0 0 0
  ends 2 0 1 0
  ends 2 0 0 1
  ends 1 1 1 1
  # lib/disk-sizes-pod.sh, with recorded answers of AGENT_STAGING and a kubectl that runs the script here.
  mkdir "$work/pod"
  printf '%s\n' '#!/bin/sh' "[ \"\$STAGING_RUN_MANIFEST\" = $work/manifest.json ] || exit 1" \
    'case "$*" in' '"read X pod") echo "{\"name\":\"legion-x\"}" ;;' "\"read X published\") cat $work/pod/published ;;" \
    '*) exit 1 ;;' 'esac' >"$work/pod/staging"
  printf '%s\n' '#!/bin/sh' "echo \"\$*\" >$work/pod/kubectl.args" 'exec bash' >"$work/pod/kubectl"
  chmod +x "$work/pod/staging" "$work/pod/kubectl"
  jq -cn '[{at: 1, to: "t", payload: {kind: "worker-idle", volume: {}}}, {at: 2, to: "t", payload: null},
    {at: 3, to: "t", payload: {kind: "volume-near-full", volume: {sizesAt: "2027-01-02T00:00:00Z", sizes: []}}},
    {at: 4, to: "t", payload: "not JSON"}]' >"$work/pod/published"
  # reach CALL WANTED: what the executable prints for CALL.
  reach() {
    local said
    said=$(echo 'echo here' | env PATH="$work/pod:$PATH" AGENT_STAGING="$work/pod/staging" AGENT_STAGING_CONTEXT=c \
      AGENT_STAGING_NAMESPACE=n STAGING_RUN_MANIFEST="$work/manifest.json" "$root/scripts/e2e/lib/disk-sizes-pod.sh" "$1" X) || said="exit $?"
    [ "$said" = "$2" ] || { printf 'FAIL self-test %s, want "%s", got "%s"\n' "$1" "$2" "$said" >&2; faults=1; }
  }
  reach told '[{"sizesAt":"2027-01-02T00:00:00Z","sizes":[]}]'
  reach run here
  [ "$(cat "$work/pod/kubectl.args")" = "--context c --namespace n exec -i legion-x -c roles -- bash" ] ||
    { echo "FAIL self-test, kubectl was called as $(cat "$work/pod/kubectl.args")" >&2; faults=1; }
  rm -rf "$work"
  [ "$faults" = 0 ] || return 1
  echo "ok self-test"
}

spec='' dir=''
while [ $# -gt 0 ]; do
  case $1 in
    --self-test) self_test; exit ;;
    --spec-file) spec=$2; shift 2 ;;
    --run-dir) dir=$2; shift 2 ;;
    --program) shift 2 ;;
    --case) [ "$2" = disk-sizes ] || unknown "case '$2'"; shift 2 ;;
    *) unknown "argument $1" ;;
  esac
done
[ -n "$dir" ] && [ -r "$spec" ] || unknown "--spec-file and --run-dir are needed"
if [ -z "${DISK_SIZES_POD:-}" ]; then
  [ -x "${AGENT_STAGING:-}" ] || unknown "neither DISK_SIZES_POD nor AGENT_STAGING names an executable"
  DISK_SIZES_POD=$root/scripts/e2e/lib/disk-sizes-pod.sh
fi
[ -x "$DISK_SIZES_POD" ] || unknown "DISK_SIZES_POD names no executable"
dirs=${DISK_SIZES_DIRS:-1000000} links=${DISK_SIZES_LINKS:-20} percent=${DISK_SIZES_PERCENT:-92}
[[ $dirs =~ ^[1-9][0-9]*$ && $links =~ ^[1-9][0-9]?$ && $links -le 65 && $percent =~ ^[1-9][0-9]$ ]] ||
  unknown "DISK_SIZES_DIRS, DISK_SIZES_LINKS (at most 65) or DISK_SIZES_PERCENT is no number that fits"

self_test >/dev/null || unknown "the judge does not see its own faults"
trap - EXIT

# within SECONDS WHAT COMMAND...: repeats the command until it succeeds.
within() {
  local until=$((SECONDS + $1)) what=$2
  shift 2
  until "$@"; do
    [ "$SECONDS" -lt "$until" ] || return 1
    sleep 10
  done
  printf '   %s %s\n' "$(date -u +%FT%TZ)" "$what"
}
runs() { [ "$(echo 'echo here' | pod run)" = here ]; }
# plant prints how many bytes the last of the other paths holds beside its probe.
# The walk measures what lies two levels below /legion. A sweep frees none of the files that this puts there.
plant() {
  pod run <<EOF
set -eu
put() { mkdir -p "\$1" && head -c "\$2" /dev/zero >"\$1/disk-sizes.probe"; }
for path in scratch/tmp go/build scratch/cache scratch/bun/install/cache; do put "/legion/\$path" 1048576; done
for n in 1 2 3 4 5 6 7 8; do put "/legion/zzz-disk-sizes/\$n" 1048576; done
mkdir -p /legion/aaa-disk-sizes/large
bun -e '
  const { mkdirSync, linkSync, writeFileSync } = require("node:fs");
  const large = "/legion/aaa-disk-sizes/large";
  for (let at = 0; at < $dirs; at++) {
    const shard = large + "/" + Math.floor(at / 1000);
    if (at % 1000 === 0) { mkdirSync(shard); writeFileSync(shard + "/file", Buffer.alloc(4096)); }
    mkdirSync(shard + "/" + at);
    for (let link = 0; link < $links; link++) linkSync(shard + "/file", shard + "/" + at + "/" + link);
  }
'
read -r size used < <(df -B1 --output=size,used /legion | tail -1)
more=\$((size / 100 * $percent - used))
if [ "\$more" -gt 0 ]; then fallocate -l "\$more" /legion/zzz-disk-sizes/8/fill; else more=0; fi
echo "\$more"
EOF
}
planted() {
  jq -n --argjson dirs "$dirs" --argjson links "$links" --argjson fill "$1" '{
    large: {path: "/legion/aaa-disk-sizes/large", bytes: (4096 * ($dirs * $links + ($dirs / 1000 | ceil)))},
    free: ["scratch/tmp", "go/build", "scratch/cache", "scratch/bun" | {path: "/legion/\(.)", bytes: 1048576}],
    others: [range(1; 9) | {path: "/legion/zzz-disk-sizes/\(.)", bytes: (1048576 + if . == 8 then $fill else 0 end)}]}'
}
# The report counts only when its sizes were measured after the disk was full.
told() {
  pod told >"$dir/told.json" &&
    jq -e --arg after "$1" 'map(select(.sizesAt >= $after and (.switchedOff | not))) | first // empty' "$dir/told.json" >"$dir/volume.json"
}

[ ! -e "$dir" ] || unknown "$dir is there already"
issue='' full=''
trap finish EXIT

runner create --case disk-sizes --spec-file "$spec" || unknown "the issue was not made"
issue=$(jq -er .issue "$dir/manifest.json") || unknown "the issue was not made"
runner start || unknown "the issue was not started"
within 1800 "the pod runs" runs || unknown "no pod of the issue runs"
size=$(echo 'df -B1 --output=size /legion | sed -n 2p' | pod run | tr -d ' ') || unknown "the size of the pod's work disk cannot be read"
small "$size" || unknown "/legion in the pod of $issue lies on a disk of ${size:-no} bytes: the run fills its disk, so it takes one of at most ${DISK_SIZES_MAX_GIB:-16} GiB"
full=yes
fill=$(plant) || unknown "the disk was not filled"
planted "$fill" >"$dir/planted.json" || unknown "the bytes of the fill are no number: $fill"
within 3600 "the report came" told "$(date -u +%FT%TZ)" || unknown "no report came after the disk was full"

wrong=$(judge "$dir") || unknown "the report cannot be read"
case $wrong in
  '') echo "ok disk-sizes" ;;
  UNKNOWN*) unknown "${wrong#UNKNOWN }" ;;
  *)
    printf 'FAIL disk-sizes\n%s\n' "$wrong" >&2
    exit 1
    ;;
esac
