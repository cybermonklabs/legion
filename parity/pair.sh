set -uo pipefail
out=/work/out; mkdir -p "$out"
say() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/status.txt"; }
say "head=$(git rev-parse HEAD)"
bun install --frozen-lockfile > "$out/install.log" 2>&1; say "install exit $?"
cd packages/proof-editor
TMPDIR=/work/tmp bun run parity-fuzz --oracle /work/tmp/oracle --phase patches --documents 2000 --deep 200 --lazy 200 > "$out/parity-patches.log" 2>&1; say "parity-fuzz --phase patches exit $?"
grep -E '^fixture/|documents read differently|^FAIL|^PASS|^ok' "$out/parity-patches.log" | sort | uniq -c | sort -rn | head -40 > "$out/summary.txt"
cd "$out" && find . -maxdepth 1 -type f ! -name SHA256SUMS | LC_ALL=C sort | xargs sha256sum > SHA256SUMS
