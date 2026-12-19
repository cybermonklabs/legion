#!/usr/bin/env python3
"""Fetch the fixed replay cohort and compare fresh original and root Go commands of one batch.

This dispatch-only proof takes one argument, the batch name its fixed wrapper
passes. Its adjacent pins and batches files fix the inputs; the evidence
variable named in the pins selects the output directory.
"""

import collections
import datetime
import hashlib
import json
import os
from pathlib import Path
import posixpath
import re
import shutil
import stat
import subprocess
import sys
import tempfile
import time
from urllib.parse import urlsplit


KINDS = ("build", "vet")
SEQUENCES = (1, 2, 3)
PIN_FIELDS = ("P0", "main", "Pprime", "Pprime_tree", "origin", "folded_modules",
              "root_module", "evidence_variable", "fixture_ref_prefix")
ENVIRONMENT = ("GOFLAGS", "GOTOOLCHAIN", "GOENV", "GOWORK", "GOPROXY", "GOSUMDB",
               "GOCACHE", "GOMODCACHE", "GOPATH", "CGO_ENABLED", "CC", "CXX")
POLICY = {"GOFLAGS": "-p=4", "GOTOOLCHAIN": "local", "GOENV": "off",
          "GOPROXY": "https://proxy.golang.org|direct", "GOSUMDB": "sum.golang.org"}
PREFIXES = sorted([
    ("github.com/sjawhar/envoy/infra", "github.com/cybermonklabs/legion/packages/envoy/infra"),
    ("github.com/sjawhar/envoy", "github.com/cybermonklabs/legion/packages/envoy"),
    ("github.com/sjawhar/legion/daemon", "github.com/cybermonklabs/legion/packages/daemon"),
    ("github.com/sjawhar/legion/tools", "github.com/cybermonklabs/legion/tools"),
    ("census", "github.com/cybermonklabs/legion/scripts/nats-census"),
], key=lambda pair: -len(pair[0]))
FILE = re.compile(r'(?P<start>^|\s)(?P<path>(?:\.?\.?/)?[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)*\.go)(?P<loc>:\d+(?::\d+)?:)')
CONDITIONS = ("1_head_edit_overlaps_patch_hunk", "2_conflict_equals_reference",
              "3_exit2_stages_123_sided_markers", "4_other_paths_as_clean_as_arm1")
PACKAGE_FORMAT = "{{.ImportPath}}\t{{.Dir}}\t{{if .Error}}ERR {{.Error}}{{end}}"
DEPENDENCY_FORMAT = "{{.ImportPath}} {{with .Module}}{{.Path}} {{.Version}} {{.Sum}}{{end}}"
# A position Go reports, `<path>:<line>:<column>:` or `<path>:<line>:`, where a token starts.
POSITION = re.compile(r'(?<!\S)(?P<path>[^\s:]+)(?P<loc>:\d+(?::\d+)?):')
MEMORY_FIGURES = ("memory.current", "memory.peak")
# The fields toolchain.json records, in its order: the Go tools under GOTOOLDIR (after `go` itself),
# the native tools, the runner image, and the policy's scratch paths and compiler settings.
TOOLDIR_TOOLS = ("compile", "link", "vet", "asm", "cgo")
NATIVE_TOOLS = ("gcc", "g++", "ld")
IMAGE = ("ImageOS", "ImageVersion")
SCRATCH_PATHS = ("GOCACHE", "GOMODCACHE", "GOPATH")
COMPILER_POLICY = ("CGO_ENABLED", "CC", "CXX")


class Failure(Exception):
    """A named failed assertion or missing prerequisite, never an old source failure."""


def need(condition, message):
    if not condition:
        raise Failure(message)


def field(record, name, kind=None):
    need(isinstance(record, dict) and name in record,
         f"missing prerequisite: provenance field {name}")
    value = record[name]
    need(kind is None or type(value) is kind,
         f"missing prerequisite: unreadable provenance field {name}")
    return value


def oid(value, name, length=40):
    need(isinstance(value, str) and re.fullmatch(r"[0-9a-f]{%d}" % length, value),
         f"missing prerequisite: {name} is not a {length}-hex object identity")
    return value


def digest(path):
    with open(path, "rb") as source:
        return hashlib.file_digest(source, "sha256").hexdigest()


def stamp():
    return datetime.datetime.now(datetime.timezone.utc).isoformat()


def save(path, value):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    temporary = path.with_name(path.name + ".new")
    temporary.write_text(json.dumps(value, indent=2) + "\n", encoding="utf-8")
    temporary.replace(path)


def conflict_record(record, label, nullable=False):
    """Check the raw inventory rather than accepting a conflict class as evidence."""
    for key in ("exit", "conflicted_paths", "conflicted_path_count", "blocks", "per_path", "tree", "command"):
        field(record, key)
    if nullable and record["exit"] is None:
        need(record["tree"] is None and record["command"] is None,
             f"{label}: incomplete merge-tree reference")
        return record
    need(type(record["exit"]) is int and isinstance(record["command"], list) and record["command"],
         f"missing prerequisite: {label} command/exit")
    paths = field(record, "conflicted_paths", list)
    per_path = field(record, "per_path", dict)
    need(all(isinstance(path, str) for path in paths) and len(paths) == len(set(paths)),
         f"{label}: duplicate or unreadable conflicted path")
    need(record["conflicted_path_count"] == len(paths) and set(paths) == set(per_path),
         f"{label}: conflicted path inventory differs")
    counts = [field(per_path[path], "blocks", int) for path in paths]
    need(all(count >= 0 for count in counts) and sum(counts) == record["blocks"],
         f"{label}: conflict block inventory differs")
    oid(record["tree"], label + " tree")
    return record


def patch_reference(record, label):
    for key in ("command", "exit", "output", "kind_input_tree", "patch_target_commit", "patch_sha256",
                "unmerged_entries", "per_path"):
        field(record, key)
    need(type(record["exit"]) is int and record["exit"] != 0 and
         isinstance(record["command"], list) and record["command"] and
         isinstance(record["output"], str), f"missing prerequisite: {label} native patch reference")
    oid(record["kind_input_tree"], label + " kind tree")
    oid(record["patch_target_commit"], label + " patch target")
    oid(record["patch_sha256"], label + " patch hash", 64)
    paths = {}
    for entry in field(record, "unmerged_entries", list):
        path = field(entry, "path", str)
        oid(field(entry, "oid"), label + " stage blob")
        field(entry, "mode", str)
        paths.setdefault(path, []).append(field(entry, "stage", int))
    need(paths, f"{label}: R2 reference has no staged conflict")
    for path, stages in paths.items():
        unit = field(record["per_path"], path, dict)
        need(sorted(stages) == [1, 2, 3] and unit["stages"] == [1, 2, 3] and
             field(unit, "blocks", int) > 0, f"{label}: R2 reference stages/markers at {path}")
        blobs = field(unit, "stage_blobs", dict)
        for entry in (entry for entry in record["unmerged_entries"] if entry["path"] == path):
            need(blobs[str(entry["stage"])] == {"mode": entry["mode"], "oid": entry["oid"]},
                 f"{label}: R2 reference stage identity at {path}")
    return set(paths)


def block_signature(block):
    # Native apply and carry put branch/patch on opposite sides; width and base still matter.
    sides = [tuple(field(block, side, list)) for side in ("a", "b")]
    return tuple(field(block, "base", list)), tuple(sorted(sides))


