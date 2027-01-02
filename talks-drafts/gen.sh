set -x; A=/work/art; mkdir -p $A; cd packages/envoy
(go build ./... 2>&1; echo "build exit $?") | tee $A/build.txt | tail -60
(go vet -tags testhooks ./... 2>&1; echo "vet exit $?") | tee $A/vet.txt | tail -80
(go vet -tags 'twobuild testhooks upkeepbuild' ./cmd/dispatch 2>&1; echo "vet twobuild exit $?") | tee $A/vet2.txt | tail -20
(go generate ./internal/dispatch/store 2>&1; echo "generate exit $?") | tee $A/generate.txt | tail -20
(go run -tags testhooks ./cmd/dispatch openapi 2>&1; echo "openapi exit $?") | tee $A/openapi.txt | tail -20
(go run ./cmd/architecture-check ../../.dispatch/architecture 2>&1; echo "architecture exit $?") | tail -20
(go test -tags testhooks -count=1 ./checks/... 2>&1; echo "checks exit $?") | tee $A/checks.txt | tail -60
cd ../..; git add -A packages; git diff --cached --stat | tail -40; git diff --cached > $A/gen.patch; wc -c $A/gen.patch
grep -q 'vet exit 0' $A/vet.txt
