#!/usr/bin/env python3
"""The executed reference of one commit, from what the run's own events and reports say, into one
file per test program.

    refmap.py --observations <file> --labels <labels.tsv> --tree <unpacked artifacts>
              --commit <sha> --workdir <dir> --kind go|script

`tools/inventory`'s `observe` reads the build event file of the run and the report of each test
action, and gives, for each target, its status, whether a cache served it, how many runs it had
and the result of each test the binary itself reported, each tied to the attempt that produced it.
This maps that answer onto the programs of the window: a row of the label list names the targets
that run one program in one variant at this commit, so the program's reference is the union of
what those targets' own binaries reported.

Two kinds of row, because two kinds of target:

  go      one target runs one program, so every test the target reported is that program's.
  script  one target runs several programs (`forced_order_linked_test` runs five, over eight
          shards), and a rules_go report of such a target holds one case, the target itself. The
          names are in the target's own `test.log`, which
          `packages/envoy/scripts/forced-order-run.sh` wrote through `test2json -t -p <import
          path>`, so each event carries the import path of the package it belongs to. This keeps
          the events of the row's own import path and no other. It is the one reader kept by hand,
          because `bazel/casecap` identifies no Go variant of a script target and the inventory
          therefore ties none of those names to a program.

A row whose targets the run did not all report is `missing`: compare.py reports the program as
incomplete and names what had no log, rather than judging it against a part of its reference.
"""

import argparse
import json
import os
import pathlib
import re
import subprocess
import sys

LABEL = re.compile(r"^(//[^\s:]*:[^\s:]+): ")
# How reference.sh words a target the Job's own platform cannot build, read from the rule graph.
FOREIGN = "on this pod: @platforms//"
TERMINATOR = re.compile(r"^(?:ok|FAIL)\s+(\S+)")


def slug(program):
    return program.removeprefix("./").replace("/", "_")


def rows_of(path):
    """The rows of a label list: program, variant, targets, import path, kind."""
    rows = []
    with open(path) as handle:
        for line in handle:
            if not line.strip() or line.startswith("#"):
                continue
            parts = (line.rstrip("\n").split("\t") + ["", "", "", "", ""])[:5]
            rows.append((parts[0], parts[1], parts[2].split(), parts[3], parts[4] or "go"))
    return rows


def events_of(lines, want):
    """The test2json events of `want`, where the log is already test2json events."""
    kept = []
    for line in lines:
        if not line.startswith("{"):
            continue
        try:
            event = json.loads(line)
        except ValueError:
            continue
        if isinstance(event, dict) and "Action" in event and event.get("Package") == want:
            kept.append(line)
    return kept


def text_of(lines, want):
    """The blocks of `want`, where the log is the output text forced-order-run.sh prints: one
    block a test case, each ended by the `ok <import path>` or `FAIL <import path>` line the
    script writes after it."""
    kept, block = [], []
    for line in lines:
        block.append(line)
        match = TERMINATOR.match(line)
        if match:
            if match.group(1) == want:
                kept.extend(block)
            block = []
    return kept


def script_events(logs, want):
    """The events of one program out of the logs of one script target, or None where the log
    cannot be read as either shape."""
    lines = []
    for path in logs:
        try:
            lines.extend(pathlib.Path(path).read_text(errors="replace").splitlines())
        except OSError as error:
            return None, "cannot read %s: %s" % (path, error)
    if any(line.startswith("{") and '"Action"' in line for line in lines):
        return events_of(lines, want), None
    kept = text_of(lines, want)
    if not kept:
        return [], None
    run = subprocess.run(["go", "tool", "test2json", "-t", "-p", want],
                         input="\n".join(kept) + "\n", capture_output=True, text=True)
    if run.returncode != 0:
        return None, "test2json exited %d: %s" % (run.returncode, run.stderr[:200])
    return run.stdout.splitlines(), None


def logs_of(tree, label):
    """Every test.log the run left for a target: its own, and one for each shard or repeat."""
    package, _, name = label.removeprefix("//").partition(":")
    root = pathlib.Path(tree) / "ordinary" / "testlogs" / package / name
    return sorted(str(path) for path in root.rglob("test.log")) if root.is_dir() else []