def judge_slot(slot, controls):
    """Recompute a compiler slot's class using only its production/control data."""
    label = field(slot, "id", str)
    arm = field(slot, "arm", str)
    tree = field(slot, "tree")
    if arm in ("H", "Arm1", "T(Pprime)"):
        oid(tree, label + " tree")
        if arm == "Arm1":
            control = conflict_record(field(slot, "control_conflicts", dict), label)
            need(control["exit"] in (0, 1) and control["tree"] == tree, label + ": Arm1 control tree")
        return "run"
    production_exit = field(slot, "production_exit", int)
    if arm == "T(H)":
        refusals = field(slot, "refusal", list)
        overlaps = field(slot, "head_edit_overlaps", dict)
        reference = field(slot, "patch_reference")
        if production_exit == 0:
            oid(tree, label + " tree")
            need(not refusals, label + ": successful apply has a refusal")
            return "run"
        need(refusals and all(row.get("kind") == "patch-conflict" for row in refusals),
             label + ": unexpected carry refusal (not-applicable is not a waiver)")
        paths = set()
        for row in refusals:
            names = re.findall(r'the patch conflicts at "([^"]+)"', field(row, "text", str))
            need(names, label + ": unexpected carry refusal without refused paths")
            paths.update(names)
        reference_paths = patch_reference(reference, label)
        overlapped = {path for path, hunks in overlaps.items()
                      if any(hunk.get("inside_hunk_span") is True for hunk in hunks)}
        need(paths == reference_paths == (overlapped & reference_paths),
             label + ": R2 refused paths differ from overlapped native conflicts")
        return "r2_required_patch_conflict"
    need(arm == "Arm3", label + ": unknown arm")
    need(production_exit in (0, 2), label + ": unexpected carry refusal (not-applicable is not a waiver)")
    control = conflict_record(field(slot, "arm1_control_conflicts", dict), label + " Arm1")
    need(control == controls[slot["pr"]]["control_conflicts"], label + ": Arm1 control record differs")
    carry = conflict_record(field(slot, "carry_conflicts", dict), label + " carry")
    need(carry["exit"] == production_exit and carry["tree"] == tree, label + ": carry identity differs")
    references = field(slot, "merge_tree_references", dict)
    for name in ("arm2", "arm4"):
        conflict_record(field(references, name, dict), label + " " + name, nullable=name == "arm4")
    claims = field(slot, "r2_conditions", list)
    reference = field(slot, "patch_reference")
    if production_exit == 0:
        oid(tree, label + " tree")
        need(not carry["conflicted_paths"] and not claims, label + ": clean carry has staged conflicts")
        return "run"
    need(production_exit == 2 and carry["conflicted_paths"],
         label + ": unexpected carry refusal (not-applicable is not a waiver)")
    claims_by_path = {field(claim, "path", str): claim for claim in claims}
    need(len(claims_by_path) == len(claims), label + ": duplicate R2 path")
    used_r2 = False
    for path in carry["conflicted_paths"]:
        unit = carry["per_path"][path]
        stages = field(unit, "stages", list)
        need(stages and all(type(stage) is int and stage in (1, 2, 3) for stage in stages) and
             stages == sorted(set(stages)), label + ": staged path has an unreadable stage inventory: " + path)
        ordinary = path in control["per_path"] and unit["blocks"] <= control["per_path"][path]["blocks"]
        claim = claims_by_path.get(path)
        # An ordinary conflict keeps the stages native Git left, such as modify/delete's two;
        # only a path that needs R2 must hold stages 1, 2 and 3.
        if ordinary and claim is None:
            continue
        need(claim is not None, label + ": added conflict block or path: " + path)
        need(stages == [1, 2, 3], label + ": staged path lacks stages 1/2/3: " + path)
        conditions = field(claim, "conditions", dict)
        need(all(field(conditions, name) is True for name in CONDITIONS),
             label + ": R2 condition is false at " + path)
        reference_paths = patch_reference(reference, label)
        need(path in reference_paths and any(hunk.get("inside_hunk_span") is True
                                            for hunk in field(claim, "overlaps", list)),
             label + ": R2 overlap/reference is absent at " + path)
        carried = field(claim, "carry_blocks", list)
        native = field(claim, "reference_blocks", list)
        need(carried and len(carried) == unit["blocks"] and
             len(native) == reference["per_path"][path]["blocks"] and
             collections.Counter(map(block_signature, carried)) == collections.Counter(map(block_signature, native)),
             label + ": R2 conflict differs from native reference at " + path)
        need(field(claim, "carry_stages", list) == field(claim, "reference_stages", list) == [1, 2, 3] and
             field(claim, "other_paths_worse_than_arm1", list) == [],
             label + ": R2 stages or other paths fail at " + path)
        used_r2 = True
    need(set(claims_by_path) <= set(carry["conflicted_paths"]), label + ": R2 claim names no staged path")
    return "r2_required_patch_conflict" if used_r2 else "ordinary_pre_move_conflict"


def validate_manifest(manifest, pins, tools_tree):
    need(field(manifest, "kind", str) == "fresh case inventory with control and R2 reference data at the producer commit",
         "manifest is not a fresh case inventory")
    for name, pin in (("pprime_commit", "Pprime"), ("pprime_tree", "Pprime_tree"),
                      ("merge_base_B", "P0"), ("main_parent", "main")):
        need(field(manifest, name, str) == pins[pin], "manifest pin differs: " + name)
    producer = field(manifest, "producer", dict)
    oid(field(producer, "commit"), "producer commit")
    oid(field(producer, "tools_tree"), "producer tools-tree")
    oid(field(producer, "harness_sha256"), "producer harness_sha256", 64)
    need(field(manifest, "carry_commit", str) == producer["commit"], "producer commit differs from carry_commit")
    need(producer["tools_tree"] == tools_tree, "producer tools-tree mismatch")
    producer_pins = field(producer, "pins", dict)
    for name in PIN_FIELDS:
        need(field(producer_pins, name) == pins[name], "producer pin differs: " + name)
    field(manifest, "slot_rules", dict)
    field(manifest, "overlap_definition", str)
    field(manifest, "patch_hunks", dict)
    sequences = field(manifest, "sequences", dict)
    need(set(sequences) == {"1", "2", "3"}, "missing sequence")
    for sequence in sequences.values():
        field(sequence, "map_id", str)
        oid(field(sequence, "move_commit"), "sequence move commit")
        oid(field(sequence, "move_tree"), "sequence move tree")
    slots = field(manifest, "slots", list)
    by_id = {}
    for slot in slots:
        label = field(slot, "id", str)
        need(label not in by_id, "duplicate slot: " + label)
        by_id[label] = slot
    heads = pins["heads"]
    expected = {}
    for pr, head in heads.items():
        for arm in ("H", "Arm1"):
            expected[f"{pr}/{arm}"] = (arm, None, int(pr), head)
        for sequence in SEQUENCES:
            for arm in ("T(H)", "Arm3"):
                expected[f"{pr}/s{sequence}/{arm}"] = (arm, sequence, int(pr), head)
    for sequence in SEQUENCES:
        expected[f"pprime/s{sequence}"] = ("T(Pprime)", sequence, None, pins["Pprime"])
    need(len(heads) == 10 and len(expected) == 83, "pins must name ten heads and 83 slots")
    need(set(by_id) == set(expected), "missing slot or unexpected slot: " +
         ", ".join(sorted(set(expected) ^ set(by_id))))
    controls = {int(pr): by_id[f"{pr}/Arm1"] for pr in heads}
    classes = {}
    for label, slot in by_id.items():
        arm, sequence, pr, head = expected[label]
        need(slot["arm"] == arm and slot.get("sequence") == sequence and slot.get("pr") == pr and
             field(slot, "head_commit", str) == head, label + ": slot identity differs")
        need(field(slot, "layout", str) == ("five original modules" if arm in ("H", "Arm1") else "root"),
             label + ": layout differs")
        computed = judge_slot(slot, controls)
        need(field(slot, "class", str) == computed, label + ": slot class differs: " + computed)
        classes[label] = computed
        need("path" not in slot, label + ": obsolete fixture path field")
        if computed == "run":
            oid(field(slot, "commit_sha"), label + " case commit")
            oid(field(slot, "stage_commit"), label + " stage commit")
        else:
            need("commit_sha" not in slot, label + ": a non-run slot publishes a commit")
            need("stage_commit" not in slot, label + ": a non-run slot has stage_commit")
    chain = field(manifest, "chain", list)
    run_count = sum(value == "run" for value in classes.values())
    need(0 < len(chain) <= run_count + 1, "fixture chain length must be between 1 and run slots plus S0")
    for stage in chain:
        oid(stage, "fixture chain stage")
    need(len(chain) == len(set(chain)) and pins["Pprime"] not in chain,
         "fixture chain must contain unique stages distinct from P'")
    for label, slot in by_id.items():
        if classes[label] == "run":
            need(slot["stage_commit"] in chain, label + ": stage_commit is not in chain")
    return by_id, classes


