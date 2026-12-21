#!/usr/bin/env bash
# Prints the daemon API contract entries a commit holds, in main's merge order: the order a
# stamped build of that commit numbers them in, the first L + 1 and the k-th L + k, L being
# api.LastNumberedContract (packages/daemon/internal/api/contracts.go). An entry is a file
# packages/daemon/internal/api/contract_<id>_<slug>.go, <id> 14 digits and <slug>
# [a-z0-9]+(-[a-z0-9]+)*; an entry's `_test.go` rows are no entry.
#
# usage: scripts/daemon-contract-order.sh [--stamp] [--main <ref>] <rev>
#   --stamp       print the list as one line in the stamp form a build links in as
#                 github.com/sjawhar/legion/daemon/internal/api.contractOrder: `v1:`, then
#                 the ids comma-separated (`v1:` alone for a commit of no entry)
#   --main <ref>  the ref whose first-parent line is main (default refs/remotes/origin/main)
#   <rev>         the commit whose entries it prints, one id a line
#   exit: 0 printed, 1 the clone cannot answer (it names why), 2 a usage error
#
# The order (dispatch://INFRA-1569/spec, "How a build reads the merge order"):
#   1. B is the newest commit of main's first-parent line that <rev> holds. The entries main's
#      first-parent history adds up to B come first, in the order that history adds them, and
#      the entries of one commit in id order.
#   2. Then the entries <rev> holds and B does not. Where <rev>'s first-parent line past B holds
#      no merge commit, as a merge group's line and a merge bot staging's (one squash commit a
#      pull request) do, they come in the order that line adds them: main takes those squash
#      commits as the group or the staging built them. Where a merge of that line has a parent B
#      does not hold, that parent is a pull request's head the merge brings in: the train's group
#      (a force-march/ branch) merges one pull request a merge, and an integration branch can
#      merge many in one merge (`jj new main A B C`). The bot lands each pull request on main as
#      one squash commit, a stack's layers bottom first, so the line is then read one change at a
#      time, in its order: for such a merge, each such parent, in the merge's order of parents but
#      after each other such parent that it holds (a layer it is stacked on), with the entries its
#      head holds that neither the merge's first parent nor such a lower layer holds, and then the
#      entries the merge adds against its first parent; for each other commit of the line, the
#      entries it adds against its first parent, so a fix commit above the merge numbers its
#      entries after the merge's pull requests. The entries of one change come in id order.
#      Otherwise, where each merge of the line merges commits B holds, as on a branch that
#      forward-merges main, they come in id order.
# Production runs builds of main alone, and of two builds of main the older is an ancestor of
# the newer, so the older build's entries are the first ones of the newer's list and keep their
# numbers in it. An unstamped build numbers its entries by id instead, and no production build is
# unstamped.
#
# It reads commits and trees alone, never a blob, so a blobless clone (--filter=blob:none) is
# enough. It reads the history of <rev> and of main: main's alone misses a merge group's queued
# entries and a pull request's own commits. Where a shallow clone cuts the history of <rev>, it
# fails naming the commit it lacks, so a shallow clone never gives a short list.
#
# Run from anywhere in the clone: bash scripts/daemon-contract-order.sh --stamp HEAD
# CI runs it in release.yaml's legion_build, worker-image.yaml's build and, through
# bazel/go/contract-order-status.sh, the stamped test runs of ci.yaml's test legs;
# scripts/daemon-contract-order.test.sh tests it.
set -euo pipefail
export LC_ALL=C

readonly name=daemon-contract-order.sh
readonly api=packages/daemon/internal/api
readonly entry="^${api}/contract_([0-9]{14})_[a-z0-9]+(-[a-z0-9]+)*[.]go\$"

usage() {
  sed -n '/^# usage: /,/^#   exit: /p' "$0" | sed 's/^# \{0,1\}//' >&2
  exit 2
}

die() {
  echo "${name}: $*" >&2
  exit 1
}

