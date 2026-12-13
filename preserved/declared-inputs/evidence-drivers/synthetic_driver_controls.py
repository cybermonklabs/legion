#!/usr/bin/env python3
"""Materialize synthetic verifier self-controls, never source or runtime evidence."""

import argparse
import copy
import json
from pathlib import Path
import sys

sys.dont_write_bytecode = True
from declared_input_inventory import (
    COLLECTOR,
    KINDS,
    PARSING_ONLY,
    RETIREMENT_COMMIT,
    load,
    read_list,
)


SYNTHETIC_BASE = "abc7d87cc9895afeb52951022a883f3075caaa26"
SYNTHETIC_CFG_ID = "0000000000000000000000000000000000000000000000000000000000000001"
NOTICE = "SYNTHETIC DRIVER SELF-CONTROL ONLY — NOT SOURCE AUDIT OR RUNTIME EVIDENCE"
OUTSIDE = "//synthetic-control:outside-list"
PR1_ROWS = (
    "//packages/envoy/scripts:e2e_refill",
    "//packages/daemon/internal/leakguard:leakguard_prepush_step_test",
    "//packages/daemon/internal/textcheck:textcheck_claims_walk_test",
    "//packages/envoy/infra/gcp:gcp_test",
    "//packages/daemon/internal/textcheck:textcheck_go_list_test",
    "//tools/moves/internal/carry:carry_test",
    "//packages/envoy/internal/dispatch/api:api_source_guards_test",
    "//packages/daemon:go_vet_darwin",
    "//packages/envoy/loadtest:cluster_test",
)


