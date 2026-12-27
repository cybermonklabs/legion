"""Check the Job's fixture step against a fake rule graph and a fake `bazel` (milliseconds to seconds)."""

import contextlib
import ctypes
import fcntl
import importlib.util
import json
import os
import select
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from contextlib import chdir
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("daemon_go_job_fixtures", HERE / "daemon-go-job-fixtures.py")
fixtures = importlib.util.module_from_spec(spec)
spec.loader.exec_module(fixtures)

CLI = "//packages/daemon/cmd/legion"
DAEMON = "//packages/daemon/cmd/legiond:legiond"
CLI_ENV = {
    "LEGION_TEST_FIXTURE_CLI": "$(rlocationpath :legion_cli_fixture)",
    "LEGION_TEST_FIXTURE_DAEMON": "$(rlocationpath //packages/daemon/cmd/legiond)",
}
CLI_DATA = [f"{CLI}:legion_cli_fixture", DAEMON]


def rule(name, kind, env, data):
    attrs = [
        {"name": "env", "stringDictValue": [{"key": key, "value": value} for key, value in env.items()]},
        {"name": "data", "stringListValue": data},
    ]
    return json.dumps({"type": "RULE", "rule": {"name": name, "ruleClass": kind, "attribute": attrs}})


def wrapped_cli(env=CLI_ENV, data=CLI_DATA):
    return fixtures.RuleGraph([
        rule(f"{CLI}:legion_test_inner", "go_test_binary", env, data),
        rule(f"{CLI}:legion_test", "service_test", {}, []),
    ])


class StepPackagesTest(unittest.TestCase):
    def test_resolves_an_import_path_from_go_list(self):
        package = "example.org/project/database"
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp).resolve()
            database = root / "database"
            database.mkdir()
            command = ["go", "-C", ".", "list", "-find", "-f", "{{.Dir}}", package]
            result = subprocess.CompletedProcess(command, 0, stdout=f"{database}\n")
            with chdir(root), mock.patch.object(subprocess, "run", return_value=result) as go:
                groups = fixtures.step_packages([{"dir": ".", "packages": [package]}])
            self.assertEqual([call.args[0] for call in go.call_args_list], [command])
        self.assertEqual(groups, [{package: "//database"}])


class FixtureLabelsTest(unittest.TestCase):
    def test_a_wrapped_test_declares_its_fixtures_on_its_inner_binary(self):
        notices = []
        catalogs, errors = fixtures.fixture_labels(wrapped_cli(), {CLI}, notices)
        self.assertEqual(notices, [])
        self.assertEqual(dict(errors), {})
        self.assertEqual(
            {key: sorted(labels) for key, labels in catalogs[CLI].items()},
            {"LEGION_TEST_FIXTURE_CLI": [(f"{CLI}:legion_cli_fixture",)],
             "LEGION_TEST_FIXTURE_DAEMON": [(DAEMON,)]},
        )

    def test_a_shell_binary_does_not_declare_fixtures(self):
        graph = fixtures.RuleGraph([
            rule(f"{CLI}:helper", "sh_binary",
                 {"LEGION_TEST_FIXTURE_HELPER": "$(rlocationpath :helper_fixture)"},
                 [f"{CLI}:helper_fixture"]),
        ])
        catalogs, _ = fixtures.fixture_labels(graph, {CLI}, [])
        self.assertEqual(dict(catalogs), {})

    def test_each_spelling_of_a_main_repository_label_matches_data(self):
        for spelling in ("//packages/daemon/cmd/legiond", "@//packages/daemon/cmd/legiond",
                         "@@//packages/daemon/cmd/legiond", DAEMON, f"@@{DAEMON}"):
            with self.subTest(spelling=spelling):
                notices = []
                env = {"LEGION_TEST_FIXTURE_DAEMON": f"$(rlocationpath {spelling})"}
                catalogs, _ = fixtures.fixture_labels(wrapped_cli(env, [DAEMON]), {CLI}, notices)
                self.assertEqual(notices, [])
                self.assertEqual(sorted(catalogs[CLI]["LEGION_TEST_FIXTURE_DAEMON"]), [(DAEMON,)])

    def test_a_label_is_written_in_full_form(self):
        cases = {
            ":t": "//x:t", "t": "//x:t", "//a/b": "//a/b:b", "//a:t": "//a:t", "@//a": "//a:a",
            "@@//a:t": "//a:t", "@r//a": "@r//a:a", "@r//:t": "@r//:t", "@r": "@r//:r", "@@r": "@@r//:r",
        }
        for label, want in cases.items():
            with self.subTest(label=label):
                self.assertEqual(fixtures.runfile_label(label, "//x"), want)


