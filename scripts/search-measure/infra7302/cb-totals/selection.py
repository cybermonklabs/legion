#!/usr/bin/env python3
import argparse
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import shlex
import re
import shutil
import subprocess
import sys
import urllib.parse


PACKAGE = "packages/envoy/internal/dispatch/api"
PREFIX = "//" + PACKAGE + ":api_test"
ROOT = re.compile(r"(?:Test|Fuzz|Example)[A-Za-z0-9_]*\Z")


def distinct(values, what):
    if not values or len(values) != len(set(values)):
        raise ValueError(what + " must be nonempty and distinct")
    return values


def read_names(path):
    names = [line.split("\t")[0] for line in path.read_text().splitlines() if line]
    distinct(names, "requested roots")
    if any(not ROOT.fullmatch(name) for name in names):
        raise ValueError("only whole Test, Fuzz or Example roots are supported")
    return names


def whole_roots(pattern):
    match = re.fullmatch(r"\^\(([^()]*)\)\$", pattern.replace("$$", "$"))
    if not match:
        raise ValueError("target selection must be an exact anchored whole-root alternation: " + pattern)
    names = match[1].split("|")
    distinct(names, "target selection roots")
    if any(not ROOT.fullmatch(name) for name in names):
        raise ValueError("unsupported target selection: " + pattern)
    return names


def ordered_labels(labels):
    distinct(labels, "queried targets")
    indexed = {}
    for label in labels:
        match = re.fullmatch(re.escape(PREFIX) + r"(?:_shard_([2-9]|[1-9][0-9]+))?", label)
        if not match:
            raise ValueError("unexpected target: " + label)
        indexed[int(match[1] or 1)] = label
    if len(indexed) < 2 or set(indexed) != set(range(1, len(labels) + 1)):
        raise ValueError("the current binary must have a contiguous native shard universe")
    return [indexed[index] for index in sorted(indexed)]


def target_selection(rule, index, count):
    attributes = {row["name"]: row for row in rule.get("attribute", [])}
    args = attributes.get("args", {}).get("stringListValue", [])
    for row in attributes.get("env", {}).get("stringDictValue", []):
        if row["key"] in ("TESTBRIDGE_TEST_ONLY", "LEGION_GO_SHARD_FILTER") and row.get("value"):
            raise ValueError("configured environment selection is unsupported")
    if "--tagged" in args or "--shard" not in args:
        raise ValueError(rule["name"] + ": unsupported wrapper selection")
    at = args.index("--shard")
    if args[at + 1:at + 3] != [str(index), str(count)]:
        raise ValueError(rule["name"] + ": native shard arguments differ from the queried universe")
    inner = [i for i, arg in enumerate(args) if "api_test_inner" in arg]
    if len(inner) != 1:
        raise ValueError(rule["name"] + ": no unique configured inner binary")
    run, skip = None, []
    selected = args[inner[0] + 1:]
    at = 0
    while at < len(selected):
        arg = selected[at]
        flag, equal, value = arg.partition("=")
        if flag in ("-test.run", "--test.run", "-test.skip", "--test.skip"):
            if not equal:
                at += 1
                if at == len(selected):
                    raise ValueError("missing value for " + arg)
                value = selected[at]
            roots = whole_roots(value)
            if flag.endswith("run"):
                run = roots
            else:
                skip = roots
        elif flag in ("-test.list", "--test.list", "-test.bench", "--test.bench", "-test.fuzz", "--test.fuzz", "--", "-"):
            raise ValueError("unsupported configured selection argument: " + arg)
        elif flag in ("-test.count", "--test.count") and (not equal or value != "1"):
            raise ValueError("repeated configured tests are unsupported")
        at += 1
    return run, skip


