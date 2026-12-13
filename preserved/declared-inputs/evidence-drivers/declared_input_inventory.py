#!/usr/bin/env python3
"""Issue-evidence verifier for declared-input-inventory and retirement controls P5-P7.

See declared-input-inventory.md beside this file for the schema and commands.
This program reads explicit source audits and existing collector output. It does
not discover runtime reads, execute targets, parse raw reports, or compute keys.
"""

import argparse
from collections import defaultdict
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys


KINDS = ("tool", "download", "checkout", "history", "configuration", "image", "service")
COORDINATES = ("run", "shard", "attempt")
PARSING_ONLY = "//.github/ci/jobs:envoy-e2e-local_steps"
RETIREMENT_COMMIT = "1e1d303357fd92b72400f67afb22ea0fcd539011"
COLLECTOR = ".github/actions/bazel-test:test-results.jsonl"
LIST_SHA256 = "48f0e0bc47e7bad32c47508a45b3fb8185320a940a7730a795abb617a3809819"


class Invalid(ValueError):
    """An input cannot establish the claimed fact."""


def require(condition, message):
    if not condition:
        raise Invalid(message)


def text(value, where):
    require(isinstance(value, str) and bool(value.strip()), f"{where}: missing nonempty string")
    return value


def known_identity(value, where):
    value = text(value, where)
    require(value.strip().lower() not in {"unknown", "unobserved", "not_observed", "missing", "none", "null", "unspecified"},
            f"{where}: unknown identity is not configured-execution proof")
    return value


def object_at(value, where):
    require(isinstance(value, dict), f"{where}: expected object")
    return value


def array(value, where, nonempty=False):
    require(isinstance(value, list), f"{where}: expected array")
    require(not nonempty or bool(value), f"{where}: missing rows")
    return value


def strings(value, where, nonempty=True):
    return [text(v, f"{where}[{i}]") for i, v in enumerate(array(value, where, nonempty))]


def commit(value, where):
    require(isinstance(value, str) and re.fullmatch(r"[0-9a-f]{40}", value) is not None,
            f"{where}: expected full lower-case commit ID")
    return value


def label_at(value, where):
    value = text(value, where)
    require(re.fullmatch(r"//[^\s:]*:[^\s:]+", value) is not None,
            f"{where}: expected explicit main-repository label, got {value!r}")
    return value


def unique_object(pairs):
    value = {}
    for key, item in pairs:
        require(key not in value, f"duplicate JSON key {key!r}")
        value[key] = item
    return value


def invalid_constant(value):
    raise Invalid(f"non-JSON numeric constant {value}")


def decode(raw):
    return json.loads(raw, object_pairs_hook=unique_object, parse_constant=invalid_constant)


def load(path):
    return decode(Path(path).read_text(encoding="utf-8"))


def schema(value, where):
    value = object_at(value, where)
    require(type(value.get("schema")) is int and value["schema"] == 1, f"{where}: expected schema 1")
    return value


def read_list(path):
    raw_bytes = Path(path).read_bytes()
    header = ""
    body_bytes = raw_bytes
    if raw_bytes.startswith(b"File "):
        header_bytes, separator, body_bytes = raw_bytes.partition(b"\n\n")
        require(bool(separator), f"{path}: LIST header has no blank line before JSON")
        header = header_bytes.decode("utf-8")
    digest = hashlib.sha256(body_bytes).hexdigest()
    match = re.search(r"^Content:\s*sha256:([0-9a-f]{64})$", header, re.MULTILINE)
    if match is not None:
        require(match.group(1) == digest,
                f"{path}: LIST header sha256 {match.group(1)} differs from body sha256 {digest}")
    rows = array(decode(body_bytes.decode("utf-8")), str(path), nonempty=True)
    labels, seen = [], set()
    for i, row in enumerate(rows):
        label = label_at(object_at(row, f"LIST[{i}]").get("label"), f"LIST[{i}].label")
        require(label not in seen, f"LIST: duplicate label {label}")
        seen.add(label)
        labels.append(label)
    require(len(rows) == 96, f"{path}: expected 96 retained LIST rows, got {len(rows)}")
    require(digest == LIST_SHA256,
            f"{path}: expected reviewed LIST v5 sha256 {LIST_SHA256}, got {digest}")
    return {"path": str(path), "header": header, "content_sha256": digest, "rows": rows}, labels


