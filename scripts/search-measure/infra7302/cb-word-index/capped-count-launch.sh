#!/usr/bin/env bash
# Submits cb-word-index's kept test, TestTheCappedCountAnswersTheSameWithTheProjectLabelAsWithout, by
# name at the head, as cb-hidden-rows' tests run: bazel test on every shard target of the API
# package's race binary, with --config=ci and the test named in -test.run. At f257c6cf api_test has
# 48 shards (shards = 48 in api/BUILD.bazel). With --dry-run it renders the Job and submits nothing.
#   HEAD_REF  the pushed search head
set -uo pipefail
dry=()
case "${1:-}" in
--dry-run) dry=(--dry-run) ;;
"") ;;
*) printf 'usage: %s [--dry-run]\n' "$0" >&2; exit 64 ;;
esac
here=$(realpath "$(dirname "${BASH_SOURCE[0]}")") || exit 2
runner=${LEGION_REMOTE_TEST:?set it to the deployment runner}
: "${HEAD_REF:?Set the pushed search head}"
[[ $HEAD_REF =~ ^[0-9a-f]{40}$ ]] || { printf 'malformed commit %q\n' "$HEAD_REF" >&2; exit 64; }
[[ $(sha256sum "$runner" | cut -d' ' -f1) == bfc09524c2e90459f3728454dd89fb418de49cd51a8a27759397af07434e530c ]] ||
	{ printf 'the deployment runner changed; review it first\n' >&2; exit 2; }
targets=(--bazel //packages/envoy/internal/dispatch/api:api_test)
for ((shard = 2; shard <= 48; shard++)); do
	targets+=(--bazel "//packages/envoy/internal/dispatch/api:api_test_shard_$shard")
done
((${#targets[@]} == 96)) || { printf 'expected 48 targets\n' >&2; exit 2; }
exec bash "$runner" "${dry[@]}" \
	--ref "$HEAD_REF" --class build-nosandbox --one-shot \
	--deadline 10800 --expect-secs 3600 \
	--title "INFRA-7302 cb-word-index capped count test at ${HEAD_REF:0:12}" \
	--out "$here/remote-capped-count-${HEAD_REF:0:12}${dry:+-dry-run}.log" \
	--test-arg '-test.run=^(TestTheCappedCountAnswersTheSameWithTheProjectLabelAsWithout)$' \
	"${targets[@]}"
