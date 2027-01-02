#!/usr/bin/env python3

from contextlib import contextmanager
import importlib.util
import json
import os
from pathlib import Path
import queue
import shutil
import subprocess
import tempfile
import threading
import unittest
from unittest import mock


DIRECTORY = Path(__file__).resolve().parent
SPEC = importlib.util.spec_from_file_location("credential_live", DIRECTORY / "dispatch-compose-credential-live.py")
LIVE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(LIVE)
REAL_RUN = subprocess.run
RECORDED_EXEC_ERROR = (
    "OCI runtime exec failed: exec failed: unable to start container process: "
    "error executing setns process: exit status 1: unknown\n"
)


class DockerTransport:
    def __init__(self, root):
        self.root = root
        self.containers = {}
        self.volumes = {}
        self.sequence = 0
        self.queries = []
        self.fail_psql = False
        self.dispatch_template = "dispatch_shared_v1_0123456789abcdef_0123456789ab\n"
        self.uncertain_create = set()
        self.uncertain_volume = set()
        self.fail_start = set()
        self.fail_copy = False
        self.fail_children = False
        self.exec_error = None
        self.uncertain_stage = False
        self.fail_inspect = False
        self.stop_leaves_running = False
        self.stop_times_out = False
        self.fail_compose = False
        self.uncertain_compose = False
        self.fail_remove = set()
        self.commands = []
        self.stage_present_at_removal = []
        self.removed_containers = []
        self.proof = None

    def container(self, name, labels=None):
        self.sequence += 1
        value = {
            "Id": format(self.sequence, "064x"), "Name": "/" + name,
            "Config": {"Labels": labels or {}}, "State": {"Running": False, "ExitCode": 0},
            "RestartCount": 0, "HostConfig": {"NanoCpus": 2_000_000_000, "Memory": 536_870_912},
        }
        self.containers[name] = value
        return value

    def find(self, reference):
        return next((value for name, value in self.containers.items() if reference in (name, value["Id"])), None)

    @staticmethod
    def labels(arguments):
        labels = {}
        for index, argument in enumerate(arguments):
            if argument == "--label":
                key, value = arguments[index + 1].split("=", 1)
                labels[key] = value
        return labels

    def result(self, arguments, code=0, stdout="", stderr=""):
        return subprocess.CompletedProcess(arguments, code, stdout, stderr)

    def run(self, arguments, **kwargs):
        arguments = [str(argument) for argument in arguments]
        if arguments[0] == "docker":
            return self.docker(arguments[1:])
        if arguments[0] == str(self.root / "compose"):
            return self.compose(arguments[1:])
        if arguments[0] == "psql":
            self.queries.append((arguments, kwargs["env"]))
            if "-At" in arguments:
                return self.result(arguments, stdout=self.dispatch_template)
            return self.result(arguments, 2 if self.fail_psql else 0, stderr="psql: error: Connection refused\n" if self.fail_psql else "")
        return REAL_RUN(arguments, **kwargs)

    def docker(self, arguments):
        operation = arguments[0]
        self.commands.append(arguments)
        if operation == "version":
            return self.result(arguments, stdout="test-daemon\n")
        if operation == "create":
            name = arguments[arguments.index("--name") + 1]
            if name in self.containers:
                return self.result(arguments, 1, stderr="container name is already in use\n")
            value = self.container(name, self.labels(arguments))
            if name in self.uncertain_create:
                raise subprocess.TimeoutExpired(arguments, 1)
            return self.result(arguments, stdout=value["Id"] + "\n")
        if operation == "inspect":
            if self.fail_inspect:
                return self.result(arguments, 1, stderr="ownership read unavailable\n")
            references = arguments[1:]
            typed = references[:2] == ["--type", "container"]
            if typed:
                references = references[2:]
            formatted = references[:1] == ["--format"]
            if formatted:
                if references[1] != "{{.State.Running}} {{.RestartCount}} {{.State.ExitCode}}":
                    raise AssertionError("unexpected Docker inspection format")
                references = references[2:]
            values = [self.find(reference) for reference in references]
            found = [value for value in values if value is not None]
            missing = "Error: No such container\n" if typed else "Error: No such object\n"
            if formatted:
                output = "".join(
                    str(value["State"]["Running"]).lower() + " " + str(value["RestartCount"])
                    + " " + str(value["State"]["ExitCode"]) + "\n" for value in found
                )
                return self.result(arguments, int(len(found) != len(values)), output, missing if len(found) != len(values) else "")
            return self.result(arguments, int(len(found) != len(values)), json.dumps(found), missing if len(found) != len(values) else "")
        if operation == "start":
            value = self.find(arguments[-1])
            if value is None:
                return self.result(arguments, 1, stderr="No such container\n")
            name = value["Name"].lstrip("/")
            if name in self.fail_start:
                return self.result(arguments, 1, stderr="fixture start failed\n")
            value["State"]["Running"] = True
            return self.result(arguments)
        if operation == "stop":
            value = self.find(arguments[-1])
            if value is None:
                return self.result(arguments, 1, stderr="No such container\n")
            if self.stop_times_out:
                raise subprocess.TimeoutExpired(arguments, 1)
            if not self.stop_leaves_running:
                value["State"]["Running"] = False
            return self.result(arguments)
        if operation == "logs":
            return self.result(arguments, int(self.find(arguments[-1]) is None))
        if operation == "rm":
            missing = False
            for reference in arguments[1:]:
                if reference.startswith("-"):
                    continue
                value = self.find(reference)
                if value is None:
                    missing = True
                    continue
                if reference in self.fail_remove:
                    return self.result(arguments, 1, stderr="fixture removal failed\n")
                if value["State"]["Running"] and "--force" not in arguments:
                    return self.result(arguments, 1, stderr="cannot remove a running container\n")
                if value["Name"].lstrip("/") == self.proof.stage:
                    self.stage_present_at_removal.append(Path(self.proof.stage_path).exists())
                self.removed_containers.append(reference)
                del self.containers[value["Name"].lstrip("/")]
            return self.result(arguments, int(missing), stderr="No such container\n" if missing else "")
        if operation == "volume":
            command = arguments[1]
            if command == "create":
                name = arguments[-1]
                self.volumes.setdefault(name, {"Name": name, "Labels": self.labels(arguments), "Driver": "local", "Mountpoint": "/unused", "Scope": "local", "Options": {}})
                if name in self.uncertain_volume:
                    raise subprocess.TimeoutExpired(arguments, 1)
                return self.result(arguments, stdout=name + "\n")
            if command == "inspect":
                if self.fail_inspect:
                    return self.result(arguments, 1, stderr="ownership read unavailable\n")
                names = arguments[2:]
                values = [self.volumes[name] for name in names if name in self.volumes]
                return self.result(arguments, int(len(values) != len(names)), json.dumps(values), "No such volume\n" if len(values) != len(names) else "")
            if command == "rm":
                for name in arguments[2:]:
                    if not name.startswith("-"):
                        self.volumes.pop(name, None)
                return self.result(arguments)
        if operation == "exec":
            container = self.find(arguments[1])
            if container is None:
                return self.result(arguments, 1, stderr="No such container\n")
            if not container["State"]["Running"]:
                return self.result(arguments, 1, stderr="container is not running\n")
            if self.exec_error is not None:
                return self.result(arguments, 128, stdout=self.exec_error)
            command = arguments[2:]
            if command[:2] == ["/bin/sh", "-c"]:
                shell = command[2]
                if self.fail_children and "nats-token" in shell:
                    command = [*command[:2], shell.replace("mkdir -m 0755", "false && mkdir -m 0755", 1), *command[3:]]
                result = REAL_RUN(command, capture_output=True, text=True, timeout=2)
                if self.uncertain_stage and "mkdir -m 0700" in shell:
                    self.uncertain_stage = False
                    raise subprocess.TimeoutExpired(arguments, 1)
                return result
            return REAL_RUN(command, capture_output=True, text=True, timeout=2)
        if operation == "cp":
            if self.fail_copy:
                return self.result(arguments, 1, stderr="fixture copy failed\n")
            source, destination = arguments[1:]
            if ":" in source:
                Path(destination).write_text("synthetic-issuer-token\n", encoding="utf-8")
            elif ":" in destination:
                shutil.copy(source, destination.split(":", 1)[1])
            else:
                raise AssertionError("Docker copy has no container endpoint")
            return self.result(arguments)
        raise AssertionError("unexpected Docker operation: " + repr(arguments))

    def compose(self, arguments):
        if arguments == ["version", "--short"]:
            return self.result(arguments, stdout="2.40.3\n")
        if "config" in arguments:
            settings = dict(line.split("=", 1) for line in Path(arguments[arguments.index("--env-file") + 1]).read_text().splitlines())
            return self.result(arguments, stdout=json.dumps({"services": {"dispatch": {
                "image": "dispatch-fixture", "network_mode": "host",
                "volumes": [{"type": "bind", "source": settings.get("DISPATCH_NATS_TOKEN_DIR") or "/dev/null",
                             "target": "/run/dispatch-nats", "read_only": True,
                             "bind": {"create_host_path": False}}],
            }}}))
        project = arguments[arguments.index("--project-name") + 1]
        name = project + "-dispatch-1"
        if "up" in arguments:
            files = [arguments[index + 1] for index, argument in enumerate(arguments) if argument == "-f"]
            overlay = json.loads(Path(files[-1]).read_text())
            labels = overlay["services"]["dispatch"].get("labels", {})
            if name not in self.containers:
                self.container(name, labels)["State"]["Running"] = True
            for volume, settings in overlay.get("volumes", {}).items():
                volume_name = settings.get("name", project + "_" + volume)
                if not settings.get("external"):
                    self.volumes.setdefault(volume_name, {"Name": volume_name, "Labels": settings.get("labels", {})})
            if self.uncertain_compose:
                raise subprocess.TimeoutExpired(arguments, 1)
            return self.result(arguments, int(self.fail_compose), stderr="Compose start failed\n" if self.fail_compose else "")
        raise AssertionError("unexpected Compose operation: " + repr(arguments))


