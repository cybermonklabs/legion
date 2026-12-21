"""Read a live issue-level experiment and its separate post-shipment holdback.

Give each assigned issue one binary failure outcome at a predeclared assessment
age, in its original assigned arm, regardless of whether delivery was verified,
missing, mixed, or stale. Supply daily increments, not cumulative totals. Count
each issue once in the pooled input for its phase; do not recreate pooled counts
from delivery subsets. Primary and holdback enrollments must be disjoint.

For the primary phase, a row's day is the scheduled calendar day when its
finalized outcomes first enter the reader. Day 1 is the experiment's first day,
even if there are no outcomes that day. Supply a zero pooled row for a scheduled
read with no new outcomes. An omitted pooled day makes no look and its error
budget is not transferred. The reader never derives the primary schedule from
delivery subsets, its clock, or the date of the first observed outcome.

Only the pooled assigned-arm counts enter the primary bound. It assumes
independent Bernoulli outcomes with constant risk within each arm and an
outcome-independent schedule of issue inclusion and assessment. For hypothetical
new-to-old failure odds ratio r, conditional on arm sizes and total failures m,
the probability of k new-arm failures is proportional to
C(n_new, k) * C(n_old, m-k) * r**k (Fisher's noncentral hypergeometric law).
At each look, invert the exact lower-tail test to get a
one-sided upper bound for r. The per-look errors are 0.01/21 on days 7–27 and
0.04 on day 28. A union bound gives at least 95% simultaneous coverage over
those calendar looks; taking running minima keeps that coverage. This does
not cover unplanned looks, outcome-dependent inclusion, clustered issues, or
within-arm risk drift. A bound below 1 supports a benefit; reaching day 28
without a crossing is inconclusive, not evidence of no effect.

The optional delivery series describe outcomes by original assignment through
the pooled stopping day, capped at day 28. An issue can enter at most one
surface series; neither surface includes mixed or unknown delivery. An issue
with stale delivery may also appear in a surface series. These comparisons
neither change the stopping decision nor estimate the effect of a surface.

After shipment the holdback uses separate cohorts, indexed by enrollment day
on the same calendar. Enrollment on the shipment day means after the change
ships. A tenth of the assignment buckets keep the old text for new enrollments
on that day and the next 13 days; existing issues keep their assigned arm.
Compare holdback outcomes descriptively overall and by delivery. None of these
comparisons enters the primary stopping decision.
"""

from __future__ import annotations

from bisect import bisect_right
from collections import Counter
from collections.abc import Iterable, Iterator, Mapping, Set
from dataclasses import dataclass, field
from functools import cached_property, lru_cache
import json
from math import comb, exp, fsum, inf, log, nextafter
import re
from typing import Literal


_FIRST_LOOK = 7
_LAST_LOOK = 28
_EARLY_ALPHA_DENOMINATOR = 100 * (_LAST_LOOK - _FIRST_LOOK)
_LAST_ALPHA_DENOMINATOR = 25
_HOLDBACK_DAYS = 14
_BUCKETS = 10_000


def _captured_text(content: object) -> list[str] | None:
    if isinstance(content, str):
        return [content]
    if not isinstance(content, list):
        return None
    texts = []
    for block in content:
        if not isinstance(block, dict) or not isinstance(block.get("text"), str):
            return None
        texts.append(block["text"])
    return texts


