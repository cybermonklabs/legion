"""Compare production answers with the frozen search baseline."""

from datetime import datetime, timezone
from statistics import mean

from quality_output import PublicOutput, choice, message, phrase
from quality_run import MODES, baseline_label, standing_request
from quality_score import (TOP, UngradedItems, boot_ci, bootstrap_summary, prepare_rankings, print_run_details,
                           public_failed_counts, query_half_summary, score_runs, tuning_ids_text)
from quality_set import item_key

BASELINE_CUT = datetime(2026, 11, 23, 20, 57, tzinfo=timezone.utc)
REFERENCE_BAR_QUESTION_ID = "P28"


def later_label(mode):
    return f"later-{mode}"


def date_exclusions(later, items, keep_item, cut, *, gone=None):
    """Find items created after cut and, with gone, why Dispatch no longer returns an item, before
    taking the first ten retained results. A deleted item is removed; an item that answers 404 keeps
    its place. A cut of None removes no item for its creation time."""
    late, unknown, missing = set(), set(), {}
    dates = {}
    for run in later.values():
        for line in run.lines:
            kept = 0
            for hit in line["results"]:
                key = item_key(hit["kind"], hit["id"])
                if not keep_item(key):
                    continue
                reason = gone(key) if gone is not None else None
                if reason is not None:
                    missing[key] = reason
                if reason == "deleted":
                    continue
                if cut is not None and reason is None:
                    if key not in dates:
                        dates[key] = items.created_at(key)
                    at = dates[key]
                    if at is None:
                        unknown.add(key)
                    elif at > cut:
                        late.add(key)
                        continue
                kept += 1
                if kept == TOP:
                    break
    return late, unknown, missing


def _percent(share):
    return message("{:.3g}%", 100 * share)


def _difference(values, seed, scale=1, *, percentage_points=False):
    if not values:
        return phrase("n/a (n=0)")
    estimate, lo, hi = boot_ci(values, seed=seed)
    unit = phrase(" pp") if percentage_points else phrase("")
    return message("{:+.3f}{} [95% CI {:+.3f}, {:+.3f}]{} (n={})",
                   estimate * scale, unit, lo * scale, hi * scale, unit, len(values))


def _misses(ids, baseline, later, agent, seed):
    before = [1 - int(baseline[qid]["success@3"]) for qid in ids]
    after = [1 - int(later[qid]["success@3"]) for qid in ids]
    a, b, size = sum(before), sum(after), len(ids)
    changes = [right - left for left, right in zip(before, after, strict=True)]
    if agent and not size:
        return phrase("No relevant item in top 3: baseline 0 of 0 (n/a), later 0 of 0 (n/a), target n/a, paired difference n/a")
    if agent:

        target = _percent(a / (2 * size))
        met = 2 * b <= a
        counts = message("baseline {} of {} ({}), later {} of {} ({})", a, size, _percent(a / size),
                         b, size, _percent(b / size))
        difference = _difference(changes, seed, scale=100, percentage_points=True)
    else:
        target = a // 2
        met = b <= target
        counts = message("baseline {} of {}, later {} of {}", a, size, b, size)
        difference = _difference(changes, seed, scale=size)
    return message("No relevant item in top 3: {}, target {} ({}), paired difference {}",
                   counts, target, phrase("met") if met else phrase("not met"), difference)


def _ndcg(ids, baseline, later, measure, seed):
    before = [baseline[qid][measure] for qid in ids]
    after = [later[qid][measure] for qid in ids]
    pairs = [b - a for a, b in zip(before, after, strict=True) if a is not None and b is not None]

    def estimate(values):
        known = [value for value in values if value is not None]
        return message("{:.2f} (n={})", mean(known), len(known)) if known else phrase("n/a (n=0)")

    return message("{}: baseline {}, later {}, paired difference {}",
                   choice(measure, ("nDCG@10", "nDCG@10 (stored)")), estimate(before), estimate(after),
                   _difference(pairs, seed))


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

    writer = PublicOutput(print)
    protected = query_set.version >= 3
    reruns = sorted(line["id"] for line in runs[baseline_label("full")].lines
                    if len(line["requests"]) == 2 and standing_request(line) is not None)
    if protected:
        summary = query_half_summary(query_set, reruns)
        writer.line(message("Baseline full_rerun used, tuning: {}", tuning_ids_text(summary["tuning"])))
        writer.line(message("Baseline full_rerun used, held-out: {}", summary["held_out"]))
    else:
        print(f"Baseline full_rerun used: {', '.join(reruns) or 'none'}")
    writer.line(message("{}, 95% paired intervals", bootstrap_summary(query_set.version, seed)))
    for mode in MODES:
        sides = {phrase("baseline"): scored[baseline_label(mode)], phrase("later"): scored[later_label(mode)]}
        before, after = (side.per_query for side in sides.values())
        writer.line(message("Mode: {}", choice(mode, MODES)))
        for label, side in sides.items():
            print_run_details(label, side.degraded, side.agreement, side.rerank_fallback, out=writer)
            if protected:
                summary = query_half_summary(query_set, side.failed_queries)
                writer.line(message("  {} failed queries, tuning: {}", label, tuning_ids_text(summary["tuning"])))
                writer.line(message("  {} failed queries, held-out: {}", label, summary["held_out"]))
            else:
                _print_failed_queries(label, side.failed_queries)
        for part in "abc":
            rows = [query for query in query_set.queries if query.part == part]
            if not rows:
                continue
            for half, subset in (("whole", rows), ("held-out", [query for query in rows if query.held_out])):
                ids = [query.id for query in subset]
                miss_ids = [qid for qid in ids if part != "a" or qid in eligible]
                failed = public_failed_counts((label, sum(qid in side.failed_queries for qid in ids))
                                              for label, side in sides.items())
                writer.line(message("Part ({}) {}:", choice(part, ("a", "b", "c")), choice(half, ("whole", "held-out"))))
                writer.line(message("  {}; {}", _misses(miss_ids, before, after, part == "a", seed), failed))
                for measure in ("nDCG@10", "nDCG@10 (stored)"):
                    writer.line(message("  {}; {}", _ndcg(ids, before, after, measure, seed), failed))

    if protected:
        return
    bar = rankings.ranked[later_label("full")].get(REFERENCE_BAR_QUESTION_ID, [])
    grade = grades.get((REFERENCE_BAR_QUESTION_ID, bar[0][0]), None) if bar else "no result"
    print(f"{REFERENCE_BAR_QUESTION_ID} first later full-search result: {'unjudged' if grade is None else grade}")
