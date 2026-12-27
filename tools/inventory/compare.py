"""The inventory against a run's observations: pass, fail or incomplete.

Each observation file is judged on its own against the inventory, so two runs that agree with each
other but both lack an expected test are incomplete, never a pass. A report of the selector or of
the runner does not show that a test ran: only a result for the test itself does.

The reference runs hold the inventory to a run that executed the tests. A reference is itself
judged before it is believed: one that enumerated nothing, that came from a cache, that names an
unread item, that is of another commit, that left tests out by name, or that is the very run under
test, holds the inventory to nothing. Where two references are given, a name one ended and the
other did not is a disagreement, and the comparison says so rather than falling back to a count.

One rule holds for every document it reads: what the document does not say, what it says it could
not read and what narrowed it is a finding, and a verdict with a finding is never a pass.
"""

from inventory.evidence import ROLES, filters

SCHEMA = "legion.inventory.verdict.v1"
# The findings that show a defect in the run. Any other finding is missing evidence.
FAIL_KINDS = {"double-result", "undeclared-skip"}
TERMINAL = {"pass", "fail"}
RESULTS = {"pass", "fail", "skip"}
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
        found.setdefault(row["name"], {}).setdefault(_attempt(row), []).append(row.get("result"))
    return found


def _unreported(target, result):
    """Whether this result is the failure Bazel wrote for a test that wrote no report. A test of
    many cases killed before it reported them leaves the same one failed case as a test of one
    case that failed, so the result says that the test ended and not which tests ran."""
    return result == "fail" and target.get("writers") == ["bazel"]


def _ended(document):
    """The names each target of a run ended in a pass, or in a failure the test itself reported."""
    return {target["label"]: {row["name"] for row in target.get("tests", ())
                              if row.get("result") in TERMINAL
                              and not _unreported(target, row["result"])}
            for target in document.get("targets", ())}


def _identities(document):
    """What names a run: the id its caller gave it and the invocation its own events carry. A
    copy of one run under another name keeps the invocation, so the two are one run."""
    return {value for value in (document.get("run"), document.get("invocation")) if value}


def _run_name(run):
    """A run as a finding names it. A document a reader wrote by hand can carry no id."""
    return run or "an unnamed run"


def _document_problems(findings, document, kind, commit, *, role=None):
    """What a run's observations do not say about themselves: its commit, the configuration it
    ran in, its role, what it left out by name, and each item it could not read. An observation
    that names no commit or another commit than the inventory judges a different tree.

    A filter is read on every run and not on the reference alone. A subtest whose name the code
    computes is expected only because a run reported it, so a filter on the run under test can
    take a name out of the run and nothing else would say so."""
    run = document.get("run")
    for line in document.get("unknown") or ():
        _finding(findings, f"{kind}-unknown", line, run=run)
    for key, what in (("unknown", "what of it could not be read"),
                      ("unreadable", "what its gatherer could not read")):
        if not isinstance(document.get(key), list):
            _finding(findings, f"{kind}-unknown", f"the run does not say {what}", run=run)
    if not run:
        _finding(findings, f"{kind}-unknown",
                 "the run carries no id, so no reader can tell its findings from another run's")
    if not document.get("invocation"):
        _finding(findings, f"{kind}-unknown",
                 "the run names no invocation, so a copy of it under another name cannot be told "
                 "from a second run", run=run)
    options = document.get("options")
    words = document.get("option_words")
    if options is None:
        _finding(findings, f"{kind}-unknown",
                 "the run records no parsed options, so nothing says whether it left tests out "
                 "by name", run=run)
    elif type(words) is not int or words < max(1, len(options)):
        _finding(findings, f"{kind}-unknown",
                 f"the run keeps {len(options)} options out of {words} words read, so its list "
                 "of options does not say what it left out by name", run=run)
    # The configuration is what the run was told to be; the options are what its own events
    # recorded. A filter in either leaves tests out by name.
    filtered = filters([document.get("configuration") or "", *(options or ())])
    if filtered:
        _finding(findings, f"{kind}-filtered",
                 f"the run ran with {', '.join(filtered)}, so tests were left out of it by name",
                 run=run)
    for target in document.get("targets", ()):
        if not isinstance(target.get("cached"), bool):
            _finding(findings, f"{kind}-unknown",
                     "the run does not say whether the result came from a cache",
                     run=run, label=target["label"])
        for row in target.get("tests", ()):
            if row.get("result") not in RESULTS:
                _finding(findings, f"{kind}-unknown",
                         f"{row['name']}: its result is {row.get('result')!r}, which is none of "
                         f"{', '.join(sorted(RESULTS))}", run=run, label=target["label"])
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