class SuppliedFixtureTest(unittest.TestCase):
    def test_exports_only_the_quality_path_checked_by_the_operating_system(self):
        key = "QUALITY_TEST_BINARY"
        package = "//"
        label = f"{package}:quality"
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            executable = root / "quality"
            executable.write_text("#!/bin/sh\nexit 0\n")
            executable.chmod(0o755)
            symlink = root / "linked-quality"
            symlink.symlink_to(executable)
            non_executable = root / "non-executable"
            non_executable.write_text("not executable\n")
            non_executable.chmod(0o644)
            for shape, value, usable in (
                ("relative", os.path.relpath(executable), False),
                ("non-executable", str(non_executable), False),
                ("empty", "", False),
                ("directory", str(root), False),
                ("absolute executable", str(executable), True),
                ("symlink to an executable", str(symlink), True),
                ("trailing slash", f"{executable}/", False),
                ("trailing dot", f"{executable}/.", False),
                ("interior dot", f"{root}/./quality", True),
            ):
                with self.subTest(shape=shape):
                    binding = fixtures.FixtureBinding(
                        variables={key: (label,)},
                        supplied={key: fixtures.SuppliedFixture(value, [package])},
                        targets=[],
                        errors=[],
                    )
                    errors = []
                    with mock.patch.object(os, "stat", wraps=os.stat) as stat, mock.patch.object(
                        os, "access", wraps=os.access
                    ) as access:
                        env = fixtures.step_env(binding, {}, root, errors, "")
                    if not usable:
                        self.assertEqual(env, b"")
                        self.assertTrue(errors)
                        continue
                    self.assertEqual(errors, [])
                    self.assertEqual(env, os.fsencode(f"{key}={value}\0"))
                    exported = env.split(b"=", 1)[1][:-1]
                    self.assertEqual([os.fsencode(call.args[0]) for call in stat.call_args_list], [exported])
                    self.assertEqual([os.fsencode(call.args[0]) for call in access.call_args_list], [exported])

    def supplied_env(self, key, value, root):
        package = "//"
        binding = fixtures.FixtureBinding(
            variables={key: ("//:fixture",)},
            supplied={key: fixtures.SuppliedFixture(value, [package])},
            targets=[],
            errors=[],
        )
        errors = []
        env = fixtures.step_env(binding, {}, root, errors, "")
        return env, errors

    def test_rejects_a_supplied_relative_path_that_escapes_runfiles(self):
        key = "LEGION_TEST_POSTGRES16"
        with tempfile.TemporaryDirectory() as temp:
            parent = Path(temp)
            root = parent / "runfiles"
            root.mkdir()
            executable = parent / "postgres"
            executable.touch(mode=0o755)
            env, errors = self.supplied_env(key, "../postgres", root)
        self.assertEqual(env, b"")
        self.assertEqual(len(errors), 1)
        self.assertIn("does not name usable files", errors[0])

    def test_accepts_both_executables_in_a_gh_pilot_override(self):
        key = "GH_PILOT_TEST_BIN"
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            programs = [root / "pilot", root / "helper"]
            for path in programs:
                path.touch(mode=0o755)
            value = os.pathsep.join(map(str, programs))
            env, errors = self.supplied_env(key, value, root)
            self.assertEqual(errors, [])
            self.assertEqual(env, os.fsencode(f"{key}={value}\0"))
            programs[1].chmod(0o644)
            env, errors = self.supplied_env(key, value, root)
        self.assertEqual(env, b"")
        self.assertEqual(len(errors), 1)
        self.assertIn("does not name usable files", errors[0])

    def test_uses_the_working_directory_when_no_bazel_root_exists(self):
        key = "LEGION_TEST_POSTGRES16"
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp).resolve()
            executable = root / "postgres"
            executable.touch(mode=0o755)
            # Keep this case about choosing the root, not about validating relative paths.
            with chdir(root), mock.patch.object(
                fixtures, "supplied_fixture_paths", return_value=[executable]
            ) as candidates:
                env, errors = self.supplied_env(key, "postgres", None)
            candidates.assert_called_once_with(key, "postgres", ["//"], root)
        self.assertEqual(errors, [])
        self.assertEqual(env, os.fsencode(f"{key}=postgres\0RUNFILES_DIR={root}\0"))


