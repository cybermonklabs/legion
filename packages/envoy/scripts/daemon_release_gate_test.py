import base64
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


GATE = Path(__file__).with_name("daemon-release-gate.sh")
DEPLOYMENT = "example-org/example-deployment"
DEPLOYMENT_HEAD = "b" * 40
CANDIDATE_HEAD = "c" * 40
COMMIT = "1234567"
REVISION = "abcdef0"
RELEASE_REVISION = "d" * 40
IMAGE = "example.invalid/daemon@sha256:" + "a" * 64


class ProjectsManifestTest(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.scratch = Path(directory.name)
        self.manifest = self.scratch / "release projects.json"
        self.calls = self.scratch / "requests"
        self.environment = {
            **os.environ,
            "HOME": str(self.scratch),
            "CLAUDE_CONFIG_DIR": str(self.scratch / ".claude"),
            "PATH": os.pathsep.join([str(self.scratch), os.environ["PATH"]]),
            "DAEMON_RELEASE_GATE_PROJECTS": str(self.manifest),
            "GATE_TEST_CALLS": str(self.calls),
            "GATE_TEST_DEPLOYMENT_HEAD": DEPLOYMENT_HEAD,
        }
        stack_files = {
            "Pulumi.yaml": "name: example-sessions\n",
            "Pulumi.prod.yaml": f"config:\n  example-sessions:image: {IMAGE}\n",
        }
        stack_reads = "\n".join(
            f"    'api repos/{DEPLOYMENT}/contents/sessions/{name}'*' --jq .encoding, .content')"
            f"\n        printf '%s\\n' base64 '{base64.b64encode(data.encode()).decode()}' ;;"
            for name, data in stack_files.items()
        )
        self.command("gh", f"""\
printf '%s\\n' "$*" >>"$GATE_TEST_CALLS"
case "$*" in
    'api repos/{DEPLOYMENT}/commits/HEAD --jq .sha')
        printf '%s\\n' "$GATE_TEST_DEPLOYMENT_HEAD"
        ;;
    'api repos/{DEPLOYMENT}/commits/{CANDIDATE_HEAD} --jq .sha')
        printf '%s\\n' '{CANDIDATE_HEAD}'
        ;;
    'api repos/cybermonklabs/legion/compare/{COMMIT}...{REVISION} --jq {{status,behind_by}}'|\\
    'api repos/cybermonklabs/legion/compare/{COMMIT}...{RELEASE_REVISION} --jq {{status,behind_by}}')
        printf '%s\\n' "$GATE_TEST_COMPARE"
        ;;
    'api repos/cybermonklabs/legion/commits/refs/tags/pi-envoy-v1.2.3 --jq .sha'|\\
    'api repos/cybermonklabs/legion/commits/refs/tags/pi-envoy-v2.0.0 --jq .sha')
        printf '%s\\n' '{RELEASE_REVISION}'
        ;;
{stack_reads}
    *) printf 'unexpected gh call: %s\\n' "$*" >&2; exit 75 ;;
esac
""")
        self.command("docker", f"""\
printf '%s\\n' "$*" >>"$GATE_TEST_CALLS"
case "$*" in
    'buildx imagetools inspect {IMAGE} --format {{{{json .Manifest.MediaType}}}}')
        printf '%s\\n' '"application/vnd.oci.image.manifest.v1+json"'
        ;;
    'buildx imagetools inspect {IMAGE} --format {{{{json .Image.Config.Labels}}}}')
        printf '{{"org.opencontainers.image.source":"%s","org.opencontainers.image.revision":"%s"}}\\n' \\
            "${{GATE_TEST_SOURCE:-https://github.com/cybermonklabs/legion}}" '{REVISION}'
        ;;
    'run --rm --quiet --network none --read-only --cap-drop ALL --security-opt no-new-privileges --entrypoint /opt/legion/bin/legion {IMAGE} version')
        printf '%s\\n' 'legion 10.0.0 commit {REVISION}' 'plugins @sjawhar/pi-legion 2.0.0 @sjawhar/pi-envoy 2.0.0'
        ;;
    'run --rm --quiet --network none --read-only --cap-drop ALL --security-opt no-new-privileges --entrypoint cat {IMAGE} /opt/legion/pi-envoy/package.json')
        printf '%s\\n' '{{"name":"@sjawhar/pi-envoy"}}'
        ;;
    'run --rm --quiet --network none --read-only --cap-drop ALL --security-opt no-new-privileges --entrypoint cat {IMAGE} /opt/legion/claude-envoy/package.json')
        printf '%s\\n' '{{"name":"@sjawhar/claude-envoy"}}'
        ;;
    *) printf 'unexpected docker call: %s\\n' "$*" >&2; exit 76 ;;
esac
""")
        self.environment["GATE_TEST_COMPARE"] = json.dumps({"status": "ahead", "behind_by": 0})

    def command(self, name, script):
        path = self.scratch / name
        path.write_text("#!/usr/bin/env bash\nset -eu\n" + script, encoding="utf-8")
        path.chmod(0o755)

    def run_gate(self, *args):
        return subprocess.run(
            ["bash", str(GATE), "--deployment", DEPLOYMENT, *args, COMMIT],
            env=self.environment,
            cwd=self.scratch,
            text=True,
            capture_output=True,
            timeout=15,
            check=False,
        )

    def projects(self, *entries, **snapshot):
        manifest = {
            "repository": DEPLOYMENT,
            "revision": DEPLOYMENT_HEAD,
            "stack": "prod",
            **snapshot,
            "projects": entries,
        }
        self.manifest.write_text(json.dumps(manifest), encoding="utf-8")

    def verdict(self, result, code, conclusion):
        self.assertEqual(result.returncode, code, result.stdout + result.stderr)
        self.assertEqual(result.stdout.splitlines()[-1], conclusion, result.stdout + result.stderr)

    def test_missing_or_empty_manifest_input_refuses_before_external_reads(self):
        for value in (None, ""):
            with self.subTest(value=value):
                self.environment.pop("DAEMON_RELEASE_GATE_PROJECTS", None)
                if value is not None:
                    self.environment["DAEMON_RELEASE_GATE_PROJECTS"] = value
                result = self.run_gate()
                self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
                self.assertIn("DAEMON_RELEASE_GATE_PROJECTS", result.stderr)
                self.assertFalse(self.calls.exists())

    def test_unreadable_manifest_refuses(self):
        for kind in ("missing", "directory"):
            with self.subTest(kind=kind):
                if kind == "directory":
                    self.manifest.mkdir()
                result = self.run_gate()
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn(str(self.manifest), result.stdout)
                self.assertFalse(self.calls.exists())

    def test_malformed_or_empty_manifest_refuses(self):
        for contents in (b"", b"\xff", b"{", b"null", b"{}"):
            with self.subTest(contents=contents):
                self.manifest.write_bytes(contents)
                result = self.run_gate()
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn(str(self.manifest), result.stdout)
                self.assertFalse(self.calls.exists())

        for entries in ((), (False,), ({"key": "EXAMPLE"}, {"key": "EXAMPLE"})):
            with self.subTest(entries=entries):
                self.projects(*entries)
                result = self.run_gate()
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn(str(self.manifest), result.stdout)
                self.assertFalse(self.calls.exists())

    def test_gate_refuses_an_unidentified_deployment_revision(self):
        self.projects({"key": "EXAMPLE", "image": IMAGE})
        for answer in ("", "main"):
            with self.subTest(answer=answer):
                self.environment["GATE_TEST_DEPLOYMENT_HEAD"] = answer
                result = self.run_gate()
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn("cannot identify", result.stdout)
                self.assertNotIn("imagetools", self.calls.read_text(encoding="utf-8"))

    def test_neutral_manifest_passes_and_reads_only_the_active_daemon_pin(self):
        self.projects(
            {"key": "EXAMPLE", "daemonImage": IMAGE, "image": "example.invalid/worker:example"},
            {"key": "OFF", "replicas": 0},
            {"key": "NODAEMON", "daemon": False},
        )
        result = self.run_gate()
        self.verdict(result, 0, "GATE OPEN")
        self.assertIn("PASS: EXAMPLE runs abcdef0 (ahead of 1234567)", result.stdout)
        self.assertIn("SKIPPED: OFF runs no daemon", result.stdout)
        self.assertIn("SKIPPED: NODAEMON runs no daemon", result.stdout)
        requests = self.calls.read_text(encoding="utf-8")
        self.assertNotIn("/contents/", requests)
        self.assertNotIn("example.invalid/worker", requests)

    def test_diverged_image_revision_shuts_the_gate(self):
        self.projects({"key": "EXAMPLE", "image": IMAGE})
        self.environment["GATE_TEST_COMPARE"] = json.dumps({"status": "diverged", "behind_by": 3})
        result = self.run_gate()
        self.verdict(result, 1, "GATE SHUT")
        self.assertIn("diverged from 1234567, behind by 3", result.stdout)

    def test_renamed_image_source_uses_manifest_aliases(self):
        self.projects({
            "key": "EXAMPLE", "image": IMAGE,
            "repositoryRenames": [{"from": "example-org/previous-source", "to": "cybermonklabs/legion"}],
        })
        self.environment["GATE_TEST_SOURCE"] = "https://github.com/example-org/previous-source"
        result = self.run_gate()
        self.verdict(result, 0, "GATE OPEN")
        self.assertIn("built as https://github.com/example-org/previous-source", result.stdout)
        self.assertNotIn("/contents/", self.calls.read_text(encoding="utf-8"))

    def test_clients_refuse_missing_or_unreadable_project_configuration(self):
        for config in (None, "", "{", "runtime: {}\n"):
            with self.subTest(config=config):
                project = {"key": "EXAMPLE", "daemonImage": IMAGE, "image": IMAGE}
                if config is not None:
                    project["daemonConfig"] = config
                self.projects(project)
                result = self.run_gate("--clients")
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn("UNKNOWN: EXAMPLE daemonImage (the pi-envoy its daemon installs)", result.stdout)
                self.assertIn("daemonConfig", result.stdout)
                self.assertNotIn("legion/testdata", self.calls.read_text(encoding="utf-8"))

    def configure_dotfiles(self):
        dotfiles = self.scratch / ".dotfiles"
        (dotfiles / "omp/plugins").mkdir(parents=True)
        (dotfiles / "omp/plugins/package.json").write_text(
            '{"dependencies":{"@sjawhar/pi-envoy":"1.2.3"}}', encoding="utf-8"
        )
        (dotfiles / ".claude").mkdir()
        (dotfiles / ".claude/settings.json").write_text("{}", encoding="utf-8")

    def test_clients_refuse_staging_stale_and_other_deployment_manifests(self):
        self.configure_dotfiles()
        for snapshot in (
            {"stack": "staging"},
            {"revision": CANDIDATE_HEAD},
            {"repository": "example-org/other-deployment"},
        ):
            with self.subTest(snapshot=snapshot):
                self.projects(
                    {"key": "EXAMPLE", "image": IMAGE,
                     "daemonConfig": f"runtime:\n  kubernetes:\n    image: {IMAGE}\n"},
                    {"key": "OFF", "replicas": 0},
                    **snapshot,
                )
                result = self.run_gate("--clients")
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn("project manifest", result.stdout)
                self.assertNotIn("PASS: EXAMPLE", result.stdout)

    def test_direct_gate_checks_an_explicit_candidate_revision(self):
        self.projects({"key": "EXAMPLE", "image": IMAGE}, revision=CANDIDATE_HEAD)
        result = self.run_gate("--deployment-ref", CANDIDATE_HEAD)
        self.verdict(result, 0, "GATE OPEN")

    def test_clients_require_the_default_branch(self):
        self.projects({"key": "EXAMPLE", "image": IMAGE}, revision=CANDIDATE_HEAD)
        result = self.run_gate("--clients", "--deployment-ref", CANDIDATE_HEAD)
        self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
        self.assertIn("--deployment-ref", result.stderr)
        self.assertFalse(self.calls.exists())

    def test_clients_refuse_a_missing_or_mismatched_worker_pin(self):
        self.configure_dotfiles()
        for pin in (None, "example.invalid/other@sha256:" + "b" * 64):
            with self.subTest(pin=pin):
                project = {"key": "EXAMPLE", "daemonImage": IMAGE,
                           "daemonConfig": f"runtime:\n  kubernetes:\n    image: {IMAGE}\n"}
                if pin is not None:
                    project["image"] = pin
                self.projects(project)
                result = self.run_gate("--clients")
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn("runtime.kubernetes.image", result.stdout)

    def test_clients_check_rendered_override_or_linked_release(self):
        self.configure_dotfiles()
        for config, expected in (
            (f"runtime:\n  kubernetes:\n    image: {IMAGE}\n    plugins:\n      pi_envoy: 1.2.3\n", "pi-envoy 1.2.3 from"),
            (f"runtime:\n  kubernetes:\n    image: {IMAGE}\n", "pi-envoy 2.0.0 from"),
        ):
            with self.subTest(config=config):
                self.projects({"key": "EXAMPLE", "image": IMAGE, "daemonConfig": config})
                result = self.run_gate("--clients")
                self.verdict(result, 0, "GATE OPEN")
                self.assertIn(f"PASS: EXAMPLE image (the pi-envoy its daemon installs) runs {expected}", result.stdout)
                self.assertIn(
                    f"contents/sessions/Pulumi.prod.yaml?ref={DEPLOYMENT_HEAD}",
                    self.calls.read_text(encoding="utf-8"),
                )


if __name__ == "__main__":
    unittest.main()
