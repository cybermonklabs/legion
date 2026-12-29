from hashlib import sha256
import json
from posixpath import normpath
import re
import sys
from pathlib import Path

VOLUME = "TestASubdirectorySwappedForALinkWhileARemovalRecursesReachesNoOtherRolesFiles"
VM = "TestAMicroVMDeleterDeletesWhatTheSweepListsWithoutAProcOfItsOwn"
MODES = {(f"{VOLUME}/gVisor", "gVisor"), (f"{VOLUME}/microVM", "microVM"), (VM, "microVM")}
ALL_TARGETS = {(case, mode, i) for case, mode in MODES for i in range(17)}
WITNESS = re.compile(r'LC4 PLANT (swap-late(?:-nocheck)?) WITNESS case="([^"]+)" mode="([^"]+)" target="([^"]+)" path="([^"]+)/racer-victim-(\d+)/sub" sweep=\d+ credited=(true|false)')
ARMS = re.compile(r'^PLANT ([a-z-]+) output follows\n(.*?)\nPLANT \1 output ends$', re.M | re.S)
SHARD_MARKER = re.compile(r"^PLANT shard index (\d+) plant ([a-z-]+)(?: case |: took )", re.M)
CASE_CAP_ORIGIN = re.compile(
    r"^//packages/daemon/internal/launcher:(\w+): case cap instrumentation: "
    r"(/[^\n]+/execroot/_main)/bazel-out/[^/\n]+/testlogs/packages/daemon/internal/launcher/"
    r"\1/test\.outputs/casecap/go-cases\.jsonl: ",
    re.M,
)
ARM_ORIGIN = re.compile(
    r"^launcher scratch: TEST_TMPDIR (/[^\n]+/execroot/_main)/_tmp/[^/ \n]+ is on a filesystem of type \S+$",
    re.M,
)
FIXTURE_ROOT = re.compile(
    r"(/srv/Test(?:ASubdirectorySwappedForALink|AMicroVMDeleterDeletesWhatTheSweepListsWithoutAProcOfItsOwn)"
    r"[A-Za-z0-9]+)(?=/[0-9]{3}/)"
)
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


def canonical_target(target):
    if not target.startswith("/") or target.startswith("//") or normpath(target) != target:
        raise ValueError(f"noncanonical late target {target!r}")
    return target


def late_result(name, text):
    want_credit = name == "swap-late-nocheck"
    by_index = {}
    by_target = {}
    lines = list(case_lines(text))
    for subject, line in lines:
        match = WITNESS.search(line)
        if not match:
            continue
        arm, case, mode, target, _, index, credit = match.groups()
        if case != subject or arm != name or (credit == "true") != want_credit:
            continue
        target = canonical_target(target)
        index = int(index)
        previous_target = by_index.setdefault((case, mode, index), target)
        if previous_target != target:
            raise ValueError(f"corrupt late witness ownership: {case} ({mode}) index {index} "
                             f"names both {previous_target} and {target}")
        previous_index = by_target.setdefault((case, mode, target), index)
        if previous_index != index:
            raise ValueError(f"corrupt late witness ownership: duplicate target {target} "
                             f"in {case} ({mode}) at indices {previous_index} and {index}")
    seen = set(by_index)
    if unexpected := seen - ALL_TARGETS:
        raise ValueError(f"corrupt late witness ownership: unexpected case, mode or index {min(unexpected)}")
    if missing := ALL_TARGETS - seen:
        raise ValueError(f"missing late witness evidence for {min(missing)} ({len(missing)} missing)")
    if not want_credit:
        for case, mode in sorted(MODES):
            observed = [canonical_target(match[1]) for subject, line in lines
                        if subject == case and (match := MISSED.match(line))]
            failures = set(observed)
            if len(failures) != len(observed):
                raise ValueError(f"corrupt late failure ownership: duplicate failure target in {case} ({mode})")
            witnessed = {target for subject, kind, target in by_target if (subject, kind) == (case, mode)}
            if unmatched := failures - witnessed:
                raise ValueError(f"corrupt late failure ownership: no witness for {min(unmatched)} in {case} ({mode})")
            if unmatched := witnessed - failures:
                raise ValueError(f"missing late failure evidence for {min(unmatched)} in {case} ({mode})")
    verb = "PASS" if want_credit else "FAIL"
    verdicts = all(re.search(rf"--- {verb}: {re.escape(case)} \(", text) for case, _ in MODES)
    bad = bool(re.search(r"LC4 PLANT .*UNKNOWN|panic:", text))
    return seen, set(by_target), verdicts and not bad


