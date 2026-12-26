"""The groups of //packages/envoy/loadtest/envoyload's tests that its parts run apart.

Each runnable target is small, with a short timeout, and shares one test binary with the others.
envoyload_test runs every case no group names.
POSTGRES_GROUPS separates the cases that run a real Dispatch process.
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
    [
        "TestBuildScheduleResolvesFeasibleProfilesAndRefusesInfeasibleOnes",
    ],
]

POSTGRES_GROUPS = [
    [
        "TestCausalProfileTransitionReclaimsMovedRolesWithoutRestartingSharedSessions",
        "TestCausalProfileTransitionAllowsAnOwnedRoleDrop",
        "TestCausalProfileTransitionPreservesLossAtItsOriginalComparisonCut",
    ],
    [
        "TestCausalProfileTransitionRejectsARealSupersededRelease",
        "TestCausalProfileTransitionRejectsRemovalWithoutVacancy",
        "TestCausalProfileFinalStepPreservesInitialRolesForFinalHooks",
    ],
]