def native_catalog(labels, query, text, head):
    labels = ordered_labels(labels)
    rules = {}
    for target in query:
        rule = target.get("rule", {})
        name = re.sub(r"^@@?(?=//)", "", rule.get("name", ""))
        if name in labels:
            if name in rules:
                raise ValueError("multiple configured target identities: " + name)
            rules[name] = rule
    if set(rules) != set(labels):
        raise ValueError("configured arguments do not cover the queried universe")
    members = [[] for _ in labels]
    counts, totals, success = {}, [], []
    for line in text.replace("\x16", "").replace("\r", "").splitlines():
        match = re.fullmatch(r"shard-partition-check: deal ([1-9][0-9]*) (\S+)", line)
        if match:
            index = int(match[1]) - 1
            if index >= len(labels) or not ROOT.fullmatch(match[2]):
                raise ValueError("unknown native partition member: " + line)
            members[index].append(match[2])
        match = re.fullmatch(r"shard-partition-check: shard ([1-9][0-9]*) of ([1-9][0-9]*) \(TEST_SHARD_INDEX=([0-9]+)\): ([0-9]+) tests", line)
        if match:
            index, count, native, roots = map(int, match.groups())
            if index in counts or count != len(labels) or native != index - 1:
                raise ValueError("inconsistent native shard census")
            counts[index] = roots
        match = re.fullmatch(r"shard-partition-check: total: ([0-9]+) tests declared, ([0-9]+) listed over ([0-9]+) shards", line)
        if match:
            totals.append(tuple(map(int, match.groups())))
        match = re.fullmatch(r"shard-partition-check: each of the ([0-9]+) tests runs in exactly one of the ([0-9]+) shards", line)
        if match:
            success.append(tuple(map(int, match.groups())))
    all_members = [name for shard in members for name in shard]
    distinct(all_members, "native partition membership")
    count = len(all_members)
    if totals != [(count, count, len(labels))] or success != [(count, len(labels))]:
        raise ValueError("missing or inconsistent successful native declaration/partition census")
    if counts != {index + 1: len(shard) for index, shard in enumerate(members)}:
        raise ValueError("missing or duplicate native shard counts")
    targets = []
    for index, label in enumerate(labels):
        run, skip = target_selection(rules[label], index, len(labels))
        targets.append({"label": label, "members": members[index], "run": run, "skip": skip})
    return {"head": head, "targets": targets}


def select(catalog, names):
    distinct(names, "requested roots")
    if any(not ROOT.fullmatch(name) for name in names):
        raise ValueError("only whole roots are supported")
    targets = catalog["targets"]
    distinct([row["label"] for row in targets], "catalog targets")
    owners = {}
    for row in targets:
        if len(row["members"]) != len(set(row["members"])):
            raise ValueError("duplicate native shard membership")
        for name in row["members"]:
            if not ROOT.fullmatch(name) or name in owners:
                raise ValueError("unknown or multiply owned native member: " + name)
            owners[name] = row
    for name in names:
        if name not in owners:
            raise ValueError("requested root is absent from the native partition: " + name)
        owner = owners[name]
        if name in owner["skip"] or (owner["run"] is not None and name not in owner["run"]):
            raise ValueError("requested root is outside its target's effective declared selection: " + name)
    result = []
    for row in targets:
        roots = [name for name in names if owners[name] is row]
        if not roots:
            continue
        excluded = sorted(set(row["members"]).difference(roots) | set(row["skip"]))
        pattern = "^(" + "|".join(excluded) + ")$" if excluded else None
        args = ["-test.skip=" + pattern] if pattern else []
        check_argv(args, os.environ)
        result.append({"label": row["label"], "roots": roots, "skip": pattern, "args": args,
                       "members": row["members"], "declared": sorted(owners)})
    return result


def check_argv(argv, env, single_limit=None, total_limit=None, reserve=16384):
    single_limit = single_limit or min(131072, os.sysconf("SC_PAGESIZE") * 32)
    total_limit = total_limit or os.sysconf("SC_ARG_MAX")
    values = [os.fsencode(value) for value in argv]
    environment = [os.fsencode(key + "=" + value) for key, value in env.items()]
    if any(b"\0" in value or len(value) + 1 > single_limit for value in values + environment):
        raise ValueError("native argv or environment exceeds the per-string limit")
    size = sum(len(value) + 1 for value in values + environment) + 8 * (len(values) + len(environment) + 2)
    if size + reserve > total_limit:
        raise ValueError("native argv and environment exceed ARG_MAX with launch reserve")


