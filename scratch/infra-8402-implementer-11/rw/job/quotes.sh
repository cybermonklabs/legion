set -u
cd packages/envoy
D=./internal/dispatch
quiet() { grep -v "^go: downloading" | tail -${1:-60}; }
go vet -tags testhooks $D/docs $D/pmdoc $D/doctext/... 2>&1 | quiet; echo "vet exit ${PIPESTATUS[0]}"
go vet $D/docs $D/pmdoc 2>&1 | quiet; echo "plain vet exit ${PIPESTATUS[0]}"
echo "== quotes"
run='^(TestAQuoteFindsTheSamePlaceWithEitherCopy|TestAQuoteIsSoughtInTheDocumentAsItStandsAfterTheReading|TestAQuoteThatNobodyReadIsNotRefusedAsNotFound)$'
go test -tags testhooks -count=1 -v $D/docs -run "$run" 2>&1 | quiet 80
go test -tags testhooks -count=1 -v $D/pmdoc -run 'TestAFinderAsks' 2>&1 | quiet 30
go test -tags testhooks -count=1 $D/doctext/... 2>&1 | quiet
echo "== pmdoc"
go test -tags testhooks -count=1 $D/pmdoc 2>&1 | quiet
echo "== docs, marks"
go test -tags testhooks -count=1 $D/docs -run 'Mark|Quote|Anchor|Suggest|Preview|Comment|Margin|History|Accept' 2>&1 | quiet
echo "== conversations"
go test -tags testhooks -count=1 $D/api/tests/conversations 2>&1 | quiet
echo "== end"
