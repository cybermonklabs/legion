import hashlib
import json
import os
from collections import Counter
from pathlib import Path
import re
import subprocess
import sys


CHECK = "v-image-drift"
KIND_PARTS = (
    "replacement", "native", "converted-activity", "converted-reports",
    "converted-release", "converted-mixed", "admission",
)
BAZEL_PARTS = (
    "bazel-daemon", "bazel-daemon-converted", "bazel-daemon-converted-activity",
    "bazel-daemon-converted-waits", "bazel-agentrun", "bazel-launcher", "bazel-sandbox",
)


def require(condition, message):
    if not condition:
        raise ValueError(message)


def read_inputs(path):
    entries = [line.split("=", 1) for line in path.read_text().splitlines()]
    require(all(len(entry) == 2 for entry in entries), f"invalid inputs in {path}")
    values = dict(entries)
    require(len(values) == len(entries), f"duplicate inputs in {path}")
    return values


def check_bazel(part, directory, inputs, driver, pins):
    name = directory / "bazel" / f"{CHECK}.json"
    report = json.loads(name.read_text())
    rows = driver.read_map(directory, "bazel-map")
    expected_identity = {
        "check_id": CHECK, "head": inputs["checkout"], "tree": inputs["tree"],
        "event_head": inputs["checkout"], "run_id": inputs["run"], "attempt": inputs["attempt"],
        "job": f"Image drift / {part}", "mode": "proof", "outcome": "passed", **pins,
    }
    for key, want in expected_identity.items():
        require(report.get(key) == want, f"{part}: expected {key}={want!r}, got {report.get(key)!r}")
    require(report["issues"] == [], f"{part}: Bazel reported {report['issues']}")
    commands = report["commands"]
    require(bool(commands), f"{part}: no Bazel commands ran")
    for command in commands:
        require("--nocache_test_results" in command["argv"], f"{part}: a command allowed cached results")
        require(command["cached_locally"] == [False] and command["cached_remotely"] == [False],
                f"{part}: a command had cached or missing test results")
        require((command["exit"], command["statuses"]) in ((0, ["PASSED"]), (3, ["FAILED"])),
                f"{part}: a command lacked a terminal test result")
    cases = Counter(
        (row.target, row.role, row.fault_id, phase, case, "fail" if phase == "fault" else "pass")
        for row, phase, names in driver.case_plan(rows) for case in names
    )
    observed = Counter(tuple(row[key] for key in ("target", "role", "fault_id", "phase", "case", "end"))
                       for row in report["cases"])
    require(observed == cases, f"{part}: case results differ from the map. Missing {cases - observed}, extra {observed - cases}")
    faults = {(row.role, row.fault_id, row.patch) for row in rows if row.role == "control"}
    observed_faults = {(fault["kind"], fault["id"], fault["patch"]) for fault in report["faults"]}
    require(bool(faults) and len(report["faults"]) == len(faults) and observed_faults == faults,
            f"{part}: missing, extra or repeated faults")
    for fault in report["faults"]:
        line = fault.get("expect_line") or fault.get("first_failing_line")
        require(fault["applied"] is True and line and re.search(fault["expect"], line),
                f"{part}: fault {fault['id']} lacks its applied assertion evidence")
    return rows, {"case_count": observed.total(), "commands": len(commands), "faults": report["faults"]}


def fingerprint_files(directory):
    files = {}
    for path in sorted(directory.rglob("*")):
        if path.is_file():
            with path.open("rb") as stream:
                files[str(path.relative_to(directory))] = hashlib.file_digest(stream, "sha256").hexdigest()
    return files


def main():
    prepared, artifacts, output = map(Path, sys.argv[1:])
    sys.path.insert(0, str(prepared.resolve()))
    import check_proofs as driver

    expected = Counter(driver.read_map(prepared / "map", CHECK))
    pins = {"driver_head": os.environ["CHECK_PROOFS_DRIVER_HEAD"], "map_head": os.environ["CHECK_PROOFS_MAP_HEAD"],
            "sha256": next(iter(expected)).check_sha256}
    identity = {
        "checkout": os.environ["GITHUB_SHA"],
        "tree": subprocess.check_output(["git", "rev-parse", "HEAD^{tree}"], text=True).strip(),
        "image": os.environ["LEGION_E2E_IMAGE"],
        "run": os.environ["GITHUB_RUN_ID"],
        "attempt": os.environ["GITHUB_RUN_ATTEMPT"],
    }
    require(re.fullmatch(r"[^@]+@sha256:[0-9a-f]{64}", identity["image"]), "worker image is not pinned by digest")
    parts = KIND_PARTS + BAZEL_PARTS
    prefix = f"image-drift-part-{identity['attempt']}-"
    names = {prefix + part for part in parts}
    found = {path.name for path in artifacts.iterdir()}
    require(found == names, f"wrong receipt set. Missing {sorted(names - found)}, extra {sorted(found - names)}")
    observed = Counter()
    verified = []
    for part in parts:
        name = prefix + part
        directory = artifacts / name
        require(read_inputs(directory / "input.txt") == {"part": part, **identity},
                f"{part}: receipt has the wrong check, head, image, run or attempt")
        if part in BAZEL_PARTS:
            rows, result = check_bazel(part, directory, identity, driver, pins)
            observed.update(rows)
        else:
            subprocess.run(["bash", str(Path(__file__).with_name("image-drift-kind.sh")), "--verify", part],
                           check=True, env=os.environ | {"IMAGE_DRIFT_EVIDENCE_DIR": str(directory)})
            result = {"surface": "kind"}
        verified.append({"part": part, "artifact": name, "files": fingerprint_files(directory), **result})
        print(f"Verified {part}", flush=True)
    require(observed == expected, f"Bazel partition mismatch. Missing {expected - observed}, extra {observed - expected}")
    receipt = {"check": CHECK, "job": f"infra-3570/{CHECK}", **identity, **pins, "parts": verified}
    output.write_text(json.dumps(receipt, indent=2, sort_keys=True) + "\n")
    print(f"Verified {CHECK} at {identity['checkout']} in attempt {identity['attempt']}")


if __name__ == "__main__":
    try:
        main()
    except (OSError, KeyError, ValueError, subprocess.SubprocessError) as error:
        sys.exit(str(error))