stamp=false
main=refs/remotes/origin/main
rev=''
while [[ $# -gt 0 ]]; do
  case $1 in
    --stamp) stamp=true ;;
    --main)
      [[ $# -ge 2 ]] || usage
      main=$2
      shift
      ;;
    -*) usage ;;
    *)
      [[ -z $rev ]] || usage
      rev=$1
      ;;
  esac
  shift
done
[[ -n $rev ]] || usage

# The paths below are the repository's, from the top of its working tree, while ls-tree and
# diff-tree take a pathspec, and ls-tree prints names, relative to the directory git runs in. So
# the script reads from the top wherever it is started: started in packages/daemon, those reads
# would find no entry and print `v1:` alone.
top=$(git rev-parse --show-toplevel) || die "not in a git checkout"
cd "$top"

head=$(git rev-parse --verify --quiet "${rev}^{commit}") || die "${rev} names no commit of this clone"
tip=$(git rev-parse --verify --quiet "${main}^{commit}") ||
  die "${main} names no commit of this clone: fetch main (git fetch --filter=blob:none origin refs/heads/main:refs/remotes/origin/main), or name main's ref with --main"

work=$(mktemp -d "${TMPDIR:-/tmp}/daemon-contract-order.XXXXXX")
trap 'rm -rf -- "$work"' EXIT

git rev-list "$head" >"$work/held"
git rev-list --first-parent "$tip" >"$work/main"

# A shallow clone's history ends at the commits its shallow file lists, each of which names in
# its own object the parents the clone does not hold. Every commit <rev> holds is read below,
# directly or as an ancestor of B, so one such cut among them makes the list short.
shallow=$(git rev-parse --git-path shallow)
if [[ -s $shallow ]]; then
  cuts=$(grep -Fx -f "$shallow" "$work/held") || [[ $? == 1 ]]
  for cut in $cuts; do
    git cat-file commit "$cut" >"$work/cut"
    parent=$(sed -n '/^$/q; s/^parent //p' "$work/cut" | sed -n 1p)
    [[ -z $parent ]] ||
      die "this clone lacks commit ${parent}, the parent of ${cut}, which ${rev} holds: it is shallow there. Fetch the history of ${rev} and of main (git fetch --filter=blob:none --unshallow origin ${head} refs/heads/main:refs/remotes/origin/main)"
  done
fi

base=$(grep -m1 -Fx -f "$work/held" "$work/main") ||
  die "${rev} holds no commit of ${main}'s first-parent line"

# entries <commit>: the ids of the entries the commit holds, in id order, one a line; two
# entries of one id are refused, since a build could not tell which a stamp's id names.
entries() {
  git ls-tree --name-only "$1" "$api/" | sed -En "s#${entry}#\\1#p" | sort >"$work/ids"
  local twice
  twice=$(uniq -d "$work/ids")
  [[ -z $twice ]] || die "$1 holds two entries of the id $(printf '%s' "$twice" | sed -n 1p)"
  cat "$work/ids"
}

# added: reads `<commit> <parent>` lines, oldest first, and prints the id of each entry each
# commit adds against that parent, a commit's in id order. A line of a commit alone is a root,
# read against the empty tree. diff-tree heads each commit's names with its id, which awk turns
# into the commit's rank.
added() {
  git diff-tree --stdin --root -r --no-renames --name-only --diff-filter=A -- "$api/" |
    awk '/^[0-9a-f]+$/ { commit++; next } { print commit, $0 }' |
    sed -En "s#^([0-9]+) ${entry#^}#\\1 \\2#p" | sort -s -k1,1n -k2,2 | cut -d' ' -f2
}

rank() {
  awk '
    FILENAME == ARGV[1] { order[++n] = $1; wanted[$1] = 1; next }
    ($1 in wanted) && !($1 in done) { done[$1] = 1; print $1 }
    END { for (i = 1; i <= n; i++) if (!(order[i] in done)) print order[i] }
  ' "$1" -
}

