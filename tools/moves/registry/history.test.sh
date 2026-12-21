#!/usr/bin/env bash
# Harness for tools/moves/registry/history.sh, the reader of history.bzl's repository, over
# scratch repositories. Each mode's repository answers every git command the registry check runs
# (merge-base --all, merge-base --is-ancestor, rev-list --first-parent, manifest.ordered's log and
# its recursion into a merge's second parent, diff-tree, the registry's listing and its maps) as
# the source does: head mode at a head two commits past its merge base, at a head that merged main
# forward, at a pull request's merge commit behind main that adds two maps and over a criss-cross
# range whose two merge bases the fixture pins; merged-range mode, also over an entry that merges
# three parents, where git merge-tree of any two of them gives the source's tree; a local run with
# no mode in a git clone, a git worktree, a jj workspace and a colocated one once jj has taken
# git's HEAD. It holds the boundary commits and lists exactly them in shallow, every commit's whole
# tree without file bytes, the registry's files, also where a walk of the tree meets the registry's
# tree first at another path, and whole files only where the range adds a map: the merge base's,
# or in merged-range mode those of the entry's parents and of their merge bases; its bytes are the
# same over two runs, with no index, FETCH_HEAD, reflog or path of the source. A
# --filter=blob:none source has the files it lacks fetched in one batch, and a commit the checkout
# lacks is fetched from its origin with nothing of the checkout written. The no-base fact, a CI job
# with no mode, another CI_COMPARISON_KIND, an unknown mode and a range with no base read no git; a
# ref name for a commit id, a commit no one holds, commits the checkout lacks with no origin to
# fetch them from, a local run with no origin/main, a colocated jj workspace whose HEAD git moved
# after jj last ran, and each git read that fails write unset with the reason, which where the
# cause is in the checkout ends with the command that reads the history again, and a run once the
# cause is gone writes the history.
#
# Run from anywhere: bash tools/moves/registry/history.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../../.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh disable=SC1091 # the quality report runs ShellCheck without -x
source "$repo_root/.github/scripts/test-lib.sh"
tool=$script_dir/history.sh

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
unset "${!GIT_@}"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
  GIT_AUTHOR_NAME=fixture GIT_AUTHOR_EMAIL=fixture@example.invalid \
  GIT_COMMITTER_NAME=fixture GIT_COMMITTER_EMAIL=fixture@example.invalid
printf '[user]\nname = "fixture"\nemail = "fixture@example.invalid"\n' > "$work/jj.toml"
export JJ_CONFIG=$work/jj.toml
reg=tools/moves/registry

origin=$work/origin
tick=0
# put <path> <text>: writes a file of the origin's work tree.
put() {
  mkdir -p "$(dirname "$origin/$1")"
  printf '%s\n' "$2" > "$origin/$1"
}
# on <commit>: puts the origin's work tree at commit, detached.
on() { git -C "$origin" checkout -q --detach "$1"; }
# commit <message>: commits every change of the origin's work tree and prints the commit's id.
commit() {
  tick=$((tick + 1))
  git -C "$origin" add -A
  GIT_AUTHOR_DATE="$((1767225600 + tick)) +0000" GIT_COMMITTER_DATE="$((1767225600 + tick)) +0000" \
    git -C "$origin" commit -q -m "$1"
  git -C "$origin" rev-parse HEAD
}
# merge <commit>...: merges each commit into the origin's HEAD in one merge commit and prints its id.
# The octopus strategy of three or more parents prints its steps despite -q.
merge() {
  tick=$((tick + 1))
  GIT_AUTHOR_DATE="$((1767225600 + tick)) +0000" GIT_COMMITTER_DATE="$((1767225600 + tick)) +0000" \
    git -C "$origin" merge -q --no-ff --no-edit -m "merge $*" "$@" > /dev/null
  git -C "$origin" rev-parse HEAD
}

