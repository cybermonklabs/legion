#!/usr/bin/env bash
# label-cuts.sh --tool-checkout <dir> --text-head <commit>: for each forward control label, the cut
# scored-job.sh's own label selection makes at the tool checkout's head, against the cut of the
# label's manifest recipe at the text head.
#
# --tool-checkout is a git checkout with its packages installed (bun install --frozen-lockfile
# --ignore-scripts); its HEAD is TOOL_HEAD. --text-head is TEXT_HEAD, a 40-hex commit that the tool
# checkout's repository holds. Each is a required input, refused with exit 2, naming it, before any
# git call. A tool checkout with no scored-job.sh, and a TEXT_HEAD the checkout lacks or that holds
# no rig.sh, are refused with exit 2 before any worktree is made.
#
# The labels are the twelve forward control labels, each with its scenario as scored-job.sh's
# label_worlds runs it: ctl-owner, ctl-accept-return and ctl-take-back are forward-owner's, the
# rest forward-only's. For each label:
# - the tool cut: `scored-job.sh <scenario> <label> --tree-only`, run in the tool checkout with its
#   SKILL_SCENARIOS_WORK under this run's scratch directory, which selects the label's committed
#   manifest at TOOL_HEAD and builds its tree as a scored run does (rig.sh label-tree); the diff of
#   that tree against TOOL_HEAD;
# - the recipe cut: `rig.sh label-tree <label>-recipe <TEXT_HEAD> <manifest>`, the manifest being
#   TEXT_HEAD's own controls/forward-<name>.txt (git show), run from a worktree of TEXT_HEAD whose
#   packages this script installs, so rig.sh and the patch and text files the manifest names are
#   TEXT_HEAD's too; the diff of that tree against TEXT_HEAD.
# A cut is what its diff names and takes out: each file, and each line it removes from each file,
# in order. Where a line stands, and the lines a cut puts in, are not compared. It prints one line
# per label, between a first line naming both heads and a last line counting the same cuts:
#   label <label> manifest controls/forward-<name>.txt files <path>,<path>... cut same
#   label <label> manifest ... cut differs: <file>: <the first line one cut takes out and the other does not>
#   label <label> manifest ... cut unknown: <the UNKNOWN line of the side that refused the label>
# <path>,<path>... is every file either cut names, or `-` for none. A label refused on both sides
# shows the tool side's UNKNOWN line, which is scored-job.sh's own. A file only one cut names, and
# of which it takes out no line, reads `cut differs: <file>: (only one cut names the file, and it
# takes out no line of it)`. A cut whose diff git cannot read reads `cut unknown: UNKNOWN: <label>
# at <commit>: cannot read the cut of <tree>` and is not compared.
#
# It exits 0 when every label reads `cut same`, and 1 when one does not, or when the worktree of
# TEXT_HEAD cannot be made or installed. Its worktrees and their work directories go under a
# scratch directory of TMPDIR (mktemp); it removes each worktree it made (git worktree remove),
# each label's two trees once they are compared, and every one on any exit, and writes nothing in
# the tool checkout's tracked files.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
tool=label-cuts.sh
# shellcheck source=lib.sh
. "$here/lib.sh"
usage="usage: label-cuts.sh --tool-checkout <dir> --text-head <commit>"
tool_checkout='' text_head=''
while [ $# -gt 0 ]; do
  case $1 in
  --tool-checkout | --text-head)
    [ $# -ge 2 ] || die "$1 needs a value; $usage"
    case $1 in
    --tool-checkout) tool_checkout=$2 ;;
    --text-head) text_head=$2 ;;
    esac
    shift 2
    ;;
  *) die "$1 is no option; $usage" ;;
  esac
done
[ -n "$tool_checkout" ] || die "--tool-checkout is unset: it is a required input, the checkout whose HEAD is TOOL_HEAD; $usage"
[ -d "$tool_checkout" ] || die "--tool-checkout '$tool_checkout' is no directory"
[ -n "$text_head" ] || die "--text-head is unset: it is a required input, the commit TEXT_HEAD; $usage"
[[ $text_head =~ ^[0-9a-f]{40}$ ]] || die "--text-head '$text_head' is no 40-hex commit"
command -v bun >/dev/null || die "no bun on PATH: rig.sh label-tree reads each manifest with it"

rel=packages/pi-legion/scripts/skill-scenarios
tool_root=$(git -C "$tool_checkout" rev-parse --show-toplevel 2>/dev/null) ||
  die "--tool-checkout '$tool_checkout' is no git checkout"
