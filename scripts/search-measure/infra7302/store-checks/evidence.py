#!/usr/bin/env python3
import argparse
import json
import os
import pathlib
import re
import shutil
import sys
import urllib.parse


HERE = pathlib.Path(__file__).resolve().parent
PACKAGES = {"store": "packages/envoy/internal/dispatch/store", "pgmigrate": "packages/envoy/internal/pgmigrate"}
BINARY = {"store": "store_test", "pgmigrate": "pgmigrate_test"}
INDEX_TEST = "TestMeasureStoreChecksWordIndexAcrossARollback"


def requirements():
    return json.loads((HERE / "requirements.json").read_text())


def parse_log(text):
    parsed = {"runs": {}, "results": {}, "output": {}, "lines": {}}
    current = ""
    for line in text.replace("\r", "").replace("\x16", "").splitlines():
        event = re.match(r"^=== (RUN|CONT|NAME|PAUSE)\s+(\S+)", line)
        if event:
            current = event[2]
            if event[1] == "RUN":
                parsed["runs"][current] = parsed["runs"].get(current, 0) + 1
            continue
        result = re.match(r"^\s*--- (PASS|FAIL|SKIP): (\S+) \([0-9.]+s\)$", line)
        if result:
            parsed["results"].setdefault(result[2], []).append(result[1])
            parsed["lines"].setdefault(result[2], []).append(line)
            continue
        if current:
            parsed["output"].setdefault(current.split("/")[0], []).append(line)
    return parsed


def has_result(parsed, name, result):
    if parsed["runs"].get(name) != 1 or parsed["results"].get(name) != [result]:
        return False
    if result == "PASS":
        for child in parsed["runs"]:
            if child.startswith(name + "/") and (parsed["runs"][child] != 1 or parsed["results"].get(child) != ["PASS"]):
                return False
    return True


def assertion_lines(parsed, name, expression):
    if not has_result(parsed, name, "FAIL"):
        return []
    return [line for line in parsed["output"].get(name, []) if re.search(expression, line)]


def ordered_targets(package, labels):
    prefix = "//" + PACKAGES[package] + ":" + BINARY[package]
    if not labels or len(labels) != len(set(labels)):
        raise ValueError("missing or duplicate target labels")
    indexed = {}
    for label in labels:
        match = re.fullmatch(re.escape(prefix) + r"(?:_shard_([0-9]+))?", label)
        if not match:
            raise ValueError("unexpected target label: " + label)
        number = int(match[1]) if match[1] else 1
        if number in indexed or number < 1 or (match[1] and number < 2):
            raise ValueError("invalid shard number: " + label)
        indexed[number] = label
    if set(indexed) != set(range(1, len(indexed) + 1)):
        raise ValueError("the current graph's shards are not contiguous")
    if package == "store" and len(indexed) < 2:
        raise ValueError("store's shard deal requires at least two actual shards")
    return [indexed[i] for i in sorted(indexed)]


def collect(out, package):
    bep = out / "bep.json"
    results = {}
    copies = {}
    errors = []
    if not bep.is_file():
        raise ValueError("Bazel wrote no build event file: " + str(bep))
    for line in bep.read_text().splitlines():
        event = json.loads(line)
        identity = event.get("id", {})
        if "testSummary" in identity:
            label = identity["testSummary"]["label"]
            if label in results:
                errors.append("duplicate test summary: " + label)
            results[label] = event.get("testSummary", {}).get("overallStatus", "MISSING")
        if "testResult" not in identity:
            continue
        label = identity["testResult"]["label"]
        prefix = "//" + PACKAGES[package] + ":"
        if not label.startswith(prefix):
            errors.append("test result outside package: " + label)
            continue
        result_id = identity["testResult"]
        if any(result_id.get(key, 1) != 1 for key in ("run", "shard", "attempt")):
            errors.append("unexpected run, attempt or Bazel shard: " + repr(result_id))
        outputs = event.get("testResult", {}).get("testActionOutput", [])
        logs = [item for item in outputs if item.get("name") == "test.log"]
        if len(logs) != 1:
            errors.append("expected exactly one test.log: " + label)
            continue
        uri = urllib.parse.urlparse(logs[0].get("uri", ""))
        if uri.scheme != "file" or uri.netloc:
            errors.append("test.log is not a local file: " + label)
            continue
        source = pathlib.Path(urllib.parse.unquote(uri.path))
        destination = out / label.split(":", 1)[1]
        if label in copies:
            errors.append("duplicate test result: " + label)
            continue
        copies[label] = str(source)
        destination.mkdir(parents=True, exist_ok=True)
        try:
            shutil.copy2(source, destination / "test.log")
            outputs_dir = source.parent / "test.outputs"
            if outputs_dir.is_dir():
                shutil.copytree(outputs_dir, destination / "test.outputs", dirs_exist_ok=True)
        except OSError as error:
            errors.append(str(error))
    (out / "statuses.json").write_text(json.dumps(results, indent=2) + "\n")
    (out / "collection.json").write_text(json.dumps({"logs": copies, "errors": errors}, indent=2) + "\n")
    if errors:
        raise ValueError("; ".join(errors))


