#!/usr/bin/env bash
# rebuild-on.sh <params in> <head> <params out> [--push]: rebuilds every commit that the params name
# beside the head onto <head>, and writes the params of a run at <head>.
#
# The control series are CPAGE_HEAD (the c-page harness), each control of CPAGE_CONTROLS (on
# CPAGE_HEAD), and each control of STEP1_CONTROLS and of CLAG_CONTROLS (on the head). A series is its
# tip's first-parent commits back to the first that <head> holds; each is rebuilt in order as a
# three-way merge of the commit onto the rebuilt parent (git merge-tree, the commit's first parent as
# the base). A rebuilt commit counts by INFRA-7172's architect's ruling (Envoy ad6f314e) when one of
# these holds, which its REBUILT line names with both patch-ids (git patch-id --stable of the diff
# against the first parent):
#   exact         the patch-ids are the same;
#   renamed       they are the same once the original's paths go through the rename map: the renames
#                 of the head's renumber commits (first-parent commits from the series' base to the
#                 head whose every entry is a rename), in order, written in the params as RENAME lines;
#   context-only  the added and removed lines are byte for byte the original's, in the same files (by
#                 the map) and order;
#   resolved      the merge conflicted only on whole, independent elements of the srcs, deps, data or
#                 embed lists of BUILD.bazel files (Envoy 4676c3e3; a conflict in args or inside an
#                 expression stops): resolve-build-list.py keeps both sides' lines there, every other
#                 file's change is the original's, and the resolution's diff goes in the params as a
#                 RESOLVED block and in <stem>.notices.txt as a NOTICE block for the architect;
#   skip-append   for a control that a SKIP-APPEND line of the params names (step 1's csame-4b, by the
#                 same ruling), whose one change is a test name added to the end of the one
#                 anchored(<list>) value after "-test.skip" in a go_test's args: the rebuilt commit
#                 makes that change to the head's value instead of merging (skip-append.py), so the
#                 list stays one value; a head without that one form stops. Its diff goes in the params
#                 and the notices as for resolved.
# Any other difference or conflict is a STOP. Each control must have an EXPECT line in the params (its
# expected failure, which analyze/controls.sh holds its run to); one without is a STOP.
# A byte-identical ckept-4 slice [1:2] would also omit the scoped key on a four-key head.
# That control must be replaced through STEP1_CONTROLS' last-row-wins rule with keys 1,2,4.
# Its fresh commit then uses the same rebuild and patch-identity checks as every other control.
#
# LIMITS_MEASURE is one merge: the limits harness (its second parent) merged into an older head (its
# first parent), with the merge's own resolution. It is rebuilt as the merge of that second parent
# into <head> with the same resolution: the three-way merge of <head> and the measure on the
# measure's first parent, with the parents <head> and the second parent. Its check is path by path:
# for each path of either diff, the rebuilt merge's diff against <head> and the measure's against its
# first parent must be the same, except in loadtest/, _test.go files and testdata, where a difference
# is named in the record. The #6916 part (L-6916) reads its v1-same route list from LIMITS_MEASURE, so
# the V1SAME-ROUTES line names the rebuilt measure's list and whether it is the measure's.
#
# Each rebuilt commit keeps the original's author and message, with the trailer Rebuilt-From, and
# takes <head>'s commit date, so a second run makes the same commits. The tool goes on through every
# series, then exits 3 with nothing written or pushed if any STOP was printed.
#
# <params out> is <params in> with HEAD=<head>, CPAGE_HEAD, LIMITS_MEASURE and the three control files
# (<params out stem>.{cpage,step1,clag}-controls.txt, absolute, each in its input's form) set to the
# rebuilt ones, then the RENUMBER and RENAME lines, one REBUILT line per rebuilt commit, the RESOLVED
# blocks, the V1SAME-ROUTES line and the REBUILT-REF line: one commit whose parents are every rebuilt
# tip, on <head>'s tree, so that one branch, legion/INFRA-7290.rebuilt-<head8>-<commit8>, makes every
# rebuilt commit reachable on origin; a run with other inputs at the same head names another branch, so
# no push ever replaces one. With --push, that branch goes to origin (under push.lock) and is read back.
set -euo pipefail
usage='usage: rebuild-on.sh <params in> <head> <params out> [--push]'
in=${1:?$usage} head_arg=${2:?$usage} out=${3:?$usage}
case ${4:-} in '') push=0 ;; --push) push=1 ;; *) echo "rebuild-on.sh: the fourth word is --push, not $4" >&2; exit 1 ;; esac
here=$(cd "$(dirname "$0")" && pwd)
# The params name their files under ${FROZEN:?}/inputs.
export FROZEN=$here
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
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
stops=0
stop() { echo "STOP $*"; stops=$((stops + 1)); }
diffof() { g diff --no-color --no-ext-diff --no-renames "$@"; }
pidof() { g patch-id --stable | cut -d' ' -f1; }

