#!/bin/bash
# The short round: compiles, runs the unit tests, and a few random uploads and stretches with the editor's code.
cd "$(dirname "$0")/../../../.." || exit 1
bash internal/dispatch/docupload/scratch_engine/bundle.sh || exit 1
export ENGINE_DIR="$PWD/internal/dispatch/docupload/scratch_engine"
echo "== q vet"; go vet ./internal/dispatch/{blockcut,docupload,textparts} 2>&1 | head -30; go vet -tags testhooks ./internal/dispatch/docs 2>&1 | head -30
echo "== q blockcut"; go test ./internal/dispatch/blockcut ./internal/dispatch/textparts ./internal/dispatch/uploadtest 2>&1 | grep -v ANSWERS | cut -c1-1200 | head -c 20000
go test -c -o /tmp/docupload.quick ./internal/dispatch/docupload || exit 1
cd internal/dispatch/docupload || exit 1
echo "== q docupload"; /tmp/docupload.quick -test.timeout 2m -test.run 'TestAn|TestReach|TestAChange|TestChanged|TestHeld|TestAPart|TestAValue|TestWhat|TestBlocks|TestTwo' 2>&1 | cut -c1-1200 | head -c 20000
echo "== q only go"; /tmp/docupload.quick -test.timeout 3m -test.v -test.run TestOnlyGoTakes -engine 2>&1 | cut -c1-900 | head -c 24000; echo
for codec in "" -engine; do echo "== q left open $codec"; /tmp/docupload.quick -test.timeout 4m -test.v -test.run TestValuesLeftOpen $codec 2>&1 | grep -a -v '^refused\|written alone\|^ *\[{ID' | cut -c1-900 | head -c 12000; echo; done
for test in TestGeneratedLargeBlocks TestGeneratedLists TestGeneratedSpellings TestGeneratedUploads; do
  echo "== q $test"; /tmp/docupload.quick -test.timeout 3m -test.v -test.run $test -engine -pairs "${QUICK_PAIRS:-150}" > /tmp/quick 2>&1; grep -a '^refused' /tmp/quick | cut -c1-500 | head -8; grep -a -v '^refused\|written alone\|^ *\[{ID' /tmp/quick | cut -c1-1500 | head -c 9000; echo
done
cd ../../..
echo "== q docs"; go test -tags testhooks ./internal/dispatch/docs -run "TestAnUploadLeavesAComment|TestTheGoCopyCounts|TestAnUploadFollowsAComment" 2>&1 | grep -v " INFO \| WARN \|storetest: \|testdb: " | cut -c1-900 | head -c 16000
sed -i 's/^\(\t\tcodec: *\)deps.Text,/\1scratchCodec(deps.Text),/' internal/dispatch/docs/service.go; sed -i 's/editorsCode()}/scratchCodec(doctext.Go())}/' internal/dispatch/docs/upload_marks_test.go
echo "== q docs as the editor"; DOCS_AS_EDITOR=1 go test -tags testhooks ./internal/dispatch/docs -run "TestAnUploadLeavesAComment|TestAnUploadFollowsAComment" 2>&1 | grep -v " INFO \| WARN \|storetest: \|testdb: " | cut -c1-900 | head -c 16000
git checkout -q internal/dispatch/docs
cd "$(git rev-parse --show-toplevel)/packages/proof-editor" || exit 1
echo "== q stretch"; bun run typecheck 2>&1 | tail -20
bunx biome check --diagnostic-level=warn --max-diagnostics=none src/stretch.ts src/upload-stretches.ts tests/stretch.test.ts src/server-writing.ts tests/server-writing.test.ts src/engine-host.ts tests/engine-piece.test.ts tests/engine-host.test.ts 2>&1 | tail -30
echo "== q writing"; bun test tests/engine-piece.test.ts tests/engine-host.test.ts tests/engine-bundle.test.ts tests/server-writing.test.ts tests/server-text.test.ts tests/server-refusals.test.ts 2>&1 | grep -v "^(pass)" | cut -c1-600 | head -c 15000
echo "== q stretches"
sed -i 's/^const ROUNDS = .*/const ROUNDS = Number(process.env.STRETCH_ROUNDS ?? 60);/; s/generator(20270102)/generator(Number(process.env.STRETCH_SEED ?? 1))/' tests/stretch.test.ts
for seed in 11 12 13; do STRETCH_SEED=$seed STRETCH_ROUNDS=800 bun test --timeout 300000 tests/stretch.test.ts > /tmp/quick.$seed 2>&1 & done; wait
for seed in 11 12 13; do cut -c1-900 /tmp/quick.$seed | grep -v '^$\|^(pass) a stretch\|^} \[\|^  [a-z]*: ' | head -60; done
