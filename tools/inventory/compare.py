"""The inventory against a run's observations: pass, fail or incomplete.

Each observation file is judged on its own against the inventory, so two runs that agree with each
other but both lack an expected test are incomplete, never a pass. A report of the selector or of
the runner does not show that a test ran: only a result for the test itself does.

The reference runs hold the inventory to a run that executed the tests. A reference is itself
judged before it is believed: one that enumerated nothing, that came from a cache, that names an
unread item, that is of another commit, that left tests out by name, or that is the very run under
test, holds the inventory to nothing. Where two references are given, a name one ended and the
other did not is a disagreement, and the comparison says so rather than falling back to a count.
"""

from inventory.evidence import ROLES

SCHEMA = "legion.inventory.verdict.v1"
FAIL_KINDS = {"double-result", "undeclared-skip"}
INCOMPLETE_KINDS = {
    "inventory-unknown", "inventory-empty", "inventory-trimmed", "inventory-restricted",
    "inventory-is-observed", "target-not-observed",
    "test-not-observed", "unexpected-test", "cached-result",
    "observation-unknown", "observation-commit", "observation-configuration", "observation-role",
    "observation-filtered",
    "reference-missing", "reference-empty", "reference-cached", "reference-unknown",
    "reference-commit", "reference-configuration", "reference-role", "reference-filtered",
    "reference-is-observed", "reference-repeated", "reference-disagrees", "reference-uncovered",
}
TERMINAL = {"pass", "fail"}
# The spellings that leave tests out by name. A Go test binary takes `-test.run` and
# `-test.skip`, and rules_go passes the two-dash forms through as well; Bazel's `--test_filter`
# sets `TESTBRIDGE_TEST_ONLY`, which `bazel/go/wrapper.sh` reads and which a `--test_env` can
# set on its own; the Bun runner of this repository takes `-t` and `--test-name-pattern`
# (`bazel/casecap/bun_timeouts.py`, `VALUE_FLAGS`).
BY_NAME = ("-test.run", "--test.run", "-test.skip", "--test.skip", "--test_filter",
           "-t", "--test-name-pattern", "TESTBRIDGE_TEST_ONLY")
EXIT = {"pass": 0, "fail": 1, "incomplete": 2}


def code(verdict):
    """The process exit code of a verdict: 0 pass, 1 fail, 2 incomplete."""
    return EXIT[verdict]


def _finding(findings, kind, detail, *, run=None, label=None):
    findings.append({"kind": kind, "run": run, "label": label, "detail": detail})


def _attempt(row):
    """The test action a result came from: its run, its shard and its attempt. A row that names
    none is one unnamed action, so two such rows of a name are a double result."""
    held = row.get("attempt") or {}
    return tuple(int(held.get(part, 0) or 0) for part in ("run", "shard", "attempt"))


def _name_attempt(key):
    return "run {0} shard {1} attempt {2}".format(*key)


def _settle(actions):
    """The one result of a test, or the reason its results are refused.

    Two results from one test action are a double result, and so are two shards of one run
    reporting the same test, which no shard mapping allows. Attempts of one shard are the
    retries of that action, of which the last stands.
    """
    for key, results in sorted(actions.items()):
        if len(results) > 1:
            return None, (f"reported {len(results)} times by {_name_attempt(key)} "
                          f"with the results {sorted(results)}")
    runs = {}
    for (run, shard, attempt), results in actions.items():
        runs.setdefault(run, {}).setdefault(shard, {})[attempt] = results[0]
    for run, shards in sorted(runs.items()):
        if len(shards) > 1:
            return None, f"reported by the shards {sorted(shards)} of run {run}, which share no test"
    settled = {run: attempts[max(attempts)]
               for run, shards in runs.items() for attempts in shards.values()}
    results = set(settled.values())
    if len(results) > 1:
        return None, f"the runs {sorted(settled)} report the results {sorted(results)}"
    return results.pop(), None


def _observed(target):
    """Each test the run reported for one target, by name, with the results of each test action
    that reported it."""
    found = {}
    for row in target.get("tests", []):
        found.setdefault(row["name"], {}).setdefault(_attempt(row), []).append(row["result"])
    return found


