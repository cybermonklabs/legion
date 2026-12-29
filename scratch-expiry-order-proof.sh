#!/usr/bin/env bash
set -euo pipefail
export GOMAXPROCS=8 GOMEMLIMIT=12GiB GOFLAGS=-p=2
proof=$(mktemp -d "$RUNNER_TEMP/expiry-order.XXXXXX")
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$proof/bazel"
chmod +x "$proof/bazel"
B=("$proof/bazel" --output_user_root=/work/cache/bazel --host_jvm_args=-Xmx1536m)
trap '"${B[@]}" shutdown' EXIT
pattern="^TestARelayThatStartsBeforeTheAnswerKnowsItsNewHostsWord$/^by_the_registration's_call,_for_a_host_that_confirms:_true$"
target=//packages/envoy/cmd/listener:listener_test_shard_9
"${B[@]}" build --config=ci --jobs=8 "$target"
set +e
"${B[@]}" test --config=ci --jobs=8 --nocache_test_results --test_output=all --test_arg=-test.run --test_arg="$pattern" --test_env=EXPIRY_TEST_BARRIER=0 "$target" >"$proof/without-barrier.log" 2>&1
status=$?
set -e
cat "$proof/without-barrier.log"
python3 - "$proof/without-barrier.log" "$status" <<'PY'
from pathlib import Path
import sys
text=Path(sys.argv[1]).read_text()
assert sys.argv[2]=='3', text
assert 'none of 100 frames carries the notice' in text, text
assert 'gap="true" key=""' in text, text
assert '--- FAIL: TestARelayThatStartsBeforeTheAnswerKnowsItsNewHostsWord' in text, text
assert '--- SKIP:' not in text and 'panic:' not in text, text
print('EXPIRY_MAIN_FORCED_ORDER_FAILED_WITHOUT_BARRIER')
PY
"${B[@]}" test --config=ci --jobs=8 --nocache_test_results --test_output=all --test_arg=-test.run --test_arg="$pattern" --test_env=EXPIRY_TEST_BARRIER=1 "$target"
printf 'EXPIRY_MAIN_FORCED_ORDER_PASSES_WITH_BARRIER\n'
