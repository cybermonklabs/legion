#!/usr/bin/env bash
# rebuild-on.sh <params in> <head> <params out> [--push]: rebuilds every commit that the params name
# beside the head onto <head>, and writes the params of a run at <head>. The series are CPAGE_HEAD (the
# c-page harness), each control of CPAGE_CONTROLS (on CPAGE_HEAD), of STEP1_CONTROLS and of
# CLAG_CONTROLS (on the head), and LIMITS_MEASURE (the limits harness merged into the head). A
# series is its tip's first-parent commits back to the first that <head> holds; each is rebuilt in
# order as a three-way merge of the commit onto the rebuilt parent (git merge-tree, the commit's first
# parent as the base), keeping any other parent, with the commit's author and message, the trailer
# Rebuilt-From and <head>'s commit date, so a second run makes the same commits.
# A conflict, or a rebuilt commit whose patch-id differs from the original's, prints a STOP line (for
# a patch-id, also whether the hunks are the same but for their paths and line numbers, or the
# changed lines are the same in other context); the tool goes on through every series, then exits 3
# with nothing written or pushed: a rebuilt control that differs is a code change, which goes to
# INFRA-7172's architect before the freeze.
# <params out> is <params in> with HEAD=<head>, CPAGE_HEAD, LIMITS_MEASURE and the three control
# files (<params out stem>.{cpage,step1,clag}-controls.txt, each in its input's form) set to the
# rebuilt ones, and one REBUILT comment line per rebuilt commit: series, commit, parent, rebuilt
# commit, its parent, the patch-id both share and the tip's branch. With --push, each tip goes to
# origin as a branch named for <head> (under push.lock), and the branches are read back.
set -euo pipefail
usage='usage: rebuild-on.sh <params in> <head> <params out> [--push]'
in=${1:?$usage} head_arg=${2:?$usage} out=${3:?$usage}
case ${4:-} in '') push=0 ;; --push) push=1 ;; *) echo "rebuild-on.sh: the fourth word is --push, not $4" >&2; exit 1 ;; esac
repo=${REPO_GIT:-/legion/repos/github.com/cybermonklabs/legion/.git}
g() { /usr/bin/git --git-dir="$repo" "$@"; }
MAX_CHAIN=5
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
pid() { g diff --no-color --no-ext-diff "$1" "$2" | g patch-id --stable | cut -d' ' -f1; }
hunks() { g diff --no-color --no-ext-diff "$1" "$2" | sed -E '/^(diff --git|index |--- |\+\+\+ )/d; s/^@@ -[0-9,]+ \+[0-9,]+ @@/@@/'; }
changed() { g diff --no-color --no-ext-diff "$1" "$2" | grep -E '^[-+]' | grep -vE '^(--- |\+\+\+ )'; }

declare -A new=() # commit -> its rebuilt commit
records=()
rebuild_commit() { # rebuild_commit <series> <commit> <rebuilt parent>: 1 after a STOP
  local s=$1 c=$2 np=$3 p1 tree merged others msg rb p_old p_new same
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
  rb=$(GIT_AUTHOR_NAME=$an GIT_AUTHOR_EMAIL=$ae GIT_AUTHOR_DATE=$ad GIT_COMMITTER_NAME=$cn GIT_COMMITTER_EMAIL=$ce GIT_COMMITTER_DATE=$date_n \
    g commit-tree "$tree" -p "$np" "${others[@]}" <<< "$msg") || { stop "$s: $c: git commit-tree failed"; return 1; }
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
  records+=("$s $c $p1 $rb $np ${p_old:-none}")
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
tips=()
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
rebuild limits-measure "$(param LIMITS_MEASURE)"
measure=$rebuilt_tip
if [ "$stops" != 0 ]; then
  echo "rebuild-on.sh: $stops STOP lines; nothing written or pushed"
  exit 3
fi

declare -A branch=()
for t in "${tips[@]}"; do
  s=${t%% *}
  case $s in
    cpage-harness) b=cpage-harness-${N:0:8} ;;
    limits-measure) b=limits-measure-${N:0:8} ;;
    *) b=ctl-${s%%-*}-${N:0:8}-${s#*-} ;;
  esac
  branch[$s]=legion/INFRA-7290.$b
done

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
  echo "# rebuild-on.sh: every commit of $in's series rebuilt onto $N, one REBUILT line each; its patch-id"
  echo "# (git patch-id --stable of the diff against its first parent) is the original's."
  for r in "${records[@]}"; do
    read -r s c p1 rb np p <<< "$r"
    b=-
    for t in "${tips[@]}"; do [ "$t" != "$s $rb" ] || b=${branch[$s]}; done
    echo "# REBUILT series=$s commit=$c parent=$p1 rebuilt=$rb rebuilt_parent=$np patch_id=$p branch=$b"
  done
} >> "$tmp"
mv "$tmp" "$out"
echo "rebuilt ${#records[@]} commits of ${#tips[@]} series onto $N; params $out"

[ "$push" = 1 ] || exit 0
refspecs=()
for t in "${tips[@]}"; do refspecs+=("${t#* }:refs/heads/${branch[${t%% *}]}"); done
# The pre-push hook's leak check and per-commit prepush step take minutes for a push of many branches.
flock "${PUSH_LOCK:-/legion/scratch/tmp/i7290/push.lock}" timeout "${PUSH_TIMEOUT:-2400}" "${PUSH_GIT:-/opt/legion/bin/git}" --git-dir="$repo" push origin "${refspecs[@]}"
listed=$(timeout 120 "${PUSH_GIT:-/opt/legion/bin/git}" --git-dir="$repo" ls-remote origin "${branch[@]/#/refs/heads/}")
for t in "${tips[@]}"; do
  grep -qxF "${t#* }	refs/heads/${branch[${t%% *}]}" <<< "$listed" || { echo "rebuild-on.sh: origin does not hold ${branch[${t%% *}]} at ${t#* }" >&2; exit 1; }
done
echo "pushed ${#tips[@]} branches, each read back at its commit"