# The rename map of a series' base: the renames of each renumber commit from the base to the head (a
# first-parent commit that renames a file of a migrations/ directory), composed in order, as
# "<path at the base>\t<path at the head>" lines.
declare -A mapfile_of=()
renumbers=()
map_of() { # map_of <base>: sets map to the map file
  local base=$1 f c entries
  if [ -z "${mapfile_of[$base]:-}" ]; then
    f=$work/map-$base
    : > "$f"
    for c in $(g rev-list --reverse --first-parent --no-merges "$base..$N"); do
      entries=$(g diff-tree -r -M --name-status --no-commit-id "$c^" "$c" | grep $'^R[0-9]*\t' || true)
      grep -q $'\t[^\t]*/migrations/[^/\t]*\t' <<< "$entries" || continue
      printf '%s\n' "${renumbers[@]}" | grep -qx "$c $base" || renumbers+=("$c $base")
      awk -F'\t' -v OFS='\t' 'FILENAME == ARGV[1] { r[$2] = $3; next }
        { if ($2 in r) { used[$2] = 1; $2 = r[$2] } print }
        END { for (o in r) if (!(o in used)) print o, r[o] }' <(printf '%s\n' "$entries") "$f" | sort -u > "$f.new"
      mv "$f.new" "$f"
    done
    mapfile_of[$base]=$f
  fi
  map=${mapfile_of[$base]}
}
# mapped <map file>: a diff on stdin with each path the map names rewritten.
mapped() {
  awk -v mapf="$1" 'BEGIN { while ((getline l < mapf) > 0) { split(l, a, "\t"); m[a[1]] = a[2] } }
    /^diff --git a\// { p = $3; sub(/^a\//, "", p); if (p in m) $0 = "diff --git a/" m[p] " b/" m[p] }
    /^--- a\// { p = substr($0, 7); if (p in m) $0 = "--- a/" m[p] }
    /^\+\+\+ b\// { p = substr($0, 7); if (p in m) $0 = "+++ b/" m[p] }
    { print }'
}
# changed: a diff on stdin as "<path>\t<added or removed line>" lines, in order.
changed() {
  awk '/^diff --git / { hdr = 1; next } /^@@ / { hdr = 0 }
    hdr && /^--- a\// { p = substr($0, 7); next } hdr && /^\+\+\+ b\// { p = substr($0, 7); next } hdr { next }
    /^[-+]/ { print p "\t" $0 }'
}
# sections <diff file> <dir>: "<path>\t<patch-id>" for each file of a diff.
sections() {
  awk -v d="$2" '/^diff --git a\// { p = $3; sub(/^a\//, "", p); f = d "/" (++n); print p "\t" f > (d "/index") } f { print > f }' "$1"
  [ -f "$2/index" ] || return 0
  while IFS=$'\t' read -r p f; do printf '%s\t%s\n' "$p" "$(pidof < "$f")"; done < "$2/index"
}

