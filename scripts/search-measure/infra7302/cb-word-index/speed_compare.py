#!/usr/bin/env python3
"""Judges the times of cb-word-index's speed rounds for the check cb-search-seed of INFRA-7302.

Reads the PRESENT_RESULT lines of each round's test log, one for each arm, round and form, and pools
each form's timed requests over the rounds. A form passes where each limit that a set holds it to
holds (SETS):

  first   the head, whose embedding calls for one text all take the same time as main's:
          p95 at most MOST_RATIO times main's, in every form
  second  the head whose second embedding call for a text has a draw of its own:
          p95 at most MOST_P95_MS, in every form
  third   the head with its vector arms off, with the first set's delays:
          p95 at most MOST_RATIO times main's, in the forms of the full search in which both sides
          walked the same graphs of embeddings: elsewhere the times say nothing about the walk

A form of the third set in which one side alone walked a kind's graph is a miss: that arm does not
run main's search. Where no form is left the set judges nothing, and the reading is void. --any-walk,
for a smoke, whose database is too small for a walk, judges those forms by their times alone.

With --off it judges the third set alone, over the rounds of main and that arm.

An answer of the head that failed or was marked degraded counts as slower than each limit: its time
is infinite. Main's keep the time measured. Both are counted with their reasons. It prints for each
arm the count, p50, p95 and p99, each head arm's ratio to main, the time until the embedding was in
hand, and how much of the request at the p95 that time was; and, not judged, the plain head's p95 in
ms and the third set's keyword forms.

With --add-ms N, the control, N ms are added to each of the head's request times first.
Exit 0 where every form passes, 1 where one misses a limit, 2 where the rounds cannot be judged: an
arm, a form or a round with no record, fewer than LEAST_REQUESTS requests, or arms that did not send
the same texts with the same delays. Exit 3 where the reading is void.
"""

import argparse
import collections
import json
import math
import sys

from compare import percentile, read_results

MAIN = "main"
OFF_ARM = "head-arms-off"
MOST_RATIO = 1.10
MOST_P95_MS = 1000.0
LEAST_REQUESTS = 400

ARMS = (MAIN, "head", "head-two-draws", OFF_ARM)
ARMS_OF_OFF = (MAIN, OFF_ARM)
FORMS = (
    ("full", "one project"),
    ("full", "every project"),
    ("keywords", "one project"),
    ("keywords", "every project"),
)
FULL_FORMS = tuple(form for form in FORMS if form[0] == "full")
# Each set: its name, the arm it judges, whether that arm's p95 is held to main's or to a time, and
# the forms.
SETS = (
    ("first set", "head", "main", FORMS),
    ("second set", "head-two-draws", "ms", FORMS),
    ("third set", OFF_ARM, "main", FULL_FORMS),
)
QUANTILES = (("p50", 0.5), ("p95", 0.95), ("p99", 0.99))


class Unjudged(Exception):
    pass


def record_of(records, arm, phase, search, scope):
    record = records.get((arm, phase, search, scope))
    if record is None:
        raise Unjudged(f"no record of {arm} for {search} in {scope} in {phase}")
    return record


def one_plan(records):
    """The rounds and the one version and list of requests that all of records name."""
    if not records:
        raise Unjudged("the logs hold no record")
    plans = {(record["version"], record["requests_sha256"]) for record in records.values()}
    if len(plans) != 1:
        raise Unjudged(f"the rounds did not all send one list of requests under one version: {sorted(plans)}")
    return sorted({phase for (_, phase, _, _) in records}), plans.pop()


def pooled(records, rounds, arms, add_ms):
    """Each arm's requests of each form over the rounds: (ms, embedding ms or None, mark) triples."""
    pools = {}
    for search, scope in FORMS:
        for arm in arms:
            requests = []
            for phase in rounds:
                record = record_of(records, arm, phase, search, scope)
                if record["drawn_ms"] != record_of(records, MAIN, phase, search, scope)["drawn_ms"]:
                    raise Unjudged(f"{arm} was not given main's embedding delays for {search} in {scope} in {phase}")
                times, marks = record["times_ms"], record["marks"]
                embeds = record["embed_ms"] if search == "full" else [None] * len(times)
                if not len(times) == len(embeds) == len(marks) == len(record["drawn_ms"]):
                    raise Unjudged(f"{arm}'s record of {search} in {scope} in {phase} holds lists of different lengths")
                for ms, embed, mark in zip(times, embeds, marks):
                    if arm != MAIN:
                        ms = math.inf if mark else ms + add_ms
                    requests.append((ms, embed, mark))
            if len(requests) < LEAST_REQUESTS:
                raise Unjudged(f"{arm} has {len(requests)} requests of {search} in {scope}, fewer than {LEAST_REQUESTS}")
            pools[(search, scope, arm)] = requests
    return pools


