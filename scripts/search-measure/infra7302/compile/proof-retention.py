#!/usr/bin/env python3
import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile
import time


HERE = Path(__file__).resolve().parent
BASELINE_SHA256 = "471f490011ed681cf1d6f22dce276066b6f233c40da82696489929e4496b8409"
HEAD = "bb35e8a1b43db43a382793eb486e8e6938fd0277"
STDOUT = b"synthetic vet stdout\x00\npartial stdout without newline"
STDERR = b"synthetic vet stderr\x00\npartial stderr without newline"
BINARY = b"synthetic code-facts binary\n"
CANARY = b"UNRELATED_FIXTURE_CREDENTIAL_DO_NOT_UPLOAD"
PATCHES = [f"cb-hidden-rows/e-{kind}.patch" for kind in ("issue", "ask", "message", "document", "comment")]
PATCHES += [f"cb-hidden-rows/plans/controls/e-inline-{kind}.patch"
            for kind in ("issue", "ask", "message", "other-project")]


class MissingProgress(AssertionError):
    pass


def require(value, message):
    if not value:
        raise AssertionError(message)


def sha(data):
    return hashlib.sha256(data).hexdigest()


def wait_for(predicate, message, seconds=30):
    end = time.monotonic() + seconds
    while time.monotonic() < end:
        value = predicate()
        if value:
            return value
        time.sleep(0.025)
    raise AssertionError(message)


def config(root):
    path = root / "fixture-config.json"
    return json.loads(path.read_text()) if path.exists() else {}


def stub_store(args):
    root = Path(os.environ["STUB_STORE_ROOT"])
    root.mkdir(parents=True, exist_ok=True)
    if len(args) != 3 or args[0] not in {"put", "get"}:
        return 64
    if args[0] == "get":
        source = root / "objects" / args[1]
        if not source.is_file():
            return 1
        shutil.copyfile(source, args[2])
        return 0
    source, name = Path(args[1]), args[2]
    if name.startswith("/") or any(part in {"", ".", ".."} for part in name.split("/")):
        return 64
    data = source.read_bytes()
    with (root / "puts.jsonl").open("a") as stream:
        stream.write(json.dumps({"source": str(source), "name": name, "sha256": sha(data),
                                 "symlink": source.is_symlink()}) + "\n")
    failure = os.environ.get("STUB_FAIL_MATCH")
    if failure and failure in name:
        sys.stdout.buffer.write(b"partial store response\x00\n")
        sys.stderr.buffer.write(b"owned store refusal\n")
        return 23
    dest = root / "objects" / name
    dest.parent.mkdir(parents=True, exist_ok=True)
    pending = dest.with_name(dest.name + ".part")
    with pending.open("xb") as stream:
        stream.write(data)
    try:
        os.link(pending, dest)
    except FileExistsError:
        return 29
    finally:
        pending.unlink()
    return 0


def receipts(root, event=None, phase=None):
    values = []
    for path in sorted((root / "store/objects").rglob("receipt.json")):
        value = json.loads(path.read_text())
        if (event is None or value["event"] == event) and (phase is None or value["phase"] == phase):
            values.append((path, value))
    return values


def fetch(root, name):
    dest = root / (f"independent-read-{os.getpid()}-" + sha(name.encode()))
    result = subprocess.run([str(root / "rt-store"), "get", name, str(dest)],
                            env=fixture_env(root), capture_output=True, timeout=3)
    require(result.returncode == 0, f"independent get failed for {name}: {result.stderr!r}")
    return dest.read_bytes()


def inspect(root, pair):
    path, expected = pair
    value = json.loads(fetch(root, path.relative_to(root / "store/objects").as_posix()))
    require(value == expected, "independent receipt changed")
    require(value["verdict"] == "no-verdict", "retention invented a test verdict")
    if config(root):
        identity = value["identity"]
        require(identity["actual_head"] == HEAD and identity["expected_head"] == HEAD, "destination binding lost")
        require(identity["measurement_head"] == "1" * 40, "measurement identity lost")
        require(identity["run"]["job_uid"] == "owned-job-uid"
                and identity["run"]["pod_uid"] == "owned-pod-uid", "runner identity lost")
        require(identity["vet_sets"] == "cb-degraded/s2 cb-degraded/request-line cb-hidden-rows/plans control-l control-m control-e control-w code-facts",
                "selected set identity changed")
    files = {}
    for entry in value["files"]:
        if entry["status"] != "present" or entry["store"]["returncode"] != 0:
            continue
        data = fetch(root, entry["object"])
        require(len(data) == entry["bytes"] and sha(data) == entry["sha256"], "payload size/hash changed")
        files[entry["name"]] = data
    return value, files


