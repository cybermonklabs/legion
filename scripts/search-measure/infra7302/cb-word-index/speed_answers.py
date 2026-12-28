#!/usr/bin/env python3
"""Judges the answers of cb-word-index's speed mode for the check cb-search-seed of INFRA-7302.

Reads the speed-answers-*.jsonl files that the Go measurement writes, one line for each arm, set and
form, and compares each answer of the head with its vector arms off (--arm names another arm) with
main's to the same request: the items in order, each with its kind, id and score, and the total, the
reachable count and total_capped. Scores are compared to SCORE_PLACES places.

It judges the fixed list alone (the set LIST): every form of the full search, and the related check's
two statements, the candidate rows of the three meaning arms and the whole answers of the statement
to other projects. The list's keyword forms are compared and printed, not judged. With --rounds it
compares the timed rounds' answers instead and judges nothing: each head arm's in the keyword forms,
and in the full ones those of the arm that sends main's statement.

Equal answers show that the head sends main's statement only where that statement walked a graph,
since two exact reads agree whatever the statements are. So each judged answer names how often its
request scanned each kind's graph of embeddings. For a search and a kind, a graph that one side
scanned and the other did not is a fault of the head. Where neither scanned it the search does not
count for the kind, and where both did it counts. The list proves nothing unless it counts for each
of the three kinds.

An answer that failed or was marked degraded is the same as no answer, not even another such. At the
head it is a failure. At main it leaves nothing to compare with, after the measurement asked again.

Exit 0 where every judged answer is the same, 1 where one differs or one side alone walked a graph, 2 where the answers cannot be
judged: an arm, a form or a text is missing, or the arms sent other requests; and 3 where the list is
void, whatever differs: main answered one of its requests only failed or degraded, or main found no
issue, no ask or no message by meaning alone, that is, with a text no item holds a word of; and 4
where nothing differs, but for some kind no search counts.
"""

import argparse
import json
import sys

MAIN = "main"
OFF_ARM = "head-arms-off"
LIST = "list"
JUDGED = ("full", "related")
MEANING_KINDS = ("issue", "ask", "message")
SCORE_PLACES = 12
SHOWN_DIFFERENCES = 3
SHOWN_HITS = 4
EXITS = {"same": 0, "different": 1, "void": 3, "unwalked": 4}
WALKS = ("both", "neither", "one side")


class Unjudged(Exception):
    pass


def read_answers(paths):
    answers = {}
    for path in paths:
        with open(path, encoding="utf-8") as lines:
            for line in lines:
                record = json.loads(line)
                answers.setdefault(record["build"], {})[(record["phase"], record["search"], record["scope"])] = record
    return answers


def paired(answers, arm, needs):
    """Main's and arm's records of each form of each set, which must be the same forms and texts, and
    the list's of each search that needs names."""
    mains, theirs = answers.get(MAIN, {}), answers.get(arm, {})
    if set(mains) != set(theirs):
        raise Unjudged(f"{MAIN} and {arm} did not both answer {sorted(set(mains) ^ set(theirs))[:3]}")
    if missing := set(needs) - {search for phase, search, _ in mains if phase == LIST}:
        raise Unjudged(f"the list holds no answer of {', '.join(sorted(missing))}")
    for form, main in mains.items():
        if main["requests_sha256"] != theirs[form]["requests_sha256"]:
            raise Unjudged(f"{MAIN} and {arm} were sent other requests in {form}")
        if not main["answers"] or [one["text"] for one in main["answers"]] != [one["text"] for one in theirs[form]["answers"]]:
            raise Unjudged(f"{MAIN} and {arm} did not both answer each text of {form}")
    return [(form, mains[form], theirs[form]) for form in mains]


def rounded(hit):
    kind, item, score, *rest = hit
    return [kind, item, round(score, SCORE_PLACES), *rest]


def differences(main, other):
    """The parts in which two answers differ, and the first hit that does, counted from 1, or None."""
    ours, theirs = ([rounded(hit) for hit in one["hits"]] for one in (main, other))
    parts = []
    if [hit[:2] for hit in ours] != [hit[:2] for hit in theirs]:
        parts.append("the items or their order")
    elif [hit[2] for hit in ours] != [hit[2] for hit in theirs]:
        parts.append("a score")
    elif ours != theirs:
        parts.append("another column")
    parts += [name for name in ("total", "reachable", "total_capped") if main[name] != other[name]]
    if ours == theirs:
        return parts, None
    return parts, next((at for at, (one, two) in enumerate(zip(ours, theirs), 1) if one != two), min(len(ours), len(theirs)) + 1)


