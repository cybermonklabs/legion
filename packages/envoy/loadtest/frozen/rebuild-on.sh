#!/usr/bin/env bash
# rebuild-on.sh <params in> <head> <params out> [--push]: rebuilds every commit that the params name
# beside the head onto <head>, and writes the params of a run at <head>.
#
# The control series are CPAGE_HEAD (the c-page harness), each control of CPAGE_CONTROLS (on
# CPAGE_HEAD), and each control of STEP1_CONTROLS and of CLAG_CONTROLS (on the head). A series is its
# tip's first-parent commits back to the first that <head> holds; each is rebuilt in order as a
# three-way merge of the commit onto the rebuilt parent (git merge-tree, the commit's first parent as
# the base), and its patch-id (git patch-id --stable of the diff against its first parent) must be the
# original's.
#
# LIMITS_MEASURE is one merge: the limits harness (its second parent) merged into an older head (its
# first parent), with the merge's own resolution. It is rebuilt as the merge of that second parent
# into <head> with the same resolution: the three-way merge of <head> and the measure on the
# measure's first parent, with the parents <head> and the second parent. Its check is path by path:
# for each path of either diff, the rebuilt merge's diff against <head> and the measure's against its
# first parent must be the same, except in loadtest/, _test.go files and testdata, where a difference
# is named in the record. The tool also says whether the rebuilt measure's v1-same route list is the
# measure's, since the #6916 pair's measuring commit carries the measure's list.
#
# Each rebuilt commit keeps the original's author and message, with the trailer Rebuilt-From, and
# takes <head>'s commit date, so a second run makes the same commits.
# A conflict, a patch-id that differs (with whether the hunks are the same but for their paths and
# line numbers, or the changed lines are the same in other context) or a measure path that differs
# outside those three prints a STOP line; the tool goes on through every series, then exits 3 with
# nothing written or pushed: a rebuilt control that differs is a code change, which goes to
# INFRA-7172's architect before the freeze.
#
# <params out> is <params in> with HEAD=<head>, CPAGE_HEAD, LIMITS_MEASURE and the three control files
# (<params out stem>.{cpage,step1,clag}-controls.txt, absolute, each in its input's form) set to the
# rebuilt ones; one REBUILT comment line per rebuilt commit (series, commit, parent, rebuilt commit,
# its parent, and the patch-id both share or the measure's path check); the V1SAME-ROUTES line; and
# the REBUILT-REF line: one commit whose parents are every rebuilt tip, on <head>'s tree, so that one
# branch, legion/INFRA-7290.rebuilt-<head8>, makes every rebuilt commit reachable on origin. With
# --push, that branch goes to origin (under push.lock) and is read back.
set -euo pipefail
usage='usage: rebuild-on.sh <params in> <head> <params out> [--push]'
in=${1:?$usage} head_arg=${2:?$usage} out=${3:?$usage}
case ${4:-} in '') push=0 ;; --push) push=1 ;; *) echo "rebuild-on.sh: the fourth word is --push, not $4" >&2; exit 1 ;; esac
repo=${REPO_GIT:-/legion/repos/github.com/cybermonklabs/legion/.git}
g() { /usr/bin/git --git-dir="$repo" "$@"; }
MAX_CHAIN=5
ROUTES=packages/envoy/internal/dispatch/api/testdata/v1-same-routes.txt
[ "$(realpath -m "$in")" != "$(realpath -m "$out")" ] || { echo "rebuild-on.sh: <params out> is <params in>" >&2; exit 1; }
N=$(g rev-parse --verify -q "$head_arg^{commit}") || { echo "rebuild-on.sh: no commit $head_arg" >&2; exit 1; }
param() { (set -a && . "$in" && printf '%s' "${!1:-}"); }
for v in BASE CPAGE_HEAD CPAGE_CONTROLS STEP1_CONTROLS CLAG_CONTROLS LIMITS_MEASURE; do
  [ -n "$(param "$v")" ] || { echo "rebuild-on.sh: $in names no $v" >&2; exit 1; }