def observe_order(root):
    settings = config(root)
    steps = root / "out/compile/steps.tsv"
    if not settings or settings.get("failure") or settings.get("control") or not steps.exists():
        return
    started = [line.split("\t")[0] for line in steps.read_text().splitlines() if "\tstart\t" in line]
    if not started:
        return
    wanted = [(phase, "complete") for phase in started[:-1]] + [(started[-1], "start")]
    done = root / "ordering.jsonl"
    checked = {tuple(json.loads(line)) for line in done.read_text().splitlines()} if done.exists() else set()
    for phase, event in wanted:
        if (phase, event) in checked:
            continue
        values = receipts(root, event, phase)
        require(len(values) == 1, f"{phase} {event} was not stored before successor work")
        value = json.loads(fetch(root, values[0][0].relative_to(root / "store/objects").as_posix()))
        require(value["retention_status"] == "complete", f"{phase} {event} storage incomplete")
        require(value["raw_exit"] == (0 if event == "complete" else None), "phase raw exit changed")
        with done.open("a") as stream:
            stream.write(json.dumps([phase, event]) + "\n")


def fake_git(args):
    root = Path(os.environ["FIXTURE_ROOT"])
    observe_order(root)
    if args[:1] == ["-C"]:
        tree, args = Path(args[1]), args[2:]
    else:
        tree = Path.cwd()
    if args[:1] == ["status"]:
        return 0
    if args[:2] == ["rev-parse", "HEAD"]:
        print((HEAD if config(root) else "0" * 40) if tree == root / "tree" else "1" * 40)
        return 0
    if args[:2] == ["rev-parse", "--show-toplevel"]:
        print(os.environ["RT_ROOT"])
        return 0
    if args[:1] == ["apply"]:
        with (root / "git-apply.jsonl").open("a") as stream:
            stream.write(json.dumps(args) + "\n")
        if config(root) and "--check" in args:
            relative = Path(args[-1]).relative_to(Path(os.environ["RT_ROOT"]) / "scripts/search-measure/infra7302").as_posix()
            if relative in PATCHES and config(root).get("refuse_patch") == PATCHES.index(relative) + 1:
                sys.stderr.write("synthetic patch applicability refusal\n")
                return 19
        return 0
    raise AssertionError(f"unexpected fixture git arguments: {args!r}")


def fake_go(args):
    root = Path(os.environ["FIXTURE_ROOT"])
    observe_order(root)
    settings = config(root)
    if args == ["version"]:
        print("go version synthetic")
        return 0
    if args[:1] == ["vet"]:
        counter = root / "vet-count"
        count = int(counter.read_text()) + 1 if counter.exists() else 1
        counter.write_text(str(count))
        with (root / "go-vet.jsonl").open("a") as stream:
            stream.write(json.dumps({"argv": args, "cwd": str(Path.cwd())}) + "\n")
        if count == 2:
            sys.stdout.buffer.write(STDOUT)
            sys.stdout.buffer.flush()
            sys.stderr.buffer.write(STDERR)
            sys.stderr.buffer.flush()
            if not settings or settings["mode"] in {"blocked", "watcher-failure", "control"}:
                child = subprocess.Popen([sys.executable, "-c", "import time;time.sleep(120)"])
                pending = root / "owned-pids.json.part"
                pending.write_text(json.dumps([os.getpid(), child.pid]))
                pending.replace(root / "owned-pids.json")
                while True:
                    time.sleep(0.1)
            if settings["mode"] == "nonzero":
                return 7
        return 0
    if args[:1] == ["build"] and settings:
        (root / "build-invoked").write_text("build\n")
        Path(args[args.index("-o") + 1]).write_bytes(BINARY)
        sys.stdout.buffer.write(b"synthetic build stdout\x00\n")
        sys.stderr.buffer.write(b"synthetic build stderr\x00\n")
        return int(settings.get("build_exit", 0))
    raise AssertionError(f"unexpected fixture go arguments: {args!r}")