def batch_table(pins, split_heads):
    """Each known batch, in the order a refusal names them, with its labels in run order.

    A head's batch holds its H, Arm1 and every sequence's T(H) and Arm3; `pprime` holds P''s
    original-layout listing and the three T(P') cases; a split head's sequence sub-batch holds its
    H, Arm1 and that sequence's T(H) and Arm3, so both sides of each comparison stay in one job.
    """
    heads = field(pins, "heads", dict)
    need(all(isinstance(pr, str) and pr in heads for pr in split_heads) and
         len(split_heads) == len(set(split_heads)),
         "missing prerequisite: split_heads must name pinned heads, each once")
    table = {pr: [f"{pr}/H", f"{pr}/Arm1", *root_slots(pr)] for pr in heads}
    table["pprime"] = ["pprime/original", *(f"pprime/s{sequence}" for sequence in SEQUENCES)]
    for pr in split_heads:
        for sequence, sub in zip(SEQUENCES, sub_batches(pr)):
            table[sub] = [f"{pr}/H", f"{pr}/Arm1", f"{pr}/s{sequence}/T(H)", f"{pr}/s{sequence}/Arm3"]
    return table


def sub_batches(pr):
    """A split head's sequence sub-batches, in sequence order."""
    return [f"{pr}-s{sequence}" for sequence in SEQUENCES]


def root_slots(pr):
    """A head's six root slots in run order: each sequence's T(H), then its Arm3."""
    return [f"{pr}/s{sequence}/{arm}" for sequence in SEQUENCES for arm in ("T(H)", "Arm3")]


def check_split_heads(split_heads, classes):
    """A split head is an eight-case head: its sub-batches hold its six root slots, all of them run."""
    for pr in split_heads:
        for label in root_slots(pr):
            need(classes[label] == "run", f"split head {pr}: {label} is {classes[label]}, not run")


def normalized(text, module, worktree=""):
    text = text.replace("/scratch/buildtree/", "")
    if worktree:
        text = text.replace(worktree.rstrip("/") + "/", "")
    # A module path is rewritten only where it is a whole token or begins one, so `census` leaves
    # `scripts/nats-census` and the rewritten `.../scripts/nats-census` as they are; `.test]` ends vet's
    # name of a package's test variant, such as `[census.test]`.
    for old, new in PREFIXES:
        text = re.sub(r'(?<![\w./-])' + re.escape(old) + r'(?=$|[/\s\]":]|\.test\])', lambda _: new, text)

    def path(match):
        value = match["path"]
        if module != "." and not value.startswith(module + "/"):
            value = posixpath.normpath(module + "/" + value)
        return match["start"] + value + match["loc"]

    return [FILE.sub(path, line) for line in text.splitlines()
            if line.strip() and not line.startswith("go: downloading ")]


def diagnostic_lines(record, kind):
    """The normalized diagnostic lines of one command kind in a case record, each module's stderr then stdout."""
    return [line for module, unit in record["modules"].items() for stream in ("stderr", "stdout")
            for line in normalized(unit[kind][stream], module, record["worktree"])]


def listing_lines(stdout):
    """Each line of a package listing with its tab-separated fields, at most three: the import path, the directory
    and the `ERR` field."""
    for line in stdout.splitlines():
        yield line, line.split("\t", 2)


def listing_errors(stdout):
    """The package errors of a package listing: the `ERR` field of each line that has one."""
    return [fields[2].removeprefix("ERR ") for _, fields in listing_lines(stdout) if len(fields) == 3 and fields[2]]


def repository_path(path, module, worktree):
    """A path Go reports, as a repository path: an absolute one under the worktree, else one relative to the
    module directory Go ran in; None for an absolute path outside the worktree."""
    if path.startswith("/"):
        root = worktree.rstrip("/") + "/"
        if not path.startswith(root):
            return None
        path = path[len(root):]
    else:
        path = posixpath.join(module, path)
    return posixpath.normpath(path)


def conflict_block(path):
    """Whether path is a regular file that holds no NUL byte and a line that starts a conflict block, `<<<<<<<`."""
    try:
        if not stat.S_ISREG(path.lstat().st_mode):
            return False
        content = path.read_bytes()
    except OSError:
        return False
    return b"\0" not in content and (content.startswith(b"<<<<<<<") or b"\n<<<<<<<" in content)


def control_conflict(texts, module, worktree, conflicted):
    """Each conflicted path with the positions Go reports in it, when the Arm1 control-conflict rule covers a
    failed command, else None.

    texts are the command's output, or a listing's package errors. Every error line (a nonblank line other than an
    indented continuation, a `# <package>` header or `go: downloading`) must report a position, every position
    must lie in one of the conflicted paths, and each such path must be a regular file of the worktree that holds
    no NUL byte and a conflict block. A failure that reports no position is never covered.
    """
    covered = {}
    for line in (line for text in texts for line in text.splitlines()):
        positions = list(POSITION.finditer(line))
        if not positions and line.strip() and not line[0].isspace() and not line.startswith(("# ", "go: downloading ")):
            return None
        for position in positions:
            path = repository_path(position["path"], module, worktree)
            if path not in conflicted:
                return None
            covered.setdefault(path, {})[path + position["loc"]] = None
    if not covered or not all(conflict_block(Path(worktree) / path) for path in covered):
        return None
    return {path: list(positions) for path, positions in covered.items()}


def source_failures(record, conflicted):
    """The source failures of an Arm1 case under the control-conflict rule, one for each command and conflicted path.

    A failed inventory and a listing's package errors count only in a module whose acquisition the rule proved
    with `go mod download` and the `go mod verify` after it, both exiting 0; elsewhere they stay missing
    prerequisites. A failed build or vet counts where the rule covers it, and otherwise stays compared data.
    """
    failures = []
    for module, unit in record["modules"].items():
        proven = "download" in unit and unit["download"]["exit"] == 0 and unit["verify"]["exit"] == 0
        for kind in ("dependencies", "listing", *KINDS):
            command = unit.get(kind)
            if command is None or (kind in ("dependencies", "listing") and not proven):
                continue
            texts = (listing_errors(command["stdout"]) if kind == "listing" else
                     [command["stdout"], command["stderr"]] if command["exit"] != 0 else [])
            covered = control_conflict(texts, module, record["worktree"], conflicted) or {}
            failures.extend({"module": module, "command": kind, "conflicted_path": path, "positions": positions}
                            for path, positions in covered.items())
    return failures


def clean_worktree_status(status):
    # The index holds the case, not HEAD's tree, so staged X-column changes are expected.
    return all(len(line) >= 3 and line[1] == " " and line[0] not in "?!" for line in status.splitlines())


