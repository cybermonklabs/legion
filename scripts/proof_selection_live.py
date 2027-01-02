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


def run_target(root, scratch, label, command):
    work = scratch / label.split(":", 1)[1]
    work.mkdir()
    environment = dict(os.environ, **command["env"])
    environment.update(TEST_TARGET=label, TEST_TMPDIR=str(work), XML_OUTPUT_FILE=str(work / "test.xml"),
                       TEST_UNDECLARED_OUTPUTS_DIR=str(work / "outputs"), TEST_TIMEOUT=command["argv"][1])
    for key in ("TESTBRIDGE_TEST_ONLY", "TEST_TOTAL_SHARDS", "TEST_SHARD_INDEX", "TEST_SHARD_STATUS_FILE"):
        environment.pop(key, None)
    Path(environment["TEST_UNDECLARED_OUTPUTS_DIR"]).mkdir()
    log = work / "test.log"
    with log.open("w") as output, subprocess.Popen(
        command["argv"], cwd=root, env=environment, stdout=output, stderr=subprocess.STDOUT,
        start_new_session=True,
    ) as process:
        try:
            status = process.wait(timeout=65)
        except subprocess.TimeoutExpired:
            os.killpg(process.pid, signal.SIGKILL)
            process.wait()
            status = 124
    return label, (status, log.read_text(errors="replace"))


def run_targets(root, scratch, commands):
    with ThreadPoolExecutor(max_workers=len(commands)) as pool:
        return dict(pool.map(lambda item: run_target(root, scratch, *item), sorted(commands.items())))


def case_outcome(selection, log):
    log = log.translate({22: None, 15: None, 14: None})
    if selection.script.endswith("/parent-waits.sh"):
        section = re.search(rf"(?m)^== {re.escape(selection.case)}$", log)
        if not section:
            return "missing case start"
        log = re.split(r"(?m)^== (?!prerequisites$|broker$|driver$|proof$)[\w-]+$", log[section.end():], 1)[0]
    name = re.escape(selection.test)
    started = len(re.findall(rf"(?m)^=== RUN\s+{name}$", log))
    ends = Counter(re.findall(rf"(?m)^\s*--- (PASS|FAIL|SKIP): {name} \([\d.]+s\)$", log))
    if re.search(r"(?im)^panic: test timed out|^.*deadline.*exceeded", log) and not ends["PASS"]:
        return "timed out"
    if started == 0:
        return "missing named run"
    if started != 1 or ends != {"PASS": 1}:
        return f"wanted a single passing completion, got {started} starts and {dict(ends)}"
    if selection.test == "TestOwnerStepsClientLive" and f' for the part "{selection.case}" ' not in log:
        return "named run reported another owner part"
    return None