# The origin's history: main runs m00 (the root), m0, m1, m2 (the merge of the side commit s1,
# made from m0), m3, m4 (the merge of s2, made from m0) and m5 (the merge of the move branch at
# f2). The move branch, made from m1, adds the map one (f1), then the map two (f1b), then makes the
# move (f2); f3 merges main's m3 into it and f4 follows. pr is the merge commit of f2 onto m3, as
# GitHub makes a pull request's, which m4 leaves behind; plain changes c.txt alone over m3; late
# adds the map three over m5 and is on no branch a single-branch clone of main fetches; copy
# changes the registry over m5 and puts a copy of it under a/reg, where a walk of its tree meets
# the registry's tree first. octopus merges three parents over o0, which adds g.txt over m5: p1
# edits its line 1 over o0, and p2 its line 3 and p3 its line 9 over q, which edits line 5 over
# o0; p3 also adds the map four. So o0 and q are merge bases of two of them, and each two merge
# g.txt by its content.
git init -q -b main "$origin"
put README.md readme
put a/x.txt x0
put b.txt b0
put c.txt c0
put d/one/two/three.txt deep0
put tools/moves/README.md moves
put "$reg/BUILD.bazel" build
commit m00 > /dev/null
put README.md "readme m0"
m0=$(commit m0)
put a/x.txt x1
s1=$(commit s1)
on "$m0"
put b.txt b1
m1=$(commit m1)
m2=$(merge "$s1")
put c.txt c3
put "$reg/BUILD.bazel" "build 3"
m3=$(commit m3)
on "$m0"
put d/one/two/three.txt deep2
s2=$(commit s2)
on "$m3"
m4=$(merge "$s2")
on "$m1"
put "$reg/20260101000001-one/manifest.json" '{"id": "20260101000001-one"}'
f1=$(commit f1)
put "$reg/20260101000002-two/manifest.json" '{"id": "20260101000002-two"}'
f1b=$(commit f1b)
put e.txt moved
f2=$(commit f2)
f3=$(merge "$m3")
put e.txt after
f4=$(commit f4)
on "$m4"
m5=$(merge "$f2")
on "$m3"
pr=$(merge "$f2")
on "$m3"
put c.txt "c plain"
plain=$(commit plain)
on "$m5"
put "$reg/20260101000003-three/manifest.json" '{"id": "20260101000003-three"}'
late=$(commit late)
on "$m5"
put "$reg/BUILD.bazel" "build copy"
mkdir -p "$origin/a/reg"
cp -R "$origin/$reg/." "$origin/a/reg"
copy=$(commit copy)
on "$m5"
put g.txt "$(printf 'g%s\n' 1 2 3 4 5 6 7 8 9)"
o0=$(commit o0)
put g.txt "$(printf '%s\n' g1 g2 g3 g4 q5 g6 g7 g8 g9)"
q=$(commit q)
put g.txt "$(printf '%s\n' g1 g2 p3 g4 q5 g6 g7 g8 g9)"
p2=$(commit p2)
on "$q"
put g.txt "$(printf '%s\n' g1 g2 g3 g4 q5 g6 g7 g8 p9)"
put "$reg/20260101000004-four/manifest.json" '{"id": "20260101000004-four"}'
p3=$(commit p3)
on "$o0"
put g.txt "$(printf '%s\n' p1 g2 g3 g4 g5 g6 g7 g8 g9)"
p1=$(commit p1)
octopus=$(merge "$p2" "$p3")
git -C "$origin" branch -f main "$m5"
git -C "$origin" branch -f move "$f4"
git -C "$origin" branch -f pull "$pr"
git -C "$origin" branch -f plain "$plain"
git -C "$origin" branch -f late "$late"
git -C "$origin" branch -f copy "$copy"
git -C "$origin" branch -f octopus "$octopus"
git -C "$origin" checkout -q main
git -C "$origin" config uploadpack.allowFilter true
git -C "$origin" config uploadpack.allowAnySHA1InWant true

clone=$work/clone
git clone -q "file://$origin" "$clone"
source=$origin

# run <out> <checkout> <argument>...: the reader with those arguments, its status in $status, its
# standard output in $work/stdout and its standard error in $err.
run() {
  local out=$1 checkout=$2
  shift 2
  status=0
  bash "$tool" "$checkout" "$out" "$@" > "$work/stdout" 2> "$work/stderr" || status=$?
  err=$(cat "$work/stderr")
}

# fact <name>: the value facts.json gives name, as jq prints it (null, or the string).
fact() { jq -r --arg name "$1" '.[$name]' "$out/facts.json"; }

# gen <argument>...: git on the generated repository of $out.
gen() { git --git-dir="$out/repo" "$@"; }

# same <description> <argument>...: git gives the generated repository's answer the source's
# standard output, and both exit 0.
same() {
  local description=$1 want=0 got=0
  shift
  git -C "$source" "$@" > "$work/want" 2> /dev/null || want=$?
  gen "$@" > "$work/got" 2> /dev/null || got=$?
  check "$description" "$([ "$want" = 0 ] && [ "$got" = 0 ] && cmp -s "$work/want" "$work/got" && echo true || echo false)"
}

# same_status <description> <argument>...: git exits the same in both repositories.
same_status() {
  local description=$1 want=0 got=0
  shift
  git -C "$source" "$@" > /dev/null 2>&1 || want=$?
  gen "$@" > /dev/null 2>&1 || got=$?
  check "$description (exit $want)" "$(is "$got" "$want")"
}

# holds_to <head> <base>: what the check runs to hold head to base (check.holdTo): their merge
# bases, and after each of them the first-parent commits that add maps, the paths that differ, and
# the registry at both.
holds_to() {
  local head=$1 base=$2 mb
  same "  merge-base --all $head $base" merge-base --all "$head" "$base"
  for mb in $(git -C "$source" merge-base --all "$head" "$base"); do
    same "  manifest.ordered's log of $head after $mb" log --first-parent --diff-merges=first-parent --reverse \
      --no-renames --diff-filter=A --name-only -z '--format=%x00%H %P' "$head" "^$mb" -- "$reg/"
    same "  diff-tree $mb $head" diff-tree -r -z --no-renames --name-only "$mb" "$head"
    same "  the registry at $head" ls-tree -d -z --full-name --name-only "$head" -- "$reg/"
    same "  the registry at $mb" ls-tree -d -z --full-name --name-only "$mb" -- "$reg/"
  done
}