def bound_arms(folder, sha):
    proofs = list(folder.rglob("proof.json"))
    if not proofs:
        sys.exit(f"UNKNOWN: missing proof.json under {folder}")
    if len(proofs) != 1:
        sys.exit(f"UNKNOWN: corrupt proof ownership under {folder}: found {len(proofs)} proofs")
    bundle = proofs[0].parent
    proof = json.loads(proofs[0].read_text())
    package = "packages/daemon/internal/launcher"
    prefix = f"//{package}:"
    labels = {prefix + shard for shard in SHARDS}
    for name in ("command.json", "bep.json", "testlogs-path"):
        if not (bundle / name).is_file():
            sys.exit(f"UNKNOWN: missing {name} in {bundle}")
    command = json.loads((bundle / "command.json").read_text())
    if proof.get("tested_sha") != sha or set(proof.get("labels", [])) != labels or f"--build_metadata=COMMIT_SHA={sha}" not in command or not labels <= set(command):
        sys.exit(f"UNKNOWN: does not bind all requested shards to {sha}")
    receipts = {}
    for line in (bundle / "bep.json").read_text().splitlines():
        event = json.loads(line)
        attempt = event.get("id", {}).get("testResult", {})
        label = attempt.get("label")
        if label not in labels:
            continue
        if label in receipts:
            sys.exit(f"UNKNOWN: corrupt Bazel receipt ownership for {label}: multiple attempts")
        receipts[label] = event

    manifest_logs = {}
    for entry in proof.get("unverified_reports", []):
        label = entry.get("label")
        if label not in labels or not entry.get("source", "").endswith("/test.log"):
            continue
        if label in manifest_logs:
            sys.exit(f"UNKNOWN: corrupt manifest log ownership for {label}: multiple entries")
        manifest_logs[label] = entry

    testlogs = Path((bundle / "testlogs-path").read_text().strip())
    if not testlogs.is_absolute():
        sys.exit(f"UNKNOWN: corrupt Bazel log root in {bundle / 'testlogs-path'}")
    reports = bundle / "test-reports"
    expected_paths = {
        shard: reports / package / shard / "run-1-shard-1-attempt-1" / "test.log"
        for shard in SHARDS
    }
    actual_paths = set(reports.rglob("test.log"))
    if unexpected := actual_paths - set(expected_paths.values()):
        sys.exit(f"UNKNOWN: corrupt test-report path ownership: unexpected log at {min(unexpected)}")
    verified = []
    observed_origins = set()
    for index, (shard, path) in enumerate(expected_paths.items()):
        label = prefix + shard
        source = f"{package}/{shard}/test.log"
        event = receipts.get(label)
        if event is None:
            sys.exit(f"UNKNOWN: missing Bazel test receipt for {label}")
        identity = event["id"]["testResult"]
        attempt = tuple(identity.get(field) for field in ("run", "shard", "attempt"))
        if None in attempt:
            sys.exit(f"UNKNOWN: missing Bazel run, shard or attempt for {label}")
        if any(type(number) is not int or number != 1 for number in attempt):
            sys.exit(f"UNKNOWN: corrupt Bazel receipt ownership for {label}: run, shard, attempt {attempt}")
        result = event.get("testResult", {})
        if result.get("cachedLocally") or result.get("executionInfo", {}).get("cachedRemotely"):
            sys.exit(f"UNKNOWN: cached Bazel test receipt for {label}")
        outputs = [output for output in result.get("testActionOutput", []) if output.get("name") == "test.log"]
        if not outputs or (len(outputs) == 1 and not outputs[0].get("uri")):
            sys.exit(f"UNKNOWN: missing Bazel log URI for {label}")
        if len(outputs) != 1 or outputs[0]["uri"] != (testlogs / source).as_uri():
            sys.exit(f"UNKNOWN: corrupt Bazel log URI ownership for {label}: {outputs}")

        entry = manifest_logs.get(label)
        if entry is None:
            sys.exit(f"UNKNOWN: missing manifest log for {label}")
        if entry["source"] != source or entry.get("identity", {}).get("label") != label:
            sys.exit(f"UNKNOWN: corrupt manifest log ownership for {label}: {entry['source']}")
        for field in ("size_bytes", "sha256"):
            if entry.get(field) is None:
                sys.exit(f"UNKNOWN: missing manifest log {field} for {label}")
        if path.is_symlink() or (path in actual_paths and path.resolve() != bundle.resolve() / path.relative_to(bundle)):
            sys.exit(f"UNKNOWN: corrupt test-report path ownership for {label} at {path}")
        if path not in actual_paths or not path.is_file():
            sys.exit(f"UNKNOWN: missing test-report log for {label} at {path}")

        raw = path.read_bytes()
        text = raw.decode(errors="replace").replace("\r\n", "\n").replace("\r", "\n")
        text = text.translate({14: None, 15: None, 22: None})
        markers = SHARD_MARKER.findall(text)
        actual_indices = {int(number) for number, _ in markers}
        if actual_indices - {index}:
            sys.exit(f"UNKNOWN: corrupt embedded shard index for {label}: expected {index}, got {sorted(actual_indices)}")
        if missing := set(PLANTS[index]) - {name for _, name in markers}:
            sys.exit(f"UNKNOWN: missing embedded shard index for {label} in {', '.join(sorted(missing))}")
        if type(entry["size_bytes"]) is not int or len(raw) != entry["size_bytes"]:
            sys.exit(f"UNKNOWN: corrupt manifest log size for {label}: expected {entry['size_bytes']}, got {len(raw)}")
        digest = sha256(raw).hexdigest()
        if digest != entry["sha256"]:
            sys.exit(f"UNKNOWN: corrupt manifest log digest for {label}: expected {entry['sha256']}, got {digest}")
        arms = ARMS.findall(text)
        if tuple(name for name, _ in arms) != PLANTS[index]:
            sys.exit(f"UNKNOWN: {shard} does not contain its two assigned plants")
        origins = CASE_CAP_ORIGIN.findall(text)
        if len(origins) != 1 or origins[0][0] != shard:
            sys.exit(f"UNKNOWN: {shard} has no unique case-cap scratch origin")
        origin = origins[0][1]
        if origin in observed_origins:
            sys.exit(f"UNKNOWN: {shard} reuses another shard's scratch origin {origin}")
        observed_origins.add(origin)
        for name, section in arms:
            if ARM_ORIGIN.findall(section) != [origin]:
                sys.exit(f"UNKNOWN: {shard} {name}: arm does not match the shard scratch origin")
        verified.append((path, shard, arms))
    return verified


