"""The API tests of a session's use and of its project: their focused part, which api_test's shards leave out."""

load("//bazel/go:defs.bzl", "anchored", "go_test_part")

ROW_SECURITY_TESTS = [
    "TestASessionOfAHiddenProjectIsHidden",
    "TestACredentialThatOnlyNamesASessionCountsAsAUser",
    "TestALimitedMembersSingleProjectTokenGivesItsSessionItsProject",
    "TestANamedTokenGivesItsSessionItsProject",
    "TestASessionKeepsItsFirstProject",
    "TestAnAgentsFileTakesAndListsNoCommentOrAsk",
    "TestAnAuthorOnlyNodeIsAnsweredToItsAuthorAndToNobodyElse",
]

def row_security_tests(tags):
    """Declares the focused part, which runs api_test's own binary.

    Args:
      tags: its tags.
    """
    go_test_part(
        name = "api_session_use_test",
        size = "small",
        timeout = "short",
        of = "api_test",
        args = [
            "-test.run",
            anchored(ROW_SECURITY_TESTS),
        ],
        check = "//packages/envoy/scripts:database_skips_check",
        deadline = 60,
        services = ["postgres"],
        shared = True,
        tags = tags,
    )
