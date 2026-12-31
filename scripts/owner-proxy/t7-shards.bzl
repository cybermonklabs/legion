load("//bazel/bun:defs.bzl", "bun_test")
load("@bazel_skylib//lib:shell.bzl", "shell")
load("@rules_shell//shell:sh_binary.bzl", "sh_binary")

_EARLIER_PROBES = {
    "dispatch-source": ("native Dispatch input and predecessor attribution", 8),
    "learn-dispatch": ("wake replays token, browser, empty day, agreeing sample, confirmation, and repair", 12),
    "learning": ("direct, same-source, reopening, and report-only corrections", 9),
    "learn-cli": ("replacement, receipt readers, retry, and verifier outages", 8),
    "cold-process-ledger": ("a cold judge opens mixed learning and decision rows and rejects corrupted receipts", 1),
    "judge-instructions": ("repository-scoped instructions and legacy retirement", 2),
    "document-learning": ("issue and project document reverts, retry, and ambiguous asks", 8),
    "learning-file-review": ("outside-checkout routing, refusal, late publication, and stale re-add", 8),
    "learning-review-wake": ("review ownership, edit history, per-intent isolation, and source off", 8),
    "learning-read-isolation": ("an unreadable publication leaves unrelated learning available", 1),
    "file-learning": ("the reviewed line is the only physical file edit", 2),
    "github-learning": ("GitHub routing, architecture creation, branch reuse, review, and closure", 15),
    "cover-learning": ("cover receipts, a captured same-head review correction, and cross-project isolation", 7),
    "deployment-learning": ("deployment attribution, timing bounds, and actual verdict vocabulary", 3),
    "learning-evidence": ("evidence retains the first answer and reports an empty window", 1),
    "learning-verdict": ("learned file and document guidance change saved verdicts through retirement", 2),
}

_WHOLE_FILES = {
    "source_and_ledger": ["dispatch-source", "learning", "cold-process-ledger", "judge-instructions"],
    "direct_publication": ["document-learning", "learning-file-review"],
    "reports_and_cover": ["learning-read-isolation", "file-learning", "cover-learning", "deployment-learning", "learning-evidence"],
}


def _titles(format, values):
    return [format % value for value in values]


_RESTART = "principles file restart preserves the expected text after %s"
_KEYED = "Keyed learning %s"
_WAKE = "wake records native Dispatch answers and schedules eligible teaching for %s"
_CLI = "learning distinguishes final rejection from retryable verification failure (%s)"
_VERIFIER = "learning verifier rejects invalid response (%s)"
_OWNER = "wake leaves %s review ask with the owner"
_OFF = "wake checks a file review with every source off (%s)"
_GITHUB = "learn publishes two owner corrections with %s"
_VERDICT = "learned principles in a %s change the persisted verdict until retirement"

