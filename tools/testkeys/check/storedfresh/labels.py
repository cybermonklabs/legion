#!/usr/bin/env python3
"""The public test targets of each commit of the window, and the tests each one declares it runs.

Writes, for each commit, from that commit's own rule graph (rulegraph.sh):

  <labels out>/<commit>.labels.tsv   <./package dir>	<variant>	<label>[ <label>…]	<import path>	go|script
  <filters out>/<commit>.filters.tsv <label>	<-test.run>	<-test.skip>	<why it has none>

The expected tests of a program in a build variant are not everything its tagged test binary
lists: they are what the targets that use that variant run, after the filters those targets
declare (the Verification document: "in each build variant that a target uses"; the inventory of
tools/inventory: "the names that `-test.list` gives for its unchanged test binary … mapped to the
arguments, tags and shards of the public target"). compare.py applies these rows to the names the
commit's own binary listed.

Every answer here is the public target's own, read from the rule graph of the commit by the
repository's own reader: bazel_patterns.RuleGraph and go_name_lists.go_tests, which give each
public test target as the inner Go test it runs (its package, race and build tags) with the
arguments it passes that inner. The earlier reading, of the `<label>_inner` rules alone, could not
see three things, and all three are here:

  * the args of a sharded target and of one with shared_inner, which the Go macros keep off the
    inner (bazel/go/defs.bzl, keep_inner_args);
  * `<name>_shard_2`…`<name>_shard_N`, each a test target of its own that runs the places of the
    binary's list that fall to its shard, so that only the union over the shards is the whole
    list;
  * a shared part (go_test_part with shared), which has no inner of its own and so was in no list.

Two filters are not in a target's arguments, and are read from what the target runs:

  forced_order_*  `^TestForcedOrder[A-Za-z0-9_]*$`: packages/envoy/scripts/forced-order-run.sh
                  lists its cases with `-test.list '^TestForcedOrder'` and keeps the names that
                  awk pattern holds.
  lastseqfault_*  `^TestLastSeqFault`: each slice target runs `forced-order.sh -tests
                  <case>/<trial>`, whose top-level pattern is the case, and every case of
                  lastseqfault_tests is a TestLastSeqFault… test of the package.

A `--tagged` wrapper runs the tests of the package's _test.go files that `//go:build <tag>` alone
constrains, which //tools/tagged-tests names at test time; they are read here from the commit's
own files and written out by name.

A label this cannot answer for is written with an empty filter and the reason, and compare.py
reports every row that uses it as incomplete rather than guessing a list.

A row of programs.tsv that no target of a commit runs is not of that commit: a variant that no
target built there, or a program the tree does not hold. Such a row is left out of that commit's
label list, with its reason in this program's output, and compare.py reports it as a row that is
not of the commit rather than as one without evidence.

Usage: labels.py <rules dir> <repo> <programs.tsv> <labels out> <filters out> <commit>...
"""
import collections
import gzip
import json
import os
import re
import subprocess
import sys

FORCED_ORDER = r"^TestForcedOrder[A-Za-z0-9_]*$"
LASTSEQFAULT = r"^TestLastSeqFault"
BUILD_TAG = re.compile(r"^//go:build\s+(.+)$", re.M)
TEST_FUNC = re.compile(r"^func ((?:Test|Fuzz|Example)[A-Za-z0-9_]*)\s*\(", re.M)
# A word of a target's args that names a file of the build, `$(rootpath //a/b:c)`.
ROOTPATH = re.compile(r"^\$\((?:root|rlocation)path\s+(\S+?)\)$")
# The options the Go test wrapper reads before the inner it runs, and how many words each takes
# (bazel/go/defs.bzl, bazel/go/wrapper.sh): the tag of --tagged is the second of its three.
WRAPPER_OPTIONS = {"--shard": 2, "--tagged": 3, "--check": 1, "--wrapper": 1}
LAUNCHERS = ("wrapper.sh", "with-tools.sh")
# A top-level test name, which a with_tools_test of issue_create gives as its first argument.
TEST_NAME = re.compile(r"(?:Test|Fuzz|Example)[A-Za-z0-9_]*")
# The rule classes of a public test target. An inner Go test is tagged ci-inner and is no target
# of its own; the `_run` and `_service` parts of a service test are of other classes
# (go_test_binary, service_test_binary, sh_binary), which this leaves out.
PUBLIC_KINDS = ("go_test", "sh_test", "service_test", "timed_service_test")