def command_provenance(command, policy, expected_tree, pprime):
    for key, kind in (("argv", list), ("cwd", str), ("start", str), ("end", str),
                      ("exit", int), ("stdout", str), ("stderr", str), ("env", dict)):
        field(command, key, kind)
    for name in ENVIRONMENT:
        value = field(command["env"], name, str)
        if name != "GOWORK":
            need(value == policy[name], "missing prerequisite: execution policy mismatch: " + name)
    before = field(command, "before", dict)
    after = field(command, "after", dict)
    need(before == after, "source-state mutation during " + " ".join(command["argv"]))
    for state in (before, after):
        need(field(state, "HEAD", str) == pprime and field(state, "tree", str) == expected_tree,
             "missing prerequisite: command-bound HEAD/tree identity")
        need(clean_worktree_status(field(state, "status", str)), "source-state worktree mutation")
        blobs = field(state, "blobs", dict)
        need(blobs, "missing prerequisite: selected module/workspace blobs")
        for path, blob in blobs.items():
            if blob is not None:
                oid(blob, "selected blob " + path)


def snapshot(record, expected_tree, pins, policy):
    need(field(record, "tree", str) == expected_tree, "comparison tree identity differs")
    modules = field(record, "modules", dict)
    expected = ["."] if record["layout"] == "root" else pins["folded_modules"]
    need(set(modules) == set(expected), "missing prerequisite: comparison module record")
    aggregate = {}
    for kind in KINDS:
        vector = {}
        for module in expected:
            command = field(modules[module], kind, dict)
            command_provenance(command, policy, expected_tree, pins["Pprime"])
            vector[module] = command["exit"]
        failures = sorted({value for value in vector.values() if value != 0})
        aggregate[kind] = {"exit_vector": vector,
                           "aggregate_exit": 0 if not failures else failures[0] if len(failures) == 1 else failures,
                           "diagnostics": sorted(diagnostic_lines(record, kind))}
    return aggregate


def compare(before, after, pins, policy):
    b = snapshot(before, before["tree"], pins, policy)
    a = snapshot(after, after["tree"], pins, policy)
    need(field(before, "toolchain_sha256", str) == field(after, "toolchain_sha256", str),
         "missing prerequisite: toolchain identity mismatch")
    result = {"before": before["id"], "after": after["id"], "state": "equal", "failures": []}
    for kind in KINDS:
        bc, ac = collections.Counter(b[kind]["diagnostics"]), collections.Counter(a[kind]["diagnostics"])
        same_exit = b[kind]["aggregate_exit"] == a[kind]["aggregate_exit"]
        same_diagnostics = bc == ac
        unchanged = same_exit and same_diagnostics and b[kind]["aggregate_exit"] != 0
        result[kind] = {"before_exit_vector": b[kind]["exit_vector"], "after_exit_vector": a[kind]["exit_vector"],
                        "before_aggregate_exit": b[kind]["aggregate_exit"], "after_aggregate_exit": a[kind]["aggregate_exit"],
                        "same_aggregate_exit": same_exit, "same_normalized_diagnostics": same_diagnostics,
                        "new_diagnostic_lines": sorted((ac - bc).elements()),
                        "missing_diagnostic_lines": sorted((bc - ac).elements()),
                        "label": "unchanged old failure" if unchanged else "clean" if same_exit and same_diagnostics else "different"}
        if not same_exit or not same_diagnostics:
            result["state"] = "different"
            result["failures"].append(f"{after['id']}: {kind}: " +
                                      ("changed diagnostic" if not same_diagnostics else "changed aggregate exit"))
    # An Arm1 that carries a recorded source failure satisfies no comparison, whatever its commands show.
    if before.get("source_failures"):
        result["state"] = "source_failure"
        result["failures"].insert(0, f"{after['id']}: compared against {before['id']}, "
                                     "which carries a recorded source failure")
    return result


def coverage_snapshot(record, pins, policy):
    """A case's listed packages after the module-path rewrites, with each gap in its listings.

    A listing's package errors in a module where the Arm1 control-conflict rule recorded them are no gap; an
    entry with a recorded source failure, and no gap, has the state `source_failure`.
    """
    modules = field(record, "modules", dict)
    expected = ["."] if record["layout"] == "root" else pins["folded_modules"]
    need(set(modules) == set(expected), "missing prerequisite: package listing module")
    carried = record.get("source_failures", [])
    recorded = {failure["module"] for failure in carried if failure["command"] == "listing"}
    packages, gaps = set(), []
    for module in expected:
        command = field(modules[module], "listing", dict)
        command_provenance(command, policy, record["tree"], pins["Pprime"])
        if command["exit"] != 0:
            gaps.append("failed package listing: " + module)
            continue
        listed = set()
        for line, fields in listing_lines(command["stdout"]):
            if len(fields) != 3 or not fields[0] or not fields[1] or (fields[2] and module not in recorded):
                gaps.append("package error or malformed listing: " + module + ": " + line)
                continue
            package = fields[0]
            for old, new in PREFIXES:
                if package == old or package.startswith(old + "/"):
                    package = new + package[len(old):]
                    break
            listed.add(package)
        if not listed:
            gaps.append("empty package listing: " + module)
        packages.update(listed)
    failures = gaps or [f"{failure['module']}: {failure['command']}: source failure at "
                        f"{', '.join(failure['positions'])} in conflicted path {failure['conflicted_path']}"
                        for failure in carried]
    return {"id": record["id"], "tree": record["tree"],
            "state": "unmeasured" if gaps else "source_failure" if carried else "measured",
            "packages": sorted(packages), "failures": failures}


def coverage_comparison(before, after):
    need(before["state"] in ("measured", "source_failure") and after["state"] == "measured",
         "missing prerequisite: failed package coverage listing: " + "; ".join(before["failures"] + after["failures"]))
    missing = sorted(set(before["packages"]) - set(after["packages"]))
    result = {"before": before["id"], "after": after["id"], "state": "UNMET" if missing else "met",
              "missing_from_root": missing, "root_only": sorted(set(after["packages"]) - set(before["packages"])),
              "failures": [after["id"] + ": folded-module package omitted from root: " + package for package in missing]}
    # An Arm1 that carries a recorded source failure satisfies no coverage check.
    if before["state"] == "source_failure":
        result["state"] = "source_failure"
        result["failures"].insert(0, f"{after['id']}: covered against {before['id']}, "
                                     "which carries a recorded source failure")
    return result


class Runner:
    def __init__(self, env):
        self.env = env
        self.records = []

    def run(self, argv, cwd, env=None, required=None, stdin=None, raw=False):
        """Run and record one command.

        The record keeps the decoded standard input, output and error; with raw, the call also
        returns the exact output bytes, which no record holds.
        """
        effective = self.env | (env or {})
        record = {"argv": [str(arg) for arg in argv], "cwd": str(cwd), "start": stamp(),
                  "env": {name: effective.get(name, "") for name in ENVIRONMENT}}
        if stdin is not None:
            record["stdin"] = stdin.decode("utf-8", "replace")
        started = time.monotonic()
        self.records.append(record)
        try:
            child = subprocess.run(record["argv"], cwd=cwd, env=effective, input=stdin, capture_output=True,
                                   check=False)
            output = child.stdout
            record.update(exit=child.returncode, stdout=output.decode("utf-8", "replace"),
                          stderr=child.stderr.decode("utf-8", "replace"))
        except OSError as error:
            record.update(exit=127, stdout="", stderr=str(error))
            raise Failure("missing prerequisite: tool " + str(argv[0]) + ": " + str(error)) from error
        finally:
            record.update(end=stamp(), seconds=round(time.monotonic() - started, 6))
        if required:
            need(record["exit"] == 0, "missing prerequisite: " + required + " (exit " + str(record["exit"]) + ")")
        return (record, output) if raw else record

    def git(self, cwd, *args, required="git source input", stdin=None, raw=False):
        return self.run(["git", "-c", "credential.helper=", "-c", "core.askPass=", "-c", "http.extraHeader=",
                         "-c", "core.hooksPath=/dev/null", "-C", str(cwd), *args], cwd,
                        required=required, stdin=stdin, raw=raw)

    def gitq(self, cwd, *args, required="git source input"):
        return self.git(cwd, *args, required=required)["stdout"].strip()