declare -A new=() # commit -> its rebuilt commit
records=()
: > "$work/notices"
: > "$work/resolved-blocks"
commit_as() { # commit_as <series> <commit> <tree> <rebuilt parent>: prints the rebuilt commit; 1 after a STOP
  local s=$1 c=$2 tree=$3 np=$4 o others=() msg an ae ad cn ce
  for o in $(g rev-list --parents -n 1 "$c" | cut -d' ' -f3-); do others+=(-p "$o"); done
  msg=$(g log -1 --format=%B "$c" | g interpret-trailers --trailer "Rebuilt-From: $c")
  IFS=$'\t' read -r an ae ad cn ce < <(g log -1 --format='%an%x09%ae%x09%ad%x09%cn%x09%ce' --date=raw "$c")
  GIT_AUTHOR_NAME=$an GIT_AUTHOR_EMAIL=$ae GIT_AUTHOR_DATE=$ad GIT_COMMITTER_NAME=$cn GIT_COMMITTER_EMAIL=$ce GIT_COMMITTER_DATE=$date_n \
    g commit-tree "$tree" -p "$np" "${others[@]}" <<< "$msg" || { stop "$s: $c: git commit-tree failed"; return 1; }
}
make_commit() { # make_commit <series> <commit> <rebuilt parent> [resolve]: prints the rebuilt commit; 1 after a STOP
  local s=$1 c=$2 np=$3 resolve=${4:-} p1 tree merged path blob mode files
  p1=$(g rev-parse "$c^1")
  : > "$work/resolved-$c"
  if ! merged=$(g merge-tree --write-tree --name-only --no-messages --merge-base="$p1" "$np" "$c"); then
    tree=$(head -1 <<< "$merged")
    files=$(tail -n +2 <<< "$merged" | sort -u)
    if [ "$resolve" != resolve ]; then
      stop "$s: $c conflicts with $np in $(paste -sd' ' <<< "$files")"
      return 1
    fi
    for path in $files; do
      case ${path##*/} in BUILD.bazel | BUILD) ;; *)
        stop "$s: $c conflicts with $np in $(paste -sd' ' <<< "$files")"
        return 1 ;;
      esac
      if ! g cat-file blob "$tree:$path" 2> /dev/null | python3 -B "$here/resolve-build-list.py" > "$work/resolved.blob" 2> "$work/resolve.err"; then
        stop "$s: $c conflicts with $np in $path, not only on whole elements of a srcs, deps, data or embed list ($(cat "$work/resolve.err"))"
        return 1
      fi
      blob=$(g hash-object -w "$work/resolved.blob")
      mode=$(g ls-tree "$tree" -- "$path" | awk '{ print $1 }')
      rm -f "$work/index"
      GIT_INDEX_FILE=$work/index g read-tree "$tree"
      GIT_INDEX_FILE=$work/index g update-index --cacheinfo "$mode,$blob,$path"
      tree=$(GIT_INDEX_FILE=$work/index g write-tree)
      echo "$path" >> "$work/resolved-$c"
    done
  fi
  tree=$(head -1 <<< "$merged")
  [ ! -s "$work/resolved-$c" ] || tree=$(GIT_INDEX_FILE=$work/index g write-tree)
  commit_as "$s" "$c" "$tree" "$np"
}
# skip_rule <series>: "<path>\t<test>" of the params' SKIP-APPEND line for the series, or nothing.
skip_rule() { sed -n 's/^# SKIP-APPEND //p' "$in" | jq -r --arg s "$1" 'select(.control == $s) | [.path, .test] | @tsv'; }
rebuild_skip() { # rebuild_skip <series> <commit> <rebuilt parent> <path> <test>: 1 after a STOP
  local s=$1 c=$2 np=$3 path=$4 test=$5 p1 files tree blob mode rb
  p1=$(g rev-parse "$c^1")
  files=$(g diff --name-only "$p1" "$c" | paste -sd' ')
  if [ "$files" != "$path" ]; then
    stop "$s: $c changes [$files], not only $path, so the skip rule cannot rebuild it"
    return 1
  fi
  if ! g cat-file blob "$p1:$path" | python3 -B "$here/skip-append.py" "$test" > "$work/skip.orig" 2> "$work/skip.err"; then
    stop "$s: $c's parent $p1 has not the one skip form in $path ($(cat "$work/skip.err"))"
    return 1
  fi
  if ! g cat-file blob "$c:$path" | cmp -s - "$work/skip.orig"; then
    stop "$s: $c's change to $path is not $test added to the end of its parent's one -test.skip value"
    return 1
  fi
  if ! g cat-file blob "$np:$path" 2> "$work/skip.err" | python3 -B "$here/skip-append.py" "$test" > "$work/skip.blob" 2>> "$work/skip.err"; then
    stop "$s: $np's $path has not the one form \"-test.skip\", anchored(<list>) in a go_test's args ($(paste -sd' ' "$work/skip.err"))"
    return 1
  fi
  blob=$(g hash-object -w "$work/skip.blob")
  mode=$(g ls-tree "$np" -- "$path" | awk '{ print $1 }')
  rm -f "$work/index"
  GIT_INDEX_FILE=$work/index g read-tree "$np"
  GIT_INDEX_FILE=$work/index g update-index --cacheinfo "$mode,$blob,$path"
  tree=$(GIT_INDEX_FILE=$work/index g write-tree)
  rb=$(commit_as "$s" "$c" "$tree" "$np") || { stops=$((stops + 1)); echo "$rb"; return 1; }
  {
    echo "NOTICE $s: $c rebuilt onto $np as $rb by the skip rule: $test added to the end of the list of"
    echo "the one anchored value after \"-test.skip\" in $path's go_test args at the head; nothing else changed."
    echo "--- the original change ($c against $p1)"
    diffof "$p1" "$c" -- "$path"
    echo "--- the rebuilt change ($rb against $np)"
    diffof "$np" "$rb" -- "$path"
    echo "END NOTICE"
  } >> "$work/notices"
  {
    echo "# RESOLVED series=$s commit=$c rebuilt=$rb paths=[$path] rule=skip-append: the resolution's diff against the head"
    diffof "$np" "$rb" -- "$path" | sed 's/^/#   /'
  } >> "$work/resolved-blocks"
  new[$c]=$rb
  records+=("$s $c $p1 $rb $np match=skip-append patch_id=$(diffof "$p1" "$c" | pidof) rebuilt_patch_id=$(diffof "$np" "$rb" | pidof) resolved=[$path]")
}
rebuild_commit() { # rebuild_commit <series> <commit> <rebuilt parent> <series base>: 1 after a STOP
  local s=$1 c=$2 np=$3 base=$4 p1 rb p_old p_new match resolved p q rule
  rule=$(skip_rule "$s")
  if [ -n "$rule" ]; then
    rebuild_skip "$s" "$c" "$np" "${rule%%$'\t'*}" "${rule#*$'\t'}"
    return
  fi
  p1=$(g rev-parse "$c^1")
  rb=$(make_commit "$s" "$c" "$np" resolve) || { stops=$((stops + 1)); echo "$rb"; return 1; }
  map_of "$base"
  diffof "$p1" "$c" > "$work/old.diff"
  diffof "$np" "$rb" > "$work/new.diff"
  mapped "$map" < "$work/old.diff" > "$work/old.mapped"
  p_old=$(pidof < "$work/old.diff")
  p_new=$(pidof < "$work/new.diff")
  resolved=$(paste -sd' ' "$work/resolved-$c")
  if [ -n "$resolved" ]; then
    rm -rf "$work/so" "$work/sn" && mkdir "$work/so" "$work/sn"
    sections "$work/old.mapped" "$work/so" > "$work/so.ids"
    sections "$work/new.diff" "$work/sn" > "$work/sn.ids"
    if [ "$(cut -f1 "$work/so.ids" | sort)" != "$(cut -f1 "$work/sn.ids" | sort)" ]; then
      stop "$s: $c rebuilt onto $np as $rb after resolving [$resolved] changes the files [$(cut -f1 "$work/sn.ids" | paste -sd' ')], not the original's [$(cut -f1 "$work/so.ids" | paste -sd' ')]"
      return 1
    fi
    while IFS=$'\t' read -r p q; do
      grep -qxF "$p" "$work/resolved-$c" && continue
      [ "$q" = "$(awk -F'\t' -v p="$p" '$1 == p { print $2 }' "$work/sn.ids")" ] && continue
      stop "$s: $c rebuilt onto $np as $rb after resolving [$resolved] changes $p otherwise than the original"
      return 1
    done < "$work/so.ids"
    match="match=resolved patch_id=${p_old:-none} rebuilt_patch_id=${p_new:-none} resolved=[$resolved]"
    {
      echo "NOTICE $s: $c rebuilt onto $np as $rb. Its change and the head's conflicted only on whole elements of"
      echo "srcs, deps, data or embed lists in [$resolved]; rebuild-on.sh kept both sides' lines (the head's, then"
      echo "the control's) and changed nothing else."
      for p in $(cat "$work/resolved-$c"); do
        echo "--- the original change to $p ($c against $p1, by the rename map)"
        mapped "$map" < "$work/old.diff" | awk -v p="$p" '/^diff --git / { on = ($3 == "a/" p) } on'
        echo "--- the rebuilt change to $p ($rb against $np)"
        diffof "$np" "$rb" -- "$p"
      done
      echo "END NOTICE"
    } >> "$work/notices"
    {
      echo "# RESOLVED series=$s commit=$c rebuilt=$rb paths=[$resolved] rule=build-list: the resolution's diff against the head"
      for p in $(cat "$work/resolved-$c"); do diffof "$np" "$rb" -- "$p" | sed 's/^/#   /'; done
    } >> "$work/resolved-blocks"
  elif [ "$p_old" = "$p_new" ]; then
    match="match=exact patch_id=${p_old:-none}"
  elif [ "$(pidof < "$work/old.mapped")" = "$p_new" ]; then
    match="match=renamed patch_id=${p_old:-none} rebuilt_patch_id=${p_new:-none}"
  elif [ "$(changed < "$work/old.mapped")" = "$(changed < "$work/new.diff")" ]; then
    match="match=context-only patch_id=${p_old:-none} rebuilt_patch_id=${p_new:-none}"
  else
    stop "$s: $c's patch-id ${p_old:-none} is ${p_new:-none} rebuilt onto $np as $rb, and its added and removed lines differ from the original's by the rename map"
    return 1
  fi
  if [ "$s" = step1-ckept-4 ]; then
    local source=packages/envoy/internal/dispatch/refs/backlink_store.go credential_only before after
    credential_only=$'\t\twhere c.issue_key = $1 and c.definition_id = d.id and c.part = any((` + backlinkKeysFunction.call("$3::jsonb") + `)[1:2] || (` + backlinkKeysFunction.call("$3::jsonb") + `)[4:4])'
    before=$(g cat-file blob "$np:$source") || { stop "$s: $np has no readable $source"; return 1; }
    after=$(g cat-file blob "$rb:$source") || { stop "$s: $rb has no readable $source"; return 1; }
    if grep -qF backlinkScopedAuthorPart <<< "$before" &&
      ! grep -qxF "$credential_only" <<< "$after"; then
      stop "$s: $c does not preserve the scoped key on $np; replace its STEP1_CONTROLS row with a candidate-relative credential-only control"
      return 1
    fi
  fi
  new[$c]=$rb
  records+=("$s $c $p1 $rb $np $match")
}
rebuild() { # rebuild <series> <tip>: sets rebuilt_tip, empty after a STOP
  local s=$1 tip c chain=() np
  rebuilt_tip=
  if [ "$s" != cpage-harness ] && ! sed -n 's/^# EXPECT //p' "$in" | jq -e --arg s "$s" 'select(.control == $s)' > /dev/null 2>&1; then
    stop "$s: no EXPECT line in $in names its expected failure"
    return 0
  fi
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
  local base=$c
  while [ -n "${new[$base]:-}" ]; do base=$(g rev-parse "$base^1"); done
  for c in "${chain[@]}"; do
    rebuild_commit "$s" "$c" "$np" "$base" || return 0
    np=${new[$c]}
  done
  tips+=("$s $np")
  rebuilt_tip=$np
}
expected() { [[ $1 =~ (^|/)loadtest/|_test\.go$|(^|/)testdata/ ]]; }
pathpid() { diffof "$1" "$2" -- "$3" | pidof; }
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
  while IFS= read -r p; do old[$p]=$(pathpid "$p1" "$m" "$p"); done < <(diffof --name-only "$p1" "$m")
  while IFS= read -r p; do now[$p]=$(pathpid "$N" "$rb" "$p"); done < <(diffof --name-only "$N" "$rb")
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
    routes="the #6916 part reads $ROUTES from the rebuilt LIMITS_MEASURE $rb ($(g rev-parse -q --verify "$rb:$ROUTES" || echo absent)), the same list as $m's"
  else
    routes="the #6916 part reads $ROUTES from the rebuilt LIMITS_MEASURE $rb ($(g rev-parse -q --verify "$rb:$ROUTES" || echo absent)), changed from $m's ($(g rev-parse -q --verify "$m:$ROUTES" || echo absent))"
  fi
  tips+=("$s $rb")
  rebuilt_tip=$rb
}
tips=()
routes=
stem=$(realpath -m "${out%.conf}")
rebuild cpage-harness "$(param CPAGE_HEAD)"
cpage_head=$rebuilt_tip
cpage_ctl=$work/cpage-ctl step1_ctl=$work/step1-ctl clag_ctl=$work/clag-ctl
: > "$cpage_ctl"
: > "$step1_ctl"
: > "$clag_ctl"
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
[ ! -s "$work/notices" ] || cat "$work/notices"
echo "V1SAME-ROUTES $routes"

