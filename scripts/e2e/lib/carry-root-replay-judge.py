#!/usr/bin/env python3
"""Accept or refuse one cohort of the root replay from the evidence directories of its batches.

carry-root-replay-judge.py --y <sha> --fixture <F> --manifest-sha256 <hex> --producer <X> <dir>...

It reads those directories, the batches file beside it and the driver beside it, whose batch table,
toolchain field names and rewrite of diagnostics it uses; loading the driver runs nothing. It runs no
Go, Git or network command. It prints one JSON verdict and exits 0 when it accepts the cohort, 1 when
it refuses it and 2 for a usage error.
"""

import argparse
import collections
import hashlib
import importlib.util
import json
from pathlib import Path, PurePosixPath
import re
import sys


FILES = ("run.json", "toolchain.json", "verdict.json", "results.json", "comparisons.json",
         "coverage.json", "timings.json")
IDENTITY = (("checkout_head", "y", "--y"), ("GITHUB_SHA", "y", "--y"), ("fixture_commit", "fixture", "--fixture"),
            ("manifest_sha256", "manifest_sha256", "--manifest-sha256"), ("producer_commit", "producer", "--producer"))
GO_SDK_ENVIRONMENT = ("GOVERSION", "GOROOT", "GOOS", "GOARCH")
NATIVE_ENVIRONMENT = ("CC", "CXX", "CGO_ENABLED", "CGO_CFLAGS", "CGO_CPPFLAGS", "CGO_CXXFLAGS",
                      "CGO_FFLAGS", "CGO_LDFLAGS")
ACCOUNTED = ("measured", "accounted")
MISSING = object()


def dig(record, *path):
    """The value at path in nested JSON objects, or MISSING where an object or a key is absent."""
    for key in path:
        if not isinstance(record, dict) or key not in record:
            return MISSING
        record = record[key]
    return record


def show(value):
    """A value as a refusal quotes it: compact JSON, or `absent` for a missing field."""
    return "absent" if value is MISSING else json.dumps(value, sort_keys=True)


def names(values):
    return ", ".join(values) or "none"


def baseline(slot):
    """H, Arm1 and P''s listing are the before side of a pair; every other slot is a root case."""
    return slot.endswith(("/H", "/Arm1")) or slot == "pprime/original"


def object_id(length):
    def parse(text):
        if not re.fullmatch(r"[0-9a-f]{%d}" % length, text):
            raise argparse.ArgumentTypeError(f"not {length} lowercase hex digits: {text!r}")
        return text
    return parse


def arguments(argv):
    parser = argparse.ArgumentParser(
        prog="carry-root-replay-judge.py",
        description="Accept or refuse one cohort of the root replay from its batches' evidence directories.")
    parser.add_argument("--y", required=True, type=object_id(40), help="the execution commit Y")
    parser.add_argument("--fixture", required=True, type=object_id(40), help="the fixture index commit F")
    parser.add_argument("--manifest-sha256", required=True, type=object_id(64), help="the manifest's SHA-256")
    parser.add_argument("--producer", required=True, type=object_id(40), help="the producer commit X")
    parser.add_argument("evidence", nargs="+", type=Path, help="one evidence directory per batch")
    return parser.parse_args(argv)  # exits 2 on a usage error


def load_driver():
    """The driver beside this file. Loading it only defines its names, and writes no bytecode cache."""
    sys.dont_write_bytecode = True
    path = Path(__file__).resolve().with_name("carry-root-replay.py")
    spec = importlib.util.spec_from_file_location("carry_root_replay", path)
    driver = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(driver)
    return driver


class Batch:
    """One evidence directory: its readable records, what it could not read, and the batch it names."""

    def __init__(self, directory):
        self.directory = directory
        self.records = {}
        self.unreadable = []
        self.manifest = None
        for name in FILES:
            try:
                value = json.loads((directory / name).read_text(encoding="utf-8"))
                if not isinstance(value, dict):
                    raise ValueError("not a JSON object")
                self.records[name] = value
            except (OSError, ValueError) as error:
                self.unreadable.append(f"{name} ({type(error).__name__}: {error})")
        try:
            self.manifest = (directory / "manifest.json").read_bytes()
        except OSError as error:
            self.unreadable.append(f"manifest.json ({type(error).__name__}: {error})")
        named = {dig(self.records.get(name), "batch") for name in ("verdict.json", "run.json")}
        self.named = sorted(name for name in named if isinstance(name, str))
        self.name = self.named[0] if len(self.named) == 1 else None
        self.label = self.name or f"at {directory}"

    def results(self):
        return self.records.get("results.json", {})

    def measured(self):
        return [slot for slot, summary in self.results().items() if dig(summary, "state") == "measured"]