def cases_of(tree, label):
    """([(test, result)], why there is none) of a target whose report Bazel wrote, from the record
    that this repository's Go test wrapper keeps beside it. The wrapper writes one line a top-level
    test from the binary's own test2json events and ends the record with `complete` only where it
    read the whole stream (patches/rules_go-case-cap.patch), so a record without that line, or with
    a line this cannot read, answers nothing."""
    package, _, name = label.removeprefix("//").partition(":")
    root = pathlib.Path(tree) / "ordinary" / "testlogs" / package / name
    cases = []
    for path in sorted(root.rglob("test.outputs/casecap/*.jsonl")):
        try:
            lines = [json.loads(line) for line in path.read_text().splitlines()]
            if not lines or lines[-1] != {"complete": True}:
                return [], "%s: %s is not a whole record" % (label, path.name)
            cases += [(line["case"], line["status"]) for line in lines[:-1]]
        except (OSError, ValueError, KeyError, TypeError) as error:
            return [], "%s: cannot read %s: %r" % (label, path.name, error)
    return cases, None


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--observations", required=True)
    parser.add_argument("--labels", required=True)
    parser.add_argument("--tree", required=True)
    parser.add_argument("--commit", required=True)
    parser.add_argument("--workdir", required=True)
    parser.add_argument("--kind", required=True, choices=("go", "script"))
    args = parser.parse_args(argv)

    document = json.loads(pathlib.Path(args.observations).read_text())
    seen = {target["label"]: target for target in document["targets"]}
    # An unknown item starts with the label it is about, which holds a colon of its own. One that
    # starts with no label is about the run, and then nothing of the run is a whole reference.
    unknown_of, of_run = {}, []
    for line in document["unknown"]:
        about = LABEL.match(line)
        if about:
            unknown_of.setdefault(about.group(1), []).append(line)
        else:
            of_run.append(line)
    if document.get("role") != "reference":
        print("refmap.py: these observations call themselves %r, not a reference"
              % document.get("role"), file=sys.stderr)
        return 2
    if document.get("commit") != args.commit:
        print("refmap.py: these observations are of %r, not of %s"
              % (document.get("commit"), args.commit), file=sys.stderr)
        return 2

    out_dir = os.path.join(args.workdir, "inventory", args.commit)
    os.makedirs(out_dir, exist_ok=True)
    rows = [row for row in rows_of(args.labels) if row[4] == args.kind]
    incomplete = untouched = 0
    for program, variant, labels, import_path, _ in rows:
        base = os.path.join(out_dir, "%s.%s" % (slug(program), variant))
        events, froms, missing = [], [], list(of_run)
        if not labels:
            # No target of this commit runs this program, so this run says nothing about it and
            # writes nothing: `gotestref.sh` answers the two programs of the window that no test
            # target runs, into these same files, and a `missing` written here would take its
            # events away. A program nothing answers has no .run.jsonl at all, which compare.py
            # reports as no executed reference run.
            print("%s %s: %s %s is of no target here, so this leaves it to another reader"
                  % (args.commit, args.kind, program, variant), file=sys.stderr)
            untouched += 1
            continue
        if args.kind == "script" and not import_path:
            missing.append("no import path, so no name of these logs can be tied to this program")
            labels = []
        for label in labels:
            target = seen.get(label)
            foreign = [line for line in unknown_of.get(label, []) if FOREIGN in line]
            if target is None and foreign and any(other in seen for other in labels):
                # Another target of the same program and variant ran. This one stays named, and
                # compare.py still expects every test its filter declares, so a test that only it
                # runs leaves the row incomplete there.
                froms.append("%s\tNOT RUN: %s" % (label, foreign[0]))
                continue
            if target is None:
                missing.append("%s: the run's events name no result of it" % label)
                continue
            if target.get("cached"):
                missing.append("%s: a cache served its result, so it is no executed reference" % label)
                continue
            if label in unknown_of:
                missing.extend(unknown_of[label])
                continue
            if args.kind == "go" and [test["name"] for test in target["tests"]] == [label[2:].replace(":", "/")]:
                # Bazel wrote this report: its one case is the target, and no test of the binary.
                cases, error = cases_of(args.tree, label)
                if error:
                    missing.append(error)
                    continue
                if cases:
                    froms.append("%s\t%d test(s) of the wrapper's own record" % (label, len(cases)))
                    events += [json.dumps({"Action": result, "Test": name}) for name, result in cases]
                    continue
            if args.kind == "go":
                froms.append("%s\t%d test(s) of its report" % (label, len(target["tests"])))
                for test in target["tests"]:
                    events.append(json.dumps({"Action": test["result"], "Test": test["name"]}))
                continue
            logs = logs_of(args.tree, label)
            if not logs:
                missing.append("%s: the run left no test.log" % label)
                continue
            kept, error = script_events(logs, import_path)
            if error is not None:
                missing.append("%s: %s" % (label, error))
                continue
            froms.append("%s\t%s" % (label, " ".join(logs)))
            events.extend(kept)
        with open(base + ".run.jsonl", "w") as handle:
            handle.write("".join(line + "\n" for line in events))
        with open(base + ".run.from", "w") as handle:
            handle.write("".join(line + "\n" for line in froms))
        with open(base + ".runfrom", "w") as handle:
            handle.write(args.commit + "\n")
        if missing:
            incomplete += 1
            with open(base + ".run.status", "w") as handle:
                handle.write("missing\n")
            with open(base + ".run.err", "w") as handle:
                handle.write("no complete reference at %s: %s\n" % (args.commit, "; ".join(missing)))
        else:
            with open(base + ".run.status", "w") as handle:
                handle.write("0\n")
    print("%s %s: %d row(s), %d without a complete reference, %d left to another reader"
          % (args.commit, args.kind, len(rows), incomplete, untouched))
    return 1 if incomplete else 0


if __name__ == "__main__":
    sys.exit(main())