done
g merge-base --is-ancestor "$(param BASE)" "$N" || { echo "rebuild-on.sh: BASE $(param BASE) is no ancestor of $N" >&2; exit 1; }
date_n=$(g log -1 --format=%cd --date=raw "$N")
stops=0
stop() { echo "STOP $*"; stops=$((stops + 1)); }
pid() { g diff --no-color --no-ext-diff "$@" | g patch-id --stable | cut -d' ' -f1; }
hunks() { g diff --no-color --no-ext-diff "$1" "$2" | sed -E '/^(diff --git|index |--- |\+\+\+ )/d; s/^@@ -[0-9,]+ \+[0-9,]+ @@/@@/'; }
changed() { g diff --no-color --no-ext-diff "$1" "$2" | grep -E '^[-+]' | grep -vE '^(--- |\+\+\+ )'; }

declare -A new=() # commit -> its rebuilt commit
records=()
make_commit() { # make_commit <series> <commit> <rebuilt parent>: prints the rebuilt commit; 1 after a STOP
  local s=$1 c=$2 np=$3 p1 tree merged others msg
  p1=$(g rev-parse "$c^1")
  if ! merged=$(g merge-tree --write-tree --name-only --no-messages --merge-base="$p1" "$np" "$c"); then
    stop "$s: $c conflicts with $np in $(tail -n +2 <<< "$merged" | sort -u | paste -sd' ')"
    return 1
  fi
  tree=$(head -1 <<< "$merged")
  others=()
  for o in $(g rev-list --parents -n 1 "$c" | cut -d' ' -f3-); do others+=(-p "$o"); done
  msg=$(g log -1 --format=%B "$c" | g interpret-trailers --trailer "Rebuilt-From: $c")
  IFS=$'\t' read -r an ae ad cn ce < <(g log -1 --format='%an%x09%ae%x09%ad%x09%cn%x09%ce' --date=raw "$c")
  GIT_AUTHOR_NAME=$an GIT_AUTHOR_EMAIL=$ae GIT_AUTHOR_DATE=$ad GIT_COMMITTER_NAME=$cn GIT_COMMITTER_EMAIL=$ce GIT_COMMITTER_DATE=$date_n \
    g commit-tree "$tree" -p "$np" "${others[@]}" <<< "$msg" || { stop "$s: $c: git commit-tree failed"; return 1; }
}
rebuild_commit() { # rebuild_commit <series> <commit> <rebuilt parent>: 1 after a STOP
  local s=$1 c=$2 np=$3 p1 rb p_old p_new same
  p1=$(g rev-parse "$c^1")
  rb=$(make_commit "$s" "$c" "$np") || { stops=$((stops + 1)); echo "$rb"; return 1; }
  p_old=$(pid "$p1" "$c")
  p_new=$(pid "$np" "$rb")
  if [ "$p_old" != "$p_new" ]; then
    if [ "$(hunks "$p1" "$c")" = "$(hunks "$np" "$rb")" ]; then
      same="the same hunks at the paths [$(g diff --name-only "$p1" "$c" | paste -sd' ')] then [$(g diff --name-only "$np" "$rb" | paste -sd' ')]"
    elif [ "$(changed "$p1" "$c")" = "$(changed "$np" "$rb")" ]; then
      same="the same changed lines in other context"
    else
      same="other changed lines"
    fi
    stop "$s: $c's patch-id ${p_old:-none} is ${p_new:-none} rebuilt onto $np as $rb: $same"
    return 1
  fi
  new[$c]=$rb
  records+=("$s $c $p1 $rb $np patch_id=${p_old:-none}")
}
rebuild() { # rebuild <series> <tip>: sets rebuilt_tip, empty after a STOP
  local s=$1 tip c chain=() np
  rebuilt_tip=
  tip=$(g rev-parse --verify -q "$2^{commit}") || { stop "$s: no commit $2"; return 0; }
  if g merge-base --is-ancestor "$tip" "$N"; then stop "$s: $tip is in $N already"; return 0; fi
  c=$tip
  while [ -z "${new[$c]:-}" ] && ! g merge-base --is-ancestor "$c" "$N"; do
    chain=("$c" "${chain[@]}")
    if [ "${#chain[@]}" -gt "$MAX_CHAIN" ]; then
      stop "$s: more than $MAX_CHAIN commits of $tip are not in $N, so it was not built on an older head of it"
      return 0
    fi
    c=$(g rev-parse "$c^1")
  done
  np=${new[$c]:-$N}
  for c in "${chain[@]}"; do
    rebuild_commit "$s" "$c" "$np" || return 0
    np=${new[$c]}
  done
  tips+=("$s $np")
  rebuilt_tip=$np
}
expected() { [[ $1 =~ (^|/)loadtest/|_test\.go$|(^|/)testdata/ ]]; }
rebuild_measure() { # rebuild_measure <measure>: sets rebuilt_tip, empty after a STOP
  local s=limits-measure m p1 p2 extra rb p outside=() differ=() n=0
  local -A old=() now=()
  rebuilt_tip=
  m=$(g rev-parse --verify -q "$1^{commit}") || { stop "$s: no commit $1"; return 0; }
  read -r p1 p2 extra <<< "$(g rev-list --parents -n 1 "$m" | cut -d' ' -f2-)"
  if [ -z "${p2:-}" ] || [ -n "${extra:-}" ]; then stop "$s: $m is no merge of two parents"; return 0; fi
  if ! g merge-base --is-ancestor "$p1" "$N"; then stop "$s: $N does not hold $m's first parent $p1"; return 0; fi
  if g merge-base --is-ancestor "$m" "$N"; then stop "$s: $m is in $N already"; return 0; fi
  rb=$(make_commit "$s" "$m" "$N") || { stops=$((stops + 1)); echo "$rb"; return 0; }
  while IFS= read -r p; do old[$p]=$(pid --no-renames "$p1" "$m" -- "$p"); done < <(g diff --no-renames --name-only "$p1" "$m")
  while IFS= read -r p; do now[$p]=$(pid --no-renames "$N" "$rb" -- "$p"); done < <(g diff --no-renames --name-only "$N" "$rb")
  while IFS= read -r p; do
    [ -n "$p" ] || continue
    n=$((n + 1))
    [ "${old[$p]:-none}" != "${now[$p]:-none}" ] || continue
    if expected "$p"; then differ+=("$p"); else outside+=("$p"); fi
  done < <(printf '%s\n' "${!old[@]}" "${!now[@]}" | sort -u)
  if [ "${#outside[@]}" != 0 ]; then
    stop "$s: $m rebuilt onto $N as $rb differs from $m against $p1 outside loadtest/, _test.go and testdata, in [${outside[*]}]"
    return 0
  fi
  new[$m]=$rb
  records+=("$s $m $p1 $rb $N second_parent=$p2 paths=$n differ=[$(IFS=,; echo "${differ[*]}")]")
  if [ "$(g rev-parse -q --verify "$m:$ROUTES" 2> /dev/null)" = "$(g rev-parse -q --verify "$rb:$ROUTES" 2> /dev/null)" ]; then
    routes="the rebuilt measure's $ROUTES is $m's ($(g rev-parse -q --verify "$m:$ROUTES" || echo absent)), so the #6916 pair's measuring commit, which carries $m's list, stands"
  else
    routes="the rebuilt measure's $ROUTES ($(g rev-parse -q --verify "$rb:$ROUTES" || echo absent)) differs from $m's ($(g rev-parse -q --verify "$m:$ROUTES" || echo absent)), so the #6916 pair's measuring commit, which carries $m's list, must be rebuilt with this one"
  fi
  tips+=("$s $rb")
  rebuilt_tip=$rb
}
tips=()
routes=
stem=$(realpath -m "${out%.conf}")
rebuild cpage-harness "$(param CPAGE_HEAD)"
cpage_head=$rebuilt_tip
cpage_ctl=$(mktemp) step1_ctl=$(mktemp) clag_ctl=$(mktemp)
trap 'rm -f "$cpage_ctl" "$step1_ctl" "$clag_ctl"' EXIT
while read -r name c _; do
  [ -n "$name" ] || continue
  if [ "$(g rev-parse "$c^1")" != "$(g rev-parse "$(param CPAGE_HEAD)")" ]; then
    stop "cpage-$name: $c is no child of CPAGE_HEAD $(param CPAGE_HEAD)"
    continue
  fi
  if [ -z "$cpage_head" ]; then
    stop "cpage-$name: not rebuilt, since cpage-harness stopped"
    continue
  fi
  rebuild "cpage-$name" "$c"
  echo "$name $rebuilt_tip" >> "$cpage_ctl"
