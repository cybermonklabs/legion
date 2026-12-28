#!/usr/bin/env bash
set -euo pipefail
source "$1/common.sh" "$1"
apply_candidate
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$stage/bazel"
chmod +x "$stage/bazel"
bazel=("$stage/bazel" --output_user_root="$stage/bazel-root")
status=0
env -u DISPATCH_TEST_HOOKS -u DISPATCH_E2E_PG_IMAGE -u DISPATCH_E2E_PG_BIN -u PLAYWRIGHT_BROWSERS_PATH \
  CI=true LANG=C.UTF-8 LC_ALL=C.UTF-8 "${bazel[@]}" test --config=ci --jobs=5 --local_resources=cpu=5 \
  --nocache_test_results --nozip_undeclared_test_outputs --test_env=LANG --test_env=LC_ALL \
  --test_output=all //packages/dispatch:e2e_full_shard_2017 2>&1 | tee "$out/margin.log" || status=$?
printf '%s\n' "$status" > "$out/margin.exit"
logs=$("${bazel[@]}" info --config=ci bazel-testlogs)/packages/dispatch/e2e_full_shard_2017
cp "$logs/test.xml" "$out/margin.xml"
check_candidate_unchanged
python3 - "$out/margin.xml" <<'PY'
import sys
import xml.etree.ElementTree as ET
cases = list(ET.parse(sys.argv[1]).iter('testcase'))
assert len(cases) == 5, [(case.attrib, [node.tag for node in case]) for case in cases]
assert not any(case.find(tag) is not None for case in cases for tag in ('skipped', 'failure', 'error'))
names = [case.attrib['name'] for case in cases]
for name in names:
    print('MARGIN_CENSUS', name)
PY
grep -F 'e2e/ask-header-sweep.e2e.ts:268:1' "$out/margin.log"
grep -F "a failed copy's words stand on a line of their own" "$out/margin.log"
exit "$status"