def walked(main, theirs, arm):
    """For each kind, how many of the answers that neither side marked had its graph scanned by both
    sides, by neither or by one, and the rise of its scans on each side for each answer."""
    counts, rises = {kind: dict.fromkeys(WALKS, 0) for kind in MEANING_KINDS}, []
    for ours, other in zip(main["answers"], theirs["answers"]):
        if ours.get("mark") or other.get("mark"):
            continue
        if any(set(one.get("graphs") or {}) != set(MEANING_KINDS) for one in (ours, other)):
            raise Unjudged(f"an answer to {ours['text']!r} does not name the scans of each kind's graph")
        rises.append({"text": ours["text"], MAIN: ours["graphs"], arm: other["graphs"]})
        for kind in MEANING_KINDS:
            sides = sum(one["graphs"][kind] > 0 for one in (ours, other))
            counts[kind][("neither", "one side", "both")[sides]] += 1
    return {"graphs": counts, "rises": rises}


def compared(form, main, theirs, arm):
    phase, search, scope = form
    shown, counts = [], dict.fromkeys(("same", "differ", "head_failed_or_degraded", "main_failed_or_degraded"), 0)
    for ours, other in zip(main["answers"], theirs["answers"]):
        parts, first = [], None
        if ours.get("mark"):
            counts["main_failed_or_degraded"] += 1
        elif other.get("mark"):
            counts["head_failed_or_degraded"] += 1
        else:
            parts, first = differences(ours, other)
            counts["differ" if parts else "same"] += 1
            if not parts:
                continue
        shown.append({"text": ours["text"], "differs_in": parts, "from_hit": first, "answers": {MAIN: ours, arm: other}})
    shown.sort(key=lambda one: not one["differs_in"])
    shapes = {of: sorted({one["shape"] for one in record["answers"] if one.get("shape")}) for of, record in ((MAIN, main), (arm, theirs))}
    alone = [hit for one in main["answers"] if one.get("wordless") and not one.get("mark") for hit in one["hits"]]
    judged = phase == LIST and search in JUDGED
    return {"arm": arm, "phase": phase, "search": search, "scope": scope, "judged": judged,
            "compared": len(main["answers"]), **counts, **(walked(main, theirs, arm) if judged else {}), "shapes": shapes, "main_hits_by_meaning_alone": len(alone),
            "main_hits": sum(len(one["hits"]) for one in main["answers"]), "first_that_differ": shown[:SHOWN_DIFFERENCES]}


def found_by_meaning_alone(pairs):
    """For each kind, the first hit of it that main gave a full search of the list whose text no item
    holds a word of."""
    found = {}
    for (phase, search, scope), main, _ in pairs:
        for one in main["answers"] if (phase, search) == (LIST, "full") else ():
            for kind, item, *_ in one["hits"] if one.get("wordless") and not one.get("mark") else ():
                found.setdefault(kind, {"id": item, "text": one["text"], "scope": scope})
    return {kind: found[kind] for kind in MEANING_KINDS if kind in found}


def named(row):
    return f"{row['search']} in {row['scope']}" if row["search"] != "related" else f"related, {row['scope']}"


def print_differences(row):
    for one in row["first_that_differ"]:
        print(f"{row['phase']}, {named(row)}: {one['text']!r}: " +
              (f"differs in {', '.join(one['differs_in'])}" if one["differs_in"] else "not both answered"))
        for arm, answer in one["answers"].items():
            line = answer.get("mark") or f"{len(answer['hits'])} hits, total {answer['total']}, reachable {answer['reachable']}"
            if one["from_hit"]:
                hits = answer["hits"][one["from_hit"] - 1:][:SHOWN_HITS]
                line += f"; from hit {one['from_hit']}: " + (", ".join(" ".join(str(part) for part in hit[:3]) for hit in hits) or "none")
            print(f"  {arm}: {line}")