def reading(requests):
    times = [ms for ms, _, _ in requests]
    row = {"requests": len(times), "marks": dict(collections.Counter(mark for _, _, mark in requests if mark))}
    row |= {f"{name}_ms": percentile(times, share) for name, share in QUANTILES}
    embeds = [embed for _, embed, _ in requests if embed is not None]
    if embeds:
        row |= {f"embed_{name}_ms": percentile(embeds, share) for name, share in QUANTILES[:2]}
        row["embed_ms_of_p95_request"] = next(embed for ms, embed, _ in requests if ms == row["p95_ms"])
    return row


def walks_of(records, rounds, search, scope):
    """For each kind, how often main and OFF_ARM scanned its graph in a form's timed requests."""
    sums = [collections.Counter() for _ in (MAIN, OFF_ARM)]
    for phase in rounds:
        found = [record_of(records, arm, phase, search, scope)["graphs"] for arm in (MAIN, OFF_ARM)]
        for total, graphs in zip(sums, found):
            total.update(graphs)
        if set(found[0]) != set(found[1]) or not found[0]:
            raise Unjudged(f"{MAIN} and {OFF_ARM} do not name the scans of the same graphs for {search} in {scope} in {phase}")
    return {kind: (sums[0][kind], sums[1][kind]) for kind in sorted(sums[0])}


def third_set(walks):
    """The forms the third set is judged over, and a failure for each graph that one side alone walked."""
    walked = [form for form, kinds in walks.items() if any(main and head for main, head in kinds.values())]
    faults = [f"third set, {search} in {scope}: the graph of {kind} was scanned {main} times by {MAIN} and {head} times by {OFF_ARM}, "
              "so it does not run main's search"
              for (search, scope), kinds in walks.items() for kind, (main, head) in kinds.items() if bool(main) != bool(head)]
    return walked, faults


def judge(readings, arms, third):
    failures = []
    for name, arm, limit, forms in SETS:
        for search, scope in (third if arm == OFF_ARM else forms) if arm in arms else ():
            p95, main_p95 = (readings[(search, scope, of)]["p95_ms"] for of in (arm, MAIN))
            if limit == "ms" and p95 > MOST_P95_MS:
                failures.append(f"{name}, {search} in {scope}: the limit in ms: p95 of {arm} is {p95:.1f} ms, past {MOST_P95_MS:.0f} ms")
            if limit == "main" and p95 > MOST_RATIO * main_p95:
                failures.append(f"{name}, {search} in {scope}: the limit against main: p95 of {arm} is {p95:.1f} ms, "
                                f"{p95 / main_p95:.3f} times main's {main_p95:.1f} ms, past {MOST_RATIO:.2f}")
    return failures


HEADER = ["search", "scope", "arm", "requests", "failed or degraded", "p50 ms", "p95 ms", "p99 ms", "p50 to main", "p95 to main",
          "p99 to main", "embed p50 ms", "embed p95 ms", "embed ms of the p95 request"]


def table(readings):
    def cell(value, places=1):
        return "-" if value is None else f"{value:.{places}f}"

    rows = [HEADER]
    for (search, scope, arm), row in readings.items():
        main = readings[(search, scope, MAIN)]
        quantiles = [f"{name}_ms" for name, _ in QUANTILES]
        rows.append([search, scope, arm, str(row["requests"]), str(sum(row["marks"].values())), *(cell(row[name]) for name in quantiles),
                     *(cell(None if arm == MAIN else row[name] / main[name], 3) for name in quantiles),
                     *(cell(row.get(name)) for name in ("embed_p50_ms", "embed_p95_ms", "embed_ms_of_p95_request"))])
    return rows


