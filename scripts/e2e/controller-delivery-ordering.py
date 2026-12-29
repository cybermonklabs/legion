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
     "TestMentionRetryReplansAnIntentSelectedUnderItsOldClass", ("intent_pass", "event_batch", "same_class")),
    ("deliberate predecessor reclassified before claim", "./internal/dispatch/outbox",
     "TestDeliberateIntentWaitsForAnEarlierMentionRetriedBeforeClaim",
     ("pass_mention_then_mention", "batch_mention_then_message")),
    ("failed explicit mention fallback ordering", "./internal/dispatch/outbox",
     "TestFailedExplicitMentionFallbackKeepsItsDeliberateOrder", ()),
    ("kept role cursor", "./cmd/listener", "TestKeptRoleDeliberateCopyPassesBlockedRoutineCopy",
     ("gate_off", "holder_snapshot_failed", "authority_unavailable")),
    ("kept role commit acknowledgement and recovery", "./cmd/listener",
     "TestKeptRoleDeliberateCopyPassesAnUnconfirmedRoutineForward", ()),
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
