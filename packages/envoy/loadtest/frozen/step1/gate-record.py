#!/usr/bin/env python3
"""Read evaluated Bazel rules, the native shard lookup, BEP, and the gate's real test log."""
import argparse
import importlib.util
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import sys

GATE = "TestTheLandingIssuePartsAnswerAsTheReadWithNoForm"
PACKAGE = "packages/envoy/internal/dispatch/api"
FAMILY = "//" + PACKAGE + ":api_test"
DEDICATED = "//" + PACKAGE + ":api_backlink_landing_test"
SKIP_FAILURE = "api_test's -test.skip names the gate, and no part's -test.run does"


def readers(checkout):
    sys.path[:0] = [str(checkout / "bazel/go"), str(checkout / "bazel")]
    import bazel_patterns
    spec = importlib.util.spec_from_file_location("gate_go_names", checkout / "bazel/go/go_name_lists.py")
    names = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(names)
    return bazel_patterns, names


def evaluated(checkout, rules):
    patterns, names = readers(checkout)
    if not rules.is_file():
        raise ValueError(f"missing evaluated Bazel rules: {rules}")
    graph = patterns.RuleGraph.load(str(rules))
    tests = names.go_tests(graph=graph)
    if names.problems:
        raise ValueError("; ".join(names.problems))
    return patterns, names, graph, tests


def owner(checkout, rules):
    patterns, names, graph, tests = evaluated(checkout, rules)
    dedicated = tests.get(DEDICATED)
    if dedicated is not None:
        if dedicated.package != PACKAGE or not dedicated.race or dedicated.tag is not None:
            raise ValueError(f"{DEDICATED} must be an untagged race test of {PACKAGE}")
    candidates = []
    for label, test in tests.items():
        if test.package != PACKAGE or not test.race or test.tag is not None:
            continue
        run = patterns.flag_value(test.args, "-test.run")
        if run and GATE in names.select_go_names({GATE}, run, patterns.flag_value(test.args, "-test.skip")):
            candidates.append(label)
    if len(candidates) > 1:
        raise ValueError(f"the gate has more than one explicit race target: {candidates}")
    if dedicated is not None:
        return DEDICATED
    if candidates:
        return candidates[0]
    if FAMILY not in tests:
        raise ValueError(f"the evaluated graph has no public {FAMILY}")
    return FAMILY


def target_of(checkout, rules, partition):
    target = owner(checkout, rules)
    if target != FAMILY:
        return target
    text = partition.read_text()
    found = re.findall(r"^shard-partition-check: case " + GATE + r": shard ([1-9][0-9]*) of ([1-9][0-9]*)$", text, re.M)
    if len(found) != 1:
        raise ValueError("the native shard lookup must name the gate exactly once")
    shard, count = map(int, found[0])
    if not 1 <= shard <= count:
        raise ValueError("the native shard lookup gives an invalid shard")
    return FAMILY if shard == 1 else FAMILY + f"_shard_{shard}"


def assess(checkout, rules, partition, bep=None, log=None):
    target = target_of(checkout, rules, partition)
    patterns, names, graph, tests = evaluated(checkout, rules)
    if target not in tests:
        raise ValueError(f"the native shard lookup names no evaluated public target: {target}")
    test = tests[target]
    tags = graph.values(target, "tags")
    size = graph.values(target, "size")
    failures = []
    facts = [
        f"tags {list(tags)}",
        f"size {list(size)}; PR/staging ci.yaml uses --test_tag_filters=-manual --test_size_filters=small; a medium gate is not run by that test step",
    ]
    run = patterns.flag_value(test.args, "-test.run")
    skip = patterns.flag_value(test.args, "-test.skip")
    facts.append(f"filter run={run!r} skip={skip!r}")
    if GATE not in names.select_go_names({GATE}, run, skip):
        failures.append(SKIP_FAILURE)
    if "merge-group-excluded" in tags:
        facts.append("current CI does not filter merge-group-excluded; the literal verification rule still forbids it")
        failures.append("the group route leaves the target out (merge-group-excluded)")
    if "manual" in tags:
        failures.append("CI's -manual filter leaves the target out (manual)")
    if (bep is None) != (log is None):
        raise ValueError("BEP and test.log must be supplied together")
    if bep is not None:
        results = []
        for line in bep.read_text().splitlines():
            event = json.loads(line)
            identity = event.get("id", {}).get("testResult", {})
            if identity.get("label", "").removeprefix("@@") == target:
                results.append(event["testResult"])
        if len(results) != 1 or any(result.get("status") != "PASSED" or result.get("cachedLocally") or result.get("executionInfo", {}).get("cachedRemotely") for result in results):
            failures.append("BEP must hold one uncached PASSED result of the exact gate target")
        lines = [line.replace("\x16", "").strip() for line in log.read_text(errors="replace").splitlines()]
        runs = sum(line == f"=== RUN   {GATE}" for line in lines)
        passed = sum(line.startswith(f"--- PASS: {GATE} ") for line in lines)
        refused = any(re.match(r"--- (?:SKIP|FAIL): " + GATE + r"(?:/|\s)", line) for line in lines)
        facts.append(f"log {log}: RUN={runs} PASS={passed} refused={refused}")
        if (runs, passed) != (1, 1) or refused:
            failures.append("the target's test.log must hold exactly one RUN and PASS of the gate, with no failed or skipped case")
    return target, facts, failures


