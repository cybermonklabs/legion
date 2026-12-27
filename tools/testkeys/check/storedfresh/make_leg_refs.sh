#!/usr/bin/env bash
# One ref a window commit, holding that commit's tree with this harness on it.
#
# The leg that stages the change-base snapshots runs as `--script`, and the runner takes a script
# that is a tracked file at the Job's own --ref. The window commits hold no harness, so each gets a
# commit of its own: the window commit's tree, the harness directory laid over it, and the window
# commit as its parent, so the pod's checkout holds the window commit's whole history and the base
# commit's blobs that bazel/stage-change-base.py reads.
#
# Nothing of packages/envoy changes: the overlay is tools/testkeys/check/storedfresh alone, and the
# leg builds the labels of packages/envoy. The verdict names these refs.
#
#   make_leg_refs.sh <workdir> [<commits.txt>]
#
# It pushes each to infra-9656-sef-leg-<short commit> and writes its hash to
# <workdir>/bazel/<commit>/legref, where `SF_LEG=script reference.sh` reads it.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
W=$(realpath -m "${1:?usage: make_leg_refs.sh <workdir> [<commits.txt>]}")
commits=$(realpath "${2:-$here/commits.txt}")
clone=${SF_CLONE:-/work/legion}
H=tools/testkeys/check/storedfresh
harness=${SF_HARNESS_REF:-origin/infra-9656-stored-fresh}
say() { printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*"; }

cd "$clone" || exit 70
unset GIT_INDEX_FILE
git fetch -q origin "${harness#origin/}" || say "WARNING: the fetch of $harness failed; using what is here"
tree_of_harness=$(git rev-parse "$harness:$H") || exit 70
say "the harness tree is $tree_of_harness ($harness)"

failed=0
while read -r commit; do
	[ -n "$commit" ] && [[ $commit != \#* ]] || continue
	index=$(mktemp -u)
	if ! GIT_INDEX_FILE=$index git read-tree "$commit"; then
		say "$commit: cannot read its tree"; failed=$((failed + 1)); rm -f "$index"; continue
	fi
	# The overlay replaces the directory, so a file of the commit's own harness copy cannot stay.
	GIT_INDEX_FILE=$index git ls-files -z -- "$H" |
		xargs -0r env GIT_INDEX_FILE="$index" git update-index --force-remove --
	if ! GIT_INDEX_FILE=$index git read-tree --prefix="$H" "$tree_of_harness"; then
		say "$commit: cannot lay the harness over it"; failed=$((failed + 1)); rm -f "$index"; continue
	fi
	tree=$(GIT_INDEX_FILE=$index git write-tree) || { failed=$((failed + 1)); rm -f "$index"; continue; }
	rm -f "$index"
	leg=$(git commit-tree "$tree" -p "$commit" \
		-m "test(testkeys): the leg ref of c-stored-equals-fresh at ${commit:0:12} (INFRA-9656)") || {
		say "$commit: cannot make its leg commit"; failed=$((failed + 1)); continue; }
	if ! git push -f -q origin "$leg:refs/heads/infra-9656-sef-leg-${commit:0:12}"; then
		say "$commit: cannot push its leg ref"; failed=$((failed + 1)); continue
	fi
	# Both halves, by diff: the window commit's tree outside the harness, and the harness itself.
	outside=$(git diff-tree -r --name-only "$leg" "$commit" -- ":!$H" | wc -l)
	same=$(git rev-parse "$leg:$H")
	mkdir -p "$W/bazel/$commit"
	printf '%s\n' "$leg" >"$W/bazel/$commit/legref"
	say "${commit:0:12}: leg ref ${leg:0:12}, $outside path(s) differ outside the harness, harness tree ${same:0:12}"
	[ "$outside" = 0 ] && [ "$same" = "$tree_of_harness" ] || { say "${commit:0:12}: that is not a clean overlay"; failed=$((failed + 1)); }
done < <(grep -v '^#' "$commits")

say "leg refs: $failed commit(s) without a sound one"
exit $((failed > 0))
