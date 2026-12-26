"""The groups of //packages/envoy/loadtest/envoyload's tests that its parts run apart.

Each runnable target is small, with a short timeout, and shares one test binary with the others.
envoyload_test runs every case no group names.
POSTGRES_GROUPS owns every case that needs PostgreSQL.
"""

GROUPS = [
    [
        "TestADeadlineCutDuringAStepsStartsNamesTheStep",
        "TestOnlyAnObservedRunGivesTheListenersObservationBuildItsControlAddress",
        "TestProfileRoleRequestsKeepTheirActualCoreAndStoredEffects",
        "TestProfileServicesBindRealIdentitiesAndReadOnlySyntheticReplicas",
        "TestProfileServicesDrainUsesStoredMetadataAndRetiresEachPhase",
        "TestRecordedPostgresSetupStartsNoStageOnceItsContextEnds",
    ],
    [
        "TestAuditIncludesRequestsMadeDuringCommonShutdown",
        "TestCountAtSendIsPlantedOnTheNormalRunPath",
        "TestHarnessControlsApplyBeforeTheHarnessBuild",
        "TestProfileWebhookRuntimeSlackScheduleRetainsOriginalBodies",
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
        "TestProfileServicesFreshListenerUsesSelectionCurrent",
        "TestProfileServicesPreparationFailureCleansOnlyOwnedConsumers",
        "TestProfileServicesRejectMissingOrMismatchedSourceWithoutFallback",
        "TestRecordedPostgresSetupOwnsItsChildren",
        "TestTheDriverPausesRealSessionRegistrationsAndResumesThem",
        "TestTheSamplerKeepsTheSchedulesOffsetsAndItsOwnCadence",
    ],
    [
        "TestAKeepAliveNamesTheSessionsCurrentTopics",
        "TestALoadRunThatHangsEndsFailedWithNoProgress",
        "TestALostAnswerAndAnExpiredStreamArePlantedThroughTheStep",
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
        "TestProfileWebhookRetryScheduleConservesStoresAndRejectsBrokenLinks",
        "TestProfileWebhookRuntimeSlackRefusesInvalidOriginals",
        "TestProfileWebhookRuntimeSlackWaitsOnlyForItsOriginal",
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
        "TestCaptureTheBrokersIntrospectionAnswers",
    ],
]
