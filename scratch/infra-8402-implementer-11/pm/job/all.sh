set -euo pipefail
stage=$(mktemp -d); mkdir -p /work/rows
tar -xzf "$RT_INPUTS/proof" -C "$stage"
/work/bin/rt-npm-cache bun install --frozen-lockfile >/work/rows/install-1.log 2>&1
(cd "$RT_SECOND_ROOT" && /work/bin/rt-npm-cache bun install --frozen-lockfile >/work/rows/install-2.log 2>&1)
bash "$stage/compare.sh" "$PWD" "$RT_SECOND_ROOT" "$stage/sample-of-2-january.jsonl" /work/rows/sample 14
time bash "$stage/compare.sh" "$PWD" "$RT_SECOND_ROOT" "$stage/all.jsonl" /work/rows/all 14
ls -la /work/rows/all
