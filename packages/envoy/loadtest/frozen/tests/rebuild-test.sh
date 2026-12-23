#!/usr/bin/env bash
# tests/rebuild-test.sh [tools dir]: rebuild-on.sh's tests on a scratch repository and a local bare
# remote (no network), against <tools dir>/rebuild-on.sh (default: this script's parent):
#   clean     onto a head that changes another line, <params out> given relative: HEAD, CPAGE_HEAD,
#             LIMITS_MEASURE and the three (absolute) control files name the rebuilt commits; each
#             rebuilt commit's parent is the rebuilt parent (the c-page controls on the rebuilt
#             harness, the rest on the head); the measure is the harness merged into the head with
#             its own change, its parents the head and the harness, its 3 paths the same; the last
#             line of a step 1 name wins; one REBUILT line per commit, a control's with the original's
#             patch-id; Rebuilt-From in each message; the route list the measure's; a second run makes
#             the same commits; --push puts one branch on origin whose commit has the 5 tips as its
#             parents and the head's tree;
#   inside    a head that changes a line of the harness's loadtest/ file near the harness's change:
#             exit 0, the measure's REBUILT line names that path;
#   routes    a head that changes the v1-same route list: exit 0, V1SAME-ROUTES says it differs;
#   conflict  a head that changes a control's line: exit 3, a STOP line naming the series and the
#             file, nothing written;
#   patch-id  a head that changes a line of a control's context only (a clean merge): exit 3, a STOP
#             line naming the patch-id and the same changed lines in other context, nothing written;
#   rename    a head that renames a control's file: exit 3, a STOP line naming the patch-id and the
#             same hunks at the old and the new path;
#   both      a head that changes two controls' lines: exit 3, a STOP line for each;
#   outside   a head that changes a line beside the measure's own change in a server file: exit 3, a
#             STOP line naming that path;
#   no-merge  a LIMITS_MEASURE that is no merge: exit 3;
#   child     a c-page control that is no child of CPAGE_HEAD: exit 3;
#   far       a control built on a commit more than five commits away from the head: exit 3.
# Prints PASS or each FAIL; exits non-zero on any.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(cd "${1:-$(dirname "$here")}" && pwd)
T=$(mktemp -d)
fails=()
f() { fails+=("$*"); }
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t
export GIT_AUTHOR_DATE='1700000000 +0000' GIT_COMMITTER_DATE='1700000000 +0000'
R=$T/repo
g() { /usr/bin/git -C "$R" "$@"; }
/usr/bin/git init -q -b main "$R"
lines() { seq 1 30 | sed "s/^/$1 line /"; }
edit() { sed -i "$2s/.*/$3/" "$R/$1"; }
commit() { g add -A && g commit -q -m "$1" && g rev-parse HEAD; }
routes=packages/envoy/internal/dispatch/api/testdata/v1-same-routes.txt
mkdir -p "$R/loadtest" "$R/$(dirname "$routes")"
lines f > "$R/f.txt"; lines g > "$R/g.txt"; lines h > "$R/h.txt"; lines tool > "$R/loadtest/tool.txt"; lines route > "$R/$routes"
B0=$(commit base)
g checkout -q -b side
echo harness > "$R/harness.txt"
edit loadtest/tool.txt 5 "tool line 5 HARNESS"
X=$(commit "the harness")
g checkout -q main
edit h.txt 15 "h line 15 at the old head"
O=$(commit "old head")
g checkout -q -b cpage "$O"
echo "cpage 1" > "$R/cpage.txt"; H1=$(commit "c-page harness 1")
echo "cpage 2" >> "$R/cpage.txt"; H2=$(commit "c-page harness 2")
echo "cpage control" >> "$R/cpage.txt"; C1=$(commit "c-page control 1")
g checkout -q -b c1old "$H1"
echo "cpage stray" >> "$R/cpage.txt"; CSTRAY=$(commit "a control on the first harness commit")
g checkout -q -b s1 "$O"
edit f.txt 5 "f line 5 OLD STEP1 CONTROL"; S1OLD=$(commit "step 1 control s1, superseded")
g checkout -q -b s1b "$O"
edit f.txt 5 "f line 5 STEP1 CONTROL"; S1=$(commit "step 1 control s1")
g checkout -q -b k1 "$O"
edit g.txt 3 "g line 3 CLAG CONTROL"; K1=$(commit "c-lag control k1")
g checkout -q -b measure "$O"
g merge -q --no-commit side > /dev/null 2>&1
edit h.txt 1 "h line 1 THE MEASURE'S OWN CHANGE"
g add -A && g commit -q -m "measure: the old head and the harness"
M=$(g rev-parse HEAD)
head_on() { # head_on <branch> <message> <edit...>: a new head on the old one
  local b=$1 msg=$2
  shift 2
  g checkout -q -b "$b" "$O"
  while [ $# -gt 0 ]; do edit "$1" "$2" "$3"; shift 3; done
  commit "$msg"
}
NCLEAN=$(head_on nclean "new head" f.txt 25 "f line 25 NEW HEAD")
NCONFLICT=$(head_on nconflict "new head changing s1's line" f.txt 5 "f line 5 NEW HEAD")
NCTX=$(head_on nctx "new head changing a line of s1's context" f.txt 7 "f line 7 NEW HEAD")
NBOTH=$(head_on nboth "new head changing s1's and k1's lines" f.txt 5 "f line 5 NEW HEAD" g.txt 3 "g line 3 NEW HEAD")
NINSIDE=$(head_on ninside "new head changing the harness file's context" loadtest/tool.txt 7 "tool line 7 NEW HEAD")
NOUTSIDE=$(head_on noutside "new head changing a line beside the measure's own" h.txt 3 "h line 3 NEW HEAD")
NROUTES=$(head_on nroutes "new head changing the route list" "$routes" 9 "route line 9 NEW HEAD")
g checkout -q -b nrename "$O"
g mv f.txt f2.txt; NRENAME=$(commit "new head renaming f.txt")
g checkout -q -b far "$O"
for i in 1 2 3 4 5 6; do edit g.txt 20 "g line 20 far $i"; FAR=$(commit "far $i"); done
/usr/bin/git init -q --bare "$T/origin.git"
g remote add origin "$T/origin.git"

printf 'ctl1 %s\n' "$C1" > "$T/cpage.txt"
printf '1 s1 %s 1 file changed\n2 s1 %s 1 file changed\n' "$S1OLD" "$S1" > "$T/step1.txt"
printf 'k1 %s\n' "$K1" > "$T/clag.txt"
params() { # params <file> <cpage controls> <clag controls> [measure]
  printf '%s\n' LABEL=t HEAD= "BASE=$B0" "CPAGE_HEAD=$H2" "CPAGE_CONTROLS=$2" "STEP1_CONTROLS=$T/step1.txt" "CLAG_CONTROLS=$3" \
    "LIMITS_MEASURE=${4:-$M}" "CSHAPED_CPU_PLATFORM='AMD EPYC 9B45'" > "$1"
}
params "$T/in.conf" "$T/cpage.txt" "$T/clag.txt"
run() { REPO_GIT=$R/.git PUSH_GIT=/usr/bin/git PUSH_LOCK=$T/push.lock bash "$tools/rebuild-on.sh" "$@"; }
val() { (set -a && . "$1" && printf '%s' "${!2}"); }
parents() { g rev-list --parents -n 1 "$1" | cut -d' ' -f2-; }
pid() { g diff "$1" "$2" | g patch-id --stable | cut -d' ' -f1; }

# ---- clean
mkdir -p "$T/a" "$T/b"
(cd "$T/a" && run "$T/in.conf" "$NCLEAN" out.conf --push) > "$T/clean.out" 2>&1
rc=$?
o=$T/a/out.conf
if [ "$rc" != 0 ]; then
  f "clean: exit $rc ($(tail -2 "$T/clean.out" | paste -sd' '))"
else
  name= c1= n= s1= k1=
  [ "$(val "$o" HEAD)" = "$NCLEAN" ] || f "clean: HEAD is $(val "$o" HEAD)"
  h2=$(val "$o" CPAGE_HEAD); h1=$(parents "$h2")
  [ "$(parents "$h1")" = "$NCLEAN" ] || f "clean: the rebuilt c-page harness $h2 does not sit on the head through one rebuilt commit"
  [ "$(g show "$h2:cpage.txt" | paste -sd,)" = "cpage 1,cpage 2" ] && [ "$(g show "$h2:f.txt" | sed -n 25p)" = "f line 25 NEW HEAD" ] ||
    f "clean: the rebuilt harness's tree is not the head's with the harness's changes"
  [ "$(val "$o" CPAGE_CONTROLS)" = "$T/a/out.cpage-controls.txt" ] || f "clean: CPAGE_CONTROLS is $(val "$o" CPAGE_CONTROLS)"
  read -r name c1 < "$T/a/out.cpage-controls.txt"
  [ "$name" = ctl1 ] && [ "$(parents "$c1")" = "$h2" ] || f "clean: c-page control $name $c1's parent is $(parents "$c1"), not the rebuilt harness $h2"
  [ "$(wc -l < "$(val "$o" STEP1_CONTROLS)")" = 1 ] && read -r n name s1 < "$(val "$o" STEP1_CONTROLS)" && [ "$n $name" = "2 s1" ] &&
    [ "$(g show "$s1:f.txt" | sed -n 5p)" = "f line 5 STEP1 CONTROL" ] && [ "$(parents "$s1")" = "$NCLEAN" ] ||
    f "clean: step 1's controls are $(paste -sd'|' "$(val "$o" STEP1_CONTROLS)" 2> /dev/null), want s1's last line rebuilt on the head"
  read -r name k1 < "$(val "$o" CLAG_CONTROLS)"
  [ "$name" = k1 ] && [ "$(parents "$k1")" = "$NCLEAN" ] || f "clean: c-lag control $name $k1 does not sit on the head"
  m=$(val "$o" LIMITS_MEASURE)
  [ "$(parents "$m")" = "$NCLEAN $X" ] || f "clean: the rebuilt measure's parents are $(parents "$m"), want the head and the harness"
  [ "$(g show "$m:h.txt" | sed -n 1p)" = "h line 1 THE MEASURE'S OWN CHANGE" ] && g cat-file -e "$m:harness.txt" 2> /dev/null &&
    [ "$(g show "$m:loadtest/tool.txt" | sed -n 5p)" = "tool line 5 HARNESS" ] && [ "$(g show "$m:f.txt" | sed -n 25p)" = "f line 25 NEW HEAD" ] ||
    f "clean: the rebuilt measure is not the head with the harness and the measure's own change"
  grep -q "^# REBUILT series=limits-measure commit=$M parent=$O rebuilt=$m rebuilt_parent=$NCLEAN second_parent=$X paths=3 differ=\[\]$" "$o" ||
    f "clean: the measure's REBUILT line is $(grep 'series=limits-measure' "$o"), want its 3 paths the same"
  [ "$(grep -c '^# REBUILT ' "$o")" = 6 ] || f "clean: $(grep -c '^# REBUILT ' "$o") REBUILT lines, want 6 (two harness commits, three controls, the measure)"
  while read -r line; do
    c=$(sed -n 's/.* commit=\([0-9a-f]*\) .*/\1/p' <<< "$line") rb=$(sed -n 's/.* rebuilt=\([0-9a-f]*\) .*/\1/p' <<< "$line")
    g log -1 --format=%B "$rb" | grep -qx "Rebuilt-From: $c" || f "clean: $rb's message lacks Rebuilt-From: $c"
    grep -q 'series=limits-measure' <<< "$line" && continue
    p=$(sed -n 's/.* patch_id=\([0-9a-f]*\)$/\1/p' <<< "$line")
    [ -n "$p" ] && [ "$p" = "$(pid "$c^1" "$c")" ] && [ "$p" = "$(pid "$rb^1" "$rb")" ] || f "clean: patch-ids of $line"
  done < <(grep '^# REBUILT ' "$o")
  grep -q "^# V1SAME-ROUTES the rebuilt measure's $routes is $M's " "$o" || f "clean: $(grep V1SAME-ROUTES "$o"), want the route list the measure's"
  read -r _ _ ref carrier _ < <(grep '^# REBUILT-REF ' "$o")
  [ "$ref" = "legion/INFRA-7290.rebuilt-${NCLEAN:0:8}" ] && [ "$(parents "${carrier%:}" | tr ' ' '\n' | sort | paste -sd' ')" = "$(printf '%s\n' "$h2" "$c1" "$s1" "$k1" "$m" | sort | paste -sd' ')" ] &&
    [ "$(g rev-parse "${carrier%:}^{tree}")" = "$(g rev-parse "$NCLEAN^{tree}")" ] ||
    f "clean: REBUILT-REF $ref ${carrier%:} has the parents $(parents "${carrier%:}"), want the 5 tips on the head's tree"
  [ "$(/usr/bin/git --git-dir="$T/origin.git" rev-parse -q --verify "refs/heads/$ref")" = "${carrier%:}" ] || f "clean: origin lacks $ref at ${carrier%:}"
  grep -q "^pushed $ref at ${carrier%:}, read back$" "$T/clean.out" || f "clean: no read-back line"
  run "$T/in.conf" "$NCLEAN" "$T/b/out.conf" > /dev/null 2>&1
  [ "$(grep '^# REBUILT' "$T/a/out.conf")" = "$(grep '^# REBUILT' "$T/b/out.conf" 2> /dev/null)" ] || f "clean: a second run made other commits"
fi

# ---- inside and routes: the measure's own allowances, exit 0
mkdir -p "$T/inside" "$T/routes"
run "$T/in.conf" "$NINSIDE" "$T/inside/out.conf" > "$T/inside.out" 2>&1 || f "inside: exit $? ($(tail -2 "$T/inside.out" | paste -sd' '))"
grep -q "^# REBUILT series=limits-measure .* paths=3 differ=\[loadtest/tool.txt\]$" "$T/inside/out.conf" 2> /dev/null ||
  f "inside: the measure's REBUILT line is $(grep 'series=limits-measure' "$T/inside/out.conf" 2> /dev/null), want loadtest/tool.txt named"
run "$T/in.conf" "$NROUTES" "$T/routes/out.conf" > "$T/routes.out" 2>&1 || f "routes: exit $? ($(tail -2 "$T/routes.out" | paste -sd' '))"
grep -q "^V1SAME-ROUTES the rebuilt measure's $routes ([0-9a-f]*) differs from $M's " "$T/routes.out" &&
  grep -q "^# V1SAME-ROUTES the rebuilt measure's $routes ([0-9a-f]*) differs " "$T/routes/out.conf" 2> /dev/null ||
  f "routes: $(grep V1SAME-ROUTES "$T/routes.out"), want the route list named as differing"

# ---- conflict, patch-id, rename, both, outside, no-merge, child, far: exit 3, a STOP line, nothing written
stopped() { # stopped <case> <head> <in> <want STOP pattern>
  local out=$T/$1/out.conf rc
  mkdir -p "$T/$1"
  run "$3" "$2" "$out" --push > "$T/$1.out" 2>&1
  rc=$?
  [ "$rc" = 3 ] && grep -qE "^STOP $4" "$T/$1.out" || f "$1: exit $rc, $(tail -1 "$T/$1.out"), want exit 3 and STOP $4"
  [ -z "$(ls -A "$T/$1")" ] || f "$1: wrote $(ls "$T/$1" | paste -sd' ')"
}
before=$(/usr/bin/git --git-dir="$T/origin.git" for-each-ref | wc -l)
stopped conflict "$NCONFLICT" "$T/in.conf" "step1-s1: $S1 conflicts with $NCONFLICT in f.txt"
stopped patch-id "$NCTX" "$T/in.conf" "step1-s1: $S1's patch-id [0-9a-f]+ is [0-9a-f]+ rebuilt onto $NCTX as [0-9a-f]+: the same changed lines in other context$"
stopped rename "$NRENAME" "$T/in.conf" "step1-s1: $S1's patch-id [0-9a-f]+ is [0-9a-f]+ rebuilt onto $NRENAME as [0-9a-f]+: the same hunks at the paths \[f.txt\] then \[f2.txt\]$"
stopped both "$NBOTH" "$T/in.conf" "step1-s1: $S1 conflicts with $NBOTH in f.txt"
grep -q "^STOP clag-k1: $K1 conflicts with $NBOTH in g.txt" "$T/both.out" && grep -q '^rebuild-on.sh: 2 STOP lines; nothing written or pushed$' "$T/both.out" ||
  f "both: $(paste -sd'|' "$T/both.out"), want STOP lines for step1-s1 and clag-k1"
stopped outside "$NOUTSIDE" "$T/in.conf" "limits-measure: $M rebuilt onto $NOUTSIDE as [0-9a-f]+ differs from $M against $O outside loadtest/, _test.go and testdata, in \[h.txt\]$"
params "$T/in-nomerge.conf" "$T/cpage.txt" "$T/clag.txt" "$K1"
stopped no-merge "$NCLEAN" "$T/in-nomerge.conf" "limits-measure: $K1 is no merge of two parents"
printf 'ctl1 %s\n' "$CSTRAY" > "$T/cpage-stray.txt"
params "$T/in-stray.conf" "$T/cpage-stray.txt" "$T/clag.txt"
stopped child "$NCLEAN" "$T/in-stray.conf" "cpage-ctl1: $CSTRAY is no child of CPAGE_HEAD"
printf 'k1 %s\n' "$FAR" > "$T/clag-far.txt"
params "$T/in-far.conf" "$T/cpage.txt" "$T/clag-far.txt"
stopped far "$NCLEAN" "$T/in-far.conf" "clag-k1: more than 5 commits"
[ "$(/usr/bin/git --git-dir="$T/origin.git" for-each-ref | wc -l)" = "$before" ] || f "a stopped run pushed"

if [ "${#fails[@]}" = 0 ]; then
  echo "PASS rebuild-test: clean (6 commits, one branch with the 5 tips pushed, same commits twice), inside, routes, conflict, patch-id, rename, both, outside, no-merge, child, far"
  rm -rf "$T"
  exit 0
fi
printf 'FAIL %s\n' "${fails[@]}"
echo "work dir $T"
exit 1