def kind_of(graph, label):
    """`go` where the target runs its test binary through the Go wrapper, which passes its
    arguments on, so the reference Job can give it `--test-arg -test.v`; `script` where it runs a
    script that reads its own positional arguments (with_tools_test, dispatch_build_test), which
    ends with usage on a `-*` it does not know.

    The words before the inner decide: a timed service's deadline, the `$(rootpath …)` of a
    service, of bazel/go/wrapper.sh or of bazel/tools/with-tools.sh, and the wrapper's own
    options. Anything else is the script's. Over the ten commits of this window the rule gives
    every one of the 6,562 label rows the kind the earlier list held."""
    if label not in graph.rules:
        return None
    args = list(graph.values(label, "args"))
    index = 0
    while index < len(args):
        word = args[index]
        named = ROOTPATH.match(word)
        if named and named.group(1).endswith("_inner"):
            return "go"
        if index == 0 and word.isdigit():
            index += 1
        elif named and (named.group(1).endswith("_service") or named.group(1).endswith(LAUNCHERS)):
            index += 1
        elif word in WRAPPER_OPTIONS:
            index += 1 + WRAPPER_OPTIONS[word]
        else:
            return "script"
    return "script"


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


_modules = {}


def import_path_of(repo, commit, directory):
    """The Go import path of a directory of the commit: the module path of the go.mod nearest above
    it and the rest of the path. A go_test_binary of a main package embeds no library, so no rule
    of the graph carries its import path, and scriptref.py ties a name to its own program by it."""
    parts = directory.lstrip("./").split("/")
    for depth in range(len(parts), 0, -1):
        package = "/".join(parts[:depth])
        if (commit, package) not in _modules:
            shown = subprocess.run(["git", "-C", repo, "show", "%s:%s/go.mod" % (commit, package)],
                                   capture_output=True, text=True)
            module = ""
            if shown.returncode == 0:
                for line in shown.stdout.splitlines():
                    if line.startswith("module "):
                        module = line.split(None, 1)[1].strip()
                        break
            _modules[commit, package] = module
        if _modules[commit, package]:
            rest = "/".join(parts[depth:])
            return _modules[commit, package] + "/" + rest if rest else _modules[commit, package]
    return ""


def variant_of(race, tags):
    """The build variant as programs.tsv and run.sh spell it."""
    joined = ",".join(sorted(set(tags)))
    if race:
        return "race+tags:" + joined if joined else "race"
    return "tags:" + joined if joined else "plain"


def rule_lines(path):
    opener = gzip.open if path.endswith(".gz") else open
    with opener(path, "rt") as answer:
        return [line for line in answer if line.strip()]


