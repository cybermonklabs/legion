#!/usr/bin/env bash
# Start the Jobs of c-stored-equals-fresh on the build service.
#
#   launch.sh controls <run ref> <older> <newer> <program> [variant]
#   launch.sh arms <run ref> <shards> [first] [last]
#   launch.sh reference <labels dir> <workdir> <commit>...
#
# The run ref is the head of the tool with this harness on it. `controls` runs first. `arms` makes
# one Job per shard; started again with the same ref and shards, it takes back each program that an
# earlier Job stored and runs the rest. `reference` runs each commit's own test targets at that
# commit (bazelref.sh), from <labels dir>/<commit>.tsv, the targets that exist there.
#
# This runs on the box that reaches the build service, not inside a Job.
set -uo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
runner=${SF_RUNNER:-/opt/legion-remote-test/legion-remote-test.sh}
common=(--owner "${SF_OWNER:-sami}" --project "${SF_PROJECT:-infra}")
logs=${SF_LOGS:-/work/tmp/storedfresh-jobs}
mkdir -p "$logs" || exit 70
usage='usage: launch.sh controls|arms|reference ...'
mode=${1:?$usage}
shift

failed=0
wait_all() { # PID...
	local pid
	for pid in "$@"; do wait "$pid" || failed=$((failed + 1)); done
}

pids=()
case $mode in
controls)
	ref=${1:?$usage}
	"$runner" "${common[@]}" --ref "$ref" --cpus 8 --mem 16Gi --work-disk 64Gi \
		--deadline 10800 --expect-secs 5400 --out "$logs/controls-${ref:0:12}.log" --tail 250 \
		--script tools/testkeys/check/storedfresh/controls.sh "${@:2}" || failed=1
	;;
arms)
	ref=${1:?$usage}
	shards=${2:?$usage}
	for shard in $(seq "${3:-0}" "${4:-$((shards - 1))}"); do
		"$runner" "${common[@]}" --ref "$ref" --cpus 8 --mem 24Gi --work-disk 64Gi \
			--deadline 43200 --expect-secs 28800 --store-key "storedfresh-${ref:0:12}-$shard-of-$shards" \
			--out "$logs/arms-${ref:0:12}-$shard.log" --tail 60 \
			--script tools/testkeys/check/storedfresh/run.sh "$shard" "$shards" bazel &
		pids+=($!)
	done
	wait_all "${pids[@]}"
	;;
reference)
	labels=${1:?$usage}
	work=${2:?$usage}
	shift 2
	(($#)) || { echo "FATAL: no commit given" >&2; exit 64; }
	# gen-lists.sh writes one file per commit, named <commit>.labels.tsv, holding the targets that
	# exist AT that commit. Every one is checked before any Job starts, so a missing list stops the
	# call rather than leaving one commit's reference silently unmade.
	for commit in "$@"; do
		[ -s "$labels/$commit.labels.tsv" ] ||
			{ echo "FATAL: no $labels/$commit.labels.tsv" >&2; exit 70; }
	done
	for commit in "$@"; do
		"$here/bazelref.sh" "$commit" "$labels/$commit.labels.tsv" "$work" &
		pids+=($!)
	done
	wait_all "${pids[@]}"
	;;
*)
	echo "$usage" >&2
	exit 64
	;;
esac
echo "$mode: $failed Job(s) of this call did not end well; logs under $logs"
exit $((failed > 0))
