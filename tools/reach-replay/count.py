"""Count bazel test runs by whether each test ran or came from a cache, and judge a base's controls.

count BEP EXTERNAL GIVEN
    One run's count. BEP is the run's build event JSON file, EXTERNAL the labels tagged external
    (never cached), GIVEN the labels the run was given. A result counts as run when the BEP marks it
    neither cachedLocally nor cachedRemotely (a disk cache hit is a remote hit). A given label with
    no result (it failed to build, or Bazel skipped it) is listed apart. A run whose BEP cannot show
    every result prints UNKNOWN rather than numbers: the file is missing or cut off, it holds no
    buildFinished event, Bazel ended with an exit code other than SUCCESS, BUILD_FAILURE or
    TESTS_FAILED, or it holds no testResult.
summary OUT LABEL
    One BASE line for base LABEL and one RESULT line per edit, from the files reuse.sh writes under
    OUT (README.md names them and gives the rules), then the base's external tests and the labels
    behind each UNKNOWN.
partition OUT LABEL
    Reconcile the unconfigured tests and external tags with the configured compatibility results.
    Write the compatible test lists and the incompatible label list, or exit on incomplete coverage.
"""

import json
import sys
from pathlib import Path

# The exit codes of a run whose BEP still names every test it was given: under --keep_going a
# target that fails to build gets no result and the rest still build and run.
FINISHED = ("SUCCESS", "BUILD_FAILURE", "TESTS_FAILED")


def read_lines(path):
    try:
        return Path(path).read_text().splitlines()
    except FileNotFoundError:
        return []


def read_labels(path):
    return {line.strip() for line in read_lines(path) if line.strip()}


def public(labels):
    return [label for label in labels if not label.endswith(("_inner", "_run", "_service"))]


class Run:
    """The test results of one bazel test run's BEP file, by label, and why it cannot be counted."""

    def __init__(self, path):
        self.path = path
        self.results = {}
        self.exit = None
        self.problem = None
        try:
            handle = open(path)
        except OSError as error:
            self.problem = f"no BEP file ({error.strerror})"
            return
        with handle:
            for number, line in enumerate(handle, 1):
                if not line.strip():
                    continue
                try:
                    event = json.loads(line)
                except json.JSONDecodeError:
                    self.problem = f"BEP line {number} is not JSON (the file is cut off)"
                    return
                ident = event.get("id", {})
                if "buildFinished" in ident:
                    self.exit = event.get("finished", {}).get("exitCode", {}).get("name", "SUCCESS")
                if "testResult" not in ident:
                    continue
                label = ident["testResult"]["label"]
                result = event.get("testResult", {})
                cached = bool(result.get("cachedLocally")) or bool(
                    result.get("executionInfo", {}).get("cachedRemotely"))
                previous = self.results.get(label)
                # One entry per label: a label counts as run when any of its results ran.
                self.results[label] = (result.get("status", "NO_STATUS"),
                                       cached and (previous is None or previous[1]))
        if self.exit is None:
            self.problem = "BEP has no buildFinished event (the run did not end)"
        elif self.exit not in FINISHED:
            self.problem = f"bazel ended {self.exit}"
        elif not self.results:
            self.problem = "BEP holds no test result"

    def ran(self):
        return {label for label, (_, cached) in self.results.items() if not cached}


def count(bep, external_path, given_path):
    external = read_labels(external_path)
    given = read_labels(given_path)
    run = Run(bep)
    if run.problem:
        print(f"UNKNOWN: {run.problem}: {bep}")
        return
    problems = list(coverage_problems(run, given, external))
    if not given or not external:
        print(f"UNKNOWN: {'population' if not given else 'external label list'} is empty")
        return
    if problems:
        for reason, labels in problems:
            print(f"UNKNOWN: {reason}")
            print(*labels, sep="\n")
        return
    ran = sorted(run.ran())
    ran_cacheable = [label for label in ran if label not in external]
    ran_external = [label for label in ran if label in external]
    missing = sorted(given - set(run.results))
    print(f"given {len(given)} results {len(run.results)} no-result {len(missing)}")
    print(f"run {len(ran)}: cacheable {len(ran_cacheable)} (public {len(public(ran_cacheable))}), "
          f"external {len(ran_external)}")
    print(f"cached {len(run.results) - len(ran)}")
    statuses = {}
    for status, _ in run.results.values():
        statuses[status] = statuses.get(status, 0) + 1
    print("statuses", json.dumps(statuses, sort_keys=True))
    for title, labels in (("run, cacheable", ran_cacheable), ("run, external", ran_external),
                          ("no result", missing)):
        print(f"-- {title}")
        for label in labels:
            print(label)


