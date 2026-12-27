"""Synthetic acceptance check for the live stopping rule (c-live-stop).

Predeclared design. Each issue contributes one finalized binary failure outcome.
Issues are independent, with constant risk within each arm, no label errors or
missing outcomes, and arrival and outcome availability fixed without looking at
failures. Both arms gain floor(300*d/28) - floor(300*(d-1)/28) issues on day d.
There are 2,000 independent trials per scenario: old/new risks 10%/10% under
no effect, and 10%/4% for the planned 60% reduction. These are design
assumptions, not live estimates.

The primary method is a one-sided 95% confidence sequence for new vs
old failure odds, valid at the 22 predeclared daily reads (days 7 through 28).
Invert the exact lower tail of the conditional count of new-arm failures,
given the arm sizes and total failures, at each look. Spend 0.01/21 at each
look on days 7–27 and 0.04 on day 28. A union bound gives simultaneous
coverage without assuming the daily reads are independent. Stop for benefit
when the running minimum of the upper bounds falls below 1. Spending most
of the error budget late preserves power at this sample size. The guarantee
does not cover additional looks.

The negative control is the same one-sided exact Fisher test at ordinary 0.05
on every prefix, without a monitoring adjustment. A day-28-only reading of
that test is also reported. All rules get the same simulated streams; their
prefixes match up to each rule's stop. The gate requires at most 124 false stops and
at least 1,600 benefit stops in the respective scenarios, and more than 124
false stops for the repeatedly read fixed-horizon control. A normal power
approximation suggests mid-80% power for the primary rule; it is not measured
power. The simulation reports counts and 95% Wilson intervals for all branches.

Public surface: DayCounts takes non-cumulative issue counts for one calendar
day. confidence_sequence returns bounds with day and upper_odds_ratio, plus
decision and stop_day (None while still running).
read_live reports the pooled assigned-arm stopping decision and descriptive
comparisons for holdback and for delivery surfaces and stale delivery.
Holdback comparisons use issues enrolled in [ship_day, ship_day+14).
in_holdback reads the assignment engine's stable integer bucket in [0, 10000).
"""

from functools import lru_cache
import json
from math import comb, sqrt
from random import Random
import unittest

from live import DayCounts, captured_delivery, confidence_sequence, in_holdback, read_live


REPLICATES = 2_000
ISSUES_PER_ARM = 300
LAST_DAY = 28


@lru_cache(maxsize=None)
def fisher_rejection_cutoff(arm_size, total_failures):
    """Largest new-arm failure count with the one-sided Fisher p <= 1/20."""
    denominator = comb(2 * arm_size, total_failures)
    cumulative_weight = 0
    low = max(0, total_failures - arm_size)
    high = min(arm_size, total_failures)
    for new_failures in range(low, high + 1):
        cumulative_weight += comb(arm_size, new_failures) * comb(
            arm_size, total_failures - new_failures
        )
        if 20 * cumulative_weight > denominator:
            return new_failures - 1
    raise AssertionError("The full support must have probability one")


def synthetic_days(rng, new_risk):
    for day in range(1, LAST_DAY + 1):
        n = ISSUES_PER_ARM * day // LAST_DAY - ISSUES_PER_ARM * (day - 1) // LAST_DAY
        yield DayCounts(
            day=day,
            old_issues=n,
            old_failures=sum(rng.random() < 0.10 for _ in range(n)),
            new_issues=n,
            new_failures=sum(rng.random() < new_risk for _ in range(n)),
        )


def fixed_horizon_controls(days):
    n = old_failures = new_failures = 0
    rejected_today = rejected_ever = False
    for row in days:
        n += row.new_issues
        old_failures += row.old_failures
        new_failures += row.new_failures
        if row.day >= 7:
            rejected_today = new_failures <= fisher_rejection_cutoff(
                n, old_failures + new_failures
            )
            rejected_ever |= rejected_today
    return rejected_ever, rejected_today


