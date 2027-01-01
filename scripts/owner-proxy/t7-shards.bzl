load("//bazel/bun:defs.bzl", "bun_test")
load("@bazel_skylib//lib:shell.bzl", "shell")
load("@rules_shell//shell:sh_binary.bzl", "sh_binary")

_WAKE = "wake records native Dispatch answers for %s"
_SAMPLE = "C9 learning intake uses the durable journal for %s"

_SHARDS = {
    "source_and_ledger": {
        "dispatch-source": [
            "the waiting and full approval reads scope the Inbox and agree on a sorted document revision",
            "only the Inbox's explicit none-waiting response confirms an empty read",
            "question reads preserve the document reference and replaced answer in event replay",
            "a graph marker never excludes an ordinary ask or an ask whose graph consumer is down",
            "an answer with an agent act closes the item without teaching from it",
            "only a real answer to an approval request is a final decision receipt",
            "a malformed approval is unreadable instead of disappearing from the Inbox",
            "the cursor starts at the safe string head and reads one unfiltered metadata page",
        ],
        "learning": [
            "an attributable native answer provides the exact answer link and can teach before the proxy acts",
            "an answer to a learning review uses the same ask ID in a slug or UUID reference",
            "a legacy sample flag leaves native questions answer attribution unchanged",
            "a legacy sample flag leaves native approvals answer attribution unchanged",
            "a native correction links the exact confirmed source answer it superseded",
            "an intervening answer on a reopened ask cannot teach as a correction of the proxy",
            "a replaced answer without an ID must carry the confirmed judge's proven session",
            "matching the actual confirmed answer teaches nothing even if the earlier verdict differs",
        ],
        "cold-process-ledger": [
            "a fresh judge accepts the mixed ledger and diagnoses each corrupted row",
        ],
        "learn-cli": [
            "a standalone ledger reader accepts learning receipts and rejects a malformed receipt",
        ],
    },
    "reports_and_cover": {
        "cover-learning": [
            "the shared login remains ambiguous until the specific project's cover actually stops",
            "an owner-wide cutoff applies to a known project it did not retain, and bad evidence teaches nothing",
            "replayed cover cutoffs keep the earliest receipt per scope in time and ID order",
            "GitHub learning gets its cover handoff from the configured ledger",
            "review learning separates owner prose from proxy disclosure and native act receipts",
            "review learning recognizes the exact final proxy attribution and the legacy footer",
            "an unreadable review is reported and the next project's review is still learned",
            "captured Task 6 receipts teach from the later personal review on the same head",
        ],
        "learning-read-isolation": [
            "an unreadable owner review does not block an independent deployment decision",
        ],
        "deployment-learning": [
            "deployment learning uses audit time or a complete post-cover source interval",
            "journal-selected deployment samples hold approvals and rejections",
            "deployment learning separates owner prose from the proxy's published act",
        ],
        "learning-evidence": [
            "learning evidence includes the first shadow answer after readiness and identifies an empty interval",
        ],
        "github-learning": [
            "a Dispatch issue's resolved repository takes precedence over its project default",
        ],
    },
    "wake_token": {
        "learn-dispatch": [_WAKE % name for name in ["token", "empty_day"]],
    },
    "wake_browser": {
        "learn-dispatch": [_WAKE % name for name in ["browser", "wrong_token"]],
    },
    "wake_correction": {
        "learn-dispatch": [_WAKE % name for name in ["correction", "agreeing_sample"]],
    },
    "wake_read_back": {
        "learn-dispatch": [_WAKE % name for name in ["read_back", "late_confirmation"]],
    },
    "wake_repair": {
        "learn-dispatch": [_WAKE % name for name in ["corrected_repair", "corrected_repair_text", "other_repair_answer"]],
    },
    "wake_repair_receipts": {
        "learn-dispatch": [
            "an owner correction teaches from the Dispatch repair writer's fallback ID",
            _WAKE % "completion_only_repair",
            _WAKE % "native_repair_checkpoint_recovered",
            "Round 6 modern repair alias rejects a mismatched token",
            "Round 6 ordinary confirmed text correction",
            "Task 10 captured repair receipts preserve attribution and deduplicate the writer label",
            "the native answer fixture refuses unscoped reads and malformed event selectors",
        ],
    },
    "decision_evidence": {
        "t7-decision-evidence": ["decision support reads personal decisions and only proof-bound sampled disagreements"],
    },
    "sample": {
        "t7-sample-learning": [_SAMPLE % name for name in [
            "earliest verified disagreement",
            "earliest verified agreement",
            "same choice with different instructions",
            "footer-only difference",
            "delegated reply",
            "different judge session",
            "different original revision",
            "native receipt before its opened row",
        ]],
    },
    "sample_attribution": {
        "t7-sample-learning": [_SAMPLE % name for name in [
            "missing original judge session",
            "different original item",
            "legacy held verdict agreement",
            "legacy held verdict disagreement",
            "legacy held category agreement",
        ]],
    },
    "sample_choice_matrix": {
        "t7-sample-learning": [
            "C9 %s sample with proxy choice %s and owner choice %s" % (kind, proxy, owner)
            for kind, choices in [("approvals", ["Approve", "Request changes"]), ("deployments", ["Approve", "Reject"])]
            for proxy in choices
            for owner in choices
        ],
    },
    "daily_approval": {
        "t7-daily-learning": ["daily learning waits for the owner's selection before editing a spec"],
    },
    "daily_off": {
        "t7-daily-learning": ["daily learning off makes no source reads, model calls, asks or edits"],
    },
    "daily_review_wake": {
        "t7-daily-learning": ["an ordinary wake leaves the standalone daily command to its schedule"],
    },
    "daily_keyed_retry": {
        "t7-daily-learning": ["daily learning retries an interrupted create and KEY_IN_FLIGHT with one key"],
    },
    "daily_ask_recovery": {
        "t7-daily-learning": ["daily learning reads back a committed ask without resending"],
    },
    "daily_pending_qualification": {
        "t7-daily-learning": ["daily learning holds a pending own ask under its artifact slug and UUID"],
    },
    "daily_pending_off": {
        "t7-daily-learning": ["daily learning leaves its pending own ask with the owner after restart while off"],
    },
    "daily_unattributed_identity": {
        "t7-daily-learning": ["daily learning records one unattributed commit for %s" % reason for reason in [
            "wrong session",
            "delegated writer",
        ]],
    },
    "daily_unattributed_receipt": {
        "t7-daily-learning": ["daily learning records one unattributed commit for %s" % reason for reason in [
            "wrong key",
            "wrong receipt",
            "committed missing",
        ]],
    },
    "daily_selection_event": {
        "t7-daily-learning": ["daily learning refuses an unproved owner selection with %s" % reason for reason in [
            "missing event",
            "delegated event",
        ]],
    },
    "daily_selection_answer": {
        "t7-daily-learning": ["daily learning refuses an unproved owner selection with wrong ticks"],
    },
    "daily_selection_delegated_answer": {
        "t7-daily-learning": [
            "daily learning refuses an unproved owner selection with delegated answer",
            "daily learning refuses an unproved owner selection with other user",
        ],
    },
    "daily_selection_wording": {
        "t7-daily-learning": ["daily learning refuses an unproved owner selection with changed answer choices"],
    },
    "daily_stale": {
        "t7-daily-learning": [
            "daily learning leaves a stale approved paragraph alone and applies an independent tick",
            "daily learning rejects an approved edit after the owner restores its original wording",
        ],
    },
    "daily_stale_reoffer": {
        "t7-daily-learning": ["daily learning asks again for a stale approved paragraph and keeps an unselected edit rejected"],
    },
    "daily_overflow": {
        "t7-daily-learning": ["daily learning opens a second ask for the ninth edit"],
    },
    "daily_without_review": {
        "t7-daily-learning": ["daily learning runs on a due day with no review receipt"],
    },
    "daily_cursor": {
        "t7-daily-learning": ["daily learning consumes decisions only through the captured event ID"],
    },
    "daily_partial_cursor": {
        "t7-daily-learning": ["daily learning leaves its event cursor unchanged after a partial read"],
    },
    "daily_project_recovery": {
        "t7-daily-learning": ["daily learning retains a decision when another project is readable"],
    },
    "daily_pending_isolation": {
        "t7-daily-learning": ["daily learning keeps another project moving when a pending own ask is unreadable"],
    },
    "daily_history": {
        "t7-daily-learning": ["daily learning verifies its immutable approved version after a later owner edit"],
    },
    "daily_history_mismatch": {
        "t7-daily-learning": ["daily learning rejects a receipt whose immutable version does not contain the approved edit"],
    },
    "daily_model_shape": {
        "t7-daily-learning": ["daily learning leaves spec documents alone after %s model output" % reason for reason in [
            "malformed",
            "duplicate",
            "extra",
        ]],
    },
    "daily_model_scope": {
        "t7-daily-learning": ["daily learning leaves spec documents alone after %s model output" % reason for reason in [
            "wrong source",
            "heading",
            "refusal",
        ]],
    },
    "daily_legacy": {
        "t7-daily-learning": ["daily learning replays legacy receipts without using old lines or publishing to old destinations"],
    },
    "daily_issue_config": {
        "t7-daily-learning": ["daily learning rejects a %s issue destination before reading sources" % name for name in ["missing", "file"]],
    },
    "daily_issue_route": {
        "t7-daily-learning": ["daily learning opens on learning_to when report_to names another issue"],
    },
    "daily_issue_recovery": {
        "t7-daily-learning": ["daily learning reads the recorded issue receipt and direct answer after restart"],
    },
    "daily_issue_hold": {
        "t7-daily-learning": ["daily learning keeps its interrupted issue ask with the owner"],
    },
    "daily_destination_change": {
        "t7-daily-learning": ["daily learning cannot apply an old approval after learning_to changes"],
    },
    "daily_packing": {
        "t7-daily-learning": ["daily learning finds the fewest asks under the option count and UTF-16 wording limits"],
    },
    "daily_proposal_document": {
        "t7-daily-learning": ["daily learning pins each oversized proposal to one exact document version"],
    },
    "daily_proposal_documents": {
        "t7-daily-learning": ["daily learning gives each oversized choice its own version link"],
    },
    "daily_proposal_recovery": {
        "t7-daily-learning": ["daily learning waits for a fixed proposal and reads back a known upload without its receipt"],
    },
    "daily_proposal_changed": {
        "t7-daily-learning": ["daily learning does not write if the version linked in a selected option cannot prove its wording"],
    },
    "daily_proposal_selection": {
        "t7-daily-learning": ["daily learning applies an oversized choice after verifying its fixed version"],
    },
    "daily_issue_selection": {
        "t7-daily-learning": ["daily learning refuses an unproved owner selection with %s" % name for name in [
            "different issue event",
            "changed opening choices",
        ]],
    },
    "daily_draft_race": {
        "t7-daily-learning": ["daily learning offers to keep or revert a draft edit that landed after approval"],
        "t7-draft-history": ["orders a native owner approval against the exact draft version"],
    },
    "daily_public_replay": {
        "t7-approved-spec-replay": [
            "Spec replay preserves every byte outside the exact substituted paragraph",
            "Spec replay appends exactly one separated paragraph",
        ],
        "t7-public-spec-receipt": [
            "a fresh reader replays the first immutable version before its creation cut is visible",
            "a fresh reader verifies the selected edit against its proposal base and the approved predecessor",
            "a later direct Keep answer verifies the exact raced version through public history",
            "native version summaries name the ask and choice and recover the independent write key",
            "native receipts use a joined direct replacement and preserve continuous direct selection",
            "public replay verifies the selected removal of a previously inserted paragraph",
            "the boolean public reader reports an unreadable native receipt through onReadError",
            "a UUID proposal pin survives a slug move and rejects the wrong artifact",
        ],
    },
    "daily_find_check": {
        "t7-find-check": [
            "daily check starts a second model process with validated native citations",
            "daily check rejects malformed JSON from the second verifier",
            "daily check kills a timed-out second verifier",
            "daily check rejects a JSON string from the second verifier",
            "daily learning retries the same sources after a failed check",
            "daily find excludes open thoughts and fact questions while proposing a stated decision",
        ],
    },
    "daily_source_store": {
        "t7-daily-source-store": [
            "reconciles duplicate store deliveries with one exact native event",
            "reads owner comments, answers and requests for changes from the public event store",
            "requires the source at the cutoff and defers the next native microsecond",
            "detects a partial store read and a row tied to a different native issue",
            "keeps an authorization failure distinct from a jointly confirmed empty window",
            "admits a direct answer and excludes the proxy's exact receipt, a delegated actor and a learning ask",
            "uses the native standalone review reason and leaves a linked review to the ask answer",
            "keeps the cursor before the first deferred event even if a higher ID was written before midnight",
            "daily source intake excludes proxy receipts and daily writes while admitting direct review comments",
        ] + ["rejects a malformed or out-of-capture store row %s" % json.encode(fields) for fields in [
            {"event_id": "9007199254740993"},
            {"event_id": "15"},
            {"actor_id": "other@example.test"},
            {"issued_at": "2026-12-31 00:00:00.001"},
            {"chose": "Preserve"},
        ]],
    },
    "daily_run_inputs": {
        "t7-daily-run-input": [
            "resumes at the completed cut across a skipped day and leaves the unsettled suffix for the next run",
            "resumes a legacy numeric cursor and leaves a partial or unproved empty read without a completed cut",
            "reads a late direct owner edit from both exact versions and protects only its changed block",
            "does not attribute proxy, delegated, other-user, unverified or jointly authored edits to the owner",
            "reports an unreadable edit with different immutable text",
            "reports an unreadable edit with no addressable blocks",
        ],
    },
    "daily_spec_approval_followups": {
        "t7-spec-followups": [
            "empty verified input makes no follow-up calls",
            "requests only the newest verified version on new request",
            "requests only the newest verified version on hand-back",
            "recovers native committed approval without reposting",
            "recovers native lost approval without reposting",
            "resends an approval only after a complete event read proves absence",
            "rejects an approval event written with a delegated token",
            "does not knowingly request approval of an unverified newer version",
        ],
    },
    "daily_spec_backlink_followups": {
        "t7-spec-followups": [
            "notifies the exact issue Spec owner once for direct paragraph backlinks",
            "recovers an interrupted notice without reposting",
            "recovers a committed notice with no receipt ID without reposting",
            "follow-up routes refuse invalid paging, graph queries and write bodies",
            "settles another project when one project is refused",
            "settles another project when one project is unreadable",
            "sends a known notice while another backlink project's issue is unreadable",
        ],
    },
    "daily_standalone_stop": {
        "t7-daily-learning": ["daily run edits an unapproved Spec and requests approval while wakes are stopped"],
    },
    "daily_standalone_checkpoint": {
        "t7-daily-learning": ["daily run resumes a skipped day and protects the owner’s direct Spec wording"],
    },
    "daily_approval_owner_holds": {
        "t7-daily-approval-holds": ["a wake leaves receipts and recovered daily approvals with the owner while learning is off"],
    },
    "daily_native_fixture_contract": {
        "t7-daily-fixture-contract": [
            "daily learning reads a truncated comment at the comment's own microsecond cut",
            "daily learning applies the selected edit when ask reference counts change",
            "daily learning classifies required comment reads answered with HTTP 404",
            "daily learning classifies required comment reads answered with HTTP 503",
            "daily fixture separates document metadata, numbered text and missing versions",
            "daily fixture expires transport keys and retains the ask's logical marker",
        ],
    },
    "daily_transport_recovery": {
        "t7-daily-write-recovery": [
            "recovers an existing ask with a retained request key",
            "recovers an existing ask with an expired request key",
            "uses a retained request key only for an absent ask",
            "uses a new request key only for an absent ask",
            "an unreadable opening log leaves the ask pending and records one notice",
            "an ask receipt with null IDs recovers by its proven writer",
        ],
    },
    "daily_edit_recovery": {
        "t7-daily-write-recovery": [
            "recovers a committed edit after a lost reply and expired key",
            "reads back a version before recording a retry precondition refusal as stale",
            "a proposal without its creator proof waits and recovers the same document",
        ],
    },
    "daily_history_refusals": {
        "t7-daily-learning": [
            "daily learning refuses a mismatched historical version and keeps its document untouched",
            "daily learning refuses a mismatched historical Markdown and keeps its document untouched",
            "daily learning applies an immutable proposal after its slug moves to another document",
        ],
    },
    "daily_interrupted_report": {
        "t7-daily-learning": [
            "daily learning replays interrupted private report delivery after a committed ask",
        ],
    },
    "daily_public_coverage": {
        "t7-daily-learning": [
            "daily learning retries a missing public source while keeping a confirmed private source",
        ],
    },
    "daily_revised_owner_answer": {
        "t7-revised-owner-answer": [
            "daily learning after a token answer a direct replacement applies only its ticks",
            "daily learning after a token answer an unjoined replacement authorizes no edits",
            "daily learning checks the latest owner selection before each edit POST",
            "daily learning follows up after reverting an inserted paragraph",
            "daily learning offers the deselected edit as a separate revert and applies a newly selected tick",
            "saved learning proposals keep their original slug or UUID wording across a restart",
        ],
    },
    "daily_write_refusals": {
        "t7-daily-learning": [
            "daily learning records a definite %s refusal and does not apply the wording" % operation
            for operation in ["edit", "ask", "proposal"]
        ],
    },
}

