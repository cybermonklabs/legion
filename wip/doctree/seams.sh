set -euo pipefail
trap 'git -C /work/src add -N . ; git -C /work/src diff --binary > /work/moved/final.patch' EXIT
cd /work/src
git apply /work/tmp/doctree/test.patch
cd packages/envoy
typetest='^TestANestedValueKeepsItsTypeBetweenYjsAndATree$'
echo "== before the seams"
go test -tags testhooks -count=1 -timeout 3m -v ./internal/dispatch/pmdoc -run "$typetest"
cd /work/src
git apply /work/tmp/doctree/seams.patch
gofmt -l packages/envoy/internal/dispatch/pmdoc | tee /work/moved/gofmt.txt
git diff --name-only -- '*.go' | xargs gofmt -w
cd packages/envoy
echo "== vet"
go vet -tags testhooks ./internal/dispatch/pmdoc
go vet ./internal/dispatch/pmdoc
echo "== smallest cases"
go test -tags testhooks -count=1 -timeout 3m -v ./internal/dispatch/pmdoc -run '^(TestANestedValueKeepsItsTypeBetweenYjsAndATree|TestEveryAttributeEncodingIsTheBases|TestValidateRejectsUnknownNodeType|TestMarkIdentityKeysEqualExactlyWhenSameMarkDoes|TestReadOwnsCarriedNodeAndMarkValues)$'
echo "== control: a copy that loses its type"
json=internal/dispatch/pmdoc/attribute_json.go
cp "$json" /work/tmp/attribute_json.go
python3 -I - "$json" <<'PY'
import pathlib, sys
path = pathlib.Path(sys.argv[1])
text = path.read_text()
old = 'return reflect.ValueOf(attrs).Convert(named).Interface()'
assert text.count(old) == 1
path.write_text(text.replace(old, '_ = named\n\treturn attrs'))
PY
if go test -tags testhooks -count=1 -timeout 3m ./internal/dispatch/pmdoc -run "$typetest" > /work/moved/control.log 2>&1; then
  echo "CONTROL PASSED, WANT A FAILURE"; exit 1
fi
cat /work/moved/control.log
grep -q -- '--- FAIL: TestANestedValueKeepsItsTypeBetweenYjsAndATree' /work/moved/control.log
cp /work/tmp/attribute_json.go "$json"
echo "== whole package"
go test -tags testhooks -count=1 ./internal/dispatch/pmdoc/... 2>&1 | tee /work/moved/package.log
