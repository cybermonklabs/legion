#!/usr/bin/env python3
"""The comparer of cb-keyword-equal: judges the head's keyword read against the base's, record by record.

  verdict SAMPLE QUERIES REFERENCE CANDIDATE REFERENCE_AGAIN TABLE
      judges each record from the three passes, writes a line for each to TABLE, and prints every
      verdict, each path's count and the minimum of each path that the head changes
  witnesses CONTROL QUERIES REFERENCE SUBSET
      writes to SUBSET the queries on which CONTROL's mutation must show, up to MOST_WITNESSES
  control CONTROL SUBSET REFERENCE ANSWERS
      holds the mutated head's answers to differ there, as CONTROLS says

A record passes where the two reference reads agree and the candidate has the same rows of the BM25
read and the same page, both in the reference's order, with the same total, total_capped and reachable.

verdict exits 0 where every record passes and each changed path has its minimum. Else its exit is
the first of these that holds:
  2  an answer is missing or malformed, so there is nothing to judge
  3  a transaction did not import the snapshot
  1  a candidate differs from its reference
  5  two reference reads disagree
  4  a read was cancelled or failed
  6  a changed path is under its minimum
control exits 0 where the mutation is caught, 1 where it is not, or where the sample holds no record
that can show it, and 2 where it cannot judge. A usage error exits 64.
"""

import collections
import hashlib
import json
import sys

import replace

LEAST = 50
MOST_WITNESSES = 40
DEPTH = 100
CONTROL_KIND = "message"
OUTCOMES = ("ok", "import", "cancelled", "failed")
CHANGED = {"named_key": "a named issue key", "capped_count": "the capped count"}
PATHS = {
    "named_key": "a named issue key, on the page or held to the query's match",
    "named_key_tested": "  of them, held to the query's match (a quote, an exclusion or an OR)",
    "named_key_kept": "  of those, with the named issue on the page",
    "named_key_left_out": "  of those, on the first page and with the named issue left out",
    "named_key_elsewhere": "an issue key alone among plain words, of an issue that the page does not hold",
    "narrow": "narrow",
    "wide": "wide",
    "single_statement": "single statement",
    "one_project": "one project",
    "several_projects": "several projects",
    "condition_first": "condition-first",
    "negated_condition": "negated condition",
    "broadened": "the broadened second read",
    "capped_count": "the capped count",
    "title_list_full": f"a kind's title list at its depth of {DEPTH}",
    "no_row": "no row found, which counts for no path",
}


class Fault(Exception):
    pass


def lists_at_depth(answer, name):
    counts = collections.Counter(row.rsplit(" ", 1)[0] for row in answer["read"])
    return {kind for kind, count in counts.items() if kind.startswith(name + " ") and count >= DEPTH}


def names_an_issue(record):
    return bool(record["draws"][0]["names"])


def named_issue_on_page(record, answer):
    names = record["draws"][0]["names"]
    return any(row["kind"] == "issue" and row["id"] in names for row in answer["rows"])


def paths_of(record, answer):
    """The paths that a read of the base took for a record."""
    if not answer["rows"]:
        return ["no_row"]
    query = record["draws"][0]
    named, tested, on_page = names_an_issue(record), answer["key_tested"], named_issue_on_page(record, answer)
    held = {
        "named_key": named and (tested or on_page),
        "named_key_tested": named and tested,
        "named_key_kept": named and tested and on_page,
        "named_key_left_out": named and tested and query["offset"] == 0 and not on_page,
        "named_key_elsewhere": named and not tested and not on_page,
        "narrow": answer["path"] == "narrow",
        "wide": answer["path"] == "wide",
        # Neither build splits a read by kind.
        "single_statement": True,
        "one_project": bool(query.get("project")),
        "several_projects": bool(query.get("projects")),
        "condition_first": answer["conditions"] and answer["words"] and not answer["negated"],
        "negated_condition": answer["negated"],
        "broadened": answer["broadened"],
        "capped_count": answer["total_capped"],
        "title_list_full": bool(lists_at_depth(answer, "title")),
    }
    return [path for path in PATHS if held.get(path)]