FAKE_BAZEL = """\
import fcntl, json, os, signal, subprocess, sys, time
root = os.environ["FAKE_BAZEL_ROOT"]
with open(os.path.join(root, "argv.jsonl"), "a") as log:
    log.write(json.dumps(sys.argv[1:]) + "\\n")
command = next(arg for arg in sys.argv[1:] if not arg.startswith("-"))
signal.signal(signal.SIGINT, lambda *_: sys.exit(130))

def ready():
    fd = int(os.environ["FAKE_BAZEL_READY_FD"])
    os.write(fd, b"1")
    os.close(fd)

if command == "build" and os.environ.get("FAKE_BAZEL_STUCK"):
    signal.signal(signal.SIGINT, signal.SIG_IGN)
    pid = os.path.join(root, "server", "server.pid.txt")
    held = os.environ.get("FAKE_SERVER_PLAIN") and os.path.exists(pid)
    if os.path.exists(pid):
        os.remove(pid)
    marker = [] if os.environ.get("FAKE_SERVER_PLAIN") else [f"--output_base={root}"]
    with open(os.path.join(root, "servers"), "a") as servers:
        fcntl.flock(servers, fcntl.LOCK_EX)
        server = subprocess.Popen([sys.executable, os.path.join(root, "server.py"), root, *marker],
                                  stdout=subprocess.DEVNULL if held else subprocess.PIPE)
        servers.write(f"{server.pid}\\n")
    if not held:
        with server.stdout:
            if server.stdout.readline() != b"ready\\n":
                sys.exit("fake Bazel server exited before becoming ready")
    ready()
    time.sleep(300)
with open(os.path.join(root, "lock"), "a") as lock:
    try:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        ready()
        fcntl.flock(lock, fcntl.LOCK_EX)
    else:
        ready()
    if command == "build":
        time.sleep(float(os.environ.get("FAKE_BAZEL_SLEEP", "0")))
        sys.exit(int(os.environ.get("FAKE_BAZEL_STATUS", "0")))
    if command == "info":
        print(root)
"""

FAKE_SERVER = """\
import fcntl, os, sys, time
root = sys.argv[1]
lock = open(os.path.join(root, "lock"), "a")
fcntl.flock(lock, fcntl.LOCK_EX)
os.makedirs(os.path.join(root, "server"), exist_ok=True)
with open(os.path.join(root, "server", "server.pid.txt"), "w") as pid:
    pid.write(str(os.getpid()))
print("ready", flush=True)
time.sleep(300)
"""


class RecordingNotices(list):
    def __init__(self, log):
        super().__init__()
        self.log = log
        self.calls_before = []

    def append(self, notice):
        self.calls_before.append(len(self.log.read_text().splitlines()))
        super().append(notice)


def running(pid):
    try:
        stat = Path(f"/proc/{pid}/stat").read_text()
    except (FileNotFoundError, ProcessLookupError):
        return False
    return stat.rsplit(")", 1)[1].split()[0] != "Z"


PR_SET_CHILD_SUBREAPER = 36
PR_GET_CHILD_SUBREAPER = 37