def tree_entries(runner, repo, tree):
    entries = {}
    for entry in runner.gitq(repo, "ls-tree", "-z", tree).split("\0"):
        if entry:
            metadata, path = entry.split("\t", 1)
            mode, kind, object_id = metadata.split()
            entries[path] = {"mode": mode, "kind": kind, "oid": object_id}
    return entries


def read_commits(runner, repo, commits, label):
    """Read each named commit's tree and parents through one `git cat-file --batch`.

    Each reply is `<id> <type> <size>`, then exactly size bytes and a newline, so the output is
    framed as bytes by the declared size, and a commit that is not read whole fails by name.
    Every `parent` header is kept in order, a duplicate included.
    """
    request = "".join(commit + "\n" for commit in commits).encode()
    _, output = runner.git(repo, "cat-file", "--batch", required=label + " batch read", stdin=request, raw=True)
    infos, offset = {}, 0
    for commit in commits:
        name = f"missing prerequisite: {label} {commit}"
        end = output.find(b"\n", offset)
        need(end >= 0, name + " is truncated")
        header = output[offset:end].split(b" ")
        need(header != [commit.encode(), b"missing"], name + " is missing")
        need(len(header) == 3 and header[0] == commit.encode() and header[2].isdigit(),
             name + " has an unreadable cat-file header")
        need(header[1] == b"commit", name + " is a " + header[1].decode("ascii", "replace") + ", not a commit")
        start = end + 1
        stop = start + int(header[2])
        need(output[stop:stop + 1] == b"\n", name + " is truncated")
        lines = output[start:stop].split(b"\n\n", 1)[0].decode("utf-8", "replace").split("\n")
        trees = [line[5:] for line in lines if line.startswith("tree ")]
        need(len(trees) == 1, name + " has no single tree header")
        infos[commit] = {"tree": trees[0], "parents": [line[7:] for line in lines if line.startswith("parent ")]}
        offset = stop + 1
    need(offset == len(output), "missing prerequisite: " + label + " batch read returned more than it was asked")
    return infos


def validate_index_tree(root, pprime_root):
    """Require P' root entries without .github, plus the manifest as the one new blob."""
    special = {".github", "manifest.json"}
    expected = {name: entry for name, entry in pprime_root.items()
                if name not in special}
    problems = []
    if ".github" in root:
        problems.append(".github kept")
    manifest = root.get("manifest.json")
    if manifest is None:
        problems.append("missing entry manifest.json")
    elif manifest["mode"] != "100644" or manifest["kind"] != "blob":
        problems.append(f"manifest.json is {manifest['mode']} {manifest['kind']}, not 100644 blob")
    problems.extend("missing entry " + name for name in sorted(set(expected) - set(root)))
    problems.extend("extra entry " + name for name in sorted(set(root) - set(expected) - special))
    problems.extend("changed entry " + name for name in sorted(set(root) & set(expected))
                    if root[name] != expected[name])
    need(not problems, "fixture index tree must be P' tree without .github plus manifest.json: " +
         "; ".join(problems))


def validate_index(commits, slots, classes, pins, chain, stages):
    """Check the stage chain's shape and each case's arm-specific Git ancestry.

    fixture_identity has already required F's exact parents before it read the stages, and each
    case's stage membership before it read the cases, so neither is checked again here.
    """
    published = [slots[label]["commit_sha"] for label in sorted(slots) if classes[label] == "run"]
    need(len(published) == len(set(published)) and
         not (set(published) & {pins["Pprime"], *chain}),
         "duplicate case commit in manifest")
    for index, stage in enumerate(reversed(chain)):
        stage_parents = stages[stage]["parents"]
        need(1 <= len(stage_parents) <= 25, stage + ": stage must have at most 25 parents")
        previous = pins["Pprime"] if index == 0 else chain[-index]
        need(stage_parents[0] == previous, stage + ": broken stage first-parent link")
        if index == 0:
            need(stage_parents == [pins["Pprime"]], "S0 must have only P' as parent")
        else:
            need(len(stage_parents) > 1, stage + ": stage introduces no run case")
    for label, slot in slots.items():
        if classes[label] != "run":
            continue
        commit = slot["commit_sha"]
        info = commits[commit]
        need(info["tree"] == slot["tree"], label + ": case tree differs from manifest")
        arm = slot["arm"]
        if arm == "H":
            need(commit == slot["head_commit"], label + ": H commit differs from pinned head")
        else:
            expected = ([pins["Pprime"]] if arm == "T(Pprime)" else
                        [slot["head_commit"]] if arm == "T(H)" else
                        [slot["head_commit"], pins["Pprime"]])
            need(info["parents"] == expected, label + ": wrong case-commit parents")
    for stage in chain:
        assigned = [slots[label]["commit_sha"] for label in sorted(slots)
                    if classes[label] == "run" and slots[label]["stage_commit"] == stage]
        need(stages[stage]["parents"][1:] == assigned,
             stage + ": missing, extra, duplicate or unordered stage case parent")