def _ended(document):
    """The names each target of a run ended in a pass or a failure."""
    return {target["label"]: {row["name"] for row in target.get("tests", ())
                              if row.get("result") in TERMINAL}
            for target in document.get("targets", ())}


def _identities(document):
    """What names a run: the id its caller gave it and the invocation its own events carry. A
    copy of one run under another name keeps the invocation, so the two are one run."""
    return {value for value in (document.get("run"), document.get("invocation")) if value}


def _run_name(run):
    """A run as a finding names it. A document a reader wrote by hand can carry no id."""
    return run or "an unnamed run"


def _filters(configuration, options):
    """The by-name filters a run says it ran with. Each word is split at every `=`, so a filter
    passed through `--test_arg` or `--test_env` is a word of its own and `-t` matches the flag
    alone rather than the inside of `--test_arg`."""
    words = set()
    for word in [configuration or "", *(options or ())]:
        # A `--run_under` holds a whole command, so a word is split at a space as well.
        words.update(part for field in word.split() for part in field.split("="))
    return [spelling for spelling in BY_NAME if spelling in words]


def _document_problems(findings, document, kind, commit, *, role=None):
    """What a run's observations do not say about themselves: its commit, the configuration it
    ran in, its role, what it left out by name, and each item it could not read. An observation
    that names no commit or another commit than the inventory judges a different tree.

    A filter is read on every run, not on the reference alone: half the expected list exists
    because a run reported it, so a filter on the run under test takes names out of the proof as
    well as out of the run."""
    run = document.get("run")
    for line in document.get("unknown", []):
        _finding(findings, f"{kind}-unknown", line, run=run)
    if not run:
        _finding(findings, f"{kind}-unknown",
                 "the run carries no id, so no reader can tell its findings from another run's")
    if not document.get("invocation"):
        _finding(findings, f"{kind}-unknown",
                 "the run names no invocation, so a copy of it under another name cannot be told "
                 "from a second run", run=run)
    if document.get("options") is None:
        _finding(findings, f"{kind}-unknown",
                 "the run records no parsed options, so nothing says whether it left tests out "
                 "by name", run=run)
    else:
        # What the reader kept is no evidence on its own: a list of no option out of a command
        # line nobody read says the same as a list of no option out of 48 words read.
        words = document.get("option_words")
        if not isinstance(words, int) or isinstance(words, bool):
            _finding(findings, f"{kind}-unknown",
                     "the run does not say how many words of its command line were read, so its "
                     "options are no evidence of what it left out by name", run=run)
        elif words < len(document["options"]):
            _finding(findings, f"{kind}-unknown",
                     f"the run records {len(document['options'])} options out of {words} words "
                     "read, so its own account of itself does not hold together", run=run)
    # The configuration is what the run was told to be; the options are what its own events
    # recorded, None where they recorded none. A filter in either leaves tests out by name.
    filtered = _filters(document.get("configuration"), document.get("options"))
    if filtered:
        _finding(findings, f"{kind}-filtered",
                 f"the run ran with {', '.join(filtered)}, so tests were left out of it by name",
                 run=run)
    found = document.get("commit")
    if not found:
        _finding(findings, f"{kind}-commit", "the run names no commit", run=run)
    elif commit and found != commit:
        _finding(findings, f"{kind}-commit",
                 f"the run is of {found} and the inventory of {commit}", run=run)
    configuration = document.get("configuration")
    if not configuration:
        _finding(findings, f"{kind}-configuration",
                 "the run names no configuration, so no reader can tell which one it judges",
                 run=run)
    found_role = document.get("role")
    if found_role not in ROLES:
        _finding(findings, f"{kind}-role",
                 f"the run names the role {found_role!r}, which is none of {', '.join(ROLES)}",
                 run=run)
    elif role is not None and found_role != role:
        _finding(findings, f"{kind}-role",
                 f"the run names the role {found_role!r} and is used as the {role}", run=run)


def _reference_problems(findings, reference, commit, observed):
    """Whether a reference run can hold the inventory to anything at all."""
    run = reference.get("run")
    _document_problems(findings, reference, "reference", commit, role="reference")
    ended = _ended(reference)
    if not any(names for names in ended.values()):
        _finding(findings, "reference-empty",
                 "the reference run ended no test, so it holds the inventory to nothing", run=run)
    for target in reference.get("targets", ()):
        if target.get("cached"):
            _finding(findings, "reference-cached",
                     "the reference result came from a cache, so no run of it is evidence",
                     run=run, label=target["label"])
    # A run read under another name is still that run, and the invocation its events carry says
    # so where its id does not.
    shared = sorted(_identities(reference) & observed)
    if shared:
        _finding(findings, "reference-is-observed",
                 f"the reference is the run under test ({', '.join(shared)}), so it holds that "
                 "run to its own names", run=run)