# merged_range <head> <base>: what check.MergedRange runs over base..head, and holds_to for each
# registry-changing first-parent commit and its first parent.
merged_range() {
  local head=$1 base=$2 commit
  same_status "  merge-base --is-ancestor $base $head" merge-base --is-ancestor "$base" "$head"
  same "  rev-list --first-parent --parents $base..$head" rev-list --first-parent --parents --reverse "$base..$head"
  same "  the registry-changing first-parent commits" rev-list --first-parent --full-history --reverse "$base..$head" -- "$reg"
  for commit in $(git -C "$source" rev-list --first-parent --full-history --reverse "$base..$head" -- "$reg"); do
    holds_to "$commit" "$(git -C "$source" rev-parse "$commit^1")"
  done
}

# files <commit>: true when the generated repository holds every file of commit's whole tree with
# the source's bytes.
files() {
  git -C "$source" ls-tree -r --format='%(objectname)' "$1" > "$work/oids"
  git -C "$source" cat-file --batch < "$work/oids" > "$work/want"
  gen cat-file --batch < "$work/oids" > "$work/got"
  cmp -s "$work/want" "$work/got" && echo true || echo false
}

# held <commit>:<path>: true when the generated repository holds the file the source holds there.
held() {
  gen cat-file -e "$(git -C "$source" rev-parse "$1")" 2> /dev/null && echo true || echo false
}

# lacked <commit>:<path>: true when the generated repository lacks that file.
lacked() { [ "$(held "$1")" = false ] && echo true || echo false; }

# commits: the commits the generated repository holds, sorted.
commits() { gen cat-file --batch-all-objects --batch-check='%(objecttype) %(objectname)' | sed -n 's/^commit //p' | sort; }

# sorted <commit>...: the commits, one a line, sorted.
sorted() { printf '%s\n' "$@" | sort; }

# whole: true when every commit the generated repository holds that shallow does not list has
# every parent it records there.
whole() {
  local commit parent
  for commit in $(commits); do
    grep -qx "$commit" "$out/repo/shallow" && continue
    for parent in $(gen cat-file commit "$commit" | sed -n '/^$/q;s/^parent //p'); do
      gen cat-file -e "$parent^{commit}" 2> /dev/null || {
        echo false
        return
      }
    done
  done
  echo true
}

# repository <head> <base>: the shape every written repository has: HEAD naming head through
# refs/heads/registry-head, origin/main naming base, the config written whole, loose objects
# alone, every included commit's whole tree, and nothing that names the source.
repository() {
  local head=$1 base=$2
  check "HEAD points at the named head" "$(is "$(cat "$out/repo/HEAD")" "ref: refs/heads/registry-head")"
  check "  refs/heads/registry-head is the head" "$(is "$(gen rev-parse HEAD)" "$head")"
  check "  refs/remotes/origin/main is the base" "$(is "$(gen rev-parse refs/remotes/origin/main)" "$base")"
  check "  the config is written whole" \
    "$(is "$(cat "$out/repo/config")" "$(printf '[core]\n\trepositoryformatversion = 0\n\tbare = false\n\tlogallrefupdates = false')")"
  check "  its files are HEAD, config, the two refs, shallow and loose objects alone" \
    "$(is "$(cd "$out" && find . -type f ! -path './repo/objects/??/*' | sort | paste -sd ' ')" \
      "./facts.json ./repo/HEAD ./repo/config ./repo/refs/heads/registry-head ./repo/refs/remotes/origin/main ./repo/shallow")"
  check "  shallow is sorted" "$(sort -c "$out/repo/shallow" 2> /dev/null && echo true || echo false)"
  check "  every commit's whole tree is there, without file bytes" \
    "$(gen rev-list --objects --filter=blob:none --all > /dev/null 2>&1 && echo true || echo false)"
  check "  every commit shallow does not list keeps all its parents" "$(whole)"
  check "  no file names the source's path" "$(grep -rqF -e "$work" "$out" && echo false || echo true)"
  check "  the copy with an empty work tree is a git checkout whose head is the named head" \
    "$(rm -rf "$work/copy" && mkdir -p "$work/copy" && cp -R "$out/repo" "$work/copy/.git" &&
      is "$(git -C "$work/copy" rev-parse --show-toplevel HEAD | paste -sd ' ')" "$(cd "$work/copy" && pwd -P) $head")"
}

echo "case: head mode at a head that merged main forward"
out=$work/forward
run "$out" "$clone" REGISTRY_MODE=head "REGISTRY_BASE_SHA=$m4" "REGISTRY_HEAD_SHA=$f4"
check "it exits 0" "$(is "$status" 0)"
check "it prints nothing to watch" "$(is "$(cat "$work/stdout")" "")"
check "facts.json holds the state, the reason, the mode, the base and the head" \
  "$(is "$(cat "$out/facts.json")" "$(printf '{\n  "state": "history",\n  "reason": "",\n  "mode": "head",\n  "base": "%s",\n  "head": "%s"\n}' "$m4" "$f4")")"
repository "$f4" "$m4"
check "it holds every commit after m00: the fork point m1 to the merge base m3 too" \
  "$(is "$(commits)" "$(sorted "$m0" "$s1" "$m1" "$m2" "$m3" "$s2" "$m4" "$f1" "$f1b" "$f2" "$f3" "$f4")")"