def raw_exit(path):
    value = path.read_text().strip()
    if not re.fullmatch(r"[0-9]+", value):
        raise ValueError("invalid raw exit: " + str(path))
    return int(value)


def step_passed(out, name):
    return raw_exit(out / "steps" / name / "raw.exit") == 0


def read_run(out, package):
    labels = (out / "targets.txt").read_text().splitlines()
    statuses = json.loads((out / "statuses.json").read_text())
    if raw_exit(out / "collect.exit") != 0:
        raise ValueError("log collection failed: " + str(out))
    parsed = {}
    for label in labels:
        target = label.split(":", 1)[1]
        log = out / target / "test.log"
        if not log.is_file() or label not in statuses:
            raise ValueError("missing log or Bazel summary: " + label)
        parsed[target] = parse_log(log.read_text(errors="replace"))
    if set(statuses) != set(labels):
        raise ValueError("Bazel summaries do not cover exactly the requested targets")
    return labels, statuses, parsed


def deal_of(out, package):
    labels = (out / "queries" / (package + ".targets")).read_text().splitlines()
    if len(labels) == 1:
        return {}
    run = out / "runs" / ("deal-" + package)
    target = BINARY[package] + "_shards_test"
    label = "//" + PACKAGES[package] + ":" + target
    if raw_exit(run / "raw.exit") != 0 or raw_exit(run / "collect.exit") != 0:
        raise ValueError(package + " shard deal failed")
    statuses = json.loads((run / "statuses.json").read_text())
    if statuses.get(label) != "PASSED":
        raise ValueError(package + " shard deal did not pass")
    deals = {}
    text = (run / target / "test.log").read_text()
    shard_counts = {int(number) for number in re.findall(r"^shard-partition-check: shard ([0-9]+) of ", text, re.M)}
    if shard_counts != set(range(1, len(labels) + 1)):
        raise ValueError("binary shard deal differs from the current target graph")
    for number, test in re.findall(r"^shard-partition-check: deal ([0-9]+) (\S+)$", text, re.M):
        if test in deals:
            raise ValueError("test dealt more than once: " + test)
        deals[test] = BINARY[package] + ("_shard_" + number if number != "1" else "")
    return deals


