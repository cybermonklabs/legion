set -euo pipefail
umask 077
out=/work/w7
mkdir -p "$out"
[[ $(git rev-parse HEAD) == 9b79388431f8951b42a87f7a585f4ce8e85188b9 ]]
[[ $(git rev-parse HEAD^{tree}) == b8ca4e2ff836ecffc07dcad9a81ebba27bb7e1e2 ]]
git diff --exit-code HEAD
printf 'Access parent %s\n' "$(git rev-parse HEAD)" | tee "$out/source.txt"
git apply --index --binary "$RT_INPUTS/w7.patch"
[[ $(git write-tree) == c2929d22f6beeed810ff64e51169f0a9c6a31ebf ]]
printf 'W7 tree %s\n' "$(git write-tree)" | tee -a "$out/source.txt"
sha256sum "$RT_INPUTS/w7.patch" | tee -a "$out/source.txt"
df -B1 /work | tee "$out/scratch-start.txt"
rc=0
(cd packages/envoy && env DISPATCH_SCALE_DSN=isolated-build-service go test -p 4 -count=1 -parallel 1 -tags issuescale -timeout=48m -v -run '^TestIssueListScale$' ./internal/dispatch/api) 2>&1 | tee "$out/scale.log" || rc=$?
python3 - "$out" <<'PY' || rc=$?
import pathlib,re,sys
out=pathlib.Path(sys.argv[1]); text=(out/'scale.log').read_text()
assert 'loaded 221230 issues 24 projects 5050 children' in text
assert 'origin triggers active; 221230/221230 projection matches' in text
assert '--- PASS: TestIssueListScale ' in text and '--- SKIP: TestIssueListScale' not in text
rows=re.findall(r'(/api/v2/issues\?[^ ]+) page ([0-9]+) samples=50 p95=([^ ]+)',text)
assert len(rows)==144 and len({(q,p) for q,p,_ in rows})==144, len(rows)
(out/'scale-samples.tsv').write_text(''.join('\t'.join(row)+'\n' for row in rows))
print(f'Signed server fixture recorded {len(rows)} distinct page cells with 50 requests each')
PY
df -B1 /work | tee "$out/scratch-end.txt"
printf '%s\n' "$rc" > "$out/command-exit.txt"
exit "$rc"
