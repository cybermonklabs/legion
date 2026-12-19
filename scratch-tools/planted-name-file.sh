#!/usr/bin/env bash
# Scratch (INFRA-8856 c-key, planted): binds the declared resolv.conf over /etc/hosts, so /etc/hosts
# in own-network.sh's namespace holds bytes other than the declared hosts file, then runs one host
# target. Passes only when the target fails and its log holds own-network.sh's refusal and no row.
#
#   planted-name-file.sh <target in //packages/dispatch> <out dir>
set -uo pipefail

target=$1
out=$2
mkdir -p "$out"
script=packages/dispatch/e2e/own-network.sh
before=$(grep -c 'mount --bind "\$4" /etc/hosts' "$script")
sed -i 's|mount --bind "\$4" /etc/hosts|mount --bind "$5" /etc/hosts|' "$script"
after=$(grep -c 'mount --bind "\$5" /etc/hosts' "$script")
[ "$before" = 1 ] && [ "$after" = 1 ] || { echo "planted: the bind line was not found once ($before, $after)"; exit 1; }
git diff -- "$script" | tee "$out/plant.diff"

export LEGION_BROWSER_IDENTITY_FILE="$RUNNER_TEMP/run-identity.env"
bazel test --config=ci --nocache_test_results --test_output=errors "//packages/dispatch:$target"
status=$?
cp "$(bazel info --config=ci bazel-testlogs)/packages/dispatch/$target/test.log" "$out/test.log" || true
refusals=$(grep -c '^own-network.sh: /etc/hosts holds sha256 .*, not the .* so the command does not run$' "$out/test.log")
rows=$(grep -cE '^\s+(✓|✘|[0-9]+ passed|[0-9]+ failed)' "$out/test.log")
echo "planted: bazel test exited $status; refusal lines $refusals; row lines $rows"
[ "$status" != 0 ] && [ "$refusals" -ge 1 ] && [ "$rows" = 0 ]
