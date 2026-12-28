"""The store's tests of the keys that its rows take from their parents."""

load("//bazel/go:defs.bzl", "anchored", "go_test_part")

ROW_SECURITY_TESTS = [
    "TestACopiedKeyReachesARowThatAnotherTransactionWasKeying",
    "TestABlockWalkKeepsItsPlaceWhenCommitFails",
    "TestAConversationFilesNewVersionMovesTheRowsMadeFromItsText",
    "TestAKeyFillGoesOnFromTheBatchThatCommittedLast",
    "TestAKeyFillIsDoneOnlyAfterAWalkThatFindsNothing",
    "TestAKeyFillLeavesARowThatNothingPlaces",
    "TestAKeyFillTriesABatchThatRanOutOfTimeAgainAtHalfItsSize",
    "TestAPullRequestsNewIssueReachesItsRows",
    "TestAQuotedRowsNewKeyLeavesTheQuotingRowItsWritersKey",
    "TestARepositorysNewOwnerReachesItsRows",
    "TestASessionUseRecordsItsProjectAndItsOnlyUser",
    "TestAWorkflowNodesNewPlaceReachesItsTuples",
    "TestCopyKeysRefusesAnUnknownParentOrAnUnnamedRow",
    "TestEveryTableIsClassedForRowSecurity",
    "TestTheKeyOfEveryTableCanBeReadFromItsParents",
    "TestTheSessionFillStoresEachSessionThatWroteBeforeItsRow",
]

def row_security_tests():
    """Declares their focused part, which runs store_test's own binary."""
    go_test_part(
        name = "store_row_keys_test",
        size = "small",
        timeout = "short",
        of = "store_test",
        args = [
            "-test.run",
            anchored(ROW_SECURITY_TESTS),
        ],
        deadline = 60,
        shared = True,
        tags = ["cpu:3"],
        tools = ["postgresql"],
    )