check "shallow lists exactly the boundary commit m0" "$(is "$(cat "$out/repo/shallow")" "$m0")"
holds_to "$f4" "$m4"
check "the range adds maps, so it holds every file of the merge base m3" "$(files "$m3")"
check "it holds each map at the head" "$(held "$f4:$reg/20260101000001-one/manifest.json")"
check "it holds the registry's files at the boundary commit" "$(held "$m0:$reg/BUILD.bazel")"
check "it holds no file of the head outside the registry" "$(lacked "$f4:e.txt")"

echo "case: the same run again writes the same bytes"
again=$work/forward-again
run "$again" "$clone" REGISTRY_MODE=head "REGISTRY_BASE_SHA=$m4" "REGISTRY_HEAD_SHA=$f4"
check "it exits 0" "$(is "$status" 0)"
check "every file has the same path and SHA-256" \
  "$(is "$(cd "$again" && find . -type f -exec sha256sum {} + | sort)" "$(cd "$out" && find . -type f -exec sha256sum {} + | sort)")"
check "  and there are files to compare" "$(is "$(find "$again/repo/objects" -type f | wc -l | tr -d ' ')" "$(find "$out/repo/objects" -type f | wc -l | tr -d ' ')")"

echo "case: head mode at a pull request's merge commit behind main, which adds two maps"
out=$work/pull
run "$out" "$clone" REGISTRY_MODE=head "REGISTRY_BASE_SHA=$m4" "REGISTRY_HEAD_SHA=$pr"
check "it exits 0" "$(is "$status" 0)"
repository "$pr" "$m4"
check "shallow lists exactly the boundary commit m0" "$(is "$(cat "$out/repo/shallow")" "$m0")"
holds_to "$pr" "$m4"
same "  manifest.ordered's recursion into the merge's second parent" log --first-parent --diff-merges=first-parent \
  --reverse --no-renames --diff-filter=A --name-only -z '--format=%x00%H %P' "$f2" "^$m3" -- "$reg/"
check "it holds every file of the merge base m3" "$(files "$m3")"

echo "case: head mode at a head three commits past its merge base"
out=$work/past
run "$out" "$clone" REGISTRY_MODE=head "REGISTRY_BASE_SHA=$m3" "REGISTRY_HEAD_SHA=$f2"
check "it exits 0" "$(is "$status" 0)"
repository "$f2" "$m3"
holds_to "$f2" "$m3"
check "it holds every file of the merge base m1" "$(files "$m1")"

echo "case: head mode at a head that adds no map and changes a path outside the registry"
out=$work/plain
run "$out" "$clone" REGISTRY_MODE=head "REGISTRY_BASE_SHA=$m4" "REGISTRY_HEAD_SHA=$plain"
check "it exits 0" "$(is "$status" 0)"
repository "$plain" "$m4"
check "it holds the commits of both sides of the merge base m3" \
  "$(gen cat-file -e "$plain^{commit}" && gen cat-file -e "$s2^{commit}" && echo true || echo false)"
check "shallow lists exactly the boundary commit m0" "$(is "$(cat "$out/repo/shallow")" "$m0")"
holds_to "$plain" "$m4"
check "no map is added, so it holds no file of the merge base outside the registry" "$(lacked "$m3:c.txt")"
check "it holds the registry's files at the merge base" "$(held "$m3:$reg/BUILD.bazel")"

echo "case: head mode over a criss-cross range, with two merge bases"
out=$work/criss-cross
check "the fixture's range is criss-cross: the merge bases of f4 and m5 are f2 and m3" \
  "$(is "$(git -C "$source" merge-base --all "$f4" "$m5" | sort)" "$(sorted "$f2" "$m3")")"
run "$out" "$clone" REGISTRY_MODE=head "REGISTRY_BASE_SHA=$m5" "REGISTRY_HEAD_SHA=$f4"
check "it exits 0" "$(is "$status" 0)"
repository "$f4" "$m5"
holds_to "$f4" "$m5"

echo "case: head mode at a head whose registry's tree is also at a path a walk of its tree meets first"
out=$work/registry-copy
run "$out" "$clone" REGISTRY_MODE=head "REGISTRY_BASE_SHA=$m5" "REGISTRY_HEAD_SHA=$copy"
check "it exits 0" "$(is "$status" 0)"
repository "$copy" "$m5"
holds_to "$copy" "$m5"
check "it holds the registry's files at the head" "$(held "$copy:$reg/BUILD.bazel")"

echo "case: merged-range mode over a merge group that merges the move branch"
out=$work/range
run "$out" "$clone" REGISTRY_MODE=merged-range "REGISTRY_BASE_SHA=$m4" "REGISTRY_HEAD_SHA=$m5"
check "it exits 0" "$(is "$status" 0)"
check "facts.json names the mode" "$(is "$(fact mode)" merged-range)"
repository "$m5" "$m4"
check "shallow lists exactly the boundary commits m0 and m1" "$(is "$(cat "$out/repo/shallow")" "$(sorted "$m0" "$m1")")"
merged_range "$m5" "$m4"
same "  manifest.ordered's recursion into the merge's second parent" log --first-parent --diff-merges=first-parent \
  --reverse --no-renames --diff-filter=A --name-only -z '--format=%x00%H %P' "$f2" "^$m4" -- "$reg/"
check "the merge adds maps, so it holds every file of its first parent m4" "$(files "$m4")"
check "  of its second parent f2 and of their merge base m1" "$(is "$(files "$f2") $(files "$m1")" "true true")"