def fixture_env(root):
    env = {"PATH": str(root / "bin") + os.pathsep + os.environ["PATH"], "HOME": str(root), "LC_ALL": "C",
           "FIXTURE_ROOT": str(root), "RT_ROOT": str(root / "measure") if config(root) else str(HERE.parents[3]),
           "RT_SECOND_ROOT": str(root / "tree"), "INFRA7302_OUT": str(root / "out"),
           "RT_STORE": str(root / "rt-store"), "STUB_STORE_ROOT": str(root / "store"),
           "PROOF_JOB_NAME": "owned-job", "PROOF_JOB_UID": "owned-job-uid",
           "PROOF_POD_NAME": "owned-pod", "PROOF_POD_UID": "owned-pod-uid",
           "PROOF_NAMESPACE": "owned-namespace", "PROOF_IMAGE": "fixture@sha256:" + "a" * 64}
    if config(root).get("failure"):
        env["STUB_FAIL_MATCH"] = config(root)["failure"]
    return env


def prepare(base, name):
    root = base / name
    root.mkdir()
    (root / "bin").mkdir()
    (root / "out/compile").mkdir(parents=True)
    (root / "tree/packages/envoy/internal/dispatch/api").mkdir(parents=True)
    (root / "tree/packages/envoy/internal/dispatch/accesslog").mkdir(parents=True)
    (root / "out/compile/unrelated-credential").write_bytes(CANARY)
    for name, mode in (("bin/go", "--fake-go"), ("bin/git", "--fake-git"), ("rt-store", "--stub-store")):
        path = root / name
        path.write_text("#!/usr/bin/env python3\nimport os,sys\nos.execv(" + repr(sys.executable) + ", [" +
                        repr(sys.executable) + ", " + repr(str(Path(__file__).resolve())) + ", " + repr(mode) +
                        ", *sys.argv[1:]])\n")
        path.chmod(0o700)
    return root


def prepare_adapter(base, name, mode="complete", **options):
    root = prepare(base, name)
    settings = {"mode": mode, **options}
    (root / "fixture-config.json").write_text(json.dumps(settings))
    harness = root / "measure/scripts/search-measure/infra7302"
    inputs = ["compile/retain.sh", "compile/checkpoint.py", "compile/vet.sh",
              "compile/shared/cb-totals/phase-checkpoint.py", "compile/shared/ci-step/checkpoint.py",
              "cb-keyword-upkeep/code-facts/main.go", "cb-keyword-upkeep/code-facts/BUILD.bazel",
              "cb-degraded/s2/testdata/infra7302_s2_test.go",
              "cb-degraded/s2/testdata/infra7302_trace_test.go",
              "cb-degraded/request-line/testdata/infra7302_request_line_test.go",
              "cb-hidden-rows/plans/testdata/infra7302_hidden_rows_plans_test.go",
              "cb-degraded/s2/controls/pass-drops-project.patch",
              "cb-degraded/request-line/controls/m-line-drops-cause.patch",
              "cb-hidden-rows/plans/controls/e-walk-reads-every-project.patch", *PATCHES]
    for name in inputs:
        dest = harness / name
        dest.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(HERE.parent / name, dest)
    script = harness / "compile/retain.sh"
    source = script.read_text()
    if mode in {"blocked", "watcher-failure"}:
        old = 'watch "$checkpoint_identity"'
        require(source.count(old) == 1, "watcher interval seam is ambiguous")
        source = source.replace(old, 'watch --interval 0.1 "$checkpoint_identity"')
    if options.get("control"):
        prefix, body = source.split("\nstep patch-checks", 1)
        source = prefix + '''
step() {
  local step_name=$1 rc
  shift
  printf '%s\\tstart\\tfixture\\n' "$step_name" >>"$out/steps.tsv"
  "$@" >"$out/$step_name.stdout" 2>"$out/$step_name.stderr"
  rc=$?
  printf '%s\\n' "$rc" >"$out/$step_name.exit"
  return "$rc"
}

step patch-checks''' + body
    script.write_text(source)
    return root, script


def live(pid):
    try:
        return Path(f"/proc/{pid}/stat").read_text().rsplit(") ", 1)[1].split()[0] != "Z"
    except FileNotFoundError:
        return False