class CredentialOwnershipTest(unittest.TestCase):
    def setUp(self):
        self.scratch = tempfile.TemporaryDirectory(prefix="credential-ownership-", dir=os.environ.get("TEST_TMPDIR", os.environ.get("TMPDIR")))
        self.addCleanup(self.scratch.cleanup)
        self.root = Path(self.scratch.name)
        (self.root / "_main").symlink_to(DIRECTORY.parents[1], target_is_directory=True)
        (self.root / "docker").write_text('#!/bin/sh\ncase "$1" in logs) exit 0;; *) exit 99;; esac\n', encoding="utf-8")
        (self.root / "docker").chmod(0o700)
        (self.root / "compose").touch()
        self.addCleanup(mock.patch.stopall)
        port = Path("/proc/sys/net/ipv4/ip_local_port_range").read_text().split()[0]
        self.server_url = "postgres://postgres:ci@127.0.0.1:" + port + "/postgres?sslmode=disable"
        mock.patch.dict(os.environ, {
            "TEST_TMPDIR": str(self.root), "TEST_SRCDIR": str(self.root),
            "TEST_UNDECLARED_OUTPUTS_DIR": str(self.root / "outputs"),
            "LEGION_TEST_DISPATCH_IMAGE": "dispatch-fixture", "LEGION_TEST_PG_DSN": self.server_url,
            "LEGION_CALLOUT_BIN": str(self.root),
            "DOCKER_COMPOSE_2_40_3": str(self.root / "compose"),
            "PATH": str(self.root) + os.pathsep + os.environ["PATH"],
        }).start()
        self.proof = LIVE.CredentialProof()
        self.backend = DockerTransport(self.root)
        self.backend.proof = self.proof
        mock.patch.object(LIVE.subprocess, "run", side_effect=self.backend.run).start()
        self.real_run_docker = self.proof.run_docker
        # The rows read Docker calls where the proof made them before the bounded runner: subprocess.run.
        mock.patch.object(
            self.proof, "run_docker",
            lambda _what, arguments, environment, bound, executable=None: LIVE.subprocess.run(
                arguments, executable=executable, env=environment, timeout=bound,
            ),
        ).start()
        self.proof.stage_path = str(self.root / "daemon-stage")
        self.proof.stage_parent = self.proof.stage_path
        self.proof.token_directory = self.proof.stage_parent + "/nats-token"
        self.proof.listener_token_file = self.proof.stage_parent + "/listener-identity/token"
        self.proof.issuer = "issuer-fixture"
        self.proof.dispatch_image = "dispatch-fixture"
        self.proof.binary_directory = self.root
        self.cleaned = False
        self.addCleanup(self.cleanup)

    def cleanup(self):
        if not self.cleaned:
            self.cleaned = True
            self.proof.cleanup()

    @contextmanager
    def refused(self, reason):
        with self.assertRaises(LIVE.ProofFailure) as raised:
            yield
        self.assertEqual(str(raised.exception), reason)

    def hold(self, chain):
        mock.patch.object(self.proof, chain, side_effect=lambda: self.proof.until("the other chain", lambda: None)).start()

    def prepare_until_databases(self):
        self.backend.fail_psql = True
        self.hold("provision_nats_store")
        with self.refused("the Dispatch inputs chain failed: creating run-owned databases exited with status 2"):
            self.proof.prepare()

    def configure_compose(self):
        self.prepare_until_databases()
        for start in self.proof.starts:
            start.dsn = "postgres://postgres:synthetic@127.0.0.1:5432/" + start.database
        self.proof.nats_url = "nats://127.0.0.1:4222"

    def test_docker_and_compose_run_under_the_bounded_supervisor(self):
        self.configure_compose()
        client = '#!/bin/sh\n[ "${LEGION_CALL_OWNER:-}" = "$PPID" ] || exit 83\nprintf "supervised fixture\\n"\n'
        for name in ("docker", "compose"):
            executable = self.root / name
            executable.write_text(client, encoding="utf-8")
            executable.chmod(0o700)
        self.proof.docker_program = str(self.root / "docker")
        with mock.patch.object(self.proof, "run_docker", self.real_run_docker):
            self.assertEqual(self.proof.docker("probing Docker", "version").stdout, "supervised fixture\n")
            self.assertEqual(self.proof.compose(self.proof.starts[0], "rendering Compose", "config").stdout,
                             "supervised fixture\n")
        self.proof.follow_logs("fixture")
        logs = self.proof.logs.pop("fixture")
        self.assertEqual(logs.process.wait(timeout=2), 0)
        logs.close()
        self.assertEqual(logs.snapshot(), "supervised fixture\n")

    def test_conflicting_container_survives_cleanup(self):
        name = self.proof.project + "-collision"
        foreign = self.backend.container(name, {"foreign": "sentinel"})
        with self.refused("creating collision exited with status 1"):
            self.proof.create("collision", "fixture")
        self.cleanup()
        self.assertIs(self.backend.containers.get(name), foreign)

    def test_successfully_reused_foreign_volume_survives_cleanup(self):
        name = self.proof.nats_volume
        foreign = {"Name": name, "Labels": {"foreign": "sentinel"}}
        self.backend.volumes[name] = foreign
        self.hold("prepare_dispatch_inputs")
        with self.refused("the NATS store chain failed: the requested volume belongs to another run"):
            self.proof.prepare()
        self.cleanup()
        self.assertIs(self.backend.volumes.get(name), foreign)

    def test_failure_in_a_nested_chain_is_named_when_another_outer_chain_stops_first(self):
        for neighbour_is_nested in (False, True):
            with self.subTest(neighbour_is_nested=neighbour_is_nested):
                neighbours = queue.Queue()

                def wait():
                    self.proof.until("the other chain", lambda: None)

                def stop_first():
                    neighbours.put(threading.current_thread())
                    if neighbour_is_nested:
                        self.proof.side_by_side((("neighbour", wait),))
                    else:
                        wait()

                def stop_after_the_neighbour():
                    neighbours.get().join()
                    self.proof.remaining()

                with mock.patch.multiple(
                    self.proof, prepare_dispatch_inputs=stop_first, prepare_compose=mock.DEFAULT,
                    create_hub=stop_after_the_neighbour, start_stage=mock.DEFAULT,
                    start_issuer=mock.Mock(side_effect=LIVE.ProofFailure("the issuer exited with status 1")),
                ), self.refused("the NATS store chain failed: the issuer chain failed: the issuer exited with status 1"):
                    self.proof.prepare()

    def test_acquired_volumes_are_removed(self):
        self.prepare_until_databases()
        self.assertIn(self.proof.unset.volume, self.backend.volumes)
        self.assertIn(self.proof.admitted.volume, self.backend.volumes)
        self.cleanup()
        self.assertEqual(self.backend.volumes, {})

    def test_delayed_container_removal_allows_owned_volume_and_staging_cleanup(self):
        volume = self.proof.nats_volume
        self.proof.create_volume(volume)
        container = self.proof.create("nats", "fixture", "--mount", f"type=volume,source={volume},target=/data")
        self.proof.start(container)
        self.proof.stage_tokens()
        identity = self.proof.container_ids[container]
        clock = self.proof.started + 36

        def run(arguments, **kwargs):
            nonlocal clock
            if arguments[:4] == ["docker", "rm", "--force", "--volumes"] and identity in arguments:
                delay = 3
                timeout = kwargs["timeout"]
                clock += min(delay, timeout)
                if timeout < delay:
                    raise subprocess.TimeoutExpired(arguments, timeout)
            if arguments[:3] == ["docker", "volume", "rm"] and volume in arguments and container in self.backend.containers:
                return self.backend.result(arguments, 1, stderr="volume is in use\n")
            return self.backend.run(arguments, **kwargs)

        with mock.patch.object(LIVE.time, "monotonic", side_effect=lambda: clock), \
                mock.patch.object(LIVE.subprocess, "run", side_effect=run):
            self.cleanup()

        self.assertEqual(self.proof.cleanup_errors, [])
        self.assertEqual(self.backend.containers, {})
        self.assertEqual(self.backend.volumes, {})
        self.assertFalse(Path(self.proof.stage_path).exists())

    def check_last_cleanup_call_can_use_the_time_left(self, calls, stage_running):
        self.proof.create_volume(self.proof.nats_volume)
        self.proof.stage_tokens()
        self.backend.containers[self.proof.stage]["State"]["Running"] = stage_running
        clock = self.proof.started + 36
        timeouts = []

        def run(arguments, **kwargs):
            timeouts.append(kwargs["timeout"])
            return self.backend.run(arguments, **kwargs)

        with mock.patch.object(LIVE.time, "monotonic", return_value=clock), \
                mock.patch.object(LIVE.subprocess, "run", side_effect=run):
            self.cleanup()
        self.assertEqual(len(timeouts), calls)
        self.assertEqual(timeouts[-1], self.proof.final_deadline - clock)

    def test_last_call_of_an_ordinary_cleanup_can_use_the_time_left(self):
        self.check_last_cleanup_call_can_use_the_time_left(6, stage_running=True)

    def test_last_call_after_a_stage_restart_stays_within_the_final_deadline(self):
        self.check_last_cleanup_call_can_use_the_time_left(7, stage_running=False)

    def test_uncertain_volume_acquisition_reconciles_marker(self):
        self.backend.uncertain_volume.add(self.proof.nats_volume)
        self.hold("prepare_dispatch_inputs")
        with self.refused("the NATS store chain failed: creating a run-owned volume exceeded the remaining budget"):
            self.proof.prepare()
        self.assertIn(self.proof.nats_volume, self.backend.volumes)
        self.cleanup()
        self.assertEqual(self.backend.volumes, {})

    def test_unavailable_uncertain_volume_ownership_preserves_volume(self):
        self.backend.uncertain_volume.add(self.proof.nats_volume)
        self.hold("prepare_dispatch_inputs")
        with self.refused("the NATS store chain failed: creating a run-owned volume exceeded the remaining budget"):
            self.proof.prepare()
        self.backend.fail_inspect = True
        self.cleanup()
        self.assertIn(self.proof.nats_volume, self.backend.volumes)
        self.assertTrue(self.proof.cleanup_errors)

    def test_acquired_container_failed_start_is_removed_by_id(self):
        name = self.proof.create("start-failure", "fixture")
        identity = self.backend.containers[name]["Id"]
        self.backend.fail_start.add(name)
        with self.refused("start-failure failed to start"):
            self.proof.start(name)
        self.cleanup()
        self.assertNotIn(name, self.backend.containers)
        self.assertIn(identity, self.backend.removed_containers)

    def test_acquired_container_failed_copy_is_removed(self):
        self.backend.fail_copy = True
        name = self.proof.project + "-copy-failure"
        with self.refused("copying fixture exited with status 1"):
            self.proof.helper("copy-failure", "fixture", [])
        self.cleanup()
        self.assertNotIn(name, self.backend.containers)

    def test_confirmed_container_is_removed_when_only_inspect_fails(self):
        name = self.proof.create("confirmed", "fixture")
        identity = self.proof.container_ids[name]
        self.proof.start(name)
        self.backend.fail_inspect = True
        self.cleanup()
        self.assertNotIn(name, self.backend.containers)
        self.assertIn(identity, self.backend.removed_containers)
        self.assertEqual(self.proof.container_ids[name], identity)
        self.assertTrue(self.proof.cleanup_errors)

    def test_confirmed_removal_failure_is_reported(self):
        name = self.proof.create("confirmed", "fixture")
        identity = self.proof.container_ids[name]
        self.backend.fail_inspect = True
        self.backend.fail_remove.add(identity)
        self.cleanup()
        self.assertIn(name, self.backend.containers)
        self.assertIn(
            "removing Compose Dispatch and fixture containers exited with status 1",
            self.proof.cleanup_errors,
        )

    def test_replacement_name_is_not_removed_with_confirmed_identity(self):
        name = self.proof.create("confirmed", "fixture")
        identity = self.proof.container_ids[name]
        replacement = self.backend.container(name, {"foreign": "sentinel"})
        self.cleanup()
        self.assertIs(self.backend.containers.get(name), replacement)
        self.assertNotIn(name, self.backend.removed_containers)
        removals = [command for command in self.backend.commands if command[0] == "rm"]
        self.assertEqual(removals, [["rm", "--force", "--volumes", identity]])
        self.assertEqual(self.proof.cleanup_errors, [])

    def test_renamed_confirmed_container_is_removed_by_identity(self):
        name = self.proof.create("confirmed", "fixture")
        identity = self.proof.container_ids[name]
        owned = self.backend.containers.pop(name)
        renamed = name + "-renamed"
        owned["Name"] = "/" + renamed
        self.backend.containers[renamed] = owned
        replacement = self.backend.container(name, {"foreign": "sentinel"})
        self.cleanup()
        self.assertNotIn(renamed, self.backend.containers)
        self.assertIn(identity, self.backend.removed_containers)
        self.assertIs(self.backend.containers.get(name), replacement)

    def test_confirmed_volume_requires_fresh_ownership(self):
        self.proof.create_volume(self.proof.nats_volume)
        foreign = {"Name": self.proof.nats_volume, "Labels": {"foreign": "sentinel"}}
        self.backend.volumes[self.proof.nats_volume] = foreign
        self.cleanup()
        self.assertIs(self.backend.volumes.get(self.proof.nats_volume), foreign)

    def test_confirmed_volume_survives_unreadable_ownership(self):
        self.proof.create_volume(self.proof.nats_volume)
        self.backend.fail_inspect = True
        self.cleanup()
        self.assertIn(self.proof.nats_volume, self.backend.volumes)
        self.assertIn("reading volume ownership failed", self.proof.cleanup_errors)

    def test_uncertain_container_acquisition_reconciles_marker(self):
        name = self.proof.project + "-uncertain"
        self.backend.uncertain_create.add(name)
        with self.refused("creating uncertain exceeded the remaining budget"):
            self.proof.create("uncertain", "fixture")
        identity = self.backend.containers[name]["Id"]
        self.cleanup()
        self.assertNotIn(name, self.backend.containers)
        self.assertIn(identity, self.backend.removed_containers)

    def test_unavailable_uncertain_ownership_preserves_container(self):
        name = self.proof.project + "-uncertain"
        self.backend.uncertain_create.add(name)
        with self.refused("creating uncertain exceeded the remaining budget"):
            self.proof.create("uncertain", "fixture")
        self.backend.fail_inspect = True
        self.cleanup()
        self.assertIn(name, self.backend.containers)
        self.assertTrue(self.proof.cleanup_errors)

    def test_existing_stage_parent_survives_eexist(self):
        parent = Path(self.proof.stage_path)
        parent.mkdir()
        sentinel = parent / "foreign-sentinel"
        sentinel.write_text("foreign", encoding="utf-8")
        with self.refused("acquiring the daemon staging parent exited with status 1"):
            self.proof.stage_tokens()
        self.cleanup()
        self.assertEqual(sentinel.read_text(), "foreign")

    def test_acquired_stage_failed_children_is_removed(self):
        self.backend.fail_children = True
        with self.refused("creating run-owned daemon staging children exited with status 1"):
            self.proof.stage_tokens()
        self.assertTrue(Path(self.proof.stage_path).is_dir())
        self.cleanup()
        self.assertFalse(Path(self.proof.stage_path).exists())

    def test_acquired_stage_failed_copy_is_removed(self):
        self.backend.fail_copy = True
        with self.refused("copying an issuer token out exited with status 1"):
            self.proof.stage_tokens()
        self.assertTrue(Path(self.proof.stage_path).is_dir())
        self.cleanup()
        self.assertFalse(Path(self.proof.stage_path).exists())

    def test_uncertain_stage_acquisition_reconciles_marker(self):
        self.backend.uncertain_stage = True
        with self.refused("acquiring the daemon staging parent exceeded the remaining budget"):
            self.proof.stage_tokens()
        self.cleanup()
        self.assertFalse(Path(self.proof.stage_path).exists())

    def test_stage_tokens_keep_only_token_in_credential_directories(self):
        self.proof.stage_tokens()
        self.assertEqual(sorted(path.name for path in Path(self.proof.token_directory).iterdir()), ["token"])
        self.assertEqual(sorted(path.name for path in Path(self.proof.listener_token_file).parent.iterdir()), ["token"])
        self.cleanup()
        self.assertFalse(Path(self.proof.stage_path).exists())
        self.assertEqual(self.backend.stage_present_at_removal, [False])
        self.assertEqual(self.proof.cleanup_errors, [])

    def test_confirmed_stage_is_removed_when_only_inspect_fails(self):
        self.proof.stage_tokens()
        identity = self.proof.container_ids[self.proof.stage]
        self.backend.fail_inspect = True
        self.cleanup()
        self.assertFalse(Path(self.proof.stage_path).exists())
        self.assertNotIn(self.proof.stage, self.backend.containers)
        self.assertIn(identity, self.backend.removed_containers)
        self.assertEqual(self.backend.stage_present_at_removal, [False])
        self.assertTrue(self.proof.cleanup_errors)

    def test_stopped_confirmed_stage_is_started_before_path_removal(self):
        self.proof.stage_tokens()
        identity = self.proof.container_ids[self.proof.stage]
        self.backend.containers[self.proof.stage]["State"]["Running"] = False
        self.cleanup()
        self.assertFalse(Path(self.proof.stage_path).exists())
        self.assertEqual(self.backend.stage_present_at_removal, [False])
        self.assertIn(["start", identity], self.backend.commands)
        self.assertEqual(self.proof.cleanup_errors, [])

    def test_unknown_stopped_stage_is_started_before_path_removal(self):
        self.proof.stage_tokens()
        identity = self.proof.container_ids[self.proof.stage]
        self.backend.containers[self.proof.stage]["State"]["Running"] = False
        self.backend.fail_inspect = True
        self.cleanup()
        self.assertFalse(Path(self.proof.stage_path).exists())
        self.assertEqual(self.backend.stage_present_at_removal, [False])
        self.assertIn(["start", identity], self.backend.commands)
        self.assertTrue(self.proof.cleanup_errors)

    def test_unknown_stage_start_failure_still_attempts_path_before_helper_removal(self):
        self.proof.stage_tokens()
        identity = self.proof.container_ids[self.proof.stage]
        self.backend.containers[self.proof.stage]["State"]["Running"] = False
        self.backend.fail_start.add(self.proof.stage)
        self.backend.fail_inspect = True
        self.cleanup()
        self.assertTrue(Path(self.proof.stage_path).exists())
        self.assertNotIn(self.proof.stage, self.backend.containers)
        commands = self.backend.commands
        restart = commands.index(["start", identity])
        path_removal = next(index for index, command in enumerate(commands) if command[:2] == ["exec", identity])
        helper_removal = commands.index(["rm", "--force", "--volumes", identity])
        self.assertLess(restart, path_removal)
        self.assertLess(path_removal, helper_removal)
        self.assertIn("restarting the staging helper for removal exited with status 1", self.proof.cleanup_errors)
        self.assertIn("removing daemon-side token staging exited with status 1", self.proof.cleanup_errors)

    def test_stage_marker_mismatch_survives_inspect_failure(self):
        self.proof.stage_tokens()
        parent = Path(self.proof.stage_path)
        (parent / ".credential-proof-owner").write_text("foreign-owner\n", encoding="utf-8")
        self.backend.fail_inspect = True
        self.cleanup()
        self.assertTrue((parent / "nats-token/token").is_file())
        self.assertNotIn(self.proof.stage, self.backend.containers)
        self.assertEqual(self.backend.stage_present_at_removal, [True])
        self.assertIn("removing daemon-side token staging exited with status 1", self.proof.cleanup_errors)

    def test_stage_symlink_survives_inspect_failure(self):
        self.proof.stage_tokens()
        parent = Path(self.proof.stage_path)
        moved = self.root / "foreign-stage"
        parent.rename(moved)
        parent.symlink_to(moved, target_is_directory=True)
        self.backend.fail_inspect = True
        self.cleanup()
        self.assertTrue(parent.is_symlink())
        self.assertTrue((moved / "nats-token/token").is_file())
        self.assertIn("removing daemon-side token staging exited with status 1", self.proof.cleanup_errors)

    def test_stage_name_replacement_is_not_used_for_path_cleanup(self):
        self.proof.stage_tokens()
        name = self.proof.stage
        identity = self.proof.container_ids[name]
        replacement = self.backend.container(name, {"foreign": "sentinel"})
        self.cleanup()
        self.assertTrue(Path(self.proof.stage_path).exists())
        self.assertIs(self.backend.containers.get(name), replacement)
        cleanup_execs = [command[1] for command in self.backend.commands if command[0] == "exec" and command[1] == identity]
        self.assertEqual(cleanup_execs, [identity])
        self.assertIn("removing daemon-side token staging exited with status 1", self.proof.cleanup_errors)

    def test_conflicting_compose_container_survives_cleanup(self):
        self.configure_compose()
        name = self.proof.admitted.container
        foreign = self.backend.container(name, {"com.docker.compose.project": self.proof.admitted.project})
        with self.refused("the Compose container name already exists"):
            self.proof.start_dispatch(self.proof.admitted)
        self.cleanup()
        self.assertIs(self.backend.containers.get(name), foreign)

    def test_partially_started_compose_container_is_removed_by_id(self):
        self.configure_compose()
        self.backend.fail_compose = True
        name = self.proof.admitted.container
        with self.refused("Compose Dispatch failed to start (admitted)"):
            self.proof.start_dispatch(self.proof.admitted)
        identity = self.backend.containers[name]["Id"]
        self.cleanup()
        self.assertNotIn(name, self.backend.containers)
        self.assertIn(identity, self.backend.removed_containers)
        self.assertEqual(self.backend.volumes, {})

    def test_uncertain_compose_acquisition_is_removed_by_id(self):
        self.configure_compose()
        self.backend.uncertain_compose = True
        name = self.proof.admitted.container
        with self.refused("starting production Compose Dispatch exceeded the remaining budget"):
            self.proof.start_dispatch(self.proof.admitted)
        identity = self.backend.containers[name]["Id"]
        self.cleanup()
        self.assertNotIn(name, self.backend.containers)
        self.assertIn(identity, self.backend.removed_containers)
        self.assertEqual(self.backend.volumes, {})

    def test_confirmed_compose_container_is_removed_when_only_inspect_fails(self):
        self.configure_compose()
        self.proof.start_dispatch(self.proof.admitted)
        name = self.proof.admitted.container
        identity = self.proof.container_ids[name]
        self.backend.fail_inspect = True
        self.cleanup()
        self.assertNotIn(name, self.backend.containers)
        self.assertIn(identity, self.backend.removed_containers)
        self.assertTrue(self.proof.cleanup_errors)
        self.assertIn(self.proof.admitted.volume, self.backend.volumes)

    def test_unreadable_uncertain_compose_container_is_preserved(self):
        self.configure_compose()
        self.backend.uncertain_compose = True
        name = self.proof.admitted.container
        with self.refused("starting production Compose Dispatch exceeded the remaining budget"):
            self.proof.start_dispatch(self.proof.admitted)
        self.backend.fail_inspect = True
        self.cleanup()
        self.assertIn(name, self.backend.containers)
        self.assertNotIn(name, self.proof.container_ids)
        self.assertTrue(self.proof.cleanup_errors)

    def test_both_compose_starts_have_their_own_project_volume_and_database_and_remove_only_owned_ids(self):
        self.configure_compose()
        foreign_name = self.proof.project + "-orphan"
        foreign = self.backend.container(foreign_name, {"com.docker.compose.project": self.proof.project})
        unset, admitted = self.proof.unset, self.proof.admitted
        self.proof.start_dispatch(unset)
        self.proof.start_dispatch(admitted)
        self.assertEqual(len({start.project for start in (unset, admitted)}), 2)
        self.assertEqual(len({start.volume for start in (unset, admitted)}), 2)
        self.assertEqual(len({start.database for start in (unset, admitted)}), 2)
        self.assertEqual(len({start.url for start in (unset, admitted)}), 2)
        unset_id = self.backend.containers[unset.container]["Id"]
        admitted_id = self.backend.containers[admitted.container]["Id"]
        self.proof.stop_dispatch(admitted)
        self.assertNotIn(admitted.container, self.backend.containers)
        self.assertTrue(self.backend.containers[unset.container]["State"]["Running"])
        self.cleanup()
        self.assertEqual(self.proof.cleanup_errors, [])
        self.assertIn(admitted_id, self.backend.removed_containers)
        self.assertIn(unset_id, self.backend.removed_containers)
        self.assertIs(self.backend.containers.get(foreign_name), foreign)
        self.assertEqual(self.backend.volumes, {})

    def test_stop_refuses_removal_while_owned_dispatch_is_running(self):
        self.configure_compose()
        self.proof.start_dispatch(self.proof.admitted)
        name = self.proof.admitted.container
        identity = self.proof.container_ids[name]
        self.backend.stop_leaves_running = True

        with self.refused("removing owned Compose Dispatch exited with status 1"):
            self.proof.stop_dispatch(self.proof.admitted)

        self.assertTrue(self.backend.containers[name]["State"]["Running"])
        self.assertEqual(self.proof.container_ids[name], identity)
        self.cleanup()
        self.assertNotIn(name, self.backend.containers)
        self.assertEqual(self.backend.removed_containers, [identity])

    def test_expired_stop_budget_preserves_owned_dispatch_for_cleanup(self):
        self.configure_compose()
        self.proof.start_dispatch(self.proof.admitted)
        name = self.proof.admitted.container
        identity = self.proof.container_ids[name]
        with mock.patch.object(LIVE.time, "monotonic", return_value=self.proof.deadline):
            with self.refused("the bounded live-proof budget expired"):
                self.proof.stop_dispatch(self.proof.admitted)
        self.assertTrue(self.backend.containers[name]["State"]["Running"])
        self.assertEqual(self.proof.container_ids[name], identity)
        self.cleanup()
        self.assertNotIn(name, self.backend.containers)
        self.assertEqual(self.proof.cleanup_errors, [])

    def test_timed_out_stop_preserves_owned_dispatch_for_cleanup(self):
        self.configure_compose()
        self.proof.start_dispatch(self.proof.admitted)
        name = self.proof.admitted.container
        identity = self.proof.container_ids[name]
        foreign_name = self.proof.project + "-unowned"
        foreign = self.backend.container(foreign_name, {"com.docker.compose.project": self.proof.project})
        foreign["State"]["Running"] = True
        self.backend.stop_times_out = True

        with self.refused("stopping owned Compose Dispatch exceeded the remaining budget"):
            self.proof.stop_dispatch(self.proof.admitted)

        self.assertEqual(self.proof.container_ids[name], identity)
        self.assertTrue(self.backend.containers[name]["State"]["Running"])
        self.assertNotIn("stopped-admitted", self.proof.summaries)
        self.cleanup()
        self.assertNotIn(name, self.backend.containers)
        self.assertEqual(self.backend.removed_containers, [identity])
        self.assertIs(self.backend.containers.get(foreign_name), foreign)
        self.assertTrue(foreign["State"]["Running"])
        self.assertEqual(self.proof.cleanup_errors, [])

    def test_databases_clone_each_dispatch_start_and_keep_the_password_in_the_environment(self):
        self.prepare_until_databases()
        self.backend.fail_psql = False
        self.proof.create_databases()
        lookup, (arguments, environment) = self.backend.queries[-2:]
        broker, unset, admitted = ("dcc_" + owner + "_" + self.proof.run_id for owner in ("broker", "unset_directory", "admitted"))
        self.assertEqual(
            [value for option, value in zip(arguments, arguments[1:]) if option == "-c"],
            [
                'CREATE DATABASE "' + broker + '"',
                'CREATE DATABASE "' + unset + '" TEMPLATE "dispatch_shared_v1_0123456789abcdef_0123456789ab" STRATEGY FILE_COPY',
                'CREATE DATABASE "' + admitted + '" TEMPLATE "dispatch_shared_v1_0123456789abcdef_0123456789ab" STRATEGY FILE_COPY',
            ],
        )
        for command, command_env in (lookup, (arguments, environment)):
            self.assertIn(self.server_url.replace(":ci@", "@"), command)
            self.assertFalse([argument for argument in command if argument == "ci" or ":ci@" in argument])
            self.assertEqual(command_env["PGPASSWORD"], "ci")
        self.assertEqual(self.proof.broker_dsn, self.server_url.replace("/postgres?", "/" + broker + "?"))
        for start, database in ((self.proof.unset, unset), (self.proof.admitted, admitted)):
            self.assertEqual(
                start.dsn,
                self.server_url.replace("/postgres?", "/" + database + "?") + "&application_name=credential-proof$DCC_LITERAL",
            )

    def test_missing_or_ambiguous_snapshot_refuses_before_database_creation(self):
        self.prepare_until_databases()
        self.backend.fail_psql = False
        for output in ("", self.backend.dispatch_template * 2, "not-a-prepared-template\n"):
            with self.subTest(output=output):
                self.backend.dispatch_template = output
                self.backend.queries.clear()
                with self.refused("PostgreSQL has no unique prepared Dispatch template"):
                    self.proof.create_databases()
                self.assertEqual(len(self.backend.queries), 1)
                self.assertIn("-At", self.backend.queries[0][0])

    def test_recorded_runtime_error_is_kept_when_docker_cannot_run_a_command_in_dispatch(self):
        name = self.proof.admitted.container
        container = self.backend.container(name)
        container["State"]["Running"] = True
        container["Config"].update(User="envoy", Entrypoint=["/entrypoint"])
        container["HostConfig"].update(Memory=2_147_483_648, NetworkMode="host")
        container["Mounts"] = [
            {"Type": "bind", "Source": source, "Destination": destination, "RW": False}
            for source, destination in (
                (self.proof.token_directory, "/run/dispatch-nats"),
                (self.proof.listener_token_file, "/run/envoy-listener/token"),
            )
        ]
        self.backend.exec_error = RECORDED_EXEC_ERROR
        self.proof.admitted.rendered = {"entrypoint": ["/entrypoint"]}
        with self.refused("running a command in Dispatch's container exited with status 128"):
            self.proof.check_runtime(self.proof.admitted)
        self.assertEqual((self.proof.evidence / "command-failure.log").read_text(encoding="utf-8"), RECORDED_EXEC_ERROR)
        self.assertEqual(
            [command for command in self.backend.commands if command[0] == "exec"],
            [["exec", name, "/bin/true"]],
        )

    def test_remote_database_host_is_refused_before_any_database_is_created(self):
        with mock.patch.dict(os.environ, LEGION_TEST_PG_DSN=self.server_url.replace("127.0.0.1", "db.example")):
            with self.refused("a fixture reported no allowed loopback TCP address"):
                self.proof.prepare()
        self.assertEqual(self.backend.queries, [])


if __name__ == "__main__":
    unittest.main(verbosity=2)