def keep_log(bep, target, destination):
    events = [json.loads(line) for line in bep.read_text().splitlines()]
    results = [event["testResult"] for event in events if event.get("id", {}).get("testResult", {}).get("label", "").removeprefix("@@") == target]
    if len(results) != 1:
        raise ValueError(f"BEP names {len(results)} results of {target}, expected one")
    logs = [item["uri"] for item in results[0].get("testActionOutput", []) if item.get("name") == "test.log"]
    if len(logs) != 1 or not logs[0].startswith("file://"):
        raise ValueError(f"BEP does not name one local test.log of {target}")
    destination.write_bytes(Path(logs[0][7:]).read_bytes())


def run(checkout, out):
    os.chdir(checkout)
    out.mkdir(parents=True, exist_ok=True)
    rules = out / "rules.jsonl"
    patterns, _ = readers(checkout)
    graph = patterns.RuleGraph.load(str(rules), pattern="//" + PACKAGE + ":*")
    if not graph.rules:
        raise ValueError("Bazel returned no API rules")
    target = owner(checkout, rules)
    partition = out / "partition.log"
    bazel = os.environ.get("BAZEL", "bazel")
    common = ["--config=ci", "--nocache_test_results", "--test_output=all", "--nobuild_event_json_file_path_conversion"]
    if target == FAMILY:
        lookup_bep = out / "partition-bep.json"
        command = [bazel, "test", *common, "--build_event_json_file=" + str(lookup_bep), "--test_arg=--case=" + GATE, FAMILY + "_shards_test"]
        print("GATE-RECORD command " + shlex.join(command), flush=True)
        if subprocess.run(command, cwd=checkout).returncode:
            raise ValueError("the native shard lookup failed")
        keep_log(lookup_bep, FAMILY + "_shards_test", partition)
        target = target_of(checkout, rules, partition)
    else:
        partition.write_text("")
    bep, log = out / "bep.json", out / "test.log"
    command = [bazel, "test", *common, "--build_event_json_file=" + str(bep), "--test_arg=-test.v", target]
    print("GATE-RECORD command " + shlex.join(command), flush=True)
    status = subprocess.run(command, cwd=checkout).returncode
    keep_log(bep, target, log)
    return assess(checkout, rules, partition, bep, log), status


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("checkout", type=Path)
    parser.add_argument("--run", type=Path, metavar="OUTPUT")
    parser.add_argument("--rules", type=Path)
    parser.add_argument("--partition-log", type=Path)
    parser.add_argument("--bep", type=Path)
    parser.add_argument("--log", type=Path)
    args = parser.parse_args()
    try:
        status = 0
        if args.run:
            (target, facts, failures), status = run(args.checkout.resolve(), args.run.resolve())
        else:
            if not args.rules or not args.partition_log:
                parser.error("supply --run OUTPUT or --rules FILE --partition-log FILE")
            target, facts, failures = assess(args.checkout.resolve(), args.rules, args.partition_log, args.bep, args.log)
        print("GATE-RECORD target " + target)
        for fact in facts:
            print("GATE-RECORD " + fact)
        if status:
            failures.append(f"the exact Bazel target exited {status}")
        if failures:
            print("GATE-RECORD FAIL: " + "; ".join(failures))
            return 1
        if args.bep or args.run:
            print("GATE-RECORD PASS")
        else:
            print("GATE-RECORD DECLARED (execution not supplied)")
        return 0
    except (OSError, ValueError, KeyError, patterns_error()) as error:
        print(f"gate-record.py: {error}", file=sys.stderr)
        return 2


def patterns_error():
    try:
        import bazel_patterns
        return bazel_patterns.QueryFailed
    except ImportError:
        return RuntimeError


if __name__ == "__main__":
    sys.exit(main())
