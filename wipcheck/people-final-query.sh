#!/usr/bin/env bash
# people-final-query.sh BASE: each Bazel test of cmd/cipherd and of the packages of packages/envoy that the tree changes against BASE, as Bazel itself lists them, those tagged manual apart
set -uo pipefail
. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit "$?"; chmod +x "$tools/bazel"
git cat-file -e "$1^{commit}" 2>/dev/null || git fetch -q --depth=1 origin "$1"
mapfile -t P < <({ echo packages/envoy/cmd/cipherd/x; git diff --name-only "$1" HEAD -- packages/envoy/cmd packages/envoy/internal | sed -E 's#/testdata/.*#/x#'; } | sed 's#/[^/]*$##' | sort -u | while read -r d; do [ -f "$d/BUILD.bazel" ] && echo "//$d:*"; done)
echo "FINAL_QUERY_PACKAGES ${#P[@]}: ${P[*]}"
all="kind('.*_test rule', ${P[0]}$(printf ' + %s' "${P[@]:1}"))"
q() { "$tools/bazel" --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx2g query --output=label "$1" 2>/tmp/final-query.err; local rc=$?; [ "$rc" = 0 ] || tail -n 5 /tmp/final-query.err | cut -c1-400; return "$rc"; }
q "$all except attr('tags', '[\\[ ]manual[,\\]]', $all)" | sed 's/^/FINAL_LABEL /'; a=${PIPESTATUS[0]}
q "attr('tags', '[\\[ ]manual[,\\]]', $all)" | sed 's/^/FINAL_MANUAL /'; b=${PIPESTATUS[0]}
printf 'FINAL_QUERY_EXIT %d\n' "$((a + b))"; [ "$a$b" = 00 ]
