# Draft: which test stands for each reading path with the switch on (c-every-reading)
Post on the task's thread once the labels are built on the joined head. In each test the editor's copy comes from `editorsCopy(t)`: the stand-in in the ordinary label, the real code in `docs_editor_code_test`.

- A document is opened: TestOpeningAnUneditedDocumentWritesNoBlocks, TestALoadOfAnOlderWritersTextServesWhatItServesToday, TestADocumentWithChangesAfterItsVersionWritesOnlyThose, TestABlockInAListIsFoundAfterARestart
- A page's change: TestAPagesChangeGivesTheCodecItsPartsOnly, TestACommitSaysWhetherTheContentChanged, TestAReaderWhoLeavesEndsNoOthersRead, TestAReaderAndASettlementEndWhileSomebodyTypes
- The saving: TestTurningTheSwitchMakesNoVersion, TestAnEditAfterTheSwitchMakesOneVersionWithTheNewWriter, TestTheCloseOfAnIssueWritesTheChangedBlockOnly, TestTheSavedTextIsTheWholeDocumentsText, TestATextInBothSpellingsCostsNothing, TestASettlementWithoutAnAnswerStoresNothing, TestALimitThatPassesLeavesNoVersionOwed
- Old versions: TestAnOlderVersionsTextComesBackByteForByte, TestStoredTextReadReadsTheRoomForAVersionOfAnotherRendererVersion, TestAVersionWithoutAnAnswerIsReadAgain
- An approval carries: TestAnApprovalCarriesOverTheOtherWritersSpelling, TestACodecWithoutAnAnswerLeavesAnApprovalAndItsVersionAlone, TestATextInBothSpellingsIsTheSameDocument
- Questions (implementer-11): TestAQuestionsWordsGoThroughTheCodec, TestAQuestionThatReadsBackWithTheSameWordsIsTaken, TestADecidedWordingWithoutAnAnswerIsPutBackLater, TestACopiedQuestionGetsItsOwnIDInTheVersion
- Quotes (implementer-11): TestAQuoteFindsTheSamePlaceWithEitherCopy, TestAQuoteIsSoughtInTheDocumentAsItStandsAfterTheReading, TestAQuoteThatNobodyReadIsNotRefusedAsNotFound
- A reference in code, one row for each form of R3: TestTheEditorChangesTheAnswerAboutCodeInEachNamedForm (package doctext/compare, both real copies; the first row is the indented line under a table)
- Checks (implementer-11, reading-checks): TestTheWordsOfACheckDoNotDependOnItsSpelling, TestAJoinedApprovalHoldsWhenTheWriterChanges
- Still to name: a document with an indented line under a table whose reference makes no link in the index (package refs or docs, with the real code); the size limit (edits-rules, judgeStored); the refusals (reading-refusals, implementer-16: server-refusals.test.ts and the adapter's Go tests).
- At the join: change the tests of reading-stored and reading-words in package docs from doctexttest.Respelled() to editorsCopy(t) where their text has one spelling for each copy.