def group_members(group):
    values = []
    for path in Path("/proc").glob("[0-9]*/stat"):
        try:
            fields = path.read_text().rsplit(") ", 1)[1].split()
        except FileNotFoundError:
            continue
        if int(fields[2]) == group and fields[0] != "Z":
            values.append(int(path.parent.name))
    return values


def watcher_pid(driver):
    values = []
    for path in Path("/proc").glob("[0-9]*"):
        try:
            fields = (path / "stat").read_text().rsplit(") ", 1)[1].split()
            argv = (path / "cmdline").read_bytes().split(b"\0")
        except FileNotFoundError:
            continue
        if int(fields[1]) == driver and b"watch" in argv and any(arg.endswith(b"/checkpoint.py") for arg in argv):
            values.append(int(path.name))
    require(len(values) == 1, "expected one owned watcher")
    return values[0]


def assert_immutable(root):
    puts = [json.loads(line) for line in (root / "store/puts.jsonl").read_text().splitlines()]
    require(len({value["name"] for value in puts}) == len(puts), "immutable object name reused")
    for value in puts:
        source = Path(value["source"])
        require(source.is_relative_to(root / "out/compile/checkpoints") and not value["symlink"],
                "store read a live output or symlink")
        data = source.read_bytes()
        require(sha(data) == value["sha256"] and CANARY not in data, "snapshot changed or canary uploaded")


def partial(root):
    for pair in reversed(receipts(root, "progress", "vet")):
        files = {entry["name"]: entry for entry in pair[1]["files"]}
        stdout, stderr = files.get("vet.stdout", {}), files.get("vet.stderr", {})
        if (stderr.get("sha256") == sha(STDERR) and stdout.get("store", {}).get("returncode") == 0
                and files.get("sets.tsv", {}).get("bytes", 0) > 0
                and STDOUT in (root / "store/objects" / stdout["object"]).read_bytes()):
            return pair
    return None


def old_blocked_case(base, baseline):
    data = baseline.read_bytes()
    require(sha(data) == BASELINE_SHA256, "accepted complete command identity changed")
    root = prepare(base, "old-blocked")
    (root / "accepted-command.sh").write_bytes(data)
    source = data.decode()
    require(source.count("out=/work/out\n") == 1, "baseline output seam is ambiguous")
    fixture = root / "fixture.sh"
    fixture.write_text(source.replace("out=/work/out\n", 'out="$INFRA7302_OUT"\n'))
    with (root / "console.stdout").open("wb") as stdout, (root / "console.stderr").open("wb") as stderr:
        driver = subprocess.Popen(["bash", str(fixture)], env=fixture_env(root), stdout=stdout, stderr=stderr,
                                  start_new_session=True)
        try:
            wait_for(lambda: (root / "owned-pids.json").exists(), "fake second API vet did not block")
            pids = json.loads((root / "owned-pids.json").read_text())
            require(driver.poll() is None and all(live(pid) for pid in pids), "fake long vet was not live")
            require(STDOUT in (root / "out/compile/vet.stdout").read_bytes(), "local vet stdout missing")
            require(STDERR in (root / "out/compile/vet.stderr").read_bytes(), "local vet stderr missing")
            require(b"cb-degraded/s2\texit 0\t" in (root / "out/compile/sets.tsv").read_bytes(), "completed first set missing")
            observation = {"driver_live": True, "owned_pids": pids, "stdout_local": True, "stderr_local": True,
                           "sets_local": True, "stdout_live": STDOUT in (root / "console.stdout").read_bytes(),
                           "stderr_live": STDERR in (root / "console.stderr").read_bytes(), "remote_receipts": len(receipts(root)),
                           "accepted_command_sha256": sha(data), "fixture_sha256": sha(fixture.read_bytes())}
            (root / "before-observation.json").write_text(json.dumps(observation, indent=2) + "\n")
            if not receipts(root, "progress", "vet"):
                raise MissingProgress("blocked vet has no independently retrievable progress; separate local streams and sets.tsv exist")
            raise AssertionError("unchanged whole-vet redirection unexpectedly retained progress")
        finally:
            os.killpg(driver.pid, signal.SIGKILL)
            driver.wait(timeout=3)
            (root / "driver.exit").write_text(str(driver.returncode) + "\n")