echo "case: merged-range mode from a base with older fork points"
out=$work/range-older
run "$out" "$clone" REGISTRY_MODE=merged-range "REGISTRY_BASE_SHA=$m3" "REGISTRY_HEAD_SHA=$m5"
check "it exits 0" "$(is "$status" 0)"
repository "$m5" "$m3"
check "shallow lists exactly the boundary commit m0" "$(is "$(cat "$out/repo/shallow")" "$m0")"
merged_range "$m5" "$m3"
same "  the first commit of the range" cat-file commit "$m4"

echo "case: merged-range mode over an entry that merges three parents"
out=$work/octopus
run "$out" "$clone" REGISTRY_MODE=merged-range "REGISTRY_BASE_SHA=$o0" "REGISTRY_HEAD_SHA=$octopus"
check "it exits 0" "$(is "$status" 0)"
repository "$octopus" "$o0"
merged_range "$octopus" "$o0"
check "the fixture's entry merges p1, p2 and p3" "$(is "$(git -C "$source" rev-parse "$octopus^@" | paste -sd ' ')" "$p1 $p2 $p3")"
check "  whose merge bases are o0 (p1 with either) and q (p2 and p3)" \
  "$(is "$(git -C "$source" merge-base --all "$p1" "$p2") $(git -C "$source" merge-base --all "$p1" "$p3") $(git -C "$source" merge-base --all "$p2" "$p3")" "$o0 $o0 $q")"
for name in p1 p2 p3 o0 q; do
  check "the entry adds a map, so it holds every file of $name" "$(files "${!name}")"
done
check "it holds no file the entry alone has" "$(lacked "$octopus:g.txt")"
same "  git merge-tree of p1 and p2" merge-tree --write-tree "$p1" "$p2"
same "  git merge-tree of p1 and p3" merge-tree --write-tree "$p1" "$p3"
same "  git merge-tree of p2 and p3" merge-tree --write-tree "$p2" "$p3"

echo "case: a local run with no mode, in a git clone"
git -C "$clone" checkout -q -b topic "$plain"
out=$work/local
run "$out" "$clone"
check "it exits 0" "$(is "$status" 0)"
check "facts.json names no mode" "$(is "$(fact mode)" null)"
check "its head is HEAD and its base origin/main" "$(is "$(fact head) $(fact base)" "$plain $m5")"
repository "$plain" "$m5"
holds_to "$plain" "$m5"
clone_git=$(cd "$clone/.git" && pwd -P)
check "it watches HEAD, the branch HEAD names, origin/main and packed-refs" \
  "$(is "$(sort "$work/stdout")" "$(printf 'watch %s\n' "$clone_git/HEAD" "$clone_git/packed-refs" "$clone_git/refs/heads/topic" "$clone_git/refs/remotes/origin/main" | sort)")"

echo "case: a local run with no mode, in a git worktree, whose .git is a file"
git -C "$clone" worktree add -q --detach "$work/tree" "$late"
out=$work/worktree
run "$out" "$work/tree"
check "it exits 0" "$(is "$status" 0)"
check "its head is the worktree's HEAD" "$(is "$(fact head)" "$late")"
check "it watches the worktree's HEAD and the common directory's origin/main and packed-refs" \
  "$(is "$(sort "$work/stdout")" "$(printf 'watch %s\n' "$clone_git/worktrees/tree/HEAD" "$clone_git/packed-refs" "$clone_git/refs/remotes/origin/main" | sort)")"
holds_to "$late" "$m5"

echo "case: a local run with no mode, in a jj workspace with no git directory"
jj git clone --quiet --no-colocate "file://$origin" "$work/jj" 2> /dev/null
jj -R "$work/jj" new --quiet "$plain" 2> /dev/null
out=$work/jj-out
run "$out" "$work/jj"
check "it exits 0" "$(is "$status" 0)"
check "its head is jj's @-, and its base origin/main" "$(is "$(fact head) $(fact base)" "$plain $m5")"
check "it has nothing to watch" "$(is "$(cat "$work/stdout")" "")"
holds_to "$plain" "$m5"

echo "case: a local run with no mode, in a colocated jj workspace where git moved HEAD after jj last ran"
jj git clone --quiet --colocate "file://$origin" "$work/colo" 2> /dev/null
jj -R "$work/colo" new --quiet "$plain" 2> /dev/null
git -C "$work/colo" checkout -q --detach "$late"
colo=$(cd "$work/colo" && pwd -P)
out=$work/colo-out
run "$out" "$work/colo"
check "it exits 0" "$(is "$status" 0)"
check "it writes unset" "$(is "$(fact state)" unset)"
check "the reason names git's HEAD and jj's @-" "$(contains "$(fact reason)" "git's HEAD is $late and jj's @- is $plain")"
check "  and says to run a jj command first" "$(contains "$(fact reason)" "run a jj command")"
check "it writes no repository" "$(test -e "$out/repo" && echo false || echo true)"
check "it watches git's HEAD" "$(contains "$(cat "$work/stdout")" "^watch $colo/.git/HEAD$")"
check "  and jj's working copy, which the jj command writes where HEAD stays as git left it" \
  "$(contains "$(cat "$work/stdout")" "^watch $colo/.jj/working_copy/checkout$")"
