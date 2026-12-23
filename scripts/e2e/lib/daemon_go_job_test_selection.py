"""Select Go tests that can run in the build Job without the CI leg's added capabilities."""

from collections import defaultdict
from functools import cache
from pathlib import Path

from bazel_patterns import flag_value, path_of
from go_name_lists import go_code_only, go_tests, matched, problems, tests_of
from targets import JOB_HOST_NEEDS

CI_ONLY = set(JOB_HOST_NEEDS)


@cache
def tests_in_source(path):
    return {name for _, name in tests_of(go_code_only(Path(path).read_text(errors="replace")))}


def selectors(graph):
    by_package = defaultdict(list)
    tests = go_tests(graph=graph)
    affected = {test.package for label, test in tests.items() if CI_ONLY.intersection(graph.values(label, "tags"))}
    for label, test in tests.items():
        if test.package not in affected:
            continue
        tags = set(graph.values(label, "tags"))
        if "manual" in tags or test.tag is not None or test.build[0]:
            continue
        sources = [path_of(source) for source in test.sources if source.endswith("_test.go")]
        try:
            declared = sorted(set().union(*(tests_in_source(path) for path in sources if path is not None)))
        except OSError:
            if tags & CI_ONLY:
                continue
            declared = None
        by_package[f"//{test.package}"].append({
            "label": label,
            "run": flag_value(test.args, "-test.run"),
            "skip": flag_value(test.args, "-test.skip"),
            "tests": declared,
            "requires": sorted(tags & CI_ONLY),
        })
    if problems:
        raise ValueError("; ".join(problems))
    return by_package


def select(routes, names):
    candidates = set(names)
    groups = defaultdict(list)
    ci_only = defaultdict(list)
    for package, rules in routes.items():
        runnable, denied = set(), defaultdict(list)
        for rule in rules:
            selected = candidates if rule["tests"] is None else candidates.intersection(rule["tests"])
            if rule["run"]:
                selected = matched(rule["run"], selected)
            if rule["skip"]:
                selected = selected - matched(rule["skip"], selected)
            if rule["requires"]:
                for test in selected:
                    denied[test].append({"label": rule["label"], "requires": rule["requires"]})
            else:
                runnable.update(selected)
        blocked = denied.keys() - runnable
        for name in sorted(blocked):
            ci_only[name].append({"package": package, "targets": denied[name]})
        groups[tuple(name for name in names if name not in blocked)].append(package)
    return {"groups": [{"packages": packages, "tests": tests} for tests, packages in groups.items()],
            "ci_only": ci_only}