def differences(reference, candidate):
    """How a read differs from its reference: which rows, their order alone, or a count."""
    found = []
    page = [[(row["kind"], row["id"]) for row in answer["rows"]] for answer in (reference, candidate)]
    for name, first, second in (("read", reference["read"], candidate["read"]), ("page", *page)):
        if collections.Counter(first) != collections.Counter(second):
            found.append(name)
        elif first != second and "order" not in found:
            found.append("order")
    if page[0] == page[1] and [row["score"] for row in reference["rows"]] != [row["score"] for row in candidate["rows"]]:
        found.append("score")
    found += [name for name in ("total", "total_capped", "reachable") if reference[name] != candidate[name]]
    return found


def judge(reference, candidate, again):
    """The verdict of a record, and what it rests on."""
    outcomes = [answer["outcome"] for answer in (reference, candidate, again)]
    for bad in ("import", "cancelled", "failed"):
        if bad in outcomes:
            passes = [name for name, found in zip(("reference", "candidate", "reference again"), outcomes) if found == bad]
            return bad, passes
    if apart := differences(reference, again):
        return "references disagree", apart
    if apart := differences(reference, candidate):
        return "differs", apart
    return "pass", []


EXITS = (("import", 3), ("differs", 1), ("references disagree", 5), ("cancelled", 4), ("failed", 4))

# The controls, each a mutation of the head (controls/<name>.patch): the records that must show it,
# what a caught one differs in, and whether every one of them must differ or one is enough.
CONTROLS = {
    "body-scan-99": (
        lambda record, answer: answer["words"] and not answer["conditions"] and f"keyword {CONTROL_KIND}" in lists_at_depth(answer, "keyword"),
        lambda apart: "read" in apart, True),
    "named-key": (
        lambda record, answer: answer["key_tested"] and named_issue_on_page(record, answer),
        lambda apart: "page" in apart, True),
    "capped-count": (
        lambda record, answer: answer["total_capped"] and any(row.split(" ")[1] != "comment" for row in answer["read"]),
        lambda apart: "total" in apart, False),
    "swapped-rows": (
        lambda record, answer: len(answer["rows"]) > 1 and record["draws"][0]["offset"] == 0
        and len({row.split(" ")[0] for row in answer["read"][:2]}) == 1,
        lambda apart: apart == ["order"], False),
}


def answers_of(path, records):
    answers = {}
    for answer in replace.read_lines(path):
        if answer.get("outcome") not in OUTCOMES or answer.get("id") in answers:
            raise Fault(f"{path} holds an unknown outcome or a second answer: {str(answer)[:200]}")
        answers[answer["id"]] = answer
    ids = {record["id"] for record in records}
    if missing := sorted(ids - set(answers)):
        raise Fault(f"{path} has no answer for {len(missing)} of {len(ids)} records, such as {missing[0]}")
    return answers