def partition_rows(path, labels, selected_pr):
    selected_pr = text(selected_pr, "--pr")
    document = schema(load(path), str(path))
    pull_requests = object_at(document.get("pull_requests"), "partition.pull_requests")
    require(bool(pull_requests), "partition.pull_requests: missing PR ROWS map")
    require(selected_pr in pull_requests, f"--pr {selected_pr!r}: unknown selected PR")
    issues = []
    owners = defaultdict(list)
    label_set = set(labels)
    for pr, rows in pull_requests.items():
        text(pr, "partition.pull_requests key")
        rows = array(rows, f"partition.pull_requests[{pr!r}]")
        if not rows:
            issues.append(f"{pr}: empty PR ROWS cannot pass")
        seen = set()
        for number, label in enumerate(rows):
            label = label_at(label, f"partition.pull_requests[{pr!r}][{number}]")
            if label in seen:
                issues.append(f"{label}: duplicate label in PR {pr} ROWS")
            seen.add(label)
            owners[label].append(pr)
            if label not in label_set:
                issues.append(f"{label}: outside retained LIST in PR {pr} ROWS")
    for label, prs in owners.items():
        if len(set(prs)) > 1:
            issues.append(f"{label}: overlap across PR ROWS {', '.join(prs)}")
    for label in labels:
        if label not in owners:
            issues.append(f"{label}: missing from every PR ROWS")
    return {"complete": not issues, "issues": issues, "path": str(path), "document": document,
            "selected_pr": selected_pr, "rows": pull_requests[selected_pr]}


def audited(row, where, issues):
    status = row.get("audit_status")
    if status != "audited":
        issues.append(f"{where}: audit_status is {status!r}, not audited")
    strings(row.get("sources"), f"{where}.sources")


def execution_key(label, platform, configuration, coordinates):
    for name in COORDINATES:
        require(type(coordinates.get(name)) is int and coordinates[name] > 0,
                f"{label} {platform} {configuration}: missing positive {name} identity")
    return (label, platform, configuration, *(coordinates[name] for name in COORDINATES))


def identity(key, occurrence):
    return dict(zip(("label", "platform", "configuration", *COORDINATES, "occurrence"),
                    (*key, occurrence)))