done < "$(param CPAGE_CONTROLS)"
# STEP1_CONTROLS: "<n> <name> <commit> ..." lines, the last line of a name winning.
while read -r n name c; do
  rebuild "step1-$name" "$c"
  echo "$n $name $rebuilt_tip" >> "$step1_ctl"
done < <(awk 'NF >= 3 { last[$2] = $1 " " $2 " " $3; if (!($2 in seen)) { seen[$2] = 1; order[++k] = $2 } } END { for (i = 1; i <= k; i++) print last[order[i]] }' "$(param STEP1_CONTROLS)")
while read -r name c _; do
  [ -n "$name" ] || continue
  rebuild "clag-$name" "$c"
  echo "$name $rebuilt_tip" >> "$clag_ctl"
done < "$(param CLAG_CONTROLS)"
rebuild_measure "$(param LIMITS_MEASURE)"
measure=$rebuilt_tip
if [ "$stops" != 0 ]; then
  echo "rebuild-on.sh: $stops STOP lines; nothing written or pushed"
  exit 3
fi
echo "V1SAME-ROUTES $routes"

ref=legion/INFRA-7290.rebuilt-${N:0:8}
parents=()
for t in $(printf '%s\n' "${tips[@]#* }" | awk '!seen[$0]++'); do parents+=(-p "$t"); done
IFS=$'\t' read -r an ae cn ce < <(g log -1 --format='%an%x09%ae%x09%cn%x09%ce' "$N")
carrier=$({
  echo "rebuild-on.sh: the rebuilt tips of $in on $N, one parent each (scratch, not for merge)"
  echo
  printf '%s\n' "${tips[@]}"
} | GIT_AUTHOR_NAME=$an GIT_AUTHOR_EMAIL=$ae GIT_AUTHOR_DATE=$date_n GIT_COMMITTER_NAME=$cn GIT_COMMITTER_EMAIL=$ce GIT_COMMITTER_DATE=$date_n \
  g commit-tree "$N^{tree}" "${parents[@]}")