def main(folder, sha, require_targeted=False, *, verbose=True):
    verified = bound_arms(folder, sha)
    late_runs = []
    targeted = []
    prior_sections = {}
    prior_targets = {}
    prior_roots = {}
    for _, shard, arms in verified:
        for name, section in arms:
            previous = prior_sections.setdefault((name, section), shard)
            if previous != shard:
                sys.exit(f"UNKNOWN: {shard} {name}: duplicate replica output from {previous}")
            roots = set(FIXTURE_ROOT.findall(section))
            if len(roots) != len(MODES):
                sys.exit(f"UNKNOWN: {shard} {name}: found {len(roots)} distinct fixture roots, expected {len(MODES)}")
            for root in sorted(roots):
                previous = prior_roots.setdefault((name, root), shard)
                if previous != shard:
                    sys.exit(f"UNKNOWN: {shard} {name}: duplicate replica fixture root {root} from {previous}")
            if verbose:
                print(f"\n{shard} packed {name}")
                for line in section.splitlines():
                    if re.search(r"^\s*--- (PASS|FAIL|SKIP): Test(?:ASubdirectory|AMicroVM)|the bait |landed in none|sweeps deleted nothing|entries .*still there|the protected file |LC4 PLANT (?:never-lands SUPPRESSED|no-deletions WITHHELD|.*UNKNOWN)|panic:", line):
                        print(line)
            if name in {"swap-late", "swap-late-nocheck"}:
                try:
                    seen, targets, okay = late_result(name, section)
                except ValueError as error:
                    sys.exit(f"UNKNOWN: {shard} {name}: {error}")
                for case, mode, target in sorted(targets):
                    previous = prior_targets.setdefault((name, case, mode, target), shard)
                    if previous != shard:
                        sys.exit(f"UNKNOWN: {shard} {name}: duplicate replica target {target} "
                                 f"in {case} ({mode}) from {previous}")
                late_runs.append((shard, name, okay))
                if verbose:
                    print(f"{shard} {name}: {len(seen & ALL_TARGETS)}/{len(ALL_TARGETS)} matching target witnesses, {'verified' if okay else 'UNKNOWN'}")
            if require_targeted and name in {"never-lands", "no-deletions"}:
                seen, okay = targeted_result(name, section)
                targeted.append((shard, name, okay))
                if verbose:
                    print(f"{shard} {name}: {len(seen & MODES)}/{len(MODES)} matching case and mode pairs, {'verified' if okay else 'UNKNOWN'}")
    if len(late_runs) != 4 or not all(row[2] for row in late_runs):
        sys.exit("UNKNOWN: both late arms require matching evidence on both shards")
    if require_targeted and (len(targeted) != 4 or not all(row[2] for row in targeted)):
        sys.exit("UNKNOWN: require matching event and accounting witnesses on both assigned shards")
    return verified


if __name__ == "__main__":
    main(Path(sys.argv[1]), sys.argv[2], "--targeted" in sys.argv[3:])