entries "$head" >"$work/at-rev"
entries "$base" >"$work/at-base"
comm -12 "$work/at-base" "$work/at-rev" >"$work/first"
comm -13 "$work/at-base" "$work/at-rev" >"$work/then"

# holds <ancestor> <descendant>: 0 where the descendant's history holds the ancestor, 1 where it
# does not; any other answer of git ends the script, naming both.
holds() {
  local status=0
  git merge-base --is-ancestor "$1" "$2" || status=$?
  [[ $status -le 1 ]] || die "git merge-base --is-ancestor $1 $2 failed (status ${status})"
  return "$status"
}

# ids_of <commit>...: the ids of the entries any of the commits holds, in id order, each once.
ids_of() {
  local commit
  for commit; do
    git ls-tree --name-only "$commit" "$api/" | sed -En "s#${entry}#\\1#p"
  done | sort -u
}

# place <pull>: appends the pull to placed after each other pull of the same merge that it holds
# (stacked), so a stack's layers come bottom first, as the bot lands them; pulls that hold none of
# each other keep the merge's order of parents. placed_list marks each pull placed. The two strings
# hold their words between spaces, so a test for one is a test for " <word> ".
place() {
  local lower
  [[ $placed_list != *" $1 "* ]] || return 0
  placed_list+="$1 "
  for lower in "${pulls[@]}"; do
    [[ $stacked != *" $1>$lower "* ]] || place "$lower"
  done
  placed+=("$1")
}

# The line past B, oldest first, read one change at a time into sequence (rule 2 above): each
# commit against its first parent, a run of them read by one added; and before a merge, each
# parent of it that B does not hold, a pull request's head, in the order place gives, with the
# entries it holds that neither the merge's first parent nor a pull it stacks on holds, in id
# order. merges says the line holds a merge, and brings that a merge of it has such a parent. An
# array that can be empty is read as ${a[@]+"${a[@]}"}, which bash before 4.4 needs under set -u.
git rev-list --first-parent --reverse --parents "$head" "^$base" >"$work/line"
merges=false brings=false
: >"$work/pending"
: >"$work/sequence"
while read -r -a commit; do
  pulls=()
  for ((i = 2; i < ${#commit[@]}; i++)); do
    merges=true
    holds "${commit[i]}" "$base" || pulls+=("${commit[i]}")
  done
  stacked=' ' placed_list=' ' placed=()
  for upper in ${pulls[@]+"${pulls[@]}"}; do
    for lower in "${pulls[@]}"; do
      [[ $lower == "$upper" ]] || ! holds "$lower" "$upper" || stacked+="$upper>$lower "
    done
  done
  for pull in ${pulls[@]+"${pulls[@]}"}; do
    place "$pull"
  done
  for pull in ${placed[@]+"${placed[@]}"}; do
    brings=true
    added <"$work/pending" >>"$work/sequence"
    : >"$work/pending"
    before=("${commit[1]}")
    for lower in "${pulls[@]}"; do
      [[ $stacked != *" $pull>$lower "* ]] || before+=("$lower")
    done
    ids_of "$pull" >"$work/pull"
    ids_of "${before[@]}" >"$work/before"
    comm -23 "$work/pull" "$work/before" >>"$work/sequence"
  done
  printf '%s\n' "${commit[*]:0:2}" >>"$work/pending"
done <"$work/line"
added <"$work/pending" >>"$work/sequence"

{
  git rev-list --first-parent --reverse --parents "$base" | awk '{ print (NF > 1 ? $1 " " $2 : $1) }' |
    added | rank "$work/first"
  if [[ $merges == true && $brings == false ]]; then
    rank "$work/then" </dev/null
  else
    rank "$work/then" <"$work/sequence"
  fi
} >"$work/order"

if [[ $stamp == true ]]; then
  printf 'v1:%s\n' "$(paste -sd, "$work/order")"
else
  cat "$work/order"
fi
