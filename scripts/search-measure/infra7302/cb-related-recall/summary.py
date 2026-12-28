import json
from pathlib import Path
import re
import sys


SCORING = "TestRelatedRecallOnDuplicates"
LOAD = "TestLoadRelatedRecallCorpus"
RESULT = re.compile(
    r"recall result on the load .*: of the (\d+) pairs whose target is open, "
    r"the check's keyword query lists (\d+), main's ranking (\d+), "
    r"the old 40-word OR query (\d+)$"
)
COUNT = re.compile(
    r"main's ranking lists the target for (\d+) of the (\d+) pairs whose target is open, "
    r"want DISPATCH_RECALL_MAIN_COUNT's (\d+), the count the floor's ratio was fitted to$"
)
SOURCE = re.compile(r"\b[^\s/:]+\.go:\d+: ")
EVENT = re.compile(r"^=== (?:RUN|CONT|NAME|PAUSE) +([^ ]+)\s*$")
TERMINAL = re.compile(r"^\s*--- (PASS|FAIL|SKIP): ([^ ]+) \(")


def inspect(text, status, test, control):
    lines = text.replace("\x16", "").replace("\r", "").splitlines()
    current = ""
    own = []
    runs = passes = fails = skips = own_fails = 0
    process_errors = []
    for line in lines:
        event = EVENT.match(line)
        if event:
            current = event[1].split("/", 1)[0]
            if re.match(r"^=== RUN +" + re.escape(test) + r"$", line):
                runs += 1
            continue
        terminal = TERMINAL.match(line)
        if terminal:
            outcome, name = terminal.groups()
            fails += outcome == "FAIL"
            skips += outcome == "SKIP"
            passes += outcome == "PASS" and name == test
            own_fails += outcome == "FAIL" and name == test
            current = ""
            continue
        if re.match(r"^(?:panic:|fatal error:|FAIL:)", line) or re.search(r": (?:connect to drop|drop dispatch_recall)", line):
            process_errors.append(line)
        if current == test:
            own.append(line)

    results = [line for line in own if "recall result on the load" in line]
    ready = [line for line in own if "recall load ready:" in line]
    floor = [line for line in own if "under the floor of" in line]
    main_count = [line for line in own if "want DISPATCH_RECALL_MAIN_COUNT's" in line]
    counts = None
    if len(results) == 1:
        matched = RESULT.search(results[0])
        if matched:
            counts = dict(zip(("open_pairs", "head", "main", "old"), map(int, matched.groups())))
    count_failure = None
    if len(main_count) == 1:
        matched = COUNT.search(main_count[0])
        if matched:
            count_failure = dict(zip(("actual", "open_pairs", "expected"), map(int, matched.groups())))
    actual_count_failure = (
        counts is not None and count_failure is not None
        and count_failure["actual"] == counts["main"]
        and count_failure["open_pairs"] == counts["open_pairs"]
        and count_failure["actual"] != count_failure["expected"]
    )

    unexpected = []
    for line in own:
        source = SOURCE.search(line)
        if not source or line in floor or line in main_count:
            continue
        message = line[source.end():]
        if not any(message.startswith(prefix) for prefix in (
            "storetest:", "loaded ", "kept the load as ", "copied the kept load ",
            "recall load ready:", "target among the three related items", "pairs replayed:",
            "recall result on the load ",
        )) and not re.match(r'\S+-\d+ "', message):
            unexpected.append(line)

    measured = len(results) == 1 and counts is not None if test == SCORING else len(ready) == 1
    passed = status == 0 and runs == 1 and passes == 1 and fails == skips == 0 and measured and not process_errors and not floor and not main_count
    caught = (
        status == 1 and runs == 1 and passes == 0 and fails == own_fails == 1 and skips == 0
        and test == SCORING and measured and not process_errors and not unexpected
        and ((control == "recency" and len(floor) == 1 and not main_count)
             or (control == "omit-target-markdown" and actual_count_failure and len(floor) <= 1))
    )
    return {
        "test": test,
        "control": control or "none",
        "test_exit": status,
        "runs": runs,
        "passes": passes,
        "fails": fails,
        "skips": skips,
        "result_lines": len(results),
        "ready_lines": len(ready),
        "floor_lines": len(floor),
        "main_count_lines": len(main_count),
        "main_count_failure": count_failure,
        "counts": counts,
        "verdict": "PASS" if passed else "FAIL",
        "control_outcome": "caught" if caught else "inconclusive" if control else "not requested",
        "unexpected_errors": process_errors + unexpected,
        "evidence": [line for line in own if any(marker in line for marker in (
            "kept the load as", "copied the kept load", "loaded ", "recall load ready:",
            "target among the three related items", "pairs replayed:", "recall result on the load",
            "under the floor of", "want DISPATCH_RECALL_MAIN_COUNT's",
        ))] + [line for line in lines if TERMINAL.match(line) or line in ("PASS", "FAIL")],
    }


def main():
    if len(sys.argv) != 6:
        print("usage: summary.py <test.log> <test exit> <test name> <control or none> <output directory>", file=sys.stderr)
        return 64
    log, status, test, control, out = sys.argv[1:]
    if test not in (SCORING, LOAD) or control not in ("none", "recency", "omit-target-markdown"):
        return 64
    control = "" if control == "none" else control
    result = inspect(Path(log).read_text(), int(status), test, control)
    destination = Path(out)
    (destination / "summary.json").write_text(json.dumps(result, indent=2) + "\n")
    if result["counts"] is not None:
        (destination / "main-count.txt").write_text(str(result["counts"]["main"]) + "\n")
    identity = destination / "identity.txt"
    if identity.exists():
        print(identity.read_text(), end="")
    for line in result["evidence"]:
        print(line)
    print("test exit {test_exit}; RUN lines {runs}, PASS lines {passes}, FAIL lines {fails}, SKIP lines {skips}".format(**result))
    print("verdict: {verdict}: {test}; result lines {result_lines}, load-ready lines {ready_lines}".format(**result))
    if control:
        print("control {control}: {control_outcome}; floor lines {floor_lines}, main count lines {main_count_lines}, unexpected errors {errors}".format(errors=len(result["unexpected_errors"]), **result))
    return 0 if result["verdict"] == "PASS" else 1


if __name__ == "__main__":
    sys.exit(main())
