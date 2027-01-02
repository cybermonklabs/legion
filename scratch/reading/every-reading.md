# Draft: which test stands for each reading path with the switch on (c-every-reading)
Post on the task's thread once the labels are built on the joined head. In each test the editor's copy comes from `editorsCopy(t)`: the stand-in in the ordinary label, the real code in `docs_editor_code_test`.

- A document is opened: TestOpeningAnUneditedDocumentWritesNoBlocks, TestALoadOfAnOlderWritersTextServesWhatItServesToday, TestADocumentWithChangesAfterItsVersionWritesOnlyThose, TestABlockInAListIsFoundAfterARestart
- A page's change: TestAPagesChangeGivesTheCodecItsPartsOnly, TestACommitSaysWhetherTheContentChanged, TestAReaderWhoLeavesEndsNoOthersRead, TestAReaderAndASettlementEndWhileSomebodyTypes
- The saving: TestTurningTheSwitchMakesNoVersion, TestAnEditAfterTheSwitchMakesOneVersionWithTheNewWriter, TestTheCloseOfAnIssueWritesTheChangedBlockOnly, TestTheSavedTextIsTheWholeDocumentsText, TestATextInBothSpellingsCostsNothing, TestASettlementWithoutAnAnswerStoresNothing, TestALimitThatPassesLeavesNoVersionOwed
- Old versions: TestAnOlderVersionsTextComesBackByteForByte, TestStoredTextReadReadsTheRoomForAVersionOfAnotherRendererVersion, TestAVersionWithoutAnAnswerIsReadAgain
- An approval carries: TestAnApprovalCarriesOverTheOtherWritersSpelling, TestACodecWithoutAnAnswerLeavesAnApprovalAndItsVersionAlone, TestATextInBothSpellingsIsTheSameDocument
- Questions (implementer-11): TestAQuestionsWordsGoThroughTheCodec, TestAQuestionThatReadsBackWithTheSameWordsIsTaken, TestADecidedWordingWithoutAnAnswerIsPutBackLater, TestACopiedQuestionGetsItsOwnIDInTheVersion
- Quotes (implementer-11): TestAQuoteFindsTheSamePlaceWithEitherCopy, TestAQuoteIsSoughtInTheDocumentAsItStandsAfterTheReading, TestAQuoteThatNobodyReadIsNotRefusedAsNotFound
- Still to name: the checks (reading-checks), the size limit (edits-rules, judgeStored), the refusals (reading-refusals), one test for each form of the answer about code (R3), among them a reference on an indented line under a table.
- At the join: change the tests of reading-stored and reading-words in package docs from doctexttest.Respelled() to editorsCopy(t) where their text has one spelling for each copy.
