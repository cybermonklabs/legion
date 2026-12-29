#!/usr/bin/env bash
# measure.sh PART: one part of the checks' measurements, on the build machine, over the head at RT_SECOND_ROOT.
#   vet          every measurement file of the harness, and each control patch it runs with, builds against the head
#   traces       cb-degraded's request lines, with control (m)
#   s2           cb-degraded's S2, with control (l), at INFRA7302_S2_SCALE (1x, or smoke)
#   two-build    cb-index-swap (2) with controls (b) and (c), then cb-hidden-rows' release before with control (k) and
#                cb-keyword-upkeep's readings, against the build of BASE_SHA, the merge base of the head and MAIN_SHA
#   graph-build  cb-graph-build (4)
#   walk-timing  cb-keyword-upkeep's index swap under writes, then cb-create-steps' walk, stamps and picker timing
#   index-swap   cb-keyword-upkeep's index swap under writes alone
#   creates      cb-create-steps' picker timing alone, after the counts' fill with no load
#   backlog      cb-create-steps' backlog and both sides of R5's limit, with two controls
#   related-keywords  cb-hidden-rows' related items with an embedder that answers no query, with two controls
#   architecture  cb-architecture-notes' two commands and its readings of the change since BASE_SHA, with controls (a) to (f)
# Exit: 0 where every step of the part holds, else the first failing step's status.
set -uo pipefail
export LC_ALL=C
part=${1:?a part, as the head of this file lists them}
here=$(dirname "$(realpath "${BASH_SOURCE[0]}")") root=$(realpath "$(dirname "$(realpath "${BASH_SOURCE[0]}")")/..")
head=${RT_SECOND_ROOT:?the head is a second checkout (--second-ref)}
RT_ROOT=$(git -C "$here" rev-parse --show-toplevel) out=/work/out
export RT_ROOT
[[ $(git -C "$RT_ROOT" cat-file commit HEAD | sed -n 's/^parent //p') == "$(git -C "$head" rev-parse HEAD)" ]] || { echo "the measurement commit is no child of the head"; exit 2; }
mkdir -p "$out" /work/tmp

# vet_file FILE PACKAGE NAME TAGS: go vet of PACKAGE with FILE in it as NAME.
vet_file() {
	local at=$head/packages/envoy/$2/$3 rc
	cp "$root/$1" "$at" || return 2
	(cd "$head/packages/envoy" && go vet -tags "$4" "./$2"); rc=$?
	rm -f -- "$at"; printf '%s\texit %d\n' "$1" "$rc"; return "$rc"
}

first=0
# run NAME COMMAND...: one harness's own driver over the head's tree, which is then put back as the head holds it, since each
# driver refuses a tree that holds another's files.
run() {
	local name=$1 began=$SECONDS rc
	shift
	echo "== $name: starts at $(date -u +%T)"
	"$@"; rc=$?
	git -C "$head" checkout -q -- . && git -C "$head" clean -fdq && [[ -z $(git -C "$head" status --porcelain) ]] || { echo "== $name: the head's tree could not be put back"; exit 2; }
	echo "== $name: exit $rc after $((SECONDS - began)) s" | tee -a "$out/parts.txt"
	((rc == 0 || first != 0)) || first=$rc
}
head_sha=$(git -C "$head" rev-parse HEAD)

case $part in
traces)
	run request-line bash "$root/cb-degraded/request-line/job.sh"
	;;
s2) run s2 bash "$root/cb-degraded/s2/job.sh" ;;
two-build)
	: "${BASE_SHA:?the launcher names the merge base}" "${MAIN_SHA:?the launcher names main}"
	run index-swap env GOMAXPROCS=2 bash "$root/store-checks/index-two-build.sh" "$head_sha" "$BASE_SHA" "$MAIN_SHA"
	run two-build env HEAD_SHA="$head_sha" bash "$root/two-build/measure.sh"
	;;
index-two-build)
	: "${BASE_SHA:?the launcher names the merge base}" "${MAIN_SHA:?the launcher names main}"
	run index-swap env GOMAXPROCS=2 bash "$root/store-checks/index-two-build.sh" "$head_sha" "$BASE_SHA" "$MAIN_SHA"
	;;
release-before)
	: "${BASE_SHA:?the launcher names the merge base}"
	run two-build env HEAD_SHA="$head_sha" bash "$root/two-build/measure.sh"
	;;
graph-build) run graph-build bash "$root/cb-graph-build/job.sh" ;;
related-keywords) run related-keywords bash "$root/cb-hidden-rows/related-keywords/job.sh" ;;
architecture) run architecture python3 -B "$root/cb-architecture-notes/commands.py" "${BASE_SHA:?the launcher names the merge base}" ;;
index-swap | walk-timing | backlog | creates | pick-trial) run "$part" bash "$root/cb-create-steps/job.sh" "$part" ;;
vet)
	bash "$root/compile/vet.sh"; rc=$?
	vet_file cb-create/near_copy_replay_measure_test.go.txt internal/dispatch/api near_copy_replay_measure_test.go measure || rc=1
	vet_file cb-related-recall/api__related_recall_measure_test.go internal/dispatch/api related_recall_measure_test.go measure || rc=1
	cp "$root/two-build/infra7302_twobuild_measure_test.go" "$head/packages/envoy/cmd/dispatch/" &&
		vet_file store-checks/index_measure_test.go.txt cmd/dispatch infra7302_store_checks_index_measure_test.go twobuild || rc=1
	rm -f "$head/packages/envoy/cmd/dispatch/infra7302_twobuild_measure_test.go"
	exit "$rc"
	;;
*) echo "no part $part"; exit 64 ;;
esac
echo "the part $part at $head_sha: exit $first"
exit "$first"