def captured_delivery(
    assigned_arm: str,
    verified_body: str | bytes | None,
    *,
    api: str,
    trial_arms: Mapping[str, str] | None,
    expected_arms: Set[str] | None,
) -> Literal["MATCH", "MISMATCH", "UNKNOWN"]:
    """Check one authenticated, reconstructed CAPTURED request, never a hook.

    Supply the preregistered arm inventory and independently loaded text for
    exactly those arms. Supply the body only after verifying capture identity,
    integrity and encoding. An unobserved prefix is unknown.
    """
    if (
        verified_body is None
        or trial_arms is None
        or expected_arms is None
        or len(expected_arms) < 2
        or trial_arms.keys() != expected_arms
        or assigned_arm not in expected_arms
    ):
        return "UNKNOWN"
    assigned_text = trial_arms[assigned_arm]
    alternatives = {text for arm, text in trial_arms.items() if arm != assigned_arm}
    if assigned_text in alternatives:
        return "UNKNOWN"
    try:
        payload = json.loads(verified_body)
    except (ValueError, UnicodeError):
        return "UNKNOWN"
    if not isinstance(payload, dict):
        return "UNKNOWN"

    if api == "anthropic-messages":
        blocks = _captured_text(payload.get("system"))
    elif api in ("openai-responses", "openai-codex-responses", "openai-completions"):
        if any(payload.get(key) is not None for key in ("previous_response_id", "conversation", "prompt")):
            return "UNKNOWN"
        blocks = []
        if "instructions" in payload:
            instructions = _captured_text(payload["instructions"])
            if instructions is None:
                return "UNKNOWN"
            blocks.extend(instructions)
        messages = payload.get("input" if api != "openai-completions" else "messages")
        if not isinstance(messages, list) or not messages:
            return "UNKNOWN"
        leading = True
        for message in messages:
            if not isinstance(message, dict) or message.get("type") in ("item_reference", "compaction", "compaction_summary"):
                return "UNKNOWN"
            if message.get("type") is None and isinstance(message.get("id"), str) and "content" not in message:
                return "UNKNOWN"
            leading = leading and message.get("role") in ("system", "developer")
            if leading:
                block = _captured_text(message.get("content"))
                if block is None:
                    return "UNKNOWN"
                blocks.extend(block)
    else:
        return "UNKNOWN"
    if blocks is None:
        return "UNKNOWN"
    assigned = re.compile(f"(?={re.escape(assigned_text)})") if assigned_text else None
    competitors = [
        (re.compile(f"(?={re.escape(text)})"), len(text)) for text in alternatives if text
    ]
    found = assigned is None
    for block in blocks:
        starts = [hit.start() for hit in assigned.finditer(block)] if assigned else []
        found = found or bool(starts)
        for competitor, length in competitors:
            for hit in competitor.finditer(block):
                at = hit.start()
                prior = bisect_right(starts, at) - 1
                # A smaller phrase within the chosen passage isn't a second arm.
                # A separate or crossing occurrence is a mismatch.
                if prior < 0 or starts[prior] + len(assigned_text) < at + length:
                    return "MISMATCH"
    return "MATCH" if found else "MISMATCH"


@dataclass(frozen=True, slots=True)
class DayCounts:
    """Finalized issue outcomes added to one arm or the other on a calendar day."""

    day: int
    old_issues: int
    old_failures: int
    new_issues: int
    new_failures: int

    def __post_init__(self) -> None:
        if type(self.day) is not int or self.day < 1:
            raise ValueError("day must be a positive calendar-day number")
        for arm, issues, failures in (
            ("old", self.old_issues, self.old_failures),
            ("new", self.new_issues, self.new_failures),
        ):
            if type(issues) is not int or type(failures) is not int or not 0 <= failures <= issues:
                raise ValueError(f"{arm}-arm counts must be integers with 0 <= failures <= issues")


@dataclass(frozen=True, slots=True)
class _Look:
    day: int
    old_issues: int
    new_issues: int
    total_failures: int
    new_failures: int

    @property
    def alpha_denominator(self) -> int:
        return _LAST_ALPHA_DENOMINATOR if self.day == _LAST_LOOK else _EARLY_ALPHA_DENOMINATOR

    def crosses_null(self) -> bool:
        return self.new_failures <= _rejection_cutoff(
            self.old_issues, self.new_issues, self.total_failures, self.alpha_denominator
        )


@dataclass(frozen=True, slots=True)
class UpperBound:
    day: int
    upper_odds_ratio: float


@dataclass(frozen=True)
class SequentialResult:
    decision: Literal["running", "benefit", "inconclusive"]
    stop_day: int | None
    old_issues: int
    old_failures: int
    new_issues: int
    new_failures: int
    _looks: tuple[_Look, ...] = field(repr=False)

    @cached_property
    def bounds(self) -> tuple[UpperBound, ...]:
        """Approximate upper odds ratios, through the last primary read.

        Use the exact decision, not the displayed bound, to stop the test.
        """
        upper = inf
        bounds = []
        for look in self._looks:
            estimate = _invert_upper_bound(look)
            # Rounding the inversion must not display a crossing the exact tail did not make.
            estimate = min(estimate, nextafter(1.0, 0.0)) if look.crosses_null() else max(estimate, 1.0)
            upper = min(upper, estimate)
            bounds.append(UpperBound(look.day, upper))
        return tuple(bounds)


