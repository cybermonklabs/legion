"""Compare production answers with the frozen search baseline."""

from datetime import datetime, timezone
from statistics import mean

from quality_run import MODES, baseline_label, standing_request
from quality_score import (TOP, UngradedItems, boot_ci, bootstrap_summary, format_failed_counts, prepare_rankings,
                           print_run_details, score_runs)
from quality_set import item_key

BASELINE_CUT = datetime(2026, 11, 23, 20, 57, tzinfo=timezone.utc)
REFERENCE_BAR_QUESTION_ID = "P28"


def later_label(mode):
    return f"later-{mode}"


def date_exclusions(later, items, keep_item):
    """Find post-baseline items before taking the first ten retained results."""
    late, unknown = set(), set()
    dates = {}
    for run in later.values():
        for line in run.lines:
            kept = 0
            for hit in line["results"]:
                key = item_key(hit["kind"], hit["id"])
                if not keep_item(key):
                    continue
                if key not in dates:
                    dates[key] = items.created_at(key)
                at = dates[key]
                if at is None:
                    unknown.add(key)
                elif at > BASELINE_CUT:
                    late.add(key)
                    continue
                kept += 1
                if kept == TOP:
                    break  # The rest of this ranking cannot affect any outcome measure.
    return late, unknown


def _percent(share):
    return f"{100 * share:.3g}%"


def _difference(values, seed, scale=1, unit=""):
    if not values:
        return "n/a (n=0)"
    estimate, lo, hi = boot_ci(values, seed=seed)
    return f"{estimate * scale:+.3f}{unit} [95% CI {lo * scale:+.3f}, {hi * scale:+.3f}]{unit} (n={len(values)})"


def _misses(ids, baseline, later, agent, seed):
    before = [1 - int(baseline[qid]["success@3"]) for qid in ids]
    after = [1 - int(later[qid]["success@3"]) for qid in ids]
    a, b, size = sum(before), sum(after), len(ids)
    changes = [right - left for left, right in zip(before, after, strict=True)]
    if agent and not size:
        return "No relevant item in top 3: baseline 0 of 0 (n/a), later 0 of 0 (n/a), target n/a, paired difference n/a"
    if agent:
        # Integer comparison avoids rounding a target before checking it.
        target = _percent(a / (2 * size))
        met = 2 * b <= a
        counts = f"baseline {a} of {size} ({_percent(a / size)}), later {b} of {size} ({_percent(b / size)})"
        difference = _difference(changes, seed, scale=100, unit=" pp")
    else:
        target = a // 2
        met = b <= target
        counts = f"baseline {a} of {size}, later {b} of {size}"
        difference = _difference(changes, seed, scale=size)
    return (f"No relevant item in top 3: {counts}, target {target} ({'met' if met else 'not met'}), "
            f"paired difference {difference}")


def _ndcg(ids, baseline, later, measure, seed):
    before = [baseline[qid][measure] for qid in ids]
    after = [later[qid][measure] for qid in ids]
    pairs = [b - a for a, b in zip(before, after, strict=True) if a is not None and b is not None]

    def estimate(values):
        known = [value for value in values if value is not None]
        return f"{mean(known):.2f} (n={len(known)})" if known else "n/a (n=0)"

    return (f"{measure}: baseline {estimate(before)}, later {estimate(after)}, "
            f"paired difference {_difference(pairs, seed)}")


def _print_failed_queries(label, failed_queries):
    for qid, requests in failed_queries.items():
        attempts = "; ".join(
            f"try {number}: " + (request.get("error") or f"HTTP {request['status']}")
            for number, request in enumerate(requests, 1)
        )
        print(f"  {label} failed query {qid}: {attempts}")


def report_outcome(query_set, version_one, runs, judge_id, grades, *, run_removals, keep_item, seed):
    options = dict(run_removals=run_removals, keep_item=keep_item)
    rankings = prepare_rankings(query_set, runs, **options)
    eligible = {
        query.id for query in version_one.queries if query.part == "a" and any(
            (grade := grades.get((query.id, key))) is not None and grade >= 2 and rankings.kept(key)
            for key in query.pool
        )
    }
    # Compare each mode with its own baseline. Keyword-only hits must not change the full-search ideal.
    scored = {}
    missing = set()
    for mode in MODES:
        pair = {label: runs[label] for label in (baseline_label(mode), later_label(mode))}
        try:
            scored.update(score_runs(query_set, pair, judge_id, grades, seed=seed, **options))
        except UngradedItems as error:
            missing.update(error.pairs)
    if missing:
        raise UngradedItems(missing)

    reruns = sorted(line["id"] for line in runs[baseline_label("full")].lines
                    if len(line["requests"]) == 2 and standing_request(line) is not None)
    print(f"Baseline full_rerun used: {', '.join(reruns) or 'none'}")
    print(f"{bootstrap_summary(query_set.version, seed)}, 95% paired intervals")
    for mode in MODES:
        sides = {"baseline": scored[baseline_label(mode)], "later": scored[later_label(mode)]}
        before, after = (side.per_query for side in sides.values())
        print(f"Mode: {mode}")
        for label, side in sides.items():
            print_run_details(label, side.degraded, side.agreement)
            _print_failed_queries(label, side.failed_queries)
        for part in "abc":
            rows = [query for query in query_set.queries if query.part == part]
            if not rows:
                continue
            for half, subset in (("whole", rows), ("held-out", [query for query in rows if query.held_out])):
                ids = [query.id for query in subset]
                miss_ids = [qid for qid in ids if part != "a" or qid in eligible]
                failed = format_failed_counts((label, sum(qid in side.failed_queries for qid in ids))
                                              for label, side in sides.items())
                print(f"Part ({part}) {half}:")
                print(f"  {_misses(miss_ids, before, after, part == 'a', seed)}; {failed}")
                for measure in ("nDCG@10", "nDCG@10 (stored)"):
                    print(f"  {_ndcg(ids, before, after, measure, seed)}; {failed}")

    bar = rankings.ranked[later_label("full")].get(REFERENCE_BAR_QUESTION_ID, [])
    grade = grades.get((REFERENCE_BAR_QUESTION_ID, bar[0][0]), None) if bar else "no result"
    print(f"{REFERENCE_BAR_QUESTION_ID} first later full-search result: {'unjudged' if grade is None else grade}")
