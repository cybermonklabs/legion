set -uo pipefail
# proof-editor's whole bun suite (`bun run test`, the script //packages/proof-editor:bun_test runs
# in the merge queue's dispatch-ui job), at the Job's --ref.
out=/work/out; mkdir -p "$out"
say() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/status.txt"; }
say "head=$(git rev-parse HEAD)"
bun install --frozen-lockfile --ignore-scripts > "$out/install.log" 2>&1; say "install exit $?"
(cd packages/proof-editor && timeout 3000 bun run test > "$out/bun-test.log" 2>&1); say "bun run test exit $?"
grep -E '^\(fail\)' "$out/bun-test.log" | LC_ALL=C sort -u > "$out/failures.txt"; grep -E '^ *[0-9]+ (pass|fail|skip|todo)|^Ran ' "$out/bun-test.log" > "$out/counts.txt"
(cd "$out" && find . -maxdepth 1 -type f ! -name SHA256SUMS | LC_ALL=C sort | xargs sha256sum > SHA256SUMS)
say done
