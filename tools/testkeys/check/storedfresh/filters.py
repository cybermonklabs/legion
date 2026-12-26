#!/usr/bin/env python3
"""The tests each public Bazel target of the window declares it runs, as its own filters.

The expected tests of a program in a build variant are not everything the tagged test binary
lists: they are what the targets that use that variant run, after the filters those targets
declare (the Verification document: "in each build variant that a target uses"; the inventory of
tools/inventory, "The expected tests of a Go target are the names that `-test.list` gives for its
unchanged test binary ... mapped to the arguments, tags and shards of the public target"). This
writes one row a label, and compare.py takes each row's expected top-level tests by applying them
to the names that commit's own test binary listed.

Every filter here is one a target declares, read at the commit itself; none is read from what a
run happened to execute.

  a Go target        the `-test.run` and `-test.skip` of its `<label>_inner` go_test_binary rule,
                     from that commit's own `bazel query --output=streamed_jsonproto`. The macros
                     give the public target and its inner the same arguments (bazel/go/defs.bzl,
                     and the fixtures of bazel/go/go-name-lists.test.sh).
  forced_order_*     `^TestForcedOrder[A-Za-z0-9_]*$`: forced-order-run.sh lists its cases with
                     `-test.list '^TestForcedOrder'` and keeps the names that awk pattern holds.
  lastseqfault_*     `^TestLastSeqFault`: each slice target runs `forced-order.sh -tests
                     <case>/<trial>`, whose top-level pattern is the case, and every case of
                     lastseqfault_tests is a TestLastSeqFault… test of the package.
  dispatch_build_test with `test = X`  `^X$`: "run the one top-level test of this name".
  dispatch_build_test with `tag = T`   the tests of the package's _test.go files that `//go:build
                     T` alone constrains, which is what //tools/tagged-tests prints at test time;
                     they are read here from the commit's own files and written out by name.
  with_tools_test of issue_create      the test its first argument names.

A label this cannot answer for is written with an empty filter and the reason, and compare.py
reports the rows that use it as incomplete rather than guessing a list.

Usage: filters.py <lists dir with <commit>/gotests.jsonl> <labels dir> <repo> <out dir> <commit>...
"""
import json
import os
import re
import subprocess
import sys

FORCED_ORDER = r"^TestForcedOrder[A-Za-z0-9_]*$"
LASTSEQFAULT = r"^TestLastSeqFault"
NAMED_ARG = {
    "//packages/envoy/cmd/dispatch:issue_create_receiver_test": "TestIssueCreateReceiverLive",
    "//packages/envoy/cmd/dispatch:issue_create_clients_test": "TestIssueCreateClientsLive",
    "//packages/envoy/cmd/dispatch:dispatch_basebuild_test": "TestNoReadReachesTheDecisionsDocument",
}
TAGGED = {
    "//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test": "twobuild",
    "//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test": "twobuild",
}
BUILD_TAG = re.compile(r"^//go:build\s+(.+)$", re.M)
TEST_FUNC = re.compile(r"^func ((?:Test|Fuzz|Example)[A-Za-z0-9_]*)\s*\(", re.M)


def flag_value(args, flag):
    for index, arg in enumerate(args):
        if arg == flag and index + 1 < len(args):
            return args[index + 1]
        if arg.startswith(flag + "="):
            return arg[len(flag) + 1:]
    return None


def attr(rule, name):
    for a in rule.get("attribute", []):
        if a["name"] == name:
            return a.get("stringListValue") or a.get("stringValue")
    return None


_files = {}


def test_files(repo, commit, package):
    """filename -> content for the _test.go files of a package, read with one `git cat-file
    --batch`: a tag's tests are asked for once a label, and a package holds dozens of files."""
    if (commit, package) in _files:
        return _files[commit, package]
    answer = None
    listing = subprocess.run(["git", "-C", repo, "ls-tree", "--name-only", "%s:%s" % (commit, package)],
                             capture_output=True, text=True)
    if listing.returncode == 0:
        names = [p for p in listing.stdout.split() if p.endswith("_test.go")]
        # In bytes: `cat-file --batch` gives each blob's size in bytes, and files of this
        # repository hold characters that are more than one byte. Slicing a decoded string by a
        # byte count moves every later blob of the answer along, and the tests of a tag are then
        # read out of the wrong file. A control against an independent reading caught that.
        batch = subprocess.run(["git", "-C", repo, "cat-file", "--batch"], capture_output=True,
                               input="".join("%s:%s/%s\n" % (commit, package, n) for n in names).encode())
        if batch.returncode == 0:
            answer, rest = {}, batch.stdout
            for name in names:
                header, _, rest = rest.partition(b"\n")
                parts = header.split()
                if len(parts) != 3 or parts[1] != b"blob":
                    answer = None
                    break
                size = int(parts[2])
                answer[name] = rest[:size].decode("utf-8", "replace")
                rest = rest[size + 1:]
    _files[commit, package] = answer
    return answer