_PARTITIONS = {
    "learning-file-recovery": (
        {
            "file_publish_intents": _titles(_RESTART, [
                "before the first file plan",
                "a plan before review delivery",
                "publish stage before intent",
                "cleanup removes an intentless stage at publisher restart",
                "publish intent without read-back",
                "publish intent before rename",
                "owner edits the file after the publish read",
                "Round 6 native Revert wins over replacement",
            ]),
            "file_publish_receipts": _titles(_RESTART, [
                "publish rename before directory sync",
                "publish rename before completion",
                "publish completion without read-back",
                "publish completion before review read",
                "publish read-back before the publication receipt",
                "an owner-authored line already present before publication",
                "Revert before a new publisher acquires the lock",
                "replacement retires a new publisher without an owner Revert",
            ]),
            "file_restore": _titles(_RESTART, [
                "restore stage before intent",
                "restore intent without read-back",
                "restore intent before rename",
                "restore rename before directory sync",
                "restore rename before completion",
                "restore completion without read-back",
                "restore completion before the terminal receipt",
                "restore receipt without read-back",
                "restore a replacement and keep neighboring owner edits",
            ]),
            "keyed_snapshot_content": _titles(_KEYED, [
                "snapshot attributes exact normalized content",
                "snapshot requires an exact named document and resumes by reading",
                "snapshot rejects a mismatched artifact name",
            ]),
            "keyed_snapshot_recovery": _titles(_KEYED, [
                "snapshot rejects a malformed document response",
                "snapshot holds when the source is unavailable and resumes by reading",
                "snapshot recovers a private report interrupted after the ledger append",
                "snapshot preserves a definitive refusal without crediting existing readback",
                "snapshot keeps an in-flight outcome distinct from a committed create",
            ]),
            "keyed_snapshot_attribution": _titles(_KEYED, [
                "snapshot rejects a foreign document with the expected name and text",
                "snapshot committed readback rejects the wrong checkpoint key",
                "snapshot committed readback rejects a token-bearing writer",
                "snapshot committed readback rejects an upload after the first version",
                "snapshot population stays bound to the verified artifact when its slug changes",
            ]),
            "keyed_ask_native": _titles(_KEYED, [
                "review ask attributes the proven session, owner, and original question",
                "review ask rejects other sessions, owners, and original questions",
                "review ask records a missing native ask once and resumes by reading",
                "review ask holds when the source is unavailable and resumes by reading",
            ]),
            "keyed_ask_recovery": _titles(_KEYED, [
                "review ask wake recovery records an interrupted private report before attributing",
                "review ask preserves a definitive refusal without crediting existing readback",
                "review ask keeps an in-flight outcome distinct from a committed create",
                "review ask ignores a foreign same-text row after a saved intent",
                "review ask sends a saved intent after a restart before POST",
            ]),
            "keyed_ask_attribution": _titles(_KEYED, [
                "review ask committed readback rejects the wrong checkpoint key",
                "review ask committed readback rejects a token-bearing writer",
                "review ask committed readback rejects an unrelated opening event",
            ]),
        },
        "file_legacy_and_answers",
        _titles(_RESTART, [
            "legacy published file receipt",
            "legacy file plan with review ask but no publication receipt",
            "legacy retirement using principle_id",
            "legacy retirement using line_id",
            "legacy replacement retirement after an owner Revert",
            "legacy retirement with no mutation evidence",
            "legacy terminal restore row",
            "legacy file_restored on a retirement",
            "legacy ownerReverted in a publication receipt",
            "the staging directory is unavailable",
            "a completion row without its prepare intent",
            "an edited path points to another file",
        ]) + [
            "Round 6 modern repair alias rejects a mismatched token",
            "Round 6 ordinary confirmed text correction",
            "Task 10 captured repair receipts preserve attribution and deduplicate the writer label",
        ],
    ),
    "learn-dispatch": (
        {
            "wake_token": _titles(_WAKE, ["token", "empty_day"]),
            "wake_browser": _titles(_WAKE, ["browser", "wrong_token"]),
            "wake_correction": _titles(_WAKE, ["correction", "agreeing_sample"]),
            "wake_read_back": _titles(_WAKE, ["read_back", "late_confirmation"]),
            "wake_repair": _titles(_WAKE, ["corrected_repair", "corrected_repair_text", "other_repair_answer"]),
        },
        "wake_repair_receipts",
        ["an owner correction teaches from the Dispatch repair writer's fallback ID"] + _titles(_WAKE, ["completion_only_repair"]),
    ),
    "learn-cli": (
        {
            "cli_rejection": _titles(_CLI, ["unsupported", "duplicate"]),
            "cli_retry": _titles(_CLI, ["outage", "legacy_outage"]),
            "cli_retry_rejection": _titles(_CLI, ["rejected_after_outage"]),
        },
        "cli_replacement_and_verification",
        [
            "learn records an owner correction once and leaves report-only principles in the config untouched",
            "a standalone ledger reader accepts learning receipts and rejects a malformed receipt",
            "an unreadable GitHub destination leaves a usable same-day lesson and pending publication",
            "learning verifier accepts the exact owner span and a boolean decision",
        ] + _titles(_VERIFIER, ["wrong-span", "string-true", "malformed-json", "extra-field"]),
    ),
    "learning-review-wake": (
        {
            "review_pending": _titles(_OWNER, ["published file", "pending document"]),
            "review_answered": _titles(_OWNER, ["answered before receipt", "answered after a wording edit"]),
            "review_unreadable": _titles(_OWNER, ["unreadable document listing"]),
        },
        "review_source_off",
        _titles(_OFF, ["published file", "interrupted file", "globally stopped"]),
    ),
    "github-learning": (
        {
            "github_paraphrase": _titles(_GITHUB, ["open paraphrase"]),
            "github_replacement": _titles(_GITHUB, ["open replacement", "open cross-kind replacement after a repository case change"]),
            "github_cross_kind_and_component": _titles(_GITHUB, ["open cross-kind replacement without first receipt", "open across components"]),
            "github_closed_before": _titles(_GITHUB, ["closed before target", "closed without first receipt, replayed first"]),
            "github_closed_after_target": _titles(_GITHUB, ["closed after target"]),
            "github_closed_receipts": _titles(_GITHUB, ["closed without first receipt", "closed after write"]),
        },
        "github_open_review",
        [
            "a Dispatch issue's resolved repository takes precedence over its project default",
            "repeated teaching updates one reviewed pull request (no architecture file: %s)",
            "repeated teaching updates one reviewed pull request (no architecture file: %s)",
        ] + _titles(_GITHUB, ["open with an earlier owner review", "open without first receipt"]),
    ),
    "learning-verdict": (
        {"verdict_file": _titles(_VERDICT, ["file"])},
        "verdict_document",
        _titles(_VERDICT, ["document"]),
    ),
}


