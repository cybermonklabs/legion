"""Score ranked search answers using one judge's grades."""

import math
import random
from collections import Counter
from collections.abc import Mapping
from dataclasses import dataclass
from itertools import islice

from quality_run import standing_request
from quality_output import choice, join, message, phrase
from quality_set import CLASSES, Diagnostic, diagnostic_id, item_key, item_owner, with_diagnostics

TOP = 10
GAINS = (0, 1, 3, 7)
MEASURES = ("success@1", "success@3", "success@10", "MRR@10", "nDCG@10", "nDCG@10 (stored)")
HALVES = (("held-out", True), ("tuning", False), ("whole", None))
BOOTSTRAP_RESAMPLES = 2000


class ScoreRefused(ValueError):
    """The supplied answers or judgments cannot be scored together."""


class UngradedItems(ScoreRefused):
    def __init__(self, pairs, *, held_out_ids=()):
        self.pairs = frozenset(pairs)
        lines = [f"Ungraded items ({len(self.pairs)}):"]
        visible = [(qid, key) for qid, key in sorted(self.pairs) if qid not in held_out_ids]
        lines.extend(f"{qid} {key}" for qid, key in visible)
        held_out = len(self.pairs) - len(visible)
        if held_out:
            lines.append(f"Ungraded items, held-out: {held_out}")
        super().__init__("\n".join(lines))
        with_diagnostics(self, Diagnostic("judgments", f"Ungraded items ({len(self.pairs)})"))


@dataclass(frozen=True)
class Estimate:
    n: int
    mean: float | None
    lo: float | None
    hi: float | None


@dataclass
class ScoredSide:
    judge_id: str
    seed: int
    per_query: dict
    first_relevant_rank: dict
    degraded: int
    failed_queries: dict
    agreement: dict
    rerank_fallback: int

    @property
    def failed(self):
        return len(self.failed_queries)

    def summarize(self, query_set):
        return _summarize(query_set, self.per_query, self.seed)


def query_half_summary(query_set, query_ids):
    """List tuning IDs in order and count held-out IDs without naming them."""
    v3 = query_set.version >= 3
    tuning_ids = {query.id for query in query_set.queries if not query.held_out} if v3 else ()
    tuning, held_out = [], 0
    for query in query_set.queries:
        if query.id in query_ids:
            if query.held_out:
                held_out += 1
            else:
                tuning.append(query.id)
    return {"tuning": [diagnostic_id(qid, blind_gate=v3, query_ids=tuning_ids) for qid in sorted(tuning)],
            "held_out": held_out}


def group_failure_counts(query_set, failed_queries):
    counts = Counter()
    for query in query_set.queries:
        if query.id in failed_queries:
            for query_class in (None, query.query_class):
                counts[query.part, query_class, "whole"] += 1
                half = "held-out" if query.held_out else "tuning"
                counts[query.part, query_class, half] += 1
    return counts


def format_failed_counts(counts):
    return ", ".join(f"{label + ' ' if label else ''}failed {count}" for label, count in counts)


def public_failed_counts(counts):
    return join(message("{} failed {}", label, count) if label else message("failed {}", count)
                for label, count in counts)


def tuning_ids_text(ids):
    return join(ids) if ids else phrase("none")



def print_run_details(label, degraded, agreement, rerank_fallback, *, out=None):
    if out is not None:
        out.line(message("  {}: degraded {}, rerank_fallback {}", label, degraded, rerank_fallback))
        for field, (relevant, total) in agreement.items():
            out.line(message("  {} {} items graded 2 or 3: {} of {} graded", label,
                             choice(field, ("opened", "named"), "item count"), relevant, total))
        return
    print(f"  {label}: degraded {degraded}, rerank_fallback {rerank_fallback}")
    for field, (relevant, total) in agreement.items():
        print(f"  {label} {field} items graded 2 or 3: {relevant} of {total} graded")


def weighted_kappa(a, b):
    """Return linear weighted kappa, or None when expected disagreement is zero."""
    if len(a) != len(b):
        raise ValueError("weighted kappa requires paired grades")
    if not a:
        return None
    counts_a, counts_b = Counter(a), Counter(b)
    observed = sum(abs(x - y) for x, y in zip(a, b))
    expected = sum(abs(x - y) * nx * ny for x, nx in counts_a.items() for y, ny in counts_b.items())

    return 1 - observed * len(a) / expected if expected else None


def bootstrap_summary(version, seed):
    return message("Set version {}, bootstrap seed {}, {} resamples", version, seed, BOOTSTRAP_RESAMPLES)


