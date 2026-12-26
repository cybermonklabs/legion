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
        return REAL_RUN(arguments, **kwargs)

    def docker(self, arguments):
        operation = arguments[0]
        if operation == "version":
            return self.result(arguments, stdout="test-daemon\n")
        if operation == "create":
            name = arguments[arguments.index("--name") + 1]
            if name in self.containers or name in self.fail_create:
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
            values = [self.find(reference) for reference in references]
            found = [value for value in values if value is not None]
            missing = "Error: No such container\n" if typed else "Error: No such object\n"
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


if __name__ == "__main__":
    unittest.main(verbosity=2)