def source_inventory(document, labels, matched_base):
    audit_issues, declaration_issues, expected = [], [], []
    label_set = set(labels)
    if not labels:
        audit_issues.append("selected PR ROWS is empty; an empty source population cannot pass")
    if document.get("matched_base") is not None:
        commit(document["matched_base"], "inventory.matched_base")
    targets = array(document.get("targets"), "inventory.targets")
    seen = set()
    for index, row in enumerate(targets):
        where = f"inventory.targets[{index}]"
        try:
            row = object_at(row, where)
            label = label_at(row.get("label"), where + ".label")
            where = label
            require(label not in seen, f"{label}: duplicate source inventory row")
            seen.add(label)
            require(label in label_set, f"{label}: not in selected PR ROWS (no replacement or extra label permitted)")
            audited(row, where, audit_issues)
            inputs = array(row.get("inputs"), where + ".inputs", nonempty=True)
            ids, kinds = set(), set()
            for number, entry in enumerate(inputs):
                at = f"{where}.inputs[{number}]"
                try:
                    entry = object_at(entry, at)
                    input_id = text(entry.get("id"), at + ".id")
                    at = f"{where} input {input_id}"
                    require(input_id not in ids, f"{at}: duplicate input ID")
                    ids.add(input_id)
                    require(entry.get("kind") in KINDS, f"{at}: unknown or missing input kind")
                    kinds.add(entry["kind"])
                    audited(entry, at, audit_issues)
                    declared = entry.get("declared")
                    if type(declared) is not bool:
                        audit_issues.append(f"{at}: declaration is unobserved/unknown, not a boolean fact")
                    if declared is False:
                        declaration_issues.append(f"{at}: known undeclared read/input")
                        require(entry.get("declaration") in (None, []),
                                f"{at}: declared=false cannot carry declaration citations")
                    elif declared is True:
                        try:
                            strings(entry.get("declaration"), at + ".declaration")
                        except Invalid as error:
                            declaration_issues.append(str(error))
                            audit_issues.append(str(error))
                    else:
                        declaration_issues.append(f"{at}: unknown declaration")
                    if entry.get("audit_status") != "audited":
                        declaration_issues.append(f"{at}: unobserved input is not declaration proof")
                except (Invalid, TypeError) as error:
                    audit_issues.append(f"{at}: {error}")
            audits = object_at(row.get("input_audits"), where + ".input_audits")
            require(set(audits) == set(KINDS), f"{where}: input_audits must name exactly {', '.join(KINDS)}")
            for kind in KINDS:
                at = f"{where} input audit {kind}"
                try:
                    audit = object_at(audits[kind], at)
                    strings(audit.get("sources"), at + ".sources")
                    if audit.get("complete") is not True:
                        audit_issues.append(f"{at}: audit is incomplete/unobserved")
                    if kind not in kinds:
                        text(audit.get("none_reason"), at + ".none_reason (missing input rows or explicit source-backed absence)")
                    else:
                        require(audit.get("none_reason") is None, f"{at}: has both inputs and an absence claim")
                except Invalid as error:
                    audit_issues.append(str(error))
            configs = array(row.get("configurations"), where + ".configurations", nonempty=True)
            configured, referenced = set(), set()
            for number, config in enumerate(configs):
                at = f"{where}.configurations[{number}]"
                try:
                    config = object_at(config, at)
                    platform = known_identity(config.get("platform"), at + ".platform")
                    configuration = known_identity(config.get("configuration"), at + ".configuration")
                    at = f"{where} {platform} {configuration}"
                    require((platform, configuration) not in configured, f"{at}: duplicate configured population; repeat executions inside it")
                    configured.add((platform, configuration))
                    audited(config, at, audit_issues)
                    used = strings(config.get("input_ids"), at + ".input_ids")
                    require(len(used) == len(set(used)), f"{at}: duplicate input reference")
                    for input_id in used:
                        require(input_id in ids, f"{at}: missing input row {input_id}")
                    referenced.update(used)
                    for execution in array(config.get("executions"), at + ".executions", nonempty=True):
                        execution = object_at(execution, at + ".executions[]")
                        expected.append(execution_key(label, platform, configuration, execution))
                except Invalid as error:
                    audit_issues.append(str(error))
            for input_id in sorted(ids - referenced):
                audit_issues.append(f"{where}: input {input_id} has no configured population")
        except (Invalid, TypeError) as error:
            audit_issues.append(f"{where}: {error}")
    for label in labels:
        if label not in seen:
            audit_issues.append(f"{label}: missing source inventory, input and configuration rows")
    if matched_base is not None and document.get("matched_base") != matched_base:
        audit_issues.append("inventory.matched_base does not equal --matched-base")
    counts = defaultdict(int)
    rows = []
    for key in expected:
        counts[key] += 1
        rows.append(identity(key, counts[key]))
    return {"complete": not audit_issues, "issues": audit_issues, "targets": targets}, {
        "proved": not audit_issues and not declaration_issues, "issues": declaration_issues
    }, rows


def referenced_file(value, base, where):
    path = Path(text(value, where))
    if not path.is_absolute():
        path = base / path
    path = path.resolve()
    require(path.is_file(), f"{where}: missing file {path}")
    return path


