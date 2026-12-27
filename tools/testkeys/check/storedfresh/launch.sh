#!/usr/bin/env bash
# Start the Jobs of c-stored-equals-fresh on the build service.
#
#   launch.sh controls <run ref> <older> <newer> <program> [variant]
#   launch.sh rules <run ref> <commit>...
#   launch.sh arms <run ref> <shards> [first] [last]
#   launch.sh collect <run ref> <shards> <workdir>
#   launch.sh reference <run ref> <labels dir> <workdir> <commit>...
#   launch.sh gotest <run ref> <workdir> <commit>...
#
# The run ref is the head of the tool with this harness on it. `controls` runs first. `rules` takes
# the rule graph of each commit (rulegraph.sh), which lists.py reads for the label and filter
# lists; it makes no result the controls guard, so it may run beside them. `arms` makes one Job per
# shard; started again with the same ref and shards, it takes back each program that an earlier Job
# stored and runs the rest. `reference` runs each commit's own test targets at that commit
# (reference.sh), from <labels dir>/<commit>.labels.tsv, the targets that exist there, and reads
# what they reported through tools/inventory; it needs SF_INVENTORY and SF_RULES. `arms`,
# `reference` and `gotest` start no Job unless the five negative controls have fired on that exact
# run ref, which `gated` reads from the result controls.sh stored.
#
# This runs on the box that reaches the build service, not inside a Job.
set -uo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
runner=${SF_RUNNER:-/opt/legion-remote-test/legion-remote-test.sh}
common=(--owner "${SF_OWNER:-sami}" --project "${SF_PROJECT:-infra}")
logs=${SF_LOGS:-/work/tmp/storedfresh-jobs}
mkdir -p "$logs" || exit 70
usage='usage: launch.sh controls|rules|arms|collect|reference|gotest ...'
mode=${1:?$usage}
shift

failed=0
wait_all() { # PID...
	local pid
	for pid in "$@"; do wait "$pid" || failed=$((failed + 1)); done
}

# gated REF: true where the five negative controls have fired on this exact run ref, from the
# result controls.sh stored (`--store-key storedfresh-controls-<ref>`), which names the commit the
# pod ran. The arms, the reference and gotest all pass through here: three times now a lead has
# started the arms before the controls of the harness they ran, and a Job that cannot be started
# is the only form of that rule the next lead cannot read past.
gated() { # RUN-REF
	local ref=$1 key line
	[[ $ref =~ ^[0-9a-f]{40}$ ]] || { echo "FATAL: '$ref' is no full commit hash" >&2; return 1; }
	key=gs://theorem-build-io/out/legion/scored/storedfresh-controls-${ref:0:12}/controls-result.txt
	line=$(gcloud storage cat "$key" 2>/dev/null)
	if [ "$line" = "ref $ref: fired 5, missed 0" ]; then
		echo "the five controls of $ref fired: $key says \"$line\""
		return 0
	fi
	echo "REFUSED: the five negative controls have not fired on $ref, so no Job of this call starts." >&2
	echo "  $key says: ${line:-nothing is stored there}" >&2
	echo "  run them first: launch.sh controls $ref <older> <newer> <program> [variant]" >&2
	return 1
}

pids=()
case $mode in
controls)
	ref=${1:?$usage}
	# --store-key: controls.sh puts each stage and each control's verdict there as it finishes
	# (RT_STORE), so a reader sees how far a Job that holds its output has come:
	# gcloud storage ls gs://theorem-build-io/out/legion/scored/storedfresh-controls-<ref>/
	"$runner" "${common[@]}" --ref "$ref" --cpus 8 --mem 16Gi --work-disk 64Gi \
		--deadline 10800 --expect-secs 5400 --out "$logs/controls-${ref:0:12}.log" --tail 250 \
		--store-key "storedfresh-controls-${ref:0:12}" \
		--script tools/testkeys/check/storedfresh/controls.sh "${@:2}" || failed=1
	;;