def _test_file(fixture):
    return "__tests__/%s.test.ts" % fixture


T7_TEST_FILES = [_test_file(fixture) for fixture in _PARTITIONS] + [
    _test_file(fixture)
    for fixtures in _WHOLE_FILES.values()
    for fixture in fixtures
] + [_test_file("t7-sample-learning")]

_COMMAND_TIMEOUTS = {
    "github-learning": "--timeout=40000",
    "learn-cli": "--timeout=30000",
    "learn-dispatch": "--timeout=35000",
    "learning-file-recovery": "--timeout=30000",
    "learning-review-wake": "--timeout=30000",
    "learning-verdict": "--timeout=40000",
}


def _escape_pattern(case):
    for special in ["\\", ".", "*", "+", "?", "^", "$", "(", ")", "[", "]", "{", "}", "|"]:
        case = case.replace(special, "\\" + special)
    return case


def _shard(name, data, expected, pattern = None):
    files = [_test_file(fixture) for fixture in expected]
    args = [_COMMAND_TIMEOUTS[fixture] for fixture in expected if fixture in _COMMAND_TIMEOUTS]
    if pattern:
        args += ["--test-name-pattern", shell.quote(pattern.replace("$", "$$"))]
    bun_test(
        name = "bun_test_t7_" + name,
        size = "small",
        srcs = files,
        bun_args = args + ["./scripts/owner-proxy/" + file for file in files],
        data = data,
        directory = "",
        script = None,
        check = ":t7_shard_check",
        env = {
            "DISPATCH_URL": "http://127.0.0.1:1",
            "OWNER_PROXY_T7_SHARD": json.encode({
                "scripts/owner-proxy/" + _test_file(fixture): spec
                for fixture, spec in expected.items()
            }),
        },
    )


def owner_proxy_learning_tests(data):
    sh_binary(
        name = "t7_shard_check",
        srcs = ["t7-shard-check.ts"],
        testonly = True,
        visibility = ["//visibility:private"],
    )

    for fixture in _EARLIER_PROBES:
        if _test_file(fixture) not in T7_TEST_FILES:
            fail("Missing an owner-proxy shard for %s" % fixture)
    if len({file: None for file in T7_TEST_FILES}) != len(T7_TEST_FILES):
        fail("A learning fixture was assigned to more than one shard family")

    for name, fixtures in _WHOLE_FILES.items():
        _shard(name, data, {fixture: _EARLIER_PROBES[fixture] for fixture in fixtures})
    sample_cases = _titles("C9 learning intake uses the durable journal for %s", [
        "earliest verified disagreement",
        "earliest verified agreement",
        "same choice with different instructions",
        "footer-only difference",
        "delegated reply",
        "different judge session",
        "different original revision",
        "native receipt before its opened row",
    ])
    _shard("sample", data, {
        "t7-sample-learning": ("C9 learning intake uses the durable journal", len(sample_cases), sample_cases),
    })

    for fixture, (partitions, remainder, remainder_cases) in _PARTITIONS.items():
        assigned = {}
        count = 0
        label, minimum = _EARLIER_PROBES.get(fixture, (fixture, 1))
        for name, cases in partitions.items() + [(remainder, remainder_cases)]:
            count += len(cases)
            for case in cases:
                if assigned.setdefault(case, name) != name:
                    fail("Case %s in %s belongs to more than one shard" % (case, fixture))
        if count < minimum:
            fail("Missing cases for earlier learning regression: %s" % label)
        for name, cases in partitions.items():
            pattern = "^(?:%s)$" % "|".join([_escape_pattern(case) for case in cases])
            _shard(name, data, {fixture: (label, len(cases), cases, True)}, pattern)
        excluded = [case for case, name in assigned.items() if name != remainder]
        pattern = "^(?!(?:%s)$)" % "|".join([_escape_pattern(case) for case in excluded])
        _shard(remainder, data, {
            fixture: (label, len(remainder_cases), remainder_cases, False, excluded),
        }, pattern)
