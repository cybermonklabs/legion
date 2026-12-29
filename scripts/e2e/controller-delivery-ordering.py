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
    ("first deliberate send after the relay waits for its turn", "./internal/dispatch/outbox",
     "TestUntriedDeliberateIntentCanSendAfterWaitingForItsTurn",
     ("crosses_boundary:_false", "crosses_boundary:_true")),
    ("expiration of routine and previously tried deliveries", "./internal/dispatch/outbox",
     "TestExpiredIntentSettlesWithoutSendingOnBothOutboxPaths", tuple(
         f"{path}/{case}" for path in ("event_batch", "intent_pass") for case in (
             "routine_never_tried", "tried_without_a_recorded_answer", "tried_with_a_recorded_failure",
             "older_writer_counted_a_retry",
         )
     )),
    ("expiration with an unconfirmed earlier send", "./internal/dispatch/outbox",
     "TestExpiredPreviouslyTriedMessageSettlesWithoutAnotherSend", ()),
    ("adoption of a direct message already inside a deduplication window", "./internal/dispatch/outbox",
     "TestLegacyMessageAdoptionKeepsTheOriginalDeliveryWindow", ("expired_since_selection", "still_inside_the_window")),
    ("first deliberate send after a proven no-send and publisher claim renewal", "./internal/dispatch/outbox",
     "TestDefiniteNoSendKeepsFirstTryEligibilityAcrossClaimRenewal",
     ("unchanged_claim", "renewed_claim", "replacement_holder", "canceled_relay", "unreadable_hold")),
    ("unreadable and readable first deliveries at the age bound", "./internal/dispatch/outbox",
     "TestAMentionWhoseFrameCannotBeBuiltEndsWithItsDay", ()),
    ("unreadable first delivery still owned by a different sender", "./internal/dispatch/outbox",
     "TestAnUnreadableAttemptAnotherSenderHoldsEndsOnceItsClaimLapses", ()),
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
