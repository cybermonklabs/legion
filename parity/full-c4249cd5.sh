set -uo pipefail
out=/work/out; mkdir -p "$out"
say() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*"; }
say "head=$(git rev-parse HEAD)"
bun install --frozen-lockfile > "$out/install.log" 2>&1; say "install exit $?"
cd packages/proof-editor
TMPDIR=/work/tmp bun run parity-fuzz --oracle /work/tmp/oracle > "$out/parity.log" 2>&1; say "parity-fuzz exit $?"
tail -n 30 "$out/parity.log"
cat /work/tmp/oracle/package.json > "$out/oracle-package.json"
find /work/tmp/oracle/node_modules -path '*micromark/lib/initialize/document.js' -o -path '*micromark/dev/lib/initialize/document.js' | while read -r f; do echo "$(grep -c codeIndented "$f") $(sha256sum "$f")"; done | tee "$out/oracle-micromark.txt"
# Control 1: an oracle without the reference patch fails the check.
cp scripts/parity-fuzz.ts /work/tmp/parity-fuzz.keep.ts
python3 - <<'PY'
p='scripts/parity-fuzz.ts'; s=open(p).read()
old='      patchedDependencies,\n'
assert s.count(old)==1
open(p,'w').write(s.replace(old,'',1))
PY
TMPDIR=/work/tmp bun run parity-fuzz --oracle /work/tmp/oracle-nofix --documents 200 --deep 20 --lazy 20 > "$out/control-no-fix.log" 2>&1; say "control (oracle without the fix) exit $? (nonzero expected)"
tail -n 5 "$out/control-no-fix.log"
# Control 2: the same oracle with the correctness check removed reports differences.
python3 - <<'PY'
p='scripts/parity-fuzz.ts'; s=open(p).read()
old='  if (missing.length > 0) throw new Error(`${tree} lacks a correctness fix in ${missing.join(", ")}`);\n'
assert s.count(old)==1
open(p,'w').write(s.replace(old,'',1))
PY
TMPDIR=/work/tmp bun run parity-fuzz --oracle /work/tmp/oracle-nofix --phase patches > "$out/control-no-fix-no-check.log" 2>&1; say "control (no fix, no check) exit $? (nonzero expected: the correction differs)"
tail -n 30 "$out/control-no-fix-no-check.log"
cp /work/tmp/parity-fuzz.keep.ts scripts/parity-fuzz.ts
cd "$out" && sha256sum * > SHA256SUMS