def toolchain_fields(toolchain, policy_names, driver):
    """The values of one toolchain record that every batch must share, keyed by (part, field)."""
    environment = dig(toolchain, "go_environment", "stdout")
    try:
        environment = json.loads(environment) if isinstance(environment, str) else MISSING
    except ValueError:
        environment = MISSING
    fields = {}
    for name in GO_SDK_ENVIRONMENT:
        fields["Go SDK", "go env " + name] = dig(environment, name)
    for tool in ("go", *driver.TOOLDIR_TOOLS):
        fields["Go SDK", f"tools.{tool}.sha256"] = dig(toolchain, "tools", tool, "sha256")
    for tool in driver.NATIVE_TOOLS:
        for path in (("path",), ("sha256",), ("version", "stdout")):
            fields["native toolchain", ".".join(("tools", tool, *path))] = dig(toolchain, "tools", tool, *path)
    fields["native toolchain", "packages.stdout"] = dig(toolchain, "packages", "stdout")
    for name in NATIVE_ENVIRONMENT:
        fields["native toolchain", "go env " + name] = dig(environment, name)
    for name in policy_names:
        fields["policy", "policy." + name] = dig(toolchain, "policy", name)
    return fields


def scratch_relative(batch, fields, driver, refusals):
    """Rewrite GOCACHE, GOMODCACHE and GOPATH as paths under the batch's scratch, GOCACHE's parent.

    A path outside that scratch is refused, and left out of the comparison between batches.
    """
    cache = fields["policy", "policy.GOCACHE"]
    scratch = PurePosixPath(cache).parent if isinstance(cache, str) and cache.startswith("/") else None
    for name in driver.SCRATCH_PATHS:
        key = "policy", "policy." + name
        value = fields[key]
        if value is MISSING:
            continue
        path = PurePosixPath(value) if isinstance(value, str) else None
        if scratch is None or path is None or ".." in path.parts or path == scratch or not path.is_relative_to(scratch):
            refusals.append(f"batch {batch.label}: policy {name} {show(value)} does not lie in its scratch directory "
                            f"{show(str(scratch)) if scratch else 'absent'}, the parent of its GOCACHE")
            fields[key] = MISSING
        else:
            fields[key] = "<scratch>/" + str(path.relative_to(scratch))


def same_toolchain(batches, driver, refusals):
    """Every batch has the same Go SDK, native toolchain and policy; a refusal names every batch's image.

    A batch that lacks a field is refused for that, and left out of that field's comparison.
    """
    recorded = [batch for batch in batches if "toolchain.json" in batch.records]
    policy_names = [*driver.POLICY, *driver.SCRATCH_PATHS, *driver.COMPILER_POLICY]
    for batch in recorded:
        policy = dig(batch.records["toolchain.json"], "policy")
        policy_names.extend(name for name in (policy if isinstance(policy, dict) else ()) if name not in policy_names)
    images = "; ".join(f"{batch.label} (" + ", ".join(
        f"{name} {show(dig(batch.records['toolchain.json'], 'image', name))}" for name in driver.IMAGE) + ")"
        for batch in recorded)
    values = {}
    for batch in recorded:
        toolchain = batch.records["toolchain.json"]
        fields = toolchain_fields(toolchain, policy_names, driver)
        lacking = [name for (_, name), value in fields.items() if value is MISSING]
        lacking += ["image." + name for name in driver.IMAGE if dig(toolchain, "image", name) is MISSING]
        if lacking:
            refusals.append(f"batch {batch.label}: toolchain.json lacks {', '.join(lacking)}")
        scratch_relative(batch, fields, driver, refusals)
        values[batch.label] = fields
    for part, name in dict.fromkeys(key for fields in values.values() for key in fields):
        groups = {}
        for label, fields in values.items():
            if fields[part, name] is not MISSING:
                groups.setdefault(show(fields[part, name]), []).append(label)
        if len(groups) > 1:
            refusals.append(f"the {part} differs between batches at {name}: " +
                            "; ".join(f"{value} in {names(labels)}" for value, labels in groups.items()) +
                            f"; each batch's image: {images}")