parents=()
for t in $(printf '%s\n' "${tips[@]#* }" | awk '!seen[$0]++'); do parents+=(-p "$t"); done
IFS=$'\t' read -r an ae cn ce < <(g log -1 --format='%an%x09%ae%x09%cn%x09%ce' "$N")
carrier=$({
  echo "rebuild-on.sh: the rebuilt tips of $(basename "$in") on $N, one parent each (scratch, not for merge)"
  echo
  printf '%s\n' "${tips[@]}"
} | GIT_AUTHOR_NAME=$an GIT_AUTHOR_EMAIL=$ae GIT_AUTHOR_DATE=$date_n GIT_COMMITTER_NAME=$cn GIT_COMMITTER_EMAIL=$ce GIT_COMMITTER_DATE=$date_n \
  g commit-tree "$N^{tree}" "${parents[@]}")
ref=legion/INFRA-7290.rebuilt-${N:0:8}-${carrier:0:8}

cp "$cpage_ctl" "$stem.cpage-controls.txt"
cp "$step1_ctl" "$stem.step1-controls.txt"
cp "$clag_ctl" "$stem.clag-controls.txt"
if [ -s "$work/notices" ]; then cp "$work/notices" "$stem.notices.txt"; else rm -f "$stem.notices.txt"; fi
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
  echo "# rebuild-on.sh: every commit of $in's series rebuilt onto $N, one REBUILT line each, with how it"
  echo "# matches its original (exact, renamed, context-only or resolved; the header of rebuild-on.sh)."
  for r in "${renumbers[@]}"; do
    read -r c base <<< "$r"
    echo "# RENUMBER commit=$c base=$base: $(g log -1 --format=%s "$c")"
  done
  for f in "${mapfile_of[@]}"; do
    [ -s "$f" ] && awk -F'\t' -v b="${f##*/map-}" '{ print "# RENAME base=" b " " $1 " -> " $2 }' "$f"
  done
  for r in "${records[@]}"; do
    read -r s c p1 rb np check <<< "$r"
    echo "# REBUILT series=$s commit=$c parent=$p1 rebuilt=$rb rebuilt_parent=$np $check"
  done
  cat "$work/resolved-blocks"
  echo "# V1SAME-ROUTES $routes"
  echo "# REBUILT-REF $ref $carrier: its parents are the $((${#parents[@]} / 2)) rebuilt tips"
} >> "$tmp"
mv "$tmp" "$out"
echo "rebuilt ${#records[@]} commits of ${#tips[@]} series onto $N; params $out; $ref at $carrier$([ ! -s "$work/notices" ] || echo "; notices $stem.notices.txt")"

[ "$push" = 1 ] || exit 0
# The pre-push hook's leak check takes minutes for each branch pushed, hence one branch. The issue's
# agents on this pod share one push lock; a pod without the issue's scratch tree takes one of its own.
lock=${PUSH_LOCK:-/legion/scratch/tmp/i7290/push.lock}
[ -n "${PUSH_LOCK:-}" ] || [ -d "$(dirname "$lock")" ] || lock=${TMPDIR:-/tmp}/infra-7290-push.lock
flock "$lock" timeout "${PUSH_TIMEOUT:-1800}" "${PUSH_GIT:-/opt/legion/bin/git}" --git-dir="$repo" push origin "$carrier:refs/heads/$ref"
listed=$(timeout 120 "${PUSH_GIT:-/opt/legion/bin/git}" --git-dir="$repo" ls-remote origin "refs/heads/$ref")
[ "$listed" = "$carrier	refs/heads/$ref" ] || { echo "rebuild-on.sh: origin does not hold $ref at $carrier ($listed)" >&2; exit 1; }
echo "pushed $ref at $carrier, read back"