def filter_of(graph, repo, commit, label, test):
    """(-test.run, -test.skip, why it has none) for one public target.

    `test` is what go_name_lists.go_tests read: the arguments the target passes its inner, and the
    tag of a --tagged wrapper. Where that reader has no answer for a target, which it has not for
    one whose binaries a rig holds (forced_order, lastseqfault), the target's own args are read
    instead. A target with neither a pattern of its own nor a tag runs every test of its binary, as
    `go test` does with no -test.run. The flags are read by the repository's own reader of a test's
    args at the commit (bazel_patterns.flag_value, which bazel/casecap's go_request reads a
    target's -test.run and -test.skip with): the last assignment wins, as go test takes it, and
    Bazel's `$$` is one `$`."""
    import bazel_patterns

    args = list(test.args) if test is not None else list(graph.values(label, "args"))
    run = bazel_patterns.flag_value(args, "-test.run") or ""
    skip = bazel_patterns.flag_value(args, "-test.skip") or ""
    name = label.partition(":")[2]
    if test is not None and test.tag:
        tagged = tagged_names(repo, commit, test.package, test.tag)
        if tagged is None:
            return "", "", "the _test.go files of %s at this commit cannot be read" % test.package
        if run:
            # The wrapper runs the tag's tests, and the target's own -test.run narrows them.
            tagged = [n for n in tagged if re.search(run, n)]
        if not tagged:
            return "", "", ("no _test.go file of %s is constrained by //go:build %s alone%s"
                            % (test.package, test.tag, " that its -test.run takes" if run else ""))
        return "^(%s)$" % "|".join(tagged), skip, ""
    if run:
        return run, skip, ""
    # A with_tools_test of issue_create names the one test it runs as its first argument, which
    # the wrapper hands the binary (bazel/tools/defs.bzl, and go_tests, which reads `--test X` the
    # same way): "run the one top-level test of this name".
    if args and TEST_NAME.fullmatch(args[0]):
        return "^%s$" % args[0], skip, ""
    if name.startswith("forced_order_"):
        return FORCED_ORDER, skip, ""
    if name.startswith("lastseqfault_"):
        return LASTSEQFAULT, skip, ""
    if kind_of(graph, label) == "script":
        return "", "", ("a script target with no -test.run of its own: what it runs is in the "
                        "script's own words, which this does not read")
    return ".*", skip, ""