def observed_executions(path, labels, expected_commit, all_labels):
    document = schema(load(path), str(path))
    require(document.get("commit") == expected_commit, "observed.commit differs from inventory.commit")
    base = Path(path).resolve().parent
    label_set = set(labels)
    all_label_set = set(all_labels)
    issues, rows, contexts, receipts = [], [], [], []
    captures = array(document.get("captures"), "observed.captures", nonempty=True)
    seen_ids, seen_paths = set(), set()
    counts = defaultdict(int)
    opaque_configs = defaultdict(set)
    for number, capture in enumerate(captures):
        at = f"observed.captures[{number}]"
        try:
            capture = object_at(capture, at)
            capture_id = text(capture.get("id"), at + ".id")
            at = capture_id
            require(capture_id not in seen_ids, f"{at}: duplicate capture ID")
            seen_ids.add(capture_id)
            platform = known_identity(capture.get("platform"), at + ".platform")
            configuration = known_identity(capture.get("configuration"), at + ".configuration")
            require(capture.get("collector") == COLLECTOR,
                    f"{at}: only historical {COLLECTOR} output is supported; no unpublished cut interface or raw reports")
            strings(capture.get("command"), at + ".command")
            evidence = [str(referenced_file(item, base, at + ".evidence"))
                        for item in array(capture.get("evidence"), at + ".evidence", nonempty=True)]
            records = referenced_file(capture.get("records"), base, at + ".records")
            require(records not in seen_paths, f"{at}: collector file {records} was supplied twice")
            seen_paths.add(records)
            problems = []
            if capture.get("complete") is not True:
                problems.append("capture completeness is unknown/false")
            if type(capture.get("exit_code")) is not int or capture["exit_code"] != 0:
                problems.append(f"producer exit is {capture.get('exit_code')!r}, not 0")
            if capture.get("synthetic") is not False:
                problems.append("synthetic or unclassified capture is not target runtime evidence")
            for problem in problems:
                issues.append(f"{at}: {problem}")
            receipts.append({"capture": capture, "records_path": str(records), "evidence_paths": evidence})
            held = 0
            for line_number, raw in enumerate(records.read_bytes().decode("utf-8").splitlines(keepends=True), 1):
                if not raw.strip():
                    continue
                held += 1
                row_at = f"{records}:{line_number}"
                record = {"capture": capture_id, "file": str(records), "line": line_number, "raw": raw}
                try:
                    value = object_at(decode(raw), row_at)
                    native = object_at(value.get("id"), row_at + ".id")
                    raw_label = text(native.get("label"), row_at + ".id.label")
                    label = raw_label[2:] if raw_label.startswith("@@//") else raw_label
                    record["record"] = value
                    if label not in label_set:
                        record["reason"] = ("parsing-only target is not execution evidence" if label == PARSING_ONLY
                                            else "outside selected PR ROWS; context only" if label in all_label_set
                                            else "outside retained LIST; context only")
                        contexts.append(record)
                        continue
                    opaque = known_identity(object_at(native.get("configuration"), row_at + ".id.configuration").get("id"),
                                            row_at + ".id.configuration.id")
                    key = execution_key(label, platform, configuration, native)
                    counts[key] += 1
                    opaque_configs[key[:3]].add(opaque)
                    record.update(identity(key, counts[key]))
                    record["bep_configuration"] = opaque
                    record["reasons"] = list(problems)
                    if value.get("execution") != "executed":
                        record["reasons"].append(f"execution is {value.get('execution')!r}, not executed")
                    if value.get("status") != "PASSED":
                        record["reasons"].append(f"native status is {value.get('status')!r}, not PASSED")
                    record["eligible"] = not record["reasons"]
                    for reason in record["reasons"]:
                        issues.append(f"{row_at} {label}: {reason}")
                    rows.append(record)
                except (Invalid, ValueError, TypeError) as error:
                    record.update(eligible=False, reasons=[str(error)])
                    rows.append(record)
                    issues.append(f"{row_at}: {error}")
            if held == 0:
                issues.append(f"{at}: empty collector records are not execution evidence")
        except (Invalid, OSError, ValueError, TypeError) as error:
            issues.append(f"{at}: {error}")
    for key, configs in opaque_configs.items():
        if len(configs) != 1:
            issues.append(f"{key}: multiple opaque BEP configurations {sorted(configs)}; declare separate configured populations")
    return document, issues, rows, contexts, receipts


