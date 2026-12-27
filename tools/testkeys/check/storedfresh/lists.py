#!/usr/bin/env python3
"""The targets of each test program at one commit, and the tests each target declares it runs.

    lists.py --inventory <checkout> --rules <answer> --repo <clone> --commit <sha>
             --programs programs.tsv --labels labels/<sha>.labels.tsv
             --filters filters/<sha>.filters.tsv

Both files come from the commit's own rule graph (`bazel query //packages/envoy/...
--output=streamed_jsonproto`, which `rulegraph.sh` keeps) read through `tools/inventory`'s plan.
The plan is the instrument this repository already has for "which tests does this public target
run": it maps a public test target to its inner Go test binary and to the variant of that binary
through `bazel/casecap`, and it carries that binary's `-test.run`, `-test.skip`, `--shard i n` and
`--tagged <tag>` whether the public rule or its inner holds them. Nothing here reads a second
answer of its own for anything the plan answers. At f2129c8d5a4 the plan holds 2307 public test
targets with no unknown entry, 176 of them with a `-test.run`, 332 with shards and 325 of them a
`<name>_shard_2..N` label that no earlier list of this harness held.

`--inventory` names a checkout that holds `tools/inventory` and `bazel/casecap`; the inventory is
on the branch of pull request #14272 (`infra-9656-inventory`) and not on this one, so these lists
are generated here and committed as data, as they always were.

What the plan does not answer, and this does, each from the same query answer:

  * casecap identifies no Go variant of the script targets (`//packages/envoy/scripts:
    forced_order_*_test`, `:lastseqfault_*_test`): the plan gives them the runner `target` and no
    binary, because a `sh_test` or `service_test` runs binaries built before it. Their packages
    and their filter are in the `args` they give the script:
      - `forced-order-run.sh` style: the module directory, the import prefix, the binaries,
        `test2json`, the test name or `-`, which means the script's own `-test.list
        '^TestForcedOrder'`, and then the packages. Its binaries are `forced_order_binaries`
        (forced-order.bzl, "the hooked race-test executables"), so the variant is
        `race+tags:odatrace`.
      - `forced-order.sh` style: `-C <module>`, `-binaries <directory>`, `-tests <prefix>` or
        `-tests <test>/<subtest path>`, whose top-level pattern is the part before the first `/`,
        `TestForcedOrder` where the flag is absent, and then the packages. Its binaries are
        `hooked_test_binaries` (hooked_binaries.bzl, "without -race"), so the variant is
        `tags:odatrace`.
    A target of another module is no row of this window: `forced_order_intake_test` names
    `packages/daemon` and `./internal/intake`.
  * A wrapper that names one test in its own `args` (`--test <name>`, or the name as the third
    word of a `timed_service_test`, which is how `issue_create_*_test` and
    `dispatch_basebuild_test` declare it) runs that test alone.

Which tests a Go target runs is the census's answer (`bazel/casecap/census`), which the inventory
takes its own list from. It reads the files the target itself compiles, so a rule whose `srcs` are a
part of the package runs that part, and it applies the target's `-test.run`, `-test.skip`, shard
and `--tagged` tag. The filter written here is the pattern the target declares where that pattern
gives the same tests over the whole package, and otherwise the names, spelled out.

A target whose filter none of these answers is written with an empty filter and the reason, and
compare.py reports every row that uses it as incomplete rather than guessing its list.

The output holds one row for each program of `programs.tsv`, so a program the graph names no
target for keeps its row and is visible as one with none. A (program, variant) the graph names
that `programs.tsv` does not hold is reported and the run exits 2: the window's list of programs
is then out of date, which is a finding and not a thing to drop.
"""

import argparse
import collections
import json
import os
import pathlib
import re
import subprocess
import sys
import tempfile

FORCED_ORDER_RUN = "//packages/envoy/scripts:forced-order-run.sh"
FORCED_ORDER = "//packages/envoy/scripts:forced-order.sh"
ENVOY_MODULE = "packages/envoy"
RACE_BINARIES = "forced_order_binaries"
NORACE_BINARIES = "hooked_test_binaries"
DEFAULT_FORCED_ORDER_TESTS = "TestForcedOrder"
TEST_NAME = re.compile(r"^(?:Test|Fuzz|Example)[A-Za-z0-9_]*$")