@dataclass(frozen=True, slots=True)
class OutcomeComparison:
    old_issues: int
    old_failures: int
    new_issues: int
    new_failures: int

    @property
    def risk_difference(self) -> float | None:
        """New minus old failure rate, or unknown when either arm has no outcomes."""
        if not self.old_issues or not self.new_issues:
            return None
        return self.new_failures / self.new_issues - self.old_failures / self.old_issues


@dataclass(frozen=True, slots=True)
class LiveReading:
    primary: SequentialResult
    holdback: OutcomeComparison | None = None
    system_prompt_primary: OutcomeComparison | None = None
    developer_message_primary: OutcomeComparison | None = None
    stale_primary: OutcomeComparison | None = None
    system_prompt_holdback: OutcomeComparison | None = None
    developer_message_holdback: OutcomeComparison | None = None
    stale_holdback: OutcomeComparison | None = None
    unverified_children_by_root: dict[str | None, int] = field(default_factory=dict)


def _ordered_days(days: Iterable[DayCounts]) -> Iterator[DayCounts]:
    previous_day = 0
    for row in days:
        if row.day <= previous_day:
            raise ValueError("supply at most one row per day in increasing calendar order")
        previous_day = row.day
        yield row


def _support(old_issues: int, new_issues: int, total_failures: int) -> tuple[int, int]:
    return max(0, total_failures - old_issues), min(new_issues, total_failures)


@lru_cache(maxsize=4096)
def _rejection_cutoff(
    old_issues: int, new_issues: int, total_failures: int, alpha_denominator: int
) -> int:
    """Largest count whose conditional lower tail at odds ratio 1 is below alpha."""
    low, high = _support(old_issues, new_issues, total_failures)
    if low == high:
        return low - 1
    denominator = comb(old_issues + new_issues, total_failures)
    cumulative = 0
    for k in range(low, high):
        cumulative += comb(new_issues, k) * comb(old_issues, total_failures - k)
        if cumulative * alpha_denominator >= denominator:
            return k - 1
    return high - 1


def _log_sum_exp(values: list[float]) -> float:
    peak = max(values)
    return peak + log(fsum(exp(value - peak) for value in values))


def _invert_upper_bound(look: _Look) -> float:
    low, high = _support(look.old_issues, look.new_issues, look.total_failures)
    if look.new_failures == high:
        return inf

    # Relative log weights avoid evaluating enormous binomial coefficients or powers.
    log_coefficients = [0.0]
    for k in range(low, high):
        numerator = (look.new_issues - k) * (look.total_failures - k)
        denominator = (k + 1) * (look.old_issues - look.total_failures + k + 1)
        log_coefficients.append(log_coefficients[-1] + log(numerator) - log(denominator))

    observed_index = look.new_failures - low
    split = observed_index + 1

    def log_tail_odds(log_odds_ratio: float) -> float:
        weights = [
            coefficient + (index - observed_index) * log_odds_ratio
            for index, coefficient in enumerate(log_coefficients)
        ]
        return _log_sum_exp(weights[:split]) - _log_sum_exp(weights[split:])

    # The lower-tail probability decreases in the odds ratio, from 1 to 0.
    target = -log(look.alpha_denominator - 1)
    left, right = -1.0, 1.0
    while log_tail_odds(left) < target:
        left *= 2
    while log_tail_odds(right) > target:
        right *= 2
    for _ in range(52):
        middle = (left + right) / 2
        if log_tail_odds(middle) > target:
            left = middle
        else:
            right = middle
    return exp(right)


def confidence_sequence(days: Iterable[DayCounts]) -> SequentialResult:
    """Apply the exact stopping rule to pooled outcomes by original assignment."""
    old_issues = new_issues = old_failures = new_failures = 0
    looks: list[_Look] = []
    decision: Literal["running", "benefit", "inconclusive"] = "running"
    stop_day: int | None = None
    for row in _ordered_days(days):
        if row.day <= _LAST_LOOK:
            old_issues += row.old_issues
            new_issues += row.new_issues
            old_failures += row.old_failures
            new_failures += row.new_failures
            if row.day >= _FIRST_LOOK:
                look = _Look(row.day, old_issues, new_issues, old_failures + new_failures, new_failures)
                looks.append(look)
                if look.crosses_null():
                    decision, stop_day = "benefit", row.day
                    break
        if row.day >= _LAST_LOOK:
            decision, stop_day = "inconclusive", _LAST_LOOK
            break
    return SequentialResult(decision, stop_day, old_issues, old_failures, new_issues, new_failures, tuple(looks))


