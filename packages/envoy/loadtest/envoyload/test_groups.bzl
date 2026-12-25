"""The groups of //packages/envoy/loadtest/envoyload's tests that its parts run apart.

Each new runnable test must be small, with a short timeout, so the package's tests run in six
targets that share one test binary. Each group holds cases that took 1 s or more on a builds Job,
dealt into groups of about equal measured time. envoyload_test runs every case no group names,
so a new test runs there until a group takes it.
"""

GROUPS = [
    [
        "TestADeadlineCutDuringAStepsStartsNamesTheStep",
        "TestOnlyAnObservedRunGivesTheListenersObservationBuildItsControlAddress",
        "TestRecordedPostgresSetupStartsNoStageOnceItsContextEnds",
    ],
    [
        "TestAuditIncludesRequestsMadeDuringCommonShutdown",
        "TestCountAtSendIsPlantedOnTheNormalRunPath",
        "TestHarnessControlsApplyBeforeTheHarnessBuild",
        "TestSessionPluginsFollowEachScheduleSessionThroughCarryAndChurn",
        "TestTheDriverViewReadsTheGenerationsTheProbeAndTheirScrapes",
        "TestThePhaseWindowIsItsSchedulesWindow",
        "TestTheRecordCountsKeepAlivesApartFromTheOtherRegistrations",
        "TestTheRecordHoldsEachRoleSendWithItsPathCallerAndGeneration",
    ],
    [
        "TestARecordReadAfterTheCutKeepsTheAbandonedSessionsRecords",
        "TestASessionsOwnRegistrationNeverDoublesTheScheduledOnes",
        "TestDriverHooksRunOnceAtEachMomentInTheRunsOrder",
        "TestHarnessIdentitiesAttributeObserverAndAdminRequests",
        "TestIncompleteLoadRunPreservesNATSServerLogs",
        "TestLoadWorkloadRunsTheAuditRunAroundItsPrograms",
        "TestRecordedPostgresSetupOwnsItsChildren",
        "TestTheDriverPausesRealSessionRegistrationsAndResumesThem",
        "TestTheSamplerKeepsTheSchedulesOffsetsAndItsOwnCadence",
    ],
    [
        "TestAKeepAliveNamesTheSessionsCurrentTopics",
        "TestALoadRunThatHangsEndsFailedWithNoProgress",
        "TestAStepThatDropsAHeldRoleIsRefused",
        "TestBaselineBuildIsResolvedBeforeSubmission",
        "TestDropAfterStorageIsPlantedOnTheNormalRunPath",
        "TestNoCapturedFileNamesABucketOrAHost",
        "TestStoredThroughAnswersEveryMessageTheStreamHoldsInOrder",
        "TestTheAuthorizationFileGivesEachUserItsGrant",
        "TestTheLedgerSpansTheDriversRegistrationsStopsAndRoleClaims",
        "TestTheRunStartsTheProbeAndItsControlKillsAndStartsItsGenerations",
    ],
    [
        "TestAClusterPreparationThatFailsKeepsWhatItObserved",
        "TestAPlantedKillOfANATSServerIsNeitherAnOOMKillNorALostNode",
        "TestARefusedInitialRegistrationStartsNoWindow",
        "TestEachGenerationTheViewGivesReadsItsOwnProcessOutput",
        "TestLoadWorkloadReplaysTheStagedCorpus",
        "TestTheEdgeListenerServesTheWorkloadProject",
        "TestTheEvaluatorOfALoadRunLandsInItsRecord",
        "TestTheObserverConnectionStaysWithinTheObserverUsersGrant",
        "TestTheReaderCasesDriverIsGivenOnlyForAReaderCaseCheck",
    ],
]
