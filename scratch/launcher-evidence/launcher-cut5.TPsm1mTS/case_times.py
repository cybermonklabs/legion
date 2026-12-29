import hashlib
import json
import re
import sys
import xml.etree.ElementTree as ET
from pathlib import Path

cases = {
    "TestAReviewerRoleInitWhosePreparationFailsEndsItsProcessesBeforeItReturns",
    "TestASubdirectorySwappedForALinkWhileARemovalRecursesReachesNoOtherRolesFiles",
    "TestAMicroVMDeleterDeletesWhatTheSweepListsWithoutAProcOfItsOwn",
}
root = Path("/work/worktrees/legion/infra9347-launcher-evidence/packages/daemon/internal/launcher")
for path in root.glob("testpg*_test.go"):
    cases.update(re.findall(r"^func (TestPGDisk\w+)\(t \*testing\.T\)", path.read_text(), re.M))

sha, folders = sys.argv[1], sys.argv[2:]
unknown = False
for dirname in folders:
    folder = Path(dirname)
    proofs = list(folder.rglob("proof.json"))
    if len(proofs) != 1:
        print(f"{folder.name}: UNKNOWN, {len(proofs)} proof.json files")
        unknown = True
        continue
    proof = json.loads(proofs[0].read_text())
    labels = proof.get("labels", [])
    if proof.get("tested_sha") != sha or len(labels) != 8 or proof.get("exit_code") != 0 or proof.get("execution_status") != "passed":
        print(f"{folder.name}: UNKNOWN or failed, tested {proof.get('tested_sha')}, {len(labels)} labels, Bazel exit {proof.get('exit_code')}, {proof.get('execution_status')}")
        print(*proof.get("errors", []), sep="\n")
        unknown = True
        continue
    bundle = proofs[0].parent
    command = json.loads((bundle / "command.json").read_text())
    expected = set(labels)
    rows = [json.loads(line) for line in (bundle / "bep.json").read_text().splitlines()]
    results = [row for row in rows if row.get("id", {}).get("testResult", {}).get("label") in expected]
    receipts = {row["id"]["testResult"]["label"]: row["id"]["testResult"] for row in results}
    if not (expected <= set(command) and f"--build_metadata=COMMIT_SHA={sha}" in command
            and len(results) == 8 and {row["id"]["testResult"]["label"] for row in results} == expected
            and all(r["testResult"]["status"] == "PASSED"
                    and not (r["testResult"].get("cachedLocally") or r["testResult"].get("executionInfo", {}).get("cachedRemotely")) for r in results)):
        print(f"{folder.name}: UNKNOWN, packed execution metadata does not match eight passing uncached labels")
        unknown = True
        continue
    xmls = list((bundle / "test-reports").rglob("test.xml"))
    if len(xmls) != 8:
        print(f"{folder.name}: UNKNOWN, expected eight attempt XML reports, found {len(xmls)}")
        unknown = True
        continue
    found = {}
    for path in xmls:
        label = "//packages/daemon/internal/launcher:" + path.parent.parent.name
        document = ET.parse(path)
        for item in document.iter("testcase"):
            name = item.get("name")
            if name in cases:
                verdict = tuple(child.tag for child in item if child.tag in {"failure", "error", "skipped"})
                found.setdefault(name, []).append((float(item.get("time", "nan")), verdict, label))
    clocks = {}
    casecap_reports = [entry for entry in proof.get("diagnostics", [])
                       if entry.get("report", "").endswith("/casecap/go-cases.jsonl")]
    walked = sorted(bundle.rglob("go-cases.jsonl"))
    print(f"{folder.name} packed walk: {len(walked)} case logs at "
          f"{dict((part, sum(path.relative_to(bundle).parts[0] == part for path in walked)) for part in sorted({path.relative_to(bundle).parts[0] for path in walked}))}")
    if len(casecap_reports) != 8 or {entry["label"] for entry in casecap_reports} != expected:
        print(f"{folder.name}: UNKNOWN, eight distinct commit-bound case-cap receipts required")
        unknown = True
        continue
    for entry in casecap_reports:
        label = entry["label"]
        assert entry["identity"] == receipts[label], entry
        source = Path(entry["source"])
        candidates = [path for path in walked if path.parts[-len(source.parts):] == source.parts]
        assert candidates, f"UNKNOWN: no report for {entry}"
        data = candidates[0].read_bytes()
        assert len(data) == entry["size_bytes"] and hashlib.sha256(data).hexdigest() == entry["sha256"], candidates[0]
        assert all(path.read_bytes() == data for path in candidates), candidates
        path = candidates[0]
        records = [json.loads(line) for line in data.splitlines()]
        assert records and records[-1] == {"complete": True}, path
        for item in records[:-1]:
            name = item.get("case")
            if name in cases:
                wall, wait = item["seconds"], item.get("wait", 0)
                clocks.setdefault(name, []).append((wall - wait, wall, wait, item["status"], label))
    print(f"{folder.name} packed, {len(xmls)} XML reports, {len(casecap_reports)} case-cap reports, {proof.get('certification_status')} certification, {len(clocks)} of {len(cases)} cases")
    for name in sorted(cases):
        xml = found.get(name, [])
        times = clocks.get(name, [])
        if (len(xml) != 1 or xml[0][1] or len(times) != 1 or times[0][3] != "pass"
                or xml[0][2] != times[0][4] or not 0 <= times[0][0]):
            print(f"{name}\tUNKNOWN\txml={xml}\tcasecap={times}")
            unknown = True
        else:
            own, wall, wait, _, _ = times[0]
            print(f"{name}\t{own:.3f}\twall={wall:.3f}\twait={wait:.3f}" + ("\tOVER 30s" if own >= 30 else ""))
            unknown |= own >= 30
sys.exit(int(unknown))
