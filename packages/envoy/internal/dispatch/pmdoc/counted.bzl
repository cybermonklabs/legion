"""The tests pmdoc_counted_test runs from pmdoc_counted_test_binary: the rows that count work
(countedRows in counted_work_test.go, each a runLinearRow) and the census of that binary against
this build. BUILD.bazel loads COUNTED for that part's -test.run and pmdoc_test's skip, and each
native leg that runs this package leaves them out (.github/scripts/go_legs.py --counted), since a
plain go test of one in a CI job fails (internal/countedtest)."""

COUNTED = [
    "TestBareURLShapesParseAndRenderLinearly",
    "TestDisplayBodyIsLinearInItsComments",
    "TestHeavyBodiesAtTheBlockCapAreStoredOrRefusedWithinTheirStepsAndBytesPerCharacter",
    "TestHeavyBodiesAtTheBlockCapParseInWorkProportionalToTheirLength",
    "TestHeavyBodiesAtTheBodyCapParseAndEncodeInWorkProportionalToTheirLength",
    "TestParseAndRenderAreLinearOnDelimiterAndOpenerHeavyText",
    "TestParseForWriteRefusesDeeplyNestedBareDirectivesQuickly",
    "TestParseIsLinearInATableOfEscapedPipes",
    "TestParseIsLinearInFootnoteReferences",
    "TestRenderIsLinearOnRunsFootnoteLabelsAndLineFeeds",
    "TestSearchSnippetIsLinearInItsSource",
    "TestTheCountedBuildReadsEveryTextAsThePlainBuild",
    "TestUnclosedRawHTMLShapesParseAndRenderLinearly",
    "TestUpdateIsLinearInTheBlockCount",
]
