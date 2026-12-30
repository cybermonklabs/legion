"""The groups in which the tests of :gotests_test run apart, each in a target of its own.

They are divided by what they are about and by what they start. Each group takes less than a minute on 4 processors with the
directory that one start of this program makes for all (warm_test.go), and with -test.parallel=4: a runner of tests can say
that it has more processors than a target gets. TestEachTestStandsInOneGroup fails where a test stands in none.
"""

# The groups whose tests start the engine with its recorder (--watch), which traces each process of a test. They need the
# right to do that and INCREMENTAL_ENGINE. The tests of the others start the go command and the plug-in at most.
WATCHING = [
    "c_compiler",
    "c_compiler_fails",
    "c_files",
    "c_in_a_test",
    "go_results",
    "go_cache",
    "edits",
    "files",
    "other_tests",
    "names",
    "modules",
    "own_binary",
    "start",
    "seen",
    "one_millisecond",
    "runs",
    "unrecorded",
]

GROUPS = {
    # What the plug-in answers, and what an answer rests on.
    "answers": [
        "TestATestThatAsksWhereACallStandsRestsOnThatPlaceAlone",
        "TestOnlyATestThatCanSeeTheProcessorsOfTheMachineAsksForThem",
        "TestAPlaceThatAPackageAskedForAsItStarted",
        "TestWithAGoThatIsNotKnownNoTestIsKept",
        "TestWithOneLineOfTheRuntimeChangedNoTestIsKept",
        "TestEachFileOfTheRuntimeThatUsesTheProcessorsOfTheMachineIsKnown",
        "TestEachWayToAskTheRuntimeIsTold",
        "TestTheGoThatTheModuleNamesGetsTheChangedRuntime",
        "TestTheAnalysisRestsOnTheFilesThatItLeftOut",
        "TestACompilerThatFailedOnceIsAskedAgain",
        "TestWhichDeclarationsStandAtAPlace",
        "TestAModuleThatReadsTheEntryOfAFrameIsFound",
        "TestWithTrimmedPathsAPlaceIsFoundToo",
        "TestTheAnalysisNamesEachPlaceWhereAWorkspaceIsLookedFor",
        "TestALongLivedPluginReadsTheTreeAgain",
        "TestAllAnswersOfOneRequestAreOfOneLook",
        "TestAnEditDuringTheAnalysisIsSeenByTheNextRequest",
        "TestAnEditWhileTheBinaryIsBuiltLeavesNoCompleteRecord",
        "TestTheVersionChangesWithWhatMakesARecord",
        "TestAnAnalysisThatSearchedTheRepositoryRestsOnItsNames",
        "TestTheNamesOfARepositoryRestOnWhatGitReads",
        "TestASettingOfGoMayBeEmpty",
        "TestAskingGitForTheStateOfTheTreeIsNoEdit",
        "TestTheListHasTheTestsThatTheAnalysisFinds",
        "TestTheListHasEachPackageThatTheGoCommandRefuses",
        "TestTheListOfPackagesAsksGitNothing",
        "TestPackagesAreLookedAtBesideEachOther",
        "TestABuildThatBeganBeforeAnEditIsNotTaken",
    ],
    # Which changes of the sources the plug-in tells apart.
    "changes": [
        "TestTheDigestOfABinaryChangesWithItsBytes",
        "TestEachVariableInAKeyOfTheGoCommandIsASetting",
        "TestAnEditThatChangesNoFunctionThatRanStillRunsTheTest",
        "TestDoubtControlAValueVariableThatAMethodFillsIsSeen",
        "TestTestsThatDoNotChangeEachOtherAreKeptWithWhatTheyShare",
        "TestATestThatIsGivenAValueThatAMethodMadeDependsOnWhatMadeIt",
    ],
    # How the plug-in runs the processes of the tests, and what it says of their ends.
    "processes": [
        "TestTheTestsOfAPackageRunInTheOrderOfGoTest",
        "TestAsManyTestsOfAPackageRunAtOnceAsWithGoTest",
        "TestTwoRequestsForOnePackageKeepItsOrder",
        "TestAProgramThatHoldsTheOutputAsLongAsGoTestAllowsFailsNoTest",
        "TestDoubtAProgramThatATestLeavesRunning",
        "TestATestThatEndsItsProcessLeavesTheOthersAsTheyAre",
        "TestATestThatEndsTheProcessLeavesTheOthersToRunAgain",
        "TestATestThatEndsItsProcessIsSaidWithHowItEnded",
        "TestATestIsHeardHoweverLateItsOutputIsTaken",
        "TestTheBinaryStaysUntilTheEngineHasSaidItsLastWord",
        "TestABinaryGoesOnceTheEngineHasTakenTheEndOfEachRunFromIt",
        "TestATestEndsWithThePluginThatStartedIt",
        "TestTheTestsEndWhereTheInputEnds",
        "TestTwoProcessesOfOneTestHaveTwoHomes",
        "TestTheStartAfterAKilledRunTakesAwayWhatItLeft",
        "TestAGoCommandLeavesNothingRunning",
    ],
    # What the plug-in finds out of the go command and of the C compiler, and the words of go test.
    "go_command": [
        "TestWhatAGoCommandDoesInItsCacheIsFoundOut",
        "TestTheGoCommandIsKnownByWhatItIs",
        "TestTheWarmDirectorySparesWork",
        "TestEachTestStandsInOneGroup",
        "TestACompilerIsKnownByAllThatItRunsAndReads",
        "TestACompilerThatIsAScriptHasNoDigest",
        "TestOnlyWhereTheCacheCanHoldAnObjectOfAnotherCompilerIsCCompiledAgain",
        "TestATestIsNotKeptWhereCodeOfCRunsBeforeGo",
        "TestWhatRunsInAProgramBeforeGo",
        "TestDoubtAFailureUnderANameThatAlsoPasses",
        "TestDoubtWhatTestMainSaysAfterTheTests",
        "TestAPassInAProcessThatEndedWithAnErrorIsNotKept",
        "TestAFailureStaysUnderANameThatPassesLaterInASharedProcess",
        "TestTheOutputOfATestIsAsGoTestPrintsIt",
        "TestWhatAProcessSaidIsReadHoweverLate",
        "TestTheLogForGoTestIsThatOfThePlainBinary",
        "TestTheVariablesOfTheHooksPackageSayNothingToItsCopy",
        "TestAnEditThatIsTakenBackWhileABinaryIsPreparedIsRefused",
        "TestTheNameInAMarkIsWrittenAsTheRecorderReadsIt",
    ],
    # Another C compiler of the same name.
    "c_compiler": [
        "TestDoubtAnotherCompilerBehindTheSameName",
        "TestAnotherCompilerOfTheSameVersionRunsTheTest",
        "TestAScriptAsTheCompilerMakesEachTestRunAndIsNamed",
    ],
    # A C compiler that fails, or was not there.
    "c_compiler_fails": [
        "TestDoubtACompilerOfGosOwnPackagesThatFails",
        "TestDoubtACompilerThatComes",
    ],
    # What a C compiler reads outside of the module.
    "c_files": [
        "TestAnotherHeaderOutsideTheModuleRunsTheTest",
        "TestDoubtALibraryThatIsFoundFirst",
        "TestInAnotherCheckoutATestWithCInItsBinaryRuns",
    ],
    # A test with code of C in its binary.
    "c_in_a_test": [
        "TestACompilerThatIsAnotherOneOnlyWhileTheTestIsBuilt",
        "TestDoubtACodeOfCThatCountsTheProcessors",
        "TestOnlyABinaryWithCodeOfCAsksForTheProcessorsOfTheMachine",
    ],
    # A test that starts go test, which takes results from its cache.
    "go_results": [
        "TestAResultThatGoTestTakesFromItsCacheCounts",
    ],
    # A test that starts the go command, and the cache of that.
    "go_cache": [
        "TestAGoTestInANewDirectoryIsKeptUntilSomebodyClearsTheResults",
        "TestTheCacheCountsWhereTheGoCommandLooksElsewhere",
        "TestTheBuildCacheIsAnInputOnlyOfWhatIsNotTheGoCommand",
        "TestATestThatStartsTheGoCommandIsKept",
        "TestNoGoCommandLeavesAFileOfTheCacheInARecord",
    ],
    # Which tests an edit runs.
    "edits": [
        "TestDoubtTheseEditsAreSeen",
        "TestAnEditRunsTheTestsThatUsedWhatItChanged",
        "TestTheEngineAsksAgainWhereSomethingBehindAnAnswerChanged",
    ],
    # A file that a test reads, whatever way leads to it.
    "files": [
        "TestDoubtAWholePathIntoAnotherCheckout",
        "TestDoubtAFileThatMayNoLongerBeWritten",
        "TestDoubtADirectoryThatMayNoLongerBeListed",
        "TestDoubtAFileThatIsMissingForAnotherReason",
        "TestAFileReachedByAnotherWayThanItsName",
        "TestDoubtALinkThatBecomesAFile",
    ],
    # What another test of the package did.
    "other_tests": [
        "TestDoubtAFileThatAnotherTestReadForThisOne",
        "TestDoubtAVariableThatAnotherTestReadForThisOne",
        "TestDoubtAValueThatSyncOnceValueKeeps",
        "TestDoubtAPointerVariableThatAMethodFills",
        "TestDoubtAValueThatAnotherTestHandsToAPointerVariable",
        "TestDoubtASwitchThatAnotherTestTurnsOn",
        "TestDoubtASwitchThatAnotherTestStartsToTurnOn",
        "TestDoubtAValueHandedToAFunctionInAVariable",
        "TestDoubtTheEnvironmentThatAnotherTestSets",
        "TestDoubtAStateOfTheStandardLibraryThatAnotherTestSets",
        "TestDoubtTheDirectoryThatAnotherTestChangesTo",
        "TestDoubtATemporaryFileThatAnotherTestWrites",
        "TestDoubtAWorkerThatAPausedTestStarted",
    ],
    # What stands behind a name: another test, an example, a type, a function of the runtime, a variable.
    "names": [
        "TestDoubtTwoPackagesOfABinaryWithATestOfOneName",
        "TestDoubtANewTestOfANameThatIsKept",
        "TestDoubtATestMainThatRunsTheTestsTwice",
        "TestDoubtANewTestMain",
        "TestDoubtATypeWhoseLengthIsThatOfAVariable",
        "TestDoubtAnExampleThatRunsAFunctionWithNoMark",
        "TestDoubtAnotherFunctionOfTheRuntimeBehindAName",
        "TestAFourthFunctionOfTheRuntimeBehindANameKeepsNoTest",
        "TestDoubtAVariableThatAModuleReadsAsItStarts",
    ],
    # Modules, workspaces, packages and checkouts.
    "modules": [
        "TestDoubtAFileThatAnEmbedPatternFindsInAnotherDirectory",
        "TestDoubtAModuleThatBeginsBetweenAPackageAndItsRoot",
        "TestDoubtTheToolchainLineOfTheModule",
        "TestDoubtAVariableThatTheStandardLibraryReadsOnce",
        "TestDoubtAPackageThatIsInAnotherDirectory",
        "TestTheEngineAsksAgainWhereAnotherModuleOfTheWorkspaceChanged",
        "TestTheEngineAsksAgainWhereTheGoCommandReadsOtherSettings",
        "TestInAnotherCheckoutOnlyATestRunsThatUsesAWholePath",
        "TestInAnotherCheckoutEachTestRunsThatCanKnowWhereItIs",
    ],
    # A test that uses its own binary, and a binary that somebody else built.
    "own_binary": [
        "TestDoubtATestThatStartsItsOwnBinary",
        "TestDoubtATestBinaryThatStartsItselfAgainInPlace",
        "TestDoubtATestThatReadsItsOwnBinary",
        "TestATestThatUsesItsOwnBinaryIsKeptUntilTheBinaryIsAnotherOne",
        "TestTestsThatUseTheirOwnBinaryAreKeptHoweverManyPackagesThereAre",
        "TestAPreparedBinaryKeepsAndRunsWithNoGoCommand",
        "TestAPreparedBinaryRunsTheTestsThatAreNamed",
        "TestAPreparedTestThatEndsTheProcessWithNoughtFails",
        "TestTheWrongFilesOfAPreparedBinaryAreRefused",
        "TestDoubtAPreparedBinaryInAnotherDirectory",
        "TestATestWhoseBinaryAnotherTestReplacedIsNotKept",
    ],
    # In what a test starts: its directory, its variables, its limits, its terminal, its container.
    "start": [
        "TestARecordNamesAFileOfTheContainerHoweverATestReadIt",
        "TestATestThatRunsForSecondsUsesNoFileOfTheContainer",
        "TestARecordNamesTheCountOfProcessorsAndNotTheContainer",
        "TestARecordNamesTheContainerWhereAPackageReadItAtTheStart",
        "TestDoubtAFileThatOnlyTheCompilerRefuses",
        "TestAFlagOfTheTestsInGOFLAGSIsRefused",
        "TestATestIsStartedAsGoTestStartsItButForWhatTheReadmeNames",
        "TestDoubtAnotherLimit",
        "TestAVariableThatIsNewlyGivenBuildsAnotherBinary",
        "TestAGivenVariableCountsHoweverATestReadsIt",
        "TestATestStartsInTheDirectoryOfItsPackage",
        "TestWhatRanWithoutATerminalHoldsAtOne",
        "TestATestThatOpensTheTerminalItselfHoldsOnlyWhereItIsTheSame",
    ],
    # What the recorder sees of a test, and what it makes of it.
    "seen": [
        "TestTheEngineSeesWhatNoLoggerOfGoTells",
        "TestARefusedStartOfAProgramCountsByWhyItWasRefused",
        "TestARunThatIsNotWatchedUsesTheRecordsOfWatchedOnes",
        "TestAWatchedProcessOfManyTestsSharesWhatItUsed",
        "TestATestThatOpensAPipeIsNotKept",
        "TestATestThatAsksForFreeSpaceIsNotKept",
        "TestAPathThroughALinkNamesTheFileThatWasRead",
        "TestAValueThatIsMadeOnceCountsForEachTestThatIsGivenIt",
        "TestATestThatResolvesItsTemporaryDirectoryIsKept",
        "TestATestThatListsWhatIsAboveItsTemporaryDirectoryIsKept",
        "TestATestThatSkipsItselfIsKeptUntilWhatMadeItSkipChanges",
        "TestWhatAnOrphanUsesCountsForTheTestThatStartedIt",
    ],
    # Two runs of one test that ended in the same millisecond.
    "one_millisecond": [
        "TestAnEditOfWhatOneOfTwoRunsOfOneMillisecondUsedRunsTheTest",
    ],
    # Several runs of one test, and runs beside each other.
    "runs": [
        "TestATestThatTookAnotherWayRunsForAnEditOfTheOther",
        "TestAnEditThatIsTakenBackKeepsTheTests",
        "TestAnEditThatIsTakenBackWhileTheTestIsBuilt",
        "TestATestWhoseProcessSaidItsNumberIsKept",
        "TestAsManyPackagesRunBesideEachOtherAsTheUserSays",
    ],
    # Runs that nobody records, and what an earlier record says of them.
    "unrecorded": [
        "TestWhatNobodyRecordsRunsInOneProcessForEachPackage",
        "TestATestThatPassesBecauseOfItsNeighbourIsNotKept",
        "TestWhatARecordHoldsIsKeptOnceAnEditIsTakenBack",
        "TestAFailureWithTheSameContentTakesTheEarlierPassAway",
        "TestWithoutARecordNothingIsAnalysed",
        "TestAPackageThatDoesNotBuildFailsAlone",
        "TestNoTestIsKeptWhereNobodyKnowsWhatIsInTheBinary",
    ],
}