@contextlib.contextmanager
def subreaper():
    prctl = ctypes.CDLL(None, use_errno=True).prctl
    previous = ctypes.c_int()
    if prctl(PR_GET_CHILD_SUBREAPER, ctypes.byref(previous), 0, 0, 0):
        error = ctypes.get_errno()
        raise OSError(error, f"prctl(PR_GET_CHILD_SUBREAPER): {os.strerror(error)}")
    try:
        if prctl(PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0):
            error = ctypes.get_errno()
            raise OSError(error, f"prctl(PR_SET_CHILD_SUBREAPER): {os.strerror(error)}")
        yield
    finally:
        if prctl(PR_SET_CHILD_SUBREAPER, previous.value, 0, 0, 0):
            error = ctypes.get_errno()
            raise OSError(error, f"restoring prctl(PR_SET_CHILD_SUBREAPER): {os.strerror(error)}")


class BuildOutputsTest(unittest.TestCase):
    targets = [f"{CLI}:legion_cli_fixture", DAEMON]

    def build(self, status=0, sleep=0, stuck=False, plain=False):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            (root / "bazel.py").write_text(FAKE_BAZEL)
            (root / "server.py").write_text(FAKE_SERVER)
            log = root / "argv.jsonl"
            log.touch()
            settings = {"FAKE_BAZEL_ROOT": temp, "FAKE_BAZEL_STATUS": str(status), "FAKE_BAZEL_SLEEP": str(sleep)}
            if stuck:
                settings["FAKE_BAZEL_STUCK"] = "1"
            if plain:
                settings["FAKE_SERVER_PLAIN"] = "1"
            notices = RecordingNotices(log)
            limits = [mock.patch.object(fixtures, name, seconds, create=True)
                      for name, seconds in (("BUILD_TIMEOUT", 1), ("STOP_TIMEOUT", 1), ("BAZEL_TIMEOUT", 2))]
            popen = fixtures.subprocess.Popen
            launching = threading.Lock()
            stopping = threading.Event()
            clients = []

            def start(command, **kwargs):
                try:
                    with contextlib.ExitStack() as aborted:
                        read, write = os.pipe()
                        try:
                            try:
                                with launching:
                                    if stopping.is_set():
                                        self.fail(f"the test is stopping and starts no fake Bazel: {command}")
                                    client = popen(command, env={**os.environ, "FAKE_BAZEL_READY_FD": str(write)},
                                                   pass_fds=(write,), start_new_session=True, **kwargs)
                                    clients.append(client)
                                    for pipe in (client.stdin, client.stdout, client.stderr):
                                        if pipe is not None:
                                            aborted.callback(pipe.close)
                            finally:
                                os.close(write)
                            if not select.select([read], [], [], 10)[0] or os.read(read, 1) != b"1":
                                if stopping.is_set():
                                    self.fail(f"the test stopped fake Bazel before it was ready: {command}")
                                self.fail(f"fake Bazel did not become ready: {command}")
                        finally:
                            os.close(read)
                        aborted.pop_all()
                        return client
                except AssertionError:
                    raise
                except Exception as error:
                    self.fail(f"could not launch or read readiness from fake Bazel {command}: "
                              f"{type(error).__name__}: {error}")

            outcome = {}

            def work():
                try:
                    outcome["paths"] = fixtures.build_outputs(
                        [sys.executable, str(root / "bazel.py")], [], self.targets, notices)
                except Exception as error:
                    outcome["error"] = error

            worker = threading.Thread(target=work, daemon=True)
            failures = []

            def record(operation, error):
                failures.append(f"{operation}: {type(error).__name__}: {error}")

            def attempt(operation, action, exited=()):
                try:
                    return action()
                except exited:
                    return None
                except BaseException as error:
                    record(operation, error)
                    return None

            def snapshot():
                with open(root / "servers", "a+") as servers:
                    deadline = time.monotonic() + fixtures.STOP_TIMEOUT
                    while True:
                        try:
                            fcntl.flock(servers, fcntl.LOCK_EX | fcntl.LOCK_NB)
                            break
                        except BlockingIOError:
                            if time.monotonic() >= deadline:
                                self.fail("the fake Bazel server registry stayed locked during teardown")
                            time.sleep(0.01)
                    servers.seek(0)
                    self.servers = [int(pid) for pid in servers.read().split()]
                    self.alive = [pid for pid in self.servers if running(pid)]

            def reap_group(pgid):
                deadline = time.monotonic() + fixtures.STOP_TIMEOUT
                signal_attempted = False
                while True:
                    try:
                        pid, _ = os.waitpid(-pgid, os.WNOHANG)
                    except ChildProcessError:
                        return
                    except BaseException as error:
                        record(f"checking or reaping process group {pgid}", error)
                        return
                    if pid:
                        continue
                    if not signal_attempted:
                        signal_attempted = True
                        attempt(f"killing process group {pgid}",
                                lambda: os.killpg(pgid, signal.SIGKILL), (ProcessLookupError,))
                    if time.monotonic() >= deadline:
                        self.fail(f"owned process group {pgid} still has an unreaped live child after teardown")
                    time.sleep(0.01)

            with mock.patch.dict(os.environ, settings), open(os.devnull, "w") as quiet, \
                    mock.patch.object(sys, "stderr", quiet), limits[0], limits[1], limits[2], \
                    mock.patch.object(fixtures.subprocess, "Popen", start), subreaper():
                try:
                    worker.start()
                    worker.join(30)
                    ended = not worker.is_alive()
                finally:
                    with launching:
                        stopping.set()
                    attempt("reading the server registry and taking its first liveness snapshot", snapshot)
                    for client in clients:
                        attempt(f"killing client {client.pid}", client.kill, (ProcessLookupError,))
                    for client in clients:
                        attempt(f"reaping client {client.pid}",
                                lambda client=client: client.wait(timeout=fixtures.STOP_TIMEOUT),
                                (ChildProcessError,))
                    for pgid in {client.pid for client in clients}:
                        attempt(f"cleaning process group {pgid}", lambda pgid=pgid: reap_group(pgid))
                    attempt("joining the fixture worker after teardown", lambda: worker.join(30))
                    if worker.is_alive():
                        failures.append("the fixture step still ran 30 s after teardown tried to stop its fake Bazel")
                    if failures:
                        if isinstance(outcome.get("error"), AssertionError):
                            record("fixture worker", outcome["error"])
                        self.fail("fake Bazel cleanup failed:\n" + "\n".join(failures))
                if isinstance(outcome.get("error"), AssertionError):
                    raise outcome["error"]
                self.assertTrue(ended, "the fixture step did not finish within its 30 s wait")
            calls = [json.loads(line) for line in log.read_text().splitlines()]
            return calls, notices, ended

    def test_the_inputs_build_in_parallel_and_the_fixtures_link_one_at_a_time(self):
        calls, notices, _ = self.build()
        self.assertEqual(notices, [])
        builds = [argv for argv in calls if argv[0] == "build"]
        self.assertEqual(len(builds), 2)
        first, second = builds
        self.assertIn("--output_groups=compilation_outputs", first)
        self.assertNotIn("--jobs=1", first)
        self.assertIn("--jobs=1", second)
        self.assertNotIn("--output_groups=compilation_outputs", second)
        for argv in builds:
            self.assertIn("--spawn_strategy=local", argv)
            self.assertEqual(argv[-len(self.targets):], self.targets)

    def test_a_failed_build_is_named_in_a_notice(self):
        _, notices, _ = self.build(status=42)
        self.assertEqual(len(notices), 2)
        for notice in notices:
            self.assertIn("exited 42", notice)

    def test_a_build_that_does_not_end_is_stopped_and_named(self):
        start = time.monotonic()
        _, notices, ended = self.build(sleep=60)
        self.assertTrue(ended)
        self.assertLess(time.monotonic() - start, 30)
        self.assertEqual(len(notices), 2)
        for notice in notices:
            self.assertIn("did not finish in 1 s", notice)

    def test_a_stuck_build_whose_server_keeps_the_lock_still_ends_with_its_notices(self):
        calls, notices, ended = self.build(stuck=True)
        self.assertTrue(ended, "the fixture step did not end while the server held its lock")
        self.assertEqual(len(notices), 2)
        for notice, before in zip(notices, notices.calls_before):
            self.assertIn("did not finish in 1 s", notice)
            self.assertEqual(calls[before - 1][0], "build", "the notice came after a later Bazel call")
        self.assertIn(["shutdown"], calls)
        self.assertIn(["info", "execution_root"], [argv[:2] for argv in calls])
        self.assertTrue(self.servers)
        self.assertNotIn(self.servers[0], self.alive, "the server named in its pid file was not stopped")

    def test_the_server_stop_kills_no_process_whose_command_line_is_not_that_server(self):
        _, notices, ended = self.build(stuck=True, plain=True)
        self.assertTrue(ended, "the fixture step did not end while the server held its lock")
        self.assertTrue(self.servers)
        self.assertIn(self.servers[0], self.alive, "the step killed a process that is not the Bazel server")
        self.assertTrue(any(str(self.servers[0]) in notice and "--output_base" in notice for notice in notices),
                        notices)

    def test_recovers_a_fixture_after_the_aggregate_query_times_out(self):
        target = self.targets[0]
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp).resolve()
            output = root / "fixture"
            output.touch()
            queries = []

            def bazel(argv, **_):
                if argv[1] == "info":
                    return subprocess.CompletedProcess(argv, 0, stdout=f"{root}\n")
                if "--output=starlark" in argv:
                    queries.append("aggregate")
                    raise subprocess.TimeoutExpired(argv, 1)
                if "--output=files" in argv and argv[-1] == target:
                    queries.append("per-target")
                    return subprocess.CompletedProcess(argv, 0, stdout="fixture\n")
                self.fail(f"unexpected Bazel call: {argv}")

            with mock.patch.object(fixtures, "run_build", return_value=0), \
                    mock.patch.object(subprocess, "run", side_effect=bazel):
                paths, output_base = fixtures.build_outputs(["bazel"], [], [target], [])
        self.assertEqual(queries, ["aggregate", "per-target"])
        self.assertEqual(paths, {target: output})
        self.assertEqual(output_base, root)