def blocked_case(base, watcher_failure=False, control=False):
    name = "bypass-control" if control else "watcher-failure" if watcher_failure else "blocked"
    sources = [HERE / leaf for leaf in ("retain.sh", "checkpoint.py", "proof-retention.py")]
    before = {path: path.read_bytes() for path in sources}
    root, script = prepare_adapter(base, name, mode="control" if control else "watcher-failure" if watcher_failure else "blocked",
                                   control=control)
    unrelated = subprocess.Popen([sys.executable, "-c", "import time;time.sleep(120)"], start_new_session=True)
    group = None
    with (root / "console.stdout").open("wb") as stdout, (root / "console.stderr").open("wb") as stderr:
        driver = subprocess.Popen(["bash", str(script)], env=fixture_env(root), stdout=stdout, stderr=stderr,
                                  start_new_session=True)
        try:
            wait_for(lambda: (root / "owned-pids.json").exists(), "second synthetic API vet did not start")
            pids = json.loads((root / "owned-pids.json").read_text())
            group = os.getpgid(pids[0])
            if control:
                if not receipts(root, "start", "vet"):
                    raise MissingProgress("adapter bypass has no independently retrievable START or partial streams")
                raise AssertionError("retention bypass escaped")
            require(group not in {os.getpgrp(), driver.pid, unrelated.pid}, "long command has no separate owned group")
            starts = receipts(root, "start", "vet")
            require(len(starts) == 1, "vet START missing")
            value, files = inspect(root, starts[0])
            require(value["raw_exit"] is None and value["phase_status"] == "incomplete", "START invented an exit")
            require(len(files["patch-checks.tsv"].splitlines()) == 10, "nine patch results not retained before vet")
            progress = wait_for(lambda: partial(root), "partial sets and two streams not retained")
            value, files = inspect(root, progress)
            require(STDOUT in files["vet.stdout"] and files["vet.stderr"] == STDERR, "raw separate streams changed")
            require(b"cb-degraded/s2\texit 0\t" in files["sets.tsv"], "completed set missing in progress")
            require(b"measure commit " in files["identity.txt"], "vet identity not retained")
            require(STDOUT in (root / "console.stdout").read_bytes(), "stdout was not live")
            require(STDERR in (root / "console.stderr").read_bytes(), "stderr was not live")
            require(driver.poll() is None and all(live(pid) for pid in pids), "partial proof did not observe blocked work")
            if watcher_failure:
                watcher = watcher_pid(driver.pid)
                os.kill(driver.pid, signal.SIGSTOP)
                phase = next((root / "out/compile/checkpoints").glob("*/vet"))
                phase.rename(phase.with_name("vet-before-fault"))
                phase.write_text("owned watcher filesystem failure\n")
                with (root / "out/compile/vet.stdout").open("ab") as stream:
                    stream.write(b"trigger watcher snapshot\n")
                wait_for(lambda: not live(watcher), "watcher did not fail after filesystem error", seconds=18)
                require(all(live(pid) for pid in pids), "watcher error changed the running workload")
                os.kill(driver.pid, signal.SIGTERM)
                os.kill(driver.pid, signal.SIGCONT)
            else:
                driver.send_signal(signal.SIGTERM)
            require(driver.wait(timeout=20) == 143, "driver interruption exit changed")
            require(not receipts(root, "complete", "vet"), "interrupted vet gained completion")
            require(not (root / "out/compile/vet.exit").exists(), "interrupted phase gained exit")
            require(not (root / "build-invoked").exists(), "interrupted vet ran successor build")
            require(not group_members(group), "owned command or stream collector survived interruption")
            require(unrelated.poll() is None, "cleanup signalled unrelated process")
            if watcher_failure:
                require((root / "out/compile/durability.exit").exists(), "watcher failure not marked incomplete")
            else:
                ended = receipts(root, "interrupted", "vet")
                require(len(ended) == 1, "interruption receipt missing")
                value, _ = inspect(root, ended[0])
                require(value["raw_exit"] is None and value["cleanup"]["live_processes"] == [], "interruption invented verdict")
            inspect(root, progress)
            inspect(root, receipts(root, "complete", "patch-checks")[0])
            (root / "observation.json").write_text(json.dumps({"driver_exit": driver.returncode, "owned_pids": pids,
                "owned_group": group, "remaining": group_members(group), "stdout_live": True, "stderr_live": True,
                "partial_independently_read": True, "prior_completion_independently_read_after_interrupt": True}, indent=2) + "\n")
            if not watcher_failure:
                assert_immutable(root)
        finally:
            if driver.poll() is None:
                os.kill(driver.pid, signal.SIGCONT)
                os.killpg(driver.pid, signal.SIGKILL)
                driver.wait(timeout=3)
            if group is not None:
                try:
                    os.killpg(group, signal.SIGKILL)
                except ProcessLookupError:
                    pass
            unrelated.terminate()
            unrelated.wait(timeout=3)
            require(all(path.read_bytes() == data for path, data in before.items()), "control changed source bytes")
            (root / "restoration.json").write_text(json.dumps({str(path): sha(data) for path, data in before.items()}, indent=2) + "\n")
    print(f"PASS {name}: live separate streams/sets retained before interruption; prior completion readable; owned cleanup; no invented exit")


