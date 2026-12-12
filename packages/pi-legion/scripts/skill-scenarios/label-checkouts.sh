#!/usr/bin/env bash
# label-checkouts.sh: a fresh set of the ablate labels' checkouts, each a clone of its own at one
# commit with its label's patch applied.
#
#   label-checkouts.sh <repository> <commit> <patch>...
#
# <repository> is a clone or a worktree of cybermonklabs/legion that holds <commit>. Each <patch> is
# a file named <label>.patch, one for each label, and each a diff that `git apply` applies to
# <commit>: the labels are the patches' names. A label's name is lower-case letters, digits and
# hyphens (`^[a-z0-9][a-z0-9-]*$`, rig.sh's label_dir grammar, which refuses every other name), and
# every label is held to it before the first clone, so a name rig.sh cannot hold a profile for costs
# no clone. That a label's patch cuts the rule it names is shown by its runs (the ablation scores
# below the head's), not by a search of the patched texts here. In order:
#   1. it clones <commit> once, with no patch, into a new directory (mktemp -d): the head that the
#      labels are cut from. That directory also gets labels.tsv, a line `<label>\t<checkout>` for
#      each label, so that no file under the labels' own directory names a label;
#   2. it clones <commit> once for each label into a second new directory, under a name of 16
#      random hexadecimal digits that names no label, checks that the label's patch applies there
#      (`git apply --check`) and changes something, and applies it;
#   3. it runs `bun install --force --ignore-scripts` in the head's checkout and in each of those
#      checkouts, since the rig's profile build of each, the label `head` included, needs it (a
#      frozen install of a fresh clone left the workspace packages' links unresolved), and prints
#      its output only when it fails.
# It prints the two directories and labels.tsv, and exits 0 only when every step held for every
# label. On exit 0 it removes nothing: the caller deletes the two directories when the runs are
# done. On every other exit, a refusal or a step that failed, it removes both directories itself, so
# a run that stopped leaves no clone and no node_modules behind under TMPDIR, which nothing names.
set -euo pipefail

me="label-checkouts"
refuse() {
  echo "$me: $*" >&2
  exit 2
}

usage="usage: $me <repository> <commit> <label>.patch..."
[ $# -ge 3 ] || refuse "$usage"
repository=$1 commit=$2
shift 2
git -C "$repository" rev-parse --verify --quiet "$commit^{commit}" >/dev/null ||
  refuse "$repository holds no commit $commit"

# The labels are the patches' names, each with exactly one patch.
declare -A patch_of=()
known=()
for patch in "$@"; do
  label=$(basename -- "$patch" .patch)
  [ -f "$patch" ] || refuse "no file $patch"
  [[ $label =~ ^[a-z0-9][a-z0-9-]*$ ]] ||
    refuse "the label of $patch is not lower-case letters, digits and hyphens: $label"
  [ "$label" != head ] || refuse "a patch may not be named head.patch"
  [ -z "${patch_of[$label]:-}" ] || refuse "two patches for $label"
  patch_of[$label]=$(cd "$(dirname -- "$patch")" && pwd -P)/$(basename -- "$patch")
  known+=("$label")
done

# Both directories are the caller's only when this script succeeds, so every other exit removes
# them: a refusal, or a step that failed under `set -e`, leaves no clone and no node_modules under
# TMPDIR.
head=$(mktemp -d)
labels=$(mktemp -d)
kept=''
trap '[ -n "$kept" ] || rm -rf -- "$head" "$labels"' EXIT
git clone --quiet --no-checkout "$repository" "$head/head"
git -C "$head/head" checkout --quiet --detach "$commit"
head_install=$(cd "$head/head" && bun install --force --ignore-scripts 2>&1) ||
  refuse "bun install --force --ignore-scripts failed in the head's checkout: $head_install"

# new_checkout LABEL: a clone of <commit> under a random name, with LABEL's patch applied,
# installed, and its line in labels.tsv.
tsv=$head/labels.tsv
: >"$tsv"
new_checkout() {
  local label=$1 name checkout log
  name=$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')
  checkout=$labels/$name
  git clone --quiet --no-checkout "$repository" "$checkout"
  git -C "$checkout" checkout --quiet --detach "$commit"
  log=$(git -C "$checkout" apply --check "${patch_of[$label]}" 2>&1) ||
    refuse "the patch of $label does not apply at $commit: $log"
  git -C "$checkout" apply "${patch_of[$label]}"
  [ -n "$(git -C "$checkout" status --porcelain)" ] || refuse "the patch of $label changes nothing at $commit"
  log=$(cd "$checkout" && bun install --force --ignore-scripts 2>&1) || refuse "bun install --force --ignore-scripts failed in $label's checkout: $log"
  printf '%s\t%s\n' "$label" "$checkout" >>"$tsv"
}
for label in "${known[@]}"; do new_checkout "$label"; done

kept=yes
echo "$me: head $head/head, labels $labels, list $tsv"