class StopServerTest(unittest.TestCase):
    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.pid = 317
        pid_file = self.root / "server" / "server.pid.txt"
        pid_file.parent.mkdir()
        pid_file.write_text(str(self.pid))
        self.pid_file = pid_file
        self.notices = []
        self.shutdown = self.enterContext(mock.patch.object(subprocess, "run"))
        self.shutdown.side_effect = subprocess.TimeoutExpired(["bazel", "shutdown"], 1)
        self.kill = self.enterContext(mock.patch.object(os, "kill"))
        self.command_line = self.enterContext(mock.patch.object(Path, "read_bytes", autospec=True))
        self.command_line.return_value = os.fsencode(f"bazel\0--output_base={self.root}\0")

    def test_does_not_inspect_a_stale_pid_after_shutdown_returns(self):
        self.shutdown.side_effect = None
        self.shutdown.return_value = subprocess.CompletedProcess(["bazel", "shutdown"], 0)
        with mock.patch.object(Path, "read_text", autospec=True, side_effect=Path.read_text) as read:
            fixtures.stop_server(["bazel"], self.root, self.notices)
        read.assert_not_called()
        self.command_line.assert_not_called()
        self.kill.assert_not_called()

    def test_does_not_signal_a_process_if_the_shutdown_command_cannot_start(self):
        self.shutdown.side_effect = FileNotFoundError("bazel")
        fixtures.stop_server(["bazel"], self.root, self.notices)
        self.kill.assert_not_called()

    def test_leaves_an_invalid_pid_file_alone_after_shutdown_times_out(self):
        self.pid_file.write_text("not a PID")
        fixtures.stop_server(["bazel"], self.root, self.notices)
        self.command_line.assert_not_called()
        self.kill.assert_not_called()

    def test_reports_that_it_killed_nothing_when_the_pid_disappears(self):
        self.command_line.side_effect = FileNotFoundError("cmdline")
        fixtures.stop_server(["bazel"], self.root, self.notices)
        self.command_line.assert_called_once_with(Path(f"/proc/{self.pid}/cmdline"))
        self.kill.assert_not_called()
        self.assertEqual(len(self.notices), 1)
        self.assertIn(f"killed nothing: process {self.pid}", self.notices[0])

    def test_tolerates_the_matching_server_exiting_before_the_signal(self):
        self.kill.side_effect = ProcessLookupError(self.pid)
        fixtures.stop_server(["bazel"], self.root, self.notices)
        self.command_line.assert_called_once_with(Path(f"/proc/{self.pid}/cmdline"))
        self.kill.assert_called_once_with(self.pid, signal.SIGKILL)
        self.assertEqual(self.notices, [])