def inspect_run(run, package, selected, deals, control=None):
    labels, statuses, parsed = read_run(run, package)
    actual = (run.parent.parent / "queries" / (package + ".targets")).read_text().splitlines()
    if labels != ordered_targets(package, actual):
        raise ValueError("run omitted or changed targets from the current graph")
    problems = []
    rows = []
    owning = {}
    sharded = len(labels) > 1
    for test in selected:
        target = deals.get(test) if sharded else BINARY[package]
        if target not in parsed:
            problems.append(test + ": no owning target from the binary's deal")
            continue
        owning[test] = target
        own = parsed[target]
        listed = True
        if sharded:
            shard_file = run / target / "test.outputs/shard-tests.txt"
            listed = shard_file.is_file() and shard_file.read_text().splitlines().count(test) == 1
        expected = "FAIL" if control and test == control["test"] else "PASS"
        unique = sum(item["runs"].get(test, 0) for item in parsed.values()) == 1
        lines = own["lines"].get(test, [])
        matches = assertion_lines(own, test, control["assertion"]) if control else []
        valid = unique and listed and has_result(own, test, expected)
        if control:
            valid = valid and bool(matches)
        elif package in requirements()["tests"]:
            for subtest in requirements()["tests"][package][test]["subtests"]:
                valid = valid and has_result(own, test + "/" + subtest, "PASS")
        if not valid:
            problems.append(test + ": missing, skipped, duplicated, wrongly attributed or wrong assertion")
        child_lines = [line for name, child in own["lines"].items() if name.startswith(test + "/") for line in child]
        rows.append({"test": test, "target": target, "shard_listed": listed, "own_lines": lines, "subtest_lines": child_lines, "assertions": matches, "holds": valid})
    for label in labels:
        target = label.split(":", 1)[1]
        status = statuses[label]
        own_tests = [test for test in selected if owning.get(test) == target]
        data = parsed[target]
        if own_tests:
            expected_status = "FAILED" if control else "PASSED"
            if status != expected_status:
                problems.append(label + ": expected " + expected_status + ", got " + status)
        elif status != "PASSED":
            text = (run / target / "test.log").read_text(errors="replace")
            listing = run / target / "test.outputs/shard-tests.txt"
            empty = (listing.is_file() and not set(listing.read_text().splitlines()).intersection(selected)
                     and not data["runs"] and not data["results"]
                     and ("holds no test of github.com/sjawhar/envoy/" + PACKAGES[package].removeprefix("packages/envoy/") + " that passed or failed") in text
                     and status == "FAILED")
            if not empty:
                problems.append(label + ": nonempty or unexplained target failure: " + status)
        for name, results in data["results"].items():
            root = name.split("/")[0]
            if root not in selected or "SKIP" in results:
                problems.append(target + ": unexpected or skipped test " + name)
            if not control and results != ["PASS"]:
                problems.append(target + ": nonpassing result " + name)
        for name, count in data["runs"].items():
            if count != 1 or len(data["results"].get(name, [])) != 1:
                problems.append(target + ": duplicate or incomplete case " + name)
        if sharded:
            listing = run / target / "test.outputs/shard-tests.txt"
            if not listing.is_file():
                problems.append(target + ": missing shard-tests.txt")
            elif any(test in listing.read_text().splitlines() and owning.get(test) != target for test in selected):
                problems.append(target + ": selected test is listed in the wrong shard")
        text = (run / target / "test.log").read_text(errors="replace")
        if re.search(r"panic:|fatal error:|WARNING: DATA RACE|wrapper[.]sh: case cap:", text):
            problems.append(target + ": panic, race or wrapper error")
    code = raw_exit(run / "raw.exit")
    quiet_failure = any(statuses[label] == "FAILED" for label in labels)
    if control and code != 3:
        problems.append("a caught control requires Bazel test failure exit 3, got " + str(code))
    if not control and code != (3 if quiet_failure else 0):
        problems.append("Bazel raw exit does not match the attributed target outcomes: " + str(code))
    return {"raw_exit": code, "rows": rows, "problems": problems, "holds": not problems}


def mutation_evidence(directory, head):
    commit = (directory / "mutation.commit").read_text().strip()
    if not re.fullmatch(r"[0-9a-f]{40}", commit) or commit == head:
        raise ValueError("missing distinct local mutation commit: " + str(directory))
    for name in ("mutation.diff", "mutation.pack"):
        if not (directory / name).is_file() or (directory / name).stat().st_size == 0:
            raise ValueError("missing mutation evidence: " + name)
    if raw_exit(directory / "restore.exit") != 0:
        raise ValueError("mutation was not restored")
    return commit


