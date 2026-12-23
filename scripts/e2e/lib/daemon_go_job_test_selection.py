"""Select Go tests that can run in the build Job without the CI leg's added capabilities."""

import ctypes
import errno
import os
import re
import tempfile
from collections import defaultdict
from functools import cache
from pathlib import Path

from bazel_patterns import flag_value, path_of
from go_name_lists import go_code_only, go_tests, problems, select_go_names, tests_of
from targets import JOB_HOST_NEEDS

CI_ONLY = set(JOB_HOST_NEEDS)


POSTGRES_SERVICES = {"//bazel/postgres:server", "//bazel/postgres:server_pg_stat", "//bazel/postgres:server_bun"}
NATS_SERVICES = {"//bazel/nats:server", "//bazel/nats:server_jetstream", "//bazel/nats:server_jetstream_pool"}
EVENT_NATS = "//bazel/nats:server_event_store"
CLICKHOUSE = "//bazel/clickhouse:server"
CLICKHOUSE_VOLUME = "//bazel/clickhouse:server_volume"
CLICKHOUSE_SERVICES = {CLICKHOUSE, CLICKHOUSE_VOLUME}
JOB_SERVICES = {
    CLICKHOUSE,
    CLICKHOUSE_VOLUME,
    "//bazel/seaweedfs:server",
    EVENT_NATS,
}


@cache
def tests_in_source(path):
    code = go_code_only(Path(path).read_text(errors="replace"))
    return {name for _, name in tests_of(re.sub(r"(?m)^[ \t]+(?=func )", "", code))}


def declared_services(graph, label):
    if graph.rules[label].kind == "timed_service_test":
        label, = graph.values(label, "service")
    return set(graph.values(label, "services"))


def missing_requirements(graph, label, services, provided):
    tags = CI_ONLY.intersection(graph.values(label, "tags"))
    return {"tags": sorted(tags), "services": sorted(services - provided)}


def selectors(graph, *, nats):
    provided = POSTGRES_SERVICES | JOB_SERVICES
    provided = provided | NATS_SERVICES if nats else provided - {EVENT_NATS}
    by_package = defaultdict(list)
    tests = go_tests(graph=graph)
    services_by_target = {label: declared_services(graph, label) for label in tests}
    missing = {label: missing_requirements(graph, label, services, provided)
               for label, services in services_by_target.items()}
    affected = {test.package for label, test in tests.items()
                if any(missing[label].values()) or JOB_SERVICES.intersection(services_by_target[label])}
    for label, test in tests.items():
        if test.package not in affected:
            continue
        tags = set(graph.values(label, "tags"))
        if "manual" in tags or test.tag is not None or test.build[0]:
            continue
        sources = [path_of(source) for source in test.sources if source.endswith("_test.go")]
        try:
            declared = sorted(set().union(*(tests_in_source(path) for path in sources if path is not None)))
        except OSError as error:
            raise ValueError(f"{label}: could not read Go test declarations: {error}") from error
        by_package[f"//{test.package}"].append({
            "label": label,
            "run": flag_value(test.args, "-test.run"),
            "skip": flag_value(test.args, "-test.skip"),
            "tests": declared,
            "declared_services": sorted(services_by_target[label]),
            "requires": missing[label],
        })
    if problems:
        raise ValueError("; ".join(problems))
    return by_package


def validate_routes(routes, packages):
    if not isinstance(routes, dict):
        raise ValueError("Test selection must be an object keyed by requested Go package.")
    expected = set(packages)
    missing, extra = sorted(expected - routes.keys()), sorted(routes.keys() - expected)
    if missing or extra:
        raise ValueError(f"Test selection has wrong package coverage: missing {missing}, unexpected {extra}.")

    def strings(value):
        return isinstance(value, list) and all(isinstance(item, str) for item in value)

    for package, rules in routes.items():
        if rules is None:
            continue
        if not isinstance(rules, list) or not rules:
            raise ValueError(f"{package}: test selection needs a nonempty list of rules or null for no restrictions.")
        for rule in rules:
            if (not isinstance(rule, dict) or not isinstance(rule.get("label"), str) or not rule["label"]
                    or not strings(rule.get("tests"))
                    or not strings(rule.get("declared_services"))
                    or any(key not in rule or (rule[key] is not None and not isinstance(rule[key], str))
                           for key in ("run", "skip"))
                    or not isinstance(requires := rule.get("requires"), dict)
                    or requires.keys() != {"tags", "services"}
                    or not all(strings(items) for items in requires.values())):
                raise ValueError(f"{package}: malformed test selection rule: {rule!r}")


@cache
def clickhouse_exchange_supported(scratch):
    renameat2 = ctypes.CDLL(None, use_errno=True).renameat2
    renameat2.argtypes = (ctypes.c_int, ctypes.c_char_p, ctypes.c_int, ctypes.c_char_p, ctypes.c_uint)
    renameat2.restype = ctypes.c_int
    with tempfile.TemporaryDirectory(prefix="clickhouse-exchange.", dir=scratch) as work:
        left, right = Path(work) / "left", Path(work) / "right"
        left.write_bytes(b"left")
        right.write_bytes(b"right")
        at_fdcwd, rename_exchange = -100, 2
        if renameat2(at_fdcwd, os.fsencode(left), at_fdcwd, os.fsencode(right), rename_exchange) == 0:
            if left.read_bytes() != b"right" or right.read_bytes() != b"left":
                raise ValueError(f"renameat2 RENAME_EXCHANGE did not exchange files in {scratch}.")
            return True
        error = ctypes.get_errno()
        if error in {errno.EINVAL, errno.ENOSYS, errno.EOPNOTSUPP}:
            return False
        raise OSError(error, f"renameat2 RENAME_EXCHANGE: {os.strerror(error)}", str(scratch))


def select(routes, names, packages, scratch):
    validate_routes(routes, packages)
    candidates = set(names)
    ordinary = defaultdict(list)
    groups = []
    ci_only = defaultdict(list)
    for package, rules in routes.items():
        runnable, denied = defaultdict(list), defaultdict(list)
        for rule in rules or ():
            selected = candidates.intersection(rule["tests"])
            selected = select_go_names(selected, rule["run"], rule["skip"])
            if not selected:
                continue
            requires = rule["requires"]
            services = JOB_SERVICES.intersection(rule["declared_services"])
            if (not any(requires.values()) and not CLICKHOUSE_SERVICES.isdisjoint(services)
                    and not clickhouse_exchange_supported(scratch)):
                requires = {**requires, "capabilities": [
                    {"operation": "renameat2 RENAME_EXCHANGE", "worker": os.environ.get("JOB_NODE_NAME", "")},
                ]}
            if any(requires.values()):
                for test in selected:
                    denied[test].append({"label": rule["label"], "requires": requires})
            else:
                chosen = tuple(sorted(services))
                for test in selected:
                    runnable[test].append(chosen)
        blocked = denied.keys() - runnable.keys()
        for name in sorted(blocked):
            ci_only[name].append({"package": package, "targets": denied[name]})
        batch = []
        for name in names:
            if name in blocked:
                continue
            services = min(runnable.get(name, [()]), key=lambda s: (len(s), s))
            if services:
                groups.append({"packages": [package], "tests": [name], "declared_services": services})
            else:
                batch.append(name)
        if batch:
            ordinary[tuple(batch)].append(package)
    groups.extend({"packages": packages, "tests": tests, "declared_services": []}
                  for tests, packages in ordinary.items())
    return {"groups": groups, "ci_only": ci_only}
