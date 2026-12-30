"""The store's tests of the request role and of the policy on issues."""

load("//bazel/go:defs.bzl", "anchored", "go_test_part")

REQUEST_ROLE_TESTS = [
    "TestARequestIsRefusedWhereItsRoleCannotBeTaken",
    "TestARequestWorksAsTheRequestRoleWhereTheDatabaseNamesNone",
    "TestARequestPoolOpensInTheQueryModeOfItsBatchesAlone",
    "TestARequestsBeginTakesItsBoundsAndNoModeFromItsSettings",
    "TestARequestsTransactionTakesItsStepsAsTheRequestRole",
    "TestAStatementUnderAViewerCostsOneRoundTrip",
    "TestAnOpenViewerSeesEveryProjectOnlyWhileNoneIsPrivate",
    "TestAnOwnersReadThatEndsATransactionIsNeverSent",
    "TestAViewersNameIsReadAsWrittenWhateverTheDatabaseQuotes",
    "TestAReadOfWhetherAnIssueIsHeldNeedsItsOwnerRule",
    "TestARequestCannotTellWhichHiddenBlockerHoldsAnIssue",
    "TestAWorkersRequestPoolHoldsRowSecurity",
    "TestAnOwnerRuleRunsAsTheOwnerAndGivesTheRequestBack",
    "TestEveryViewReadsAsItsCaller",
    "TestIndependentTransactionViewersAndImportedSnapshots",
    "TestIssueInheritanceFunctionWalksHiddenAncestorsOnlyForVisibleSubjects",
    "TestIssuePolicyEnforcesUnfilteredReadsAndWrites",
    "TestIssuePolicyKeepsOwnerLoginSQLWorkingBesideRequestRole",
    "TestNoStatementOfARequestRunsOnAConnectionThatReadsTextAnotherWay",
    "TestNoOwnerRunFunctionIsOpenToTheReadLogin",
    "TestOpenRequestPoolAcceptsPrivilegesThatRowSecurityHolds",
    "TestOpenRequestPoolRefusesEffectiveOwnershipAndUnsafePrivileges",
    "TestOwnerReadProviderPreservesTransactionDecorator",
    "TestRequestPoolKeepsUTCAndCancellation",
    "TestRequestPoolRunsAsNoBypassRLSRoleAndFailsClosed",
    "TestRequestPriorityWritesKeepHiddenMemberships",
    "TestRequestViewerObserverReadsActualDatabaseState",
    "TestRequestWritesResolveHiddenAncestorsAndDescendants",
    "TestTheClassCacheKeepsNoViewer",
    "TestTheIssuePolicyReadsTheViewersProjectsOnceAStatement",
    "TestThePrivacyConditionSeesAPrivateProjectAPolicyHides",
    "TestInheritedValuesReadTheSameInAParallelWorker",
    "TestTheReadRoleReadsEveryIssueAndEveryViewBesideThePolicy",
    "TestTheRequestRolesApplyAsALoginThatMakesNoRole",
    "TestTheRolesHoldWhatTheMigrationGives",
    "TestTheServerRefusesARequestRoleThatRowSecurityDoesNotHold",
    "TestTheViewerFunctionsReadTheViewerAndFailClosed",
    "TestWhetherAnIssueIsHeldIsRefusedToACallerWhoDoesNotSeeIt",
    "TestWhetherAnUnseenBlockerHoldsAnIssueIsDecidedAsItsOwnerDecides",
    "TestABoundedBeginCarriesTheViewerAndReturnsItsConnection",
    "TestTransactionViewerFailureRollsBackBeforeReturning",
    "TestTransactionViewerReplacesSettingsAndKeepsSnapshotContext",
]

def request_role_tests():
    """Declares their focused part, which runs store_test's own binary."""
    go_test_part(
        name = "store_issue_policy_test",
        size = "small",
        timeout = "short",
        of = "store_test",
        args = [
            "-test.run",
            anchored(REQUEST_ROLE_TESTS),
        ],
        deadline = 60,
        shared = True,
        tools = ["postgresql"],
    )