def _against_reference(findings, expected, known, reference):
    """Every name the reference run ended in a pass or a failure must be in the inventory: an
    inventory is only as good as the run it was derived from, and a name taken out of it by hand
    would otherwise agree with a run that never executed the test. A target the inventory names
    and could not read whole is already UNKNOWN, and its short list is no trimmed one; one it
    says it leaves out is accounted for where it says so."""
    run = reference.get("run")
    for label, ended in sorted(_ended(reference).items()):
        if label not in expected:
            if ended and label not in known:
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


def _writer_problems(findings, compared, document, kind):
    """Each target of this run whose reports came from another writer than the inventory's did.
    Bazel writes a report only where the test wrote none, so the two runs did not report the same
    thing, whatever names their reports hold."""
    rows = {row["label"]: row for row in document.get("targets", ())}
    for target, _ in compared:
        row = rows.get(target["label"])
        if row is None or not target.get("writer"):
            continue
        found = row.get("writers")
        if found != [target["writer"]]:
            _finding(findings, f"{kind}-writer",
                     f"the inventory expects the report {target['writer']} writes and this run's "
                     f"came from {', '.join(found) if found else 'no writer it names'}",
                     run=document.get("run"), label=target["label"])


def _inventory_problems(findings, inventory, observed, *, subset):
    """What the inventory does not say about itself: each item it could not read, the commit it
    is of, what a target selection left out of it, and the run its evidence came from."""
    lines = inventory.get("unknown") or []
    for line in lines:
        _finding(findings, "inventory-unknown", line)
    if inventory.get("status") != "complete" and not lines:
        _finding(findings, "inventory-unknown", "the inventory is not complete")
    if not inventory.get("targets"):
        _finding(findings, "inventory-empty", "the inventory names no target")
    if not inventory.get("commit"):
        _finding(findings, "inventory-unknown", "the inventory names no commit")
    restricted = inventory.get("restricted")
    if restricted is None:
        _finding(findings, "inventory-unknown",
                 "the inventory does not say whether it holds every public test target or a "
                 "selection of them")
    elif restricted and not subset:
        _finding(findings, "inventory-restricted",
                 f"a target selection left {len(restricted)} public test targets out of the "
                 f"inventory, the first of them {sorted(restricted)[0]}, so it is no list of what "
                 "a full run must run")
    for key, what in (("unknown", "what of it could not be read"),
                      ("excluded", "which tests no full run selects"),
                      ("unreadable", "what the gatherer of its evidence could not read")):
        if not isinstance(inventory.get(key), list):
            _finding(findings, "inventory-unknown", f"the inventory does not say {what}")
    # The subtests a run names at run time are in the inventory because its evidence run reported
    # them. By design that run is a reference: an inventory made from the run under test expects
    # of it what it did, and one made from a run that left tests out by name holds a list that
    # run could not have filled.
    run = inventory.get("evidence_run") or {}
    source = run.get("invocation")
    if not source:
        _finding(findings, "inventory-unknown",
                 "the inventory does not say which run its evidence came from")
    else:
        if source in observed:
            _finding(findings, "inventory-is-observed",
                     f"the inventory was made from the run under test ({source}), so it holds "
                     "that run to its own names")
        options, words = run.get("options"), run.get("option_words")
        if options is None or type(words) is not int or words < max(1, len(options)):
            _finding(findings, "inventory-unknown",
                     f"the inventory keeps {len(options or ())} options of its evidence run out "
                     f"of {words} words read, so nothing says whether that run left tests out by "
                     "name")
        elif filters(options):
            _finding(findings, "inventory-filtered",
                     "the run the inventory's evidence came from ran with "
                     f"{', '.join(filters(options))}, so tests were left out of the list it made")


