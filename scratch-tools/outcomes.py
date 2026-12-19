#!/usr/bin/env python3
"""Scratch (INFRA-8856 c-cases-kept): print each case of a Playwright report as
`project<TAB>file<TAB>titles<TAB>outcome`, outcome one of passed, failed, skipped, flaky.

A path is a JSON report (`--reporter=json`, test.outputs/playwright-report.json) or a blob report
zip (`--reporter=blob`), read from its report.jsonl events. With two paths, compare them case by
case and print each difference; exit 1 on one.
"""
import json
import sys
import zipfile

STATUS = {"expected": "passed", "unexpected": "failed", "flaky": "flaky", "skipped": "skipped"}


def from_json(report):
    cases = {}

    def walk(suite, file, titles):
        file = suite.get("file") or file
        here = titles + ([suite["title"]] if suite.get("title") and suite.get("title") != file else [])
        for spec in suite.get("specs", []):
            for test in spec.get("tests", []):
                key = (test.get("projectName", ""), file, " > ".join(here + [spec["title"]]))
                cases[key] = STATUS.get(test.get("status"), test.get("status"))
        for child in suite.get("suites", []):
            walk(child, file, here)

    for suite in report.get("suites", []):
        walk(suite, suite.get("file", ""), [])
    return cases


def from_blob(path):
    with zipfile.ZipFile(path) as z:
        name = next(n for n in z.namelist() if n.endswith(".jsonl"))
        lines = z.read(name).decode().splitlines()
    tests = {}
    results = {}

    def walk(suite, project, file, titles):
        # A project's top-level suites are its spec files (title: the file's path from the
        # config's testDir); each suite under one is a describe.
        if file is None:
            file, here = suite.get("title", ""), []
        else:
            here = titles + [suite.get("title", "")]
        for entry in suite.get("entries", []) + suite.get("tests", []) + suite.get("suites", []):
            if "testId" in entry:
                tests[entry["testId"]] = (project, file, " > ".join(here + [entry["title"]]), "passed")
            else:
                walk(entry, project, file, here)

    for line in lines:
        if not line.strip():
            continue
        event = json.loads(line)
        method, params = event.get("method"), event.get("params", {})
        if method == "onProject":
            project = params["project"]
            for suite in project.get("suites", []):
                walk(suite, project["name"], None, [])
        elif method == "onTestEnd":
            test, result = params["test"], params["result"]
            results.setdefault(test["testId"], []).append(result.get("status"))
            if test.get("expectedStatus"):
                p, f, t, _ = tests.get(test["testId"], ("?", "?", test["testId"], "passed"))
                tests[test["testId"]] = (p, f, t, test["expectedStatus"])
    cases = {}
    for test_id, (project, file, title, expected) in tests.items():
        statuses = results.get(test_id, [])
        if not statuses or all(s == "skipped" for s in statuses):
            outcome = "skipped"
        elif statuses[-1] == expected and any(s != expected for s in statuses):
            outcome = "flaky"
        elif statuses[-1] == expected:
            outcome = "passed"
        else:
            outcome = "failed"
        cases[(project, file, title)] = outcome
    return cases


def read(path):
    if path.endswith(".zip"):
        return from_blob(path)
    with open(path) as f:
        return from_json(json.load(f))


def main():
    paths = sys.argv[1:]
    if len(paths) == 1:
        for key, outcome in sorted(read(paths[0]).items()):
            print("\t".join(key + (outcome,)))
        return 0
    before, after = read(paths[0]), read(paths[1])
    differ = 0
    for key in sorted(set(before) | set(after)):
        b, a = before.get(key, "absent"), after.get(key, "absent")
        if b != a:
            differ += 1
            print(f"DIFFERS {' | '.join(key)}: {b} at B, {a} at H")
    counts = {}
    for outcome in after.values():
        counts[outcome] = counts.get(outcome, 0) + 1
    print(f"{len(before)} cases at B, {len(after)} at H ({counts}); {differ} differ")
    return 1 if differ else 0


if __name__ == "__main__":
    sys.exit(main())