def finite(value):
    """value with each infinite time, which JSON cannot hold, as null."""
    if isinstance(value, dict):
        return {key: finite(item) for key, item in value.items()}
    if isinstance(value, list):
        return [finite(item) for item in value]
    return None if isinstance(value, float) and math.isinf(value) else value


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--off", action="store_true", help=f"judge the third set alone, over {MAIN} and {OFF_ARM}")
    parser.add_argument("--any-walk", action="store_true", help="a smoke: judge the third set's forms whatever graphs they walked")
    parser.add_argument("--add-ms", type=float, default=0, metavar="N", help="the control: add N ms to each of the head's times")
    parser.add_argument("--table", required=True, help="the TSV table to write")
    parser.add_argument("--verdict", required=True, help="the JSON verdict to write")
    parser.add_argument("logs", nargs="+")
    args = parser.parse_args()
    arms = ARMS_OF_OFF if args.off else ARMS
    try:
        records = {key[:4]: record for key, record in read_results(args.logs).items()}
        rounds, (version, requests_sha256) = one_plan(records)
        readings = {key: reading(requests) for key, requests in pooled(records, rounds, arms, args.add_ms).items()}
        walks = {form: walks_of(records, rounds, *form) for form in FULL_FORMS}
        third, faults = (list(FULL_FORMS), []) if args.any_walk else third_set(walks)
        failures = faults + judge(readings, arms, third)
        rows = table(readings)
    except (Unjudged, OSError, ValueError, KeyError, TypeError, ZeroDivisionError) as error:
        print(f"cannot judge the rounds: {type(error).__name__}: {error}", file=sys.stderr)
        return 2
    with open(args.table, "w", encoding="utf-8") as out:
        out.writelines("\t".join(row) + "\n" for row in rows)
    verdict = {
        "most_ratio": MOST_RATIO, "most_p95_ms": MOST_P95_MS, "version": version, "requests_sha256": requests_sha256, "rounds": rounds,
        "added_ms": args.add_ms, "failures": failures, "holds": not failures and bool(third),
        "third_set_judged_over": [f"{search} in {scope}" for search, scope in third],
        "graphs_scanned": {f"{search} in {scope}": {kind: {MAIN: main, OFF_ARM: head} for kind, (main, head) in kinds.items()}
                           for (search, scope), kinds in walks.items()},
        "readings": [{"search": search, "scope": scope, "arm": arm, **row} for (search, scope, arm), row in readings.items()],
    }
    with open(args.verdict, "w", encoding="utf-8") as out:
        json.dump(finite(verdict), out, indent=2, allow_nan=False)
    for (search, scope, arm), row in readings.items():
        for mark, count in sorted(row["marks"].items()):
            print(f"{arm}, {search} in {scope}: {count} of {row['requests']} answers {mark}: "
                  f"{'timed as measured' if arm == MAIN else 'counted slower than each limit'}")
    for search, scope in FORMS:
        if "head" in arms:
            print(f"not judged: {search} in {scope}: p95 of the plain head in the first set is {readings[(search, scope, 'head')]['p95_ms']:.1f} ms")
        if (search, scope) not in FULL_FORMS:
            p95, main_p95 = (readings[(search, scope, arm)]["p95_ms"] for arm in (OFF_ARM, MAIN))
            print(f"not judged: {search} in {scope}: p95 of {OFF_ARM} is {p95:.1f} ms, {p95 / main_p95:.3f} times main's")
    widths = [max(len(row[column]) for row in rows) for column in range(len(HEADER))]
    for row in rows:
        print("  ".join(cell.ljust(width) for cell, width in zip(row, widths)).rstrip())
    print(f"measurement version {version}, {len(rounds)} rounds of the list with sha256 {requests_sha256}, "
          f"{args.add_ms:g} ms added to the head's times")
    for (search, scope), kinds in walks.items():
        print(f"graphs: {search} in {scope}: " + ", ".join(f"{kind} scanned {main} times by {MAIN} and {head} by {OFF_ARM}" for kind, (main, head) in kinds.items()) +
              f": {'judged' if (search, scope) in third else 'not judged'} in the third set")
    for failure in failures:
        print("FAIL: " + failure)
    if args.off:
        print("an early reading of the third set alone, which decides nothing: the reading that decides runs every set")
    print("VERDICT of the times: " + (
        f"{len(failures)} misses" if failures else "within every limit" if third else "void: in no form of the third set did both sides walk a graph"))
    return 1 if failures else 0 if third else 3


if __name__ == "__main__":
    sys.exit(main())