def compare(inventory, observations, *, require_uncached=False, references=(), subset=False):
    """The verdict: fail where a finding shows a defect, incomplete where any other finding is
    left, and pass where there is none. Pass needs at least one observation file and one target
    compared.

    Two things a caller can waive, and the verdict carries both in `waived`: `subset` says that
    the inventory is judged as a selection of the public test targets, and a false
    `require_uncached` takes a result a cache served as a run of the test."""
    findings = []
    waived = {"restricted": [], "cached": []}
    counts = {"targets": 0, "unknown": 0, "tests": 0, "ran": 0, "skipped": 0, "failed": 0}
    inventory_targets = inventory.get("targets", [])
    commit = inventory.get("commit")
    references = list(references)
    observed_runs = set()
    for observation in observations:
        observed_runs |= _identities(observation)

    _inventory_problems(findings, inventory, observed_runs, subset=subset)
    restricted = inventory.get("restricted") or []
    if subset:
        waived["restricted"] = sorted(restricted)

    compared = []
    for target in inventory_targets:
        label = target["label"]
        lines = target.get("unknown") or []
        for line in lines:
            _finding(findings, "inventory-unknown", line, label=label)
        if not target.get("tests"):
            _finding(findings, "inventory-empty", "the target names no expected test", label=label)
            continue
        whole = target.get("status") == "complete" and not lines
        if not whole:
            _finding(findings, "inventory-unknown",
                     f"the target is UNKNOWN: its {len(target['tests'])} enumerated tests are "
                     "compared and what it could not read stays named", label=label)
        compared.append((target, whole))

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
    # Each target the inventory accounts for: the ones it holds, the ones a selection left out,
    # which it names, and the ones no full run selects, each with its reason.
    known = {target["label"] for target in inventory_targets} | set(restricted)
    known |= {row["label"] for row in inventory.get("excluded") or ()}
    for reference in references:
        _against_reference(findings, expected, known, reference)
        _writer_problems(findings, compared, reference, "reference")

    if not observations:
        _finding(findings, "observation-unknown", "no observation file was given")

    for observation in observations:
        run = observation.get("run")
        _document_problems(findings, observation, "observation", commit)
        _writer_problems(findings, compared, observation, "observation")
        observed_targets = {entry["label"]: entry for entry in observation.get("targets", [])}
        for label in sorted(set(observed_targets) - known):
            _finding(findings, "unexpected-target",
                     "the run reports it and the inventory does not account for it",
                     run=run, label=label)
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
            if seen.get("cached"):
                if require_uncached:
                    _finding(findings, "cached-result", "the result came from a cache",
                             run=run, label=label)
                else:
                    waived["cached"].append({"run": run, "label": label})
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
                elif _unreported(seen, result):
                    _finding(findings, "test-unreported",
                             f"{name}: the test failed and wrote no report, so its one result is "
                             "Bazel's and nothing says which of its tests ran",
                             run=run, label=label)
                elif result == "fail":
                    counts["failed"] += 1
                    counts["ran"] += 1
                elif result == "pass":
                    counts["ran"] += 1
            if not whole:
                continue
            for name in observed:
                if name not in expected_names:
                    _finding(findings, "unexpected-test",
                             f"{name}: reported but the inventory does not expect it",
                             run=run, label=label)

    if FAIL_KINDS & {finding["kind"] for finding in findings}:
        verdict = "fail"
    elif findings or counts["targets"] == 0 or not observations:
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
        "waived": waived,
        "findings": findings,
        "summary": counts,
    }


def report(document):
    """The lines the command prints: the references it was held to, the counts, what the caller
    waived and every finding, each item named."""
    counts = document["summary"]
    references = document["references"]
    lines = [
        f"verdict: {document['verdict']}",
        "references: " + (", ".join(str(run) for run in references) if references else "none"),
        f"compared {counts['targets']} complete targets and {counts['unknown']} UNKNOWN ones, "
        f"{counts['tests']} tests: {counts['ran']} ran, "
        f"{counts['skipped']} skipped with a configuration, {counts['failed']} failed",
    ]
    waived = document["waived"]
    if waived["restricted"]:
        lines.append(f"waived: the inventory is judged as a selection, and the verdict names the "
                     f"{len(waived['restricted'])} public test targets it leaves out")
    for row in waived["cached"]:
        lines.append(f"waived: {row['label']}: a cache served the result of {_run_name(row['run'])}")
    for finding in document["findings"]:
        where = finding["label"] or finding["run"] or ""
        lines.append(f"{finding['kind']}: {where}: {finding['detail']}".replace(": :", ":"))
    return lines