def boot_ci(values, *, seed=7):
    """Return the mean and the 95% percentile interval over query resamples."""
    values = [value for value in values if value is not None]
    if not values:
        return None, None, None
    n = BOOTSTRAP_RESAMPLES
    rng = random.Random(seed)
    size = len(values)
    means = sorted(sum(values[rng.randrange(size)] for _ in values) / size for _ in range(n))
    return sum(values) / size, means[int(0.025 * n)], means[int(0.975 * n) - 1]


def _dcg(grades):
    return sum(GAINS[grade] / math.log2(rank + 1) for rank, grade in enumerate(grades[:TOP], 1))


def _ndcg(ranked, pool):
    ideal = _dcg(sorted(pool.values(), reverse=True))
    return _dcg(ranked) / ideal if ideal > 0 else None


def merge_candidate(pairs, pair, hit):
    """Keep the first hit with a block reference, or a hit over a pool-only pair."""
    previous = pairs.get(pair)
    if previous is None or (hit is not None and not (previous.get("block_id") or previous.get("block_sha256"))):
        pairs[pair] = hit


@dataclass
class PreparedRankings:
    lines: dict
    stored: dict
    ranked: dict
    kept: object

    def candidates(self):
        """Map each scored pair to its result, or None for a pool-only pair."""
        pairs = {(qid, key): None for qid, keys in self.stored.items() for key in keys}
        for rows in self.ranked.values():
            for qid, results in rows.items():
                for key, result in results:
                    merge_candidate(pairs, (qid, key), result)
        return pairs


def validate_run_queries(query_set, runs, *, blind_gate=False):
    """Require every run, including each baseline mode, to cover the scored set."""
    query_ids = {query.id for query in query_set.queries}
    errors = []
    diagnostics = []
    for label, run in runs.items():
        answer_rows = {line["id"]: number for number, line in enumerate(run.lines, 2)}
        for qid in sorted(answer_rows.keys() - query_ids):
            display_id = diagnostic_id(qid, blind_gate=blind_gate)
            errors.append(f"{label}: answer for query {display_id} not in the set")
            diagnostics.append(Diagnostic("saved run", "answer not in the set", row=answer_rows[qid], query_id=qid))
        missing = sorted(query_ids - answer_rows.keys())
        if missing:
            missing_ids = ", ".join(diagnostic_id(qid, blind_gate=blind_gate) for qid in missing)
            errors.append(f"{label}: missing queries: {missing_ids}")
            diagnostics.extend(Diagnostic("saved run", "missing answer", query_id=qid) for qid in missing)
    if errors:
        raise with_diagnostics(ScoreRefused("\n".join(errors)), *diagnostics)


def keep_items(runs, removed_owners, owner_of=None):
    """Make one owner cache and keep rule for all uses of a group of runs."""
    removed_owners = set(removed_owners)
    if not removed_owners:
        return lambda key: True

    owners = {}
    for run in runs:
        for line in run.lines:
            for result in line["results"]:
                if result.get("owner"):
                    owners[item_key(result["kind"], result["id"])] = result["owner"]

    def lookup(key):
        if key not in owners:
            owners[key] = owner_of(key) if owner_of else None
        return owners[key]

    def kept(key):
        return item_owner(key, lookup) not in removed_owners

    return kept


def prepare_rankings(query_set, runs, *, run_removals: Mapping[str, set[str]] | None = None, keep_item=None):
    """Apply owner and run-specific exclusions before taking each ranking's top ten."""
    validate_run_queries(query_set, runs)
    if run_removals is None:
        run_removals = {}
    elif not isinstance(run_removals, Mapping):
        raise TypeError("run_removals must map run labels to sets of item keys")
    kept = keep_item or (lambda key: True)
    lines = {label: {line["id"]: line for line in run.lines} for label, run in runs.items()}
    queries = {query.id: query for query in query_set.queries}


    stored = {}
    ranked = {label: {} for label in runs}
    for qid, query in queries.items():
        stored[qid] = [key for key in query.pool if kept(key)]
        for label, by_id in lines.items():
            line = by_id[qid]
            results = line["results"] if standing_request(line) is not None else []
            keyed = ((item_key(result["kind"], result["id"]), result) for result in results)
            excluded = run_removals.get(label, ())
            ranked[label][qid] = list(islice((row for row in keyed if row[0] not in excluded and kept(row[0])), TOP))
    return PreparedRankings(lines, stored, ranked, kept)