def summarize(out, head):
    report = {"head": head, "verification": requirements()["verification"], "positive": {}, "controls": {}, "problems": []}
    for step in ("identity", "bazel", "bun", "query-store", "targets-store", "sources-store", "query-pgmigrate", "targets-pgmigrate", "sources-pgmigrate", "final-identity"):
        try:
            if not step_passed(out, step):
                report["problems"].append(step + " failed")
        except (OSError, ValueError) as error:
            report["problems"].append(step + ": " + str(error))
    deals = {}
    for package in requirements()["tests"]:
        try:
            deals[package] = deal_of(out, package)
        except (OSError, ValueError) as error:
            deals[package] = {}
            report["problems"].append(str(error))
    for package, tests in requirements()["tests"].items():
        try:
            result = inspect_run(out / "runs" / ("positive-" + package), package, list(tests), deals[package])
            if raw_exit(out / "steps" / ("positive-" + package) / "raw.exit") != result["raw_exit"]:
                result["problems"].append("positive wrapper exit differs from the original Bazel exit")
                result["holds"] = False
            report["positive"][package] = result
            report["problems"].extend(result["problems"])
        except (OSError, ValueError, KeyError) as error:
            report["problems"].append(package + ": " + str(error))
    for control in requirements()["controls"]:
        identifier = control["id"]
        try:
            mutation = out / "mutations" / identifier
            commit = mutation_evidence(mutation, head)
            if raw_exit(out / "steps" / identifier / "raw.exit") != raw_exit(mutation / "raw.exit"):
                raise ValueError("mutation wrapper exit differs from the original command")
            result = inspect_run(out / "runs" / identifier, control["package"], [control["test"]], deals[control["package"]], control)
            if raw_exit(mutation / "raw.exit") != result["raw_exit"]:
                result["problems"].append("shared helper and command raw exits differ")
                result["holds"] = False
            result.update({"part": control["part"], "local_commit": commit})
            report["controls"][identifier] = result
            report["problems"].extend(identifier + ": " + problem for problem in result["problems"])
        except (OSError, ValueError, KeyError) as error:
            report["problems"].append(identifier + ": " + str(error))
    report["holds"] = not report["problems"]
    (out / "verdict.json").write_text(json.dumps(report, indent=2) + "\n")
    lines = ["# Store checks at " + head, "", "Verification: " + report["verification"], "", "The graph query, all raw exits, BEP files, full logs, shard lists and local mutation objects are retained beside this summary.", ""]
    for group, results in (("Positive", report["positive"]), ("Controls", report["controls"])):
        lines += ["## " + group, ""]
        for name, result in results.items():
            lines += ["### " + name, "", "Raw Bazel exit: " + str(result["raw_exit"]), ""]
            if "local_commit" in result:
                lines += [result["part"] + "; local never-pushed commit `" + result["local_commit"] + "` (shared recorder; no ref moved).", ""]
            for row in result["rows"]:
                lines += ["`" + row["test"] + "` in `" + row["target"] + "`; shard list: " + str(row["shard_listed"]) + "; holds: " + str(row["holds"]), "", "```", *row["own_lines"], *row["subtest_lines"], *row["assertions"], "```", ""]
    lines += ["## Problems", "", *["- " + problem for problem in report["problems"]], "", "Verdict: " + ("pass" if report["holds"] else "FAIL"), ""]
    (out / "summary.md").write_text("\n".join(lines))
    print("\n".join(lines))
    return 0 if report["holds"] else 1


