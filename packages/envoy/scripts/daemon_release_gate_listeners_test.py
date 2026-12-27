#!/usr/bin/env python3
import base64
import hashlib
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile
import time
import unittest


SCRIPTS = Path(__file__).resolve().parent
GATE = SCRIPTS / "daemon-release-gate.sh"
LEGACY_GATE = SCRIPTS / "legacy-subjects-gate.sh"
DEPLOYMENT = "example-org/example-deployment"
HEAD = "b" * 40
COMMIT = "1234567"
NEW_FORM_COMMIT = "c" * 40
REVISION = "abcdef0"
IMAGE = "example.invalid/listener@sha256:" + "a" * 64
LAGGING_IMAGE = "example.invalid/lagging@sha256:" + "f" * 64
LAGGING_REVISION = "fedcba0"
BROKEN_IMAGE = "example.invalid/broken@sha256:" + "e" * 64
RELEASE_REVISION = "d" * 40
LAGGING_RELEASE_REVISION = "9" * 40
PLUGIN_PATH = "stacks/plugin/Pulumi.yaml"
PLUGIN_PIN = {"name": "plugin", "path": PLUGIN_PATH}


def plugin_project(package="envoy-infra@3.0.0"):
    return f"name: example-plugin\npackages:\n  envoy-infra: {package}\n".encode()


HUB_PROGRAM = b"package main\n\nfunc main() {\n\tgcp.NewNatsHub(nil, \"hub\", nil)\n}\n"
NO_HUB_PROGRAM = b"package main\n\nfunc main() {}\n"


def gh_script():
    contents = f"api repos/{DEPLOYMENT}/contents/"
    return f"""\
printf '%s\\n' "$*" >>"$GATE_TEST_CALLS"
here=$(dirname "$0")
case "$*" in
    'api repos/{DEPLOYMENT}/commits/HEAD --jq .sha')
        printf '%s\\n' "$GATE_TEST_HEAD"
        ;;
    'api repos/{DEPLOYMENT}/git/trees/{HEAD}?recursive=1')
        cat "$here/tree.json"
        ;;
    'api repos/{DEPLOYMENT}/tarball/{HEAD}')
        cat "$here/repo.tgz"
        ;;
    '{contents}'*'?ref={HEAD} --jq .encoding, .content')
        call="$*"
        path=${{call#'{contents}'}}
        path=${{path%%'?ref='*}}
        if [ ! -f "$here/repo/$path" ]; then
            echo 'gh: Not Found (HTTP 404)' >&2
            exit 1
        fi
        printf '%s\\n' base64
        base64 -w 0 "$here/repo/$path"
        echo
        ;;
    'api repos/cybermonklabs/legion/compare/{COMMIT}...{REVISION} --jq {{status,behind_by}}')
        printf '%s\\n' "$GATE_TEST_COMPARE"
        ;;
    'api repos/cybermonklabs/legion/compare/{COMMIT}...{LAGGING_REVISION} --jq {{status,behind_by}}')
        printf '%s\\n' '{{"status":"behind","behind_by":2}}'
        ;;
    'api repos/cybermonklabs/legion/commits/refs/tags/envoy-infra-v3.0.0 --jq .sha')
        printf '%s\\n' '{RELEASE_REVISION}'
        ;;
    'api repos/cybermonklabs/legion/commits/refs/tags/envoy-infra-v1.0.0 --jq .sha')
        printf '%s\\n' '{LAGGING_RELEASE_REVISION}'
        ;;
    'api repos/cybermonklabs/legion/compare/{COMMIT}...{RELEASE_REVISION} --jq {{status,behind_by}}')
        printf '%s\\n' '{{"status":"ahead","behind_by":0}}'
        ;;
    'api repos/cybermonklabs/legion/compare/{COMMIT}...{LAGGING_RELEASE_REVISION} --jq {{status,behind_by}}')
        printf '%s\\n' '{{"status":"behind","behind_by":4}}'
        ;;
    *) printf 'unexpected gh call: %s\\n' "$*" >&2; exit 75 ;;
esac
"""


def docker_script():
    manifest = '"application/vnd.oci.image.manifest.v1+json"'
    return f"""\
printf '%s\\n' "$*" >>"$GATE_TEST_CALLS"
case "$*" in
    'buildx imagetools inspect {IMAGE} --format {{{{json .Manifest.MediaType}}}}'|\\
    'buildx imagetools inspect {LAGGING_IMAGE} --format {{{{json .Manifest.MediaType}}}}')
        printf '%s\\n' '{manifest}'
        ;;
    'buildx imagetools inspect {IMAGE} --format {{{{json .Image.Config.Labels}}}}')
        printf '%s\\n' '{{"org.opencontainers.image.source":"https://github.com/cybermonklabs/legion","org.opencontainers.image.revision":"{REVISION}"}}'
        ;;
    'buildx imagetools inspect {LAGGING_IMAGE} --format {{{{json .Image.Config.Labels}}}}')
        printf '%s\\n' '{{"org.opencontainers.image.source":"https://github.com/cybermonklabs/legion","org.opencontainers.image.revision":"{LAGGING_REVISION}"}}'
        ;;
    'buildx imagetools inspect {BROKEN_IMAGE} --format {{{{json .Manifest.MediaType}}}}')
        echo 'ERROR: example.invalid/broken: not found' >&2
        exit 1
        ;;
    *) printf 'unexpected docker call: %s\\n' "$*" >&2; exit 76 ;;
esac
"""


