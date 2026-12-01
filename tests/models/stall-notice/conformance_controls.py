#!/usr/bin/env python3
"""Run daemon conformance negative controls in private copies, never the checkout.

Set LEGION_TEST_PG_DSN and put the pinned Quint on PATH, then run, from the repository:
  python3 tests/models/stall-notice/conformance_controls.py CONTROL --output NEW_DIRECTORY

A caught control needs a failing named test and a numbered model state. A build error,
missing prerequisite, timeout or passing mutant fails this command instead of counting
as a caught fault. The output directory keeps commands, heads, logs and verdicts.

old-main copies the literal historical tree; current replay APIs can be absent there,
which is NORESULT, never a caught rule. old-policy instead restores that commit's
conflict and base-read rules on the current storage/API and runs all three replays.
The other controls each run the engine replay with one independently planted fault.
"""

import argparse
import difflib
import io
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time

ROOT = Path(__file__).resolve().parents[3]
OLD_MAIN = "824cea7ea76f"
NOTICE = "packages/daemon/internal/workflow/conflict_notice.go"
CLASSIFY = "packages/daemon/internal/classify/decisions.go"
TESTS = {
    "TestStallNoticeAgreesWithTheModel": "workflow",
    "TestStallNoticeDeliveryAgreesWithTheModel": "daemon",
    "TestStallNoticeReadsAgreeWithTheModel": "daemon",
}
CONTROLS = ("old-main", "old-policy", "notice-keyed-on-base", "conflict-defers-false")


def caught(name, code, output):
    if code == 0:
        raise ValueError("MISSED: the mutated daemon passed")
    failed = False
    states = []
    for line in output.splitlines():
        if not line.startswith("{"):
            continue
        event = json.loads(line)
        test = event.get("Test", "")
        if test != name and not test.startswith(name + "/"):
            continue
        failed |= event.get("Action") == "fail"
        if event.get("Action") == "output":
            states.extend(f"{test}: {text.strip()}" for text in event.get("Output", "").splitlines()
                          if re.search(r"\bstate\s+\d+\b", text))
    if not failed:
        raise ValueError("NORESULT: the named test did not fail (build or runner failure)")
    if not states:
        raise ValueError("NORESULT: the test failed without a numbered model state")
    return list(dict.fromkeys(states))


def replace_once(text, before, after):
    if text.count(before) != 1:
        raise ValueError(f"mutation anchor must occur exactly once: {before!r}")
    return text.replace(before, after, 1)


def mutate(tree, control):
    if control == "notice-keyed-on-base":
        target = tree / NOTICE
        before = target.read_text()
        after = replace_once(before, "state.Head != pr.HeadSHA", "state.Head != pr.BaseMoved")
        after = replace_once(after, "Head: notice.Head, Phase: at", "Head: pr.BaseMoved, Phase: at")
    elif control == "conflict-defers-false":
        target = tree / CLASSIFY
        before = target.read_text()
        old = ("func ConflictDefersForRound(issue record.Issue) bool {\n"
               "\tat := record.StandsAt(issue)\n"
               "\treturn at == phase.Testing || at == phase.Reviewing\n}")
        after = replace_once(before, old, "func ConflictDefersForRound(issue record.Issue) bool {\n\treturn false\n}")
    else:
        raise ValueError(f"unknown mutation {control!r}")
    target.write_text(after)
    name = target.relative_to(tree).as_posix()
    return "".join(difflib.unified_diff(before.splitlines(keepends=True), after.splitlines(keepends=True),
                                        fromfile="a/" + name, tofile="b/" + name))


MANIFEST = "tests/models/manifest.json"
TOOL_ROWS = ".github/ci-tools.yaml"


def copy_paths(source, target, paths):
    """Copy each path, a file or a directory under source, to the same place under target,
    leaving out version-control and cache directories, and a path a copied directory holds."""
    paths = sorted({Path(p).as_posix() for p in paths}, key=lambda p: (p.count("/"), p))
    copied = []
    ignore = shutil.ignore_patterns(".git", ".jj", "__pycache__", ".lake")
    for name in paths:
        if any(name == parent or name.startswith(parent + "/") for parent in copied):
            continue
        src, dst = source / name, target / name
        if src.is_dir():
            shutil.copytree(src, dst, ignore=ignore, dirs_exist_ok=True)
        elif src.is_file():
            dst.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(src, dst)
        copied.append(name)


def go_workspace(root, modules, base):
    """The text of a go.work that uses `modules`, paths relative to `base`, at the highest Go
    version their go.mod files and the repository's go.work name. packages/daemon replaces
    ../envoy, so its tests build in a workspace of both, with go.work.sum beside it."""
    def version(path):
        found = re.search(r"^go\s+(\S+)", path.read_text(), re.M) if path.is_file() else None
        return tuple(int(part) for part in re.findall(r"\d+", found[1])) if found else ()
    newest = max([version(root / "go.work"), *(version(base / module / "go.mod") for module in modules)])
    lines = ["go " + ".".join(map(str, newest or (1, 21))), "", "use ("]
    lines.extend("\t./" + Path(module).as_posix() for module in modules)
    return "\n".join([*lines, ")", ""])