def fixture_identity(runner, checkout, scratch, pins, batch, evidence):
    head = runner.gitq(checkout, "rev-parse", "HEAD")
    tools_tree = runner.gitq(checkout, "rev-parse", "HEAD:tools", required="checkout HEAD:tools")
    ref = "refs/heads/" + pins["fixture_ref_prefix"] + tools_tree[:12]
    repo = scratch / "fixture.git"
    runner.run(["git", "init", "--bare", str(repo)], scratch, required="scratch bare repository")
    runner.git(repo, "fetch", "--depth=1", "--no-tags", pins["origin"], ref,
               required="fixture ref " + ref)
    fixture = runner.gitq(repo, "rev-parse", "FETCH_HEAD", required="fixture ref " + ref)
    raw = runner.git(repo, "show", fixture + ":manifest.json", required="manifest.json")["stdout"]
    (evidence / "manifest.json").write_text(raw, encoding="utf-8")
    manifest = json.loads(raw)
    slots, classes = validate_manifest(manifest, pins, tools_tree)
    chain = manifest["chain"]
    depth = len(chain) + 3
    runner.git(repo, "fetch", "--depth=" + str(depth), "--no-tags", pins["origin"], fixture,
               required="pinned fixture commit " + fixture)
    need(runner.gitq(repo, "rev-parse", "FETCH_HEAD") == fixture, "fixture commit changed between fetches")
    parents = read_commits(runner, repo, [fixture], "fixture commit")[fixture]["parents"]
    need(parents and parents[0] == pins["Pprime"],
         "wrong index parent: parent 1 must be P' " + pins["Pprime"])
    need(parents == [pins["Pprime"], chain[0]],
         "wrong index parents: F must have exactly [P', chain[0]]")
    tree = runner.gitq(repo, "rev-parse", pins["Pprime"] + "^{tree}", required="P' " + pins["Pprime"])
    need(tree == pins["Pprime_tree"], "P' tree differs from pin")
    root = tree_entries(runner, repo, fixture)
    pprime_root = tree_entries(runner, repo, tree)
    validate_index_tree(root, pprime_root)
    stage_root = {name: entry for name, entry in pprime_root.items() if name != ".github"}
    stages = read_commits(runner, repo, chain, "fixture stage")
    roots = {}  # A tree ID names one immutable tree, so each distinct stage tree is listed once.
    for stage in chain:
        stage_tree = stages[stage]["tree"]
        if stage_tree not in roots:
            roots[stage_tree] = tree_entries(runner, repo, stage_tree)
        need(roots[stage_tree] == stage_root,
             stage + ": fixture stage tree must be P' tree without .github and without manifest.json")
    run = [label for label in slots if classes[label] == "run"]
    for label in run:
        commit = slots[label]["commit_sha"]
        need(commit in stages[slots[label]["stage_commit"]]["parents"][1:],
             label + ": commit_sha is not a direct stage parent: " + commit)
    commits = read_commits(runner, repo, list(dict.fromkeys(slots[label]["commit_sha"] for label in run)),
                           "case commit")
    validate_index(commits, slots, classes, pins, chain, stages)
    checked = {label: {"commit_sha": slot["commit_sha"], "stage_commit": slot["stage_commit"],
                       **commits[slot["commit_sha"]]}
               for label, slot in slots.items() if classes[label] == "run"}
    identity = {"batch": batch, "checkout_head": head, "GITHUB_SHA": os.environ.get("GITHUB_SHA"),
                "run_id": os.environ.get("GITHUB_RUN_ID"), "attempt": os.environ.get("GITHUB_RUN_ATTEMPT"),
                "checkout_tools_tree": tools_tree, "fixture_ref": ref, "fixture_commit": fixture,
                "manifest_sha256": hashlib.sha256(raw.encode()).hexdigest(),
                "producer_commit": manifest["producer"]["commit"], "case_commits": checked,
                "pprime_tree": tree, "chain": chain, "stage_commits": stages, "fetch_depth": depth,
                "pins": pins, "started": stamp()}
    for name in ("GITHUB_SHA", "run_id", "attempt"):
        need(isinstance(identity[name], str) and identity[name], "missing prerequisite: provenance field " + name)
    need(identity["GITHUB_SHA"] == head, "execution head differs from GITHUB_SHA")
    save(evidence / "run.json", identity)
    return repo, slots, classes, identity


def toolchain(runner, scratch):
    for name in ("go", *NATIVE_TOOLS, "dpkg-query"):
        need(shutil.which(name, path=runner.env["PATH"]), "missing prerequisite: tool " + name)
    environment = runner.run(["go", "env", "-json"], scratch, required="Go toolchain acquisition")
    parsed = json.loads(environment["stdout"])
    for name in ("GOTOOLDIR", "GOVERSION", "GOOS", "GOARCH", "GOPATH", *COMPILER_POLICY):
        need(isinstance(field(parsed, name), str) and parsed[name], "missing prerequisite: go env " + name)
    binaries = {"go": Path(shutil.which("go", path=runner.env["PATH"])).resolve()}
    binaries.update({name: Path(parsed["GOTOOLDIR"]) / name for name in TOOLDIR_TOOLS})
    tools = {}
    for name, path in binaries.items():
        need(path.is_file(), "missing prerequisite: Go tool " + name)
        tools[name] = {"path": str(path), "sha256": digest(path)}
    for name in NATIVE_TOOLS:
        path = Path(shutil.which(name, path=runner.env["PATH"])).resolve()
        tools[name] = {"path": str(path), "sha256": digest(path),
                       "version": runner.run([str(path), "--version"], scratch, required="native tool " + name)}
    packages = runner.run(["dpkg-query", "-W", "gcc", "g++", "binutils", "libc6-dev"], scratch,
                          required="native toolchain package inventory")
    image = {}
    for name in IMAGE:
        need(os.environ.get(name), "missing prerequisite: provenance field " + name)
        image[name] = os.environ[name]
    policy = POLICY | {name: runner.env[name] for name in SCRATCH_PATHS}
    policy.update({name: parsed[name] for name in COMPILER_POLICY})
    runner.env.update(policy)
    return {"tools": tools, "go_environment": environment, "packages": packages, "image": image,
            "policy": policy}


class Cases:
    def __init__(self, runner, worktree, pins, toolchain_sha256):
        self.runner, self.worktree, self.pins = runner, worktree, pins
        self.toolchain_sha256 = toolchain_sha256
        self.files = []
        self.tree = None
        self.group = []

    def state(self):
        runner, work = self.runner, self.worktree
        state = {"HEAD": runner.gitq(work, "rev-parse", "HEAD"),
                 "tree": runner.gitq(work, "write-tree"),
                 "status": runner.git(work, "status", "--porcelain=v1", "--untracked-files=all")["stdout"],
                 "blobs": {}}
        for path in self.files:
            source = work / path
            if source.is_file():
                content = source.read_bytes()
                state["blobs"][path] = hashlib.sha1(b"blob " + str(len(content)).encode() + b"\0" + content).hexdigest()
            else:
                need(not source.exists(), "missing prerequisite: unreadable selected module/workspace file " + path)
                state["blobs"][path] = None
        return state

    def bracket(self, name, result, previous=None):
        current = self.state()
        result["brackets"][name] = current
        for command in self.group:
            command["before"], command["after"] = previous, current
        self.group = []
        identity_matches = current["HEAD"] == self.pins["Pprime"] and current["tree"] == self.tree
        if not identity_matches or not clean_worktree_status(current["status"]) or (
                previous is not None and current != previous):
            result["source_state_failure"] = {
                "bracket": name, "before": previous, "after": current,
                "diff": self.runner.git(self.worktree, "diff", "--binary", "--full-index", self.tree)["stdout"]}
            raise Failure("source-state mutation at bracket " + name)
        return current

    def command(self, argv, cwd, env, required=None):
        start = len(self.runner.records)
        try:
            return self.runner.run(argv, cwd, env, required=required)
        finally:
            self.group.extend(self.runner.records[start:])

    def inventory(self, unit, module, env, conflicted):
        """Run one module's dependency inventory, verification and package listing into unit.

        A failed inventory is a missing prerequisite, except in an Arm1 case, whose control's conflicted paths are
        given (None in every other case), where the control-conflict rule covers its errors: then
        `go mod download` runs, and the `go mod verify` after it, which every module runs, completes the proof of
        module acquisition.
        """
        cwd = self.worktree / module
        name = "module acquisition/dependency inventory: " + module
        inventory = unit["dependencies"] = self.command(
            ["go", "list", "-deps", "-test", "-f", DEPENDENCY_FORMAT, "./..."], cwd, env,
            name if conflicted is None else None)
        if inventory["exit"] != 0:
            need(control_conflict([inventory["stdout"], inventory["stderr"]], module, str(self.worktree), conflicted),
                 "missing prerequisite: " + name + " (exit " + str(inventory["exit"]) + ")")
            unit["download"] = self.command(["go", "mod", "download"], cwd, env,
                                            "module acquisition/download: " + module)
        unit["verify"] = self.command(["go", "mod", "verify"], cwd, env,
                                     "module acquisition/verification: " + module)
        unit["listing"] = self.command(
            ["go", "list", "-e", "-find", "-f", PACKAGE_FORMAT, "./..."], cwd, env,
            "package listing: " + module)

    def execute(self, slot, result, listings_only=False):
        runner, work = self.runner, self.worktree
        self.tree = slot["tree"]
        self.group = []
        runner.git(work, "read-tree", "--reset", "-u", self.tree)
        runner.git(work, "clean", "-ffdxq")
        layout = "original" if slot["arm"] in ("H", "Arm1", "Pprime-original") else "root"
        modules = self.pins["folded_modules"] if layout == "original" else ["."]
        selections = {}
        files = set()
        for module in modules:
            cwd = work / module
            need((cwd / "go.mod").is_file(), "missing prerequisite: module go.mod: " + module)
            files.update(str((cwd / name).relative_to(work)) for name in ("go.mod", "go.sum"))
            selected = None
            if module != "scripts/nats-census":
                for parent in (cwd, *cwd.parents):
                    if not parent.is_relative_to(work):
                        break
                    if (parent / "go.work").is_file():
                        selected = parent / "go.work"
                        break
            if selected:
                files.update(str(path.relative_to(work)) for path in (selected, selected.with_name("go.work.sum")))
            selections[module] = {"GOWORK": str(selected) if selected else "off"}
        self.files = sorted(files)
        result.update(id=slot["id"], tree=self.tree, layout=layout, worktree=str(work),
                      toolchain_sha256=self.toolchain_sha256, modules={}, brackets={})
        loaded = self.bracket("loaded", result)
        # An Arm1 case's control conflicts are where the control-conflict rule may cover a failed command.
        conflicted = set(slot["control_conflicts"]["conflicted_paths"]) if slot["arm"] == "Arm1" else None
        try:
            for module in modules:
                unit = result["modules"][module] = {"selection": selections[module]}
                env = selections[module]
                cwd = work / module
                unit["go_environment"] = self.command(["go", "env", "-json"], cwd, env,
                                                       "module/toolchain environment: " + module)
                go_env = json.loads(unit["go_environment"]["stdout"])
                need(field(go_env, "GOMOD", str) == str(cwd / "go.mod") and
                     field(go_env, "GOWORK", str) == env["GOWORK"],
                     "missing prerequisite: selected module/workspace differs: " + module)
                for name in ENVIRONMENT:
                    if name != "GOWORK":
                        # `go env` prints GOENV's settings-file path, which is empty when GOENV=off.
                        expected = "" if name == "GOENV" and runner.env[name] == "off" else runner.env[name]
                        need(field(go_env, name, str) == expected,
                             "missing prerequisite: effective Go policy differs: " + name)
                unit["selected_blobs"] = dict(loaded["blobs"])
                self.inventory(unit, module, env, conflicted)
        finally:
            before_build = self.bracket("before_build", result, loaded)
        if not listings_only:
            previous = before_build
            # go build writes a lone main package's executable into its module, which the brackets refuse; -o /dev/null discards it.
            for kind, argv, name in (("build", ["go", "build", "-o", "/dev/null", "./..."], "between_build_and_vet"),
                                     ("vet", ["go", "vet", "./..."], "after_vet")):
                try:
                    for module in modules:
                        result["modules"][module][kind] = self.command(argv, work / module, selections[module])
                finally:
                    previous = self.bracket(name, result, previous)
        if conflicted is not None:
            result["source_failures"] = source_failures(result, conflicted)
        result["state"] = "measured"


