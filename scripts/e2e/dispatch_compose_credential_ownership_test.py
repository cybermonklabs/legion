#!/usr/bin/env python3

import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest import mock


DIRECTORY = Path(__file__).resolve().parent
SPEC = importlib.util.spec_from_file_location("credential_live", DIRECTORY / "dispatch-compose-credential-live.py")
LIVE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(LIVE)
REAL_RUN = subprocess.run


class DockerTransport:
    def __init__(self, root):
        self.root = root
        self.containers = {}
        self.volumes = {}
        self.sequence = 0
        self.fail_create = set()
        self.uncertain_create = set()
        self.uncertain_volume = set()
        self.fail_start = set()
        self.fail_copy = False
        self.fail_children = False
        self.uncertain_stage = False
        self.fail_inspect = False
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
            "RestartCount": 0, "HostConfig": {
                "NanoCpus": 2_000_000_000, "Memory": 536_870_912, "ShmSize": 67_108_864,
                "NetworkMode": "default", "PortBindings": {}, "PublishAllPorts": False,
            },
            "NetworkSettings": {"Networks": {"bridge": {"IPAddress": "172.18.0.2"}}, "Ports": {"5432/tcp": None}},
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
        return REAL_RUN(arguments, **kwargs)

    def docker(self, arguments):
        operation = arguments[0]
        self.commands.append(arguments)
        if operation == "version":
            return self.result(arguments, stdout="test-daemon\n")
        if operation == "create":
            name = arguments[arguments.index("--name") + 1]
            if name in self.containers or name in self.fail_create:
                return self.result(arguments, 1, stderr="container name is already in use\n")
            value = self.container(name, self.labels(arguments))
            host = value["HostConfig"]
            if "--network" in arguments:
                host["NetworkMode"] = arguments[arguments.index("--network") + 1]
            if arguments[arguments.index("--memory") + 1] == "2g":
                host["Memory"] = 2_147_483_648
            if "--shm-size" in arguments:
                host["ShmSize"] = 1_073_741_824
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
            value["State"]["Running"] = False
            return self.result(arguments)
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
            command = arguments[2:]
            if command[0] == "psql":
                return self.result(arguments, stdout="1\n" if command[-1] == "select 1" else "")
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
                shutil.copyfile(source, destination.split(":", 1)[1])
            else:
                raise AssertionError("Docker copy has no container endpoint")
            return self.result(arguments)
        raise AssertionError("unexpected Docker operation: " + repr(arguments))

    def compose(self, arguments):
        if arguments == ["version", "--short"]:
            return self.result(arguments, stdout="2.40.3\n")
        if "config" in arguments:
            return self.result(arguments, stdout=json.dumps({"services": {"dispatch": {
                "image": "dispatch-fixture", "network_mode": "host",
                "volumes": [{"type": "bind", "source": self.proof.token_directory,
                             "target": "/run/dispatch-nats", "read_only": True,
                             "bind": {"create_host_path": False}}],
            }}}))
        name = self.proof.project + "-dispatch-1"
        if "up" in arguments:
            overlay = json.loads(self.proof.image_file.read_text())
            labels = overlay["services"]["dispatch"].get("labels", {})
            if name not in self.containers:
                self.container(name, labels)["State"]["Running"] = True
            for volume, settings in overlay.get("volumes", {}).items():
                volume_name = settings.get("name", self.proof.project + "_" + volume)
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
        mock.patch.dict(os.environ, {
            "TEST_TMPDIR": str(self.root), "TEST_SRCDIR": str(self.root),
            "TEST_UNDECLARED_OUTPUTS_DIR": str(self.root / "outputs"),
            "LEGION_TEST_DISPATCH_IMAGE": "dispatch-fixture", "LEGION_TEST_PG_IMAGE": "postgres-fixture",
            "LEGION_TEST_BUSYBOX_IMAGE": "busybox-fixture", "LEGION_CALLOUT_BIN": str(self.root),
            "DOCKER_COMPOSE_2_40_3": str(self.root / "compose"),
            "PATH": str(self.root) + os.pathsep + os.environ["PATH"],
        }).start()
        self.proof = LIVE.CredentialProof()
        self.backend = DockerTransport(self.root)
        self.backend.proof = self.proof
        mock.patch.object(LIVE.subprocess, "run", side_effect=self.backend.run).start()
        self.proof.stage_path = str(self.root / "daemon-stage")
        self.proof.stage_parent = self.proof.stage_path
        self.proof.token_directory = self.proof.stage_parent + "/nats-token"
        self.proof.listener_token_file = self.proof.stage_parent + "/listener-identity/token"
        self.proof.issuer = "issuer-fixture"
        self.proof.dispatch_image = "dispatch-fixture"
        self.proof.busybox_image = "busybox-fixture"
        self.proof.binary_directory = self.root
        self.cleaned = False
        self.addCleanup(self.cleanup)

    def cleanup(self):
        if not self.cleaned:
            self.cleaned = True
            self.proof.cleanup()

    def prepare_until_postgres(self):
        name = self.proof.project + "-postgres"
        self.backend.fail_create.add(name)
        with self.assertRaises(LIVE.ProofFailure):
            self.proof.prepare()

    def configure_compose(self):
        self.prepare_until_postgres()
        self.proof.dispatch_dsn = "postgres://postgres:synthetic@127.0.0.1:5432/dispatch"
        self.proof.nats_url = "nats://127.0.0.1:4222"

    def test_conflicting_container_survives_cleanup(self):
        name = self.proof.project + "-collision"
        foreign = self.backend.container(name, {"foreign": "sentinel"})
        with self.assertRaises(LIVE.ProofFailure):
            self.proof.create("collision", "fixture")
        self.cleanup()
        self.assertIs(self.backend.containers.get(name), foreign)

    def test_successfully_reused_foreign_volume_survives_cleanup(self):
        name = self.proof.nats_volume
        foreign = {"Name": name, "Labels": {"foreign": "sentinel"}}
        self.backend.volumes[name] = foreign
        self.prepare_until_postgres()
        self.cleanup()
        self.assertIs(self.backend.volumes.get(name), foreign)

    def test_acquired_volumes_are_removed(self):
        self.prepare_until_postgres()
        self.assertIn(self.proof.nats_volume, self.backend.volumes)
        self.cleanup()
        self.assertEqual(self.backend.volumes, {})

    def test_uncertain_volume_acquisition_reconciles_marker(self):
        self.backend.uncertain_volume.add(self.proof.nats_volume)
        with self.assertRaises(LIVE.ProofFailure):
            self.proof.prepare()
        self.assertIn(self.proof.nats_volume, self.backend.volumes)
        self.cleanup()
        self.assertEqual(self.backend.volumes, {})

    def test_unavailable_uncertain_volume_ownership_preserves_volume(self):
        self.backend.uncertain_volume.add(self.proof.nats_volume)
        with self.assertRaises(LIVE.ProofFailure):
            self.proof.prepare()
        self.backend.fail_inspect = True
        self.cleanup()
        self.assertIn(self.proof.nats_volume, self.backend.volumes)
        self.assertTrue(self.proof.cleanup_errors)

    def test_acquired_container_failed_start_is_removed_by_id(self):
        name = self.proof.create("start-failure", "fixture")
        identity = self.backend.containers[name]["Id"]
        self.backend.fail_start.add(name)
        with self.assertRaises(LIVE.ProofFailure):
            self.proof.start(name)
        self.cleanup()
        self.assertNotIn(name, self.backend.containers)
        self.assertIn(identity, self.backend.removed_containers)

    def test_acquired_container_failed_copy_is_removed(self):
        self.backend.fail_copy = True
        name = self.proof.project + "-copy-failure"
        with self.assertRaises(LIVE.ProofFailure):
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
        with self.assertRaises(LIVE.ProofFailure):
            self.proof.create("uncertain", "fixture")
        identity = self.backend.containers[name]["Id"]
        self.cleanup()
        self.assertNotIn(name, self.backend.containers)
        self.assertIn(identity, self.backend.removed_containers)

    def test_unavailable_uncertain_ownership_preserves_container(self):
        name = self.proof.project + "-uncertain"
        self.backend.uncertain_create.add(name)
        with self.assertRaises(LIVE.ProofFailure):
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
        with self.assertRaises(LIVE.ProofFailure):
            self.proof.stage_tokens()
        self.cleanup()
        self.assertEqual(sentinel.read_text(), "foreign")

    def test_acquired_stage_failed_children_is_removed(self):
        self.backend.fail_children = True
        with self.assertRaises(LIVE.ProofFailure):
            self.proof.stage_tokens()
        self.assertTrue(Path(self.proof.stage_path).is_dir())
        self.cleanup()
        self.assertFalse(Path(self.proof.stage_path).exists())

    def test_acquired_stage_failed_copy_is_removed(self):
        self.backend.fail_copy = True
        with self.assertRaises(LIVE.ProofFailure):
            self.proof.stage_tokens()
        self.assertTrue(Path(self.proof.stage_path).is_dir())
        self.cleanup()
        self.assertFalse(Path(self.proof.stage_path).exists())

    def test_uncertain_stage_acquisition_reconciles_marker(self):
        self.backend.uncertain_stage = True
        with self.assertRaises(LIVE.ProofFailure):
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
        name = self.proof.project + "-dispatch-1"
        foreign = self.backend.container(name, {"com.docker.compose.project": self.proof.project})
        with self.assertRaises(LIVE.ProofFailure):
            self.proof.start_dispatch("admitted", self.proof.token_directory)
        self.cleanup()
        self.assertIs(self.backend.containers.get(name), foreign)

    def test_partially_started_compose_container_is_removed_by_id(self):
        self.configure_compose()
        self.backend.fail_compose = True
        name = self.proof.project + "-dispatch-1"
        with self.assertRaises(LIVE.ProofFailure):
            self.proof.start_dispatch("admitted", self.proof.token_directory)
        identity = self.backend.containers[name]["Id"]
        self.cleanup()
        self.assertNotIn(name, self.backend.containers)
        self.assertIn(identity, self.backend.removed_containers)
        self.assertEqual(self.backend.volumes, {})

    def test_uncertain_compose_acquisition_is_removed_by_id(self):
        self.configure_compose()
        self.backend.uncertain_compose = True
        name = self.proof.project + "-dispatch-1"
        with self.assertRaises(LIVE.ProofFailure):
            self.proof.start_dispatch("admitted", self.proof.token_directory)
        identity = self.backend.containers[name]["Id"]
        self.cleanup()
        self.assertNotIn(name, self.backend.containers)
        self.assertIn(identity, self.backend.removed_containers)
        self.assertEqual(self.backend.volumes, {})

    def test_confirmed_compose_container_is_removed_when_only_inspect_fails(self):
        self.configure_compose()
        name, _ = self.proof.start_dispatch("admitted", self.proof.token_directory)
        identity = self.proof.container_ids[name]
        self.backend.fail_inspect = True
        self.cleanup()
        self.assertNotIn(name, self.backend.containers)
        self.assertIn(identity, self.backend.removed_containers)
        self.assertTrue(self.proof.cleanup_errors)
        self.assertIn(self.proof.dispatch_volume, self.backend.volumes)

    def test_unreadable_uncertain_compose_container_is_preserved(self):
        self.configure_compose()
        self.backend.uncertain_compose = True
        name = self.proof.project + "-dispatch-1"
        with self.assertRaises(LIVE.ProofFailure):
            self.proof.start_dispatch("admitted", self.proof.token_directory)
        self.backend.fail_inspect = True
        self.cleanup()
        self.assertIn(name, self.backend.containers)
        self.assertNotIn(name, self.proof.container_ids)
        self.assertTrue(self.proof.cleanup_errors)

    def test_sequential_compose_starts_remove_only_owned_ids(self):
        self.configure_compose()
        foreign_name = self.proof.project + "-orphan"
        foreign = self.backend.container(foreign_name, {"com.docker.compose.project": self.proof.project})
        first, _ = self.proof.start_dispatch("admitted", self.proof.token_directory)
        first_id = self.backend.containers[first]["Id"]
        self.proof.stop_dispatch("admitted")
        self.assertNotIn(first, self.backend.containers)
        second, _ = self.proof.start_dispatch("unset-directory", self.proof.token_directory)
        second_id = self.backend.containers[second]["Id"]
        self.cleanup()
        self.assertNotEqual(first_id, second_id)
        self.assertIn(first_id, self.backend.removed_containers)
        self.assertIn(second_id, self.backend.removed_containers)
        self.assertIs(self.backend.containers.get(foreign_name), foreign)

    def start_postgres(self):
        self.proof.pg_image = "postgres-fixture"
        self.proof.start_postgres()
        self.proof.logs[self.proof.postgres].pg_ready = 2
        return self.backend.containers[self.proof.postgres]

    def test_postgres_uses_current_owned_bridge_address_without_publication(self):
        postgres = self.start_postgres()
        postgres["NetworkSettings"]["Networks"]["bridge"]["IPAddress"] = "172.18.0.9"
        self.proof.wait_postgres()
        broker = LIVE.urllib.parse.urlsplit(self.proof.broker_dsn)
        dispatch = LIVE.urllib.parse.urlsplit(self.proof.dispatch_dsn)
        for parsed in (broker, dispatch):
            self.assertEqual((parsed.hostname, parsed.port), ("172.18.0.9", 5432))
            self.assertEqual(parsed.password, self.proof.password)
        self.assertEqual(broker.path, "/dcc_broker_" + self.proof.run_id)
        self.assertEqual(dispatch.path, "/dcc_dispatch_" + self.proof.run_id)
        self.assertEqual(
            LIVE.urllib.parse.parse_qs(dispatch.query)["application_name"],
            ["credential-proof$DCC_LITERAL"],
        )
        create = next(command for command in self.backend.commands if command[0] == "create")
        self.assertFalse({"-p", "--publish", "-P", "--publish-all"} & set(create))
        self.assertEqual(create[create.index("--cpus") + 1], "2")
        self.assertEqual(create[create.index("--memory") + 1], "2g")
        self.assertEqual(create[create.index("--shm-size") + 1], "1g")
        self.assertEqual(
            Path(create[create.index("--env-file") + 1]).read_text(),
            "POSTGRES_PASSWORD=" + self.proof.password + "\n",
        )
        self.assertEqual(create[-7:], [
            "postgres", "-c", "shared_preload_libraries=pg_stat_statements,pg_textsearch",
            "-c", "pg_textsearch.compress_segments=off", "-c", "max_prepared_transactions=10",
        ])
        identity = self.proof.container_ids[self.proof.postgres]
        self.assertIn(["inspect", "--type", "container", identity], self.backend.commands)
        self.assertFalse(any(command[0] == "port" for command in self.backend.commands))
        queries = [command[-4:] for command in self.backend.commands if command[:3] == ["exec", identity, "psql"] and "CREATE DATABASE" in " ".join(command)]
        self.assertEqual(queries, [[
            "-c", 'CREATE DATABASE "dcc_broker_' + self.proof.run_id + '"',
            "-c", 'CREATE DATABASE "dcc_dispatch_' + self.proof.run_id + '"',
        ]])
        self.proof.port_low, self.proof.port_high = 32768, 60999
        with self.assertRaises(LIVE.ProofFailure):
            self.proof.address("172.18.0.9:5432")
        self.cleanup()
        self.assertEqual(self.proof.cleanup_errors, [])

    def test_invalid_postgres_topology_prevents_broker_start(self):
        postgres = self.start_postgres()
        original = json.dumps(postgres)
        cases = [
            ("missing bridge", lambda value: value["NetworkSettings"].update(Networks={})),
            ("empty address", lambda value: value["NetworkSettings"]["Networks"]["bridge"].update(IPAddress="")),
            ("missing address", lambda value: value["NetworkSettings"]["Networks"]["bridge"].pop("IPAddress")),
            ("numeric address", lambda value: value["NetworkSettings"]["Networks"]["bridge"].update(IPAddress=2_886_729_730)),
            ("hostname", lambda value: value["NetworkSettings"]["Networks"]["bridge"].update(IPAddress="postgres.example")),
            ("short IPv4", lambda value: value["NetworkSettings"]["Networks"]["bridge"].update(IPAddress="172.18.1")),
            ("IPv6", lambda value: value["NetworkSettings"]["Networks"]["bridge"].update(IPAddress="::1")),
            ("unspecified", lambda value: value["NetworkSettings"]["Networks"]["bridge"].update(IPAddress="0.0.0.0")),
            ("loopback", lambda value: value["NetworkSettings"]["Networks"]["bridge"].update(IPAddress="127.0.0.1")),
            ("multicast", lambda value: value["NetworkSettings"]["Networks"]["bridge"].update(IPAddress="224.0.0.1")),
            ("reserved", lambda value: value["NetworkSettings"]["Networks"]["bridge"].update(IPAddress="255.255.255.255")),
            ("host network", lambda value: value["HostConfig"].update(NetworkMode="host")),
            ("foreign label", lambda value: value["Config"].update(Labels={"foreign": "sentinel"})),
            ("published binding", lambda value: value["HostConfig"].update(PortBindings={"5432/tcp": [{"HostIp": "127.0.0.1", "HostPort": "40000"}]})),
            ("publish all", lambda value: value["HostConfig"].update(PublishAllPorts=True)),
            ("effective publication", lambda value: value["NetworkSettings"].update(Ports={"5432/tcp": [{"HostIp": "127.0.0.1", "HostPort": "40000"}]})),
        ]
        for name, change in cases:
            with self.subTest(name=name):
                postgres.clear()
                postgres.update(json.loads(original))
                change(postgres)
                with mock.patch.object(self.proof, "start_postgres"), \
                        mock.patch.object(self.proof, "start_issuer"), \
                        mock.patch.object(self.proof, "start_nats"), \
                        mock.patch.object(self.proof, "start_broker") as broker, \
                        mock.patch.object(self.proof, "stage_tokens") as stage:
                    with self.assertRaises(LIVE.ProofFailure):
                        self.proof.prepare()
                    broker.assert_not_called()
                    stage.assert_not_called()
                self.assertFalse(hasattr(self.proof, "dispatch_dsn"))
        postgres.clear()
        postgres.update(json.loads(original))

    def test_postgres_name_replacement_cannot_supply_database_endpoint(self):
        self.start_postgres()
        name = self.proof.postgres
        replacement = self.backend.container(name, {"foreign": "sentinel"})
        with self.assertRaises(LIVE.ProofFailure):
            self.proof.wait_postgres()
        self.assertFalse(hasattr(self.proof, "broker_dsn"))
        self.cleanup()
        self.assertIs(self.backend.containers.get(name), replacement)

    def test_postgres_endpoint_requires_confirmed_identity(self):
        self.start_postgres()
        del self.proof.container_ids[self.proof.postgres]
        with self.assertRaises(LIVE.ProofFailure):
            self.proof.wait_postgres()
        self.assertFalse(hasattr(self.proof, "broker_dsn"))


if __name__ == "__main__":
    unittest.main(verbosity=2)