def completed_case(base, name, mode="complete", expected=0, **options):
    root, script = prepare_adapter(base, name, mode=mode, **options)
    result = subprocess.run(["bash", str(script)], env=fixture_env(root), capture_output=True, timeout=90)
    (root / "console.stdout").write_bytes(result.stdout)
    (root / "console.stderr").write_bytes(result.stderr)
    (root / "driver.exit").write_text(str(result.returncode) + "\n")
    require(result.returncode == expected, f"driver exit {result.returncode} != raw {expected}: {result.stderr!r}")
    out = root / "out/compile"
    calls = [json.loads(line) for line in (root / "git-apply.jsonl").read_text().splitlines()]
    checked = [Path(call[-1]).relative_to(root / "measure/scripts/search-measure/infra7302").as_posix()
               for call in calls[:options.get("refuse_patch", 9)]]
    require(checked == PATCHES[:len(checked)] and all("--check" in call for call in calls[:len(checked)]), "nine patch order changed")
    if options.get("refuse_patch"):
        require(not (root / "vet-count").exists() and not (root / "build-invoked").exists(), "patch refusal did not stop")
        require(len((out / "patch-checks.tsv").read_text().splitlines()) == options["refuse_patch"] + 1, "patch precedence changed")
        value, files = inspect(root, receipts(root, "complete", "patch-checks")[0])
        require(value["raw_exit"] == 19 and b"synthetic patch applicability refusal" in files["patch-checks.stderr"], "patch raw evidence lost")
    else:
        commands = [json.loads(line)["argv"] for line in (root / "go-vet.jsonl").read_text().splitlines()]
        require(len(commands) == 9 and commands.count(["vet", "./internal/dispatch/api"]) == 7, "seven API vets not preserved")
        require(commands.count(["vet", "./internal/dispatch/accesslog"]) == 1, "additional accesslog vet omitted")
        require(commands.count(["vet", "./main.go"]) == 1, "standalone vet omitted")
        require((out / "vet.exit").read_text() == ("7\n" if mode == "nonzero" else "0\n"), "raw vet exit changed")
        require((root / "build-invoked").exists() == (mode != "nonzero"), "build-vet precedence changed")
        require(sum("-R" in call for call in calls) == 4, "four normal control reversals changed")
        require(len((out / "sets.tsv").read_text().splitlines()) == 8, "selected sets changed")
        if mode != "nonzero":
            require((out / "code-facts-build.exit").read_text() == str(options.get("build_exit", 0)) + "\n", "raw build exit changed")
            _, build_files = inspect(root, receipts(root, "complete", "code-facts-build")[0])
            require(build_files["code-facts-build.stdout"] == b"synthetic build stdout\x00\n", "build stdout changed")
            require(build_files["code-facts-build.stderr"] == b"synthetic build stderr\x00\n", "build stderr changed")
        if expected == 0:
            require(int((out / "code-facts.bytes").read_text()) == len(BINARY), "binary byte identity missing")
            require((out / "final-status.txt").read_bytes() == b"", "final clean status missing")
            _, files = inspect(root, receipts(root, "complete", "final-status")[0])
            require(files["code-facts-build.exit"] == b"0\n" and files["vet.exit"] == b"0\n", "prior statuses missing")
    failure = options.get("failure")
    if failure:
        require((out / "durability.exit").exists(), "store failure not recorded separately")
        local = [json.loads(path.read_text()) for path in (out / "checkpoints").rglob("receipt.json")]
        outcomes = [entry["store"] for receipt in local for entry in receipt["files"] if entry.get("store")]
        outcomes += [json.loads(path.read_text()) for path in (out / "checkpoints").rglob("receipt-store.json")]
        refused = [value for value in outcomes if value["returncode"] == 23]
        require(refused, "exact store exit lost")
        require(all(base64.b64decode(value["stdout_base64"]) == b"partial store response\x00\n"
                    and base64.b64decode(value["stderr_base64"]) == b"owned store refusal\n" for value in refused), "store streams changed")
        refused_receipts = [path for path in (out / "checkpoints").rglob("receipt-store.json")
                            if json.loads(path.read_text())["returncode"] == 23]
        for path in refused_receipts:
            object_name = json.loads(path.read_text())["object"]
            require(not (root / "store/objects" / object_name).exists(), "failed receipt was called durable")
        if "vet.stdout" in failure:
            completed = next(value for value in local if value["phase"] == "vet" and value["event"] == "complete")
            require(completed["raw_exit"] == 7 and completed["retention_status"] == "incomplete",
                    "raw nonzero/store failure distinction lost")
    else:
        require(not (out / "durability.exit").exists(), "successful store marked incomplete")
        assert_immutable(root)
    require(not list((root / "tree").rglob("infra7302*")), "normal copies were not removed")
    print(f"PASS {name}: driver raw {expected}; complete selected workload/precedence; store fault remains separate")