def write_json(path, obj):
    path.write_text(json.dumps(obj, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")


def build_inventory(labels, *, declared=True, matched_base=SYNTHETIC_BASE):
    targets = []
    for label in labels:
        audits = {}
        for kind in KINDS:
            audits[kind] = {
                "complete": True,
                "sources": [f"SYNTHETIC-DRIVER-CONTROL:{kind}-audit"],
                "none_reason": None if kind == "tool" else f"synthetic driver control: no {kind} input",
            }
        targets.append({
            "label": label,
            "audit_status": "audited",
            "sources": ["SYNTHETIC-DRIVER-CONTROL:target"],
            "inputs": [{
                "id": "synthetic-tool",
                "kind": "tool",
                "audit_status": "audited",
                "sources": ["SYNTHETIC-DRIVER-CONTROL:input"],
                "declared": declared,
                "declaration": ["SYNTHETIC-DRIVER-CONTROL:BUILD.bazel:1"] if declared else [],
            }],
            "input_audits": audits,
            "configurations": [{
                "platform": "linux-arm64",
                "configuration": "ci",
                "audit_status": "audited",
                "sources": ["SYNTHETIC-DRIVER-CONTROL:ci-route"],
                "input_ids": ["synthetic-tool"],
                "executions": [{"run": 1, "shard": 1, "attempt": 1}],
            }],
        })
    return {
        "schema": 1,
        "commit": matched_base,
        "matched_base": matched_base,
        "driver_control_notice": NOTICE,
        "targets": targets,
    }


def jsonl_row(label, *, status="PASSED", execution="executed", run=1, shard=1, attempt=1,
              opaque_configuration=SYNTHETIC_CFG_ID):
    return json.dumps({
        "id": {
            "label": label,
            "run": run,
            "shard": shard,
            "attempt": attempt,
            "configuration": {"id": opaque_configuration},
        },
        "status": status,
        "execution": execution,
    }, separators=(",", ":"))


def build_retirements(labels, baseline, matched_base=SYNTHETIC_BASE):
    rows = [{"label": label, "disposition": "retained"} for label in labels]
    for item in baseline["retirements"]:
        rows.append({
            "label": item["label"],
            "disposition": "retired",
            "commit": RETIREMENT_COMMIT,
            "case_inventory": copy.deepcopy(item["case_inventory"]),
            "execution_evidence": [],
            "replacement": None,
        })
    return {"schema": 1, "matched_base": matched_base, "driver_control_notice": NOTICE, "rows": rows}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--list", required=True, type=Path, dest="list_path")
    parser.add_argument("--out", required=True, type=Path)
    parser.add_argument("--matched-base", default=SYNTHETIC_BASE)
    args = parser.parse_args(argv)

    listing, labels = read_list(args.list_path)
    baseline = load(Path(__file__).with_name("baseline-dispositions.v1.json"))
    out = args.out
    out.mkdir(parents=True, exist_ok=True)
    pr1 = list(PR1_ROWS)
    pr2 = [label for label in labels if label not in PR1_ROWS]
    partition = {"schema": 1, "driver_control_notice": NOTICE, "pull_requests": {"pr1": pr1, "pr2": pr2}}
    write_json(out / "partition-valid.synthetic.json", partition)
    for name in ("missing", "overlap", "duplicate", "outside", "empty-selected", "empty-other"):
        value = copy.deepcopy(partition)
        prs = value["pull_requests"]
        if name == "missing":
            prs["pr2"].remove(pr2[-1])
        elif name == "overlap":
            prs["pr2"].append(pr1[0])
        elif name == "duplicate":
            prs["pr1"].append(pr1[0])
        elif name == "outside":
            prs["pr2"].append(OUTSIDE)
        elif name == "empty-selected":
            prs["pr1"] = []
            prs["pr2"] = list(labels)
        else:
            prs["pr3"] = []
        write_json(out / f"partition-{name}.synthetic.json", value)
    duplicate_keys = json.dumps(partition).replace('"pr1":', '"pr1":[],"pr1":', 1)
    (out / "partition-duplicate-key.synthetic.json").write_text(duplicate_keys + "\n", encoding="utf-8")

    inv_declared = build_inventory(pr1, matched_base=args.matched_base)
    write_json(out / "inventory-declared.synthetic.json", inv_declared)
    write_json(out / "inventory-pr2-declared.synthetic.json", build_inventory(pr2, matched_base=args.matched_base))
    write_json(out / "inventory-all-declared.synthetic.json", build_inventory(labels, matched_base=args.matched_base))
    for name in ("base-undeclared", "missing-label", "unobserved", "unknown-configuration",
                 "missing-configuration", "missing-execution", "missing-input", "other-pr"):
        value = copy.deepcopy(inv_declared)
        target = value["targets"][0]
        if name == "base-undeclared":
            target["inputs"][0].update(declared=False, declaration=[])
        elif name == "missing-label":
            value["targets"].pop(0)
        elif name == "unobserved":
            target["inputs"][0].update(audit_status="unobserved", declared=None, declaration=[])
        elif name == "unknown-configuration":
            target["configurations"][0]["configuration"] = "unknown"
        elif name == "missing-configuration":
            target["configurations"] = []
        elif name == "missing-execution":
            target["configurations"][0]["executions"] = []
        elif name == "missing-input":
            target["inputs"] = []
        else:
            value["targets"].extend(build_inventory([pr2[0]], matched_base=args.matched_base)["targets"])
        write_json(out / f"inventory-{name}.synthetic.json", value)

    multi = copy.deepcopy(inv_declared)
    config = multi["targets"][0]["configurations"][0]
    config["executions"] = [
        {"run": 1, "shard": 1, "attempt": 1},
        {"run": 2, "shard": 1, "attempt": 1},
        {"run": 1, "shard": 2, "attempt": 1},
        {"run": 1, "shard": 1, "attempt": 2},
        {"run": 1, "shard": 1, "attempt": 1},
    ]
    second = copy.deepcopy(config)
    second.update(platform="linux-x86_64", configuration="ci-race",
                  executions=[{"run": 1, "shard": 1, "attempt": 1}])
    multi["targets"][0]["configurations"].append(second)
    write_json(out / "inventory-multiple-occurrences.synthetic.json", multi)

    placeholder = out / "synthetic-bep.placeholder"
    placeholder.write_text(NOTICE + "\nNOT A REAL BEP LOG\n", encoding="utf-8")

    def observed(name, lines, **overrides):
        records = out / f"{name}.jsonl"
        records.write_text("\n".join(lines) + ("\n" if lines else ""), encoding="utf-8")
        capture = {
            "id": f"synthetic-{name}",
            "platform": "linux-arm64",
            "configuration": "ci",
            "collector": COLLECTOR,
            "command": ["synthetic_driver_controls.py", "SYNTHETIC-SELF-CONTROL-ONLY"],
            "evidence": [placeholder.name],
            "records": records.name,
            "complete": True,
            "exit_code": 0,
            "synthetic": True,
        }
        capture.update(overrides)
        value = {"schema": 1, "commit": args.matched_base, "driver_control_notice": NOTICE, "captures": [capture]}
        write_json(out / f"observed-{name}.synthetic.json", value)
        return value

    selected_lines = [jsonl_row("@@" + pr1[0]), *(jsonl_row(label) for label in pr1[1:])]
    context_lines = [*(jsonl_row(label) for label in pr2), jsonl_row(PARSING_ONLY), jsonl_row(OUTSIDE)]
    observed("synthetic-flagged", selected_lines + context_lines)
    observed("raw-lines", ["  " + selected_lines[0] + "\r", *selected_lines[1:]])
    for execution in ("reused-local", "reused-remote"):
        observed(execution, [jsonl_row("@@" + pr1[0], execution=execution), *selected_lines[1:], *context_lines], synthetic=False)
    observed("failed", [jsonl_row(pr1[0], status="FAILED"), *selected_lines[1:]], synthetic=False)
    observed("duplicate-occurrence", [selected_lines[0], *selected_lines], synthetic=False)
    observed("missing-execution", selected_lines[1:], synthetic=False)
    observed("unknown-configuration", [jsonl_row(pr1[0], opaque_configuration="unknown"), *selected_lines[1:]], synthetic=False)
    observed("unknown-capture-configuration", selected_lines, configuration="unobserved", synthetic=False)
    observed("multiple-opaque-configurations", [*selected_lines, jsonl_row(pr1[0], opaque_configuration="2" * 64)], synthetic=False)
    observed("incomplete", selected_lines, complete=False, synthetic=False)
    observed("producer-failed", selected_lines, exit_code=1, synthetic=False)
    observed("empty", [], synthetic=False)
    observed("unsupported-collector", selected_lines, collector="unpublished-cut-interface", synthetic=False)
    duplicate_file = observed("duplicate-file", selected_lines, synthetic=False)
    duplicate_capture = copy.deepcopy(duplicate_file["captures"][0])
    duplicate_capture["id"] += "-second"
    duplicate_file["captures"].append(duplicate_capture)
    write_json(out / "observed-duplicate-file.synthetic.json", duplicate_file)
    coordinates = [
        {"run": 1, "shard": 1, "attempt": 1},
        {"run": 2, "shard": 1, "attempt": 1},
        {"run": 1, "shard": 2, "attempt": 1},
        {"run": 1, "shard": 1, "attempt": 2},
        {"run": 1, "shard": 1, "attempt": 1},
    ]
    observed("multiple-occurrences", [*(jsonl_row("@@" + pr1[0], **row) for row in coordinates), *selected_lines[1:]])

    ret_valid = build_retirements(labels, baseline, matched_base=args.matched_base)
    write_json(out / "retirements-valid.synthetic.json", ret_valid)
    for index, suffix in ((0, "envoy"), (1, "nats")):
        label = baseline["retirements"][index]["label"]
        for name in ("missing", "passed", "altered", "parsing-only", "replacement", "wrong-commit"):
            value = copy.deepcopy(ret_valid)
            row = next(row for row in value["rows"] if row["label"] == label)
            if name == "missing":
                value["rows"].remove(row)
            elif name == "passed":
                row["disposition"] = "passed"
            elif name == "altered":
                row["case_inventory"].pop()
            elif name == "parsing-only":
                row["execution_evidence"] = [PARSING_ONLY]
            elif name == "replacement":
                row["replacement"] = PARSING_ONLY
            else:
                row["commit"] = "0" * 40
            write_json(out / f"retirements-{name}-{suffix}.synthetic.json", value)
    parsing_row = copy.deepcopy(ret_valid)
    parsing_row["rows"].append({"label": PARSING_ONLY, "disposition": "retained"})
    write_json(out / "retirements-parsing-row.synthetic.json", parsing_row)
    altered_list = copy.deepcopy(listing["rows"])
    altered_list[0]["route"] = "UNREVIEWED SYNTHETIC CONTROL"
    write_json(out / "list-unreviewed.synthetic.json", altered_list)
    duplicate_list = copy.deepcopy(listing["rows"])
    duplicate_list[-1] = copy.deepcopy(duplicate_list[0])
    write_json(out / "list-duplicate.synthetic.json", duplicate_list)

    print(f"Wrote synthetic verifier self-controls to {out}; {NOTICE}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