def tagged_names(repo, commit, package, tag):
    """The tests of the package's _test.go files that `//go:build <tag>` alone constrains, which is
    what //tools/tagged-tests names when the test runs (tools/tagged-tests/tagged.go)."""
    files = test_files(repo, commit, package)
    if files is None:
        return None
    names = []
    for text in files.values():
        constraint = BUILD_TAG.search(text)
        if not constraint or constraint.group(1).strip() != tag:
            continue
        names.extend(n for n in TEST_FUNC.findall(text) if n != "TestMain")
    return sorted(set(names))


def main():
    if len(sys.argv) < 6:
        sys.exit(__doc__)
    lists, labels_dir, repo, out = sys.argv[1:5]
    commits = sys.argv[5:]
    os.makedirs(out, exist_ok=True)
    for commit in commits:
        rules = {}
        with open(os.path.join(lists, commit, "gotests.jsonl")) as f:
            for line in f:
                if line.strip():
                    rule = json.loads(line)["rule"]
                    rules[rule["name"]] = rule
        if not rules:
            sys.exit("UNKNOWN: %s has no rule in its query answer, so this wrote no filter" % commit)
        wanted = set()
        with open(os.path.join(labels_dir, "%s.labels.tsv" % commit)) as f:
            for line in f:
                parts = line.rstrip("\n").split("\t")
                if len(parts) >= 3:
                    wanted.update(parts[2].split())
        rows, unanswered = [], []
        for label in sorted(wanted):
            package, name = label[2:].split(":")
            run, skip, why = "", "", ""
            inner = rules.get(label + "_inner")
            if label in NAMED_ARG:
                run = "^%s$" % NAMED_ARG[label]
            elif label in TAGGED or (inner is not None and attr(inner, "generator_function") == "go_tagged_test"):
                # go_tagged_test, and dispatch_build_test with `tag`, "run only the tests in the
                # package's files constrained by `//go:build <tag>` alone, which
                # //tools/tagged-tests names when the test runs" (bazel/go/defs.bzl). A plain
                # go_test with gotags is no tagged wrapper: it runs its whole binary, so its own
                # args decide (realhub_test, gotags natslive, runs every test it lists).
                tag = TAGGED[label] if label in TAGGED else attr(inner, "gotags")[0]
                names = tagged_names(repo, commit, package, tag)
                if names:
                    run = "^(%s)$" % "|".join(names)
                else:
                    why = "no _test.go file of %s is constrained by //go:build %s alone" % (package, tag)
            elif inner is not None:
                args = attr(inner, "args")
                if args is None:
                    # go_test keeps the args off the inner for a sharded target and for
                    # shared_inner (bazel/go/defs.bzl, keep_inner_args), so the public target's
                    # own -test.run is not in this answer, which holds the inner rules alone.
                    # 28 targets of packages/envoy declare `shards`, and `name` runs shard 1 of
                    # them; what each shard runs is a place in the binary's list, not a pattern.
                    why = ("its inner keeps no args: the target is sharded or shares its binary, "
                           "and the query answer of this commit holds no public rule")
                else:
                    run = flag_value(args, "-test.run") or ""
                    skip = flag_value(args, "-test.skip") or ""
            elif name.startswith("forced_order_"):
                run = FORCED_ORDER
            elif name.startswith("lastseqfault_"):
                run = LASTSEQFAULT
            else:
                why = "no inner go_test_binary rule at this commit and no declared filter of its own"
            if not run and not why:
                run = ".*"  # a target with no -test.run runs every test of its binary
            if why:
                unanswered.append((label, why))
            rows.append((label, run, skip, why))
        with open(os.path.join(out, "%s.filters.tsv" % commit), "w") as f:
            for row in rows:
                f.write("\t".join(row) + "\n")
        narrowed = sum(1 for _, run, _, why in rows if not why and run != ".*")
        print("%s: %d label(s), %d with a filter of their own, %d unanswered"
              % (commit[:12], len(rows), narrowed, len(unanswered)))
        for label, why in unanswered:
            print("    no filter: %s: %s" % (label, why))


main()
