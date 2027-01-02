"""Exercise the container-limit observers with synthetic Docker inputs."""

import os
import subprocess
import tempfile
import unittest
from pathlib import Path

from proof_container_limits import (
    ROOT,
    Failure,
    check_credential_args,
    check_image,
    check_limits,
    check_reads,
    check_removed,
    check_sanitized,
    check_test,
    check_cleanup_status,
    check_daemon_binary,
    check_legion_version,
)

PRE_LIMITS = "a36b15a51102e8f934ec429abef365979e0aa263"
LEGACY_DOCKER = r"""
case "$1" in
  pull|rm) exit 0 ;;
  image)
    case "$*" in
      *org.opencontainers.image.revision*) printf '%s\n' "$LEGACY_REVISION" ;;
      *'{{.Id}}'*) printf 'sha256:%064d\n' 1 ;;
      *) printf '[]\n' ;;
    esac ;;
  inspect) exit 1 ;;
  run)
    case " $* " in
      *' chown -R '*) role=cleanup ;;
      *' --entrypoint /opt/legion/bin/legion '*) role=image-read ;;
      *' -c max_connections=1039 '*) role=skew ;;
      *) exit 91 ;;
    esac
    case " $* " in *' --cpus '*) cpu=present ;; *) cpu=missing ;; esac
    case " $* " in *' --memory '*) memory=present ;; *) memory=missing ;; esac
    case " $* " in *' --tmpfs '*) mount=present ;; *) mount=missing ;; esac
    case " $* " in *' -e POSTGRES_PASSWORD='*) argv=exposed ;; *) argv=absent ;; esac
    printf '%s %s %s %s %s\n' "$role" "$cpu" "$memory" "$mount" "$argv" >>"$LEGACY_OBSERVATION"
    exit 91 ;;
  *) exit 92 ;;
esac
"""


def fixture_executable(path, source):
    path.write_text("#!/bin/sh\nset -eu\n" + source + "\n")
    path.chmod(0o700)


def legacy_control(directory, script, args):
    work = directory / script.removesuffix(".sh")
    work.mkdir()
    source = work / "scripts/e2e"
    (source / "lib").mkdir(parents=True)
    (source / "lib/kind-sandbox.sh").write_text(
        "kind_busybox=fixture.invalid/busybox\nkind_cluster=''\n" + "".join(
            f"kind_sandbox_{part}() {{ :; }}\n" for part in
            ("install_kind", "create", "install_agent_sandbox", "install_gvisor", "load_image", "internal_kubeconfig", "teardown")
        )
    )
    (source / "lib/kind-broker.sh").write_text("kind_broker_start() { :; }\nkind_broker_logs() { :; }\n")
    raw = subprocess.check_output(["git", "show", f"{PRE_LIMITS}:scripts/e2e/{script}"], cwd=ROOT)
    (source / script).write_bytes(raw)
    tools = work / "bin"
    tools.mkdir()
    fixture_executable(tools / "docker", LEGACY_DOCKER)
    fixture_executable(tools / "git", """
case " $* " in
  *' --show-toplevel '*) printf '%s\\n' "$LEGACY_ROOT" ;;
  *' rev-parse '*) printf '%s\\n' "$LEGACY_REVISION" ;;
  *' worktree add '*|*' worktree list '*) : ;;
  *) exit 92 ;;
esac
""")
    fixture_executable(tools / "bun", "printf '%s\\n' '{\"schedules\":[{\"host\":\"claude\"},{\"host\":\"pi\"}]}'")
    fixture_executable(tools / "omp", "printf '%s\\n' 'fixture only'")
    for command in ("go", "npm", "psql", "kubectl", "socat", "zstd"):
        fixture_executable(tools / command, "exit 92")
    tmp = work / "tmp"
    tmp.mkdir()
    observation = work / "observation"
    env = dict(os.environ, PATH=f"{tools}:{os.environ['PATH']}", TMPDIR=str(tmp), RUNNER_TEMP=str(tmp),
               LEGACY_ROOT=str(work), LEGACY_REVISION=PRE_LIMITS, LEGACY_OBSERVATION=str(observation),
               DOCKER_HOST="unix:///fixture.invalid/not-a-socket", LEGION_TEST_OMP=str(tools / "omp"),
               LEGION_E2E_IMAGE="fixture.invalid/worker@sha256:" + "a" * 64,
               FIRST_MESSAGE_POD_EVIDENCE_DIR=str(work / "first-message-evidence"))
    for key in ("HOST_RECORDS_VALIDATE_ONLY", "HOST_RECORDS_PREFLIGHT_ONLY", "LEGION_E2E_LOCAL_IMAGE"):
        env.pop(key, None)
    result = subprocess.run(["/usr/bin/bash", source / script, *args], cwd=work, env=env, timeout=10,
                            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, check=False)
    return result.returncode, observation.read_text().splitlines()


