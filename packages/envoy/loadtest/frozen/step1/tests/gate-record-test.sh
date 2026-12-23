#!/usr/bin/env bash
# tests/gate-record-test.sh [tools dir] [checkout]: gate-record.py of the tools dir (default: this
# test's parent) over three BUILD files. d820deb3-build: the checkout's own api/BUILD.bazel (default:
# the repository holding this test), which must hold main's load() of IMAGE_TAGS, read to a pass on
# a shard of api_test. unknown-symbols: a BUILD file that loads and calls symbols the record does
# not know, outside what it reads, read to its exact record. unknown-in-tags: a BUILD file whose
# api_test tags read a loaded symbol, refused with exit 2 and the symbol's name. Prints PASS or FAIL
# per case; exits 1 on any FAIL.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=${1:-$(dirname "$here")}
checkout=${2:-$(git -C "$here" rev-parse --show-toplevel)}
status=0
fail() {
	echo "FAIL $1: $2"
	status=1
}

build=$checkout/packages/envoy/internal/dispatch/api/BUILD.bazel
out=$(python3 "$tools/gate-record.py" "$checkout" 2>&1)
rc=$?
if ! grep -qF 'load("//bazel/images:tags.bzl", "IMAGE_TAGS")' "$build" || ! grep -qF 'IMAGE_TAGS["' "$build"; then
	fail d820deb3-build "$build holds no load() of IMAGE_TAGS and use of it, so this case tests nothing"
elif [ "$rc" != 0 ]; then
	fail d820deb3-build "exit $rc: $(tail -n 1 <<<"$out")"
elif ! grep -qE '^GATE-RECORD target //packages/envoy/internal/dispatch/api:api_test(_shard_[0-9]+)?$' <<<"$out" ||
	! grep -qxF "GATE-RECORD group route: keeps it (targets.left_out(tags, 'group'))" <<<"$out" ||
	! grep -qE '^GATE-RECORD filter: -test.skip does not name it; shard [0-9]+ of [0-9]+ deals it' <<<"$out" ||
	[ "$(tail -n 1 <<<"$out")" != "GATE-RECORD PASS" ]; then
	fail d820deb3-build "record: $(paste -sd'|' <<<"$out")"
else
	echo "PASS d820deb3-build: $(paste -sd'|' <<<"$out")"
fi

for case in unknown-symbols unknown-in-tags; do
	tree=$(mktemp -d)
	mkdir -p "$tree/packages/envoy/internal/dispatch/api" "$tree/.github/scripts/ci-targets"
	cp "$here/testdata/$case.BUILD" "$tree/packages/envoy/internal/dispatch/api/BUILD.bazel"
	cp "$here/testdata/targets.py" "$tree/.github/scripts/ci-targets/targets.py"
	got=$(
		python3 "$tools/gate-record.py" "$tree" 2>&1
		echo "exit $?"
	)
	if [ "$got" = "$(cat "$here/testdata/$case.expected")" ]; then
		echo "PASS $case: $(paste -sd'|' <<<"$got")"
	else
		fail "$case" "got $(paste -sd'|' <<<"$got" | cut -c1-400)"
	fi
	rm -rf "$tree"
done
exit $status
