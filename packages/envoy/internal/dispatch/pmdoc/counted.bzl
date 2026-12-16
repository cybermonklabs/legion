"""The tests pmdoc_counted_test runs from pmdoc_counted_test_binary. A data file, so the native legs
read the same list (.github/scripts/go_legs.py --counted)."""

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