def index_readings(path, head, base):
    text = path.read_text(errors="replace")
    parsed = parse_log(text)
    if not has_result(parsed, INDEX_TEST, "PASS"):
        raise ValueError("two-build measurement did not run and pass its own phase collection")
    records = []
    for line in parsed["output"].get(INDEX_TEST, []):
        if "INDEX_SWAP_MEASUREMENT " in line:
            records.append(json.loads(line.split("INDEX_SWAP_MEASUREMENT ", 1)[1]))
    phases = {}
    for record in records:
        phase = record["phase"]
        if phase in phases:
            raise ValueError("duplicate index phase " + phase)
        phases[phase] = record
    if set(phases) != {"base-database", "after-head-boot", "after-base-boot"}:
        raise ValueError("missing index phase, including a rollback after the mutated head")
    for phase, record in phases.items():
        if record.get("base_build") != base or record.get("head_build") != head:
            raise ValueError("index reading names the wrong base or head")
        expected = head if phase == "after-head-boot" else base
        if record.get("healthz_commit") != expected:
            raise ValueError("server's health stamp differs from the selected build")
        indexes = record.get("indexes", [])
        if not indexes or len({item["name"] for item in indexes}) != len(indexes):
            raise ValueError("empty or duplicate index inventory")
        for item in indexes:
            if not isinstance(item.get("oid"), int) or item["oid"] <= 0 or not item.get("definition"):
                raise ValueError("index inventory lacks an oid or pg_get_indexdef")
            if not all(item.get(key) is True for key in ("valid", "ready", "live")):
                raise ValueError("inventory holds an unreadable index")
    if not phases["after-head-boot"].get("head_builder_ended"):
        raise ValueError("the head's boot build did not end")
    before = phases["base-database"]["indexes"]
    after = phases["after-head-boot"]["indexes"]
    rollback = phases["after-base-boot"]["indexes"]
    legacy = "CREATE INDEX search_items_search ON public.search_items USING gin (search) WITH (fastupdate=off)"
    wanted = "CREATE INDEX search_items_search ON public.search_items USING gin (project_key, kind, search) WITH (fastupdate=off)"
    word = lambda items: next((item["definition"] for item in items if item["name"] == "search_items_search"), "")
    if word(before) != legacy:
        raise ValueError("the base seed did not begin with its legacy word index")
    gin = [item["name"] for item in after if item["method"] == "gin" and item["on_search"]]
    return {"phases": phases, "word_index_wanted": wanted, "word_index_after_head": word(after), "word_index_is_wanted": word(after) == wanted,
            "only_gin_on_search_is_word": gin == ["search_items_search"], "gin_on_search_after_head": gin,
            "base_boot_left_set_and_oids": after == rollback, "base_built_indexes": any("building a search index" in line or "built a search index" in line for line in phases["after-base-boot"].get("index_lines", []))}


def index_verdict(out, mode, head, base):
    code = raw_exit(out / "raw.exit")
    result = index_readings(out / "raw.log", head, base)
    if code != 0:
        raise ValueError("two-build command raw exit is " + str(code) + "; failure to reach a phase is not a caught control")
    if mode == "positive":
        holds = result["word_index_is_wanted"] and result["only_gin_on_search_is_word"] and result["base_boot_left_set_and_oids"] and not result["base_built_indexes"]
    elif mode == "b":
        holds = result["word_index_after_head"] == "CREATE INDEX search_items_search ON public.search_items USING gin (search) WITH (fastupdate=off)"
    else:
        after = result["phases"]["after-head-boot"]["indexes"]
        rollback = result["phases"]["after-base-boot"]["indexes"]
        head_names = {item["name"] for item in after}
        new = [item for item in rollback if item["name"] == "search_items_search" and item["name"] not in head_names]
        holds = ("search_items_search" not in head_names and len(new) == 1 and new[0]["definition"] == "CREATE INDEX search_items_search ON public.search_items USING gin (search) WITH (fastupdate=off)"
                 and not result["base_boot_left_set_and_oids"] and result["base_built_indexes"])
    result.update({"mode": mode, "head": head, "base": base, "raw_exit": code, "holds": holds})
    (out / "verdict.json").write_text(json.dumps(result, indent=2) + "\n")
    print(json.dumps(result, indent=2))
    return 0 if holds else 1


