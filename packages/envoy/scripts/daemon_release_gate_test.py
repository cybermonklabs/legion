import hashlib
import http.server
import io
import json
import os
from pathlib import Path
import socketserver
import subprocess
import sys
import tarfile
import tempfile
import threading
import unittest


GATE = Path(__file__).with_name("daemon-release-gate.sh")
PROOF = Path(__file__).with_name("scoped-daemon-proof.py")
DEPLOYMENT = "example-org/example-deployment"
DEPLOYMENT_HEAD = "b" * 40
CANDIDATE_HEAD = "c" * 40
COMMIT = "1234567"
REVISION = "abcdef0"
RELEASE_REVISION = "d" * 40
IMAGE = "example.invalid/daemon@sha256:" + "a" * 64
LAGGING_IMAGE = "example.invalid/lagging@sha256:" + "f" * 64
LAGGING_REVISION = "fedcba0"


class ProjectsManifestTest(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.scratch = Path(directory.name)
        self.manifest = self.scratch / "release projects.json"
        self.rendered = self.scratch / "trusted.json"
        self.calls = self.scratch / "requests"
        self.environment = {
            **os.environ,
            "HOME": str(self.scratch),
            "CLAUDE_CONFIG_DIR": str(self.scratch / ".claude"),
            "PATH": os.pathsep.join([str(self.scratch), os.environ["PATH"]]),
            "DAEMON_RELEASE_GATE_PROJECTS": str(self.manifest),
            "DAEMON_RELEASE_GATE_PROJECTS_RENDERER": str(self.scratch / "render-projects"),
            "GATE_TEST_CALLS": str(self.calls),
            "GATE_TEST_DEPLOYMENT_HEAD": DEPLOYMENT_HEAD,
            "GATE_TEST_CANDIDATE_HEAD": CANDIDATE_HEAD,
            "GATE_TEST_RENDER_REVISION": DEPLOYMENT_HEAD,
        }
        stack_files = {
            "sessions/Pulumi.yaml": "name: example-sessions\n",
            "sessions/Pulumi.prod.yaml": f"config:\n  example-sessions:image: {IMAGE}\n",
            "envoy-cluster/Pulumi.yaml": "name: example-listeners\npackages:\n  envoy-infra: envoy-infra@3.0.0\n",
            "envoy-cluster/Pulumi.prod.yaml": f"config:\n  example-listeners:envoyImage: {IMAGE}\n",
            "dispatch/Pulumi.yaml": "name: example-dispatch\n",
            "dispatch/Pulumi.prod.yaml": f"config:\n  example-dispatch:listenerImage: {IMAGE}\n  example-dispatch:envoyImage: {IMAGE}\n",
        }
        self.stacks = self.scratch / "stacks"
        for name, data in stack_files.items():
            (self.stacks / name).parent.mkdir(parents=True, exist_ok=True)
            (self.stacks / name).write_text(data, encoding="utf-8")
        stack_reads = "\n".join(
            f"    'api repos/{DEPLOYMENT}/contents/{name}'*' --jq .encoding, .content')"
            f"\n        printf '%s\\n' base64; base64 <\"$(dirname \"$0\")/stacks/{name}\" ;;"
            for name in stack_files
        )
        self.command("gh", f"""\
printf '%s\\n' "$*" >>"$GATE_TEST_CALLS"
case "$*" in
    'api repos/{DEPLOYMENT}/commits/HEAD --jq .sha')
        printf '%s\\n' "$GATE_TEST_DEPLOYMENT_HEAD"
        ;;
    "api repos/{DEPLOYMENT}/commits/$GATE_TEST_CANDIDATE_HEAD --jq .sha")
        printf '%s\\n' "${{GATE_TEST_CANDIDATE_ANSWER:-$GATE_TEST_CANDIDATE_HEAD}}"
        ;;
    "api repos/{DEPLOYMENT}/git/trees/$GATE_TEST_DEPLOYMENT_HEAD?recursive=1")
        cat "$(dirname "$0")/listener-tree.json"
        ;;
    "api repos/{DEPLOYMENT}/tarball/$GATE_TEST_DEPLOYMENT_HEAD")
        cat "$(dirname "$0")/listener-repo.tgz"
        ;;
    'api repos/cybermonklabs/legion/compare/{COMMIT}...{REVISION} --jq {{status,behind_by}}'|\\
    'api repos/cybermonklabs/legion/compare/{COMMIT}...{RELEASE_REVISION} --jq {{status,behind_by}}')
        printf '%s\\n' "$GATE_TEST_COMPARE"
        ;;
    'api repos/cybermonklabs/legion/compare/{COMMIT}...{LAGGING_REVISION} --jq {{status,behind_by}}')
        printf '%s\\n' '{{"status":"behind","behind_by":1}}'
        ;;
    'api repos/cybermonklabs/legion/commits/refs/tags/envoy-infra-v3.0.0 --jq .sha'|\\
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
    'buildx imagetools inspect {LAGGING_IMAGE} --format {{{{json .Manifest.MediaType}}}}')
        printf '%s\\n' '"application/vnd.oci.image.manifest.v1+json"'
        ;;
    'buildx imagetools inspect {LAGGING_IMAGE} --format {{{{json .Image.Config.Labels}}}}')
        printf '%s\\n' '{{"org.opencontainers.image.source":"https://github.com/cybermonklabs/legion","org.opencontainers.image.revision":"{LAGGING_REVISION}"}}'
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
        self.command("render-projects", f"""\
[ "$#" = 3 ] && [ "$1" = "{DEPLOYMENT}" ] && [ "$2" = "$GATE_TEST_RENDER_REVISION" ] && [ "$3" = prod ] || exit 77
cat "$(dirname "$0")/trusted.json"
""")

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

    def projects(self, *entries, trusted=True, **snapshot):
        manifest = {
            "repository": DEPLOYMENT,
            "revision": DEPLOYMENT_HEAD,
            "stack": "prod",
            **snapshot,
            "projects": entries,
        }
        self.manifest.write_text(json.dumps(manifest), encoding="utf-8")
        if trusted:
            self.rendered.write_text(json.dumps(manifest, indent=2), encoding="utf-8")
            self.environment["GATE_TEST_RENDER_REVISION"] = manifest["revision"]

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
        for answer in ("", "main", "b" * 39, "b" * 41, "b" * 63, "b" * 65, "B" * 64, "g" * 64):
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

    def test_project_omission_cannot_remove_a_lagging_pin(self):
        current = {"key": "EXAMPLE", "image": IMAGE}
        lagging = {"key": "LAGGING", "image": LAGGING_IMAGE}
        self.projects(current, lagging)
        complete = self.run_gate()
        self.verdict(complete, 1, "GATE SHUT")
        self.assertIn("GATE SHUT: LAGGING", complete.stdout)

        self.projects(current, trusted=False)
        incomplete = self.run_gate()
        self.verdict(incomplete, 3, "UNKNOWN")
        self.assertIn("LAGGING", incomplete.stdout)

    def test_missing_or_invalid_renderer_path_refuses_before_external_reads(self):
        self.projects({"key": "EXAMPLE", "image": IMAGE})
        for renderer in (None, "", "render-projects", str(self.scratch / "absent"), str(self.rendered)):
            with self.subTest(renderer=renderer):
                self.environment.pop("DAEMON_RELEASE_GATE_PROJECTS_RENDERER", None)
                if renderer is not None:
                    self.environment["DAEMON_RELEASE_GATE_PROJECTS_RENDERER"] = renderer
                result = self.run_gate()
                self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
                self.assertIn("DAEMON_RELEASE_GATE_PROJECTS_RENDERER", result.stderr)
                self.assertFalse(self.calls.exists())

    def test_missing_malformed_or_wrong_source_renderer_output_refuses(self):
        self.projects({"key": "EXAMPLE", "image": IMAGE})
        original = self.rendered.read_text(encoding="utf-8")
        wrong_revision = json.dumps({**json.loads(original), "revision": CANDIDATE_HEAD})
        wrong_stack = json.dumps({**json.loads(original), "stack": "staging"})
        wrong_repo = json.dumps({**json.loads(original), "repository": "example-org/other"})
        for output, diagnostic in (
            (None, "project renderer failed"),
            ("", "cannot read project renderer output"),
            ("{", "cannot read project renderer output"),
            (wrong_revision, "project renderer returned revision"),
            (wrong_stack, "stack must be prod"),
            (wrong_repo, "does not match the selected deployment"),
        ):
            with self.subTest(output=output):
                if output is None:
                    self.rendered.unlink()
                else:
                    self.rendered.write_text(output, encoding="utf-8")
                result = self.run_gate()
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn(diagnostic, result.stdout)
                self.assertNotIn("imagetools", self.calls.read_text(encoding="utf-8"))

    def test_renderer_failure_refuses_even_after_writing_the_manifest(self):
        self.projects({"key": "EXAMPLE", "image": IMAGE})
        self.command("render-projects", 'cat "$(dirname "$0")/trusted.json"\nexit 76\n')
        result = self.run_gate()
        self.verdict(result, 3, "UNKNOWN")
        self.assertIn("project renderer failed", result.stdout)
        self.assertIn("exit 76", result.stdout)
        self.assertNotIn("imagetools", self.calls.read_text(encoding="utf-8"))

    def test_project_records_must_match_the_render(self):
        project = {
            "key": "EXAMPLE",
            "image": IMAGE,
            "daemonImage": IMAGE,
            "replicas": 1,
            "daemon": True,
            "runtime": "kubernetes",
            "repositoryRenames": [{"from": "example-org/previous", "to": "cybermonklabs/legion"}],
            "daemonConfig": f"runtime:\n  kubernetes:\n    image: {IMAGE}\n",
        }
        self.projects(project)
        for field, value in (
            ("image", LAGGING_IMAGE),
            ("daemonImage", LAGGING_IMAGE),
            ("replicas", 0),
            ("daemon", False),
            ("runtime", "tmux"),
            ("repositoryRenames", []),
            ("daemonConfig", "runtime: {}\n"),
        ):
            with self.subTest(field=field):
                self.projects({**project, field: value}, trusted=False)
                result = self.run_gate()
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn("project EXAMPLE does not match the production render", result.stdout)
                self.assertNotIn("imagetools", self.calls.read_text(encoding="utf-8"))

    def test_project_order_does_not_change_a_matching_manifest(self):
        first = {"key": "FIRST", "image": IMAGE}
        second = {"key": "SECOND", "image": IMAGE}
        self.projects(first, second)
        self.projects(second, first, trusted=False)
        result = self.run_gate()
        self.verdict(result, 0, "GATE OPEN")
        self.assertIn("PASS: FIRST", result.stdout)
        self.assertIn("PASS: SECOND", result.stdout)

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

    def listener_graph(self, algorithm="sha1"):
        files = {"envoy/go.mod": b"module example.invalid/envoy\n", "envoy/main.go": b"package main\n"}
        tree, objects = [], []
        with tarfile.open(self.scratch / "listener-repo.tgz", "w:gz") as archive:
            for name, contents in files.items():
                member = tarfile.TarInfo(f"deployment/{name}")
                member.size = len(contents)
                archive.addfile(member, io.BytesIO(contents))
                git_blob = f"blob {len(contents)}\0".encode() + contents
                blob = hashlib.new(algorithm, git_blob).hexdigest()
                tree.append({"path": name, "type": "blob", "mode": "100644", "sha": blob})
                objects.append(b"100644 " + name.split("/")[-1].encode() + b"\0" + bytes.fromhex(blob))
        directory = b"".join(objects)
        directory_id = hashlib.new(algorithm, f"tree {len(directory)}\0".encode() + directory).hexdigest()
        root = b"40000 envoy\0" + bytes.fromhex(directory_id)
        root_id = hashlib.new(algorithm, f"tree {len(root)}\0".encode() + root).hexdigest()
        tree.insert(0, {"path": "envoy", "type": "tree", "mode": "040000", "sha": directory_id})
        (self.scratch / "listener-tree.json").write_text(
            json.dumps({"sha": root_id, "truncated": False, "tree": tree}), encoding="utf-8"
        )

    def test_listeners_with_canonical_sources_do_not_need_a_project_census(self):
        self.listener_graph()
        self.environment.pop("DAEMON_RELEASE_GATE_PROJECTS")
        self.environment.pop("DAEMON_RELEASE_GATE_PROJECTS_RENDERER")
        result = self.run_gate("--listeners")
        self.verdict(result, 0, "GATE OPEN")
        self.assertIn("PASS: dispatch-server", result.stdout)
        self.assertIn("PASS: envoy-infra runs envoy-infra 3.0.0 ", result.stdout)

    def test_sha256_deployment_manifest_reaches_its_daemon_pin(self):
        head = "b" * 64
        self.environment["GATE_TEST_DEPLOYMENT_HEAD"] = head
        self.projects({"key": "EXAMPLE", "image": IMAGE}, revision=head)
        result = self.run_gate()
        self.verdict(result, 0, "GATE OPEN")
        self.assertIn("PASS: EXAMPLE", result.stdout)

    def test_listeners_read_a_sha256_deployment_tree(self):
        head = "b" * 64
        self.environment["GATE_TEST_DEPLOYMENT_HEAD"] = head
        self.listener_graph("sha256")
        result = self.run_gate("--listeners")
        self.verdict(result, 0, "GATE OPEN")
        self.assertIn(f"NO VM HUB: envoy/ at {head}", result.stdout)
        requests = self.calls.read_text(encoding="utf-8")
        self.assertIn(f"/git/trees/{head}?recursive=1", requests)
        self.assertIn(f"/tarball/{head}", requests)
        self.assertEqual(requests.count("/git/trees/"), 1, requests)

    def test_listeners_refuse_a_tree_that_names_its_objects_in_two_formats(self):
        for algorithm, changed in (
            ("sha1", "root"), ("sha1", "directory"), ("sha1", "unread blob"),
            ("sha256", "root"), ("sha256", "directory"), ("sha256", "unread blob"),
        ):
            with self.subTest(algorithm=algorithm, changed=changed):
                self.listener_graph(algorithm)
                path = self.scratch / "listener-tree.json"
                tree = json.loads(path.read_text(encoding="utf-8"))
                other = "e" * (64 if algorithm == "sha1" else 40)
                if changed == "root":
                    tree["sha"] = other
                elif changed == "unread blob":
                    tree["tree"].append({"path": "README.md", "type": "blob", "sha": other})
                else:
                    tree["tree"][0]["sha"] = other
                path.write_text(json.dumps(tree), encoding="utf-8")
                result = self.run_gate("--listeners")
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn("UNKNOWN: envoy:", result.stdout)
                self.assertNotIn("NO VM HUB:", result.stdout)

    def test_listeners_refuse_a_tree_with_no_observed_object_format(self):
        for changed in ("missing root", "missing blob", "short root", "long root", "uppercase blob", "nonhex blob"):
            with self.subTest(changed=changed):
                self.listener_graph()
                path = self.scratch / "listener-tree.json"
                tree = json.loads(path.read_text(encoding="utf-8"))
                tree["tree"].append({"path": "README.md", "type": "blob", "sha": "e" * 40})
                if changed == "missing root":
                    del tree["sha"]
                elif changed == "missing blob":
                    del tree["tree"][-1]["sha"]
                elif changed == "short root":
                    tree["sha"] = "e" * 63
                elif changed == "long root":
                    tree["sha"] = "e" * 65
                elif changed == "uppercase blob":
                    tree["tree"][-1]["sha"] = "E" * 40
                else:
                    tree["tree"][-1]["sha"] = "g" * 40
                path.write_text(json.dumps(tree), encoding="utf-8")
                result = self.run_gate("--listeners")
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn("UNKNOWN: envoy:", result.stdout)
                self.assertNotIn("NO VM HUB:", result.stdout)

    def test_listeners_refuse_an_archive_with_changed_source(self):
        for algorithm in ("sha1", "sha256"):
            with self.subTest(algorithm=algorithm):
                self.listener_graph(algorithm)
                with tarfile.open(self.scratch / "listener-repo.tgz", "w:gz") as archive:
                    for name, contents in {
                        "envoy/go.mod": b"module example.invalid/envoy\n",
                        "envoy/main.go": b"package main\nvar changed = true\n",
                    }.items():
                        member = tarfile.TarInfo(f"deployment/{name}")
                        member.size = len(contents)
                        archive.addfile(member, io.BytesIO(contents))
                result = self.run_gate("--listeners")
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn("UNKNOWN: envoy:", result.stdout)
                self.assertNotIn("NO VM HUB:", result.stdout)

    def test_a_manifest_at_another_revision_than_the_deployment_refuses(self):
        for revision in (CANDIDATE_HEAD, "c" * 64, DEPLOYMENT_HEAD + "\n", DEPLOYMENT_HEAD + "\0"):
            with self.subTest(revision=revision):
                self.projects({"key": "EXAMPLE", "image": IMAGE}, trusted=False, revision=revision)
                result = self.run_gate()
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn("revision", result.stdout)
                requests = self.calls.read_text(encoding="utf-8") if self.calls.exists() else ""
                self.assertNotIn("imagetools", requests)

    def test_listeners_refuse_a_deployment_that_pins_no_envoy_infra(self):
        self.listener_graph()
        (self.stacks / "envoy-cluster/Pulumi.yaml").write_text("name: example-listeners\n", encoding="utf-8")
        result = self.run_gate("--listeners")
        self.verdict(result, 3, "UNKNOWN")
        unknown = [line for line in result.stdout.splitlines() if line.startswith("UNKNOWN: ")]
        self.assertEqual(len(unknown), 1, result.stdout)
        self.assertTrue(unknown[0].startswith("UNKNOWN: envoy-infra: "), unknown[0])
        self.assertNotIn("PASS: envoy-infra", result.stdout)

    def test_listener_alias_requires_a_matching_render(self):
        self.listener_graph()
        project = {"key": "EXAMPLE", "image": IMAGE}
        self.projects(project)
        self.projects({
            **project,
            "repositoryRenames": [{"from": "example-org/previous-source", "to": "cybermonklabs/legion"}],
        }, trusted=False)
        self.environment["GATE_TEST_SOURCE"] = "https://github.com/example-org/previous-source"
        result = self.run_gate("--listeners")
        self.verdict(result, 3, "UNKNOWN")
        self.assertIn("project EXAMPLE does not match the production render", result.stdout)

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
        for head in (CANDIDATE_HEAD, "c" * 64):
            with self.subTest(head=head):
                self.environment["GATE_TEST_CANDIDATE_HEAD"] = head
                self.projects({"key": "EXAMPLE", "image": IMAGE}, revision=head)
                result = self.run_gate("--deployment-ref", head)
                self.verdict(result, 0, "GATE OPEN")

    def test_direct_gate_refuses_a_malformed_candidate_revision(self):
        self.projects({"key": "EXAMPLE", "image": IMAGE})
        for head in ("c" * 39, "c" * 41, "c" * 63, "c" * 65, "C" * 64, "g" * 64):
            with self.subTest(head=head):
                result = self.run_gate("--deployment-ref", head)
                self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
                self.assertIn("--deployment-ref", result.stderr)
                self.assertFalse(self.calls.exists())

    def test_direct_gate_refuses_a_different_candidate_answer(self):
        for head in (CANDIDATE_HEAD, "c" * 64):
            with self.subTest(head=head):
                self.environment["GATE_TEST_CANDIDATE_HEAD"] = head
                answer = "e" * len(head)
                self.environment["GATE_TEST_CANDIDATE_ANSWER"] = answer
                self.projects({"key": "EXAMPLE", "image": IMAGE}, revision=answer)
                result = self.run_gate("--deployment-ref", head)
                self.verdict(result, 3, "UNKNOWN")
                self.assertNotIn("imagetools", self.calls.read_text(encoding="utf-8"))

    def running(self, *images, deployment=True, ready=True):
        if deployment:
            (self.scratch / "deployment.json").write_text(json.dumps({
                "spec": {"selector": {"matchLabels": {"app": "example-daemon"}}, "template": {}},
            }), encoding="utf-8")
        (self.scratch / "pods.json").write_text(json.dumps({"items": [{
            "metadata": {"name": f"example-daemon-{index}"},
            "spec": {"containers": [{"name": "main", "image": IMAGE}]},
            "status": {"phase": "Running", "containerStatuses": [
                {"name": "main", "ready": ready, "state": {"running": {}}, "imageID": image},
            ]},
        } for index, image in enumerate(images)]}), encoding="utf-8")
        self.command("kubectl", """\
case "$*" in
    '--context example-cluster --request-timeout=60s -n example get deployment example-daemon -o json') answer=deployment ;;
    '--context example-cluster --request-timeout=60s -n example get pods -l app=example-daemon -o json') answer=pods ;;
    *) printf 'unexpected kubectl call: %s\\n' "$*" >&2; exit 77 ;;
