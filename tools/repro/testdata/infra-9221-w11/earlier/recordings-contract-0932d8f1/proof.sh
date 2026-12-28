/work/bin/rt-npm-cache bun install --ignore-scripts --frozen-lockfile 2>&1 | tee "$out/install.log"
(cd packages/dispatch && bun run build:contracts) 2>&1 | tee "$out/contracts.log"
go -C packages/envoy run ./cmd/dispatch openapi 2>&1 | tee "$out/generate.log"
git diff --exit-code HEAD -- packages/contracts/schemas
python3 - "$out" <<'PY'
import json,sys,pathlib
p=pathlib.Path(sys.argv[1]);root=pathlib.Path('packages/dispatch/e2e/__recordings__');paths=sorted(str(f.relative_to(root))for f in root.rglob('*.har'));assert paths;(p/'recordings.json').write_text(json.dumps(paths));print('HAR_INVENTORY',len(paths))
f=pathlib.Path.cwd()/'packages/envoy/internal/dispatch/model/model.go';data=f.read_text();key='`json:"requirements_as_nodes"`';assert data.count(key)==1;(p/'model.go').write_text(data.replace(key,'`json:"requirements_as_nodes,omitempty"`'));(p/'optional-overlay.json').write_text(json.dumps({'Replace':{str(f):str(p/'model.go')}}))
PY
check55() {
 (cd packages/dispatch && bun test --timeout 60000 ./e2e/stub/recordings-contract.test.ts) > "$out/$1.log" 2>&1
}
initial=0
check55 original || initial=$?
python3 - "$out" "$initial" <<'PY'
import sys,pathlib,re
p=pathlib.Path(sys.argv[1]);s=(p/'original.log').read_text();print('CURRENT_CONTRACT',sys.argv[2],s[-500:]);print('MARKER_ERRORS',s.count('requirements_as_nodes'));print('FIRST_FAILURE',next((x for x in s.splitlines()if 'requirements_as_nodes' in x),'none')[:450]);assert int(sys.argv[2])==1 and 'requirements_as_nodes'in s and 'must have required property' in s
PY
go -C packages/envoy run -overlay="$out/optional-overlay.json" ./cmd/dispatch openapi 2>&1 | tee "$out/optional-generate.log"
git diff --binary --full-index HEAD -- packages/contracts/schemas > "$out/optional.patch"
optional=0
check55 optional || optional=$?
python3 - "$out" "$optional" <<'PY'
import sys,pathlib,json
p=pathlib.Path(sys.argv[1]);s=(p/'optional.log').read_text();print('OPTIONAL_PROBE',sys.argv[2],s[-600:]);paths=json.loads((p/'recordings.json').read_text());seen=[f for f in paths if f in s];print('OBSERVED',len(seen),'OF',len(paths));assert int(sys.argv[2])==0 and '0 fail'in s and '0 pass\n'!=s and len(seen)==len(paths)
PY