def collect(directory, label, head, target=None):
    receipt = {"head": head, "run": str(directory), "label": label, "outputs": [], "errors": []}
    target = target or directory / label.rsplit(":", 1)[1]
    target.mkdir(parents=True, exist_ok=True)
    summaries, results = [], []
    for line in (directory / "bep.json").read_text().splitlines():
        event = json.loads(line)
        identity = event.get("id", {})
        for kind, rows in (("testSummary", summaries), ("testResult", results)):
            if kind in identity:
                if identity[kind].get("label") != label:
                    receipt["errors"].append("unexpected executed target: " + str(identity[kind]))
                else:
                    rows.append(event)
    if len(summaries) != 1 or len(results) != 1:
        receipt["errors"].append("expected one target summary and one native result")
    if len(summaries) == 1:
        receipt["status"] = summaries[0].get("testSummary", {}).get("overallStatus", "MISSING")
    seen = set()
    for event in results:
        identity = event["id"]["testResult"]
        receipt["result_identity"] = identity
        if any(identity.get(key, 1) != 1 for key in ("run", "shard", "attempt")):
            receipt["errors"].append("unexpected native run, attempt or Bazel shard")
        for output in event.get("testResult", {}).get("testActionOutput", []):
            item = dict(output, available=False)
            receipt["outputs"].append(item)
            name = output.get("name", "")
            path = PurePosixPath(name)
            if not name or path.is_absolute() or ".." in path.parts or name in seen:
                receipt["errors"].append("unsafe or duplicate BEP output name: " + name)
                continue
            seen.add(name)
            uri = urllib.parse.urlparse(output.get("uri", ""))
            if uri.scheme != "file" or uri.netloc:
                item["unavailable"] = "BEP output is not a local file"
                receipt["errors"].append(name + ": " + item["unavailable"])
                continue
            source = Path(urllib.parse.unquote(uri.path))
            destination = target / name
            try:
                destination.parent.mkdir(parents=True, exist_ok=True)
                shutil.copy2(source, destination)
                item.update(available=True, path=str(destination), bytes=destination.stat().st_size,
                            sha256=hashlib.sha256(destination.read_bytes()).hexdigest())
            except OSError as error:
                item["unavailable"] = str(error)
                receipt["errors"].append(name + ": " + str(error))
    if "test.log" not in seen:
        receipt["errors"].append("BEP references no test.log")
    (directory / "collection.json").write_text(json.dumps(receipt, indent=2) + "\n")
    (directory / "collect.exit").write_text("1\n" if receipt["errors"] else "0\n")
    return receipt


def execute(plan, directory, head, base):
    directory.mkdir(parents=True, exist_ok=True)
    distinct([row["label"] for row in plan], "executed targets")
    commands = []
    for row in plan:
        target = directory / row["label"].rsplit(":", 1)[1]
        bep = target / "command/bep.json"
        command = base + ["--build_event_json_file=" + str(bep), "--nobuild_event_json_file_path_conversion"]
        command += ["--test_arg=" + arg for arg in row["args"]] + [row["label"]]
        check_argv(command, os.environ)
        commands.append((row, target, bep, command))
    (directory / "targets.txt").write_text("".join(row["label"] + "\n" for row in plan))
    (directory / "selection.json").write_text(json.dumps(plan, indent=2) + "\n")
    (directory / "command.txt").write_text("".join(shlex.join(command) + "\n" for _, _, _, command in commands))
    raw, collected = 0, 0
    for row, target, bep, command in commands:
        command_out = bep.parent
        command_out.mkdir(parents=True, exist_ok=True)
        (command_out / "argv.json").write_text(json.dumps(command, indent=2) + "\n")
        with (command_out / "raw.log").open("wb") as log:
            result = subprocess.run(command, stdout=log, stderr=subprocess.STDOUT, check=False)
        code = result.returncode if result.returncode >= 0 else 128 - result.returncode
        (command_out / "raw.exit").write_text(str(code) + "\n")
        with (command_out / "raw.log").open("rb") as log:
            shutil.copyfileobj(log, sys.stdout.buffer)
        sys.stdout.flush()
        if code and (not raw or (raw == 3 and code != 3)):
            raw = code
        try:
            receipt = collect(command_out, row["label"], head, target)
            if row["roots"]:
                for filename, expected in (("shard-tests.txt", row["members"]),
                                           ("declared-tests.txt", row["declared"])):
                    actual = (target / "test.outputs" / filename).read_text().splitlines()
                    if len(actual) != len(set(actual)) or sorted(actual) != sorted(expected):
                        receipt["errors"].append("wrapper native census differs from the successful deal: " + filename)
                (command_out / "collection.json").write_text(json.dumps(receipt, indent=2) + "\n")
                (command_out / "collect.exit").write_text("1\n" if receipt["errors"] else "0\n")
            collected |= bool(receipt["errors"])
        except (OSError, ValueError) as error:
            collected = 1
            (command_out / "collection-error.txt").write_text(str(error) + "\n")
            (command_out / "collect.exit").write_text("1\n")
    (directory / "raw.exit").write_text(str(raw) + "\n")
    (directory / "collect.exit").write_text(str(int(bool(collected))) + "\n")
    return raw


