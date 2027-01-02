#!/bin/bash
# Runs the tests of an upload's parts, with the Go copy and with the editor's code.
cd "$(dirname "$0")/../../../.." || exit 1
(cd ../.. && comm -23 <(git ls-files packages/envoy/internal/dispatch | sort) <(git ls-tree -r --name-only FETCH_HEAD packages/envoy/internal/dispatch | sort) | xargs -r rm -fv)
export ENGINE_DIR="$PWD/internal/dispatch/docupload/scratch_engine"
go vet ./internal/dispatch/{blockcut,doctext,docupload,textparts,uploadtest,pmdoc} || exit 1
go test ./internal/dispatch/{blockcut,textparts} 2>&1 | cut -c1-900 | head -c 9000
go test ./internal/dispatch/uploadtest 2>&1 | cut -c1-900 | grep -v '^ *uploads_test.go.*knowing' | head -c 30000
go test -c -o /tmp/docupload.test ./internal/dispatch/docupload || exit 1
go test ./internal/dispatch/doctext/... ./internal/dispatch/pmdoc -run "Piece|Codec|WithInline|BlockJSON|GoCopy|Go" 2>&1 | cut -c1-600 | head -c 9000
cd internal/dispatch/docupload || exit 1
echo "== table and inside"; /tmp/docupload.test -test.run 'TestAnUpload|TestAChange|TestChanged' 2>&1 | cut -c1-1200 | head -c 30000
echo "== generated, go"; /tmp/docupload.test -test.v -test.run TestGeneratedUploads -pairs "${PAIRS:-3000}" 2>&1 | cut -c1-1500 | head -c 20000
echo "== generated, engine"; /tmp/docupload.test -test.v -test.run TestGeneratedUploads -engine -pairs "${ENGINE_PAIRS:-1500}" 2>&1 | cut -c1-1500 | head -c 30000
(cd ../../.. && go vet -tags testhooks ./internal/dispatch/docs || echo "docs: vet failed")
(cd ../../.. && go test -tags testhooks ./internal/dispatch/docs -run "TestAnUploadIsReadAlikeByItsParts" 2>&1 | cut -c1-900 | head -c 20000)
echo "== large, go"; /tmp/docupload.test -test.v -test.run TestGeneratedLargeBlocks -pairs "${PAIRS:-1000}" 2>&1 | head -c 20000
echo "== large, engine"; /tmp/docupload.test -test.v -test.run TestGeneratedLargeBlocks -engine -pairs "${ENGINE_PAIRS:-600}" 2>&1 | head -c 40000