def variant_of(race, tags):
    """The harness's name of a build variant: what programs.tsv calls it."""
    name = "tags:" + ",".join(tags) if tags else ""
    if race:
        return "race+" + name if name else "race"
    return name or "plain"


def program_of(files):
    """The directory of the test program a variant's files belong to, as programs.tsv writes it.

    A Go test binary compiles one package, so its test files share one directory; a file of
    another directory is an embedded or generated input and names no program."""
    dirs = collections.Counter(
        os.path.dirname(path) for path in files if path.endswith("_test.go"))
    if not dirs:
        dirs = collections.Counter(os.path.dirname(path) for path in files)
    if not dirs:
        return None
    return "./" + dirs.most_common(1)[0][0]


def census(root, repo, commit, requests):
    """{label: the tests it runs, or why there is no answer} from the inventory's own census, over
    the files of the commit. A request whose files the commit does not hold gets the reason."""
    listing = subprocess.check_output(["git", "-C", repo, "ls-tree", "-r", "--name-only", commit], text=True)
    held, out, asked = set(listing.splitlines()), {}, []
    for request in requests:
        absent = [name for name in request["Files"] if name not in held]
        if absent or not request["Files"]:
            out[request["Label"]] = "the commit does not hold %s" % (absent[:2] or "any file of it")
        else:
            asked.append(request)
    with tempfile.TemporaryDirectory() as tree:
        names = sorted({name for request in asked for name in request["Files"]})
        batch = subprocess.run(["git", "-C", repo, "cat-file", "--batch"], stdout=subprocess.PIPE, check=True,
                               input="".join("%s:%s\n" % (commit, name) for name in names).encode()).stdout
        at = 0
        for name in names:
            end = batch.index(b"\n", at)
            size = int(batch[at:end].split()[2])
            path = pathlib.Path(tree) / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(batch[end + 1:end + 1 + size])
            at = end + size + 2
        answers = subprocess.run(["go", "run", str(root / "bazel/casecap/census/main.go")], cwd=tree, check=True,
                                 input="".join(json.dumps(request) + "\n" for request in asked),
                                 env={**os.environ, "GOWORK": "off", "GO111MODULE": "off"},
                                 stdout=subprocess.PIPE, text=True).stdout.splitlines()
    if len(answers) != len(asked):
        raise SystemExit("the census gave %d answers to %d requests" % (len(answers), len(asked)))
    for line in answers:
        answer = json.loads(line)
        out[answer["Label"]] = set(answer["Names"] or ())
    return out


def filter_of(request, runs, whole, one):
    """(run, skip, why it has none) of a Go target that runs `runs`, in a package that holds
    `whole`."""
    for answer in (runs, whole):
        if isinstance(answer, str):
            return "", "", answer
    if one:
        runs = runs & {one}
    if not runs:
        return "", "", "the census finds no test that this target runs"
    run, skip = request["Run"] or ".*", request["Skip"]
    declared = {name for name in whole if re.search(run, name) and not (skip and re.search(skip, name))}
    return (run, skip, "") if declared == runs else ("^(%s)$" % "|".join(sorted(runs)), "", "")


def module_path(repo, commit):
    """The import path of the module of packages/envoy at the commit, from its own go.mod."""
    shown = subprocess.run(["git", "-C", repo, "show", "%s:%s/go.mod" % (commit, ENVOY_MODULE)],
                           capture_output=True, text=True)
    for line in shown.stdout.splitlines():
        if line.startswith("module "):
            return line.split(None, 1)[1].strip()
    return ""


def import_of(module, program):
    """The import path of a program: its directory under the module, joined to the module's own
    path. Empty where go.mod could not be read, which refmap.py reports for a row that needs it."""
    rest = program.removeprefix("./" + ENVOY_MODULE).strip("/")
    if not module:
        return ""
    return module + "/" + rest if rest else module