def simulate(new_risk, seed):
    rng = Random(seed)
    sequential = peeked = final_only = 0
    for _ in range(REPLICATES):
        days = tuple(synthetic_days(rng, new_risk))
        peeked_now, final_now = fixed_horizon_controls(days)
        peeked += peeked_now
        final_only += final_now
        sequential += read_live(days).primary.decision == "benefit"
    return sequential, peeked, final_only


def rate(count):
    p = count / REPLICATES
    z = 1.959963984540054
    denominator = 1 + z**2 / REPLICATES
    center = (p + z**2 / (2 * REPLICATES)) / denominator
    radius = z * sqrt(p * (1 - p) / REPLICATES + z**2 / (4 * REPLICATES**2)) / denominator
    lower, upper = max(0, center - radius), min(1, center + radius)
    return f"{count}/{REPLICATES} ({p:.2%}; 95% Wilson interval {lower:.2%}–{upper:.2%})"


class LiveReaderTest(unittest.TestCase):
    def test_captured_policy_requires_a_system_or_leading_developer_message(self):
        def compare(capture, *, api):
            return captured_delivery(
                "new", capture, api=api,
                trial_arms={"old": "Keep old rules.", "new": "Use new rules."},
                expected_arms={"old", "new"},
            )

        self.assertEqual(compare('{"system":[{"type":"text","text":"Use new rules."}]}', api="anthropic-messages"), "MATCH")
        self.assertEqual(compare('{"system":"Keep old rules.","messages":[{"role":"user","content":"Use new rules."}]}', api="anthropic-messages"), "MISMATCH")
        self.assertEqual(compare('{"input":[{"role":"user","content":"Proceed"},{"role":"developer","content":"Use new rules."}]}', api="openai-responses"), "MISMATCH")
        self.assertEqual(compare('{"input":[{"role":"developer","content":"Use new rules."},{"role":"user","content":"Proceed"}]}', api="openai-responses"), "MATCH")
        self.assertEqual(compare(None, api="openai-responses"), "UNKNOWN")

    def test_captured_policy_rejects_both_arm_texts_and_checks_removal(self):
        trial_arms = {"old": "Keep old rules.", "new": "Use new rules."}
        self.assertEqual(
            captured_delivery(
                "new", '{"system":"Keep old rules. Use new rules."}',
                api="anthropic-messages", trial_arms=trial_arms,
                expected_arms={"old", "new"},
            ),
            "MISMATCH",
        )
        trial_arms["new"] = ""
        for assigned, system, expected in (
            ("new", "Context", "MATCH"),
            ("new", "Context\n\nKeep old rules.", "MISMATCH"),
            ("old", "Keep old rules.", "MATCH"),
        ):
            with self.subTest(assigned=assigned, system=system):
                self.assertEqual(
                    captured_delivery(
                        assigned, json.dumps({"system": system}),
                        api="anthropic-messages", trial_arms=trial_arms,
                        expected_arms={"old", "new"},
                    ),
                    expected,
                )

    def test_captured_policy_checks_every_arm_in_the_trial(self):
        trial_arms = {
            "old": "Keep old rules.",
            "new": "Use new rules.",
            "third": "Keep prior rules.",
        }
        for system, expected in (
            ("Use new rules.", "MATCH"),
            ("Use new rules. Keep prior rules.", "MISMATCH"),
        ):
            with self.subTest(system=system):
                self.assertEqual(
                    captured_delivery(
                        "new", json.dumps({"system": system}),
                        api="anthropic-messages", trial_arms=trial_arms,
                        expected_arms={"old", "new", "third"},
                    ),
                    expected,
                )

    def test_captured_policy_requires_an_exact_arm_inventory(self):
        expected_arms = {"old", "new", "third"}
        partial = {"old": "Keep old rules.", "new": "Use new rules."}
        complete = {**partial, "third": "Keep prior rules."}
        capture = '{"system":"Use new rules. Keep prior rules."}'
        for definition in (
            partial,
            {**partial, "unregistered": "Another passage."},
            {**complete, "unregistered": "Another passage."},
        ):
            with self.subTest(definition=definition):
                self.assertEqual(
                    captured_delivery(
                        "new", capture, api="anthropic-messages",
                        trial_arms=definition, expected_arms=expected_arms,
                    ),
                    "UNKNOWN",
                )

    def test_captured_policy_is_unknown_without_a_known_trial_arm(self):
        trial_arms = {"old": "Keep old rules.", "new": "Use new rules."}
        capture = '{"system":"Use new rules."}'
        for assigned, definition, expected_arms in (
            ("new", None, {"old", "new"}),
            ("new", {}, {"old", "new"}),
            ("missing", trial_arms, {"old", "new"}),
            ("new", trial_arms, None),
            ("new", trial_arms, set()),
        ):
            with self.subTest(assigned=assigned, definition=definition, expected_arms=expected_arms):
                self.assertEqual(
                    captured_delivery(
                        assigned, capture, api="anthropic-messages", trial_arms=definition,
                        expected_arms=expected_arms,
                    ),
                    "UNKNOWN",
                )

    def test_captured_policy_cannot_distinguish_arms_with_identical_passages(self):
        for passage, system in (("Use new rules.", "Use new rules."), ("", "Context")):
            trial_arms = {"old": "Keep old rules.", "new": passage, "copy": passage}
            for assigned in ("new", "copy"):
                with self.subTest(assigned=assigned, passage=passage):
                    self.assertEqual(
                        captured_delivery(
                            assigned, json.dumps({"system": system}),
                            api="anthropic-messages", trial_arms=trial_arms,
                            expected_arms={"old", "new", "copy"},
                        ),
                        "UNKNOWN",
                    )

    def test_captured_policy_rejects_crossing_arm_passages(self):
        trial_arms = {"left": "A B", "right": "B C"}
        for assigned in trial_arms:
            with self.subTest(assigned=assigned):
                self.assertEqual(
                    captured_delivery(
                        assigned, '{"system":"A B C"}', api="anthropic-messages",
                        trial_arms=trial_arms,
                        expected_arms={"left", "right"},
                    ),
                    "MISMATCH",
                )

    def test_captured_policy_counts_a_nested_passage_only_when_separate(self):
        for system, expected in (
            ("A B C", "MATCH"),
            ("B", "MISMATCH"),
            ("A B C\n\nB", "MISMATCH"),
            ("B\n\nA B C", "MISMATCH"),
            ([{"type": "text", "text": "A B C"}, {"type": "text", "text": "B"}], "MISMATCH"),
        ):
            with self.subTest(system=system):
                self.assertEqual(
                    captured_delivery(
                        "long", json.dumps({"system": system}), api="anthropic-messages",
                        trial_arms={"long": "A B C", "short": "B"},
                        expected_arms={"long", "short"},
                    ),
                    expected,
                )

    def test_captured_policy_is_unknown_with_an_unobserved_previous_prefix(self):
        visible = [
            {"role": "developer", "content": "Use new rules."},
            {"role": "user", "content": "Proceed"},
        ]
        for payload, expected in (
            ({"input": visible}, "MATCH"),
            ({"previous_response_id": "resp_previous", "input": visible}, "UNKNOWN"),
            ({"conversation": "conv_previous", "input": visible}, "UNKNOWN"),
            ({"input": [{"type": "item_reference", "id": "msg_previous"}, *visible]}, "UNKNOWN"),
            ({"input": [*visible, {"id": "msg_previous"}]}, "UNKNOWN"),
            ({"input": [*visible, {"type": None, "id": "msg_previous"}]}, "UNKNOWN"),
            ({"prompt": {"id": "pmpt_hosted"}, "input": visible}, "UNKNOWN"),
        ):
            with self.subTest(payload=payload):
                self.assertEqual(
                    captured_delivery(
                        "new", json.dumps(payload), api="openai-responses",
                        trial_arms={"old": "Keep old rules.", "new": "Use new rules."},
                        expected_arms={"old", "new"},
                    ),
                    expected,
                )

    def test_unverified_children_are_counted_once_and_do_not_change_stopping(self):
        outcomes = (DayCounts(28, 20, 10, 20, 0),)
        empty = read_live(outcomes)
        report = read_live(
            outcomes,
            unverified_children=(("child-a", "root-1"), ("child-a", "root-1"),
                                 ("child-b", "root-1"), ("child-c", None),
                                 ("child-d", "root-1"), ("child-d", "root-2")),
        )
        self.assertEqual(report.unverified_children_by_root, {"root-1": 2, None: 2})
        self.assertEqual(report.primary, empty.primary)

    def test_benefit_cannot_stop_before_day_seven(self):
        day_six = DayCounts(6, 100, 30, 100, 0)
        pending = confidence_sequence((day_six,))
        self.assertIsNone(pending.stop_day)
        self.assertEqual(pending.decision, "running")
        self.assertFalse(pending.bounds)

    def test_day_seven_uses_earlier_issues_and_keeps_its_stop(self):
        days = (DayCounts(6, 100, 30, 100, 0), DayCounts(7, 1, 0, 1, 0))
        reading = confidence_sequence(days)
        self.assertEqual(reading.stop_day, 7)
        self.assertEqual(reading.decision, "benefit")
        self.assertEqual([bound.day for bound in reading.bounds], [7])
        self.assertLess(reading.bounds[0].upper_odds_ratio, 1)
        self.assertEqual(confidence_sequence((*days, DayCounts(8, 100, 0, 100, 50))), reading)

    def test_day_28_can_still_stop_for_benefit(self):
        reading = confidence_sequence((DayCounts(28, 100, 30, 100, 0),))
        self.assertEqual(reading.stop_day, 28)
        self.assertEqual(reading.decision, "benefit")

    def test_no_crossing_by_day_28_is_inconclusive_even_if_day_29_would_cross(self):
        day_28 = (DayCounts(28, 100, 10, 100, 10),)
        capped = confidence_sequence(day_28)
        self.assertEqual(capped.stop_day, 28)
        self.assertEqual(capped.decision, "inconclusive")
        self.assertGreaterEqual(capped.bounds[-1].upper_odds_ratio, 1)
        outcome = confidence_sequence((*day_28, DayCounts(29, 100, 60, 100, 0)))
        self.assertEqual(outcome, capped)

    def test_last_day_upper_bound_for_one_failure(self):
        reading = confidence_sequence((DayCounts(28, 1, 1, 1, 0),))
        # Given one failure, P(new has zero | odds ratio theta) = 1/(1+theta).
        # At the predeclared day-28 level of 0.04, inversion gives theta = 24.
        self.assertAlmostEqual(reading.bounds[-1].upper_odds_ratio, 24, places=5)
        self.assertEqual(reading.decision, "inconclusive")

    def test_exact_threshold_does_not_stop_and_early_reads_spend_less(self):
        # With one failure, its exact null probability in old is old_issues / total_issues.
        at_threshold = confidence_sequence((DayCounts(28, 18, 1, 432, 0),))
        self.assertEqual(at_threshold.decision, "inconclusive")
        self.assertGreaterEqual(at_threshold.bounds[0].upper_odds_ratio, 1)
        self.assertAlmostEqual(at_threshold.bounds[0].upper_odds_ratio, 1)
        contrast = confidence_sequence((DayCounts(7, 1, 1, 25, 0), DayCounts(28, 0, 0, 0, 0)))
        self.assertEqual(contrast.stop_day, 28)
        self.assertEqual(contrast.decision, "benefit")
        self.assertGreater(contrast.bounds[0].upper_odds_ratio, 1)
        self.assertLess(contrast.bounds[1].upper_odds_ratio, 1)

    def test_no_comparison_when_one_arm_has_no_outcomes(self):
        for old_issues in (0, 100):
            result = confidence_sequence((DayCounts(28, old_issues, old_issues, 0, 0),))
            self.assertEqual(result.decision, "inconclusive")
            self.assertEqual(result.bounds[0].upper_odds_ratio, float("inf"))

    def test_later_read_cannot_widen_the_running_confidence_bound(self):
        # One failure on day 7 gives upper odds 2099. Adding one failure in
        # the other arm makes the day-8 single-look bound wider.
        days = (DayCounts(7, 1, 1, 1, 0), DayCounts(8, 1, 0, 1, 1))
        reading = confidence_sequence(days)
        self.assertEqual([bound.day for bound in reading.bounds], [7, 8])
        self.assertAlmostEqual(reading.bounds[0].upper_odds_ratio, 2099, places=4)
        self.assertEqual(reading.bounds[1].upper_odds_ratio, reading.bounds[0].upper_odds_ratio)

    def test_impossible_failure_count_is_refused(self):
        with self.assertRaises(ValueError):
            read_live((DayCounts(7, 10, 11, 10, 0),))

    def test_holdback_keeps_the_same_tenth_of_buckets_for_exactly_14_days(self):
        held = {bucket for bucket in range(10_000) if in_holdback(bucket, days_since_ship=0)}
        self.assertEqual(len(held), 1_000)
        for day in range(-1, 15):
            with self.subTest(days_since_ship=day):
                selected = {
                    bucket for bucket in range(10_000) if in_holdback(bucket, days_since_ship=day)
                }
                self.assertEqual(selected, held if 0 <= day < 14 else set())

    def test_issues_without_verified_delivery_can_stop_pooled_primary(self):
        no_outcomes = read_live((DayCounts(7, 0, 0, 0, 0),))
        self.assertEqual(no_outcomes.primary.decision, "running")
        report = read_live((DayCounts(7, 100, 60, 100, 0),))
        self.assertEqual(report.primary.decision, "benefit")
        self.assertEqual(report.primary.stop_day, 7)
        self.assertEqual((report.primary.old_issues, report.primary.new_issues), (100, 100))
        self.assertIsNone(report.system_prompt_primary)
        self.assertIsNone(report.developer_message_primary)

    def test_delivery_and_stale_comparisons_cannot_stop_pooled_primary(self):
        primary_days = (DayCounts(7, 300, 100, 300, 100),)
        report = read_live(
            primary_days,
            system_prompt_primary_days=(DayCounts(7, 100, 20, 100, 10),),
            developer_message_primary_days=(DayCounts(7, 100, 60, 100, 0),),
            stale_primary_days=(DayCounts(7, 20, 20, 20, 0),),
        )
        self.assertEqual(report.primary.decision, "running")
        self.assertEqual(report.primary, read_live(primary_days).primary)
        self.assertEqual(report.system_prompt_primary.risk_difference, -0.10)
        self.assertEqual(report.developer_message_primary.risk_difference, -0.60)
        self.assertEqual(report.stale_primary.risk_difference, -1)

    def test_primary_delivery_comparisons_end_at_the_pooled_stop(self):
        report = read_live(
            (DayCounts(7, 100, 60, 100, 0),),
            system_prompt_primary_days=(
                DayCounts(7, 10, 2, 20, 0),
                DayCounts(8, 10, 10, 10, 0),
            ),
            developer_message_primary_days=(
                DayCounts(7, 20, 10, 10, 0),
                DayCounts(8, 10, 10, 10, 0),
            ),
        )
        self.assertEqual(report.primary.stop_day, 7)
        self.assertEqual(report.system_prompt_primary.risk_difference, -0.20)
        self.assertEqual(report.developer_message_primary.risk_difference, -0.50)

    def test_holdback_benefit_does_not_change_the_primary_result(self):
        primary_days = (DayCounts(28, 100, 10, 100, 10),)
        primary_only = read_live(primary_days)
        report = read_live(
            primary_days,
            ship_day=28,
            holdback_days=(DayCounts(28, 70, 55, 600, 60),),
            system_prompt_holdback_days=(DayCounts(28, 50, 50, 450, 0),),
            developer_message_holdback_days=(DayCounts(28, 10, 0, 90, 45),),
            stale_holdback_days=(DayCounts(28, 2, 0, 2, 2),),
        )
        self.assertEqual(primary_only.primary.decision, "inconclusive")
        self.assertIsNone(primary_only.holdback)
        self.assertIsNone(primary_only.system_prompt_holdback)
        self.assertIsNone(primary_only.developer_message_holdback)
        self.assertIsNone(primary_only.stale_holdback)
        self.assertEqual(report.primary, primary_only.primary)
        self.assertIsNone(report.developer_message_primary)
        self.assertEqual((report.holdback.old_issues, report.holdback.new_issues), (70, 600))
        self.assertEqual((report.holdback.old_failures, report.holdback.new_failures), (55, 60))
        self.assertEqual(report.system_prompt_holdback.risk_difference, -1)
        self.assertEqual(report.developer_message_holdback.risk_difference, 0.50)
        self.assertEqual(report.stale_holdback.risk_difference, 1)

    def test_holdback_comparison_keeps_late_regressions_only_within_its_window(self):
        report = read_live(
            (DayCounts(28, 100, 10, 100, 10),),
            ship_day=28,
            system_prompt_holdback_days=(
                DayCounts(27, 10, 10, 90, 0),
                DayCounts(28, 10, 0, 90, 45),
                DayCounts(41, 10, 2, 90, 45),
                DayCounts(42, 10, 10, 90, 0),
            ),
            developer_message_holdback_days=(
                DayCounts(27, 10, 10, 90, 0),
                DayCounts(28, 10, 5, 90, 0),
                DayCounts(41, 10, 5, 90, 0),
                DayCounts(42, 10, 0, 90, 90),
            ),
        )
        held = report.system_prompt_holdback
        self.assertEqual((held.old_issues, held.old_failures), (20, 2))
        self.assertEqual((held.new_issues, held.new_failures), (180, 90))
        self.assertAlmostEqual(held.risk_difference, 0.40)
        developer_held = report.developer_message_holdback
        self.assertEqual((developer_held.old_issues, developer_held.old_failures), (20, 10))
        self.assertEqual((developer_held.new_issues, developer_held.new_failures), (180, 0))
        self.assertEqual(developer_held.risk_difference, -0.50)

    def test_developer_message_holdback_requires_a_shipment_day(self):
        with self.assertRaisesRegex(ValueError, "require a shipment day"):
            read_live(
                (),
                developer_message_holdback_days=(DayCounts(1, 10, 5, 90, 0),),
            )

    def test_repeated_reads_control_false_stops_and_detect_the_planned_effect(self):
        null = simulate(new_risk=0.10, seed=9400)
        effect = simulate(new_risk=0.04, seed=9401)
        for scenario, counts in (("null", null), ("60% reduction", effect)):
            for rule, count in zip(("sequential", "fixed test daily", "fixed test day 28"), counts):
                print(f"{scenario}, {rule}: {rate(count)}", flush=True)

        self.assertGreater(null[1], 124, "fixed-horizon negative control did not show inflation")
        self.assertLessEqual(null[2], 124, "the day-28-only control was itself miscalibrated")
        self.assertLessEqual(null[0], 124, "too many false sequential benefit stops")
        self.assertGreaterEqual(effect[0], 1_600, "too few sequential stops at the planned effect")


if __name__ == "__main__":
    unittest.main()