esac
cat "$(dirname "$0")/$answer.json"
""")

    def run_project(self, project="EXAMPLE"):
        return self.run_gate("--project", project, "--context", "example-cluster", "--daemon", "example/example-daemon")

    def test_a_project_passes_when_its_pin_and_its_running_daemon_pass(self):
        self.projects({"key": "EXAMPLE", "image": IMAGE}, {"key": "LAGGING", "image": LAGGING_IMAGE})
        self.running(IMAGE)
        result = self.run_project()
        self.verdict(result, 0, "GATE OPEN")
        self.assertEqual(result.stdout.splitlines()[:-1], [
            "PASS: EXAMPLE pins abcdef0 (ahead of 1234567)",
            "PASS: EXAMPLE (example/example-daemon in example-cluster) runs abcdef0 (ahead of 1234567)",
        ])

    def test_a_new_pin_does_not_cover_an_old_running_daemon(self):
        self.projects({"key": "EXAMPLE", "image": IMAGE})
        self.running(IMAGE, LAGGING_IMAGE)
        result = self.run_project()
        self.verdict(result, 1, "GATE SHUT")
        self.assertIn("PASS: EXAMPLE pins abcdef0", result.stdout)
        self.assertIn("GATE SHUT: EXAMPLE (example/example-daemon in example-cluster) runs fedcba0 (behind", result.stdout)

    def test_a_good_pin_with_an_unreadable_running_daemon_is_unknown(self):
        self.projects({"key": "EXAMPLE", "image": IMAGE})
        for name, running in (
            ("no pod", {"images": ()}),
            ("a pod that is not ready", {"images": (IMAGE,), "ready": False}),
            ("a pod with no image digest", {"images": ("sha256:" + "a" * 64,)}),
            ("one readable pod of two", {"images": (IMAGE, "")}),
            ("no Deployment", {"images": (IMAGE,), "deployment": False}),
        ):
            with self.subTest(name=name):
                (self.scratch / "deployment.json").unlink(missing_ok=True)
                self.running(*running.pop("images"), **running)
                result = self.run_project()
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn("PASS: EXAMPLE pins abcdef0", result.stdout)
                self.assertIn("UNKNOWN: EXAMPLE (example/example-daemon in example-cluster): ", result.stdout)

        for answer, error in (("deployment", "selects its pods by no plain list of labels"), ("pods", "cannot read its pods")):
            with self.subTest(empty_answer=answer):
                self.running(IMAGE)
                (self.scratch / f"{answer}.json").write_text("", encoding="utf-8")
                result = self.run_project()
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn(error, result.stdout)

    def test_a_project_is_unknown_without_an_entry_of_its_own(self):
        self.running(IMAGE)
        for entries in ((), ({"key": "OTHER", "image": IMAGE},), ({"key": "EXAMPLE", "replicas": 0},)):
            with self.subTest(entries=entries):
                self.projects(*entries)
                self.verdict(self.run_project(), 3, "UNKNOWN")

    def test_a_project_check_needs_the_running_daemon_named(self):
        self.projects({"key": "EXAMPLE", "image": IMAGE})
        daemon, context = ("--daemon", "example/example-daemon"), ("--context", "example-cluster")
        for args in (("--project", "EXAMPLE"), ("--project", "EXAMPLE", *daemon), ("--project", "EXAMPLE", *context),
                     ("--project", "EXAMPLE", *context, "--daemon", "example-daemon"), daemon, context):
            with self.subTest(args=args):
                result = self.run_gate(*args)
                self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
                self.assertFalse(self.calls.exists())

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

    def test_clients_read_the_pi_envoy_version_from_a_line_that_includes_pi_dispatch(self):
        self.configure_dotfiles()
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
        printf '%s\\n' 'legion 10.0.0 commit {REVISION}' 'plugins @sjawhar/pi-legion 2.0.0 @sjawhar/pi-envoy 2.0.0 @sjawhar/pi-dispatch 3.0.0'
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
        self.projects({"key": "EXAMPLE", "image": IMAGE,
                       "daemonConfig": f"runtime:\n  kubernetes:\n    image: {IMAGE}\n"})
        result = self.run_gate("--clients")
        self.verdict(result, 0, "GATE OPEN")
        self.assertIn("PASS: EXAMPLE image (the pi-envoy its daemon installs) runs pi-envoy 2.0.0 from", result.stdout)


class ScopedDaemonProofTest(unittest.TestCase):
    account = "system:serviceaccount:example:example-daemon"
    inbox = "_INBOX.system_3aserviceaccount_3aexample_3aexample-daemon.reply"

    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.scratch = Path(directory.name)
        (self.scratch / "token").write_text("scratch", encoding="utf-8")
        nats = self.scratch / "nats"
        nats.write_text("""#!/usr/bin/env bash
