#!/bin/bash
# Runs the tests of an upload's parts, with the Go copy and with the editor's code.
cd "$(dirname "$0")/../../../.." || exit 1
here=internal/dispatch/docupload/scratch_engine
[ "$(cat $here/what)" = limits.sh ] && exec bash $here/limits.sh
bash $here/bundle.sh || exit 1
cat > /tmp/stretch.sh <<'S'
cd packages/proof-editor && echo "== stretch" && bun run typecheck 2>&1 | tail -20
bunx biome check --diagnostic-level=warn --max-diagnostics=none src/stretch.ts src/upload-stretches.ts src/engine-bundle.ts tests/stretch.test.ts 2>&1 | tail -30
sed -i 's/^const ROUNDS = .*/const ROUNDS = Number(process.env.STRETCH_ROUNDS ?? 60);/; s/generator(20270102)/generator(Number(process.env.STRETCH_SEED ?? 1))/' tests/stretch.test.ts
for seed in 1 2 3; do STRETCH_SEED=$seed STRETCH_ROUNDS=1500 bun test --timeout 900000 tests/stretch.test.ts > /tmp/stretch.$seed 2>&1 & done; wait
for seed in 1 2 3; do cut -c1-900 /tmp/stretch.$seed | grep -v '^$\|^(pass) a stretch' | head -60; done
S
(cd "$(git rev-parse --show-toplevel)" && bash /tmp/stretch.sh) > /tmp/stretch.log 2>&1 &
export ENGINE_DIR="$PWD/internal/dispatch/docupload/scratch_engine"
go vet ./internal/dispatch/{blockcut,doctext,docupload,textparts,uploadtest,pmdoc,pagedread,editortexts} || exit 1
go vet -tags testhooks ./cmd/dispatch ./internal/dispatch/api/documents ./internal/dispatch/api/issues/issuekit ./internal/dispatch/docs ./internal/dispatch/store 2>&1 | head -40
go test ./internal/dispatch/{blockcut,textparts} 2>&1 | cut -c1-900 | head -c 9000
go test ./internal/dispatch/uploadtest 2>&1 | cut -c1-900 | grep -v '^ *uploads_test.go.*knowing' | head -c 30000
go test -c -o /tmp/docupload.test ./internal/dispatch/docupload || exit 1
go test ./internal/dispatch/doctext/... ./internal/dispatch/pmdoc -run "Piece|Codec|WithInline|BlockJSON|GoCopy|Go|Splice|Parts|Assembl|Layout|Written" 2>&1 | cut -c1-600 | head -c 9000
cd internal/dispatch/docupload || exit 1
echo "== table and inside"; /tmp/docupload.test -test.timeout 2m -test.run 'TestAnUpload|TestReach|TestAnItem|TestAChange|TestChanged|TestHeld|TestAPart|TestWhat|TestBlocks|TestTwo' 2>&1 | cut -c1-1200 | head -c 30000
echo "== spelled, go"; /tmp/docupload.test -test.timeout 8m -test.v -test.run TestGeneratedSpellings -pairs "${PAIRS:-3000}" 2>&1 | cut -c1-1500 | head -c 20000
echo "== spelled, engine"; /tmp/docupload.test -test.timeout 8m -test.v -test.run TestGeneratedSpellings -engine -pairs 500 2>&1 | grep -v 'written alone\|^ *\[{ID' | cut -c1-1500 | head -c 20000
echo "== lists, go"; /tmp/docupload.test -test.timeout 8m -test.v -test.run TestGeneratedLists -pairs "${PAIRS:-4000}" 2>&1 | cut -c1-1500 | head -c 20000
echo "== lists, engine"; /tmp/docupload.test -test.timeout 8m -test.v -test.run TestGeneratedLists -engine -pairs 1500 2>&1 | grep -v 'written alone\|^ *\[{ID' | cut -c1-1500 | head -c 20000
echo "== texts"; (cd ../../.. && go test ./internal/dispatch/editortexts ./internal/dispatch/pagedread 2>&1 | grep -v " INFO " | cut -c1-900 | head -c 9000; go test -tags testhooks ./cmd/dispatch -run "KeepEditorTexts|KeepsNoTexts|Subcommand" 2>&1 | grep -v " INFO " | cut -c1-900 | head -c 9000)
echo "== generated, go"; /tmp/docupload.test -test.timeout 8m -test.v -test.run TestGeneratedUploads -pairs "${PAIRS:-3000}" 2>&1 | cut -c1-1500 | head -c 20000
echo "== generated, engine"; /tmp/docupload.test -test.timeout 8m -test.v -test.run TestGeneratedUploads -engine -pairs "${ENGINE_PAIRS:-1500}" 2>&1 | grep -v 'written alone\|^ *\[{ID' | cut -c1-1500 | head -c 30000
(cd ../../.. && go test -tags testhooks ./internal/dispatch/docs -run "TestAnUploadIsReadAlikeByItsParts" 2>&1 | cut -c1-900 | head -c 20000)
echo "== kept"; (cd ../../.. && go test -tags testhooks ./internal/dispatch/docs -run "TestAnUploadKeepsWhich|TestAnUploadIsReadBefore|TestAnUploadDoesNotRead|TestTheGoCopyCounts|TestANewText" 2>&1 | grep -v " INFO \| WARN " | cut -c1-900 | head -c 9000)
(cd ../../.. && go test ./internal/dispatch/store ./internal/dispatch/store/migrations/... -run "Table|Migration|RowSecurity|Busy|Grant" 2>&1 | grep -v " INFO " | cut -c1-900 | head -c 9000)
echo "== docs, go"; (cd ../../.. && go test -tags testhooks ./internal/dispatch/docs -run "Upload|Replace|WholeText" 2>&1 | grep -v " INFO \| WARN " | grep -A6 -e '--- FAIL' -e '^ok' -e '^FAIL' -e panic | cut -c1-900 | head -c 20000)
(cd ../../.. && sed -i 's/^\treading, err := docupload.Read(/\twas = scratchProved(was)\n&/' internal/dispatch/docs/uploaded_parts.go && grep -c scratchProved internal/dispatch/docs/uploaded_parts.go)
echo "== docs as the editor"; sed -i 's/^\(\t\tcodec: *\)deps.Text,/\1scratchCodec(deps.Text),/' internal/dispatch/docs/service.go 2>/dev/null || sed -i 's/^\(\t\tcodec: *\)deps.Text,/\1scratchCodec(deps.Text),/' ../docs/service.go
(cd ../../.. && DOCS_AS_EDITOR=1 go test -tags testhooks ./internal/dispatch/docs -run "Upload|Replace|WholeText" -skip TestAnUploadBesideASizedTasksCopyGivesTheCopyAnIDOfItsOwn 2>&1 | grep -v " INFO " | grep -A6 -e '--- FAIL' -e '^ok' -e '^FAIL' -e panic | cut -c1-900 | head -c 40000)
echo "== store"; (cd ../../.. && go test -tags testhooks ./internal/dispatch/docs -run "TestAnUploadLeavesTheSameWithTheEditorsCode" 2>&1 | grep -v " INFO " | cut -c1-1500 | head -c 30000)
echo "== api"; (cd ../../.. && go test -tags testhooks ./internal/dispatch/api/tests/documents ./internal/dispatch/api/tests/artifacts ./internal/dispatch/api/tests/issues -run "Upload|Artifact|CreateIssue|IssueCreate" 2>&1 | grep -v " INFO \| WARN " | grep -A6 -e '--- FAIL' -e '^ok' -e '^FAIL' -e panic -e '^#' | cut -c1-900 | head -c 20000)
echo "== large, go"; /tmp/docupload.test -test.timeout 8m -test.v -test.run TestGeneratedLargeBlocks -pairs "${PAIRS:-1000}" 2>&1 | head -c 20000
echo "== large, engine"; /tmp/docupload.test -test.timeout 8m -test.v -test.run TestGeneratedLargeBlocks -engine -pairs "${ENGINE_PAIRS:-600}" > /tmp/large 2>&1; grep '^refused' /tmp/large | cut -c1-700 | head -12; grep -v '^refused' /tmp/large | head -c 40000
wait; cat /tmp/stretch.log