jj -R "$work/colo" status > /dev/null 2>&1
run "$out" "$work/colo"
check "after a jj command it writes the history of git's HEAD" "$(is "$(fact state) $(fact head)" "history $late")"
check "  and watches jj's working copy no longer" "$(grep -q working_copy "$work/stdout" && echo false || echo true)"
holds_to "$late" "$m5"

echo "case: a local run with no mode where origin/main cannot be read"
git -C "$clone" update-ref -d refs/remotes/origin/main
out=$work/no-main
run "$out" "$clone"
check "it exits 0" "$(is "$status" 0)"
check "it writes unset" "$(is "$(fact state)" unset)"
check "the reason names origin/main" "$(contains "$(fact reason)" "origin/main")"
check "it writes no repository" "$(test -e "$out/repo" && echo false || echo true)"
check "it still watches origin/main, so a fetch of it reads again" "$(contains "$(cat "$work/stdout")" "^watch $clone_git/refs/remotes/origin/main$")"
git -C "$clone" update-ref refs/remotes/origin/main "$m5"

echo "case: a --filter=blob:none source"
partial=$work/partial
git clone -q --filter=blob:none "file://$origin" "$partial"
printf '#!/bin/sh\necho "$@" >> "%s"\nexec git upload-pack "$@"\n' "$work/uploads.log" > "$work/upload-pack.sh"
chmod +x "$work/upload-pack.sh"
git -C "$partial" config remote.origin.uploadpack "$work/upload-pack.sh"
lacks=$(for path in a/x.txt c.txt d/one/two/three.txt "$reg/BUILD.bazel"; do
  GIT_NO_LAZY_FETCH=1 git -C "$partial" cat-file -e "$m1:$path" 2> /dev/null || echo "$path"
done | paste -sd ' ')
check "the clone lacks four files of the merge base m1" "$(is "$lacks" "a/x.txt c.txt d/one/two/three.txt $reg/BUILD.bazel")"
out=$work/partial-out
run "$out" "$partial" REGISTRY_MODE=head "REGISTRY_BASE_SHA=$m3" "REGISTRY_HEAD_SHA=$f2"
check "it exits 0" "$(is "$status" 0)"
check "it fetches what it lacks in one batch" "$(is "$(wc -l < "$work/uploads.log" | tr -d ' ')" 1)"
check "it holds every file of the merge base m1" "$(files "$m1")"
check "its bytes are those a complete clone gives" \
  "$(is "$(cd "$out" && find . -type f -exec sha256sum {} + | sort)" "$(cd "$work/past" && find . -type f -exec sha256sum {} + | sort)")"

echo "case: a commit the checkout lacks, which its origin holds"
lone=$work/lone
git clone -q --single-branch --branch main "file://$origin" "$lone"
check "the clone lacks late" "$(git -C "$lone" cat-file -e "$late^{commit}" 2> /dev/null && echo false || echo true)"
before_refs=$(git -C "$lone" for-each-ref --format='%(refname) %(objectname)')
before_objects=$(find "$lone/.git/objects" -type f | sort)
before_config=$(cat "$lone/.git/config")
out=$work/lone-out
run "$out" "$lone" REGISTRY_MODE=head "REGISTRY_BASE_SHA=$m5" "REGISTRY_HEAD_SHA=$late"
check "it exits 0" "$(is "$status" 0)"
check "it writes the history" "$(is "$(fact state) $(fact head)" "history $late")"
repository "$late" "$m5"
holds_to "$late" "$m5"
check "it holds every file of the merge base m5" "$(files "$m5")"
check "the clone's refs are as they were" "$(is "$(git -C "$lone" for-each-ref --format='%(refname) %(objectname)')" "$before_refs")"
check "the clone's objects are as they were" "$(is "$(find "$lone/.git/objects" -type f | sort)" "$before_objects")"
check "the clone's configuration is as it was" "$(is "$(cat "$lone/.git/config")" "$before_config")"
check "the clone has no shallow list and no FETCH_HEAD" "$(test -e "$lone/.git/shallow" || test -e "$lone/.git/FETCH_HEAD" && echo false || echo true)"
check "no scratch repository is left" "$(is "$(find "$out" -maxdepth 1 -name '.fetch.*' | wc -l | tr -d ' ')" 0)"

echo "case: a commit no one holds"
absent=0123456789abcdef0123456789abcdef01234567
out=$work/absent
run "$out" "$lone" REGISTRY_MODE=head "REGISTRY_BASE_SHA=$m5" "REGISTRY_HEAD_SHA=$absent"
check "it exits 0" "$(is "$status" 0)"
check "it writes unset" "$(is "$(fact state)" unset)"
check "the reason names the commit" "$(contains "$(fact reason)" "$absent")"
check "it writes no repository" "$(test -e "$out/repo" && echo false || echo true)"
check "no scratch repository is left" "$(is "$(find "$out" -maxdepth 1 -name '.fetch.*' | wc -l | tr -d ' ')" 0)"