rules)
	# The rule graph of each commit, in one Job: one checkout, one Bazel output base, one query a
	# commit. Each answer reaches the run's store as it is made:
	# gcloud storage ls gs://theorem-build-io/out/legion/scored/storedfresh-rules-<ref>/
	ref=${1:?$usage}
	shift
	(($#)) || { echo "FATAL: no commit given" >&2; exit 64; }
	"$runner" "${common[@]}" --ref "$ref" --cpus 8 --mem 24Gi --work-disk 64Gi \
		--deadline 21600 --expect-secs 3600 --out "$logs/rules-${ref:0:12}.log" --tail 80 \
		--store-key "storedfresh-rules-${ref:0:12}" \
		--script tools/testkeys/check/storedfresh/rulegraph.sh "$@" || failed=1
	;;
arms)
	ref=${1:?$usage}
	shards=${2:?$usage}
	gated "$ref" || exit 75
	for shard in $(seq "${3:-0}" "${4:-$((shards - 1))}"); do
		# Two shards of twelve were killed for memory at 24Gi and peaked at 23.57 and 22.70 GiB with 48.
		"$runner" "${common[@]}" --ref "$ref" --cpus 8 --mem 48Gi --work-disk 100Gi \
			--deadline 43200 --expect-secs 28800 --store-key "storedfresh-${ref:0:12}-$shard-of-$shards" \
			--out "$logs/arms-${ref:0:12}-$shard.log" --tail 60 \
			--script tools/testkeys/check/storedfresh/run.sh "$shard" "$shards" &
		pids+=($!)
	done
	wait_all "${pids[@]}"
	;;
collect)
	# Every program each arms Job stored, unpacked into one workdir, which is what compare.py
	# reads. The arms Jobs and the reference Jobs write into the same tree: the arms give each
	# program its keys, traces and package lists, reference.sh gives it its executed reference.
	ref=${1:?$usage}
	shards=${2:?$usage}
	work=${3:?$usage}
	mkdir -p "$work" || exit 70
	tmp=$(mktemp -d "${TMPDIR:-/tmp}/storedfresh-collect.XXXXXX") || exit 70
	trap 'rm -rf "$tmp"' EXIT
	taken=0
	for shard in $(seq 0 $((shards - 1))); do
		key=storedfresh-${ref:0:12}-$shard-of-$shards
		prefix=gs://theorem-build-io/out/legion/scored/$key
		rm -rf "$tmp/$shard"
		mkdir -p "$tmp/$shard"
		if ! gcloud storage cp --no-user-output-enabled "$prefix/*" "$tmp/$shard/" 2>"$tmp/$shard.err"; then
			echo "shard $shard: nothing under $prefix ($(tr '\n' ' ' <"$tmp/$shard.err" | cut -c1-120))" >&2
			failed=$((failed + 1))
			continue
		fi
		local_n=0
		# digests.tar.gz holds the file digests of the window's trees and no program's result, so
		# it is unpacked and not counted: a shard that stored it alone has collected nothing.
		for a in "$tmp/$shard"/*.tar.gz; do
			[ -e "$a" ] || continue
			tar --force-local -xzf "$a" -C "$work" || continue
			[ "${a##*/}" = digests.tar.gz ] || local_n=$((local_n + 1))
		done
		echo "shard $shard: $local_n program archive(s) from $prefix"
		taken=$((taken + local_n))
	done
	# An empty collection is not an empty result: it means nothing was read.
	if ((taken == 0)); then
		echo "UNKNOWN: no program archive was taken from any of the $shards shard(s); this collected nothing, so it is no result" >&2
		exit 70
	fi
	echo "collected $taken program archive(s), and $(ls "$work/done" 2>/dev/null | wc -l) carry a done mark"
	;;
reference)
	ref=${1:?$usage}
	labels=${2:?$usage}
	work=${3:?$usage}
	shift 3
	(($#)) || { echo "FATAL: no commit given" >&2; exit 64; }
	gated "$ref" || exit 75
	# lists.py writes one file per commit, named <commit>.labels.tsv, holding the targets that
	# exist AT that commit. Every one is checked before any Job starts, so a missing list stops the
	# call rather than leaving one commit's reference silently unmade.
	for commit in "$@"; do
		[ -s "$labels/$commit.labels.tsv" ] ||
			{ echo "FATAL: no $labels/$commit.labels.tsv" >&2; exit 70; }
	done
	for commit in "$@"; do
		"$here/reference.sh" "$commit" "$labels/$commit.labels.tsv" "$work" &
		pids+=($!)
	done
	wait_all "${pids[@]}"
	;;
gotest)
	# The two programs of packages/envoy that no Bazel test target runs (alerts/check and
	# infra/frontdoor-tailscale/servetest), from `go test -v` at each commit. One Job for every
	# commit: it makes a worktree each, as the arms do, so the Go build cache is shared.
	ref=${1:?$usage}
	work=${2:?$usage}
	shift 2
	(($#)) || { echo "FATAL: no commit given" >&2; exit 64; }
	gated "$ref" || exit 75
	mkdir -p "$work" || exit 70
	log=$logs/gotest-${ref:0:12}.log
	"$runner" "${common[@]}" --ref "$ref" --cpus 8 --mem 16Gi --work-disk 64Gi \
		--deadline 21600 --expect-secs 10800 --out "$log" --tail 120 \
		--script tools/testkeys/check/storedfresh/gotestref.sh "$@" || failed=1
	python3 "$here/gotestcollect.py" "$log" "$work" || failed=$((failed + 1))
	;;
*)
	echo "$usage" >&2
	exit 64
	;;
esac
echo "$mode: $failed Job(s) of this call did not end well; logs under $logs"
exit $((failed > 0))