def preflight(directory, base):
    if not base:
        raise ValueError("missing native base command")
    for path in sorted(directory.glob("*-plan.json")):
        stem = path.name.removesuffix("-plan.json")
        steps = [stem] if stem in ("deal", "positive") else ["control-" + stem, "restored-" + stem]
        for row in json.loads(path.read_text()):
            for step in steps:
                command = base + [
                    "--build_event_json_file=" + str(directory / step / row["label"].rsplit(":", 1)[1] / "command/bep.json"),
                    "--nobuild_event_json_file_path_conversion",
                ]
                command += ["--test_arg=" + arg for arg in row["args"]] + [row["label"]]
                check_argv(command, os.environ)


def main():
    parser = argparse.ArgumentParser()
    sub = parser.add_subparsers(dest="action", required=True)
    names = sub.add_parser("names")
    names.add_argument("path", type=Path)
    catalog = sub.add_parser("catalog")
    catalog.add_argument("out", type=Path)
    catalog.add_argument("head")
    plan = sub.add_parser("plan")
    plan.add_argument("catalog", type=Path)
    plan.add_argument("names", type=Path)
    plan.add_argument("output", type=Path)
    run = sub.add_parser("execute")
    run.add_argument("plan", type=Path)
    run.add_argument("directory", type=Path)
    run.add_argument("head")
    run.add_argument("command", nargs=argparse.REMAINDER)
    prepare = sub.add_parser("preflight")
    prepare.add_argument("directory", type=Path)
    prepare.add_argument("command", nargs=argparse.REMAINDER)
    args = parser.parse_args()
    if args.action == "names":
        read_names(args.path)
    elif args.action == "catalog":
        for filename in ("raw.exit", "collect.exit"):
            if (args.out / "deal" / filename).read_text().strip() != "0":
                raise ValueError("native deal did not succeed: " + filename)
        receipt = json.loads((args.out / "deal/api_test_shards_test/command/collection.json").read_text())
        if receipt.get("status") != "PASSED":
            raise ValueError("native deal has no successful BEP target summary")
        value = native_catalog((args.out / "targets.txt").read_text().splitlines(),
                               [json.loads(line) for line in (args.out / "configured-targets.jsonl").read_text().splitlines()],
                               (args.out / "deal/api_test_shards_test/test.log").read_text(), args.head)
        (args.out / "catalog.json").write_text(json.dumps(value, indent=2) + "\n")
    elif args.action == "plan":
        value = select(json.loads(args.catalog.read_text()), read_names(args.names))
        args.output.parent.mkdir(parents=True, exist_ok=True)
        args.output.write_text(json.dumps(value, indent=2) + "\n")
    elif args.action == "preflight":
        command = args.command[1:] if args.command[:1] == ["--"] else args.command
        preflight(args.directory, command)
    else:
        command = args.command[1:] if args.command[:1] == ["--"] else args.command
        return execute(json.loads(args.plan.read_text()), args.directory, args.head, command)
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, KeyError) as error:
        print("native selection refused: " + str(error), file=sys.stderr)
        sys.exit(2)