def named_test(graph, label):
    """The one test a wrapper names in its own arguments, or None. `--test <name>` is how
    `dispatch_build_test` declares it; a `timed_service_test` gives the deadline, the service and
    then the name."""
    args = list(graph.values(label, "args"))
    for index, word in enumerate(args):
        if word == "--test" and index + 1 < len(args) and TEST_NAME.match(args[index + 1]):
            return args[index + 1]
    if graph.rules[label].kind == "timed_service_test" and len(args) >= 3 and TEST_NAME.match(args[2]):
        return args[2]
    return None


def go_rows(graph, document, root, repo, commit):
    """(program, variant) -> {label: (run, skip, why it has none)} for the plan's Go targets."""
    rows, targets, requests = collections.defaultdict(dict), [], []
    listing = subprocess.check_output(["git", "-C", repo, "ls-tree", "-r", "--name-only", commit, ENVOY_MODULE], text=True)
    tests = collections.defaultdict(list)
    for name in listing.splitlines():
        if name.endswith("_test.go"):
            tests["./" + os.path.dirname(name)].append(name)
    for target in document["targets"]:
        request = target.get("variant")
        if target["runner"] not in ("go", "go+bun") or not request:
            continue
        program = program_of(request["Files"])
        if program is None or not program.startswith("./" + ENVOY_MODULE):
            continue
        targets.append((program, target["label"], request))
        requests += [request, {**request, "Label": "whole " + target["label"], "Files": tests[program],
                               "Run": "", "Skip": "", "ExactTag": "", "Shard": 0, "Shards": 1}]
    answers = census(root, repo, commit, requests)
    for program, label, request in targets:
        rows[(program, variant_of(request["Race"], request["Tags"]))][label] = filter_of(
            request, answers[label], answers["whole " + label], named_test(graph, label))
    return rows


def binaries_kind(graph, label, binaries):
    """The rule class of the binaries a script target runs, which says whether they carry the race
    detector. The argument is `$(rootpath :name)` or the path of that directory."""
    name = binaries.strip()
    for mark in ("$(rootpath ", "$(location ", "$(rlocationpath "):
        if name.startswith(mark):
            name = name[len(mark):].rstrip(")")
    name = name.strip()
    if name.startswith(":"):
        name = label.split(":")[0] + name
    rule = graph.rules.get(name)
    if rule is None or rule.kind not in (RACE_BINARIES, NORACE_BINARIES):
        return None
    return rule.kind


def script_arguments(graph, label):
    """(packages, filter, variant) of a script target that runs prebuilt Go test binaries of
    packages/envoy, or None where it runs none."""
    args = list(graph.values(label, "args"))
    data = set(graph.values(label, "data")) | set(graph.values(label, "srcs"))
    if FORCED_ORDER_RUN in data:
        if len(args) < 6:
            return None
        module, binaries, tests = args[0], args[2], args[4]
        packages = args[5:]
        tests = DEFAULT_FORCED_ORDER_TESTS if tests == "-" else tests
    elif FORCED_ORDER in data:
        module, tests, binaries, packages = ENVOY_MODULE, DEFAULT_FORCED_ORDER_TESTS, "", []
        rest = list(args)
        while rest:
            word = rest.pop(0)
            if word.startswith("-"):
                if word in ("-C", "-tests", "-binaries", "-timeout", "-server", "-drop",
                            "-compile", "-build-only", "-prepare") and rest:
                    value = rest.pop(0)
                    if word == "-C":
                        module = value
                    elif word == "-tests":
                        tests = value
                    elif word == "-binaries":
                        binaries = value
            elif word.startswith("./"):
                packages.append(word)
    else:
        return None
    if module != ENVOY_MODULE or not packages:
        return None
    kind = binaries_kind(graph, label, binaries)
    if kind is None:
        return None
    return packages, tests.split("/")[0], variant_of(kind == RACE_BINARIES, ["odatrace"])


