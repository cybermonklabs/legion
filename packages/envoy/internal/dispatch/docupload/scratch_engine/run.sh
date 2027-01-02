#!/bin/bash
# Runs the tests of an upload's parts, with the Go copy and with the editor's code.
cd "$(dirname "$0")/../../../.." || exit 1
here=internal/dispatch/docupload/scratch_engine
[ "$(cat $here/what)" = limits.sh ] && exec bash $here/limits.sh
(cd ../.. && comm -23 <(git ls-files packages/envoy/internal/dispatch | sort) <(git ls-tree -r --name-only FETCH_HEAD packages/envoy/internal/dispatch | sort) | xargs -r rm -fv)
cat > /tmp/stretch.sh <<'S'
cd "$1" || exit 1
head=$(git ls-remote https://github.com/cybermonklabs/legion refs/heads/infra-8402/uploads-stretch | cut -f1)
[ "$head" = "$(cat /tmp/stretch.head 2>/dev/null)" ] && exit 0
git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$head"
if [ -d /tmp/ts ]; then git -C /tmp/ts checkout -q -f "$head"; else git worktree add -q -f --detach /tmp/ts "$head"; fi
echo "== stretch $head"
cd /tmp/ts && { [ -d node_modules ] || /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -2; }
cd packages/proof-editor && bun run typecheck 2>&1 | tail -20
bunx biome check --write --diagnostic-level=warn --max-diagnostics=none src/stretch.ts src/upload-stretches.ts src/engine-bundle.ts tests/stretch.test.ts 2>&1 | tail -30; git diff; git checkout -q -f .
for seed in 1 2 3; do STRETCH_SEED=$seed STRETCH_ROUNDS=4000 bun test tests/stretch.test.ts > /tmp/stretch.$seed 2>&1 & done; wait
cut -c1-900 /tmp/stretch.[123] | grep -v '^$' | head -90
echo "$head" > /tmp/stretch.head
S
bash /tmp/stretch.sh "$(git rev-parse --show-toplevel)" > /tmp/stretch.log 2>&1 &
export ENGINE_DIR="$PWD/internal/dispatch/docupload/scratch_engine"
go vet ./internal/dispatch/{blockcut,doctext,docupload,textparts,uploadtest,pmdoc} || exit 1
go test ./internal/dispatch/{blockcut,textparts} 2>&1 | cut -c1-900 | head -c 9000
go test ./internal/dispatch/uploadtest 2>&1 | cut -c1-900 | grep -v '^ *uploads_test.go.*knowing' | head -c 30000
go test -c -o /tmp/docupload.test ./internal/dispatch/docupload || exit 1
go test ./internal/dispatch/doctext/... ./internal/dispatch/pmdoc -run "Piece|Codec|WithInline|BlockJSON|GoCopy|Go" 2>&1 | cut -c1-600 | head -c 9000
cd internal/dispatch/docupload || exit 1
echo "== table and inside"; /tmp/docupload.test -test.run 'TestAnUpload|TestAChange|TestChanged|TestHeld' 2>&1 | cut -c1-1200 | head -c 30000
echo "== generated, go"; /tmp/docupload.test -test.v -test.run TestGeneratedUploads -pairs "${PAIRS:-3000}" 2>&1 | cut -c1-1500 | head -c 20000
echo "== generated, engine"; /tmp/docupload.test -test.v -test.run TestGeneratedUploads -engine -pairs "${ENGINE_PAIRS:-1500}" 2>&1 | cut -c1-1500 | head -c 30000
(cd ../../.. && go vet -tags testhooks ./internal/dispatch/docs || echo "docs: vet failed")
(cd ../../.. && go test -tags testhooks ./internal/dispatch/docs -run "TestAnUploadIsReadAlikeByItsParts" 2>&1 | cut -c1-900 | head -c 20000)
echo "== docs, go"; (cd ../../.. && go test -tags testhooks ./internal/dispatch/docs -run "Upload|Replace|WholeText" 2>&1 | grep -v " INFO \| WARN " | grep -A6 -e '--- FAIL' -e '^ok' -e '^FAIL' -e panic | cut -c1-900 | head -c 20000)
(cd ../../.. && sed -i 's/^\treading, err := docupload.Read(/\twas = scratchProved(was)\n&/' internal/dispatch/docs/uploaded_parts.go && grep -c scratchProved internal/dispatch/docs/uploaded_parts.go)
echo "== docs as the editor"; sed -i 's/^\(\t\tcodec: *\)deps.Text,/\1scratchCodec(deps.Text),/' internal/dispatch/docs/service.go 2>/dev/null || sed -i 's/^\(\t\tcodec: *\)deps.Text,/\1scratchCodec(deps.Text),/' ../docs/service.go
(cd ../../.. && DOCS_AS_EDITOR=1 go test -tags testhooks ./internal/dispatch/docs -run "Upload|Replace|WholeText" -skip TestAnUploadBesideASizedTasksCopyGivesTheCopyAnIDOfItsOwn 2>&1 | grep -v " INFO " | grep -A6 -e '--- FAIL' -e '^ok' -e '^FAIL' -e panic | cut -c1-900 | head -c 40000)
echo "== store"; (cd ../../.. && go test -tags testhooks ./internal/dispatch/docs -run "TestAnUploadLeavesTheSameWithTheEditorsCode" 2>&1 | grep -v " INFO " | cut -c1-1500 | head -c 30000)
echo "== large, go"; /tmp/docupload.test -test.v -test.run TestGeneratedLargeBlocks -pairs "${PAIRS:-1000}" 2>&1 | head -c 20000
echo "== large, engine"; /tmp/docupload.test -test.v -test.run TestGeneratedLargeBlocks -engine -pairs "${ENGINE_PAIRS:-600}" > /tmp/large 2>&1; grep '^refused' /tmp/large | cut -c1-700 | head -12; grep -v '^refused' /tmp/large | head -c 40000
wait; echo "== stretch"; cat /tmp/stretch.log