class PrepareTest(unittest.TestCase):
    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory())).resolve()
        self.evidence = self.root / "evidence"
        self.evidence.mkdir()
        self.enterContext(chdir(self.root))

    def prepare(self, steps, helper=""):
        with mock.patch.object(fixtures, "downloader_flags", return_value=[]):
            fixtures.prepare(self.evidence, {"steps": steps}, helper)

    def test_does_not_query_a_go_package_without_a_bazel_build_file(self):
        (self.root / "go_only").mkdir()
        (self.root / "go_only" / "go_only.go").write_text("package go_only\n")
        with mock.patch.object(fixtures.RuleGraph, "load", return_value=fixtures.RuleGraph(())) as load:
            self.prepare([{"dir": ".", "packages": ["./go_only"]}])
        load.assert_not_called()
        self.assertEqual(json.loads((self.evidence / "1.routes").read_text()), {"./go_only": None})

    def test_exports_the_nats_image_helper_only_for_a_daemon_step(self):
        key = "LEGION_TEST_POSTGRES16"
        label = "//fixtures:postgres"
        helper = self.root / "tools" / "natsimage"
        output = self.root / "postgres"
        output.touch(mode=0o755)
        records = []
        steps = []
        for package in ("daemon", "envoy"):
            directory = self.root / "packages" / package
            directory.mkdir(parents=True)
            (directory / "BUILD.bazel").touch()
            records.append(rule(f"//packages/{package}:test", "go_test",
                                {key: f"$(rlocationpath {label})"}, [label]))
            steps.append({"dir": f"packages/{package}", "packages": ["."]})
        with mock.patch.dict(os.environ), \
                mock.patch.object(fixtures.RuleGraph, "load", return_value=fixtures.RuleGraph(records)), \
                mock.patch.object(fixtures, "build_outputs", return_value=({label: output}, self.root)):
            os.environ.pop(key, None)
            self.prepare(steps, str(helper))
        expected = os.fsencode(f"{key}=postgres\0RUNFILES_DIR={self.root}\0")
        self.assertEqual((self.evidence / "1.env").read_bytes(),
                         expected + b"LEGION_TEST_NATS_IMAGE_HELPER=tools/natsimage\0")
        self.assertEqual((self.evidence / "2.env").read_bytes(), expected)

    def test_records_an_environment_write_failure_and_prepares_the_next_step(self):
        blocked = self.evidence / "1.env"
        blocked.mkdir()
        self.prepare([{"script": "exit 0"}, {"script": "exit 0"}])
        errors = json.loads((self.evidence / "1.fixtures.json").read_text())["errors"]
        self.assertEqual(len(errors), 1)
        self.assertIn("Could not prepare the fixture environment", errors[0])
        self.assertIn(str(blocked), errors[0])
        self.assertEqual((self.evidence / "2.env").read_bytes(), b"")


class NoticesTest(unittest.TestCase):
    def test_each_notice_is_on_disk_once_it_is_added(self):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "notice"
            notices = fixtures.Notices(path)
            notices.append("first.")
            self.assertEqual(path.read_text(), "first.\n")
            notices.append("second.")
            notices.append("first.")
            self.assertEqual(path.read_text(), "first. second.\n")
            self.assertEqual(notices, ["first.", "second.", "first."])


if __name__ == "__main__":
    unittest.main()