def main():
    if len(sys.argv) < 7:
        sys.exit(__doc__)
    rules_dir, repo, programs_file, labels_out, filters_out = sys.argv[1:6]
    commits = sys.argv[6:]
    sys.path[:0] = [os.path.join(repo, "bazel"), os.path.join(repo, "bazel", "go")]
    import bazel_patterns
    import go_name_lists as names_of

    programs = [line.rstrip("\n").split("\t") for line in open(programs_file) if line.strip() and not line.startswith("#")]
    os.makedirs(labels_out, exist_ok=True)
    os.makedirs(filters_out, exist_ok=True)
    trouble = 0
    for commit in commits:
        path = os.path.join(rules_dir, "%s.rules.jsonl.gz" % commit)
        if not os.path.exists(path):
            path = os.path.join(rules_dir, "%s.rules.jsonl" % commit)
        if not os.path.exists(path):
            print("%s: UNKNOWN: no rule graph, so this wrote no list for it" % commit[:12])
            trouble += 1
            continue
        graph = bazel_patterns.RuleGraph(rule_lines(path))
        tests = names_of.go_tests(graph=graph)
        if not tests:
            print("%s: UNKNOWN: its rule graph holds no public test target" % commit[:12])
            trouble += 1
            continue
        # Each inner Go test binary of the commit: the program it is a build of, by the directory
        # of its own Bazel package, and the variant its race and build tags make. A go_test_binary
        # carries no importpath of its own; the go_library it embeds does.
        inners = {}
        for name, rule in graph.rules.items():
            if rule.kind != "go_test_binary":
                continue
            paths = [p for p in graph.values(name, "importpath") if p]
            for embedded in graph.values(name, "embed"):
                if embedded in graph.rules:
                    paths.extend(p for p in graph.values(embedded, "importpath") if p)
            directory = "./" + name[2:].partition(":")[0]
            # A binary of a main package embeds no library, so no rule of the graph carries its
            # import path: it is the path of its own module and the rest of its directory, which
            # the go.mod above it at this commit gives.
            inners[name] = (directory,
                            variant_of(graph.values(name, "race") == ("on",), graph.values(name, "gotags")),
                            paths[0] if paths else import_path_of(repo, commit, directory))

        # Every public test target of packages/envoy, which is more than go_tests names: that
        # reader leaves out what a rig_binaries rule holds (go_test_rules), and the forced_order
        # and lastseqfault targets of packages/envoy/scripts are exactly those. Each is a test
        # target of its own that runs programs of this window, so each belongs in the lists, with
        # its own args read for its filter.
        public = {}
        for name, rule in sorted(graph.rules.items()):
            if rule.kind not in PUBLIC_KINDS or not name.startswith("//packages/envoy"):
                continue
            if "ci-inner" in graph.values(name, "tags"):
                continue
            public[name] = tests.get(name)
        targets = collections.defaultdict(list)
        imports, kinds, mixed, rows, reach = {}, {}, {}, [], []
        for label, test in public.items():
            # The partition check of a sharded test runs no test of the program: it lists the
            # binary's tests and checks that each falls to one shard (bazel/go/defs.bzl).
            if "//bazel/go:shard-partition-check.sh" in graph.values(label, "data"):
                continue
            kind = kind_of(graph, label) or "go"
            # One target can run several programs: forced_order_linked_test runs five. Each inner
            # its data holds is a program of this run, and so is each inner that a rule of binaries
            # its data holds names (forced_order_binaries, lastseqfault_binaries, rig_binaries),
            # which is how a forced-order or a last-sequence-fault target names what it runs. The
            # canonical inner go_tests read is here too, for a wrapper that names its inner in its
            # args or its env rather than holding it in data.
            found = {}
            for item in graph.values(label, "data"):
                reached = [item] if item in inners else []
                if item in graph.rules:
                    reached += [b for b in graph.values(item, "binaries") if b in inners]
                for one in reached:
                    directory, variant, import_path = inners[one]
                    found[(directory, variant)] = import_path
            if test is not None:
                found.setdefault(("./" + test.package, variant_of(test.race, test.build[0])), "")
            used = False
            for key, import_path in sorted(found.items()):
                if not key[0].startswith("./packages/envoy"):
                    continue
                targets[key].append(label)
                if import_path:
                    imports[key] = import_path
                if kinds.setdefault(key, kind) != kind:
                    mixed.setdefault(key, set()).update((kinds[key], kind))
                used = True
            if used:
                rows.append((label, *filter_of(graph, repo, commit, label, test)))
            else:
                reach.append(label)

        # The two programs that no test target runs (alerts/check and infra/frontdoor-tailscale/
        # servetest, each a module of its own outside go.work, both excluded by name in
        # bazel/test-inventory.sh) belong to every commit whose tree holds them: gotestref.sh runs
        # them with `go test -v`, and `go test ./...` runs every test they list.
        absent = []
        for directory, variant in programs:
            if (directory, variant) in targets:
                continue
            here = subprocess.run(["git", "-C", repo, "ls-tree", "-d", "--name-only",
                                   "%s:%s" % (commit, directory.lstrip("./"))], capture_output=True, text=True)
            in_tree = here.returncode == 0 and here.stdout.strip() != ""
            if in_tree and not any(d == directory for d, _ in targets):
                targets[(directory, variant)] = []
                kinds[(directory, variant)] = "go"
                continue
            absent.append((directory, variant, "the tree holds the directory, and no target of this "
                           "commit builds that variant" if in_tree else "the tree does not hold the directory"))

        with open(os.path.join(labels_out, "%s.labels.tsv" % commit), "w") as out:
            for (directory, variant) in sorted(targets):
                out.write("\t".join((directory, variant, " ".join(sorted(targets[(directory, variant)])),
                                     imports.get((directory, variant), ""), kinds[(directory, variant)])) + "\n")
        with open(os.path.join(filters_out, "%s.filters.tsv" % commit), "w") as out:
            for row in sorted(rows):
                out.write("\t".join(row) + "\n")
        unanswered = [(label, why) for label, _run, _skip, why in rows if why]
        narrowed = sum(1 for _l, run, _s, why in rows if not why and run != ".*")
        print("%s: %d program(s) and variant(s), %d label(s), %d with a filter of their own, %d unanswered, "
              "%d row(s) of programs.tsv not of this commit"
              % (commit[:12], len(targets), len(rows), narrowed, len(unanswered), len(absent)))
        for label, why in unanswered:
            print("    no filter: %s: %s" % (label, why))
        for directory, variant, why in absent:
            print("    not of this commit: %s %s: %s" % (directory, variant, why))
        trouble += len(unanswered)
    return 1 if trouble else 0


sys.exit(main())