def result_summary(result):
    summary = {name: result[name] for name in ("id", "class", "state", "failure", "source_failures", "tree",
                                               "commands_file")
               if name in result}
    modules = result.get("modules", {})
    summary["exits"] = {
        module: {name: command["exit"] for name, command in unit.items()
                 if isinstance(command, dict) and "exit" in command}
        for module, unit in modules.items()}
    summary["aggregate"] = {}
    for kind in KINDS:
        commands = {module: unit[kind] for module, unit in modules.items() if kind in unit}
        if not commands:
            continue
        failures = sorted({command["exit"] for command in commands.values() if command["exit"] != 0})
        summary["aggregate"][kind] = {
            "exit": 0 if not failures else failures[0] if len(failures) == 1 else failures,
            "diagnostic_count": sum(
                len(normalized(command[stream], module, result["worktree"]))
                for module, command in commands.items() for stream in ("stdout", "stderr"))}
    return summary


def comparison_summary(comparison, commands_file):
    summary = {name: comparison[name] for name in ("before", "after", "state", "failures")}
    summary["commands_file"] = commands_file
    for kind in KINDS:
        unit = comparison[kind]
        summary[kind] = {name: value for name, value in unit.items()
                         if name not in ("new_diagnostic_lines", "missing_diagnostic_lines")}
        summary[kind]["new_diagnostic_count"] = len(unit["new_diagnostic_lines"])
        summary[kind]["missing_diagnostic_count"] = len(unit["missing_diagnostic_lines"])
    return summary


def coverage_summary(coverage, commands_file):
    summary = {name: coverage[name] for name in ("id", "tree", "state", "failures")}
    summary.update(commands_file=commands_file, package_count=len(coverage["packages"]))
    if "comparison" in coverage:
        comparison = coverage["comparison"]
        summary["comparison"] = {name: comparison[name] for name in ("before", "after", "state", "failures")}
        summary["comparison"].update(missing_package_count=len(comparison["missing_from_root"]),
                                     root_only_package_count=len(comparison["root_only"]))
    return summary


def memory_figures(cgroup_file="/proc/self/cgroup", cgroup_root="/sys/fs/cgroup"):
    """Read `memory.current` and `memory.peak` of the driver's own cgroup v2 directory.

    The directory is cgroup_root joined with the path of cgroup_file's `0::<path>` line. A figure
    that cannot be read is recorded as unreadable, with its path and error; when neither can be
    read, the run fails naming both.
    """
    record = {"cgroup_file": str(cgroup_file), "cgroup": None}
    directory = None
    try:
        lines = [line[3:] for line in Path(cgroup_file).read_text(encoding="utf-8").splitlines()
                 if line.startswith("0::")]
        if len(lines) == 1 and lines[0].startswith("/"):
            record["cgroup"] = lines[0]
            directory = Path(str(cgroup_root) + lines[0])
        else:
            problem = "no single cgroup v2 line 0::<path>"
    except (OSError, ValueError) as error:
        problem = f"{type(error).__name__}: {error}"
    for name in MEMORY_FIGURES:
        if directory is None:
            record[name] = {"path": str(cgroup_file), "unreadable": problem}
            continue
        path = directory / name
        try:
            text = path.read_text(encoding="ascii")
            if not re.fullmatch(r"[0-9]+\n?", text):
                raise ValueError("not an integer: " + repr(text))
            record[name] = {"path": str(path), "bytes": int(text)}
        except (OSError, ValueError) as error:
            record[name] = {"path": str(path), "unreadable": f"{type(error).__name__}: {error}"}
    if all("unreadable" in record[name] for name in MEMORY_FIGURES):
        raise Failure("missing prerequisite: memory figures: " + "; ".join(
            f"{name} unreadable at {record[name]['path']}: {record[name]['unreadable']}" for name in MEMORY_FIGURES))
    return record


def resources(runner, scratch):
    """The checkpoint after each case: `df -k` of the scratch and the driver's cgroup memory figures."""
    return {"df": runner.run(["df", "-k", str(scratch)], scratch, required="disk checkpoint"),
            "memory": memory_figures()}


