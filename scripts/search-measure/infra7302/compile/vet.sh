#!/usr/bin/env bash
# Compiles INFRA-7302's measurement harnesses against the search head, in a Job, before any of them
# launches. One set at a time, it copies a set's files into the head's tree (RT_SECOND_ROOT), runs
# go vet under the set's build tag on the package they join, and removes them. Then for each
# control patch it checks that the patch applies to the head, applies it, vets the set its control
# runs with and each package the patch changes, and takes it back. It vets every set, so one run
# names every set that fails; a set it cannot set up (a missing file, a patch that does not apply)
# stops it.
# The Job's --ref is a commit of legion/INFRA-7302-measure whose tree is eb7fdeac's plus
# scripts/search-measure/infra7302/, so the files are read from there. VET_SETS names the sets to
# vet, space separated (default: every set, in order). Exit: 0, or the first failing set's status.
set -uo pipefail
export LC_ALL=C
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/.." && pwd)
head=${RT_SECOND_ROOT:?the runner names the head checkout (--second-ref)}
measure=${RT_ROOT:-$(git -C "$here" rev-parse --show-toplevel)}
envoy=$head/packages/envoy
out=${INFRA7302_OUT:-/work/out}/compile
mkdir -p "$out" || exit 2

declare -A package tags files patch runs
order=()
# define NAME PACKAGE TAGS FILE...: a set, its package under packages/envoy, its build tags ("" for
# none) and its files under scripts/search-measure/infra7302. A file named <package>__<name> joins
# its package as <name>, as HarnessSeed's place_measurement places it.
define() {
	local name=$1
	package[$name]=$2 tags[$name]=$3
	shift 3
	files[$name]="$*"
	order+=("$name")
}
define cb-degraded/request-line internal/dispatch/api "" \
	cb-degraded/request-line/testdata/infra7302_request_line_test.go cb-degraded/s2/testdata/infra7302_trace_test.go
define cb-degraded/s2 internal/dispatch/api "" \
	cb-degraded/s2/testdata/infra7302_s2_test.go cb-degraded/s2/testdata/infra7302_trace_test.go
define cb-hidden-rows/plans internal/dispatch/api "" \
	cb-hidden-rows/plans/testdata/infra7302_hidden_rows_plans_test.go cb-degraded/s2/testdata/infra7302_trace_test.go
define cb-word-index internal/dispatch/api measure \
	cb-word-index/testdata/api__search_present_index_measure_test.go
define cb-create-steps internal/dispatch/api measure \
	cb-create-steps/testdata/api__related_terms_timing_test.go cb-create-steps/testdata/api__search_word_counts_measure_test.go \
	cb-create-steps/testdata/api__search_write_stamps_measure_test.go
define cb-graph-build internal/dispatch/store measure \
	cb-graph-build/testdata/store__graph_build_measure_test.go
define two-build cmd/dispatch twobuild \
	two-build/testdata/infra7302_twobuild_measure_test.go cb-index-swap/testdata/infra7302_index_swap_measure_test.go \
	cb-hidden-rows/testdata/infra7302_release_before_measure_test.go cb-keyword-upkeep/testdata/infra7302_keyword_triggers_measure_test.go
define cb-keyword-upkeep/readers internal/dispatch/api "" \
	cb-keyword-upkeep/testdata/infra7302_keyword_readers_measure_test.go
# The controls: each patch and the set its control runs with.
for control in control-l:cb-degraded/s2/controls/pass-drops-project.patch:cb-degraded/s2 \
	control-m:cb-degraded/request-line/controls/m-line-drops-cause.patch:cb-degraded/request-line \
	control-e:cb-hidden-rows/plans/controls/e-walk-reads-every-project.patch:cb-hidden-rows/plans \
	control-w:cb-degraded/s2/controls/pass-drops-project.patch:cb-hidden-rows/plans; do
	IFS=: read -r name file with <<<"$control"
	patch[$name]=$file runs[$name]=$with
	order+=("$name")
done
order+=(code-facts)

placed=()
place() {
	local file base dest
	for file in ${files[$1]}; do
		[[ -f $root/$file ]] || { echo "$1: the measure commit holds no scripts/search-measure/infra7302/$file"; return 2; }
		base=$(basename "$file")
		[[ $base != *__* ]] || base=${base#*__}
		dest=$envoy/${package[$1]}/$base
		[[ ! -e $dest ]] || { echo "$1: the head already holds $dest"; return 2; }
		cp "$root/$file" "$dest" || return 2
		placed+=("$dest")
	done
}
unplace() {
	rm -f -- "${placed[@]}"
	placed=()
}
vet() {
	local tagged=()
	[[ -z $2 ]] || tagged=(-tags "$2")
	echo "go vet ${tagged[*]} ./$1"
	(cd "$envoy" && go vet "${tagged[@]}" "./$1")
}

{
	echo "measure commit $(git -C "$measure" rev-parse HEAD)"
	echo "head $(git -C "$head" rev-parse HEAD)"
	go version
} | tee "$out/identity.txt"
before=$(git -C "$head" status --porcelain)
failed=() first=0
for name in ${VET_SETS:-${order[*]}}; do
	echo "== $name"
	started=$SECONDS
	case $name in
	code-facts)
		dir=$root/cb-keyword-upkeep/code-facts
		[[ -f $dir/main.go ]] || { echo "code-facts: the measure commit holds no $dir/main.go"; exit 2; }
		(cd "$dir" && GOWORK=off GOFLAGS= go vet ./main.go)
		rc=$?
		;;
	control-*)
		with=${runs[$name]} file=$root/${patch[$name]}
		[[ -f $file ]] || { echo "$name: the measure commit holds no ${patch[$name]}"; exit 2; }
		git -C "$head" apply --check "$file" || { echo "$name: ${patch[$name]} does not apply to the head"; exit 2; }
		git -C "$head" apply "$file" || exit 2
		place "$with" || { unplace; git -C "$head" apply -R "$file"; exit 2; }
		vet "${package[$with]}" "${tags[$with]}"
		rc=$?
		unplace
		while ((rc == 0)) && read -r changed; do
			vet "$changed" ""
			rc=$?
		done < <(sed -n 's#^+++ b/packages/envoy/\(.*\)/[^/]*$#\1#p' "$file" | sort -u | grep -vx "${package[$with]}")
		git -C "$head" apply -R "$file" || exit 2
		;;
	*)
		[[ -n ${package[$name]:-} ]] || { echo "VET_SETS names no set $name"; exit 64; }
		place "$name" || { unplace; exit 2; }
		vet "${package[$name]}" "${tags[$name]}"
		rc=$?
		unplace
		;;
	esac
	printf '%s\texit %d\t%d s\n' "$name" "$rc" $((SECONDS - started)) | tee -a "$out/sets.tsv"
	((rc == 0)) || { failed+=("$name"); ((first != 0)) || first=$rc; }
done
[[ $(git -C "$head" status --porcelain) == "$before" ]] || { echo "the head's tree changed under the sets:"; git -C "$head" status --porcelain; exit 2; }
((${#failed[@]} == 0)) || { echo "sets that do not vet: ${failed[*]}"; exit "$first"; }
echo "every set vets"