def read_status(path):
    return dict(line.partition(" ")[::2] for line in read_lines(path))


def read_edits(path):
    return [tuple(line.split("\t", 2)) for line in read_lines(path)]


def coverage_problems(run, population, external):
    results = set(run.results)
    for what, labels in (
        ("selected labels have no result", population - results),
        ("result labels outside population", results - population),
        ("external labels outside population", external - population),
        ("external labels served from cache", (external & results) - run.ran()),
    ):
        if labels:
            yield f"{len(labels)} {what}", sorted(labels)


def check_coverage(name, run, population, external, reasons, details):
    if run.problem:
        reasons.append(f"{name}: {run.problem}")
    for reason, labels in coverage_problems(run, population, external):
        reasons.append(f"{name}: {reason}")
        title = "no result" if reason.endswith("have no result") else reason
        details.append((f"{name}: {title}", labels))


def partition(out, label):
    out = Path(out)
    requested = read_labels(out / f"{label}-unconfigured.txt")
    external = read_labels(out / f"{label}-external-unconfigured.txt")
    if not requested:
        sys.exit("UNKNOWN: no labels from the unconfigured population query")
    if external - requested:
        sys.exit("UNKNOWN: unexpected external labels: " + ", ".join(sorted(external - requested)))
    classes = {}
    for row in read_lines(out / f"{label}-compatibility.tsv"):
        kind, _, target = row.partition("\t")
        if kind not in {"compatible", "incompatible"} or not target:
            sys.exit(f"UNKNOWN: invalid compatibility row: {row!r}")
        if target.startswith(("@@//", "@//")):
            target = target[target.index("//"):]
        if classes.setdefault(target, kind) != kind:
            sys.exit(f"UNKNOWN: conflicting compatibility: {target}")
    errors = []
    for reason, targets in (("unclassified", requested - classes.keys()),
                            ("unexpected classifications", classes.keys() - requested)):
        if targets:
            errors.append(f"{reason}: " + ", ".join(sorted(targets)))
    if errors:
        sys.exit("UNKNOWN: " + "; ".join(errors))
    incompatible = {target for target, kind in classes.items() if kind == "incompatible"}
    compatible = requested - incompatible
    if not compatible:
        sys.exit("UNKNOWN: no targets compatible with the replay platform")
    for name, targets in (("population", compatible), ("external", external & compatible),
                          ("incompatible", incompatible)):
        (out / f"{label}-{name}.txt").write_text("".join(f"{target}\n" for target in sorted(targets)))
    print(f"compatible={len(compatible)} incompatible={len(incompatible)}")