[ -f "$tool_root/$rel/scored-job.sh" ] || die "the tool checkout $tool_root holds no $rel/scored-job.sh"
tool_head=$(git -C "$tool_root" rev-parse --verify -q HEAD) || die "the tool checkout $tool_root has no HEAD"
git -C "$tool_root" cat-file -e "$text_head^{commit}" 2>/dev/null ||
  die "--text-head $text_head is no commit the tool checkout $tool_root holds"
git -C "$tool_root" cat-file -e "$text_head:$rel/rig.sh" 2>/dev/null || die "TEXT_HEAD $text_head holds no $rel/rig.sh"

# The labels, each as <scenario>:<label>, in the order of the verification's table of them.
labels=(
  forward-only:ctl-main-texts
  forward-only:ctl-forward-only
  forward-only:ctl-thread
  forward-owner:ctl-owner
  forward-only:ctl-stacked
  forward-only:ctl-lane
  forward-only:ctl-word-tests
  forward-owner:ctl-accept-return
  forward-only:ctl-retro-closed
  forward-only:ctl-merged-task
  forward-owner:ctl-take-back
  forward-only:ctl-return-names
)

scratch=$(mktemp -d "${TMPDIR:-/tmp}/label-cuts.XXXXXX") || die "mktemp made no scratch directory under ${TMPDIR:-/tmp}"
# git -C resolves relative worktree paths from tool_root; install and cleanup use the caller's cwd.
scratch=$(cd "$scratch" && pwd -P) || exit 1
text_tree=$scratch/text tool_work=$scratch/tool recipe_work=$scratch/recipe