echo "case: commits the checkout lacks, with no origin to fetch them from"
orphan=$work/orphan
git init -q "$orphan"
out=$work/orphan-out
run "$out" "$orphan" REGISTRY_MODE=head "REGISTRY_BASE_SHA=$m5" "REGISTRY_HEAD_SHA=$late"
check "it exits 0" "$(is "$status" 0)"
check "it writes unset" "$(is "$(fact state)" unset)"
check "the reason names the commits and the missing origin, then how to read the history again" \
  "$(contains "$(fact reason)" "lacks $late $m5 and names no origin to fetch it from; .*\`bazel fetch --force --repo=@registry_history\`")"
check "it writes no repository" "$(test -e "$out/repo" && echo false || echo true)"
git -C "$orphan" remote add origin "file://$origin"
run "$out" "$orphan" REGISTRY_MODE=head "REGISTRY_BASE_SHA=$m5" "REGISTRY_HEAD_SHA=$late"
check "once it names an origin, the reader run again writes the history" "$(is "$(fact state) $(fact head)" "history $late")"

echo "case: a ref name for a commit id"
out=$work/ref-name
run "$out" "$clone" REGISTRY_MODE=head REGISTRY_BASE_SHA=main "REGISTRY_HEAD_SHA=$f4"
check "it writes unset" "$(is "$(fact state)" unset)"
check "the reason says main is no full commit id" "$(contains "$(fact reason)" "REGISTRY_BASE_SHA is main, which is not a full commit id")"

# A stand-in for git, first on PATH, that fails each git command whose arguments hold
# HISTORY_TEST_FAIL as git fails a read it cannot make, and runs git for every other.
faulty=$work/faulty
mkdir -p "$faulty"
# shellcheck disable=SC2016 # the stand-in's sh expands these
printf '#!/bin/sh\ncase " $* " in *"$HISTORY_TEST_FAIL"*) echo "fatal: injected failure" >&2; exit 128 ;; esac\nexec "%s" "$@"\n' \
  "$(command -v git)" > "$faulty/git"
chmod +x "$faulty/git"
# fault <arguments> <reason> <checkout> <argument>...: the reader, with the stand-in failing each
# git command whose arguments hold arguments, writes unset with a reason that says what it could
# not read (reason, a regular expression), quotes git's error and then names the command that
# reads the history again, since Bazel keeps the state.
fault() {
  local pattern=$1 reason=$2 out=$work/fault
  shift 2
  rm -rf -- "$out"
  HISTORY_TEST_FAIL=$pattern PATH=$faulty:$PATH run "$out" "$@"
  check "a failed git $pattern: it exits 0" "$(is "$status" 0)"
  check "  it writes unset" "$(is "$(fact state)" unset)"
  check "  the reason says what it could not read, with git's error, then how to read it again" \
    "$(contains "$(fact reason)" "$reason: fatal: injected failure; .*\`bazel fetch --force --repo=@registry_history\`")"
  check "  it writes no repository" "$(test -e "$out/repo" && echo false || echo true)"
}

echo "case: each git read that fails"
id='[0-9a-f]\{40\}'
forward=("$clone" REGISTRY_MODE=head "REGISTRY_BASE_SHA=$m4" "REGISTRY_HEAD_SHA=$f4")
fault "rev-parse --show-object-format" "cannot read the format of the checkout's objects" "${forward[@]}"
fault "rev-list --boundary" "cannot walk the commits of the range" "${forward[@]}"
fault "merge-base --is-ancestor" "cannot read whether $id is an ancestor of $id" "${forward[@]}"
fault "rev-list $m3 --not" "cannot walk the commits from $id to $id" "${forward[@]}"
fault "--parents --stdin" "cannot read the parents of the range's commits" "${forward[@]}"
fault "--git-path shallow" "cannot read where the checkout keeps its shallow list" "${forward[@]}"
fault "rev-list --objects" "cannot list the trees of the range's commits" "${forward[@]}"
fault "--batch-check=%(objecttype)" "cannot read the registry's tree at each commit of the range" "${forward[@]}"
fault "ls-tree -r" "cannot list the files of $id" "${forward[@]}"
fault "ls-tree -d" "cannot list the registry's directories at $id" "${forward[@]}"
fault "--batch-check=%(objectname)" "cannot read which files of the range the checkout holds" "${forward[@]}"
range=("$clone" REGISTRY_MODE=merged-range "REGISTRY_BASE_SHA=$m4" "REGISTRY_HEAD_SHA=$m5")
fault "--first-parent --full-history" "cannot list the first-parent commits of $id\.\.$id that change the registry" "${range[@]}"
fault "rev-parse --verify" "cannot read the first parent of $id" "${range[@]}"
fault "^@" "cannot read the parents of $id" "${range[@]}"
fault "merge-base --all $m4 $f2" "cannot read the merge bases of $id and $id" "${range[@]}"
fault "--git-common-dir" "cannot read where the checkout keeps HEAD and its refs" "$clone"
fault "symbolic-ref" "cannot read the branch HEAD names" "$clone"
fault " init " "cannot make the scratch repository the fetch writes into" \
  "$lone" REGISTRY_MODE=head "REGISTRY_BASE_SHA=$m5" "REGISTRY_HEAD_SHA=$late"
fault "HEAD^{commit}" "cannot read HEAD, git's head of the colocated jj workspace" "$work/colo"

echo "case: the reader run again once the cause of a failed read is gone, as bazel fetch --force runs it"
out=$work/fault
rm -rf -- "$out"
HISTORY_TEST_FAIL="rev-list --boundary" PATH=$faulty:$PATH run "$out" "${forward[@]}"
check "the failed read writes unset" "$(is "$(fact state)" unset)"
run "$out" "${forward[@]}"
check "the run in the same directory writes the history" "$(is "$(fact state) $(fact head)" "history $f4")"
check "  with the bytes a first run writes" \
  "$(is "$(cd "$out" && find . -type f -exec sha256sum {} + | sort)" "$(cd "$work/forward" && find . -type f -exec sha256sum {} + | sort)")"

# Stand-ins for git and jj, first on PATH, log each run and fail: a state that reads no git leaves
# their log empty.
stand_ins=$work/stand-ins
mkdir -p "$stand_ins"
for program in git jj; do
  # shellcheck disable=SC2016 # the stand-in's sh expands these
  printf '#!/bin/sh\necho "$0 $*" >> "%s"\nexit 1\n' "$work/stand-ins.log" > "$stand_ins/$program"
  chmod +x "$stand_ins/$program"
done
# no_git <out> <argument>...: the reader with the stand-ins first on PATH.
no_git() {
  local out=$1
  shift
  : > "$work/stand-ins.log"
  PATH=$stand_ins:$PATH run "$out" "$clone" "$@"
}

echo "case: the no-base fact"
for range in "" "REGISTRY_MODE=merged-range REGISTRY_BASE_SHA=$m3 REGISTRY_HEAD_SHA=$m5"; do
  out=$work/none-$((${#range} > 0))
  read -ra given <<< "$range"
  no_git "$out" CI_COMPARISON_KIND=none "${given[@]}"
  check "it exits 0 (range: ${range:-none})" "$(is "$status" 0)"
  check "  it writes the no-base fact" "$(is "$(fact state)" none)"
  check "  it writes no repository" "$(test -e "$out/repo" && echo false || echo true)"
  check "  it runs no git and no jj" "$(is "$(cat "$work/stand-ins.log")" "")"
done

echo "case: another CI_COMPARISON_KIND"
out=$work/kind
no_git "$out" CI_COMPARISON_KIND=commit REGISTRY_MODE=head "REGISTRY_BASE_SHA=$m4" "REGISTRY_HEAD_SHA=$f4"
check "it exits 0" "$(is "$status" 0)"
check "it writes unset" "$(is "$(fact state)" unset)"
check "the reason names the kind" "$(contains "$(fact reason)" 'CI_COMPARISON_KIND is "commit": a run with no base passes none')"
check "it runs no git and no jj" "$(is "$(cat "$work/stand-ins.log")" "")"

echo "case: a CI job that names no mode"
out=$work/ci
no_git "$out" GITHUB_ACTIONS=true
check "it exits 0" "$(is "$status" 0)"
check "it writes unset" "$(is "$(fact state)" unset)"
check "the reason names the missing mode" "$(contains "$(fact reason)" "REGISTRY_MODE is unset on GitHub Actions")"
check "it writes no repository" "$(test -e "$out/repo" && echo false || echo true)"
check "it runs no git and no jj" "$(is "$(cat "$work/stand-ins.log")" "")"
check "it has nothing to watch" "$(is "$(cat "$work/stdout")" "")"

echo "case: an unknown mode"
out=$work/unknown
no_git "$out" REGISTRY_MODE=first-parent "REGISTRY_BASE_SHA=$m3" "REGISTRY_HEAD_SHA=$m5"
check "it exits 0" "$(is "$status" 0)"
check "it writes the mode, unread" "$(is "$(fact state) $(fact mode)" "unread first-parent")"
check "it writes the range as given" "$(is "$(fact base) $(fact head)" "$m3 $m5")"
check "it writes no repository" "$(test -e "$out/repo" && echo false || echo true)"
check "it runs no git and no jj" "$(is "$(cat "$work/stand-ins.log")" "")"

echo "case: a mode with no base"
out=$work/no-base
no_git "$out" REGISTRY_MODE=head "REGISTRY_HEAD_SHA=$f4"
check "it writes the mode, unread, with an empty base" "$(is "$(fact state) $(fact mode) [$(fact base)]" "unread head []")"
check "it runs no git and no jj" "$(is "$(cat "$work/stand-ins.log")" "")"

echo "case: a mode whose value holds JSON's special characters"
out=$work/quoted
no_git "$out" "REGISTRY_MODE=a \"quoted\" \\ mode" "REGISTRY_BASE_SHA=$m3" "REGISTRY_HEAD_SHA=$m5"
check "facts.json keeps the mode's bytes" "$(is "$(fact mode)" 'a "quoted" \ mode')"

echo "case: bad arguments"
run "$work/bad" "$clone" REGISTRY_RANGE=head
check "an unknown variable: it exits 2" "$(is "$status" 2)"
check "  it names the variable" "$(contains "$err" "REGISTRY_RANGE")"
run "$work/bad" "$clone" REGISTRY_MODE
check "a name with no value: it exits 2" "$(is "$status" 2)"
status=0
bash "$tool" "$clone" > /dev/null 2>&1 || status=$?
check "no output directory: it exits 2" "$(is "$status" 2)"

summary "history.sh writes the history the registry check reads, with the source's answers, or the state that says why it read none"