def git(root, *args):
    result = subprocess.run(["git", "-C", str(root), *args], capture_output=True, check=True)
    return result.stdout


def function_body(text, name):
    declaration = re.search(r"(?m)^func (?:\([^\n]+\) )?" + re.escape(name) + r"\(", text)
    if declaration is None:
        raise ValueError(f"no function {name}")
    start = text.index("{", declaration.start()) + 1
    end = re.search(r"(?m)^}", text[start:])
    if end is None:
        raise ValueError(f"no end of function {name}")
    return start, start + end.start()


def with_body(text, name, body):
    start, end = function_body(text, name)
    return text[:start] + body + text[end:]


def old_policy(root, tree):
    """Restore baseline rules, not its obsolete schema/API, in a current private tree.

    Main's base read gate lived in classify.MergeStateReadOwed. Its equivalent phase
    filter is also applied at queueBaseMergeStates because that is the reads replay's
    direct scheduler boundary. Main had no tellConfirmedConflict or typed conflict
    delivery: suppressing the new teller and ending holderless delivery restores that
    absence without fabricating the fields the replay observes.
    """
    old = git(root, "show", OLD_MAIN + ":" + CLASSIFY).decode()
    patches = []

    def change(path, transform):
        target = tree / path
        before = target.read_text()
        after = transform(before)
        if before == after:
            raise ValueError(f"old-policy did not change {path}")
        target.write_text(after)
        patches.append("".join(difflib.unified_diff(before.splitlines(keepends=True), after.splitlines(keepends=True),
                                                 fromfile="a/" + path, tofile="b/" + path)))

    start, end = function_body(old, "ConflictNeedsMerge")
    old_needs_merge = old[start:end]
    change(CLASSIFY, lambda text: with_body(with_body(text, "ConflictNeedsMerge", old_needs_merge),
                                            "ConflictDefersForRound", "\n\treturn false\n"))

    review = "packages/daemon/internal/workflow/review.go"
    old_gate = re.search(r"case MergeStateFactBasePush:\n\s*return ([^\n]+)", old)
    if old_gate is None:
        raise ValueError("old-main no longer exposes its base-push read gate")
    def restore_gate(text):
        return text + ("\n// ConformanceOldBaseRead adapts main's gate to the current storage API, only in this scratch control.\n"
                       "func (e *Engine) ConformanceOldBaseRead(ctx context.Context, tx pgx.Tx, key string) (bool, error) {\n"
                       "\theld, err := e.store.Issue(ctx, tx, key)\n"
                       "\tif err != nil || held == nil { return false, err }\n"
                       "\tissue := *held\n"
                       "\tif !record.InWorkflow(issue) { return false, nil }\n"
                       "\tw, err := e.walk(ctx, tx, issue)\n"
                       "\tif err != nil { return false, err }\n"
                       "\tline := w.Line\n\treturn " + old_gate[1] + ", nil\n}\n")
    change(review, restore_gate)
    change("packages/daemon/internal/workflow/base_push.go", lambda text:
           replace_once(text, "e.mergeStateOwed(ctx, tx, own, true)", "e.ConformanceOldBaseRead(ctx, tx, own.Issue)"))

    def restore_teller(text):
        start, _ = function_body(text, "tellConfirmedConflict")
        # Leave its unreachable body so imports and current API declarations remain intact.
        return text[:start] + "\n\treturn nil // control: main had no confirmed-conflict teller\n" + text[start:]
    change(NOTICE, restore_teller)

    batches = "packages/daemon/internal/daemon/merge_state_batches.go"
    def restore_batch(text):
        before = "for _, issue := range issues {\n\t\towed[issue] = \"\""
        after = ("for _, issue := range issues {\n\t\tvar eligible bool\n"
                 "\t\terr := store.Transact(context.Background(), w.pool, func(ctx context.Context, tx pgx.Tx) error {\n"
                 "\t\t\tvar err error\n\t\t\teligible, err = w.engine.ConformanceOldBaseRead(ctx, tx, issue)\n\t\t\treturn err\n\t\t})\n"
                 "\t\tif err != nil { panic(err) }\n\t\tif !eligible { continue }\n"
                 "\t\towed[issue] = \"\"")
        text = replace_once(text, '"github.com/sjawhar/envoy/githubrate"',
                            '"github.com/jackc/pgx/v5"\n\n\t"github.com/sjawhar/envoy/githubrate"')
        return replace_once(text, before, after)
    change(batches, restore_batch)

    outbox = "packages/daemon/internal/daemon/conflict_notice.go"
    def restore_drop(text):
        text = replace_once(text, '"github.com/sjawhar/legion/daemon/internal/intake"',
                            '"github.com/sjawhar/legion/daemon/internal/intake"\n\t"github.com/sjawhar/legion/daemon/internal/notify"')
        text = replace_once(text, "return r.deliverHeld(ctx, row,", "err := r.deliverHeld(ctx, row,")
        start, end = function_body(text, "conflictRoleMessage")
        body = text[start:end] + "\tif errors.Is(err, notify.ErrNoHolder) {\n\t\treturn nil // main ended a row that reached no live session\n\t}\n\treturn err\n"
        return with_body(text, "conflictRoleMessage", body)
    change(outbox, restore_drop)
    return "".join(patches)


