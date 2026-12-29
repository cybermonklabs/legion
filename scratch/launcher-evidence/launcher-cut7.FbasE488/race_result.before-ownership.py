import json
import re
import sys
from pathlib import Path

VOLUME = "TestASubdirectorySwappedForALinkWhileARemovalRecursesReachesNoOtherRolesFiles"
VM = "TestAMicroVMDeleterDeletesWhatTheSweepListsWithoutAProcOfItsOwn"
MODES = {(f"{VOLUME}/gVisor", "gVisor"), (f"{VOLUME}/microVM", "microVM"), (VM, "microVM")}
ALL_TARGETS = {(case, mode, i) for case, mode in MODES for i in range(17)}
WITNESS = re.compile(r'LC4 PLANT (swap-late(?:-nocheck)?) WITNESS case="([^"]+)" mode="([^"]+)" target="([^"]+)" path="([^"]+)/racer-victim-(\d+)/sub" sweep=\d+ credited=(true|false)')
ARMS = re.compile(r'^PLANT ([a-z-]+) output follows\n(.*?)\nPLANT \1 output ends$', re.M | re.S)
GO_CASE = re.compile(r"^\s*=== (?:RUN|CONT|NAME)\s*(\S*)\s*$")
MISSED = re.compile(r"^\s*volumedelete_test\.go:\d+: the swap to (.+) landed in none of \d+ trials:")
SUPPRESSED = re.compile(r'LC4 PLANT never-lands SUPPRESSED IN_DELETE case="([^"]+)" mode="([^"]+)" target="([^"]+/system/tmp)" path="[^"]+" sweep=[1-9]\d*')
WITHHELD = re.compile(r'LC4 PLANT no-deletions WITHHELD case="([^"]+)" mode="([^"]+)" reported=([1-9]\d*) accounted=0')
ZERO = re.compile(r"^\s*volumedelete_test\.go:\d+: the (?:racing )?sweeps deleted nothing at all")
SHARDS = ("launcher_test", *(f"launcher_test_shard_{index}" for index in range(2, 9)))
PLANTS = (
    ("none", "never-lands"), ("follows-one", "no-deletions"),
    ("entries-stay", "protected-gone"), ("swap-late", "swap-late-nocheck"),
) * 2


def targeted_result(name, text):
    lines = list(case_lines(text))
    missed = {(case, match[1]) for case, line in lines if (match := MISSED.match(line))}
    none = {case for case, line in lines if ZERO.match(line)}
    seen = set()
    for case, line in lines:
        if name == "never-lands":
            match = SUPPRESSED.search(line)
            if match and match[1] == case and (case, match[3]) in missed:
                seen.add((case, match[2]))
        elif name == "no-deletions":
            match = WITHHELD.search(line)
            if match and match[1] == case and case in none:
                seen.add((case, match[2]))
    verdicts = all(re.search(rf"--- FAIL: {re.escape(case)} \(", text) for case, _ in MODES)
    return seen, verdicts and seen == MODES


def case_lines(text):
    case = ""
    for line in text.splitlines():
        marker = GO_CASE.fullmatch(line)
        if marker:
            case = marker[1]
        else:
            yield case, line


def late_result(name, text):
    want_credit = name == "swap-late-nocheck"
    seen = set()
    lines = list(case_lines(text))
    failures = {(case, match[1]) for case, line in lines if (match := MISSED.match(line))}
    for subject, line in lines:
        match = WITNESS.search(line)
        if not match:
            continue
        arm, case, mode, target, _, index, credit = match.groups()
        if case != subject or arm != name or (credit == "true") != want_credit:
            continue
        if not want_credit and (case, target) not in failures:
            continue
        seen.add((case, mode, int(index)))
    verb = "PASS" if want_credit else "FAIL"
    verdicts = all(re.search(rf"--- {verb}: {re.escape(case)} \(", text) for case, _ in MODES)
    bad = bool(re.search(r"LC4 PLANT .*UNKNOWN|panic:", text))
    return seen, verdicts and not bad and seen == ALL_TARGETS


def main(folder, sha, require_targeted=False):
    proofs = list(folder.rglob("proof.json"))
    if len(proofs) != 1:
        sys.exit(f"UNKNOWN: found {len(proofs)} proofs")
    bundle = proofs[0].parent
    proof = json.loads(proofs[0].read_text())
    prefix = "//packages/daemon/internal/launcher:"
    labels = {prefix + shard for shard in SHARDS}
    command = json.loads((bundle / "command.json").read_text())
    if proof.get("tested_sha") != sha or set(proof["labels"]) != labels or f"--build_metadata=COMMIT_SHA={sha}" not in command or not labels <= set(command):
        sys.exit(f"UNKNOWN: does not bind all requested shards to {sha}")
    paths = sorted((bundle / "test-reports").rglob("test.log"))
    if sorted(path.parent.parent.name for path in paths) != sorted(SHARDS):
        walked = sorted(bundle.rglob("test.log"))
        sys.exit(f"UNKNOWN: found {len(paths)} bound attempt logs among {len(walked)} total logs")
    receipts = [json.loads(line) for line in (bundle / "bep.json").read_text().splitlines()]
    ids = [row for row in receipts if row.get("id", {}).get("testResult", {}).get("label") in labels]
    if len(ids) != 8 or {row["id"]["testResult"]["label"] for row in ids} != labels or any(
            row["testResult"].get("cachedLocally") or row["testResult"].get("executionInfo", {}).get("cachedRemotely") for row in ids):
        sys.exit("UNKNOWN: the packed run does not show eight uncached test receipts")
    late_runs = []
    targeted = []
    for path in paths:
        text = path.read_text(errors="replace").translate({14: None, 15: None, 22: None})
        shard = path.parent.parent.name
        arms = list(ARMS.finditer(text))
        index = SHARDS.index(shard)
        if tuple(arm[1] for arm in arms) != PLANTS[index]:
            sys.exit(f"UNKNOWN: {shard} does not contain its two assigned plants")
        for match in arms:
            name, section = match.groups()
            print(f"\n{shard} packed {name}")
            for line in section.splitlines():
                if re.search(r"^\s*--- (PASS|FAIL|SKIP): Test(?:ASubdirectory|AMicroVM)|the bait |landed in none|sweeps deleted nothing|entries .*still there|the protected file |LC4 PLANT (?:never-lands SUPPRESSED|no-deletions WITHHELD|.*UNKNOWN)|panic:", line):
                    print(line)
            if name in {"swap-late", "swap-late-nocheck"}:
                seen, okay = late_result(name, section)
                late_runs.append((shard, name, okay))
                print(f"{shard} {name}: {len(seen & ALL_TARGETS)}/{len(ALL_TARGETS)} matching target witnesses, {'verified' if okay else 'UNKNOWN'}")
            if require_targeted and name in {"never-lands", "no-deletions"}:
                seen, okay = targeted_result(name, section)
                targeted.append((shard, name, okay))
                print(f"{shard} {name}: {len(seen & MODES)}/{len(MODES)} matching case and mode pairs, {'verified' if okay else 'UNKNOWN'}")
    if len(late_runs) != 4 or not all(row[2] for row in late_runs):
        sys.exit("UNKNOWN: both late arms require matching evidence on both shards")
    if require_targeted and (len(targeted) != 4 or not all(row[2] for row in targeted)):
        sys.exit("UNKNOWN: require matching event and accounting witnesses on both assigned shards")


if __name__ == "__main__":
    main(Path(sys.argv[1]), sys.argv[2], "--targeted" in sys.argv[3:])