def verdict(sample_path, queries_path, reference_path, candidate_path, again_path, table_path):
    sample = {record["id"]: record for record in replace.read_sample(replace.read_bytes(sample_path), sample_path)}
    records = replace.read_lines(queries_path)
    if {record["id"] for record in records} != set(sample) or len(records) != len(sample):
        raise Fault(f"{queries_path} does not hold each record of {sample_path} once")
    passes = [answers_of(path, records) for path in (reference_path, candidate_path, again_path)]
    verdicts, paths, noted = collections.Counter(), collections.Counter(), collections.Counter()
    with open(table_path, "w", encoding="utf-8") as table:
        columns = ("record", "verdict", "differs in", "draw", "paths", "candidate's path", "rows of the read", "rows of the page",
                   "total", "capped", "reachable", "reference ms", "candidate ms", "reference again ms", "error")
        table.write("\t".join(columns) + "\n")
        for record in records:
            reference, candidate, again = (answers[record["id"]] for answers in passes)
            found, why = judge(reference, candidate, again)
            taken = paths_of(record, reference) if reference["outcome"] == "ok" else []
            verdicts[found] += 1
            paths.update(taken)
            noted["the candidate took another path"] += reference["path"] != candidate["path"]
            noted["the candidate broadened otherwise"] += reference["broadened"] != candidate["broadened"]
            line = [record["id"], found, ",".join(why), record["draw"], ",".join(taken), candidate["path"], len(reference["read"]),
                    len(reference["rows"]), reference["total"], reference["total_capped"], reference["reachable"],
                    *(f"{answer['took_us'] / 1000:.1f}" for answer in (reference, candidate, again)),
                    " | ".join(sorted({answer["error"].replace("\n", " ") for answer in (reference, candidate, again) if answer.get("error")}))]
            table.write("\t".join(map(str, line)) + "\n")
            print(f"{record['id']}: {found}{' (' + ', '.join(why) + ')' if why else ''}; {', '.join(taken) or 'no path'}; "
                  f"{len(reference['rows'])} rows of {reference['total']}")
    print(f"\n{len(records)} records: " + ", ".join(f"{name} {count}" for name, count in verdicts.most_common()))
    print("seconds of reads: " + ", ".join(
        f"{name} {sum(answer['took_us'] for answer in answers.values()) / 1e6:.0f}" for name, answers in zip(("reference", "candidate", "reference again"), passes)))
    print("; ".join(f"{name}: {count}" for name, count in noted.items()))
    print("records by the path that the base's read took:")
    for path, name in PATHS.items():
        print(f"  {name}: {paths[path]}")
    exits = [code for name, code in EXITS if verdicts[name]]
    for path, name in CHANGED.items():
        held = next(iter(sample.values()))["population"][path]
        least = min(LEAST, held)
        met = least > 0 and paths[path] >= least
        print(f"minimum of {name}: {paths[path]} records, {'at least' if met else 'UNDER'} {least} "
              f"(production held {held} in the sample's 24 hours)")
        if not met:
            exits.append(6)
    print("every record passes and each changed path has its minimum" if not exits else f"no pass: exit {exits[0]}")
    return exits[0] if exits else 0


def witnesses(control, queries_path, reference_path, subset_path):
    shows, _, _ = CONTROLS[control]
    records = replace.read_lines(queries_path)
    answers = answers_of(reference_path, records)
    able = [record for record in records if answers[record["id"]]["outcome"] == "ok" and shows(record, answers[record["id"]])]
    able.sort(key=lambda record: hashlib.sha256(record["id"].encode()).hexdigest())
    replace.write_lines(subset_path, able[:MOST_WITNESSES])
    print(f"{control}: {len(able)} records can show it; {min(len(able), MOST_WITNESSES)} are read again")
    if not able:
        print(f"{control}: NOT CAUGHT: the sample holds no record that can show it")
        return 1
    return 0


def control(name, subset_path, reference_path, answers_path):
    _, caught_in, every = CONTROLS[name]
    records = replace.read_lines(subset_path)
    if not records:
        raise Fault(f"{subset_path} holds no record")
    references, answers = answers_of(reference_path, records), answers_of(answers_path, records)
    caught = 0
    for record in records:
        answer = answers[record["id"]]
        if answer["outcome"] != "ok":
            raise Fault(f"the mutated head's read of {record['id']} ended {answer['outcome']}: {answer.get('error')}")
        apart = differences(references[record["id"]], answer)
        shown = caught_in(apart)
        caught += shown
        reference = references[record["id"]]
        print(f"{name}: {record['id']}: {'differs in ' + ', '.join(apart) if apart else 'the same'}; "
              f"total {reference['total']} and {answer['total']}, reachable {reference['reachable']} and {answer['reachable']}, "
              f"rows of the read {len(reference['read'])} and {len(answer['read'])}")
    passed = caught == len(records) if every else caught > 0
    print(f"{name}: {'caught' if passed else 'NOT CAUGHT'}: {caught} of {len(records)} records differ as they must"
          f"{', and every one must' if every else ''}")
    return 0 if passed else 1


COMMANDS = {"verdict": (verdict, 6), "witnesses": (witnesses, 4), "control": (control, 4)}


def main(arguments):
    command, takes = COMMANDS.get(arguments[0], (None, 0)) if arguments else (None, 0)
    if command is None or len(arguments) != takes + 1 or (command is not verdict and arguments[1] not in CONTROLS):
        print(__doc__, file=sys.stderr)
        return 64
    try:
        return command(*arguments[1:])
    except (Fault, replace.Refused, OSError, ValueError, KeyError, TypeError) as error:
        print(f"compare.py {arguments[0]} cannot judge: {type(error).__name__}: {error}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
