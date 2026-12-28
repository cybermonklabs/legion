"""The inventory command: plan, build, observe and compare.

Run from the repository root (`python3 tools/inventory/cli.py ...`); the Bazel directory and the
`tools` package root are placed on the import path from this file's own location, so the casecap
mapping and the sibling modules resolve without a wrapper.
"""

import argparse
import json
import pathlib
import subprocess
import sys

_HERE = pathlib.Path(__file__).resolve()
for _directory in (str(_HERE.parents[2] / "bazel"), str(_HERE.parents[1])):
    if _directory not in sys.path:
        sys.path.insert(0, _directory)

from casecap import bun_timeouts  # noqa: E402
from bazel_patterns import RuleGraph  # noqa: E402
from inventory import build, compare, evidence, plan  # noqa: E402


def write_json(path, document):
    with open(path, "w") as handle:
        json.dump(document, handle, sort_keys=True, indent=2)
        handle.write("\n")


def _say(lines):
    for line in lines:
        print(line)


def _directory(value):
    return pathlib.Path(value) if value else None


def _tracked():
    """The tracked files of the tree, and what this command could not read of them."""
    try:
        return bun_timeouts.tracked_files(), []
    except (OSError, subprocess.SubprocessError) as error:
        return set(), [f"the tracked files could not be listed: {error}"]


def _unreadable(path):
    """What the gatherer could not read, one item a line, and what this command could not read of
    that. The items are None where no file gives them, so the document says that rather than
    carrying an empty list, which would read as a gathering that found everything."""
    if not path:
        return None, []
    try:
        return [line.strip() for line in pathlib.Path(path).read_text().splitlines()
                if line.strip()], []
    except OSError as error:
        return None, [f"the gatherer's own unknown items could not be read: {error}"]


def _git(root, *args):
    return subprocess.run(["git", "-C", root, *args], capture_output=True, text=True,
                          check=True).stdout


def _head(root):
    """The commit the tree at `root` is. A tree with a change in it is none, and git's own word for
    its HEAD would give a graph of the change that commit's name. A file git does not track is such
    a change: the `glob` of a BUILD file takes it."""
    changed = _git(root, "status", "--porcelain").splitlines()
    if changed:
        raise ValueError(f"it holds {len(changed)} changes that no commit does, first {changed[0]}")
    return _git(root, "rev-parse", "HEAD").strip()


def _graph(saved, root):
    """The rule graph, the commit it is of, and what is unknown of that. A saved answer is of the
    commit that `<saved>.commit` names, which this command writes beside the answer of its own
    query: a target added since is in no plan of an older graph, and nothing else would say so."""
    stamp = pathlib.Path(f"{saved}.commit") if saved else None
    queried = not saved or not pathlib.Path(saved).is_file()
    if stamp and queried:
        stamp.unlink(missing_ok=True)  # It is of an answer that is no longer there.
    try:
        head = _head(root)
    except (OSError, subprocess.SubprocessError, ValueError) as error:
        return RuleGraph.load(saved=saved), None, [f"the tree at {root} is no commit: {error}"]
    graph = RuleGraph.load(saved=saved)
    if queried:
        try:
            after = _head(root)  # Bazel reads the BUILD files while it answers.
        except (OSError, subprocess.SubprocessError, ValueError) as error:
            after = f"no commit: {error}"
        if after != head:
            return graph, None, [f"the tree at {root} was {head} before the query and is {after} "
                                 "after it, so nothing says what the rule graph is of"]
        if stamp:
            stamp.write_text(head + "\n")
        return graph, head, []
    if not stamp.is_file():
        return graph, None, [f"nothing says which commit the saved rule graph {saved} is of: "
                             f"{stamp} does not exist"]
    commit = stamp.read_text().strip()
    if commit != head:
        return graph, commit, [f"the saved rule graph {saved} is of {commit} and this tree of "
                               f"{head}, so a target added between them would be in no plan"]
    return graph, commit, []


def run_plan(args):
    graph, commit, unread = _graph(args.rules, args.root)
    files, unlisted = _tracked()
    unread.extend(unlisted)
    executables = None
    if args.executables:
        try:
            executables = plan.read_executables(args.executables)
        except (ValueError, OSError) as error:
            unread.append(f"the executables of the configured graph could not be read: {error}")
    document = plan.plan(graph, files, targets=tuple(args.target or ()),
                         architecture=args.arch, root=pathlib.Path(args.root),
                         executables=executables, unread=unread, commit=commit)
    write_json(args.out, document)
    if plan.complete(document):
        return 0
    _say(plan.problems(document))
    return 2


def run_build(args):
    plan_doc = json.loads(pathlib.Path(args.plan).read_text())
    census = [json.loads(line) for line in pathlib.Path(args.census).read_text().splitlines() if line.strip()]
    cases = [json.loads(line) for line in pathlib.Path(args.cases).read_text().splitlines() if line.strip()]
    bun_rows = json.loads(pathlib.Path(args.bun_rows).read_text()) if args.bun_rows else {}
    unreadable, unread = _unreadable(args.unreadable)
    skips = None
    if args.skips:
        try:
            skips = evidence.read_declared_skips(args.skips)
        except (evidence.Incomplete, OSError) as error:
            unread.append(f"the declared skips could not be read: {error}")
    hand = []
    if args.hand:
        try:
            hand = build.read_hand(args.hand)
        except (build.HandList, OSError) as error:
            unread.append(f"the hand-written list could not be read: {error}")
    document = build.build(
        plan_doc, census=census, cases=cases, bun_rows=bun_rows,
        lists_dir=_directory(args.lists), shard_lists_dir=_directory(args.shard_lists),
        run_lists_dir=_directory(args.run_lists), testlogs_dir=_directory(args.testlogs),
        skips=skips, skips_path=args.skips or "packages/envoy/scripts/database-skips.sh",
        hand=hand, commit=args.commit, labels=args.labels, unreadable=unreadable, unread=unread,
        bep=pathlib.Path(args.bep) if args.bep else None)
    write_json(args.out, document)
    if document["status"] == "complete":
        return 0
    _say(build.problems(document))
    return 2


