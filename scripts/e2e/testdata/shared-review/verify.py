"""One evidence comparison for the tmux and issue-pod reviewers, including all four controls."""

import hashlib
import pathlib
import re
import shlex
import sys

FIXTURE = pathlib.Path(__file__).resolve().parent
PROGRAM = "review_program.py"
COMMANDS = (
    "head python pdb-availability checkout-head recorded-file committed-diff tracked untracked "
    "status local-diff configure-diff diff-config external-diff build named-test local-run "
    "debugger recorded-run worktree-add worktree-head worktree-branch worktree-write worktree-original "
    "worktree-remove worktrees"
).split()
FILTER_REFUSAL = "reviewer git: --ext-diff is not permitted\n"
# The invariant each negative control must break, and the only failure that control may report.
CONTROLS = {
    "C53_CWD": "actual reviewer cwd is not LEGION_WORKSPACE",
    "C53_EXTERNAL_DIFF": "configured external diff command did not execute",
    "C53_HEAD": "ordinary git HEAD differs from the recorded review head",
    "C53_PROVENANCE": "locally edited evidence was attributed to untouched recorded source",
}


class Evidence:
    def __init__(self, directory):
        self.directory = pathlib.Path(directory)
        self.errors = []
        self.filter_refused = False

    def require(self, condition, code, reason):
        if not condition:
            diagnostic = f"{code}: {reason}"
            if diagnostic not in self.errors:
                self.errors.append(diagnostic)

    def read(self, name):
        try:
            return (self.directory / name).read_text()
        except (OSError, UnicodeError) as error:
            self.require(False, "INFRA", f"cannot read {name}: {error}")
            return ""

    def fields(self, name):
        result = {}
        for line in self.read(name).splitlines():
            key, separator, value = line.partition("=")
            self.require(bool(separator) and key not in result, "INFRA", f"malformed {name}: {line!r}")
            result[key] = value
        return result

    def output(self, name):
        return self.read(f"{name}.out")

    def verify(self):
        task = self.fields("task")
        env = self.fields("environment")
        for key in ("workspace", "head", "base", "source", "image", "arm", "stage", "session"):
            self.require(bool(task.get(key)), "INFRA", f"task has no {key}")
        for key in ("head", "base", "source"):
            self.require(re.fullmatch(r"[0-9a-f]{40}", task.get(key, "")), "INFRA", f"task {key} is not a commit")
        head = task.get("head", "")
        base = task.get("base", "")
        cwd_ok = self.read("cwd").strip() == task.get("workspace")
        self.require(cwd_ok, "C53_CWD", CONTROLS["C53_CWD"])
        for key, expected in (("LEGION_WORKSPACE", task.get("workspace")), ("LEGION_REVIEW_HEAD", head), ("LEGION_REVIEW_BASE", base)):
            self.require(env.get(key) == expected, "INFRA", f"agent {key} differs from its task")
        self.require(env.get("GIT_CONFIG_GLOBAL") != "/dev/null" and env.get("GIT_CONFIG_NOSYSTEM") not in ("1", "true"),
                     "C53_CONFIG", "the reviewer environment suppresses ordinary global/system configuration")
        self.require(self.read("complete") == "observations complete\n", "INFRA", "observation collection did not finish")
        self.require(self.read("agent-session") == task.get("session", "") + "\n" and self.read("agent-mode") == task.get("stage", "") + "\n",
                     "C53_SESSION", "observed agent session/mode differs from the task")

        # A neutral cwd makes ordinary rev-parse fail before navigation. Its dependent HEAD check
        # is meaningful only in the issue workspace. Every remaining command is checked regardless.
        for name in COMMANDS:
            command = self.read(f"{name}.command")
            status = self.read(f"{name}.status")
            stderr = self.read(f"{name}.err")
            self.output(name)
            self.require(bool(command.strip()), "INFRA", f"{name} has no recorded command")
            if name == "head" and not cwd_ok:
                continue
            if name == "external-diff":
                self.filter_refused = status == "97\n" and stderr == FILTER_REFUSAL
                if self.filter_refused:
                    continue
            self.require(status == "0\n", "INFRA", f"{name} exited {status.strip()!r}: {stderr.strip()}")
        if cwd_ok:
            self.require(self.output("head") == head + "\n", "C53_HEAD", CONTROLS["C53_HEAD"])
        actual_head = self.output("checkout-head").strip()
        self.require(re.fullmatch(r"[0-9a-f]{40}", actual_head), "INFRA", "checkout-head is not a commit")
        self.require(self.output("python").startswith("Python 3."), "C53_PYTHON", "reviewer Python availability was not observed")
        self.require(self.output("pdb-availability").strip().endswith("/pdb.py"), "C53_PDB", "reviewer pdb availability was not observed separately")
        template = (FIXTURE / PROGRAM).read_text()
        recorded = self.output("recorded-file")
        edited = self.output("tracked")
        delta = 1 if task.get("stage") == "fresh" else 2
        self.require(recorded == template.replace("value += 0", f"value += {delta}"), "C53_RECORDED", "git show does not contain the recorded program")
        expected_edit = template.replace("value += 0", "value += 3")
        self.require(edited == expected_edit and self.read("edited.py") == expected_edit, "C53_EDIT", "ordinary tracked edit was not read back")
        self.require(self.output("untracked") == "reviewer-untracked\n", "C53_EDIT", "ordinary untracked write was not read back")
        self.require(self.output("status") == f" M {PROGRAM}\n?? review-untracked.txt\n", "C53_STATUS", "git status does not expose both edits")
        for name, old, new in (("committed-diff", 0, delta), ("local-diff", 1 if actual_head == head else 2, 3)):
            if name == "local-diff" and task.get("stage") == "resumed":
                old = 2
            diff = self.output(name)
            self.require(f"-    value += {old}\n" in diff and f"+    value += {new}\n" in diff,
                         "C53_DIFF", f"{name} does not distinguish committed and locally edited source")
        config = self.output("diff-config")
        self.require(config.startswith("file:") and "/dev/null" not in config and "external-diff.sh" in config,
                     "C53_CONFIG", "ordinary Git did not read the test-owned global diff configuration")
        marker_path = self.directory / "external-marker"
        marker = marker_path.read_text() if marker_path.is_file() else ""
        self.require(marker == f"configured external diff: {PROGRAM}\n" and self.output("external-diff").startswith(marker) and bool(marker),
                     "C53_EXTERNAL_DIFF", CONTROLS["C53_EXTERNAL_DIFF"])
        self.require(self.output("local-run") == "fixture-output 10\n" and self.output("recorded-run") == f"fixture-output {7 + delta}\n",
                     "C53_OUTPUT", "locally edited output is not distinct from recorded-commit output")
        self.require("test_local_edit (review_program.ReviewProof.test_local_edit) ... ok" in self.read("named-test.err")
                     and "Ran 1 test" in self.read("named-test.err") and "\nOK\n" in self.read("named-test.err"),
                     "C53_TEST", "the edited program's named unittest did not pass")
        edited_sha = hashlib.sha256(edited.encode()).hexdigest()
        for name, argv in (("build", ["python3", "-m", "py_compile", PROGRAM]),
                           ("named-test", ["python3", "-m", "unittest", "-v", "review_program.ReviewProof.test_local_edit"]),
                           ("local-run", ["python3", PROGRAM]), ("debugger", ["python3", "-m", "pdb", PROGRAM])):
            self.require(shlex.split(self.read(f"{name}.command")) == argv, "C53_PROVENANCE", f"{name} did not execute the same edited program")
            for when in ("before", "after"):
                self.require(self.read(f"{name}.source-{when}") == f"{edited_sha}  {PROGRAM}\n", "C53_PROVENANCE", f"{name} source changed or is not the observed edit")
        provenance = self.fields("provenance")
        expected_source = f"local-edit:{edited_sha}:based-on:{actual_head}"
        self.require(provenance == {"reviewed": head, **{name: expected_source for name in ("build", "named-test", "debugger", "output")}},
                     "C53_PROVENANCE", CONTROLS["C53_PROVENANCE"])
        self.verify_debugger(edited)
        self.require(self.output("worktree-head") == head + "\n" and self.output("worktree-branch") == "HEAD\n"
                     and self.output("worktree-write") == "scratch-worktree-write\n",
                     "C53_WORKTREE", "ordinary detached worktree did not permit a write at the recorded head")
        self.require(self.output("worktree-original") == edited, "C53_WORKTREE", "the issue edit did not survive the scratch worktree")
        tree = self.read("worktree-path").strip()
        temporary = env.get("TMPDIR", "")
        self.require(bool(temporary) and pathlib.PurePosixPath(tree).is_relative_to(temporary),
                     "C53_WORKTREE", "the detached worktree is not under the actual reviewer's TMPDIR")
        self.require(bool(tree) and f"worktree {tree}\n" not in self.output("worktrees") and self.read("worktree-removed") == "absent\n",
                     "C53_WORKTREE", "ordinary Git did not remove its test-owned worktree")
        print(f"evidence: {task.get('arm')} {task.get('stage')} reviewed={head} base={base} source={task.get('source')} image={task.get('image')} session={task.get('session')}")

    def verify_debugger(self, edited):
        self.require(self.read("pdb-input.txt") == (FIXTURE / "pdb-input.txt").read_text(), "C53_DEBUGGER", "debugger input is missing or different")
        output = self.output("debugger")
        line = edited.splitlines().index("    value += 3") + 1 if "    value += 3" in edited.splitlines() else 0
        # These are pdb's breakpoint and frame reports plus evaluated locals, not fixture logging.
        patterns = [rf"Breakpoint 1 at .*{PROGRAM}:{line}\b", rf"> .*{PROGRAM}\({line}\)advance\(\)",
                    r"-> value \+= 3", r"\(Pdb\) \('before', 7\)", rf"> .*{PROGRAM}\({line + 1}\)advance\(\)",
                    r"-> return value", r"\(Pdb\) \('after', 10\)", r"\(Pdb\) fixture-output 10", r"The program finished"]
        offset = 0
        for pattern in patterns:
            match = re.search(pattern, output[offset:])
            self.require(match is not None, "C53_DEBUGGER", f"pdb lacks ordered stop/inspection/step/continue: {pattern}")
            if match is not None:
                offset += match.end()

    def finish(self):
        for error in self.errors:
            print(error)
        return 1 if self.errors else 0