def print_rows(rows):
    for row in rows:
        print_differences(row)
    for row in rows:
        shapes = " and ".join(f"{arm}'s records name {', '.join(names) or 'no shape'}" for arm, names in row["shapes"].items())
        print(f"{'judged' if row['judged'] else 'not judged'}: {row['phase']}, {named(row)}: {row['same']} of {row['compared']} answers of {row['arm']} "
              f"are main's, {row['differ']} differ, {row['head_failed_or_degraded']} failed or were degraded, {row['main_failed_or_degraded']} more at main; "
              f"main gave {row['main_hits']} hits, {row['main_hits_by_meaning_alone']} by meaning alone" + (f"; {shapes}" if row["search"] != "related" else ""))


def print_walks(rows):
    for row in rows:
        print(f"graphs: {named(row)}: " + "; ".join(
            f"{kind}: " + (", ".join(f"{count} walked by {who}" for who, count in counts.items() if count) or "no answer to compare")
            for kind, counts in row["graphs"].items()))


def compare_rounds(answers, path):
    arms = [arm for arm in answers if arm != MAIN]
    if not arms:
        raise Unjudged("the rounds hold no answer of the head")
    rows = [compared(form, main, theirs, arm) for arm in arms for form, main, theirs in paired(answers, arm, ())
            if form[1] != "full" or arm == OFF_ARM]
    with open(path, "w", encoding="utf-8") as out:
        json.dump({"forms": rows}, out, indent=2)
    print_rows(rows)
    return 0


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--arm", default=OFF_ARM, help="the head's arm to judge; the control judges the one with the vector arms on")
    parser.add_argument("--rounds", action="store_true", help="compare the timed rounds' answers and judge nothing")
    parser.add_argument("--verdict", required=True, help="the JSON verdict to write")
    parser.add_argument("answers", nargs="+")
    args = parser.parse_args()
    try:
        answers = read_answers(args.answers)
        if args.rounds:
            return compare_rounds(answers, args.verdict)
        pairs = paired(answers, args.arm, JUDGED)
        rows = [compared(form, main, theirs, args.arm) for form, main, theirs in pairs]
        found = found_by_meaning_alone(pairs)
    except (Unjudged, OSError, ValueError, KeyError, TypeError) as error:
        print(f"cannot judge the answers: {type(error).__name__}: {error}", file=sys.stderr)
        return 2
    judged = [row for row in rows if row["judged"]]
    failures = [f"{named(row)}: {row['differ']} of {row['compared']} answers of {args.arm} differ from main's, "
                f"{row['head_failed_or_degraded']} failed or were degraded" for row in judged if row["differ"] or row["head_failed_or_degraded"]]
    failures += [f"{named(row)}: the graph of {kind} was scanned by one side alone for {counts['one side']} of {row['compared']} requests, "
                 f"so {args.arm} does not run main's search" for row in judged for kind, counts in row["graphs"].items() if counts["one side"]]
    unwalked = [kind for kind in MEANING_KINDS if not any(row["graphs"][kind]["both"] for row in judged)]
    voids = [f"{named(row)}: main answered {row['main_failed_or_degraded']} of {row['compared']} requests only failed or degraded"
             for row in judged if row["main_failed_or_degraded"]]
    voids += [f"main found no {kind} by meaning alone" for kind in MEANING_KINDS if kind not in found]
    outcome = "void" if voids else "different" if failures else "unwalked" if unwalked else "same"
    verdict = {"arm": args.arm, "outcome": outcome, "voids": voids, "kinds_no_search_counts_for": unwalked, "failures": failures, "main_found_by_meaning_alone": found,
               "full_searches_that_differ": sum(row["differ"] for row in judged if row["search"] == "full"), "forms": rows}
    with open(args.verdict, "w", encoding="utf-8") as out:
        json.dump(verdict, out, indent=2)
    print_rows(rows)
    print_walks(judged)
    for kind, one in found.items():
        print(f"main found the {kind} {one['id']} by meaning alone, in full in {one['scope']}, for {one['text']!r}")
    for failure in failures:
        print("FAIL: " + failure)
    for void in voids:
        print("VOID: " + void)
    for kind in unwalked:
        print(f"UNWALKED: no search had the graph of {kind} walked by both sides, so equal answers prove nothing for it")
    says = {"same": "the same", "unwalked": f"the same, which proves nothing for {', '.join(unwalked)}"}.get(outcome, outcome)
    print(f"VERDICT of the answers: {says}; {args.arm} gave main's answer to "
          f"{sum(row['same'] for row in judged)} of the list's {sum(row['compared'] for row in judged)} judged requests")
    return EXITS[outcome]


if __name__ == "__main__":
    sys.exit(main())
