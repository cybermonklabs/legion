"""Verify that routine delivery debt cannot hold deliberate mail on the same route."""

import argparse
import json
from pathlib import Path
import subprocess
import sys


CASES = (
    ("outbox batch and adopted copy ordering", "./internal/dispatch/outbox",
     "TestGateOffRoutineDebtDoesNotHoldDeliberateMail", ("routine_first", "deliberate_first")),
    ("controller claim failure on a known routine route", "./internal/dispatch/outbox",
     "TestUnreadableControllerClaimsDoNotHoldDeliberateMail", ("healthy_claims", "unrelated_corrupt_claim")),
    ("intent attempt ordering", "./internal/dispatch/outbox",
     "TestRoutineIntentBackoffDoesNotBlockDeliberateMail", (
         "same_pass_message_requester", "same_pass_mention_requester", "backoff_mention_author",
         "adopted_message_requester", "event_batch_message_author", "unknown_requester_backoff", "deliberate_order",
     )),
    ("accepted Search backoff and same-pass selection", "./internal/dispatch/outbox",
     "TestAcceptedSearchBackoffDoesNotHoldDeliberateDelivery", tuple(
         f"{mode}/{phase}" for mode in ("publisher", "relay_only")
         for phase in ("Search_in_backoff", "Search_due_in_the_same_pass")
     )),
    ("intent class change during claim", "./internal/dispatch/outbox",
     "TestMentionRetryReplansAnIntentSelectedUnderItsOldClass",
     ("intent_pass", "event_batch", "same_class", "routine_past_bound_retried_as_deliberate")),
    ("deliberate predecessor reclassified before claim", "./internal/dispatch/outbox",
     "TestDeliberateIntentWaitsForAnEarlierMentionRetriedBeforeClaim",
     ("pass_mention_then_mention", "batch_mention_then_message")),
    ("failed explicit mention fallback ordering", "./internal/dispatch/outbox",
     "TestFailedExplicitMentionFallbackKeepsItsDeliberateOrder", ()),
    ("routine event debt and legacy state", "./internal/dispatch/outbox",
     "TestRoutineEventDebtDoesNotHoldDeliberateDelivery", (
         "readable_control", "recipient_lookup_in_a_batch", "owner_topic_in_a_batch",
         "legacy_recipient_debt_on_reload", "legacy_topic_debt_on_reload",
     )),
    ("known deliberate debt amid an incomplete recipient lookup", "./internal/dispatch/outbox",
     "TestIncompleteRoutineLookupKeepsExactDeliberateDebt", ()),
    ("first deliberate send behind an earlier retry", "./internal/dispatch/outbox",
     "TestUntriedDeliberateIntentDoesNotExpireWhileEarlierDeliveryRetries", ()),
    ("first deliberate send behind an unpublished event", "./internal/dispatch/outbox",
     "TestAnUnpublishedDeliberateIntentOutlivesItsDay", ()),
    ("first deliberate send behind a batch wait", "./internal/dispatch/outbox",
     "TestUntriedDeliberateIntentOutlivesBatchWaits", ("batch_topic_order", "reserved_owner")),
    ("first deliberate send or adopted expiry after a relay turn wait", "./internal/dispatch/outbox",
     "TestIntentRechecksExpiryAfterWaitingForItsTurn", (
         "inside_its_first_day", "held_across_its_first_day", "native_held_past_the_duplicate_window",
         "adopted_held_past_its_window",
     )),
    ("routine expiry and an unconfirmed earlier send", "./internal/dispatch/outbox",
     "TestOutboxPathsApplyRetryExpiry", tuple(
         f"{path}/{case}" for path in ("event_batch", "intent_pass") for case in (
             "routine_never_tried", "tried_without_a_recorded_answer", "tried_with_a_recorded_failure",
             "deliberate_never_tried_past_the_duplicate_window",
             "late_first_503_with_a_later_send's_outcome_unknown",
             "older_writer_counted_a_retry", "older_attempt_adopted_without_a_recorded_try",
             "adopted_50_hours_after_its_attempt_opened,_tried_at_its_adoption_without_a_recorded_answer",
         )
     )),
    ("pending message with an unconfirmed earlier send", "./internal/dispatch/outbox",
     "TestExpiredPreviouslyTriedMessageRetainsUncertainOutcome", ()),
    ("late first refusal and same-key recovery after outbox replacement", "./internal/dispatch/outbox",
     "TestAQueuedDeliberatePostRetriesItsLateFirst503AfterRestart", ("message", "mention")),
    ("first-try crash before the request and after storage", "./internal/dispatch/outbox",
     "TestAKillAfterTheFirstTryStampDeliversTheAgedMentionOnce",
     ("the_relay's_first_call", "after_the_first-try_stamp_committed", "afterIntentSend", "503_during_recovery")),
    ("adoption of a direct message already inside a deduplication window", "./internal/dispatch/outbox",
     "TestLegacyMessageAdoptionKeepsTheOriginalDeliveryWindow", ("expired_since_selection", "still_inside_the_window")),
    ("first deliberate send after a proven no-send and publisher claim renewal", "./internal/dispatch/outbox",
     "TestDefiniteNoSendKeepsFirstTryEligibilityAcrossClaimRenewal",
     ("unchanged_claim", "renewed_claim", "replacement_holder", "canceled_relay", "unreadable_hold")),
    ("unreadable and readable first deliveries at the age bound", "./internal/dispatch/outbox",
     "TestAMentionWhoseFrameCannotBeBuiltEndsWithItsDay", ()),
    ("unreadable first delivery still owned by a different sender", "./internal/dispatch/outbox",
     "TestAnUnreadableAttemptAnotherSenderHoldsEndsOnceItsClaimLapses", ()),
    ("outbox handover from the kept role lane", "./internal/dispatch/outbox",
     "TestOutboxHandoverDeliberateCopyPassesRoutineDebt", (
         "refused_routine_forward", "outstanding_routine_claim", "outstanding_deliberate_claim",
         "outstanding_unclassified_claim", "claim_whose_source_was_removed",
     )),
    ("outbox handover with incomplete predecessor scan", "./internal/dispatch/outbox",
     "TestOutboxHandoverKeepsAnUnreadableEarlierDeliberateCopyAhead", ()),
    ("outbox handover after a lost exact claim reply", "./internal/dispatch/outbox",
     "TestOutboxHandoverRecoversAfterAnExactClaimReplyIsLost", ()),
    ("outbox handover after stream recreation", "./internal/dispatch/outbox",
     "TestOutboxHandoverRechecksTheCursorAfterStreamRecreation", ()),
    ("outbox handover using the stored delivery class", "./internal/dispatch/outbox",
     "TestOutboxHandoverUsesTheStoredDeliveryClass", ("noncanonical_source", "duplicate_old_classless_copy")),
    ("outbox handover scan resumes past routine debt", "./internal/dispatch/outbox",
     "TestOutboxHandoverResumesASlicedSearchPastRoutineDebt", ()),
    ("kept role cursor", "./cmd/listener", "TestKeptRoleDeliberateCopyPassesBlockedRoutineCopy",
     ("gate_off", "holder_snapshot_failed", "authority_unavailable")),
    ("kept role commit acknowledgement and recovery", "./cmd/listener",
     "TestKeptRoleDeliberateCopyPassesAnUnconfirmedRoutineForward", ()),
    ("kept role refusal and restart", "./cmd/listener",
     "TestKeptRoleDeliberateCopyPassesARefusedWrite",
     ("parking/healthy", "parking/refused", "expiry_notice/healthy", "expiry_notice/refused")),
    ("kept role dead-letter sender authority", "./cmd/listener",
     "TestKeptRoleDeadLetterAdmitsOnlyAnOrdinarySender",
     ("ordinary", "controller", "ordinary_gate_off", "controller_gate_off", "daemon_report")),
    ("deliberate role delivery while a dead letter remains unresolved", "./cmd/listener",
     "TestKeptRoleDeliberateCopyPassesADeadLetterAwaitingAuthority",
     ("healthy", "no_responder", "no_reply", "permit_unreadable")),
    ("kept role debt recovery after broker retention", "./cmd/listener",
     "TestKeptRoleDrainPassesAnOwedCopyRemovedByRetention", ()),
    ("original Answer custody after broker retention", "./cmd/listener",
     "TestNamedAnswerKeepsRefusedExpiryAfterSourceRetention", ()),
    ("kept expiry acknowledgement withheld", "./cmd/listener",
     "TestAnUnconfirmedRoutineExpiryDoesNotHoldLaterKeptMail", ()),
    ("kept expiry due while an older parking write is refused", "./cmd/listener",
     "TestKeptWalkRetriesLaterOwedExpiryWhileRoutineParkingIsRefused", ()),
    ("kept role wake after sparse cursor progress", "./cmd/listener",
     "TestKeptRoleSweepWakesOnlyForUnfinishedCopies", ("unfinished", "already_delivered")),
    ("session handover cursor", "./cmd/listener", "TestHandoverDeliberateCopyPassesBlockedRoutineCopy",
     ("gate_off", "authority_unavailable", "retained_unclassified", "architect_return_unavailable", "role_keep_unavailable")),
    ("role takeover cursor", "./cmd/listener", "TestRoleTakeoverDeliberateCopyPassesBlockedAutomaticCopy",
     ("routine_keep_refused", "feed_acceptance_unreadable")),
)