def prepare(root, tree, control):
    modules = ["packages/daemon", "packages/envoy"]
    model = "tests/models/stall-notice"
    if control == "old-main":
        archive = git(root, "archive", "--format=tar", OLD_MAIN, *modules)
        with tarfile.open(fileobj=io.BytesIO(archive)) as saved:
            saved.extractall(tree, filter="data")
        # Replay adapters and their model are the treatment instrument, not old daemon code.
        support = ["packages/daemon/internal/testmodels", "packages/envoy/modelreplay"]
        support.append("packages/daemon/internal/workflow/stall_probe_catalogue_test.go")
        for package in ("workflow", "daemon"):
            support.extend(path.relative_to(root).as_posix() for path in
                           (root / "packages/daemon/internal" / package).glob("stall_model*_test.go"))
        copy_paths(root, tree, support)
    else:
        copy_paths(root, tree, modules)
    copy_paths(root, tree, [model, MANIFEST, TOOL_ROWS])
    (tree / "go.work").write_text(go_workspace(root, modules, base=tree))
    if (root / "go.work.sum").is_file():
        shutil.copyfile(root / "go.work.sum", tree / "go.work.sum")
    if control == "old-policy":
        return old_policy(root, tree)
    return "" if control == "old-main" else mutate(tree, control)


def run(root, control, output, names):
    output.mkdir(parents=True, exist_ok=False)
    source = git(root, "rev-parse", "HEAD").decode().strip()
    daemon = git(root, "rev-parse", OLD_MAIN if control == "old-main" else "HEAD").decode().strip()
    policy = git(root, "rev-parse", OLD_MAIN).decode().strip() if control == "old-policy" else daemon
    env = dict(os.environ, MODELS_DEPTH="ci", GOMAXPROCS="2")
    results = []
    with tempfile.TemporaryDirectory(prefix="stall-conformance-") as directory:
        tree = Path(directory)
        patch = prepare(root, tree, control)
        (output / "mutation.patch").write_text(patch)
        env["GOWORK"] = str(tree / "go.work")
        for name in names:
            command = ["go", "test", "-count=1", "-p", "2", "-json", "-run", "^" + name + "$",
                       "./internal/" + TESTS[name] + "/"]
            started = time.monotonic()
            try:
                completed = subprocess.run(command, cwd=tree / "packages/daemon", env=env,
                                           stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=600)
                text, code = completed.stdout, completed.returncode
                try:
                    states = caught(name, code, text)
                    status, detail = "CAUGHT", states[:5]
                except ValueError as error:
                    status, detail = "FAIL", [str(error)]
            except subprocess.TimeoutExpired as error:
                text = error.stdout or b""
                if isinstance(text, bytes):
                    text = text.decode(errors="replace")
                code, status, detail = None, "FAIL", ["NORESULT: Go test timed out"]
            seconds = round(time.monotonic() - started, 3)
            log = output / (name + ".jsonl")
            log.write_text(text)
            result = {"control": control, "test": name, "source_head": source, "daemon_head": daemon, "policy_head": policy,
                      "command": command, "cwd": "packages/daemon", "depth": "ci", "GOMAXPROCS": "2",
                      "exit_code": code, "seconds": seconds, "status": status, "detail": detail,
                      "output": log.name}
            (output / (name + ".result.json")).write_text(json.dumps(result, indent=2) + "\n")
            results.append(result)
            print(json.dumps(result), flush=True)
    return all(result["status"] == "CAUGHT" for result in results)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("control", choices=CONTROLS)
    parser.add_argument("--output", required=True, type=Path, help="new directory for preserved logs and verdicts")
    parser.add_argument("--test", choices=TESTS, help="run one replay; old-main and old-policy default to all three")
    args = parser.parse_args()
    if not os.environ.get("LEGION_TEST_PG_DSN") or not shutil.which("quint"):
        parser.error("set LEGION_TEST_PG_DSN and put the pinned Quint on PATH; controls never skip")
    names = [args.test] if args.test else list(TESTS) if args.control in ("old-main", "old-policy") else [next(iter(TESTS))]
    try:
        return 0 if run(ROOT, args.control, args.output.resolve(), names) else 1
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        print(f"NORESULT: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
