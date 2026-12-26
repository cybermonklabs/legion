"""The inventory against a run's observations: pass, fail or incomplete.

Each observation file is judged on its own against the inventory, so two runs that agree with each
other but both lack an expected test are incomplete, never a pass. A report of the selector or of
the runner does not show that a test ran: only a result for the test itself does.
"""

SCHEMA = "legion.inventory.verdict.v1"
FAIL_KINDS = {"double-result", "undeclared-skip"}
INCOMPLETE_KINDS = {
    "inventory-unknown", "inventory-empty", "inventory-trimmed", "target-not-observed",
    "test-not-observed", "unexpected-test", "observation-unknown", "cached-result",
    "reference-missing", "reference-empty",
}
TERMINAL = {"pass", "fail"}
EXIT = {"pass": 0, "fail": 1, "incomplete": 2}


def code(verdict):
    """The process exit code of a verdict: 0 pass, 1 fail, 2 incomplete."""
    return EXIT[verdict]


def _finding(findings, kind, detail, *, run=None, label=None):
    findings.append({"kind": kind, "run": run, "label": label, "detail": detail})


def _against_reference(findings, inventory_targets, reference):
    """Every name the reference run ended in a pass or a failure must be in the inventory: an
    inventory is only as good as the run it was derived from, and a name taken out of it by hand
    would otherwise agree with a run that never executed the test."""
    expected = {target["label"]: {test["name"] for test in target.get("tests", ())}
                for target in inventory_targets}
    for target in reference.get("targets", ()):
        label = target["label"]
        ended = {row["name"] for row in target.get("tests", ()) if row.get("result") in TERMINAL}
        if label not in expected:
            if ended:
                _finding(findings, "inventory-trimmed",
                         f"the reference run ended {len(ended)} tests of it and the inventory names it not",
                         run=reference.get("run"), label=label)
            continue
        for name in sorted(ended - expected[label]):
            _finding(findings, "inventory-trimmed",
                     f"{name}: the reference run ended it and the inventory does not expect it",
                     run=reference.get("run"), label=label)


def compare(inventory, observations, *, require_uncached=False, reference=None):
    """The verdict: fail where any finding forces fail, else incomplete where any forces it, else
    pass. Pass needs at least one observation file and one target compared."""
    findings = []
    counts = {"targets": 0, "tests": 0, "ran": 0, "skipped": 0, "failed": 0}
    inventory_targets = inventory.get("targets", [])

    if not inventory_targets:
        _finding(findings, "inventory-empty", "the inventory names no target")
    if inventory.get("status") != "complete":
        _finding(findings, "inventory-unknown", "the inventory is not complete")
    comparable = []
    for target in inventory_targets:
        label = target["label"]
        if target.get("status", "complete") != "complete":
            _finding(findings, "inventory-unknown", "the target is UNKNOWN", label=label)
            continue
        if not target.get("tests"):
            _finding(findings, "inventory-empty", "the target names no expected test", label=label)
            continue
        comparable.append(target)

    if reference is None:
        _finding(findings, "reference-missing",
                 "no reference run was given, so a name taken out of the inventory by hand "
                 "would agree with a run that never executed the test")
    elif not any(row.get("result") in TERMINAL
                 for target in reference.get("targets", ()) for row in target.get("tests", ())):
        _finding(findings, "reference-empty",
                 "the reference run ended no test, so it holds the inventory to nothing",
                 run=reference.get("run"))
    else:
        _against_reference(findings, inventory_targets, reference)

    if not observations:
        _finding(findings, "observation-unknown", "no observation file was given")

    for observation in observations:
        run = observation.get("run")
        for line in observation.get("unknown", []):
            _finding(findings, "observation-unknown", line, run=run)
        observed_targets = {entry["label"]: entry for entry in observation.get("targets", [])}
        for target in comparable:
            label = target["label"]
            expected = target["tests"]
            seen = observed_targets.get(label)
            if seen is None:
                _finding(findings, "target-not-observed",
                         f"the inventory expects {len(expected)} tests of it and the run reports none",
                         run=run, label=label)
                continue
            counts["targets"] += 1
            if require_uncached and seen.get("cached"):
                _finding(findings, "cached-result", "the result came from a cache",
                         run=run, label=label)
            observed = {}
            for row in seen.get("tests", []):
                observed.setdefault(row["name"], set()).add(row["result"])
            expected_names = {test["name"] for test in expected}
            for test in expected:
                name = test["name"]
                counts["tests"] += 1
                results = observed.get(name)
                if results is None:
                    _finding(findings, "test-not-observed",
                             f"{name}: expected but the run reports no result", run=run, label=label)
                    continue
                if len(results) > 1:
                    _finding(findings, "double-result",
                             f"{name}: reported with the results {sorted(results)}",
                             run=run, label=label)
                    continue
                result = next(iter(results))
                if result == "skip":
                    if "conditional" in test:
                        counts["skipped"] += 1
                    else:
                        _finding(findings, "undeclared-skip",
                                 f"{name}: reported skipped and the inventory gives it no conditional entry",
                                 run=run, label=label)
                elif result == "fail":
                    counts["failed"] += 1
                    counts["ran"] += 1
                else:
                    counts["ran"] += 1
            for name in observed:
                if name not in expected_names:
                    _finding(findings, "unexpected-test",
                             f"{name}: reported but the inventory does not expect it",
                             run=run, label=label)

    kinds = {finding["kind"] for finding in findings}
    if kinds & FAIL_KINDS:
        verdict = "fail"
    elif kinds & INCOMPLETE_KINDS or counts["targets"] == 0 or not observations:
        verdict = "incomplete"
    else:
        verdict = "pass"
    findings.sort(key=lambda finding: (finding["kind"], finding["run"] or "",
                                       finding["label"] or "", finding["detail"]))
    return {
        "schema": SCHEMA,
        "reference": (reference or {}).get("run"),
        "verdict": verdict,
        "findings": findings,
        "summary": counts,
    }


def report(document):
    """The lines the command prints: the counts and every finding, each item named."""
    counts = document["summary"]
    lines = [
        f"verdict: {document['verdict']}",
        f"compared {counts['targets']} targets and {counts['tests']} tests: "
        f"{counts['ran']} ran, {counts['skipped']} skipped with a configuration, "
        f"{counts['failed']} failed",
    ]
    for finding in document["findings"]:
        where = finding["label"] or finding["run"] or ""
        lines.append(f"{finding['kind']}: {where}: {finding['detail']}".replace(": :", ":"))
    return lines