def _against_reference(findings, expected, named, reference):
    """Every name the reference run ended in a pass or a failure must be in the inventory: an
    inventory is only as good as the run it was derived from, and a name taken out of it by hand
    would otherwise agree with a run that never executed the test. A target the inventory names
    and could not read whole is already UNKNOWN, and its short list is no trimmed one."""
    run = reference.get("run")
    for label, ended in sorted(_ended(reference).items()):
        if label not in expected:
            if ended and label not in named:
                _finding(findings, "inventory-trimmed",
                         f"the reference run ended {len(ended)} tests of it and the inventory "
                         "names it not", run=run, label=label)
            continue
        for name in sorted(ended - expected[label]):
            _finding(findings, "inventory-trimmed",
                     f"{name}: the reference run ended it and the inventory does not expect it",
                     run=run, label=label)


def _reference_agreement(findings, references):
    """Where two reference runs of one target ended different names, the comparison says so: a
    run that executed another subtest would read as complete against a count. A reference that
    did not run a target at all holds that target's names to nothing; one that ran it and ended
    none of its tests disagrees with the reference that ended them, which is the widest
    disagreement there is."""
    runs = [reference.get("run") for reference in references]
    names = [_run_name(run) for run in runs]
    # A run's id is what its caller named it, so two copies of one run under two names would
    # otherwise read as two references. The invocation its events carry is the run itself.
    invocations = [reference.get("invocation") or reference.get("run") for reference in references]
    for first, invocation in enumerate(invocations):
        # Two references that name no invocation at all are not thereby one run; each is already
        # refused for naming none.
        if invocation is not None and invocation in invocations[:first]:
            _finding(findings, "reference-repeated",
                     f"two references carry the invocation {invocation}, so one of them is a "
                     "second reading of the other", run=runs[first])
    ended = [_ended(reference) for reference in references]
    labels = sorted({label for document in ended for label in document})
    for label in labels:
        covering = [index for index, document in enumerate(ended) if label in document]
        if len(covering) < 2:
            continue
        for name in sorted({row for index in covering for row in ended[index][label]}):
            held = [index for index in covering if name in ended[index][label]]
            if len(held) == len(covering):
                continue
            without = [index for index in covering if index not in held]
            _finding(findings, "reference-disagrees",
                     f"{name}: the reference runs {', '.join(sorted(names[i] for i in held))} "
                     f"ended it and {', '.join(sorted(names[i] for i in without))} did not",
                     label=label)


def _reference_coverage(findings, compared, references):
    """Each target needs a reference run that ended a test of it: a reference of one target says
    nothing about the names of another, and a skip is no baseline."""
    covered = {label for reference in references
               for label, names in _ended(reference).items() if names}
    for target, _ in compared:
        if target["label"] not in covered:
            _finding(findings, "reference-uncovered",
                     "no reference run ended a test of it, so nothing holds its expected names",
                     label=target["label"])


