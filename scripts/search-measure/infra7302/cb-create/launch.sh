#!/usr/bin/env bash
# Submits the cb-create near-copy replay Job. With --dry-run it renders the Job and submits nothing.
#   HEAD_REF           the search head to measure
#   MEASURE_REF        the pushed legion/INFRA-7302-measure commit that holds this directory
#   CORPUS_GENERATION  the generation export-corpus.sh printed
set -uo pipefail
dry=()
case "${1:-}" in
--dry-run) dry=(--dry-run) ;;
"") ;;
*)
	printf 'usage: %s [--dry-run]\n' "$0" >&2
	exit 64
	;;
esac
: "${HEAD_REF:?Set the search head to measure}"
: "${MEASURE_REF:?Set the pushed legion/INFRA-7302-measure commit that holds this directory}"
: "${CORPUS_GENERATION:?Set the generation export-corpus.sh printed}"
[[ $HEAD_REF =~ ^[0-9a-f]{40}$ && $MEASURE_REF =~ ^[0-9a-f]{40}$ && $CORPUS_GENERATION =~ ^[1-9][0-9]*$ ]] ||
	{ printf 'malformed pins\n' >&2; exit 64; }
corpus_sha256=dfd88c1f518f663bbd7c74bbb6ae1a1f15556498233e2c9a59523ef28a40d85b
corpus_object=infra/infra7302/cb-create/$corpus_sha256-near-copy-corpus.jsonl.gz
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd) || exit 2
repo=$(git -C "$here" rev-parse --show-toplevel) || exit 2
relative=${here#"$repo"/}
# The runner starts its PostgreSQL and NATS sidecars from the --ref's .github/ci-images.yaml, which
# the search head no longer holds, and the replay needs that PostgreSQL 18 with pg_textsearch.
git -C "$repo" cat-file -e "$MEASURE_REF:.github/ci-images.yaml" 2>/dev/null ||
	{ printf '%s holds no .github/ci-images.yaml, so its Job would start no PostgreSQL\n' "$MEASURE_REF" >&2; exit 2; }
for name in measure.py job.sh near_copy_replay_measure_test.go.txt; do
	git -C "$repo" show "$MEASURE_REF:$relative/$name" 2>/dev/null | cmp -s - "$here/$name" ||
		{ printf '%s/%s at %s is not this copy\n' "$relative" "$name" "$MEASURE_REF" >&2; exit 2; }
done
runner=${LEGION_REMOTE_TEST:?Set LEGION_REMOTE_TEST to the runner of the deployment}
[[ $(sha256sum "$runner" | cut -d' ' -f1) == "${RUNNER_SHA256:-ac4b01491d55d113aeab6ce1462a3ef03e08ba7050f9df89c87a11cf99b780ee}" ]] ||
	{ printf 'the deployment runner changed; review it first\n' >&2; exit 2; }
exec bash "$runner" "${dry[@]}" \
	--ref "$MEASURE_REF" --second-ref "$HEAD_REF" \
	--class build-nosandbox --one-shot \
	--owner engineering --project infra \
	--cpus 4 --request-limits --mem 16Gi --mem-request 12Gi --work-disk 32Gi \
	--postgres-cpus 2 --postgres-mem 4Gi --postgres-data-disk 16Gi \
	--deadline 18000 --expect-secs 3600 \
	--input "near-copy-corpus.jsonl.gz=$corpus_object#$CORPUS_GENERATION@$corpus_sha256" \
	--artifacts /work/out \
	--title "cb-create near-copy replay at ${HEAD_REF:0:12}" \
	--out "${TMPDIR:-/tmp}/cb-create-replay-${HEAD_REF:0:12}${dry:+-dry-run}.log" \
	--sh "bash $relative/job.sh $HEAD_REF $MEASURE_REF"
