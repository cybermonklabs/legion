load("//bazel:controls.bzl", "go_control_run_test")

_API = "//packages/envoy/internal/dispatch/api/"
_ISSUE = _API + "issues"
_KIT = _ISSUE + "/issuekit"
_CHECKKIT = _API + "core/checkkit"
_AGENT = "TestPersonalDoneDuringADeployRefusesAProvenPersonScopedSession/both_fresh_results_absent"
_PRIOR = "TestPersonalDoneDoesNotSkipThePrecedingDeployOrCheckVersion/"
_ORDINARY = "TestAPersonCanRecordOrdinaryDoneWhileBothNewDeployResultsAreMissing"
_REPAIR = "TestPersonalDoneDuringADeployKeepsTheEarlierFailureAndItsRepair/"
_COVERAGE = "TestPersonalDoneDuringADeployNeedsReadableMergeCoverage/"
_RECHECK = "TestPersonalDoneDuringADeployRechecksBeforeCommitting/"
_PENDING = "want 409 ISSUE_CHECKS_NOT_PASSING"

_CONTROLS = [
    ("refuse-person", _KIT, _ORDINARY, "want 200"),
    ("allow-agent", _ISSUE, _AGENT, ["status=200", _PENDING]),
    ("deny-agent-permission", _ISSUE, _AGENT, ["status=403", _PENDING]),
    ("mark-verified", _KIT, _ORDINARY, "expected ordinary Done with no close request"),
    ("drop-late-failure", _KIT, _RECHECK + "Done_commits_before_a_failure_is_recorded_on_the_current_deploy", "bind the retained production defect: status=400"),
    ("keep-repaired-open", _KIT, _REPAIR + "the_fix_is_delivered", "old failure is reported open=true after repaired=true"),
    ("skip-open-defect", _KIT, _REPAIR + "unresolved_failure", ["status=200", "want 409 CLOSE_DEFECT_OPEN"]),
    ("skip-open-child", _KIT, "TestPersonalDoneDuringADeployWaitsForOtherBlockers/an_open_child", ["status=200", "want 409 CLOSE_CHILD_OPEN"]),
    ("accept-first", _KIT, _PRIOR + "first_deployment", _PENDING),
    ("retracted-pass", _CHECKKIT, _PRIOR + "a_pass_on_the_preceding_build_was_retracted", _PENDING),
    ("superseded-pass", _CHECKKIT, _PRIOR + "a_later_failure_replaced_standing_of_a_preceding_pass", _PENDING),
    ("unrelated-pass", _CHECKKIT, _PRIOR + "an_unlabelled_preceding_result_has_a_different_repository_identity", _PENDING),
    ("older-pass", _CHECKKIT, _PRIOR + "only_the_deploy_before_the_preceding_one_passed", _PENDING),
    ("old-pass-as-current", _CHECKKIT, _ORDINARY, "want unknown/no_result_from_deploy"),
    ("allow-deploy-without-merge", _KIT, _COVERAGE + "the_deployment_lacks_the_merge", _PENDING),
    ("allow-unreadable", _KIT, _COVERAGE + "the_deployment_comparison_is_unreadable", "want 503 ISSUE_CHECKS_UNREADABLE"),
    ("skip-unrelated-missing", _KIT, "TestPersonalDoneDuringADeployDoesNotDeferAnUnrelatedRequiredCheck", ["status=200", _PENDING]),
    ("skip-current-failure", _KIT, "TestPersonalDoneDuringADeployChecksEachProductionResult/current_failure_and_one_valid_pending_result", ["status=200", _PENDING]),
    ("skip-recheck", _KIT, _RECHECK + "a_newer_deploy_loses_merge_coverage", ["status=200", _PENDING]),
    ("skip-parent-delivery", _KIT, "TestPersonalDoneChecksTheChildsProtectedParentDelivery", ["status=200", _PENDING]),
    ("drop-child-late-failure", _API + "core", "TestPersonalDoneChecksTheChildsProtectedParentDelivery", ["want only failure", "on the build recorded at close"]),
    (
        "grant-private",
        "//packages/envoy/internal/dispatch/access",
        "TestPersonalDoneDoesNotExposeAnEligiblePrivateIssue",
        ["the eligible private issue remains hidden: status=200", ", want 404"],
    ),
]

def personal_done_controls():
    for name, library, case, message in _CONTROLS:
        go_control_run_test(
            name = "personal_done_control_" + name.replace("-", "_"),
            size = "medium",
            env = {"GIT_CONFIG_NOSYSTEM": "1"},
            filter = case,
            library = library,
            message = message,
            patch = "personal-done-controls/" + name + ".patch",
            services = ["postgres_dispatch"],
            tags = ["manual"],
            test = ":personal_done_control_subject",
        )
