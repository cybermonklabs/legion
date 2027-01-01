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
    "TestAWorkersRequestPoolHoldsRowSecurity",
    "TestAWriterOnTheRequestPoolKeepsItsViewerAndWaitsInTheServersOrder",
    "TestAnOwnerRuleInATurnsOpeningRunsAsTheOwnerAndGivesTheRequestBack",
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
    "TestIssueSearchKeysReadTheTextIndexAndAnswerReadableIssuesAlone",
    "TestTheReadRoleReadsEveryIssueAndEveryViewBesideThePolicy",
    "TestTheRequestRolesApplyAsALoginThatMakesNoRole",
    "TestTheRolesHoldWhatTheMigrationGives",
    "TestTheServerRefusesARequestRoleThatRowSecurityDoesNotHold",
    "TestTheViewerFunctionsReadTheViewerAndFailClosed",
    "TestABoundedBeginCarriesTheViewerAndReturnsItsConnection",
    "TestTransactionViewerFailureRollsBackBeforeReturning",
    "TestTransactionViewerReplacesSettingsAndKeepsSnapshotContext",
]

def request_role_tests():
    """Declares their focused part, which runs store_test's own binary.

    The stored form of a policy's rule belongs to the server's version, so that test also runs on PostgreSQL 17.
    """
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
    go_test_part(
        name = "store_policy_rule_postgres17_test",
        size = "small",
        timeout = "short",
        of = "store_test",
        args = [
            "-test.run",
            anchored(["TestARuleThatIsFalseIsKnownWithoutItsTable"]),
        ],
        deadline = 60,
        services = ["postgres17"],
        tags = ["cpu:3"],
    )