def in_holdback(bucket: int, *, days_since_ship: int) -> bool:
    """Say whether a newly enrolled issue with this stable bucket keeps the old text."""
    if type(bucket) is not int or not 0 <= bucket < _BUCKETS:
        raise ValueError("assignment bucket must be an integer in [0, 10000)")
    if type(days_since_ship) is not int:
        raise ValueError("days_since_ship must be an integer calendar-day offset")
    return 0 <= days_since_ship < _HOLDBACK_DAYS and bucket < _BUCKETS // 10


def _compare_days(
    days: Iterable[DayCounts], *, first_day: int, last_day: int
) -> OutcomeComparison | None:
    old_issues = new_issues = old_failures = new_failures = 0
    for row in _ordered_days(days):
        if row.day > last_day:
            break
        if row.day >= first_day:
            old_issues += row.old_issues
            new_issues += row.new_issues
            old_failures += row.old_failures
            new_failures += row.new_failures
    if not (old_issues or new_issues):
        return None
    return OutcomeComparison(old_issues, old_failures, new_issues, new_failures)


def read_live(
    primary_days: Iterable[DayCounts],
    *,
    ship_day: int | None = None,
    holdback_days: Iterable[DayCounts] = (),
    system_prompt_primary_days: Iterable[DayCounts] = (),
    developer_message_primary_days: Iterable[DayCounts] = (),
    stale_primary_days: Iterable[DayCounts] = (),
    system_prompt_holdback_days: Iterable[DayCounts] = (),
    developer_message_holdback_days: Iterable[DayCounts] = (),
    stale_holdback_days: Iterable[DayCounts] = (),
    unverified_children: Iterable[tuple[str, str | None]] = (),
) -> LiveReading:
    """Stop using only primary_days, with one outcome per assigned issue.

    Supply unverified child journal observations as (session ID, process
    root ID), using None when there is no single root. A session with
    conflicting root IDs is counted once under None, never in an arm.
    """
    roots: dict[str, str | None] = {}
    for session, root in unverified_children:
        roots[session] = root if roots.get(session, root) == root else None
    primary = confidence_sequence(primary_days)
    primary_end = primary.stop_day or _LAST_LOOK
    holdback = system_prompt_holdback = developer_message_holdback = stale_holdback = None
    if ship_day is None:
        if any(
            next(iter(days), None) is not None
            for days in (
                holdback_days,
                system_prompt_holdback_days,
                developer_message_holdback_days,
                stale_holdback_days,
            )
        ):
            raise ValueError("holdback outcomes require a shipment day")
    else:
        if type(ship_day) is not int or ship_day < 1:
            raise ValueError("ship_day must be a positive calendar-day number")
        holdback_end = ship_day + _HOLDBACK_DAYS - 1
        holdback = _compare_days(holdback_days, first_day=ship_day, last_day=holdback_end)
        system_prompt_holdback = _compare_days(
            system_prompt_holdback_days, first_day=ship_day, last_day=holdback_end
        )
        developer_message_holdback = _compare_days(
            developer_message_holdback_days, first_day=ship_day, last_day=holdback_end
        )
        stale_holdback = _compare_days(stale_holdback_days, first_day=ship_day, last_day=holdback_end)
    return LiveReading(
        primary=primary,
        holdback=holdback,
        system_prompt_primary=_compare_days(
            system_prompt_primary_days, first_day=1, last_day=primary_end
        ),
        developer_message_primary=_compare_days(
            developer_message_primary_days, first_day=1, last_day=primary_end
        ),
        stale_primary=_compare_days(stale_primary_days, first_day=1, last_day=primary_end),
        system_prompt_holdback=system_prompt_holdback,
        developer_message_holdback=developer_message_holdback,
        stale_holdback=stale_holdback,
        unverified_children_by_root=dict(Counter(roots.values())),
    )