class ProofControls(unittest.TestCase):
    def refused(self, control, diagnostic, check, *args):
        with self.assertRaisesRegex(Failure, diagnostic) as caught:
            check(*args)
        print(f"control {control}: {caught.exception}", flush=True)

    def test_original_scripts_are_refused_before_unbounded_containers_start(self):
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            for script, args, expected in (
                ("first-message-pod-kind.sh", [], "cleanup missing missing missing absent"),
                ("host-records-pod-kind.sh", ["--case", "conformance", "--evidence-dir", str(directory / "preflight")],
                 "image-read missing missing missing absent"),
                ("daemon-dispatch-skew.sh", ["--daemon-ref", PRE_LIMITS, "--dispatch-ref", PRE_LIMITS, "--run", "^$"],
                 "skew missing missing missing exposed"),
            ):
                with self.subTest(script=script):
                    status, observed = legacy_control(directory, script, args)
                    self.assertNotEqual(status, 0)
                    self.assertEqual(observed, [expected])
                    role = expected.split()[0]
                    self.refused(f"historical-{role}", f"{role}: wrong NanoCpus", check_limits, role,
                                 {"NanoCpus": 0, "Memory": 0, "ShmSize": 0, "Mounts": []})

    def test_environment_file_and_dummy_secret_controls(self):
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            environment_file = directory / "tmp/work/postgres.env"
            environment_file.parent.mkdir(parents=True)
            environment_file.touch(mode=0o600)
            args = ["run", "--env-file", str(environment_file)]
            environment_file.write_text("POSTGRES_PASSWORD=" + "12" * 16 + "\n")
            self.assertEqual(check_credential_args(args, directory, "postgres.env"), "12" * 16)
            dummy = "12" * 16
            self.refused("password-env-argument", "Docker argument", check_credential_args,
                         args + ["-e", f"POSTGRES_PASSWORD={dummy}"], directory, "postgres.env")
            self.refused("password-server-argument", "Docker argument", check_credential_args,
                         args + [f"application_name={dummy}"], directory, "postgres.env")
            with self.assertRaisesRegex(Failure, "recorded output"):
                check_sanitized(f"failure: postgres://postgres:{dummy}@127.0.0.1:5432/postgres")
            with self.assertRaisesRegex(Failure, "recorded output"):
                check_sanitized(f"failure: service returned {dummy}", dummy)
            check_sanitized("postgres://postgres:[redacted]@127.0.0.1:5432/postgres", dummy)
            environment_file.chmod(0o644)
            with self.assertRaisesRegex(Failure, "mode 0600"):
                check_credential_args(args, directory, "postgres.env")

    def test_docker_stand_in_refuses_each_omitted_limit(self):
        ordinary = {"NanoCpus": 1_000_000_000, "Memory": 536_870_912}
        postgres = {"NanoCpus": 2_000_000_000, "Memory": 2_147_483_648, "ShmSize": 1_073_741_824,
                    "Mounts": [{"Type": "tmpfs", "Target": "/var/lib/postgresql"}]}
        for role, limits in (("cleanup", ordinary), ("image-read", ordinary), ("skew", postgres)):
            check_limits(role, limits)
            for field in limits:
                with self.subTest(role=role, field=field):
                    actual = {key: value for key, value in limits.items() if key != field}
                    self.refused(f"{role}-without-{field}", f"{role}: wrong {field}", check_limits, role, actual)
        self.refused("skew-double-memory", "skew: wrong Memory", check_limits, "skew",
                     dict(postgres, Memory=4_294_967_296))

    def test_image_of_another_commit_is_refused(self):
        digest = "sha256:" + "a" * 64
        check_image("1" * 40, "1" * 40, digest)
        self.refused("wrong-image", "revision", check_image, "1" * 40, "2" * 40, digest)

    def test_an_omitted_or_duplicated_read_cannot_pass(self):
        reads = [
            "legion-version", "claude-package", "claude-lock", "claude-plugin", "omp-version", "pi-plugin"
        ]
        check_reads(reads)
        self.refused("omitted-read", "six", check_reads, reads[:-1])
        self.refused("duplicated-read", "six", check_reads, reads[:-1] + reads[:1])

    def test_an_owned_scratch_file_cannot_pass_cleanup(self):
        with tempfile.TemporaryDirectory() as directory:
            work = Path(directory) / "owned"
            work.mkdir()
            (work / "scratch").touch()
            self.refused("retained-scratch", "work directory", check_removed, work, "")
            (work / "scratch").unlink()
            work.rmdir()
            with self.assertRaisesRegex(Failure, "container"):
                check_removed(work, "owned-id")
            check_removed(work, "")

    def test_pass_without_the_start_and_named_terminal_result_is_refused(self):
        name = "TestFirstMessageInIssuePod"
        start, passed = f"=== RUN   {name}\n", f"--- PASS: {name} (0.00s)\n"
        check_test(start + passed, name)
        for output in ("PASS\n", passed, start, passed + start, start + passed + passed,
                       start + passed + f"--- FAIL: {name} (0.00s)\n"):
            with self.subTest(output=output), self.assertRaisesRegex(Failure, "terminal"):
                check_test(output, name)


    def test_a_failed_cleanup_cannot_be_hidden_by_a_failed_driver(self):
        check_cleanup_status("driver exited 27\nfirst-message-pod-kind: cleanup status=0\n",
                             "first-message-pod-kind")
        for status in ("", "first-message-pod-kind: cleanup status=1\n",
                       "first-message-pod-kind: cleanup status=0\nfirst-message-pod-kind: cleanup status=1\n"):
            with self.subTest(status=status), self.assertRaisesRegex(Failure, "cleanup did not complete"):
                check_cleanup_status("driver exited 27\n" + status, "first-message-pod-kind")

    def test_revision_receipt_cannot_authorize_a_replaced_daemon_binary(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "daemon.test"
            path.write_bytes(b"hello")
            revision = "1" * 40
            path.with_name("daemon.commit").write_text(revision + "\n")
            path.with_name("SHA256SUMS").write_text(
                "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824  daemon.test\n"
            )
            check_daemon_binary(path, revision)
            path.write_bytes(b"other")
            with self.assertRaisesRegex(Failure, "build hash"):
                check_daemon_binary(path, revision)

    def test_right_revision_with_wrong_legion_version_is_refused(self):
        revision = "1" * 40
        check_legion_version(f"legion (devel) commit {revision}\n", revision)
        with self.assertRaisesRegex(Failure, "Legion version"):
            check_legion_version(f"legion 99.99.99 commit {revision}\n", revision)


if __name__ == "__main__":
    unittest.main()