def report(events):
    verdicts = {}
    for event in events:
        if event.get("Test") and event["Action"] in {"pass", "fail", "skip"}:
            package = "./" + event["Package"].removeprefix("github.com/sjawhar/envoy/")
            verdicts.setdefault((package, event["Test"]), []).append(event["Action"])
    ok = True
    for surface, package, name, subtests in CASES:
        failures = []
        for test in (name, *(f"{name}/{subtest}" for subtest in subtests)):
            result = verdicts.get((package, test), [])
            if result != ["pass"]:
                failures.append(f"{test} recorded {result or 'no terminal result'}")
        if failures:
            print(f"{surface}: {', '.join(failures)}", file=sys.stderr)
            ok = False
        else:
            print(f"{surface}: {name} and {len(subtests)} subtests passed")
    return ok


def read_events(lines):
    return [json.loads(line) for line in lines if line.startswith("{")]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--envoy-root", type=Path, default=Path(__file__).resolve().parents[2] / "packages/envoy")
    parser.add_argument("--logs", type=Path, nargs="+", help="Verify the selected tests in managed Go JSON logs.")
    args = parser.parse_args()
    if args.logs:
        return 0 if report(event for path in args.logs for event in read_events(path.read_text().splitlines())) else 1
    packages = sorted({package for _, package, _, _ in CASES})
    selectors = "|".join(name for _, _, name, _ in CASES)
    run = subprocess.run(
        ["go", "test", "-json", "-tags", "testhooks", "-count=1", *packages, "-run", f"^({selectors})$"],
        cwd=args.envoy_root, text=True, stdout=subprocess.PIPE, check=False,
    )
    if run.returncode:
        sys.stderr.write(run.stdout)
    ok = report(read_events(run.stdout.splitlines()))
    return run.returncode or int(not ok)


if __name__ == "__main__":
    raise SystemExit(main())