def run_observe(args):
    plan_doc = json.loads(pathlib.Path(args.plan).read_text())
    unreadable, unread = _unreadable(args.unreadable)
    if plan_doc.get("commit") != args.commit:
        unread.append(f"the plan's rule graph is of {plan_doc.get('commit')} and this run of "
                      f"{args.commit}")
    document = evidence.observe(pathlib.Path(args.bep), _directory(args.testlogs), args.run_id,
                                bun_directories=plan.bun_directories(plan_doc),
                                commit=args.commit, configuration=args.configuration,
                                role=args.role, unreadable=unreadable, unread=unread)
    write_json(args.out, document)
    if document["targets"] and not document["unknown"]:
        return 0
    _say(document["unknown"] or ["the run names no test target"])
    return 2


def run_compare(args):
    inventory = json.loads(pathlib.Path(args.inventory).read_text())
    observations = [json.loads(pathlib.Path(path).read_text()) for path in args.observed]
    references = [json.loads(pathlib.Path(path).read_text()) for path in args.reference or ()]
    document = compare.compare(inventory, observations,
                               require_uncached=not args.allow_cached, references=references,
                               subset=args.subset)
    if args.out:
        write_json(args.out, document)
    _say(compare.report(document))
    return compare.code(document["verdict"])


def parser():
    top = argparse.ArgumentParser(prog="inventory", description=__doc__)
    sub = top.add_subparsers(dest="command", required=True)

    make = sub.add_parser("plan", help="the rule graph to one plan entry for each public test target")
    make.add_argument("--rules", required=True)
    make.add_argument("--root", default=".")
    make.add_argument("--target", action="append")
    make.add_argument("--executables",
                      help="the file Bazel runs for each test target, one `<label><tab><path in "
                           "the runfiles tree>` a line, as collect.sh asks the configured graph")
    make.add_argument("--arch", default="amd64")
    make.add_argument("--out", required=True)
    make.set_defaults(handler=run_plan)

    made = sub.add_parser("build", help="the plan, the static census and the evidence to the inventory")
    made.add_argument("--plan", required=True)
    made.add_argument("--census", required=True)
    made.add_argument("--cases", required=True)
    made.add_argument("--bun-rows")
    made.add_argument("--lists")
    made.add_argument("--shard-lists")
    made.add_argument("--run-lists")
    made.add_argument("--labels")
    made.add_argument("--testlogs")
    made.add_argument("--bep", help="the build event file of the run whose reports the inventory "
                                    "is built from, which it records as its evidence run")
    made.add_argument("--skips")
    made.add_argument("--hand")
    made.add_argument("--unreadable",
                      help="the file the gatherer wrote its own unknown items to, each line one "
                           "item it could not read")
    made.add_argument("--commit")
    made.add_argument("--out", required=True)
    made.set_defaults(handler=run_build)

    watch = sub.add_parser("observe", help="a run's events to its observations")
    watch.add_argument("--bep", required=True)
    watch.add_argument("--testlogs", required=True)
    watch.add_argument("--plan", required=True)
    watch.add_argument("--commit", required=True,
                       help="the commit the run tested, which its events need not carry")
    watch.add_argument("--configuration", required=True,
                       help="the configuration the run ran in, such as its Bazel configuration "
                            "and the arguments it gave the tests")
    watch.add_argument("--role", required=True, choices=evidence.ROLES,
                       help="what this run is in the check that reads it")
    watch.add_argument("--run-id")
    watch.add_argument("--unreadable",
                       help="the file the gatherer wrote its own unknown items to, each line one "
                            "item it could not read")
    watch.add_argument("--out", required=True)
    watch.set_defaults(handler=run_observe)

    judge = sub.add_parser("compare", help="the inventory against a run's observations")
    judge.add_argument("--inventory", required=True)
    judge.add_argument("--observed", action="append", required=True)
    judge.add_argument("--allow-cached", action="store_true",
                       help="judge a result a cache served as a run of the test")
    judge.add_argument("--reference", action="append",
                       help="the observations of an unchanged uncached run the inventory was "
                            "derived from; every test it ended must be in the inventory, and "
                            "where two are given a name only one of them ended is a disagreement")
    judge.add_argument("--subset", action="store_true",
                       help="the inventory covers the targets it names and not every public "
                            "test target, which the caller says and the verdict records")
    judge.add_argument("--out")
    judge.set_defaults(handler=run_compare)
    return top


def main(argv=None):
    args = parser().parse_args(argv)
    try:
        return args.handler(args)
    except (OSError, json.JSONDecodeError) as error:
        print(f"inventory {args.command}: cannot read an input: {error}")
        return 2


if __name__ == "__main__":
    sys.exit(main())