def observation(batch, slot, driver, refusals):
    """What the driver measured of one slot in one batch: exits, normalized diagnostics and packages."""
    summary = dig(batch.results(), slot)
    if dig(summary, "state") != "measured":
        return None
    commands_file = dig(summary, "commands_file")
    try:
        path = PurePosixPath(commands_file)
        if path.is_absolute() or ".." in path.parts:
            raise ValueError("not a path inside the evidence directory: " + str(path))
        record = json.loads((batch.directory / path).read_text(encoding="utf-8"))
        case = record["case"]
        seen = {}
        for kind in driver.KINDS:
            seen[kind + " aggregate exit"] = summary["aggregate"][kind]["exit"]
            seen[kind + " exits"] = {module: exits[kind] for module, exits in summary["exits"].items()}
            seen[kind + " normalized diagnostics"] = collections.Counter(driver.diagnostic_lines(case, kind))
        seen["coverage packages"] = collections.Counter(record["coverage"]["packages"])
        return seen
    except (OSError, ValueError, KeyError, TypeError, AttributeError) as error:
        refusals.append(f"batch {batch.label}: cannot read the measurement of {slot} from {show(commands_file)}: "
                        f"{type(error).__name__}: {error}")
        return None


def split_heads_agree(head, given, driver, refusals):
    """Each sub-batch of a split head measures its H and Arm1; the three measurements must agree."""
    subs = driver.sub_batches(head)
    for slot in (f"{head}/H", f"{head}/Arm1"):
        seen = [(sub, observation(given[sub][0], slot, driver, refusals)) for sub in subs]
        if any(value is None for _, value in seen):
            continue
        first, base = seen[0]
        for other, value in seen[1:]:
            for name in base:
                if base[name] == value[name]:
                    continue
                if isinstance(base[name], collections.Counter):
                    difference = (f"only in {first} {show(sorted((base[name] - value[name]).elements()))}, "
                                  f"only in {other} {show(sorted((value[name] - base[name]).elements()))}")
                else:
                    difference = f"{show(base[name])} in {first}, {show(value[name])} in {other}"
                refusals.append(f"split head {head}: {slot} differs between sub-batches {first} and {other} "
                                f"in {name}: {difference}")


def cohort_form(pins, given, split_heads, driver, refusals):
    """The heads given as their batch (and pprime), and the split heads given as all three sub-batches.

    A head given in neither form, in both, or with a batch twice is refused here and judged no further.
    """
    whole, split = set(), set()
    for head in pins["heads"]:
        subs = driver.sub_batches(head)
        present = [sub for sub in subs if sub in given]
        if head in given and present:
            refusals.append(f"head {head} is given both as batch {head} and as sub-batches {names(present)}; "
                            f"a cohort holds one of the two")
        elif head in given:
            if len(given[head]) == 1:
                whole.add(head)
        elif len(present) == len(subs):
            if all(len(given[sub]) == 1 for sub in subs):
                split.add(head)
        elif present:
            refusals.append(f"head {head} is given as sub-batches {names(present)} without "
                            f"{names(sub for sub in subs if sub not in present)}; its sub-batches stand in for "
                            f"batch {head} only all three together")
        else:
            refusals.append(f"cohort batch {head} is missing" +
                            (f": give batch {head}, or its sub-batches {names(subs)}" if head in split_heads else ""))
    if "pprime" not in given:
        refusals.append("cohort batch pprime is missing")
    elif len(given["pprime"]) == 1:
        whole.add("pprime")
    return whole, split


def union(batches, slots, known, whole, split, driver, refusals):
    """Every slot and P''s listing is accounted in exactly one batch, but a split head's H and Arm1.

    Those two count only the batches that measured them, since each of the head's sub-batches must.
    """
    members, holders = set(slots), collections.defaultdict(list)
    measured_only = {f"{head}/{arm}" for head in split for arm in ("H", "Arm1")}
    for batch in batches:
        for slot, summary in batch.results().items():
            state = dig(summary, "state")
            if slot not in members:
                refusals.append(f"batch {batch.label}: results.json holds {slot}, which is no slot of the manifest")
            elif state in ACCOUNTED:
                if state == "measured" or slot not in measured_only:
                    holders[slot].append(batch.label)
                if batch.name in known and slot not in known[batch.name]:
                    refusals.append(f"batch {batch.label}: results.json accounts {slot}, which is no slot of "
                                    f"batch {batch.name}")
    for slot in slots:
        head = slot.split("/")[0]
        if slot in measured_only:
            subs = driver.sub_batches(head)
            if sorted(holders[slot]) != sorted(subs):
                refusals.append(f"slot {slot} of split head {head} must be measured in each of its sub-batches "
                                f"{names(subs)}; it is measured in {names(holders[slot])}")
        elif head in whole or head in split:
            if not holders[slot]:
                refusals.append(f"slot {slot} is accounted in no batch")
            elif len(holders[slot]) > 1:
                refusals.append(f"slot {slot} is accounted in {len(holders[slot])} batches, "
                                f"{names(holders[slot])}; each slot is accounted in exactly one")