def runtime_result(path, labels, source_commit, expected, declaration_proved, all_labels):
    result = {"state": "not_observed", "passed": False, "issues": [], "executions": [],
              "context_records": [], "receipts": [], "missing": [], "unexpected": [],
              "collector_contract": {"collector": COLLECTOR, "status": "historical",
                                     "cut_interface": "not_established"}}
    if path is not None:
        result["state"] = "refused"
        try:
            document, issues, rows, contexts, receipts = observed_executions(path, labels, source_commit, all_labels)
            result.update(issues=issues, executions=rows, context_records=contexts, receipts=receipts,
                          observed_document=document)
        except (Invalid, OSError, ValueError, TypeError) as error:
            result["issues"].append(str(error))
    else:
        result["issues"].append("no observed configured-execution records supplied")
    fields = ("label", "platform", "configuration", *COORDINATES, "occurrence")
    wanted = {tuple(row[name] for name in fields): row for row in expected}
    observed = {tuple(row.get(name) for name in fields): row for row in result["executions"] if "occurrence" in row}
    for key, row in wanted.items():
        if key not in observed:
            result["missing"].append(row)
            result["issues"].append(f"missing configured execution {row}")
    for key, row in observed.items():
        if key not in wanted:
            result["unexpected"].append({name: row[name] for name in fields})
            result["issues"].append(f"unexpected configured execution {key}")
    if not expected:
        result["issues"].append("no expected configured executions; empty population cannot pass")
    if not declaration_proved:
        result["issues"].append("source audit/declaration proof is incomplete or has undeclared inputs")
    result["passed"] = path is not None and not result["issues"]
    if result["passed"]:
        result["state"] = "passed"
    return result


def ancestry(repo, matched_base):
    command = ["git", "-C", str(Path(repo).resolve()), "merge-base", "--is-ancestor",
               RETIREMENT_COMMIT, matched_base]
    record = {"command": command, "repository": str(Path(repo).resolve()), "matched_base": matched_base,
              "returncode": None, "stdout": "", "stderr": ""}
    try:
        completed = subprocess.run(command, capture_output=True, text=True, encoding="utf-8",
                                   errors="backslashreplace", timeout=60, check=False,
                                   env={key: value for key, value in os.environ.items() if not key.startswith("GIT_")})
        record.update(returncode=completed.returncode, stdout=completed.stdout, stderr=completed.stderr)
    except (OSError, subprocess.TimeoutExpired) as error:
        record["error"] = str(error)
    return record