_COMMAND_TIMEOUTS = {}


def _test_file(fixture):
    return "__tests__/%s.test.ts" % fixture


def _case_owners():
    by_fixture = {}
    for shard, fixtures in _SHARDS.items():
        for fixture, names in fixtures.items():
            if not names:
                fail("No learning cases in %s for shard %s" % (fixture, shard))
            owners = by_fixture.setdefault(fixture, {})
            for name in names:
                if name in owners:
                    fail("Duplicate learning case %r in %s: %s and %s" % (name, fixture, owners[name], shard))
                owners[name] = shard
    return by_fixture


_CASE_OWNERS = _case_owners()
T7_TEST_FILES = [_test_file(fixture) for fixture in _CASE_OWNERS]


def _escape_pattern(name):
    for special in ["\\", ".", "*", "+", "?", "^", "$", "(", ")", "[", "]", "{", "}", "|"]:
        name = name.replace(special, "\\" + special)
    return name


def owner_proxy_learning_tests(data, separate_files):
    overlap = [file for file in T7_TEST_FILES if file in separate_files]
    if overlap:
        fail("Owner-proxy test files in both the separate and learning targets: %s" % ", ".join(overlap))

    sh_binary(
        name = "t7_shard_check",
        srcs = ["t7-shard-check.ts"],
        testonly = True,
        visibility = ["//visibility:private"],
    )

    for shard, fixtures in _SHARDS.items():
        files = [_test_file(fixture) for fixture in fixtures]
        names = [_escape_pattern(name) for cases in fixtures.values() for name in cases]
        pattern = "^(?:%s)$" % "|".join(names)
        args = [_COMMAND_TIMEOUTS[fixture] for fixture in fixtures if fixture in _COMMAND_TIMEOUTS]
        bun_test(
            name = "bun_test_t7_" + shard,
            size = "small",
            srcs = files,
            bun_args = args + ["--test-name-pattern", shell.quote(pattern.replace("$", "$$"))] + ["./scripts/owner-proxy/" + file for file in files],
            data = data,
            directory = "",
            script = None,
            check = ":t7_shard_check",
            env = {
                "DISPATCH_URL": "http://127.0.0.1:1",
                "OWNER_PROXY_T7_SHARD": json.encode({
                    "scripts/owner-proxy/" + _test_file(fixture): {
                        name: owner == shard
                        for name, owner in _CASE_OWNERS[fixture].items()
                    }
                    for fixture in fixtures
                }),
            },
        )