def run_batch(checkout, scratch, pins, split_heads, batch, labels, evidence, runner,
              results, timings, comparisons, coverage):
    repo, slots, classes, identity = fixture_identity(runner, checkout, scratch, pins, batch, evidence)
    check_split_heads(split_heads, classes)
    chain = toolchain(runner, scratch)
    save(evidence / "toolchain.json", chain)
    chain_hash = digest(evidence / "toolchain.json")
    work = scratch / "worktree"
    runner.git(repo, "worktree", "add", "--detach", str(work), pins["Pprime"], required="P' detached worktree")
    save(evidence / "setup.json", runner.records)
    runner.records = []
    cases = Cases(runner, work, pins, chain_hash)
    failures = []
    result_summaries, comparison_summaries, coverage_summaries = {}, {}, {}
    for label in labels:
        original_reference = label == "pprime/original"
        slot = {"id": label, "arm": "Pprime-original", "tree": pins["Pprime_tree"]} if original_reference else slots[label]
        result = results[label] = {"id": label, "class": "run" if original_reference else classes[label], "state": "pending"}
        started = time.monotonic()
        start = stamp()
        failed = None
        try:
            if result["class"] == "run":
                cases.execute(slot, result, listings_only=original_reference)
                coverage[label] = coverage_snapshot(result, pins, chain["policy"])
                # Only an Arm1 case can carry a source failure, recorded under the control-conflict rule.
                need(coverage[label]["state"] in ("measured", "source_failure"), "missing prerequisite: " +
                     "; ".join(coverage[label]["failures"]))
                if slot["arm"] in ("T(H)", "Arm3", "T(Pprime)"):
                    baseline = "pprime/original" if slot["arm"] == "T(Pprime)" else f"{slot['pr']}/" + (
                        "H" if slot["arm"] == "T(H)" else "Arm1")
                    check = coverage_comparison(coverage[baseline], coverage[label])
                    coverage[label]["comparison"] = check
                    failures.extend(check["failures"])
                    if slot["arm"] != "T(Pprime)":
                        comparison = compare(results[baseline], result, pins, chain["policy"])
                        comparisons[label] = comparison
                        failures.extend(comparison["failures"])
                    else:
                        aggregate = snapshot(result, slot["tree"], pins, chain["policy"])
                        for kind in KINDS:
                            if aggregate[kind]["aggregate_exit"] != 0:
                                failures.append(label + ": transformed P' " + kind + " failed (no unchanged-failure pair)")
            else:
                result["state"] = "accounted"
        except BaseException as error:
            failed = error
            if isinstance(error, Failure):
                result.update(state="failed", failure=str(error))
            raise
        finally:
            result["commands_file"] = "cases/" + label.replace("/", "_").replace("(", "").replace(")", "") + ".json"
            save(evidence / result["commands_file"], {
                "case": result, "commands": runner.records,
                "coverage": coverage.get(label), "comparison": comparisons.get(label)})
            result_summaries[label] = result_summary(result)
            if label in comparisons:
                comparison_summaries[label] = comparison_summary(comparisons[label], result["commands_file"])
            if label in coverage:
                coverage_summaries[label] = coverage_summary(coverage[label], result["commands_file"])
            runner.records = []
            timing = timings[label] = {"start": start, "end": stamp(),
                                       "seconds": round(time.monotonic() - started, 6)}
            checkpoint = None
            try:
                timing["resources"] = resources(runner, scratch)
                runner.records = []
            except Failure as error:
                checkpoint = error
                timing["resources"] = {"failure": str(error)}
            save(evidence / "timings.json", timings)
            save(evidence / "results.json", result_summaries)
            save(evidence / "comparisons.json", comparison_summaries)
            save(evidence / "coverage.json", coverage_summaries)
            print(label + ": " + result["state"], flush=True)
            if checkpoint is not None:
                if failed is None:
                    raise checkpoint
                # A case that failed keeps its own failure first; the checkpoint's follows it.
                failed.add_note(str(checkpoint))
    accounted = [label for label in labels if results[label]["state"] in ("measured", "accounted")]
    complete = accounted == labels
    need(complete, f"incomplete batch {batch}: every slot of the batch must be accounted for exactly once")
    return {"batch": batch, "batch_slots": labels, "complete": complete, "pass": not failures,
            "slots": len(labels), "accounted_slots": len(accounted), "failures": failures,
            "fixture_commit": identity["fixture_commit"], "finished": stamp()}


def main(argv):
    evidence = None
    runner = None
    results, timings, comparisons, coverage = {}, {}, {}, {}
    verdict = {"complete": False, "pass": False, "failures": []}
    try:
        helper = Path(__file__).resolve()
        checkout = helper.parents[3]
        pins = json.loads(helper.with_name("carry-root-replay.pins.json").read_text())
        for name in PIN_FIELDS:
            field(pins, name)
        plan = json.loads(helper.with_name("carry-root-replay.batches.json").read_text())
        split_heads = field(plan, "split_heads", list)
        known = batch_table(pins, split_heads)
        if len(argv) != 1 or argv[0] not in known:
            given = ("no batch name" if not argv else f"{len(argv)} arguments" if len(argv) > 1 else
                     "unknown batch " + repr(argv[0]))
            print(f"carry-root-replay: {given}; give exactly one batch name of: {', '.join(known)}",
                  file=sys.stderr)
            return 2
        batch = argv[0]
        verdict = {"batch": batch, "batch_slots": known[batch]} | verdict
        origin = urlsplit(pins["origin"])
        need(origin.scheme in ("https", "file") and not origin.username and not origin.password and
             not origin.query and not origin.fragment, "origin must be an anonymous https or file URL")
        temporary_root = os.environ.get("RUNNER_TEMP") or os.environ.get("TMPDIR")
        need(temporary_root and Path(temporary_root).is_dir(), "missing prerequisite: RUNNER_TEMP or TMPDIR")
        destination = os.environ.get(pins["evidence_variable"])
        need(destination, "missing prerequisite: " + pins["evidence_variable"])
        destination = Path(destination).resolve()
        destination.mkdir(parents=True, exist_ok=True)
        need(not (destination / "verdict.json").exists(), "evidence directory already holds a replay verdict")
        evidence = destination
        for name, value in (("run.json", {}), ("toolchain.json", {}), ("results.json", results),
                            ("timings.json", timings), ("comparisons.json", comparisons), ("coverage.json", coverage)):
            save(evidence / name, value)
        save(evidence / "verdict.json", verdict)
        with tempfile.TemporaryDirectory(prefix="carry-root-replay-", dir=temporary_root) as directory:
            scratch = Path(directory)
            for name in ("home", "tmp", "gocache", "gomodcache", "gopath"):
                (scratch / name).mkdir()
            env = {"PATH": os.environ.get("PATH", os.defpath), "HOME": str(scratch / "home"),
                   "TMPDIR": str(scratch / "tmp"), "LANG": "C.UTF-8", "TZ": "UTC",
                   "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1", "GIT_TERMINAL_PROMPT": "0",
                   "GIT_ASKPASS": "", "GOCACHE": str(scratch / "gocache"),
                   "GOMODCACHE": str(scratch / "gomodcache"), "GOPATH": str(scratch / "gopath")} | POLICY
            runner = Runner(env)
            verdict = run_batch(checkout, scratch, pins, split_heads, batch, known[batch], evidence, runner,
                                results, timings, comparisons, coverage)
    except (Failure, OSError, ValueError, KeyError, TypeError) as error:
        verdict["failures"].append(str(error) if isinstance(error, Failure) else "missing prerequisite: unreadable input/record: " + str(error))
        # A checkpoint that failed after a failed case is a note on that case's failure.
        verdict["failures"].extend(getattr(error, "__notes__", ()))
    try:
        if evidence:
            if runner and runner.records:
                save(evidence / "last-commands.json", runner.records)
            save(evidence / "verdict.json", verdict)
    except OSError as error:
        print("carry-root-replay: missing prerequisite: evidence write: " + str(error), file=sys.stderr)
        return 1
    for failure in verdict["failures"]:
        print("carry-root-replay: " + failure, file=sys.stderr)
    print("carry-root-replay: " + ("PASS" if verdict["pass"] and verdict["complete"] else "FAIL"), flush=True)
    return 0 if verdict["pass"] and verdict["complete"] else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