def score_runs(query_set, runs, judge_id, judgments, *,
               run_removals: Mapping[str, set[str]] | None = None, keep_item=None, seed=7):
    """Score saved runs on one shared pool using only this judge's grades."""
    prepared = prepare_rankings(query_set, runs, run_removals=run_removals, keep_item=keep_item)
    lines, ranked = prepared.lines, prepared.ranked
    queries = {query.id: query for query in query_set.queries}
    pools, stored = {}, {}
    missing = set()
    for qid, stored_keys in prepared.stored.items():
        keys = set(stored_keys)
        for rows in ranked.values():
            keys.update(key for key, _ in rows[qid])
        grades = {}
        for key in keys:
            pair = qid, key
            if pair not in judgments:
                missing.add(pair)
                continue
            grade = judgments[pair]
            if grade is None:
                grade = 0
            if type(grade) is not int or not 0 <= grade <= 3:
                raise ScoreRefused(f"{qid} {key}: expected a grade from 0 to 3")
            grades[key] = grade
        pools[qid] = grades
        stored[qid] = {key: grades[key] for key in stored_keys if key in grades}
    if missing:
        raise UngradedItems(missing)

    agreement = {}
    for field, parts in (("opened", ("a", "c")), ("named", ("b",))):
        known = [
            grade for query in queries.values() if query.part in parts
            for key in getattr(query, field)
            if (grade := judgments.get((query.id, key))) is not None and prepared.kept(key)
        ]
        agreement[field] = (sum(grade >= 2 for grade in known), len(known))

    scored = {}
    for label, run in runs.items():
        per_query, ranks, failed_queries = {}, {}, {}
        degraded = rerank_fallback = 0
        for qid in queries:
            line = lines[label][qid]
            request = standing_request(line)
            if request is None:
                failed_queries[qid] = line["requests"]
            if run.mode == "full" and request is not None:
                degraded += bool(request.get("degraded"))
                rerank_fallback += bool(request.get("rerank_fallback"))
            keys = [key for key, _ in ranked[label][qid]]
            grades = [pools[qid][key] for key in keys]
            rank = next((i for i, grade in enumerate(grades, 1) if grade >= 2), None)
            ranks[qid] = rank
            per_query[qid] = {
                "success@1": float(rank == 1),
                "success@3": float(rank is not None and rank <= 3),
                "success@10": float(rank is not None),
                "MRR@10": 1 / rank if rank else 0.0,
                "nDCG@10": _ndcg(grades, pools[qid]),

                "nDCG@10 (stored)": _ndcg([stored[qid].get(key, 0) for key in keys], stored[qid]),
            }
        scored[label] = ScoredSide(judge_id, seed, per_query, ranks, degraded, failed_queries, agreement,
                                   rerank_fallback)
    return scored


def paired_differences(query_set, a, b, *, seed=None, measures=MEASURES, halves=HALVES, exclude_queries=()):
    """Summarize b minus a on included queries with both measures defined."""
    if a.judge_id != b.judge_id:
        raise ScoreRefused(f"cannot compare judges {a.judge_id} and {b.judge_id}")
    if seed is None:
        if a.seed != b.seed:
            raise ScoreRefused("sides have different bootstrap seeds; specify a comparison seed")
        seed = a.seed
    differences = {}
    for qid, left in a.per_query.items():
        if qid in exclude_queries or qid not in b.per_query:
            continue
        right = b.per_query[qid]
        differences[qid] = {name: right[name] - left[name]
                            if None not in (left[name], right[name]) else None for name in measures}
    return _summarize(query_set, differences, seed, measures=measures, halves=halves)


def _summarize(query_set, per_query, seed, *, measures=MEASURES, halves=HALVES):
    if query_set.half == "tuning":
        halves = tuple((half, held_out) for half, held_out in halves if half == "tuning")
    groups = {}
    for part in ("a", "b", "c"):
        rows = [query for query in query_set.queries if query.part == part]
        if not rows:
            continue
        for query_class in (None, *CLASSES):
            selected = [query for query in rows if query_class is None or query.query_class == query_class]
            if not selected:
                continue
            for half, held_out in halves:
                ids = [query.id for query in selected if query.id in per_query
                       and (held_out is None or query.held_out == held_out)]
                estimates = {}
                for name in measures:
                    values = [per_query[qid][name] for qid in ids if per_query[qid][name] is not None]
                    estimates[name] = Estimate(len(values), *boot_ci(values, seed=seed))
                groups[part, query_class, half] = estimates
    return groups