def reconcile(path, listing, repo, matched_base):
    labels = [row["label"] for row in listing["rows"]]
    result = {"requested": path is not None, "passed": False, "issues": [], "rows": [], "ancestry": None}
    if path is None:
        return result
    issues = result["issues"]
    if repo is None or matched_base is None:
        issues.append("retirement reconciliation requires --repo and --matched-base")
    else:
        result["ancestry"] = ancestry(repo, matched_base)
        if result["ancestry"]["returncode"] != 0:
            issues.append(f"{RETIREMENT_COMMIT}: ancestry against {matched_base} is not proved (only exit 0 permits retirement)")
    try:
        baseline = schema(load(Path(__file__).with_name("baseline-dispositions.v1.json")), "bound baseline data")
        require(baseline.get("retirement_commit") == RETIREMENT_COMMIT, "bound baseline retirement commit differs")
        label_set = set(labels)
        retired = {row["label"]: row for row in baseline["retirements"]}
        require(len(retired) == 2 and not set(retired).intersection(label_set),
                "LIST and the two source retirements overlap or are incomplete")
        result["bound_source_data"] = baseline
        result["populations"] = {
            "original_retained": [row["label"] for row in listing["rows"] if row["set"] == "204"],
            "v5_additions": [row["label"] for row in listing["rows"] if row["set"] == "401c644a"],
            "retired": list(retired),
        }
        document = schema(load(path), str(path))
        require(document.get("matched_base") == matched_base, "retirements.matched_base differs from --matched-base")
        rows = array(document.get("rows"), "retirements.rows")
        result["rows"] = rows
        expected_count = len(labels) + len(retired)
        if len(rows) != expected_count:
            issues.append(f"retirements.rows: expected exactly {expected_count} historical rows "
                          f"({len(labels)} retained LIST + {len(retired)} retired), got {len(rows)}")
        seen = set()
        for number, row in enumerate(rows):
            at = f"retirements.rows[{number}]"
            try:
                row = object_at(row, at)
                label = label_at(row.get("label"), at + ".label")
                at = label
                require(label not in seen, f"{label}: duplicate historical disposition")
                seen.add(label)
                if label == PARSING_ONLY:
                    raise Invalid(f"{label}: parsing-only target is not execution evidence or a historical replacement")
                if label in label_set:
                    require(set(row) == {"label", "disposition"} and row["disposition"] == "retained",
                            f"{label}: retained row must have only label and disposition=retained, not a pass/replacement")
                else:
                    require(label in retired, f"{label}: unexpected historical label")
                    require(set(row) == {"label", "disposition", "commit", "case_inventory", "execution_evidence", "replacement"},
                            f"{label}: retired row needs exact disposition/commit/case_inventory/execution_evidence/replacement fields")
                    require(row["disposition"] == "retired", f"{label}: must be retired, never passed or equivalently replaced")
                    require(row["commit"] == RETIREMENT_COMMIT, f"{label}: wrong retirement commit")
                    require(row["execution_evidence"] == [], f"{label}: retired row cannot claim execution evidence (including {PARSING_ONLY})")
                    require(row["replacement"] is None, f"{label}: no equivalent replacement may be claimed")
                    require(json.dumps(row["case_inventory"], sort_keys=True) == json.dumps(retired[label]["case_inventory"], sort_keys=True),
                            f"{label}: missing or altered actual case inventory; preserve all bound literal/input/table/generator rows")
            except (Invalid, TypeError) as error:
                issues.append(f"{at}: {error}")
        for label in [*labels, *retired]:
            if label not in seen:
                issues.append(f"{label}: missing historical {'retired' if label in retired else 'retained'} row")
    except (Invalid, OSError, ValueError, TypeError, KeyError) as error:
        issues.append(str(error))
    result["passed"] = not issues
    return result


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--list", required=True, type=Path, dest="list_path")
    parser.add_argument("--partition", required=True, type=Path, help="explicit issue PR-to-ROWS JSON map")
    parser.add_argument("--pr", required=True, help="selected PR key in --partition")
    parser.add_argument("--inventory", required=True, type=Path)
    parser.add_argument("--observed", type=Path)
    parser.add_argument("--retirements", type=Path)
    parser.add_argument("--repo", type=Path)
    parser.add_argument("--matched-base")
    parser.add_argument("--require", choices=("source-audit", "declarations", "runtime"), default="runtime", dest="proof")
    parser.add_argument("--report", type=Path, help="write JSON here instead of stdout")
    args = parser.parse_args(argv)
    report = {"schema": 1, "check": "declared-input-inventory", "requested_proof": args.proof,
              "satisfied": False, "input_errors": [], "runtime_pass": False}
    try:
        if args.matched_base is not None:
            commit(args.matched_base, "--matched-base")
        if args.repo is not None:
            require(args.repo.is_absolute() and args.repo.is_dir(), "--repo must be an explicit absolute repository directory")
        listing, labels = read_list(args.list_path)
        partition = partition_rows(args.partition, labels, args.pr)
        report["partition"] = partition
        document = schema(load(args.inventory), str(args.inventory))
        source_commit = commit(document.get("commit"), "inventory.commit")
        audit, declarations, expected = source_inventory(document, partition["rows"], args.matched_base)
        if not partition["complete"]:
            audit["complete"] = False
            audit["issues"].append("issue PR ROWS partition is incomplete or invalid")
            declarations["proved"] = False
        runtime = runtime_result(args.observed, partition["rows"], source_commit, expected, declarations["proved"], labels)
        retirements = reconcile(args.retirements, listing, args.repo, args.matched_base)
        report.update(list=listing, inventory=document, source_audit=audit, declarations=declarations,
                      expected_executions=expected, runtime=runtime, runtime_pass=runtime["passed"], retirements=retirements)
        selected = {"source-audit": audit["complete"], "declarations": declarations["proved"], "runtime": runtime["passed"]}[args.proof]
        report["satisfied"] = partition["complete"] and selected and (not retirements["requested"] or retirements["passed"])
    except (Invalid, OSError, ValueError, TypeError, KeyError) as error:
        report["input_errors"].append(str(error))
    output = json.dumps(report, indent=2, ensure_ascii=False, allow_nan=False) + "\n"
    try:
        if args.report is None:
            sys.stdout.write(output)
        else:
            args.report.write_text(output, encoding="utf-8")
    except OSError as error:
        print(f"cannot write report: {error}", file=sys.stderr)
        return 2
    return 2 if report["input_errors"] else 0 if report["satisfied"] else 1


if __name__ == "__main__":
    sys.exit(main())