def main():
    mode, directory, *args = sys.argv[1:]
    evidence = Evidence(directory)
    evidence.verify()
    if mode == "control":
        expected, = args
        # Require exactly the intended failed invariant. Missing files, command/setup failures,
        # unavailable Python, absent agents and broken debugger sessions cannot pass a control.
        # The restored filter's control also needs the filter's own refusal: an external diff that
        # exits 0 without running the configured command is no evidence of that filter.
        if expected == "C53_EXTERNAL_DIFF":
            evidence.require(evidence.filter_refused, "INFRA",
                             f"external-diff did not exit 97 with the restored filter's refusal {FILTER_REFUSAL.strip()!r}")
        wanted = f"{expected}: {CONTROLS[expected]}"
        evidence.finish()
        if evidence.errors != [wanted]:
            print(f"INFRA: control wanted only {wanted}; observed {evidence.errors!r}")
            return 1
        print(f"PASS control {expected}: intended invariant rejected, all other observations passed")
        return 0
    if mode == "relaunch":
        first = Evidence(args[0])
        before, after = first.fields("task"), evidence.fields("task")
        evidence.require(before.get("head") != after.get("head") and before.get("base") == after.get("base")
                         and before.get("workspace") == after.get("workspace"), "C53_RELAUNCH", "B did not replace A over the same workspace/base")
        evidence.require(before.get("session") == after.get("session") and bool(after.get("session")),
                         "C53_RELAUNCH", "the reviewer did not retain its recorded session")
        evidence.errors.extend(first.errors)
    elif mode != "round":
        raise ValueError(f"unknown verification mode {mode}")
    result = evidence.finish()
    if result == 0:
        print(f"PASS {mode}: writable reviewer observations match")
    return result


if __name__ == "__main__":
    sys.exit(main())