def script_rows(graph, document):
    """(program, variant) -> {label: (run, skip, why)} for the script targets casecap gives no Go
    variant, read from the arguments each declares."""
    rows = collections.defaultdict(dict)
    for target in document["targets"]:
        if target["runner"] != "target":
            continue
        read = script_arguments(graph, target["label"])
        if read is None:
            continue
        packages, tests, variant = read
        for package in packages:
            program = "./%s/%s" % (ENVOY_MODULE, package.strip("./").strip("/"))
            rows[(program, variant)][target["label"]] = (tests, "", "")
    return rows


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--inventory", required=True,
                        help="a checkout that holds tools/inventory and bazel/casecap")
    parser.add_argument("--rules", required=True, help="the commit's saved query answer")
    parser.add_argument("--repo", required=True, help="a clone that holds the commit")
    parser.add_argument("--commit", required=True)
    parser.add_argument("--programs", required=True)
    parser.add_argument("--labels", required=True)
    parser.add_argument("--filters", required=True)
    args = parser.parse_args(argv)

    root = pathlib.Path(args.inventory).resolve()
    for directory in (str(root / "bazel"), str(root / "tools")):
        if directory not in sys.path:
            sys.path.insert(0, directory)
    from bazel_patterns import RuleGraph
    from inventory import plan as inventory_plan

    graph = RuleGraph.load(saved=args.rules)
    document = inventory_plan.plan(graph, set(), root=pathlib.Path(args.repo))
    # The executables of the configured graph name the one case of a report that Bazel writes. No
    # list here is of such a target, so the plan is asked without them.
    problems = [line for line in inventory_plan.problems(document)
                if "nothing gathered the executables of the configured graph" not in line]
    if problems:
        print("%s: the plan of this commit is not whole, so no list is written:" % args.commit,
              file=sys.stderr)
        for line in problems[:20]:
            print("  " + line, file=sys.stderr)
        return 2

    rows = go_rows(graph, document, root, args.repo, args.commit)
    for key, targets in script_rows(graph, document).items():
        rows.setdefault(key, {}).update(targets)
    # How a row's targets take their arguments, which is what the reference reads it by. casecap
    # routes a target of the Go macros to its inner test binary, which bazel/go/wrapper.sh runs
    # with the target's own arguments and whose report holds every test it ran; it identifies no
    # Go variant of a script target, whose report holds one case, the target itself, and whose
    # test names are in its log, tied to a program by the import path each event carries.
    runners = {entry["label"]: entry["runner"] for entry in document["targets"]}

    programs = [line.rstrip("\n").split("\t") for line in open(args.programs)
                if line.strip() and not line.startswith("#")]
    wanted = {(row[0], row[1]) for row in programs}
    unlisted = sorted(key for key in rows if key not in wanted)
    module = module_path(args.repo, args.commit)
    if not module:
        print("%s: packages/envoy/go.mod names no module, so no row holds an import path"
              % args.commit, file=sys.stderr)

    filters = {}
    with open(args.labels, "w") as handle:
        for program, variant in programs:
            targets = rows.get((program, variant), {})
            filters.update(targets)
            kind = "go" if all(runners.get(label) == "go" for label in targets) else "script"
            handle.write("%s\t%s\t%s\t%s\t%s\n" % (program, variant, " ".join(sorted(targets)),
                                                   import_of(module, program), kind))
    with open(args.filters, "w") as handle:
        for label in sorted(filters):
            handle.write("%s\t%s\t%s\t%s\n" % ((label,) + filters[label]))

    without = sorted(key for key in wanted if not rows.get(key))
    blind = sorted(label for label, row in filters.items() if row[2])
    print("%s: %d program(s), %d with no target (%s); %d target(s), %d narrowed, %d with no filter"
          % (args.commit, len(wanted), len(without),
             ", ".join("%s %s" % key for key in without[:4]) or "none", len(filters),
             sum(1 for row in filters.values() if row[0] not in (".*", "")), len(blind)))
    for label in blind[:10]:
        print("    no filter: %s: %s" % (label, filters[label][2]))
    if unlisted:
        print("%s: the graph names %d (program, variant) that programs.tsv does not hold: %s"
              % (args.commit, len(unlisted), unlisted[:10]), file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main())
