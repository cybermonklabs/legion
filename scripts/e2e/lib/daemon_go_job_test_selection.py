"""Select Go tests that can run in the build Job without the CI leg's added capabilities."""

from collections import defaultdict
from functools import cache
from pathlib import Path

from bazel_patterns import flag_value, path_of
from go_name_lists import go_code_only, go_tests, problems, select_go_names, tests_of
from targets import JOB_HOST_NEEDS

CI_ONLY = set(JOB_HOST_NEEDS)

# The Job starts the two PostgreSQL sidecars and can supply NATS on its loopback.
POSTGRES_SERVICES = {"//bazel/postgres:server", "//bazel/postgres:server_pg_stat"}
NATS_SERVICES = {"//bazel/nats:server", "//bazel/nats:server_jetstream", "//bazel/nats:server_jetstream_pool"}


@cache
def tests_in_source(path):
    return {name for _, name in tests_of(go_code_only(Path(path).read_text(errors="replace")))}


def missing_requirements(graph, label, provided):
    tags = CI_ONLY.intersection(graph.values(label, "tags"))
    service = label
    if graph.rules[label].kind == "timed_service_test":
        service, = graph.values(label, "service")
    services = set()
    if graph.rules[service].kind in {"service_test", "service_test_binary"}:
        services = set(graph.values(service, "services")) - provided
    return {"tags": sorted(tags), "services": sorted(services)}


def selectors(graph, *, nats):
    provided = POSTGRES_SERVICES | (NATS_SERVICES if nats else set())
    by_package = defaultdict(list)
    tests = go_tests(graph=graph)
    missing = {label: missing_requirements(graph, label, provided) for label in tests}
    affected = {test.package for label, test in tests.items() if any(missing[label].values())}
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
            if any(missing[label].values()):
                continue
            declared = None
        by_package[f"//{test.package}"].append({
            "label": label,
            "run": flag_value(test.args, "-test.run"),
            "skip": flag_value(test.args, "-test.skip"),
            "tests": declared,
            "requires": missing[label],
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
            selected = select_go_names(selected, rule["run"], rule["skip"])
            if any(rule["requires"].values()):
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