def pairs_and_coverage(batch, refusals):
    """Every comparison passes and every coverage entry is complete, and no measured case lacks one.

    An Arm1 whose coverage entry is a `source_failure`, recorded under the driver's Arm1 control-conflict rule, is
    accepted as recorded, and satisfies no pair: each Arm3 of its head compared or covered against it is refused.
    """
    measured = batch.measured()
    comparisons = batch.records.get("comparisons.json")
    coverage = batch.records.get("coverage.json")
    carried = {slot for slot, entry in (coverage or {}).items()
               if slot.endswith("/Arm1") and dig(entry, "state") == "source_failure"}

    def control(slot):
        """The Arm1 an Arm3 is compared and covered against, when it carries a recorded source failure."""
        arm1 = slot.split("/")[0] + "/Arm1"
        return arm1 if slot.endswith("/Arm3") and arm1 in carried else None

    if comparisons is not None:
        for slot, entry in comparisons.items():
            if arm1 := control(slot):
                refusals.append(f"batch {batch.label}: {slot} is compared against {arm1}, which carries a "
                                f"recorded source failure")
            elif dig(entry, "state") != "equal":
                refusals.append(f"batch {batch.label}: the comparison of {show(dig(entry, 'before'))} and "
                                f"{show(dig(entry, 'after'))} at {slot} does not pass: state "
                                f"{show(dig(entry, 'state'))}, failures {show(dig(entry, 'failures'))}")
        for slot in measured:
            if slot.endswith(("/T(H)", "/Arm3")) and slot not in comparisons:
                refusals.append(f"batch {batch.label}: comparisons.json has no comparison of measured {slot}")
    if coverage is not None:
        for slot, entry in coverage.items():
            if slot in carried:
                continue
            if arm1 := control(slot):
                refusals.append(f"batch {batch.label}: {slot} is covered against {arm1}, which carries a "
                                f"recorded source failure")
                continue
            wanted = {("state",): "measured", ("failures",): []}
            if not baseline(slot):
                wanted |= {("comparison", "state"): "met", ("comparison", "failures"): []}
            problems = [f"{' '.join(path)} {show(dig(entry, *path))}"
                        for path, value in wanted.items() if dig(entry, *path) != value]
            if problems:
                refusals.append(f"batch {batch.label}: the coverage of {slot} is not complete: {', '.join(problems)}")
        for slot in measured:
            if slot not in coverage:
                refusals.append(f"batch {batch.label}: coverage.json has no entry for measured {slot}")


