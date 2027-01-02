import os
import re
import signal
import subprocess
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

TARGETS = {
    "//scripts:child_adoption_test",
    "//scripts:sub_architect_test",
    "//scripts:parent_waits_released_and_closed_test",
    "//scripts:parent_waits_held_boot_test",
    "//scripts:task_copies_test",
    "//scripts:owner_steps_client_planned_test",
    "//scripts:owner_steps_client_cancelled_test",
    "//scripts:owner_steps_client_hosts_test",
    "//scripts:owner_steps_client_older_test",
}


def project_runfiles(source, target, manifest):
    escapes = {"s": " ", "n": "\n", "b": "\\"}
    for line in manifest.read_text().splitlines():
        escaped = line.startswith(" ")
        key, _, value = line.lstrip(" ").partition(" ")
        if escaped:
            key = re.sub(r"\\([snb])", lambda match: escapes[match[1]], key)
        link = target / key
        link.parent.mkdir(parents=True, exist_ok=True)
        if value:
            link.symlink_to(source / key)
        else:
            link.touch()


def run_target(root, scratch, label, command):
    work = scratch / label.split(":", 1)[1]
    work.mkdir()
    runfiles = work / "runfiles"
    workspace = os.environ["TEST_WORKSPACE"]
    project_runfiles(root.parent, runfiles, root / command["manifest"])
    deadline = int(command["argv"][1])
    environment = dict(os.environ, **command["env"])
    for key in command["inherit"]:
        if key in os.environ:
            environment[key] = os.environ[key]
    environment.update(
        TEST_TARGET=label, TEST_TMPDIR=str(work), XML_OUTPUT_FILE=str(work / "test.xml"),
        TEST_UNDECLARED_OUTPUTS_DIR=str(work / "outputs"), TEST_TIMEOUT=str(deadline),
        TEST_SRCDIR=str(runfiles), RUNFILES_DIR=str(runfiles),
        TEST_PREMATURE_EXIT_FILE=str(work / "premature"),
    )
    for key in ("TESTBRIDGE_TEST_ONLY", "TEST_TOTAL_SHARDS", "TEST_SHARD_INDEX",
                "TEST_SHARD_STATUS_FILE", "RUNFILES_MANIFEST_FILE"):
        environment.pop(key, None)
    Path(environment["TEST_UNDECLARED_OUTPUTS_DIR"]).mkdir()
    log = work / "test.log"
    with log.open("w") as output, subprocess.Popen(
        command["argv"], cwd=runfiles / workspace, env=environment,
        stdout=output, stderr=subprocess.STDOUT, start_new_session=True,
    ) as process:
        try:
            status = process.wait(timeout=deadline + 5)
        except subprocess.TimeoutExpired:
            os.killpg(process.pid, signal.SIGTERM)
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                os.killpg(process.pid, signal.SIGKILL)
                process.wait()
            status = 124
    return label, (status, log.read_text(errors="replace"))


def run_targets(root, scratch, commands):
    longest = ("//scripts:child_adoption_test", "//scripts:task_copies_test")
    order = sorted(commands, key=lambda label: longest.index(label) if label in longest else len(longest))
    with ThreadPoolExecutor(max_workers=4) as pool:
        return dict(pool.map(lambda label: run_target(root, scratch, label, commands[label]), order))


def case_outcome(selection, log, sibling_cases=()):
    log = log.translate({22: None, 15: None, 14: None})
    if selection.script.endswith("/parent-waits.sh") and selection.test != "TestParentWaitsTemplate":
        section = re.search(rf"(?m)^== {re.escape(selection.case)}$", log)
        if not section:
            return "missing case start"
        log = log[section.end():]
        others = "|".join(re.escape(part) for part in sibling_cases if part != selection.case)
        if others:
            log = re.split(rf"(?m)^== (?:{others})$", log, 1)[0]
    name = re.escape(selection.test)
    started = len(re.findall(rf"(?m)^=== RUN\s+{name}$", log))
    ends = Counter(re.findall(rf"(?m)^\s*--- (PASS|FAIL|SKIP): {name} \([\d.]+s\)$", log))
    if started == 1 and not ends["PASS"] and re.search(r"(?m)^panic: test timed out", log):
        return "timed out"
    if started == 0:
        return "missing named run"
    if started != 1 or ends != {"PASS": 1}:
        return f"wanted a single passing completion, got {started} starts and {dict(ends)}"
    if selection.test == "TestOwnerStepsClientLive" and f' for the part "{selection.case}" ' not in log:
        return "named run reported another owner part"
    return None
