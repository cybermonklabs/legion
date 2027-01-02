set -uo pipefail
root=$(git rev-parse --show-toplevel); cd "$root" || exit 1
[[ $(git rev-parse HEAD) == 92b88b5837a647f9bf9e1a8281784cc8a85dc898 ]] || exit 1
L=$(mktemp -d "${TMPDIR:-/tmp}/tabs.XXXXXX") || exit 1
echo LS0tIGEvcGFja2FnZXMvZGlzcGF0Y2gvd2ViL3NyYy9mZWF0dXJlcy9kb2MvY29ubmVjdGlvbi50ZXN0LnRzCisrKyBiL3BhY2thZ2VzL2Rpc3BhdGNoL3dlYi9zcmMvZmVhdHVyZXMvZG9jL2Nvbm5lY3Rpb24udGVzdC50cwpAQCAtMzA5MywzICszMDkzLDQwIEBACiAgICAgc2VydmVyLmRlc3Ryb3koKTsKICAgfQogfSk7CisKK2ZvciAoY29uc3QgcGFya2VkRmlyc3Qgb2YgW2ZhbHNlLCB0cnVlXSkgeworICB0ZXN0KGBSRVY0IHR3byB0YWJzOiBhIHJlZnVzZWQgcmVwbGFjZW1lbnQgbGVhdmVzIHRoZSBkb2N1bWVudCdzIHRleHQsICR7cGFya2VkRmlyc3QgPyAidGhlIG90aGVyIHRhYiBwYXJrZWQgaXQgZmlyc3QiIDogInRoaXMgdGFiIHBhcmtzIGl0In1gLCBhc3luYyAoKSA9PiB7CisgICAgY29uc3QgYXJ0aWZhY3QgPSBhcnRpZmFjdElkKCk7CisgICAgY29uc3Qgc2VydmVyID0gc2VydmVyV2l0aCgic2hhcmVkIiwgMTAwKTsKKyAgICBjb25zdCByb3cgPSBjaGFuZ2VPZihicm93c2VyRG9jKDkwMDEsIHNlcnZlciksIChkb2MpID0+IHsKKyAgICAgIGRvYy50cmFuc2FjdCgoKSA9PiB7CisgICAgICAgIGNvbnN0IHRleHQgPSBwYXJhZ3JhcGhUZXh0KGRvYyk7CisgICAgICAgIHRleHQuZGVsZXRlKDAsIHRleHQubGVuZ3RoKTsKKyAgICAgICAgdGV4dC5pbnNlcnQoMCwgImxhcmdlciIpOworICAgICAgfSk7CisgICAgfSk7CisgICAgY29uc3Qga2V5ID0gYXdhaXQgc3RvcmVkUm93KGFydGlmYWN0LCA5MDAxLCByb3cpOworICAgIGF3YWl0IHdpdGhQcm92aWRlcihhcnRpZmFjdCwgYXN5bmMgKHsgcmVmdXNlZCwgc29ja2V0IH0pID0+IHsKKyAgICAgIGNvbnN0IGZpcnN0ID0gYXdhaXQgc29ja2V0KDApOworICAgICAgc2VydmVJbllnb09yZGVyKGZpcnN0LCBzZXJ2ZXIsICJyZWFkLXdyaXRlIiwgYXJ0aWZhY3QpOworICAgICAgYXdhaXQgd2FpdEZvcigoKSA9PiBleHBlY3Qoc3luY1BheWxvYWRzKGZpcnN0LCBhcnRpZmFjdCwgMikpLnRvRXF1YWwoW3Jvd10pKTsKKyAgICAgIGlmIChwYXJrZWRGaXJzdCkgYXdhaXQgKGF3YWl0IHN0b3JlRm9yKGFydGlmYWN0LCAtMSkpLnBhcmsoW2tleV0pOworICAgICAgcmVmdXNlVXBkYXRlKGZpcnN0LCBhcnRpZmFjdCwgW1s5MDAxLCAwXV0pOworICAgICAgY29uc29sZS5sb2coIlJFVjQgb3V0Y29tZSIsIHBhcmtlZEZpcnN0LCBKU09OLnN0cmluZ2lmeShhd2FpdCByZWZ1c2VkWzBdKSk7CisgICAgfSk7CisgICAgZXhwZWN0KHBhcmFncmFwaFRleHQoc2VydmVyKS50b1N0cmluZygpKS50b0JlKCJzaGFyZWQiKTsKKyAgICBhd2FpdCB3aXRoUHJvdmlkZXIoYXJ0aWZhY3QsIGFzeW5jICh7IGNvbm5lY3Rpb24sIHJlZnVzZWQsIHNvY2tldCwgc3luY2VkIH0pID0+IHsKKyAgICAgIGNvbnN0IG5leHQgPSBhd2FpdCBzb2NrZXQoMCk7CisgICAgICBzZXJ2ZUluWWdvT3JkZXIobmV4dCwgc2VydmVyLCAicmVhZC13cml0ZSIsIGFydGlmYWN0KTsKKyAgICAgIGF3YWl0IHdhaXRGb3IoKCkgPT4gZXhwZWN0KHN5bmNlZCgpKS50b0JlKHRydWUpKTsKKyAgICAgIGF3YWl0IHNldHRsZSgpOworICAgICAgYXdhaXQgc2V0dGxlKCk7CisgICAgICBhbnN3ZXJVcGRhdGVzKG5leHQsIHNlcnZlciwgYXJ0aWZhY3QpOworICAgICAgYXdhaXQgd2FpdEZvcihhc3luYyAoKSA9PiBleHBlY3QoYXdhaXQgcm93c09mKGFydGlmYWN0KSkudG9FcXVhbChba2V5XSkpOworICAgICAgZXhwZWN0KHJlZnVzZWQpLnRvRXF1YWwoW10pOworICAgICAgY29uc29sZS5sb2coIlJFVjQgcGFnZSIsIHBhcmtlZEZpcnN0LCBKU09OLnN0cmluZ2lmeShwYXJhZ3JhcGhUZXh0KGNvbm5lY3Rpb24uZG9jKS50b1N0cmluZygpKSk7CisgICAgfSk7CisgICAgY29uc29sZS5sb2coIlJFVjQgc2VydmVyIiwgcGFya2VkRmlyc3QsIEpTT04uc3RyaW5naWZ5KHBhcmFncmFwaFRleHQoc2VydmVyKS50b1N0cmluZygpKSk7CisgICAgZXhwZWN0KHBhcmFncmFwaFRleHQoc2VydmVyKS50b1N0cmluZygpKS50b0JlKCJzaGFyZWQiKTsKKyAgfSk7Cit9Cg== | base64 -d > $L/page.patch
/work/bin/rt-npm-cache bun install --frozen-lockfile >$L/install.log 2>&1 || { tail -20 $L/install.log; exit 1; }
(cd packages/dispatch && bun run build:contracts) >$L/contracts.log 2>&1 || { tail -20 $L/contracts.log; exit 1; }
s=packages/proof-editor/src/pending-sync.ts t=packages/dispatch/web/src/features/doc/connection.test.ts status=0
show() { echo "$1 exit $2: $(grep -aE '^ *[0-9]+ (pass|fail)' "$L/$1.log" | tr -s ' ' | tr '\n' ';') $(grep -aE '^\(fail\)' "$L/$1.log" | sort -u | cut -c1-190)"; }
two() { (cd packages/proof-editor && bun test tests/pending-sync.test.ts -t 'a refused replacement that') >"$L/$1.log" 2>&1; rc=$?; show $1 $rc; }
page() { (cd packages/dispatch && bun run test:web web/src/features/doc/connection.test.ts -t REV4) >"$L/$1.log" 2>&1; rc=$?; show $1 $rc; grep -a '^REV4' "$L/$1.log" | cut -c1-200; }
two two-tabs; ((rc == 0)) || { status=1; grep -aE -B2 -A14 'error:' $L/two-tabs.log | head -70; }
(cd packages/proof-editor && bun test tests/pending-sync.test.ts tests/refusal-trace.test.ts tests/pending-edits.test.ts tests/apply-memory-rows.test.ts) >$L/editor.log 2>&1; rc=$?; show editor $rc; ((rc == 0)) || { status=1; grep -aE -A14 'error:' $L/editor.log | head -90; }
for p in proof-editor dispatch; do (cd packages/$p && bun run typecheck) >$L/types-$p.log 2>&1; rc=$?; echo "types-$p exit $rc"; ((rc == 0)) || { status=1; tail -20 $L/types-$p.log; }; done
bunx biome check --diagnostic-level=warn --max-diagnostics=none $s packages/proof-editor/tests/pending-sync.test.ts >$L/biome.log 2>&1; rc=$?; echo "biome exit $rc"; ((rc == 0)) || { status=1; head -70 $L/biome.log; }
git apply $L/page.patch || exit 1
page page; ((rc == 0)) || status=1
(cd packages/dispatch && bun run test:web web/src/features/doc web/src/features/kept-edits) >$L/web.log 2>&1; rc=$?; show web $rc; ((rc == 0)) || { status=1; grep -aE -A14 'error:' $L/web.log | head -60; }
python3 - <<'PY'
p='packages/proof-editor/src/pending-sync.ts'; t=open(p).read()
a='''  for (const row of recoveryParks) {
    addDeletions(removed, Y.decodeUpdate(row.sent).ds.clients);
  }
'''
assert t.count(a)==1; open(p,'w').write(t.replace(a,''))
PY
two without-recovery; ((rc != 0)) || status=1; grep -aE -A8 'error:' $L/without-recovery.log | head -24
git checkout -q -- $s
python3 - <<'PY'
p='packages/proof-editor/src/pending-sync.ts'; t=open(p).read()
a='''            ...takenElsewhere.map((row) => row.sent),
'''
assert t.count(a)==1; open(p,'w').write(t.replace(a,''))
PY
two without-restored; ((rc != 0)) || status=1
git show 3049876b1407152ecc0d1182d88b7487453bee12:$s > $s
two before; ((rc != 0)) || status=1
page page-before; ((rc != 0)) || status=1
echo "MERGED CHECK STATUS $status"