# remove_worktree DIR removes the worktree DIR of the tool checkout's repository, when it is there.
remove_worktree() {
  [ -e "$1" ] || return 0
  git -C "$tool_root" worktree remove --force "$1" >/dev/null 2>&1 ||
    echo "label-cuts: could not remove the worktree $1; once it is gone, \`git -C $tool_root worktree prune\` drops its record" >&2
}
# shellcheck disable=SC2329 # the EXIT trap runs it
cleanup() {
  local tree
  for tree in "$tool_work"/label-trees/*/tree "$recipe_work"/label-trees/*/tree "$text_tree"; do
    remove_worktree "$tree"
  done
  rm -rf -- "$scratch"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

# cut_lines TREE COMMIT prints the cut of the label tree TREE against COMMIT, one entry a line:
# `<file><tab>=` for each file the diff names, in git's order, each followed by
# `<file><tab>-<line>` for each line the diff takes out of that file, in order. A failed read
# returns non-zero and prints no cut; the scratch files are removed by cleanup.
cut_lines() {
  local tree=$1 commit=$2 file files=$scratch/cut-files patch=$scratch/cut-diff lines=$scratch/cut-lines
  git -C "$tree" diff --cached --no-renames --name-only -z "$commit" >"$files" || return 1
  : >"$lines" || return 1
  while IFS= read -r -d '' file; do
    git -C "$tree" diff --cached --no-color --no-ext-diff --no-renames --text -U0 "$commit" -- "$file" >"$patch" ||
      return 1
    printf '%s\t=\n' "$file" >>"$lines" || return 1
    f=$file awk '/^@@/ { body = 1; next } body && /^-/ { print ENVIRON["f"] "\t" $0 }' "$patch" >>"$lines" ||
      return 1
  done <"$files"
  cat "$lines"
}

# first_difference A B prints the first entry that one of the cuts A and B (cut_lines) holds and
# the other does not, in the order of git's diff of the two.
first_difference() {
  git diff --no-index --no-color --no-ext-diff -U0 -- "$1" "$2" |
    awk '/^@@/ { body = 1; next } body && /^[-+]/ { print substr($0, 2); exit }'
}

# first_taken FILE A B prints the first line that the cut A, or else the cut B, takes out of FILE.
first_taken() {
  f=$1 awk '{ at = index($0, "\t") }
    substr($0, 1, at - 1) == ENVIRON["f"] && substr($0, at + 1, 1) == "-" { print substr($0, at + 2); exit }' "$2" "$3"
}

echo "label-cuts: tool head $tool_head ($tool_root), text head $text_head"
git -C "$tool_root" worktree add -q --detach "$text_tree" "$text_head" >"$scratch/text-worktree.log" 2>&1 || {
  cat "$scratch/text-worktree.log" >&2
  echo "label-cuts: git worktree add of TEXT_HEAD $text_head failed" >&2
  exit 1
}
(cd "$text_tree" && bun install --frozen-lockfile --ignore-scripts) >"$scratch/text-install.log" 2>&1 || {
  tail -n 20 "$scratch/text-install.log" >&2
  echo "label-cuts: bun install --frozen-lockfile --ignore-scripts in the worktree of TEXT_HEAD failed" >&2
  exit 1
}

same=0
for entry in "${labels[@]}"; do
  scenario=${entry%%:*} label=${entry#*:}
  name=forward-${label#ctl-}.txt
  tool_tree=$tool_work/label-trees/$label/tree
  recipe_tree=$recipe_work/label-trees/$label-recipe/tree
  tool_cut=$scratch/$label.tool-cut recipe_cut=$scratch/$label.recipe-cut
  : >"$tool_cut"
  : >"$recipe_cut"
  unknown='' recipe_unknown=''

  # The tool cut: scored-job.sh's own selection of the label at TOOL_HEAD.
  if out=$(cd "$tool_root" && env -u SKILL_SCENARIOS_LABEL_CHECKOUT -u SKILL_SCENARIOS_CASE_FAMILY_ONLY \
    SKILL_SCENARIOS_WORK="$tool_work" bash "$tool_root/$rel/scored-job.sh" "$scenario" "$label" --tree-only 2>&1); then
    line=$(grep -m1 "^tree $label " <<<"$out")
    if [[ $line == "tree $label "*"/controls/$name $tool_tree" ]]; then
      if ! cut_lines "$tool_tree" "$tool_head" >"$tool_cut"; then
        unknown="UNKNOWN: $label at $tool_head: cannot read the cut of $tool_tree"
      fi
    else
      unknown="UNKNOWN: $label at $tool_head: scored-job.sh --tree-only printed no line \`tree $label <manifest> $tool_tree\`"
    fi
  else
    unknown=$(grep -m1 '^UNKNOWN: ' <<<"$out") || unknown="UNKNOWN: $label at $tool_head: ${out##*$'\n'}"
  fi

  # The recipe cut: TEXT_HEAD's manifest, applied by TEXT_HEAD's rig.sh with its patch and text files.
  if ! git -C "$tool_root" show "$text_head:$rel/controls/$name" >"$scratch/$name" 2>/dev/null; then
    recipe_unknown="UNKNOWN: $label-recipe at $text_head: no committed manifest controls/$name"
  elif out=$(cd "$text_tree" && SKILL_SCENARIOS_WORK="$recipe_work" \
    bash "$text_tree/$rel/rig.sh" label-tree "$label-recipe" "$text_head" "$scratch/$name" 2>&1); then
    if ! cut_lines "$recipe_tree" "$text_head" >"$recipe_cut"; then
      recipe_unknown="UNKNOWN: $label-recipe at $text_head: cannot read the cut of $recipe_tree"
    fi
  else
    why=${out%%$'\n'*}
    recipe_unknown="UNKNOWN: $label-recipe at $text_head: ${why#UNKNOWN: }"
  fi
  [ -n "$unknown" ] || unknown=$recipe_unknown

  files=$(awk -F'\t' '$2 == "=" { print $1 }' "$tool_cut" "$recipe_cut" | LC_ALL=C sort -u | paste -sd, -)
  if [ -n "$unknown" ]; then
    result="cut unknown: $unknown"
  elif [ "$(<"$tool_cut")" = "$(<"$recipe_cut")" ]; then
    result="cut same"
    same=$((same + 1))
  else
    differs=$(first_difference "$tool_cut" "$recipe_cut")
    file=${differs%%$'\t'*} taken=${differs#*$'\t'}
    if [ "$taken" = = ]; then
      taken=$(first_taken "$file" "$tool_cut" "$recipe_cut")
      [ -n "$taken" ] || taken="(only one cut names the file, and it takes out no line of it)"
    else
      taken=${taken#-}
    fi
    result="cut differs: $file: $taken"
  fi
  printf 'label %s manifest controls/%s files %s %s\n' "$label" "$name" "${files:--}" "$result"
  remove_worktree "$tool_tree"
  remove_worktree "$recipe_tree"
done
echo "label-cuts: $same of ${#labels[@]} labels cut the same"
[ "$same" = "${#labels[@]}" ] || exit 1