class Fixture(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.scratch = Path(directory.name)
        self.bin = self.scratch / "bin"
        self.bin.mkdir()
        self.calls = self.scratch / "requests"
        self.manifest = self.scratch / "listener pins.json"
        self.environment = {
            **os.environ,
            "HOME": str(self.scratch),
            "PATH": os.pathsep.join([str(self.bin), os.environ["PATH"]]),
            "GATE_TEST_CALLS": str(self.calls),
            "GATE_TEST_HEAD": HEAD,
            "GATE_TEST_COMPARE": json.dumps({"status": "ahead", "behind_by": 0}),
        }
        self.command("gh", gh_script())
        self.command("docker", docker_script())

    def command(self, name, script):
        path = self.bin / name
        path.write_text("#!/usr/bin/env bash\nset -eu\n" + script, encoding="utf-8")
        path.chmod(0o755)

    def requests(self):
        return self.calls.read_text(encoding="utf-8") if self.calls.exists() else ""

    def verdict(self, result, code, conclusion):
        self.assertEqual(result.returncode, code, result.stdout + result.stderr)
        self.assertEqual(result.stdout.splitlines()[-1], conclusion, result.stdout + result.stderr)


class GateFixture(Fixture):
    def setUp(self):
        super().setUp()
        self.repository({
            "stacks/one/settings.yaml": f"config:\n  example-one:pinImage: {IMAGE}\n".encode(),
            "stacks/two/settings.yaml": (
                f"config:\n  example-two:frontImage: {IMAGE}\n  example-two:backImage: {IMAGE}\n"
            ).encode(),
        })

    def repository(self, files):
        files = {PLUGIN_PATH: plugin_project(), **files}
        repo = self.scratch / "bin" / "repo"
        if repo.exists():
            shutil.rmtree(repo)
        tree = []
        with tarfile.open(self.bin / "repo.tgz", "w:gz") as archive:
            for name, contents in sorted(files.items()):
                target = repo / name
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_bytes(contents)
                member = tarfile.TarInfo(f"deployment/{name}")
                member.size = len(contents)
                archive.addfile(member, io.BytesIO(contents))
                blob = f"blob {len(contents)}\0".encode() + contents
                tree.append({"path": name, "type": "blob", "sha": hashlib.sha1(blob).hexdigest()})
        (self.bin / "tree.json").write_text(json.dumps({"truncated": False, "tree": tree}), encoding="utf-8")

    def pins(self, listeners=None, **extra):
        if listeners is None:
            listeners = [
                {"name": "one", "path": "stacks/one/settings.yaml", "setting": "example-one:pinImage"},
                {"name": "front", "path": "stacks/two/settings.yaml", "setting": "example-two:frontImage"},
                {"name": "back", "path": "stacks/two/settings.yaml", "setting": "example-two:backImage"},
            ]
        document = {"repository": DEPLOYMENT, "listeners": listeners, "envoyInfra": PLUGIN_PIN, **extra}
        self.manifest.write_text(json.dumps(document), encoding="utf-8")
        return document

    def run_gate(self, *args, pins=True):
        flags = ["--listeners", "--listener-pins", str(self.manifest)] if pins else []
        return subprocess.run(
            ["bash", str(GATE), "--deployment", DEPLOYMENT, *flags, *args, COMMIT],
            env=self.environment,
            cwd=self.scratch,
            text=True,
            capture_output=True,
            timeout=30,
            check=False,
        )

    def assert_no_reads(self, result):
        self.assertFalse(self.calls.exists(), result.stdout + result.stderr + self.requests())


class SessionPinTest(GateFixture):
    def setUp(self):
        super().setUp()
        self.environment["CLAUDE_CONFIG_DIR"] = str(self.scratch / ".claude")
        self.environment["DAEMON_RELEASE_GATE_PROJECTS"] = str(self.scratch / "missing.json")
        self.environment["DAEMON_RELEASE_GATE_PROJECTS_RENDERER"] = str(self.bin / "renderer")
        self.command("renderer", "exit 1")
        self.session = {"name": "interactive", "path": "custom/prod.yaml", "setting": "example:image"}
        self.args = ("--clients", "--session-pin", str(self.manifest))

    def test_session_pin_is_required_only_for_clients(self):
        for args in (("--clients",), ("--clients", "--session-pin="), ("--session-pin", str(self.manifest)),
                     ("--listeners", "--session-pin", str(self.manifest))):
            with self.subTest(args=args):
                result = self.run_gate(*args, pins=False)
                self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
                self.assertIn("--session-pin", result.stderr)
                self.assert_no_reads(result)

    def test_wrong_repository_and_invalid_pin_fail_before_any_read(self):
        for document in (
            {"repository": "example-org/other", "sessions": self.session},
            {"repository": DEPLOYMENT, "sessions": {**self.session, "path": "../other.yaml"}},
            {"repository": DEPLOYMENT, "sessions": {**self.session, "setting": "image"}},
            {"repository": DEPLOYMENT, "listeners": [self.session]},
        ):
            with self.subTest(document=document):
                self.manifest.write_text(json.dumps(document), encoding="utf-8")
                result = self.run_gate(*self.args, pins=False)
                self.verdict(result, 3, "UNKNOWN")
                self.assert_no_reads(result)

    def test_session_is_checked_even_when_projects_are_unreadable(self):
        self.manifest.write_text(json.dumps({"repository": DEPLOYMENT, "sessions": self.session}), encoding="utf-8")
        self.repository({"custom/prod.yaml": b"config: {}\n"})
        missing = self.run_gate(*self.args, pins=False)
        self.verdict(missing, 3, "UNKNOWN")
        self.assertIn(f"UNKNOWN: interactive: custom/prod.yaml at {HEAD} sets no example:image", missing.stdout)

        self.repository({"custom/prod.yaml": f"config:\n  example:image: {LAGGING_IMAGE}\n".encode()})
        self.command("docker", f"""\
case "$*" in
    *' {LAGGING_IMAGE} version') echo 'legion 1.0.0 commit {LAGGING_REVISION}' ;;
    *"/opt/legion/$GATE_MISSING_CLIENT/package.json") exit 1 ;;
    *' {LAGGING_IMAGE} /opt/legion/pi-envoy/package.json') echo '{{"name":"@sjawhar/pi-envoy"}}' ;;
    *' {LAGGING_IMAGE} /opt/legion/claude-envoy/package.json') echo '{{"name":"@sjawhar/claude-envoy"}}' ;;
    *) exit 1 ;;
esac
""")
        for client in ("pi-envoy", "claude-envoy"):
            with self.subTest(missing=client):
                self.environment["GATE_MISSING_CLIENT"] = client
                incomplete = self.run_gate(*self.args, pins=False)
                self.verdict(incomplete, 3, "UNKNOWN")
                self.assertIn(f"UNKNOWN: interactive image: {LAGGING_IMAGE} carries no @sjawhar/{client}", incomplete.stdout)
                self.assertNotIn("/compare/", self.requests())
        self.environment["GATE_MISSING_CLIENT"] = ""
        behind = self.run_gate(*self.args, pins=False)
        self.verdict(behind, 1, "GATE SHUT")
        self.assertIn(f"GATE SHUT: interactive image (pi-envoy and claude-envoy) runs {LAGGING_REVISION}", behind.stdout)


class ListenerPinsTest(GateFixture):
    def test_named_pins_pass_and_every_file_is_read_at_the_resolved_head(self):
        self.pins()
        result = self.run_gate()
        self.verdict(result, 0, "GATE OPEN")
        for name in ("one", "front", "back"):
            self.assertIn(f"PASS: {name} runs {REVISION} (ahead of {COMMIT})", result.stdout)
        requests = self.requests()
        self.assertEqual(requests.count(f"repos/{DEPLOYMENT}/commits/HEAD"), 1, requests)
        contents = [line for line in requests.splitlines() if "/contents/" in line]
        self.assertTrue(contents, requests)
        for line in contents:
            self.assertIn(f"?ref={HEAD} ", line)

    def test_listeners_without_pins_refuses_before_any_read(self):
        result = self.run_gate("--listeners", pins=False)
        self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
        self.assertIn("--listener-pins", result.stderr)
        self.assert_no_reads(result)

    def test_empty_pins_argument_refuses_before_any_read(self):
        result = self.run_gate("--listeners", "--listener-pins", "", pins=False)
        self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
        self.assertIn("--listener-pins", result.stderr)
        self.assert_no_reads(result)

    def test_pins_without_listeners_refuses_before_any_read(self):
        self.pins()
        for mode in ((), ("--clients",)):
            with self.subTest(mode=mode):
                result = self.run_gate(*mode, "--listener-pins", str(self.manifest), pins=False)
                self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
                self.assertIn("--listener-pins", result.stderr)
                self.assert_no_reads(result)

    def test_unreadable_manifest_is_unknown_before_any_read(self):
        for kind in ("missing", "directory", "unreadable"):
            with self.subTest(kind=kind):
                if self.manifest.is_dir():
                    self.manifest.rmdir()
                elif self.manifest.exists():
                    self.manifest.chmod(0o600)
                    self.manifest.unlink()
                if kind == "directory":
                    self.manifest.mkdir()
                if kind == "unreadable":
                    if os.geteuid() == 0:
                        continue
                    self.pins()
                    self.manifest.chmod(0)
                result = self.run_gate()
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn(f"listener pins {self.manifest}", result.stdout)
                self.assert_no_reads(result)

    def test_wrong_schema_is_unknown_before_any_read(self):
        entry = {"name": "one", "path": "stacks/one/settings.yaml", "setting": "example-one:pinImage"}
        hub = {"program": "apps/vm", "listener": {"name": "vm", "path": "apps/vm/settings.yaml", "setting": "example-vm:listenerImage"}}
        raw_cases = {
            "empty file": b"",
            "not utf-8": b"\xff",
            "not json": b"{",
            "null": b"null",
            "array": b"[]",
            "duplicate field": b'{"repository": "%s", "repository": "%s", "listeners": []}' % (DEPLOYMENT.encode(), DEPLOYMENT.encode()),
            "nan": b'{"repository": "%s", "listeners": NaN}' % DEPLOYMENT.encode(),
        }
        documents = {
            "no listeners": {"repository": DEPLOYMENT},
            "empty listeners": {"repository": DEPLOYMENT, "listeners": []},
            "listeners not a list": {"repository": DEPLOYMENT, "listeners": entry},
            "entry not an object": {"repository": DEPLOYMENT, "listeners": ["one"]},
            "no repository": {"listeners": [entry]},
            "other repository": {"repository": "example-org/other", "listeners": [entry]},
            "unknown top-level field": {"repository": DEPLOYMENT, "listeners": [entry], "vmhub": hub},
            "unknown entry field": {"repository": DEPLOYMENT, "listeners": [{**entry, "stack": "prod"}]},
            "duplicate name": {"repository": DEPLOYMENT, "listeners": [entry, {**entry, "setting": "example-one:other"}]},
            "hub name repeats a listener": {"repository": DEPLOYMENT, "listeners": [entry], "vmHub": {**hub, "listener": {**hub["listener"], "name": "one"}}},
            "hub without listener": {"repository": DEPLOYMENT, "listeners": [entry], "vmHub": {"program": "apps/vm"}},
            "hub without program": {"repository": DEPLOYMENT, "listeners": [entry], "vmHub": {"listener": hub["listener"]}},
            "hub unknown field": {"repository": DEPLOYMENT, "listeners": [entry], "vmHub": {**hub, "stack": "prod"}},
            "hub program empty": {"repository": DEPLOYMENT, "listeners": [entry], "vmHub": {**hub, "program": ""}},
            "hub program escapes": {"repository": DEPLOYMENT, "listeners": [entry], "vmHub": {**hub, "program": "apps/../.."}},
            "hub program root": {"repository": DEPLOYMENT, "listeners": [entry], "vmHub": {**hub, "program": "."}},
        }
        for field in ("name", "path", "setting"):
            documents[f"no {field}"] = {"repository": DEPLOYMENT, "listeners": [{k: v for k, v in entry.items() if k != field}]}
            documents[f"empty {field}"] = {"repository": DEPLOYMENT, "listeners": [{**entry, field: ""}]}
            documents[f"{field} not a string"] = {"repository": DEPLOYMENT, "listeners": [{**entry, field: 1}]}
        for name, value in (
            ("unqualified setting", {"setting": "pinImage"}),
            ("setting with two namespaces", {"setting": "a:b:c"}),
            ("absolute path", {"path": "/stacks/one/settings.yaml"}),
            ("parent path", {"path": "stacks/../../settings.yaml"}),
            ("dot path", {"path": "./stacks/one/settings.yaml"}),
            ("query in path", {"path": "stacks/one/settings.yaml?ref=main"}),
            ("upper-case name", {"name": "One"}),
            ("name with space", {"name": "one two"}),
        ):
            documents[name] = {"repository": DEPLOYMENT, "listeners": [{**entry, **value}]}
        documents = {name: {"envoyInfra": PLUGIN_PIN, **document} for name, document in documents.items()}
        cases = dict(raw_cases)
        cases.update({name: json.dumps(document).encode() for name, document in documents.items()})
        for name, contents in cases.items():
            with self.subTest(case=name):
                self.manifest.write_bytes(contents)
                result = self.run_gate()
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn(f"listener pins {self.manifest}", result.stdout)
                self.assertNotIn("PASS:", result.stdout)
                self.assert_no_reads(result)

    def test_envoy_infra_pin_schema_is_checked_before_any_read(self):
        entry = {"name": "one", "path": "stacks/one/settings.yaml", "setting": "example-one:pinImage"}
        for name, plugin, expected in (
            ("absent", None, "it has no envoyInfra"),
            ("not an object", "plugin", "its envoyInfra is not an object"),
            ("without name", {"path": PLUGIN_PATH}, "its envoyInfra has no name"),
            ("without path", {"name": "plugin"}, "its envoyInfra has no path"),
            ("unknown field", {**PLUGIN_PIN, "setting": "example:image"}, 'its envoyInfra holds the field "setting"'),
            ("upper-case name", {**PLUGIN_PIN, "name": "Plugin"}, "its envoyInfra's name \"Plugin\" is no pin name"),
            ("path escapes", {**PLUGIN_PIN, "path": "stacks/../../Pulumi.yaml"}, "its envoyInfra's path"),
            ("name repeats a listener", {**PLUGIN_PIN, "name": "one"}, "it names the pin one more than once"),
        ):
            with self.subTest(case=name):
                document = {"repository": DEPLOYMENT, "listeners": [entry]}
                if plugin is not None:
                    document["envoyInfra"] = plugin
                self.manifest.write_text(json.dumps(document), encoding="utf-8")
                result = self.run_gate()
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn(f"UNKNOWN: listener pins {self.manifest}: {expected}", result.stdout)
                self.assert_no_reads(result)

    def test_unreadable_pin_file_or_absent_setting_is_unknown(self):
        for name, entry, expected in (
            ("absent file", {"path": "stacks/gone/settings.yaml"}, "cannot read example-org/example-deployment stacks/gone/settings.yaml"),
            ("absent setting", {"setting": "example-one:otherImage"}, f"stacks/one/settings.yaml at {HEAD} sets no example-one:otherImage"),
        ):
            with self.subTest(case=name):
                self.pins([{"name": "one", "path": "stacks/one/settings.yaml", "setting": "example-one:pinImage", **entry}])
                result = self.run_gate()
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn(f"UNKNOWN: one: {expected}", result.stdout)

    def test_ambiguous_or_malformed_settings_never_reach_the_registry(self):
        path = "stacks/one/settings.yaml"
        setting = "example-one:pinImage"
        self.pins([{"name": "one", "path": path, "setting": setting}])
        for document in (
            f'config:\n  {setting}: "{IMAGE}\\0"\n',
            f'config:\n  {setting}: "{IMAGE}\\n"\n',
            f"config:\n  {setting}: |\n    {IMAGE}\n",
            f"config:\n  {setting}: {LAGGING_IMAGE}\n  '{setting}': {IMAGE}\n",
            f"config: {{}}\nconfig:\n  {setting}: {IMAGE}\n",
            f"config:\n  {setting}: true\n",
        ):
            with self.subTest(document=document):
                self.repository({path: document.encode()})
                result = self.run_gate()
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn(f"UNKNOWN: one: cannot read {path}", result.stdout)
                self.assertNotIn("imagetools", self.requests())

    def test_older_image_shuts_and_unreadable_image_is_unknown(self):
        self.repository({
            "stacks/one/settings.yaml": (
                f"config:\n  example-one:pinImage: {IMAGE}\n  example-one:oldImage: {LAGGING_IMAGE}\n"
                f"  example-one:brokenImage: {BROKEN_IMAGE}\n"
            ).encode(),
        })
        self.pins([{"name": "old", "path": "stacks/one/settings.yaml", "setting": "example-one:oldImage"}])
        older = self.run_gate()
        self.verdict(older, 1, "GATE SHUT")
        self.assertIn(f"GATE SHUT: old runs {LAGGING_REVISION} (behind {COMMIT} by 2)", older.stdout)

        self.pins([{"name": "broken", "path": "stacks/one/settings.yaml", "setting": "example-one:brokenImage"}])
        broken = self.run_gate()
        self.verdict(broken, 3, "UNKNOWN")
        self.assertIn(f"UNKNOWN: broken: cannot read {BROKEN_IMAGE}", broken.stdout)

        self.pins([{"name": "one", "path": "stacks/one/settings.yaml", "setting": "example-one:pinImage"}])
        self.environment["GATE_TEST_COMPARE"] = json.dumps({"status": "diverged", "behind_by": 3})
        diverged = self.run_gate()
        self.verdict(diverged, 1, "GATE SHUT")
        self.assertIn(f"GATE SHUT: one runs {REVISION} (diverged from {COMMIT}, behind by 3)", diverged.stdout)

    def test_unidentified_head_is_unknown_and_reads_no_file(self):
        self.pins()
        for answer in ("", "main"):
            with self.subTest(answer=answer):
                if self.calls.exists():
                    self.calls.unlink()
                self.environment["GATE_TEST_HEAD"] = answer
                result = self.run_gate()
                self.verdict(result, 3, "UNKNOWN")
                self.assertNotIn("/contents/", self.requests())
                self.assertNotIn("PASS:", result.stdout)


class EnvoyInfraPinTest(GateFixture):
    def reset_requests(self):
        if self.calls.exists():
            self.calls.unlink()

    def test_envoy_infra_pin_is_judged_by_its_release_tag_at_the_resolved_head(self):
        self.pins()
        result = self.run_gate()
        self.verdict(result, 0, "GATE OPEN")
        self.assertIn(
            f"PASS: plugin runs envoy-infra 3.0.0 from envoy-infra-v3.0.0 at {RELEASE_REVISION} (ahead of {COMMIT})",
            result.stdout,
        )
        requests = self.requests()
        self.assertIn(f"contents/{PLUGIN_PATH}?ref={HEAD} ", requests)
        self.assertNotIn("envoy-cluster", requests)

    def test_older_envoy_infra_release_shuts(self):
        self.repository({
            "stacks/one/settings.yaml": f"config:\n  example-one:pinImage: {IMAGE}\n".encode(),
            PLUGIN_PATH: plugin_project("envoy-infra@1.0.0"),
        })
        self.pins([{"name": "one", "path": "stacks/one/settings.yaml", "setting": "example-one:pinImage"}])
        result = self.run_gate()
        self.verdict(result, 1, "GATE SHUT")
        self.assertIn(
            f"GATE SHUT: plugin runs envoy-infra 1.0.0 from envoy-infra-v1.0.0 at {LAGGING_RELEASE_REVISION} (behind {COMMIT} by 4)",
            result.stdout,
        )
        self.assertIn(f"PASS: one runs {REVISION}", result.stdout)

    def test_unpinned_or_unreadable_envoy_infra_is_unknown(self):
        listener = {"name": "one", "path": "stacks/one/settings.yaml", "setting": "example-one:pinImage"}
        prefix = f"UNKNOWN: plugin: {PLUGIN_PATH} at {HEAD}"
        for name, project, path, expected in (
            ("absent file", None, "stacks/gone/Pulumi.yaml", f"UNKNOWN: plugin: cannot read {DEPLOYMENT} stacks/gone/Pulumi.yaml"),
            ("no package", b"name: example-plugin\n", PLUGIN_PATH, f"{prefix} pins no envoy-infra plugin"),
            ("another source", plugin_project("github.com/example/envoy-infra@v3.0.0"), PLUGIN_PATH,
             f"UNKNOWN: plugin: cannot read {PLUGIN_PATH} at {HEAD}: its envoy-infra package is"),
            ("duplicate key", b"packages:\n  envoy-infra: envoy-infra@3.0.0\n  envoy-infra: envoy-infra@1.0.0\n", PLUGIN_PATH,
             f"UNKNOWN: plugin: cannot read {PLUGIN_PATH} at {HEAD}: it is not YAML: duplicate mapping key"),
            ("not a release version", plugin_project("envoy-infra@latest"), PLUGIN_PATH,
             "UNKNOWN: plugin: envoy-infra latest is no exact release version"),
            ("no release tag", plugin_project("envoy-infra@9.9.9"), PLUGIN_PATH,
             "UNKNOWN: plugin: envoy-infra 9.9.9 has no release tag envoy-infra-v9.9.9 in cybermonklabs/legion"),
        ):
            with self.subTest(case=name):
                self.reset_requests()
                files = {"stacks/one/settings.yaml": f"config:\n  example-one:pinImage: {IMAGE}\n".encode()}
                if project is not None:
                    files[PLUGIN_PATH] = project
                self.repository(files)
                self.pins([listener], envoyInfra={**PLUGIN_PIN, "path": path})
                result = self.run_gate()
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn(expected, result.stdout)
                self.assertIn(f"PASS: one runs {REVISION}", result.stdout)
                if name in ("absent file", "no package", "another source", "duplicate key"):
                    self.assertNotIn("refs/tags/envoy-infra", self.requests())


class VmHubTest(GateFixture):
    def setUp(self):
        super().setUp()
        self.hub = {
            "program": "apps/vm",
            "listener": {"name": "vm", "path": "apps/vm/settings.yaml", "setting": "example-vm:listenerImage"},
        }

    def vm_repository(self, program, settings, module="apps/vm/go.mod", extra=None):
        files = {
            "stacks/one/settings.yaml": f"config:\n  example-one:pinImage: {IMAGE}\n".encode(),
            module: b"module example.invalid/deployment\n",
            "apps/vm/main.go": program,
        }
        files.update(extra or {})
        if settings is not None:
            files["apps/vm/settings.yaml"] = settings
        self.repository(files)
        self.pins(
            [{"name": "one", "path": "stacks/one/settings.yaml", "setting": "example-one:pinImage"}],
            vmHub=self.hub,
        )

    def test_program_in_parent_module_still_requires_a_declared_hub_pin(self):
        for module in ("go.mod", "apps/go.mod"):
            with self.subTest(module=module):
                self.vm_repository(NO_HUB_PROGRAM, None, module)
                absent = self.run_gate()
                self.verdict(absent, 0, "GATE OPEN")
                self.assertIn("NO VM HUB:", absent.stdout)

                self.vm_repository(HUB_PROGRAM, None, module)
                missing = self.run_gate()
                self.verdict(missing, 3, "UNKNOWN")
                self.assertIn("VM HUB: apps/vm/main.go", missing.stdout)
                self.assertIn("cannot read example-org/example-deployment apps/vm/settings.yaml", missing.stdout)

    def test_missing_or_escaping_parent_module_cannot_prove_absence(self):
        for module, extra, reason in (
            ("unrelated/go.mod", {}, "go.mod"),
            ("go.mod", {"go.mod": b"module example.invalid/site\nreplace example.invalid/lib => ../lib\n"}, "outside this repository"),
            ("go.mod", {"apps/go.work": b"use ../../lib\n"}, "outside this repository"),
        ):
            with self.subTest(module=module, extra=extra):
                self.vm_repository(NO_HUB_PROGRAM, None, module, extra)
                result = self.run_gate()
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn(reason, result.stdout)
                self.assertNotIn("NO VM HUB:", result.stdout)

    def test_declared_hub_reads_its_listener_pin(self):
        self.vm_repository(HUB_PROGRAM, f"config:\n  example-vm:listenerImage: {IMAGE}\n".encode())
        result = self.run_gate()
        self.verdict(result, 0, "GATE OPEN")
        self.assertIn(f"VM HUB: apps/vm/main.go:4 at {HEAD} uses NewNatsHub", result.stdout)
        self.assertIn(f"PASS: vm runs {REVISION}", result.stdout)
        self.assertIn(f"PASS: one runs {REVISION}", result.stdout)
        requests = self.requests()
        self.assertEqual(requests.count(f"repos/{DEPLOYMENT}/commits/HEAD"), 1, requests)
        self.assertIn(f"contents/apps/vm/settings.yaml?ref={HEAD}", requests)

    def test_declared_hub_with_no_pin_is_never_open(self):
        for settings in (None, b"config: {}\n", b"config:\n  example-vm:listenerImage: ''\n"):
            with self.subTest(settings=settings):
                self.vm_repository(HUB_PROGRAM, settings)
                result = self.run_gate()
                self.verdict(result, 3, "UNKNOWN")
                self.assertIn("UNKNOWN: vm: ", result.stdout)

    def test_no_declared_hub_reads_no_vm_pin(self):
        self.vm_repository(NO_HUB_PROGRAM, None)
        result = self.run_gate()
        self.verdict(result, 0, "GATE OPEN")
        self.assertIn(f"NO VM HUB: apps/vm/ at {HEAD} declares no gcp:NatsHub", result.stdout)
        self.assertNotIn("apps/vm/settings.yaml", self.requests())

    def test_program_without_go_code_is_unknown(self):
        self.vm_repository(HUB_PROGRAM, f"config:\n  example-vm:listenerImage: {IMAGE}\n".encode())
        self.hub["program"] = "apps/elsewhere"
        self.pins(
            [{"name": "one", "path": "stacks/one/settings.yaml", "setting": "example-one:pinImage"}],
            vmHub=self.hub,
        )
        result = self.run_gate()
        self.verdict(result, 3, "UNKNOWN")
        self.assertIn("UNKNOWN: vm: cannot read the Go files", result.stdout)
        self.assertIn("apps/elsewhere/ holds no Go file", result.stdout)


class LegacyGatePassThroughTest(Fixture):
    def setUp(self):
        super().setUp()
        self.scripts = self.scratch / "scripts"
        (self.scripts / "lib").mkdir(parents=True)
        shutil.copy(LEGACY_GATE, self.scripts / LEGACY_GATE.name)
        for path in (SCRIPTS / "lib").glob("legacy-subjects-gate-*"):
            shutil.copy(path, self.scripts / "lib" / path.name)
        self.release_calls = self.scratch / "release-gate-calls"
        stub = self.scripts / "daemon-release-gate.sh"
        stub.write_text(
            "#!/usr/bin/env bash\n"
            f"printf '%s\\0' \"$@\" >>'{self.release_calls}'\n"
            "printf '\\n' >>'" + str(self.release_calls) + "'\n"
            "echo UNKNOWN\nexit 3\n",
            encoding="utf-8",
        )
        stub.chmod(0o755)
        self.command("kubectl", "printf '%s\\n' \"$*\" >>\"$GATE_TEST_CALLS\"\necho 'error: the stub cluster answers nothing' >&2\nexit 1\n")
        self.environment["LEGACY_SUBJECTS_NAMESPACE"] = "example-namespace"
        self.environment["LEGACY_SUBJECTS_LISTENER_DEPLOYMENT"] = "example-listener"
        self.first = self.scratch / "first.json"
        self.second = self.scratch / "second.json"
        self.earlier()

    def earlier(self, **target):
        record = {
            "gate": "legacy-subjects-gate", "version": 3, "context": "example-context",
            "namespace": "example-namespace", "listener_deployment": "example-listener",
            "started_at": int(time.time()) - 400, "finished_at": int(time.time()) - 390,
            "read_at": "1970-01-01T00:00:00Z", "listeners": [],
        }
        for field, value in target.items():
            if value is None:
                record.pop(field)
            else:
                record[field] = value
        self.first.write_text(json.dumps(record), encoding="utf-8")

    def run_legacy(self, *extra):
        return subprocess.run(
            ["bash", str(self.scripts / LEGACY_GATE.name), "--context", "example-context",
             "--record", str(self.second), "--since", str(self.first),
             "--deployment", DEPLOYMENT, "--new-form-commit", NEW_FORM_COMMIT,
             "--hub-statefulset", "example-hub", "--publisher", "example-user=one", *extra],
            env=self.environment,
            cwd=self.scratch,
            text=True,
            capture_output=True,
            timeout=60,
            check=False,
        )

    def release_runs(self):
        if not self.release_calls.exists():
            return []
        runs = self.release_calls.read_text(encoding="utf-8").split("\n")
        return [run.split("\0")[:-1] for run in runs if run]

    def test_second_reading_passes_each_pin_file_to_its_census(self):
        manifest = self.scratch / "listener pins.json"
        session = self.scratch / "session pin.json"
        result = self.run_legacy("--listener-pins", str(manifest), "--session-pin", str(session))
        self.assertEqual(result.returncode, 3, result.stdout + result.stderr)
        self.assertIn(
            ["--deployment", DEPLOYMENT, "--listeners", "--listener-pins", str(manifest), NEW_FORM_COMMIT],
            self.release_runs(),
        )
        self.assertIn(
            ["--deployment", DEPLOYMENT, "--clients", "--session-pin", str(session), NEW_FORM_COMMIT],
            self.release_runs(),
        )

    def test_missing_pin_files_skip_both_censuses(self):
        result = self.run_legacy()
        self.assertEqual(result.returncode, 3, result.stdout + result.stderr)
        self.assertEqual(self.release_runs(), [])
        self.assertIn("--session-pin <file>", result.stdout)
        self.assertIn("--listener-pins <pins>", result.stdout)

    def test_listener_pins_value_is_required(self):
        result = self.run_legacy("--listener-pins")
        self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
        self.assertIn("--listener-pins takes a value", result.stderr)

    def test_target_comes_from_the_operator_and_is_recorded(self):
        result = self.run_legacy("--listener-pins", str(self.scratch / "pins.json"))
        self.assertEqual(result.returncode, 3, result.stdout + result.stderr)
        self.assertIn("-n example-namespace get deployment example-listener -o json", self.requests())
        self.assertNotIn("-n envoy ", self.requests())
        record = json.loads(self.second.read_text(encoding="utf-8"))
        self.assertEqual(record["namespace"], "example-namespace")
        self.assertEqual(record["listener_deployment"], "example-listener")

    def test_missing_or_invalid_target_refuses_before_kubectl(self):
        for variable in ("LEGACY_SUBJECTS_NAMESPACE", "LEGACY_SUBJECTS_LISTENER_DEPLOYMENT"):
            for value in (None, "", "Bad_Name", "a/b", "-leading"):
                with self.subTest(variable=variable, value=value):
                    environment = dict(self.environment)
                    if value is None:
                        self.environment.pop(variable)
                    else:
                        self.environment[variable] = value
                    result = self.run_legacy("--listener-pins", str(self.scratch / "pins.json"))
                    self.environment = environment
                    self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
                    self.assertIn(variable, result.stderr)
                    self.assertEqual(self.requests(), "")
                    self.assertFalse(self.second.exists())

    def test_since_record_must_name_the_same_target(self):
        for target, expected in (
            ({"namespace": None}, "records no namespace"),
            ({"listener_deployment": None}, "records no listener_deployment"),
            ({"namespace": "other-namespace"}, "read other-namespace/example-listener, not example-namespace/example-listener"),
            ({"listener_deployment": "other-listener"}, "read example-namespace/other-listener, not example-namespace/example-listener"),
        ):
            with self.subTest(target=target):
                self.earlier(**target)
                result = self.run_legacy("--listener-pins", str(self.scratch / "pins.json"))
                self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
                self.assertIn(expected, result.stderr)
                self.assertEqual(self.requests(), "")


if __name__ == "__main__":
    unittest.main()