def wrong_input_case(base):
    root = base / "wrong-input"
    root.mkdir()
    result = subprocess.run(["bash", str(HERE / "retain.sh"), "unexpected"], capture_output=True, timeout=3)
    (root / "stdout").write_bytes(result.stdout)
    (root / "stderr").write_bytes(result.stderr)
    require(result.returncode == 64, "wrong adapter input not refused before work")
    print("PASS wrong-input: unexpected argument refused with exit 64")


def main():
    for mode, action in (("--stub-store", stub_store), ("--fake-git", fake_git), ("--fake-go", fake_go)):
        if len(sys.argv) > 1 and sys.argv[1] == mode:
            return action(sys.argv[2:])
    parser = argparse.ArgumentParser()
    parser.add_argument("--evidence-parent", type=Path, required=True)
    parser.add_argument("--case", choices=("old-blocked", "adapter"), default="adapter")
    parser.add_argument("--baseline-command", type=Path)
    parser.add_argument("--control", choices=("bypass",))
    args = parser.parse_args()
    base = Path(tempfile.mkdtemp(prefix="compile-retention-proof.", dir=args.evidence_parent))
    print(f"evidence: {base}", flush=True)
    try:
        if args.case == "old-blocked":
            require(args.baseline_command is not None, "old-blocked requires --baseline-command")
            old_blocked_case(base, args.baseline_command)
            return 2
        if args.control:
            blocked_case(base, control=True)
            raise AssertionError("bypass control escaped")
        completed_case(base, "sequential-complete")
        blocked_case(base)
        completed_case(base, "exact-nonzero", mode="nonzero", expected=7)
        completed_case(base, "nonzero-store-failure", mode="nonzero", expected=7, failure="/vet/000001-complete/vet.stdout")
        completed_case(base, "start-store-failure", mode="nonzero", expected=7, failure="/vet/000000-start/receipt.json")
        completed_case(base, "completion-store-failure", failure="/vet/000001-complete/receipt.json")
        completed_case(base, "patch-refusal", expected=19, refuse_patch=3)
        completed_case(base, "build-nonzero", expected=11, build_exit=11)
        blocked_case(base, watcher_failure=True)
        wrong_input_case(base)
        try:
            blocked_case(base, control=True)
        except MissingProgress as error:
            print(f"PASS rejected bypass: {error}")
        else:
            raise AssertionError("bypass control escaped")
        print("PASS all adapter-specific synthetic cases")
        return 0
    except MissingProgress as error:
        print(f"{'REJECTED bypass' if args.control else 'RED'} {error}", file=sys.stderr)
        return 1
    except (AssertionError, KeyError, OSError, ValueError, subprocess.TimeoutExpired) as error:
        print(f"FAIL {error}", file=sys.stderr)
        return 2 if args.control or args.case == "old-blocked" else 1


if __name__ == "__main__":
    sys.exit(main())