def compare(inventory, observations, *, require_uncached=False, references=(), subset=False):
    """The verdict: fail where any finding forces fail, else incomplete where any forces it, else
    pass. Pass needs at least one observation file and one target compared.

    `subset` is the caller saying that the inventory covers the targets it names rather than
    every public test target: the restriction is then named in the findings and does not make the
    verdict incomplete. Without it, an inventory a target selection narrowed holds a run to that
    selection alone, which is what the inventory is made without."""
    findings = []
    counts = {"targets": 0, "unknown": 0, "tests": 0, "ran": 0, "skipped": 0, "failed": 0}
    inventory_targets = inventory.get("targets", [])
    commit = inventory.get("commit")
    references = list(references)

    if not inventory_targets:
        _finding(findings, "inventory-empty", "the inventory names no target")
    if inventory.get("status") != "complete":
        _finding(findings, "inventory-unknown", "the inventory is not complete")
    if not commit:
        _finding(findings, "inventory-unknown", "the inventory names no commit")
    restricted = inventory.get("restricted")
    if restricted is None:
        _finding(findings, "inventory-unknown",
                 "the inventory does not say whether its targets are every public test target or "
                 "a selection of them, so a run of one target reads as a run of the repository")
    elif restricted:
        said = "; the caller says it judges that selection" if subset else ""
        _finding(findings, "inventory-subset" if subset else "inventory-restricted",
                 f"the target selection left {len(restricted)} public test targets out of the "
                 f"inventory, among them {', '.join(sorted(restricted)[:3])}{said}")

    compared = []
    for target in inventory_targets:
        label = target["label"]
        if not target.get("tests"):
            _finding(findings, "inventory-empty", "the target names no expected test", label=label)
            continue
        whole = target.get("status", "complete") == "complete"
        if not whole:
            _finding(findings, "inventory-unknown",
                     f"the target is UNKNOWN: its {len(target['tests'])} enumerated tests are "
                     "compared and what it could not read stays named", label=label)
        compared.append((target, whole))

    observed_runs = set()
    for observation in observations:
        observed_runs |= _identities(observation)
    if not references:
        _finding(findings, "reference-missing",
                 "no reference run was given, so a name taken out of the inventory by hand "
                 "would agree with a run that never executed the test")
    for reference in references:
        _reference_problems(findings, reference, commit, observed_runs)
    if references:
        _reference_coverage(findings, compared, references)
    if len(references) > 1:
        _reference_agreement(findings, references)
    expected = {target["label"]: {test["name"] for test in target.get("tests", ())}
                for target, whole in compared if whole}
    named = {target["label"] for target in inventory_targets}
    for reference in references:
        _against_reference(findings, expected, named, reference)

    if not observations:
        _finding(findings, "observation-unknown", "no observation file was given")

    for observation in observations:
        run = observation.get("run")
        _document_problems(findings, observation, "observation", commit)
        observed_targets = {entry["label"]: entry for entry in observation.get("targets", [])}
        for target, whole in compared:
            label = target["label"]
            tests = target["tests"]
            seen = observed_targets.get(label)
            if seen is None:
                _finding(findings, "target-not-observed",
                         f"the inventory expects {len(tests)} tests of it and the run reports none",
                         run=run, label=label)
                continue
            counts["targets" if whole else "unknown"] += 1
            if require_uncached and seen.get("cached"):
                _finding(findings, "cached-result", "the result came from a cache",
                         run=run, label=label)
            observed = _observed(seen)
            expected_names = {test["name"] for test in tests}
            for test in tests:
                name = test["name"]
                counts["tests"] += 1
                actions = observed.get(name)
                if actions is None:
                    _finding(findings, "test-not-observed",
                             f"{name}: expected but the run reports no result", run=run, label=label)
                    continue
                result, refused = _settle(actions)
                if refused is not None:
                    _finding(findings, "double-result", f"{name}: {refused}", run=run, label=label)
                    continue
                if result == "skip":
                    if "conditional" in test:
                        counts["skipped"] += 1
                    else:
                        _finding(findings, "undeclared-skip",
                                 f"{name}: reported skipped and the inventory gives it no "
                                 "conditional entry", run=run, label=label)
                elif result == "fail":
                    counts["failed"] += 1
                    counts["ran"] += 1
                else:
                    counts["ran"] += 1
            if not whole:
                continue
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
        "commit": commit,
        "references": [reference.get("run") for reference in references],
        "verdict": verdict,
        "findings": findings,
        "summary": counts,
    }


def report(document):
    """The lines the command prints: the references it was held to, the counts and every finding,
    each item named."""
    counts = document["summary"]
    references = document["references"]
    lines = [
        f"verdict: {document['verdict']}",
        "references: " + (", ".join(str(run) for run in references) if references else "none"),
        f"compared {counts['targets']} complete targets and {counts['unknown']} UNKNOWN ones, "
        f"{counts['tests']} tests: {counts['ran']} ran, "
        f"{counts['skipped']} skipped with a configuration, {counts['failed']} failed",
    ]
    for finding in document["findings"]:
        where = finding["label"] or finding["run"] or ""
        lines.append(f"{finding['kind']}: {where}: {finding['detail']}".replace(": :", ":"))
    return lines