cp "$cpage_ctl" "$stem.cpage-controls.txt"
cp "$step1_ctl" "$stem.step1-controls.txt"
cp "$clag_ctl" "$stem.clag-controls.txt"
tmp=$(mktemp "$out.XXXXXX")
awk -v head="$N" -v cpage="$cpage_head" -v measure="$measure" -v cc="$stem.cpage-controls.txt" -v sc="$stem.step1-controls.txt" -v lc="$stem.clag-controls.txt" '
  /^HEAD=/ { print "HEAD=" head; next }
  /^CPAGE_HEAD=/ { print "CPAGE_HEAD=" cpage; next }
  /^LIMITS_MEASURE=/ { print "LIMITS_MEASURE=" measure; next }
  /^CPAGE_CONTROLS=/ { print "CPAGE_CONTROLS=" cc; next }
  /^STEP1_CONTROLS=/ { print "STEP1_CONTROLS=" sc; next }
  /^CLAG_CONTROLS=/ { print "CLAG_CONTROLS=" lc; next }
  { print }' "$in" > "$tmp"
{
  echo "# rebuild-on.sh: every commit of $in's series rebuilt onto $N, one REBUILT line each: a control's"
  echo "# patch-id (git patch-id --stable of the diff against its first parent) is the original's; the"
  echo "# measure's paths are the original's but for the named ones in loadtest/, _test.go and testdata."
  for r in "${records[@]}"; do
    read -r s c p1 rb np check <<< "$r"
    echo "# REBUILT series=$s commit=$c parent=$p1 rebuilt=$rb rebuilt_parent=$np $check"
  done
  echo "# V1SAME-ROUTES $routes"
  echo "# REBUILT-REF $ref $carrier: its parents are the $((${#parents[@]} / 2)) rebuilt tips"
} >> "$tmp"
mv "$tmp" "$out"
echo "rebuilt ${#records[@]} commits of ${#tips[@]} series onto $N; params $out; $ref at $carrier"

[ "$push" = 1 ] || exit 0
# The pre-push hook's leak check takes minutes for each branch pushed, hence one branch.
flock "${PUSH_LOCK:-/legion/scratch/tmp/i7290/push.lock}" timeout "${PUSH_TIMEOUT:-1800}" "${PUSH_GIT:-/opt/legion/bin/git}" --git-dir="$repo" push origin "$carrier:refs/heads/$ref"
listed=$(timeout 120 "${PUSH_GIT:-/opt/legion/bin/git}" --git-dir="$repo" ls-remote origin "refs/heads/$ref")
[ "$listed" = "$carrier	refs/heads/$ref" ] || { echo "rebuild-on.sh: origin does not hold $ref at $carrier ($listed)" >&2; exit 1; }
echo "pushed $ref at $carrier, read back"