def summary(out, label):
    out = Path(out)
    status = read_status(out / f"{label}-status.txt")
    sha = status.get("sha", "?")
    population = read_labels(out / f"{label}-population.txt")
    external = read_labels(out / f"{label}-external.txt")
    incompatible = read_labels(out / f"{label}-incompatible.txt")
    cacheable = population - external
    details = []
    reasons = []

    built, unchanged, rekeyed = set(), set(), set()
    if status.get("checkout") != "ok":
        reasons.append(f"checkout: {status.get('checkout', 'not recorded')}")
    elif status.get("population_exit") != "0":
        reasons.append(f"population query: {status.get('population_exit', 'not run')}")
    elif status.get("external_exit") != "0":
        reasons.append(f"external query: {status.get('external_exit', 'not run')}")
    elif status.get("compatibility_exit", "0") != "0":
        reasons.append(f"platform compatibility census: {status['compatibility_exit']}")
    elif not population:
        reasons.append("population is empty")
    else:
        if not external:
            reasons.append("external list is empty")
        base = Run(out / f"{label}-base.bep.json")
        again = Run(out / f"{label}-base-again.bep.json")
        positive = Run(out / f"{label}-positive.bep.json")
        for name, run in (("base build", base), ("unchanged rerun", again), ("positive control", positive)):
            check_coverage(name, run, population, external, reasons, details)
        if not again.problem:
            built = set(again.results)
        if not base.problem and not again.problem:
            # A test that built only in the second run (a lost fetch, say) has no earlier key, so its
            # run there is no rerun; one that had a base result and ran again was re-keyed with no
            # change, and would inflate every edit's count and its revert's alike.
            unchanged = {test for test in again.ran() - external if test in base.results}
            if unchanged:
                reasons.append(f"{len(unchanged)} cacheable tests reran with no change")
                details.append(("reran with no change", sorted(unchanged)))
        if not positive.problem:
            rekeyed = positive.ran() & cacheable
            short = cacheable - rekeyed
            if short:
                served = sorted(short & set(positive.results))
                absent = sorted(short - set(positive.results))
                reasons.append(f"positive control short by {len(short)} of {len(cacheable)} "
                               f"({len(served)} served from cache, {len(absent)} with no result)")
                details.append(("positive control: served from cache", served))

    verdict = "OK" if not reasons else "UNKNOWN: " + "; ".join(reasons)
    print(f"BASE {label} {sha} population={len(population)} external={len(external)} "
          f"cacheable={len(cacheable)} built={len(built)} positive={len(rekeyed)}/{len(cacheable)} "
          f"unchanged-rerun={len(unchanged)} verdict={verdict}")

    for number, path, state in read_edits(out / f"{label}-edits.tsv"):
        edit_reasons = list(reasons)
        numbers = {"cacheable": "-", "public": "-", "external": "-", "revert": "-"}
        if state != "applied":
            edit_reasons.append(state)
        else:
            edit = Run(out / f"{label}-e{number}.bep.json")
            revert = Run(out / f"{label}-r{number}.bep.json")
            for name, run in (("edit", edit), ("revert", revert)):
                phase_details = []
                check_coverage(name, run, population, external, edit_reasons, phase_details)
                details.extend((f"{path}: {title}", labels) for title, labels in phase_details)
            if not edit.problem and not revert.problem:
                edited = edit.ran() & cacheable
                reverted = revert.ran() & cacheable
                numbers = {"cacheable": len(edited), "public": len(public(edited)),
                           "external": len(edit.ran() & external & population), "revert": len(reverted)}
                if edited != reverted:
                    edit_reasons.append(f"revert differs ({len(edited - reverted)} in the edit's run "
                                        f"only, {len(reverted - edited)} in the revert's only)")
                    details.append((f"{path}: edit's run only", sorted(edited - reverted)))
                    details.append((f"{path}: revert's run only", sorted(reverted - edited)))
        result = numbers["cacheable"] if not edit_reasons else "UNKNOWN: " + "; ".join(edit_reasons)
        print(f"RESULT {label} {sha} {path} " + " ".join(f"{key}={value}" for key, value in numbers.items())
              + f" verdict={result}")

    print(f"-- external at {label} ({len(external)})")
    for test in sorted(external):
        print(test)
    print(f"-- incompatible at {label} ({len(incompatible)})")
    for test in sorted(incompatible):
        print(test)
    for title, labels in details:
        print(f"-- {title} ({len(labels)})")
        for test in labels:
            print(test)


def main(argv):
    if len(argv) == 5 and argv[1] == "count":
        count(*argv[2:])
    elif len(argv) == 4 and argv[1] == "summary":
        summary(*argv[2:])
    elif len(argv) == 4 and argv[1] == "partition":
        partition(*argv[2:])
    else:
        sys.exit(__doc__)


if __name__ == "__main__":
    main(sys.argv)