def judge(args, driver, split_heads):
    """The batches the cohort lists, and every refusal of it in the order of the checks."""
    refusals = []
    batches = [Batch(directory) for directory in args.evidence]

    # The batch table comes from the evidence's own pins, which every batch must share.
    pinned = [batch for batch in batches if isinstance(dig(batch.records.get("run.json"), "pins", "heads"), dict)]
    pins = pinned[0].records["run.json"]["pins"] if pinned else None
    known = {}
    if pins is None:
        refusals.append("no batch's run.json holds the pins, so the cohort's batches are unknown")
    else:
        try:
            known = driver.batch_table(pins, split_heads)
        except driver.Failure as error:
            refusals.append(f"the batches file beside the judge does not fit the pins: {error}")
    order = {name: index for index, name in enumerate(known)}
    batches.sort(key=lambda batch: order.get(batch.name, len(order)))

    counts = collections.Counter(batch.name for batch in batches if batch.name)
    for batch in batches:
        if len(batch.named) > 1:
            refusals.append(f"evidence directory {batch.directory}: verdict.json and run.json name different "
                            f"batches, {names(batch.named)}")
        elif batch.name is None:
            refusals.append(f"evidence directory {batch.directory} names no batch in verdict.json or run.json")
        elif counts[batch.name] > 1:
            batch.label = f"{batch.name} at {batch.directory}"
        if batch.unreadable:
            refusals.append(f"batch {batch.label}: missing or unreadable {'; '.join(batch.unreadable)}")
        if pins is not None and "run.json" in batch.records and dig(batch.records["run.json"], "pins") != pins:
            refusals.append(f"batch {batch.label}: run.json pins differ from batch {pinned[0].label}'s")

    given = collections.defaultdict(list)
    whole, split = set(), set()
    if known:
        for batch in batches:
            if batch.name is None:
                continue
            if batch.name not in known:
                refusals.append(f"batch {batch.label}: unknown batch {batch.name!r}; the known batches are "
                                f"{', '.join(known)}")
            else:
                given[batch.name].append(batch)
        for name, group in given.items():
            if len(group) > 1:
                refusals.append(f"batch {name} is given {len(group)} times: "
                                f"{names(str(batch.directory) for batch in group)}")
        whole, split = cohort_form(pins, given, split_heads, driver, refusals)

    for batch in batches:
        run = batch.records.get("run.json")
        if run is not None:
            for name, option, flag in IDENTITY:
                if dig(run, name) != getattr(args, option):
                    refusals.append(f"batch {batch.label}: run.json {name} is {show(dig(run, name))}, "
                                    f"not {flag} {getattr(args, option)}")
    manifest = None
    for batch in batches:
        if batch.manifest is None:
            continue
        digest = hashlib.sha256(batch.manifest).hexdigest()
        if digest != args.manifest_sha256:
            refusals.append(f"batch {batch.label}: manifest.json has sha256 {digest}, not --manifest-sha256 "
                            f"{args.manifest_sha256}; every batch's copy must be byte-identical")
        elif manifest is None:
            manifest = batch.manifest

    same_toolchain(batches, driver, refusals)

    for batch in batches:
        verdict = batch.records.get("verdict.json")
        if verdict is not None and not (verdict.get("complete") is True and verdict.get("pass") is True):
            failures = verdict.get("failures")
            refusals.append(f"batch {batch.label}: verdict.json is not complete and passing (complete "
                            f"{show(dig(verdict, 'complete'))}, pass {show(dig(verdict, 'pass'))}); " +
                            (f"its failures: {'; '.join(map(str, failures))}" if isinstance(failures, list) and failures
                             else "it records no failure, as a run cut off by its timeout leaves it"))

    slots = None
    if manifest is None:
        refusals.append("no batch holds the cohort's manifest.json, so its slots cannot be counted")
    else:
        try:
            slots = [slot["id"] for slot in json.loads(manifest)["slots"]] + ["pprime/original"]
        except (ValueError, KeyError, TypeError) as error:
            refusals.append(f"the cohort's manifest.json names no readable slots: {type(error).__name__}: {error}")
    if slots is not None and known:
        union(batches, slots, known, whole, split, driver, refusals)
    for head in sorted(split):
        split_heads_agree(head, given, driver, refusals)

    for batch in batches:
        pairs_and_coverage(batch, refusals)

    listed = []
    for batch in batches:
        run, toolchain = batch.records.get("run.json"), batch.records.get("toolchain.json")
        entry = {"batch": batch.name, "directory": str(batch.directory),
                 "run_id": dig(run, "run_id"), "attempt": dig(run, "attempt")}
        entry.update({name: dig(toolchain, "image", name) for name in driver.IMAGE})
        listed.append({name: None if value is MISSING else value for name, value in entry.items()})
    return listed, refusals


def main(argv):
    args = arguments(argv)
    try:
        driver = load_driver()
        plan = Path(__file__).resolve().with_name("carry-root-replay.batches.json")
        split_heads = json.loads(plan.read_text(encoding="utf-8"))["split_heads"]
        if not isinstance(split_heads, list):
            raise TypeError("split_heads is not a list")
    except (OSError, ValueError, KeyError, TypeError) as error:
        listed, refusals = [], [f"missing prerequisite: the driver or the batches file beside the judge: "
                                f"{type(error).__name__}: {error}"]
    else:
        listed, refusals = judge(args, driver, split_heads)
    verdict = {"accepted": not refusals, "y": args.y, "fixture": args.fixture,
               "manifest_sha256": args.manifest_sha256, "producer": args.producer,
               "batches": listed, "refusals": refusals}
    print(json.dumps(verdict, indent=2))
    return 0 if not refusals else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
