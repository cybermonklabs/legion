#!/usr/bin/env python3

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile


PROBE_TEST = "TestAgentFailurePodProbeInKind"
UPDATE_TEST = "TestAgentFailurePodUpdateInKind"
PROBE_CASES = ("freeze", "ready-launcher", "node-unavailable", "suspended", "never-ready", "worker-error")
FAULT_CASES = {
    "4": "ready-launcher",
    "5": "node-unavailable",
    "6": "worker-error",
    "7": "suspended",
    "9": "freeze",
    "29": "update-retry",
}
FAULT_DIAGNOSTICS = {
    "4": "roles readiness was ignored after sidecar readiness failed",
    "5": "pod marked frozen during node unavailability",
    "6": "ready pod ended after one role failed to connect",
    "7": "pod marked ended for a freeze under a suspended Sandbox",
    "9": "replacement requested while old pod exists",
    "29": "update failures alone set a pod hold at the notice threshold",
}
LEGS = {name: (name, "") for name in (*PROBE_CASES, "update-retry")}
LEGS.update({f"fault-{fault}": (case, fault) for fault, case in FAULT_CASES.items()})


def git(*args):
    return subprocess.check_output(["git", *args], text=True).strip()


def inputs():
    result = {key: os.environ[key] for key in ("GITHUB_SHA", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "LEGION_E2E_IMAGE")}
    if not re.fullmatch(r"[0-9a-f]{40}", result["GITHUB_SHA"]) or git("rev-parse", "HEAD") != result["GITHUB_SHA"]:
        raise ValueError("the checked-out revision does not match the workflow commit")
    if not re.search(r"@sha256:[0-9a-f]{64}$", result["LEGION_E2E_IMAGE"]):
        raise ValueError("the worker image must be pinned by digest")
    if not all(re.fullmatch(r"[1-9][0-9]*", result[key]) for key in ("GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT")):
        raise ValueError("the proof must identify a live workflow run and attempt")
    return result


def clean():
    if git("status", "--porcelain", "--untracked-files=all"):
        raise ValueError("the checkout must be clean outside the planted fault")


def patch_for(fault):
    return f"tests/census/infra-3570/faults/v-agent-failures/{fault}.patch"


def patch_digest(fault):
    return hashlib.sha256(Path(patch_for(fault)).read_bytes()).hexdigest() if fault else None


def signature(leg, run):
    case, fault = LEGS[leg]
    test = UPDATE_TEST if case == "update-retry" else PROBE_TEST
    return {"leg": leg, "case": case, "fault": fault, "test": test, "patch_sha256": patch_digest(fault), "run": run}


def control_assertion(result, line):
    prefix = re.escape(f"agent-failure {result['case']}: {FAULT_DIAGNOSTICS[result['fault']]}")
    return re.fullmatch(rf"agent_failure_(?:probe|update)_kind_live_test\.go:\d+: {prefix}(?: \(replacement observed: (?:true|false)\))?", line)


def observed_case(details, case):
    return (
        isinstance(details, dict) and details.get("case") == case
        and isinstance(details.get("observations"), list) and len(details["observations"]) > 0
    )


def observe(result, proof_log, observations):
    test, case, fault = result["test"], result["case"], result["fault"]
    lines = proof_log.read_text().splitlines()
    if lines.count(f"=== RUN   {test}") != 1:
        raise ValueError(f"the {test} log does not show exactly one start")
    terminals = [line for line in lines if re.fullmatch(rf"--- (?:PASS|FAIL|SKIP): {test} \([^)]*\)", line)]
    if len(terminals) != 1:
        raise ValueError(f"the {test} log does not show exactly one terminal result")
    if fault:
        markers = [line.strip() for line in lines if control_assertion(result, line.strip())]
        if result["status"] != 1 or not terminals[0].startswith("--- FAIL:") or len(markers) != 1:
            raise ValueError(f"fault {fault} did not produce the named assertion failure in {test}")
        result["diagnostic"] = markers[0]
    elif result["status"] != 0 or not terminals[0].startswith("--- PASS:"):
        raise ValueError(f"the installed case {case} did not pass")
    details = json.loads(observations.read_text())
    if not observed_case(details, case):
        raise ValueError(f"the installed case {case} has no observations")
    result["observations"] = details
    result["terminal"] = terminals[0]
    return result


def run_leg(leg, output):
    run = inputs()
    clean()
    result = signature(leg, run)
    fault = result["fault"]
    patch = patch_for(fault) if fault else None
    if output.resolve().is_relative_to(Path.cwd()):
        raise ValueError("the receipt directory must be outside the checkout")
    output.mkdir(parents=True, exist_ok=False)
    with tempfile.TemporaryDirectory(prefix="agent-failures-kind-", dir=output.parent) as evidence:
        if patch:
            git("apply", "--check", patch)
            git("apply", patch)
        try:
            execution = subprocess.run(
                ["bash", "scripts/e2e/first-message-pod-kind.sh"],
                env=os.environ | {"LEGION_AGENT_FAILURES_CASE": result["case"], "FIRST_MESSAGE_POD_EVIDENCE_DIR": evidence},
                check=False,
            )
        finally:
            if patch:
                git("apply", "--reverse", patch)
            clean()
        result["status"] = execution.returncode
        observations = Path(evidence, "observations.json")
        try:
            observed = observe(result, Path(evidence, "proof.log"), observations)
        except (OSError, ValueError) as error:
            failure = result | {"error": str(error)}
            if observations.is_file():
                failure["observations"] = json.loads(observations.read_text())
            (output / "attempt.json").write_text(json.dumps(failure, indent=2) + "\n")
            raise
        (output / "receipt.json").write_text(json.dumps(observed, indent=2) + "\n")
        print(observed.get("diagnostic", observed["terminal"]))


def verify(root):
    run = inputs()
    seen = set()
    for path in sorted(root.glob("*/receipt.json")):
        receipt = json.loads(path.read_text())
        leg = receipt["leg"]
        if leg not in LEGS or leg in seen:
            raise ValueError(f"unexpected or duplicate receipt for {leg}")
        if any(receipt.get(key) != value for key, value in signature(leg, run).items()):
            raise ValueError(f"receipt for {leg} disagrees with this head, run, attempt, worker image or fault patch")
        fault = receipt["fault"]
        terminal = "FAIL" if fault else "PASS"
        if receipt["status"] != int(bool(fault)) or not re.fullmatch(rf"--- {terminal}: {receipt['test']} \([^)]*\)", receipt["terminal"]):
            raise ValueError(f"receipt for {leg} has an unexpected test result")
        if fault and not control_assertion(receipt, receipt.get("diagnostic", "")):
            raise ValueError(f"receipt for {leg} has no control assertion")
        if not observed_case(receipt.get("observations"), receipt["case"]):
            raise ValueError(f"receipt for {leg} has no observations")
        seen.add(leg)
        print(f"{leg}\t{receipt.get('diagnostic', receipt['terminal'])}")
    if missing := LEGS.keys() - seen:
        raise ValueError("missing installed receipts: " + ", ".join(sorted(missing)))


def main():
    parser = argparse.ArgumentParser()
    commands = parser.add_subparsers(dest="command", required=True)
    leg = commands.add_parser("leg")
    leg.add_argument("name", choices=LEGS)
    leg.add_argument("output", type=Path)
    judge = commands.add_parser("verify")
    judge.add_argument("root", type=Path)
    args = parser.parse_args()
    try:
        if args.command == "leg":
            run_leg(args.name, args.output)
        else:
            verify(args.root)
    except (KeyError, OSError, ValueError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"{error}\n")


if __name__ == "__main__":
    main()