case "$*" in
    *'$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS'*) [ ! -e "$0.lost" ] && echo '{"state":{"messages":0}}' ;;
    *'$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-EXAMPLE-wake-project%2'*)
        echo '{"config":{"filter_subject":"private.EXAMPLE.notifications.legion.example.wake","ack_policy":"explicit"}}' ;;
    *'$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-EXAMPLE-wake-project'*)
        echo '{"config":{"filter_subject":"notifications.legion.example.wake","ack_policy":"explicit"}}' ;;
    *) . "$0.ack" ;;
esac
""", encoding="utf-8")
        nats.chmod(0o755)
        self.refuse_acknowledgements_of("legion-go-EXAMPLE-wake-project")

    def refuse_acknowledgements_of(self, consumer):
        self.acknowledge(f"""echo 'nats: Permissions Violation for Publish to "$JS.ACK.ENVOY_NOTIFICATIONS.{consumer}.1.1.1.0.0"' >&2; exit 1""")

    def acknowledge(self, answer):
        (self.scratch / "nats.ack").write_text(answer, encoding="utf-8")

    def prove(self, *connections, **override):
        answers = {"/varz": {"server_name": "legion-scoped-proof-example", "port": 4222},
                   "/connz": {"total": len(connections), "connections": connections}}

        class Monitor(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_response(200)
                self.end_headers()
                self.wfile.write(json.dumps(answers[self.path.partition("?")[0]]).encode())

            def log_message(self, *args):
                pass

        server = http.server.HTTPServer(("127.0.0.1", 0), Monitor)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        options = {
            "server": "nats://127.0.0.1:4222", "monitor": f"http://127.0.0.1:{server.server_port}",
            "scratch-name": "legion-scoped-proof-example", "project": "EXAMPLE", "peer": "OTHER",
            "revision": RELEASE_REVISION, "account": self.account, "nats-account": "$G",
            "consumer": "legion-go-EXAMPLE-wake-project", "scratch-admin-seed": str(self.scratch / "seed"),
            "scratch-token-file": str(self.scratch / "token"), "scratch-db-port": "1", "scratch-db-user": "reader",
            **override,
        }
        return subprocess.run(
            [sys.executable, str(PROOF), *(word for name, value in options.items() for word in (("--" + name,) if value is True else ("--" + name, value)))],
            env={"PATH": os.pathsep.join([str(self.scratch), os.environ["PATH"]])},
            text=True, capture_output=True, timeout=15, check=False,
        )

    def daemon(self, inbox):
        return {"name": f"legion-daemon EXAMPLE legion@{RELEASE_REVISION}", "authorized_user": "daemon/" + self.account,
                "subscriptions_list": [inbox]}

    def test_an_absent_candidate_is_unknown(self):
        for connections in ((), ({**self.daemon(self.inbox), "name": "legion-daemon OTHER legion@" + RELEASE_REVISION},)):
            with self.subTest(connections=connections):
                result = self.prove(*connections)
                self.assertEqual(result.returncode, 3, result.stdout + result.stderr)
                self.assertIn("UNKNOWN", result.stderr)
                self.assertEqual(result.stdout, "")

    def test_unreadable_scratch_data_is_unknown(self):
        result = self.prove(self.daemon(self.inbox))
        self.assertEqual(result.returncode, 3, result.stdout + result.stderr)
        self.assertIn("scratch database", result.stderr)

    def test_a_monitor_that_speaks_no_http_is_unknown(self):
        class Hub(socketserver.BaseRequestHandler):
            def handle(self):
                self.request.sendall(b"INFO {}\r\n")

        server = socketserver.TCPServer(("127.0.0.1", 0), Hub)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        result = self.prove(monitor=f"http://127.0.0.1:{server.server_address[1]}")
        self.assertEqual(result.returncode, 3, result.stdout + result.stderr)
        self.assertIn("UNKNOWN", result.stderr)

    def test_a_missing_refusal_fails_only_on_a_hub_that_still_answers(self):
        for answer, code in (("echo +OK", 1), ('touch "$0.lost"; exit 1', 3)):
            with self.subTest(answer=answer):
                self.acknowledge(answer)
                result = self.prove(self.daemon(self.inbox))
                self.assertEqual(result.returncode, code, result.stdout + result.stderr)

    def test_the_old_client_control_fails(self):
        result = self.prove(self.daemon("_INBOX.abcdefghijklmnopqrstuv.*"))
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("scoped inbox", result.stderr)

    def test_the_consumer_is_the_fixed_reader_of_its_subject(self):
        public, private = "legion-go-EXAMPLE-wake-project", "legion-go-EXAMPLE-wake-project%2"
        for code, options in (
            (3, {"consumer": public}),
            (3, {"consumer": private, "private": True}),
            (2, {"consumer": private}),
            (2, {"consumer": public, "private": True}),
            (2, {"consumer": public + "~0123456789abcdefghijkl"}),
        ):
            with self.subTest(options=options):
                self.refuse_acknowledgements_of(options["consumer"])
                result = self.prove(self.daemon(self.inbox), **options)
                self.assertEqual(result.returncode, code, result.stdout + result.stderr)

    def test_an_invalid_input_is_no_failed_check(self):
        result = self.prove(self.daemon(self.inbox), server="nats://hub.example:4222")
        self.assertEqual(result.returncode, 2, result.stdout + result.stderr)


if __name__ == "__main__":
    unittest.main()
