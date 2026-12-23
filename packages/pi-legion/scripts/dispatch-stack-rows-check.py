#!/usr/bin/env python3
import os
import sys
import xml.etree.ElementTree as ElementTree

RECORDS = "extensions/controller-start-omp-records.test.ts"
HANDOVER = "extensions/controller-start-omp-handover-live.test.ts"
REFUSAL = "extensions/controller-start-omp-reread-refusal.test.ts"
ROWS = (
    (RECORDS,
     "a person's requests are labelled issues on a real Dispatch, and the first model request after "
     "a compaction, a resume and a new session holds the open one and the ones closed since the last "
     "read with their outcomes"),
    (HANDOVER,
     "a person's message that the listener hands from the controller's dead session to the session "
     "replacing it reaches the new session's model"),
    (HANDOVER,
     "a person's request waits in the relay while Dispatch cannot answer the read of its stored copy, "
     "and reaches the model after recovery"),
    (REFUSAL,
     "a re-read that Dispatch refuses says that the records could not be read, and the next request "
     "reads them again"),
)
FILES = " and ".join(dict.fromkeys(file for file, _ in ROWS))
USAGE = "usage: dispatch-stack-rows-check.py <Bun's JUnit report> | --list"


def say(text):
    print(f"dispatch-stack-rows-check: {text}", file=sys.stderr)


def tests(root):
    """(file, name, testcase) of each test of the report, its name its describes' and its own."""
    stack = [(iter(top), [], top.get("file", "")) for top in root.findall("testsuite")]
    while stack:
        children, describes, file = stack[-1]
        child = next(children, None)
        if child is None:
            stack.pop()
        elif child.tag == "testsuite":
            stack.append((iter(child), [*describes, child.get("name", "")], child.get("file", file)))
        elif child.tag == "testcase":
            yield child.get("file", file), " > ".join([*describes, child.get("name", "")]), child


def outcome(case):
    if case.find("failure") is not None or case.find("error") is not None:
        return "failed"
    skipped = case.find("skipped")
    if skipped is not None:
        return "to do" if skipped.get("message") == "TODO" else "skipped"
    return "passed"


def main(argv):
    if argv[1:] == ["--list"]:
        for file, row in ROWS:
            print(f"{file}\t{row}")
        return 0
    if len(argv) != 2 or argv[1].startswith("-"):
        say(USAGE)
        return 2
    report = argv[1]
    try:
        root = ElementTree.parse(report).getroot()
    except (ElementTree.ParseError, OSError, ValueError, LookupError) as error:
        say(f"the report {report} cannot be read: {error}")
        return 2
    if root.tag != "testsuites":
        say(f"the report {report} has the root <{root.tag}>, not Bun's <testsuites>")
        return 2

    found = {row: [] for row in ROWS}
    for file, name, case in tests(root):
        for row in ROWS:
            if (file == row[0] or file.endswith("/" + row[0])) and name == row[1]:
                found[row].append(outcome(case))

    strict = bool(os.environ.get("CI"))
    failures, notes = [], []
    for row in ROWS:
        got, title = found[row], f"{row[1]} ({row[0]})"
        if not got:
            failures.append(f"absent from the report, so renamed or removed (write its name into ROWS "
                            f"again): {title}")
        elif len(got) > 1:
            failures.append(f"in the report {len(got)} times ({', '.join(got)}): {title}")
        elif got[0] == "failed":
            failures.append(f"failed: {title}")
        elif got[0] != "passed":
            (failures if strict else notes).append(f"{got[0]}, so it did not run: {title}")

    for note in notes:
        say(f"outside CI a row skips where LEGION_TEST_OMP or LEGION_TEST_NATS_URL is unset, so this "
            f"passes: a row of {FILES} that runs on a real Dispatch is {note}")
    if failures:
        for failure in failures:
            say(f"a row of {FILES} that runs on a real Dispatch is {failure}")
        if strict and any(", so it did not run" in failure for failure in failures):
            say("each needs LEGION_E2E_DISPATCH_STACK=1 (the target's env), LEGION_TEST_OMP, "
                "LEGION_TEST_NATS_URL and DISPATCH_TEST_DATABASE_URL")
        return 1
    ran = len(ROWS) - len(notes)
    say(f"{ran} of the {len(ROWS)} rows of {FILES} that run on a real Dispatch ran and passed")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