def index_summary(out, head, base):
    report = {"head": head, "base": base, "parts": "cb-index-swap (2), controls (b), (c)", "runs": {}, "problems": []}
    for step in ("identity", "base-fetch", "base-archive", "base-unpack", "base-install", "base-node-modules", "base-build", "head-install", "final-identity"):
        try:
            if not step_passed(out, step):
                report["problems"].append(step + " failed")
        except (OSError, ValueError) as error:
            report["problems"].append(step + ": " + str(error))
    for mode in ("positive", *os.environ.get("SWAP_CONTROLS", "").split()):
        name = "positive" if mode == "positive" else "index-" + mode
        try:
            expected = head
            if mode != "positive":
                mutation = out / "mutations" / name
                expected = mutation_evidence(mutation, head)
                if raw_exit(out / "steps" / name / "raw.exit") != raw_exit(mutation / "raw.exit"):
                    raise ValueError("mutation wrapper exit differs from the original command")
                if raw_exit(mutation / "raw.exit") != 0:
                    raise ValueError("mutation command failed before a complete reading")
            run = out / "runs" / name
            if raw_exit(out / "steps" / name / "raw.exit") != raw_exit(run / "raw.exit"):
                raise ValueError("step wrapper exit differs from the original measurement command")
            verdict = index_verdict(run, mode, expected, base)
            if verdict != 0:
                raise ValueError("the specified reading did not hold")
            if raw_exit(run / "verdict.exit") != 0:
                raise ValueError("the original evaluator did not pass")
            result = json.loads((run / "verdict.json").read_text())
            result["own_pass_lines"] = parse_log((run / "raw.log").read_text())["lines"][INDEX_TEST]
            report["runs"][name] = result
        except (OSError, ValueError, KeyError) as error:
            report["problems"].append(name + ": " + str(error))
    report["holds"] = not report["problems"]
    (out / "verdict.json").write_text(json.dumps(report, indent=2) + "\n")
    lines = ["# Index rollback at " + head, "", report["parts"], "", "Base: `" + base + "`", ""]
    for name, result in report["runs"].items():
        lines += ["## " + name, "", "Selected head or local never-pushed mutation: `" + result["head"] + "`", "", "```", *result["own_pass_lines"], "```", "", "```json", json.dumps(result, indent=2), "```", ""]
    lines += ["## Problems", "", *["- " + problem for problem in report["problems"]], "", "Verdict: " + ("pass" if report["holds"] else "FAIL"), ""]
    (out / "summary.md").write_text("\n".join(lines))
    print("\n".join(lines))
    return 0 if report["holds"] else 1


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("action", choices=["targets", "sources", "names", "controls", "collect", "summarize", "index-verdict", "index-summary"])
    parser.add_argument("arguments", nargs="*")
    args = parser.parse_args()
    values = args.arguments
    if args.action == "targets":
        package, source, destination = values
        labels = [line.strip() for line in pathlib.Path(source).read_text().splitlines() if line.startswith("//")]
        labels = ordered_targets(package, labels)
        pathlib.Path(destination).write_text("\n".join(labels) + "\n")
        print("current graph:", *labels, sep="\n")
        if package == "store":
            print("Verification's six-shard range is descriptive; running all", len(labels), "current shards")
    elif args.action == "sources":
        tree, package = values
        directory = pathlib.Path(tree) / PACKAGES[package]
        for test in requirements()["tests"][package]:
            sources = [str(path) for path in directory.glob("*_test.go") if re.search(r"^func " + re.escape(test) + r"\(t \*testing[.]T\)", path.read_text(), re.M)]
            if len(sources) != 1:
                raise ValueError(test + ": expected exactly one source definition")
            build = (directory / "BUILD.bazel").read_text()
            if package == "store" and (("\"" + test + "\"") in build or (directory / "no_database_tests" / test).exists()):
                raise ValueError(test + ": belongs to a separate part target")
            if pathlib.Path(sources[0]).name not in build and 'glob(["*_test.go"])' not in build:
                raise ValueError(test + ": source is absent from the package test binary's declared srcs")
            print(test + ": " + sources[0])
    elif args.action == "names":
        print("^(" + "|".join(requirements()["tests"][values[0]]) + ")$")
    elif args.action == "controls":
        for control in requirements()["controls"]:
            print("\t".join(control[key] for key in ("id", "package", "patch", "test")))
    elif args.action == "collect":
        collect(pathlib.Path(values[0]), values[1])
    elif args.action == "summarize":
        return summarize(pathlib.Path(values[0]), values[1])
    elif args.action == "index-summary":
        return index_summary(pathlib.Path(values[0]), values[1], values[2])
    else:
        return index_verdict(pathlib.Path(values[0]), *values[1:])
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, KeyError, TypeError) as error:
        print("store-checks evidence: " + str(error), file=sys.stderr)
        sys.exit(1)

