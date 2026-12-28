#!/usr/bin/env bash
# measure.sh PART: one part of the checks' measurements, on the build machine, over the head at RT_SECOND_ROOT.
#   vet        every measurement file of the harness, and each control patch it runs with, builds against the head
set -uo pipefail
export LC_ALL=C
part=${1:?vet}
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

case $part in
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
