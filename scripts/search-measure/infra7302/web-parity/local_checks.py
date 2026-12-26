#!/usr/bin/env python3
"""Exercise proof boundaries without Bazel, Bun, cloud calls or a Job."""

import argparse
import copy
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import tarfile
import unittest

HERE = Path(__file__).resolve().parent


def load(name):
    spec = importlib.util.spec_from_file_location(name, HERE / f"{name}.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


proof = load("proof")
launch = load("launch")
HELPER = None


def resource_fixture():
    return {
        "runner": {"cpu_request": 5, "cpu_limit": 7, "memory_request": "96Gi", "memory_limit": "96Gi",
                   "ephemeral_storage_request": "400Gi", "ephemeral_storage_limit": "400Gi",
                   "work_disk": "400Gi", "deadline_seconds": 21600, "one_shot": True},
        "bazel": {"jobs": 7, "local_cpu": 7, "local_memory_mib": 49152,
                  "local_test_jobs": 4, "test_timeout": "60,300,900,4200"},
    }


def job_fixture(binding):
    return {
        "apiVersion": "batch/v1", "kind": "Job",
        "metadata": {"labels": {"theorem.dev/kind": (
            "dispatch-web-output-capture" if binding["purpose"] == "capture" else "dispatch-web-parity")}},
        "spec": {"backoffLimit": 0, "activeDeadlineSeconds": 21600,
                 "template": {"metadata": {
                     "labels": {"theorem.dev/kind": (
                         "dispatch-web-output-capture" if binding["purpose"] == "capture" else "dispatch-web-parity")},
                     "annotations": {"size.theorem.dev/source": "placeholder"}}, "spec": {
                     "restartPolicy": "Never", "activeDeadlineSeconds": 21600,
                     "nodeSelector": {"cloud.google.com/compute-class": "example-class"},
                     "initContainers": [],
                     "volumes": [{"name": "work", "emptyDir": {"sizeLimit": "400Gi"}}],
                     "containers": [{
                         "name": "test",
                         "resources": {
                             "requests": {"cpu": "5", "memory": "96Gi", "ephemeral-storage": "400Gi"},
                             "limits": {"cpu": "7", "memory": "96Gi", "ephemeral-storage": "400Gi"}},
                         "env": [{"name": name, "value": value} for name, value in {
                             "RT_REF": binding["runner_ref"], "RT_CLASS": "example-class",
                             "RT_RUNTIME": "native", "RT_GOMAXPROCS": "7", "RT_ONE_SHOT": "1",
                             "RT_INPUT_SPECS": "parity=" + binding["input"]["pin"],
                             "RT_ARTIFACTS": "/work/out", "RT_DEADLINE_MINUTES": "360",
                             "RT_CMD": launch.command_body(binding).replace("$", "$$")}.items()],
                     }],
                 }}},
    }


def action_fixture():
    paths = ["bazel/bun/build.sh", "external/bun/bun", "bazel/tools/bun-checkout.sh",
             "external/install/install.tar", "bazel-out/bin/packages/dispatch/route_budget_web_dist.files",
             "bazel-out/bin/packages/dispatch/route_budget_web_dist"]
    argv = [*paths[:4], "packages/dispatch", "", "web/dist", paths[5], paths[4], "",
            "bun", "--bun", "run", "build:web", "--", "--manifest"]
    return {
        "targets": [{"id": 1, "label": proof.ROUTE}],
        "pathFragments": [{"id": i + 1, "label": path} for i, path in enumerate(paths)],
        "artifacts": [{"id": i + 1, "pathFragmentId": i + 1, **({"isTreeArtifact": True} if i == 5 else {})}
                      for i in range(len(paths))],
        "depSetOfFiles": [{"id": 1, "directArtifactIds": [1, 2, 3, 4, 5]}],
        "actions": [{"targetId": 1, "mnemonic": "BunBuild", "arguments": argv,
                     "environmentVariables": [{"key": "PATH", "value": "/usr/bin:/bin"},
                                              {"key": "DISPATCH_BUILD", "value": "bazel"}],
                     "inputDepSetIds": [1], "outputIds": [6]}],
    }


class Boundaries(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="web-parity-fixture-")
        self.root = Path(self.temp.name)

    def tearDown(self):
        self.temp.cleanup()

    def trees(self):
        roots = [self.root / name for name in ("original", "derived", "route")]
        for root in roots:
            for name, data in {"index.html": b"page\n", ".hidden": b"hidden\n",
                               "assets/a.js": b"script\n", "assets/a.js.gz": b"gzip\x00",
                               "source-maps/a.js.map": b"{}\n",
                               "THIRD_PARTY_NOTICES.txt": b"license\n"}.items():
                path = root / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_bytes(data)
        (roots[2] / ".vite").mkdir()
        (roots[2] / ".vite/manifest.json").write_bytes(b"{}\n")
        notice = self.root / "notice.txt"
        notice.write_bytes(b"license\n")
        return (*roots, notice)

    def compare(self, roots):
        return proof.compare_trees(*roots, self.root / "evidence")

    def test_compares_every_file_including_hidden_maps_and_compression(self):
        result = self.compare(self.trees())
        self.assertEqual(result["regular_files"], 6)
        self.assertEqual(result["byte_comparisons"], 13)
        self.assertTrue((self.root / "evidence/route-only.jsonl").is_file())

    def test_same_length_hidden_byte_mismatch_is_not_a_hash_only_pass(self):
        roots = self.trees()
        (roots[0] / ".hidden").write_bytes(b"HIDDEN\n")
        with self.assertRaisesRegex(ValueError, "bytes differ"):
            self.compare(roots)

    def test_missing_compressed_file_refuses_path_mismatch(self):
        roots = self.trees()
        (roots[1] / "assets/a.js.gz").unlink()
        with self.assertRaisesRegex(ValueError, "paths differ"):
            self.compare(roots)

    def test_derived_symlink_is_reported_and_refused(self):
        roots = self.trees()
        (roots[1] / "link").symlink_to("index.html")
        with self.assertRaisesRegex(ValueError, "non-regular"):
            self.compare(roots)
        self.assertIn('"kind":"symlink"', (self.root / "evidence/derived.entries.jsonl").read_text())

    def test_extra_hidden_route_metadata_is_refused(self):
        roots = self.trees()
        (roots[2] / ".vite/.unexpected").write_bytes(b"extra")
        with self.assertRaisesRegex(ValueError, "metadata"):
            self.compare(roots)

    def test_notice_extraction_bytes_are_compared(self):
        roots = self.trees()
        roots[3].write_bytes(b"WRONG!!\n")
        with self.assertRaisesRegex(ValueError, "bytes differ"):
            self.compare(roots)

    def test_exact_route_action_replays_original_script_branch(self):
        action = proof.parse_action(action_fixture(), "bazel-out/bin/packages/dispatch/route_budget_web_dist")
        argv = proof.independent_argv(action, "web-parity-original/dist")
        self.assertEqual(len(argv), 10)
        self.assertEqual(argv[5], "build:web")
        self.assertEqual(argv[7], "web-parity-original/dist")
        self.assertEqual(argv[:5], action["argv"][:5])
        self.assertEqual(argv[8:], action["argv"][8:10])

    def test_action_shape_environment_and_input_drift_refuse(self):
        mutations = [lambda d: d["actions"].append(copy.deepcopy(d["actions"][0])),
                     lambda d: d["actions"][0]["arguments"].append("--extra"),
                     lambda d: d["actions"][0]["environmentVariables"].append({"key": "DISPATCH_TEST_HOOKS", "value": "1"}),
                     lambda d: d["actions"][0]["arguments"].__setitem__(9, "overlay"),
                     lambda d: d["actions"][0].__setitem__("outputIds", [5, 6]),
                     lambda d: d["depSetOfFiles"][0].__setitem__("directArtifactIds", [1, 2])]
        for mutate in mutations:
            document = action_fixture()
            mutate(document)
            with self.subTest(mutation=mutate), self.assertRaises(ValueError):
                proof.parse_action(document, "bazel-out/bin/packages/dispatch/route_budget_web_dist")

    def test_real_helper_valid_missing_and_hidden_extra_cases(self):
        result = proof.helper_fixtures(HELPER, self.root / "helper")
        self.assertEqual(result["valid"], 0)
        self.assertNotEqual(result["missing"], 0)
        self.assertNotEqual(result["extra-hidden"], 0)

    def test_first_real_exit_survives_collection_failure(self):
        recorder = proof.Recorder(self.root / "record")
        self.assertEqual(recorder.run("first", ["bash", "-c", "exit 23"], check=False), 23)
        self.assertEqual(recorder.run("collection", ["bash", "-c", "exit 41"], check=False), 41)
        self.assertEqual(recorder.first_failure, 23)
        records = [json.loads(line) for line in (self.root / "record/commands.jsonl").read_text().splitlines()]
        self.assertEqual([row["raw_exit"] for row in records], [23, 41])

    def test_launcher_rejects_bad_pins_before_calling_runner(self):
        runner = self.root / "runner.sh"
        marker = self.root / "called"
        runner.write_text(f'#!/usr/bin/env bash\nprintf called > "{marker}"\nexit 37\n')
        payload = self.root / "input.tar.gz"
        payload.write_bytes(b"sealed")
        binding = {"purpose": "parity", "candidate": "1" * 40, "tree": "2" * 40, "measurement": "3" * 40,
                   "base": "4" * 40, "runner_ref": "5" * 40, "runner_sha256": "0" * 64, "payload": str(payload),
                   "input": {"pin": "parity/object#7@" + proof.sha256(payload), "bytes": 6,
                             "readback_sha256": proof.sha256(payload)}}
        binding["resources"] = resource_fixture()
        binding_file = self.root / "binding.json"
        for pin in ("object#0@" + "a" * 64, "../object#1@" + "a" * 64, "object#1@bad"):
            binding["input"]["pin"] = pin
            binding_file.write_text(json.dumps(binding))
            refused = subprocess.run(["python3", HERE / "launch.py", "invoke", "dry-run",
                                      "--runner", runner, "--binding", binding_file,
                                      "--log", self.root / "remote.log", "--expect-secs", "7200",
                                      "--runner-class", "example-class", "--owner", "example", "--project", "example"],
                                     capture_output=True, check=False)
            self.assertNotEqual(refused.returncode, 0)
            self.assertIn(b"input pin", refused.stderr)
            self.assertFalse(marker.exists())
            self.assertFalse((self.root / "run.started.json").exists())
        binding["input"]["pin"] = "parity/object#7@" + proof.sha256(payload)
        binding_file.write_text(json.dumps(binding))
        failed = subprocess.run(["python3", HERE / "launch.py", "invoke", "dry-run",
                                 "--runner", runner, "--binding", binding_file,
                                 "--log", self.root / "remote.log", "--expect-secs", "7200",
                                 "--runner-class", "example-class", "--owner", "example", "--project", "example"],
                                capture_output=True, check=False)
        self.assertNotEqual(failed.returncode, 0)
        self.assertIn(b"runner digest", failed.stderr)
        self.assertFalse(marker.exists())

    def test_runner_stub_receives_bound_argv_and_its_exit_is_preserved(self):
        runner = self.root / "runner.sh"
        log = self.root / "runner-argv.json"
        runner.write_text('#!/usr/bin/env bash\npython3 -c '
                          "'import json,os,sys; json.dump(sys.argv[1:],open(os.environ[\"STUB_ARGS\"],\"w\"))' \"$@\"\nexit 37\n")
        binding = {"purpose": "parity", "candidate": "1" * 40, "tree": "2" * 40, "measurement": "3" * 40,
                   "base": "4" * 40, "runner_ref": "5" * 40, "runner_sha256": proof.sha256(runner),
                   "input": {"pin": "parity/object#7@" + "a" * 64, "bytes": 10, "readback_sha256": "a" * 64}}
        binding["resources"] = resource_fixture()
        for selected, kind in (("parity", "dispatch-web-parity"), ("capture", "dispatch-web-output-capture")):
            binding["purpose"] = selected
            if selected == "capture":
                capture = self.capture_fixture("bound-argv-capture")
                binding["capture_reference"] = json.loads(capture["seal"].read_text())["capture_reference"]
            argv = launch.runner_argv(runner, binding, "dry-run", self.root / "remote.log", 7200,
                                      "example-class", "example", "example")
            status = subprocess.run(argv, env={**os.environ, "STUB_ARGS": str(log)}, check=False).returncode
            self.assertEqual(status, 37)
            seen = json.loads(log.read_text())
            self.assertEqual(seen[seen.index("--ref") + 1], "5" * 40)
            self.assertEqual(seen[seen.index("--class") + 1], "example-class")
            self.assertEqual(seen[seen.index("--input") + 1], "parity=parity/object#7@" + "a" * 64)
            self.assertIn("--dry-run", seen)
            self.assertNotIn("--second-ref", seen)
            self.assertIn("--one-shot", seen)
            self.assertIn("--sh", seen)
            for flag, value in (("--kind", kind), ("--size-source", "placeholder"),
                                ("--cpu-request", "5"), ("--cpus", "7"), ("--mem-request", "96Gi"),
                                ("--mem", "96Gi"), ("--work-disk", "400Gi"), ("--deadline", "21600")):
                self.assertEqual(seen.count(flag), 1)
                self.assertEqual(seen[seen.index(flag) + 1], value)
            self.assertNotIn("--request-limits", seen)
            self.assertIn("--resources-sha256", seen[seen.index("--sh") + 1])

    def test_binding_refuses_changed_local_payload(self):
        payload = self.root / "input.tar.gz"
        payload.write_bytes(b"sealed")
        binding = {"input": {"pin": "parity/object#7@" + proof.sha256(payload),
                             "bytes": 6, "readback_sha256": proof.sha256(payload)}}
        launch.check_payload(payload, binding)
        payload.write_bytes(b"CHANGED")
        with self.assertRaisesRegex(ValueError, "input bytes"):
            launch.check_payload(payload, binding)

    def test_run_refuses_a_changed_reviewed_job_before_calling_runner(self):
        _, _, _, called, forecast, common = self.launcher_packet()
        command = ["python3", HERE / "launch.py", "invoke"]
        dry = subprocess.run([*command, "dry-run", *common], capture_output=True, check=False)
        self.assertEqual(dry.returncode, 0, dry.stderr)
        record = json.loads((self.root / "dry-run.record.json").read_text())
        job = Path(record["job"])
        changed = json.loads(job.read_text())
        changed["metadata"]["labels"]["theorem.dev/kind"] = "dispatch-web-output-capture"
        job.write_text(json.dumps(changed))
        failed = subprocess.run([*command, "run", *common, "--forecast", forecast,
                                 "--forecast-sha256", proof.sha256(forecast),
                                 "--reviewed-job-sha256", record["job_sha256"]],
                                capture_output=True, check=False)
        self.assertNotEqual(failed.returncode, 0)
        self.assertIn(b"binding differs", failed.stderr)
        self.assertEqual(len(called.read_text().splitlines()), 1)
        self.assertFalse((self.root / "run.started.json").exists())

    def launcher_packet(self, *, purpose="parity"):
        runner, called = self.root / "runner.sh", self.root / "called"
        fixture = self.root / "rendered.json"
        runner.write_text("#!/usr/bin/env bash\npython3 - \"$@\" <<'PY'\n"
                          "import json,sys\nfrom pathlib import Path\n"
                          "argv = sys.argv[1:]\n"
                          f"with Path({str(called)!r}).open('a') as handle:\n"
                          "    handle.write(json.dumps(argv) + '\\n')\n"
                          "if '--dry-run' in argv:\n"
                          "    log = argv[argv.index('--out') + 1]\n"
                          f"    Path(log.removesuffix('.log') + '.job.json').write_bytes(Path({str(fixture)!r}).read_bytes())\n"
                          "    print('fixture manager acknowledgement: job.batch/fixture (server dry run)', file=sys.stderr)\n"
                          "    sys.exit(0)\n"
                          "sys.exit(37)\nPY\n")
        payload = self.root / "input.tar.gz"
        payload.write_bytes(b"sealed")
        binding = {"purpose": purpose, "candidate": "1" * 40, "tree": "2" * 40, "measurement": "3" * 40,
                   "base": "4" * 40, "runner_ref": "5" * 40, "runner_sha256": proof.sha256(runner),
                   "payload": str(payload), "resources": resource_fixture(),
                   "input": {"pin": "parity/object#7@" + proof.sha256(payload), "bytes": 6,
                             "readback_sha256": proof.sha256(payload)}}
        if purpose == "capture":
            capture = self.capture_fixture("launcher-capture")
            binding["capture_reference"] = json.loads(capture["seal"].read_text())["capture_reference"]
        binding_file = self.root / "binding.json"
        binding_file.write_text(json.dumps(binding))
        fixture.write_text(json.dumps(job_fixture(binding)))
        forecast = self.root / "forecast.md"
        forecast.write_text("Reviewed bound.\n")
        common = ["--runner", runner, "--binding", binding_file, "--log", self.root / "remote.log",
                  "--expect-secs", "7200", "--runner-class", "example-class",
                  "--owner", "example", "--project", "example"]
        return binding, binding_file, fixture, called, forecast, common

    def test_missing_malformed_or_changed_profile_refuses_launcher_and_proof_before_work(self):
        binding, binding_file, _, called, _, common = self.launcher_packet()
        profiles = [None, [], {}, {**resource_fixture(), "unexpected": 1}]
        for group, settings in resource_fixture().items():
            for key, value in settings.items():
                missing = resource_fixture()
                del missing[group][key]
                changed = resource_fixture()
                changed[group][key] = (not value if type(value) is bool else value + 1 if type(value) is int
                                       else value + "-changed")
                profiles.extend((missing, changed))
        malformed = resource_fixture()
        malformed["runner"]["cpu_request"] = 5.0
        profiles.append(malformed)
        for index, profile in enumerate(profiles):
            with self.subTest(profile=profile):
                wrong = {**binding, "resources": profile}
                if profile is None:
                    del wrong["resources"]
                binding_file.write_text(json.dumps(wrong))
                refused = subprocess.run(["python3", HERE / "launch.py", "invoke", "dry-run", *common],
                                         capture_output=True, check=False)
                self.assertNotEqual(refused.returncode, 0)
                self.assertIn(b"resource profile", refused.stderr)
                self.assertFalse(called.exists())
                out = self.root / f"proof-refused-{index}"
                refused = subprocess.run(["python3", HERE / "proof.py", "run", "--seal", binding_file,
                                          "--source", self.root / "absent-source", "--out", out,
                                          "--bun-digest", "a" * 64], capture_output=True, check=False)
                self.assertNotEqual(refused.returncode, 0)
                self.assertIn(b"resource profile", refused.stderr)
                self.assertFalse(out.exists())
        binding_file.write_text(json.dumps(binding))
        preflight = subprocess.run(["python3", HERE / "proof.py", "resources", "--seal", binding_file,
                                    "--out", self.root / "resources.json"], capture_output=True, check=False)
        self.assertEqual(preflight.returncode, 0, preflight.stderr)
        self.assertEqual(json.loads((self.root / "resources.json").read_text()), resource_fixture())

    def test_proof_passes_sealed_flags_to_processes_and_keeps_first_raw_exit(self):
        source, bin_dir = self.root / "source", self.root / "bin"
        (source / "packages/dispatch").mkdir(parents=True)
        shutil.copyfile(HELPER, source / "packages/dispatch/web-dist.bzl")
        bin_dir.mkdir()
        bazel = bin_dir / "bazel"
        bazel.write_text("#!/usr/bin/env python3\nimport sys\n"
                         "sys.exit(0 if sys.argv[1] == 'build' else 23 if sys.argv[1] == 'test' else 41)\n")
        bazel.chmod(0o755)
        seal = {"purpose": "parity", "candidate": "1" * 40, "tree": "2" * 40, "measurement": "3" * 40,
                "base": "4" * 40, "runner_ref": "5" * 40, "base_kind": "pull-request",
                "registry_mode": "head", "resources": resource_fixture()}
        seal_file, out = self.root / "seal.json", self.root / "proof"
        seal_file.write_text(json.dumps(seal))
        result = subprocess.run(["python3", HERE / "proof.py", "run", "--seal", seal_file,
                                 "--source", source, "--out", out, "--bun-digest", "a" * 64],
                                env={**os.environ, "PATH": str(bin_dir) + ":" + os.environ["PATH"]},
                                capture_output=True, check=False)
        self.assertEqual(result.returncode, 23, result.stderr)
        rows = {row["name"]: row for row in map(json.loads, (out / "commands.jsonl").read_text().splitlines())}
        for name in ("focused-build", "focused-tests"):
            for flag in ("--jobs=7", "--local_resources=cpu=7", "--local_resources=memory=49152"):
                self.assertEqual(rows[name]["argv"].count(flag), 1)
        self.assertIn("--local_test_jobs=4", rows["focused-tests"]["argv"])
        self.assertIn("--test_timeout=60,300,900,4200", rows["focused-tests"]["argv"])
        self.assertEqual(rows["focused-tests"]["raw_exit"], 23)
        self.assertNotEqual(rows["collect-test-logs"]["raw_exit"], 0)
        self.assertEqual(rows["bazel-shutdown"]["raw_exit"], 41)
        self.assertEqual(json.loads((out / "effective-resources.json").read_text()), resource_fixture())
        self.assertEqual(json.loads((out / "result.json").read_text())["first_command_failure"], 23)

    def capture_fixture(self, name, *, purpose="capture", build_exit=0, test_exit=23, analysis_exit=0,
                        shutdown_exit=0, with_output=True, action_drift=False, input_drift=False,
                        reference_drift=False, install_drift=False):
        root = self.root / name
        source, execroot, bin_dir = root / "source", root / "execroot", root / "bin"
        bin_dir.mkdir(parents=True)
        (source / "packages/dispatch").mkdir(parents=True)
        shutil.copyfile(HELPER, source / "packages/dispatch/web-dist.bzl")
        action = action_fixture()
        argv = action["actions"][0]["arguments"]
        source_name = "packages/dispatch/package.json"
        action["pathFragments"].append({"id": 7, "label": source_name})
        action["artifacts"].append({"id": 7, "pathFragmentId": 7})
        action["depSetOfFiles"][0]["directArtifactIds"].append(7)
        analysis_log = root / "analysis.json"
        inputs = {
            argv[0]: b"wrapper\n",
            argv[2]: b"#!/usr/bin/env bash\nexit 0\n",
            argv[3]: b"frozen-install\n",
            argv[8]: (source_name + "\n").encode(),
            source_name: b'{"name":"fixture"}\n',
            argv[1]: ("#!/usr/bin/env python3\nimport json,sys\nfrom pathlib import Path\n"
                      f"Path({str(analysis_log)!r}).write_text(json.dumps(sys.argv[1:]))\n"
                      f"sys.exit({analysis_exit})\n").encode(),
        }
        for path, data in inputs.items():
            target = execroot / path
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(data + (b"changed\n" if install_drift and path == argv[3] else b""))
            target.chmod(0o755)
            if path in (argv[0], argv[2], source_name):
                target = source / path
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_bytes(data + (b"changed\n" if input_drift and path == source_name else b""))
        install = (execroot / argv[3]).parent
        for sibling in ("members.txt", "workspaces.txt", "install.sha256"):
            (install / sibling).write_text("fixture\n")
        blobs = {".vite/manifest.json": b"{}\n", ".hidden": b"hidden\n", "index.html": b"page\n",
                 "assets/a.js": b"script\n", "assets/a.js.gz": b"gzip\x00",
                 "source-maps/a.js.map": b"{}\n", "THIRD_PARTY_NOTICES.txt": b"license\n"}
        if with_output:
            for path, data in blobs.items():
                target = execroot / argv[7] / path
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_bytes(data)
        rows = [{"path": path, "bytes": len(data), "sha256": hashlib.sha256(data).hexdigest()}
                for path, data in sorted(blobs.items())]
        if reference_drift:
            rows[0]["sha256"] = "0" * 64
        seal = {"purpose": purpose, "candidate": "1" * 40, "tree": "2" * 40, "measurement": "3" * 40,
                "base": "4" * 40, "runner_ref": "5" * 40, "base_kind": "pull-request",
                "registry_mode": "head", "resources": resource_fixture()}
        if purpose == "capture":
            seal["capture_reference"] = {"candidate": seal["candidate"], "tree": seal["tree"],
                                         "artifact_sha256": "a" * 64, "inventory_sha256": "b" * 64,
                                         "expected_install_sha256": hashlib.sha256(inputs[argv[3]]).hexdigest(),
                                         "files": rows}
        if action_drift:
            action["actions"][0]["arguments"].append("--changed-production-command")
        bazel = bin_dir / "bazel"
        bazel.write_text(
            "#!/usr/bin/env python3\nimport json,sys\n"
            f"action = {action!r}\n"
            "command = sys.argv[1]\n"
            f"if command == 'build': sys.exit({build_exit})\n"
            f"if command == 'test': sys.exit({test_exit})\n"
            "if command == 'aquery': print(json.dumps(action))\n"
            f"elif command == 'cquery': print({argv[7]!r})\n"
            f"elif command == 'info': print({str(execroot)!r})\n"
            f"elif command == 'shutdown': sys.exit({shutdown_exit})\n"
            "else: sys.exit(67)\n")
        bazel.chmod(0o755)
        git = bin_dir / "git"
        git.write_text("#!/usr/bin/env python3\nimport sys\n"
                       f"if 'ls-tree' in sys.argv: sys.stdout.buffer.write({(source_name + chr(0)).encode()!r})\n"
                       "elif 'diff' not in sys.argv: sys.exit(68)\n")
        git.chmod(0o755)
        seal_file, out = root / "seal.json", root / "out"
        seal_file.write_text(json.dumps(seal))
        return {"root": root, "source": source, "execroot": execroot, "bin": bin_dir, "seal": seal_file,
                "out": out, "bun_digest": hashlib.sha256(inputs[argv[1]]).hexdigest(),
                "blobs": blobs, "rows": rows, "analysis_log": analysis_log}

    def run_capture_fixture(self, fixture, command="capture"):
        return subprocess.run(
            ["python3", HERE / "proof.py", command, "--seal", fixture["seal"],
             "--source", fixture["source"], "--out", fixture["out"], "--bun-digest", fixture["bun_digest"]],
            env={**os.environ, "PATH": str(fixture["bin"]) + ":" + os.environ["PATH"]},
            capture_output=True, check=False)

    def assert_retained_output(self, fixture):
        retained = fixture["out"] / "retained-output"
        paths = {path.relative_to(retained / "route").as_posix(): path.read_bytes()
                 for path in (retained / "route").rglob("*") if path.is_file()}
        self.assertEqual(paths, fixture["blobs"])
        rows = [json.loads(line) for line in (retained / "route.manifest.jsonl").read_text().splitlines()]
        expected = [{"path": path, "bytes": len(data), "sha256": hashlib.sha256(data).hexdigest()}
                    for path, data in sorted(fixture["blobs"].items())]
        self.assertEqual(rows, expected)
        self.assertTrue(json.loads((retained / "capture.json").read_text())["complete"])

    def test_capture_builds_only_route_and_retains_hidden_manifest_maps_and_all_bytes(self):
        fixture = self.capture_fixture("success")
        result = self.run_capture_fixture(fixture)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assert_retained_output(fixture)
        rows = [json.loads(line) for line in (fixture["out"] / "commands.jsonl").read_text().splitlines()]
        build = next(row for row in rows if row["name"] == "capture-build")
        self.assertEqual([arg for arg in build["argv"] if arg.startswith("//")], [proof.ROUTE])
        self.assertFalse(any(row["argv"][0] == "bazel" and row["argv"][1] == "test" for row in rows))
        self.assertNotIn("independent-production", [row["name"] for row in rows])
        analysis = json.loads(fixture["analysis_log"].read_text())
        self.assertEqual(analysis, ["--bun", "web/scripts/page-weight.ts", "static",
                                    str(fixture["out"] / "retained-output/route")])
        record = json.loads((fixture["out"] / "capture-result.json").read_text())
        self.assertTrue(record["reference_match"])
        self.assertFalse(record["parity"])
        self.assertFalse(record["route_budget_pass"])
        self.assertFalse((fixture["out"] / "result.json").exists())

    def test_capture_analysis_failure_keeps_complete_output_and_raw_nonzero(self):
        fixture = self.capture_fixture("analysis-failed", analysis_exit=19, shutdown_exit=41)
        result = self.run_capture_fixture(fixture)
        self.assertEqual(result.returncode, 19, result.stderr)
        self.assert_retained_output(fixture)
        record = json.loads((fixture["out"] / "capture-result.json").read_text())
        self.assertEqual(record["first_command_failure"], 19)
        self.assertEqual(record["exit"], 19)

    def test_capture_failed_build_keeps_available_output_and_failure_precedence(self):
        for with_output in (True, False):
            with self.subTest(with_output=with_output):
                fixture = self.capture_fixture(f"build-failed-{with_output}", build_exit=23,
                                               shutdown_exit=41, with_output=with_output)
                result = self.run_capture_fixture(fixture)
                self.assertEqual(result.returncode, 23, result.stderr)
                record = json.loads((fixture["out"] / "capture-result.json").read_text())
                self.assertEqual(record["first_command_failure"], 23)
                self.assertFalse(fixture["analysis_log"].exists())
                if with_output:
                    self.assert_retained_output(fixture)
                else:
                    self.assertFalse((fixture["out"] / "retained-output/capture.json").exists())

    def test_capture_missing_output_is_not_success(self):
        fixture = self.capture_fixture("missing", with_output=False)
        result = self.run_capture_fixture(fixture)
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse(fixture["analysis_log"].exists())
        self.assertFalse((fixture["out"] / "retained-output/capture.json").exists())

    def test_capture_refuses_command_input_or_reference_drift_before_attribution(self):
        for drift in ("action_drift", "input_drift", "reference_drift"):
            with self.subTest(drift=drift):
                fixture = self.capture_fixture(drift, **{drift: True})
                result = self.run_capture_fixture(fixture)
                self.assertNotEqual(result.returncode, 0)
                self.assert_retained_output(fixture)
                self.assertFalse(fixture["analysis_log"].exists())
                if drift == "reference_drift":
                    comparison = json.loads((fixture["out"] / "reference-comparison.json").read_text())
                    self.assertFalse(comparison["equal"])

    def test_capture_refuses_wrong_install_before_reference_match_or_attribution(self):
        fixture = self.capture_fixture("wrong-install", install_drift=True)
        result = self.run_capture_fixture(fixture)
        self.assertNotEqual(result.returncode, 0)
        self.assert_retained_output(fixture)
        out = fixture["out"]
        self.assertIn("expected producer install", (out / "failure.txt").read_text())
        digests = json.loads((out / "action-input-digests.json").read_text())
        install = next(row for row in digests if row["path"] == "external/install/install.tar")
        self.assertEqual(install["sha256"], proof.sha256(fixture["execroot"] / install["path"]))
        expected = json.loads(fixture["seal"].read_text())["capture_reference"]["expected_install_sha256"]
        self.assertNotEqual(install["sha256"], expected)
        self.assertFalse((out / "reference-comparison.json").exists())
        self.assertFalse((out / "action-binding.json").exists())
        self.assertFalse(fixture["analysis_log"].exists())
        commands = [json.loads(line)["name"] for line in (out / "commands.jsonl").read_text().splitlines()]
        self.assertNotIn("analysis-install", commands)
        record = json.loads((out / "capture-result.json").read_text())
        for key in ("reference_match", "parity", "route_budget_pass", "delivery_qualified"):
            self.assertFalse(record[key])

    def test_capture_requires_expected_install_pin_before_launcher_or_producer_work(self):
        binding, binding_file, _, called, _, common = self.launcher_packet(purpose="capture")
        references = [None, {}, *[{**binding["capture_reference"], "expected_install_sha256": value}
                                  for value in (None, "", "bad", "A" * 64, 17)]]
        for index, reference in enumerate(references):
            with self.subTest(reference=reference):
                wrong = {**binding, "capture_reference": reference}
                if reference is None:
                    del wrong["capture_reference"]
                binding_file.write_text(json.dumps(wrong))
                refused = subprocess.run(["python3", HERE / "launch.py", "invoke", "dry-run", *common],
                                         capture_output=True, check=False)
                self.assertNotEqual(refused.returncode, 0)
                self.assertIn(b"expected producer install", refused.stderr)
                self.assertFalse(called.exists())
                self.assertFalse((self.root / "dry-run.record.json").exists())
                self.assertFalse((self.root / "run.started.json").exists())
                fixture = self.capture_fixture(f"missing-install-{index}")
                seal = json.loads(fixture["seal"].read_text())
                if reference is None:
                    del seal["capture_reference"]
                else:
                    seal["capture_reference"] = reference
                fixture["seal"].write_text(json.dumps(seal))
                refused = self.run_capture_fixture(fixture)
                self.assertNotEqual(refused.returncode, 0)
                self.assertIn(b"expected producer install", refused.stderr)
                self.assertFalse((fixture["out"] / "commands.jsonl").exists())
                self.assertFalse(fixture["analysis_log"].exists())

    def test_full_proof_failed_test_retains_output_without_reaching_later_gates(self):
        fixture = self.capture_fixture("full-failed", purpose="parity", shutdown_exit=41)
        result = self.run_capture_fixture(fixture, "run")
        self.assertEqual(result.returncode, 23, result.stderr)
        self.assert_retained_output(fixture)
        rows = [json.loads(line) for line in (fixture["out"] / "commands.jsonl").read_text().splitlines()]
        self.assertEqual([row["name"] for row in rows[:2]], ["focused-build", "focused-tests"])
        self.assertNotIn("route-action", [row["name"] for row in rows])
        record = json.loads((fixture["out"] / "result.json").read_text())
        self.assertEqual(record["first_command_failure"], 23)
        self.assertFalse(record["parity"])

    def test_capture_purpose_is_bound_to_the_rendered_command_and_proof_entrypoint(self):
        binding, _, fixture_path, _, _, _ = self.launcher_packet(purpose="capture")
        fixture_path.write_text(json.dumps(job_fixture(binding)))
        launch.check_rendered_job(fixture_path, binding, "example-class")
        self.assertIn("--purpose capture", launch.command_body(binding))
        binding["purpose"] = "parity"
        with self.assertRaisesRegex(ValueError, "workload metadata"):
            launch.check_rendered_job(fixture_path, binding, "example-class")
        fixture = self.capture_fixture("wrong-entrypoint", purpose="parity")
        result = self.run_capture_fixture(fixture)
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse((fixture["out"] / "commands.jsonl").exists())

    def test_capture_reference_rejects_missing_duplicate_or_incomplete_inventory(self):
        inventory = self.root / "producer-outputs.json"
        files = [{"path": path, "digest": {"bytes": len(data), "hash": hashlib.sha256(data).hexdigest()}}
                 for path, data in {".vite/manifest.json": b"{}\n", "assets/a.js": b"script\n",
                                    "source-maps/a.js.map": b"{}\n"}.items()]
        document = [{"kind": 4, "path": "bazel-out/bin/packages/dispatch/route_budget_web_dist",
                     "files": files}]
        inventory.write_text(json.dumps(document))
        expected_install = "a663d31311d5e65c639bcb754f0433183c1d635ed764dbab546a88055b60de7b"
        reference = launch.capture_reference(inventory, "a" * 64, expected_install, "1" * 40, "2" * 40)
        self.assertEqual(reference["expected_install_sha256"], expected_install)
        self.assertEqual(reference["files"][0], {"path": ".vite/manifest.json", "bytes": 3,
                                               "sha256": hashlib.sha256(b"{}\n").hexdigest()})
        for wrong in ([], [{**document[0], "files": files[:-1]}],
                      [{**document[0], "files": [*files, files[0]]}],
                      [{**document[0], "files": [{**files[0], "path": "../manifest.json"}, *files[1:]]}]):
            inventory.write_text(json.dumps(wrong))
            with self.subTest(inventory=wrong), self.assertRaises(ValueError):
                launch.capture_reference(inventory, "a" * 64, expected_install, "1" * 40, "2" * 40)

    def test_rendered_job_refuses_resource_runtime_and_proof_binding_drift(self):
        binding, _, fixture, _, _, _ = self.launcher_packet()
        job = job_fixture(binding)
        self.assertEqual(launch.check_rendered_job(fixture, binding, "example-class")["requests"],
                         {"cpu": "5", "memory": "96Gi", "ephemeral-storage": "400Gi"})
        mutations = [
            lambda j: j["spec"].__setitem__("activeDeadlineSeconds", 21601),
            lambda j: j["spec"].__setitem__("backoffLimit", 1),
            lambda j: j["spec"]["template"]["spec"].__setitem__("activeDeadlineSeconds", 21601),
            lambda j: j["spec"]["template"]["spec"].__setitem__("runtimeClassName", "gvisor"),
            lambda j: j["spec"]["template"]["spec"]["initContainers"].append({"name": "extra"}),
            lambda j: j["spec"]["template"]["spec"]["volumes"][0]["emptyDir"].__setitem__("sizeLimit", "401Gi"),
            lambda j: j["spec"]["template"]["spec"]["nodeSelector"].__setitem__("cloud.google.com/compute-class", "other"),
            lambda j: j["spec"]["template"]["spec"]["containers"].append({"name": "extra"}),
            lambda j: j["spec"]["template"]["spec"]["containers"][0]["env"].append(
                {"name": "RT_GOMAXPROCS", "value": "32"}),
        ]
        for kind, key, value in (("requests", "cpu", "32"), ("limits", "cpu", "8"),
                                  ("requests", "memory", "25Gi"), ("limits", "memory", "97Gi"),
                                  ("requests", "ephemeral-storage", "399Gi"),
                                  ("limits", "ephemeral-storage", "401Gi")):
            wrong = copy.deepcopy(job)
            wrong["spec"]["template"]["spec"]["containers"][0]["resources"][kind][key] = value
            fixture.write_text(json.dumps(wrong))
            with self.subTest(resource=(kind, key, value)), self.assertRaises(ValueError):
                launch.check_rendered_job(fixture, binding, "example-class")
        for name in ("RT_CMD", "RT_GOMAXPROCS", "RT_INPUT_SPECS", "RT_RUNTIME", "RT_ONE_SHOT"):
            wrong = copy.deepcopy(job)
            next(row for row in wrong["spec"]["template"]["spec"]["containers"][0]["env"]
                 if row["name"] == name)["value"] = "changed"
            fixture.write_text(json.dumps(wrong))
            with self.subTest(environment=name), self.assertRaises(ValueError):
                launch.check_rendered_job(fixture, binding, "example-class")
        for mutate in mutations:
            wrong = copy.deepcopy(job)
            mutate(wrong)
            fixture.write_text(json.dumps(wrong))
            with self.subTest(mutation=mutate), self.assertRaises(ValueError):
                launch.check_rendered_job(fixture, binding, "example-class")

    def test_run_refuses_changed_or_missing_workload_metadata_before_one_shot_marker(self):
        binding, _, _, called, forecast, common = self.launcher_packet(purpose="capture")
        command = ["python3", HERE / "launch.py", "invoke"]
        dry = subprocess.run([*command, "dry-run", *common], capture_output=True, check=False)
        self.assertEqual(dry.returncode, 0, dry.stderr)
        record_file = self.root / "dry-run.record.json"
        record = json.loads(record_file.read_text())
        job_file = Path(record["job"])
        original = json.loads(job_file.read_text())
        self.assertEqual(original["metadata"]["labels"]["theorem.dev/kind"], "dispatch-web-output-capture")
        self.assertEqual(original["spec"]["template"]["metadata"]["labels"]["theorem.dev/kind"],
                         "dispatch-web-output-capture")
        self.assertEqual(original["spec"]["template"]["metadata"]["annotations"],
                         {"size.theorem.dev/source": "placeholder"})
        run_args = [*command, "run", *common, "--forecast", forecast,
                    "--forecast-sha256", proof.sha256(forecast)]
        mutations = []
        for scope in ("job", "pod"):
            mutations.extend((("missing-metadata", scope), ("missing-labels", scope),
                              ("missing-kind", scope), ("changed-kind", scope),
                              ("test-annotation", scope), ("guaranteed-qos", scope)))
        mutations.extend((("missing-annotations", "pod"), ("missing-source", "pod"),
                          ("changed-source", "pod"), ("source-on-job", "job")))
        for change, scope in mutations:
            with self.subTest(change=change, scope=scope):
                wrong = copy.deepcopy(original)
                owner = wrong if scope == "job" else wrong["spec"]["template"]
                metadata = owner["metadata"]
                if change == "missing-metadata":
                    del owner["metadata"]
                elif change == "missing-labels":
                    del metadata["labels"]
                elif change == "missing-kind":
                    del metadata["labels"]["theorem.dev/kind"]
                elif change == "changed-kind":
                    metadata["labels"]["theorem.dev/kind"] = "dispatch-web-parity"
                elif change == "test-annotation":
                    metadata.setdefault("annotations", {})["size.theorem.dev/test"] = '{"runs":4}'
                elif change == "guaranteed-qos":
                    metadata["labels"]["theorem.dev/cpu-qos"] = "guaranteed"
                elif change == "missing-annotations":
                    del metadata["annotations"]
                elif change == "missing-source":
                    del metadata["annotations"]["size.theorem.dev/source"]
                else:
                    metadata.setdefault("annotations", {})["size.theorem.dev/source"] = (
                        "measured" if change == "changed-source" else "placeholder")
                job_file.write_text(json.dumps(wrong))
                record_file.write_text(json.dumps({**record, "job_sha256": proof.sha256(job_file)}))
                refused = subprocess.run([*run_args, "--reviewed-job-sha256", proof.sha256(job_file)],
                                         capture_output=True, check=False)
                self.assertNotEqual(refused.returncode, 0)
                self.assertIn(b"workload metadata", refused.stderr)
                self.assertEqual(len(called.read_text().splitlines()), 1)
                self.assertFalse((self.root / "run.started.json").exists())
        job_file.write_text(json.dumps(original))
        record_file.write_text(json.dumps({**record, "job_sha256": proof.sha256(job_file)}))
        run = subprocess.run([*run_args, "--reviewed-job-sha256", proof.sha256(job_file)],
                             capture_output=True, check=False)
        self.assertEqual(run.returncode, 37, run.stderr)
        self.assertTrue((self.root / "run.started.json").is_file())
        self.assertEqual(len(called.read_text().splitlines()), 2)

    def test_dry_run_records_authored_job_and_unparsed_manager_acknowledgement(self):
        _, _, fixture, _, _, common = self.launcher_packet()
        dry = subprocess.run(["python3", HERE / "launch.py", "invoke", "dry-run", *common],
                             capture_output=True, check=False)
        self.assertEqual(dry.returncode, 0, dry.stderr)
        record = json.loads((self.root / "dry-run.record.json").read_text())
        self.assertEqual(record["job_evidence"], "runner-authored")
        self.assertEqual(Path(record["job"]).read_bytes(), fixture.read_bytes())
        admission = record["manager_admission"]
        self.assertFalse(admission["object_available"])
        self.assertEqual(admission["response_evidence"], "unparsed runner output")
        self.assertEqual(Path(admission["stderr"]).read_text(),
                         "fixture manager acknowledgement: job.batch/fixture (server dry run)\n")
        for stream in ("stdout", "stderr"):
            self.assertEqual(proof.sha256(Path(admission[stream])), admission[stream + "_sha256"])
        self.assertFalse((self.root / "run.started.json").exists())

    def test_dry_run_and_run_compare_effective_resources_before_one_shot_marker(self):
        binding, _, fixture, called, forecast, common = self.launcher_packet()
        command = ["python3", HERE / "launch.py", "invoke"]
        dry = subprocess.run([*command, "dry-run", *common], capture_output=True, check=False)
        self.assertEqual(dry.returncode, 0, dry.stderr)
        record_file = self.root / "dry-run.record.json"
        record = json.loads(record_file.read_text())
        self.assertEqual(record["resources"], resource_fixture())
        self.assertEqual(record["job_evidence"], "runner-authored")
        self.assertFalse(record["manager_admission"]["object_available"])
        self.assertEqual(record["rendered_resources"]["limits"],
                         {"cpu": "7", "memory": "96Gi", "ephemeral-storage": "400Gi"})
        job_file = Path(record["job"])
        original = job_file.read_bytes()
        wrong = json.loads(original)
        wrong["spec"]["template"]["spec"]["containers"][0]["resources"]["requests"]["cpu"] = "7"
        job_file.write_text(json.dumps(wrong))
        changed = {**record, "job_sha256": proof.sha256(job_file)}
        record_file.write_text(json.dumps(changed))
        run_args = [*command, "run", *common, "--forecast", forecast,
                    "--forecast-sha256", proof.sha256(forecast)]
        refused = subprocess.run([*run_args, "--reviewed-job-sha256", proof.sha256(job_file)],
                                 capture_output=True, check=False)
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn(b"rendered Job", refused.stderr)
        self.assertEqual(len(called.read_text().splitlines()), 1)
        self.assertFalse((self.root / "run.started.json").exists())
        job_file.write_bytes(original)
        for field in ("resources", "rendered_resources"):
            missing = copy.deepcopy(record)
            del missing[field]
            record_file.write_text(json.dumps(missing))
            refused = subprocess.run([*run_args, "--reviewed-job-sha256", proof.sha256(job_file)],
                                     capture_output=True, check=False)
            self.assertNotEqual(refused.returncode, 0)
            self.assertEqual(len(called.read_text().splitlines()), 1)
            self.assertFalse((self.root / "run.started.json").exists())
        changed_resources = copy.deepcopy(record)
        changed_resources["resources"]["runner"]["cpu_request"] = 7
        record_file.write_text(json.dumps(changed_resources))
        refused = subprocess.run([*run_args, "--reviewed-job-sha256", proof.sha256(job_file)],
                                 capture_output=True, check=False)
        self.assertNotEqual(refused.returncode, 0)
        self.assertEqual(len(called.read_text().splitlines()), 1)
        self.assertFalse((self.root / "run.started.json").exists())
        changed_effective = copy.deepcopy(record)
        changed_effective["rendered_resources"]["bazel"]["jobs"] = 32
        record_file.write_text(json.dumps(changed_effective))
        refused = subprocess.run([*run_args, "--reviewed-job-sha256", proof.sha256(job_file)],
                                 capture_output=True, check=False)
        self.assertNotEqual(refused.returncode, 0)
        self.assertEqual(len(called.read_text().splitlines()), 1)
        self.assertFalse((self.root / "run.started.json").exists())
        record_file.write_text(json.dumps(record))
        run_args.extend(("--reviewed-job-sha256", proof.sha256(job_file)))
        run = subprocess.run(run_args, capture_output=True, check=False)
        self.assertEqual(run.returncode, 37, run.stderr)
        self.assertEqual(json.loads((self.root / "run.exit.json").read_text())["raw_exit"], 37)
        self.assertEqual(len(called.read_text().splitlines()), 2)
        again = subprocess.run(run_args, capture_output=True, check=False)
        self.assertNotEqual(again.returncode, 0)
        self.assertEqual(len(called.read_text().splitlines()), 2)
        wrong = job_fixture(binding)
        wrong["spec"]["template"]["spec"]["containers"][0]["resources"]["limits"]["cpu"] = "32"
        fixture.write_text(json.dumps(wrong))
        record_file.unlink()
        refused = subprocess.run([*command, "dry-run", *common], capture_output=True, check=False)
        self.assertNotEqual(refused.returncode, 0)
        self.assertFalse(record_file.exists())
        self.assertEqual(len(called.read_text().splitlines()), 3)

    def test_bootstrap_refuses_presence_or_pin_bytes_drift(self):
        def repository(name, files):
            root = self.root / name
            root.mkdir()
            subprocess.run(["git", "init", "--quiet", root], check=True)
            for path, data in files.items():
                target = root / path
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_bytes(data)
            subprocess.run(["git", "-C", root, "add", "."], check=True)
            subprocess.run(["git", "-C", root, "-c", "user.name=Fixture", "-c",
                            "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false",
                            "commit", "--quiet", "-m", "fixture"], check=True)
            return root, launch.git(root, "rev-parse", "HEAD").decode().strip()

        files = {".bun-version": b"1.4.4\n", ".bazelversion": b"8.9.0\n", "go.work": b"go 1.27.3\n"}
        source, candidate = repository("candidate", files)
        runner, revision = repository("matching-runner", files)
        self.assertIsNone(launch.bootstrap_pins(source, candidate, runner, revision)[".github/ci-images.yaml"])
        for index, (path, data) in enumerate(((".bazelversion", b"9.0.0\n"),
                                               (".github/ci-images.yaml", b"images: []\n"))):
            wrong, wrong_revision = repository(f"wrong-runner-{index}", {**files, path: data})
            with self.assertRaisesRegex(ValueError, "presence/bytes differ"):
                launch.bootstrap_pins(source, candidate, wrong, wrong_revision)

    def test_bep_requires_every_focused_test_to_have_passed(self):
        path = self.root / "bep.json"
        rows = [{"id": {"testSummary": {"label": label}}, "testSummary": {"overallStatus": "PASSED"}}
                for label in proof.TESTS]
        path.write_text("".join(json.dumps(row) + "\n" for row in rows))
        self.assertEqual(set(proof.require_test_summaries(path)), set(proof.TESTS))
        for wrong in (rows[:-1], [*rows, rows[0]],
                      [{**rows[0], "testSummary": {"overallStatus": "FAILED"}}, *rows[1:]]):
            path.write_text("".join(json.dumps(row) + "\n" for row in wrong))
            with self.assertRaisesRegex(ValueError, "missing, skipped, duplicated"):
                proof.require_test_summaries(path)

    def test_sealed_pack_reconstructs_candidate_without_harness_in_runner_ref(self):
        def run(*argv, cwd=None):
            return subprocess.check_output([os.fspath(value) for value in argv], cwd=cwd,
                                           env={**os.environ, "PYTHONDONTWRITEBYTECODE": "1"})

        source, measure = self.root / "source", self.root / "measure"
        for root in (source, measure):
            root.mkdir()
            run("git", "init", "--quiet", root)
        def commit(repo, message):
            run("git", "-C", repo, "add", ".")
            run("git", "-C", repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
                "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", message)
            return run("git", "-C", repo, "rev-parse", "HEAD").decode().strip()

        (source / "grandparent.txt").write_bytes(b"excluded-ancestor\n")
        commit(source, "grandparent")
        for name in launch.PINS:
            target = source / name
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(HELPER.read_bytes() if name == "packages/dispatch/web-dist.bzl" else b"fixture\n")
        base = commit(source, "base")
        (source / "packages/dispatch/BUILD.bazel").write_bytes(b"candidate-change\n")
        candidate = commit(source, "candidate")
        tree = run("git", "-C", source, "rev-parse", f"{candidate}^{{tree}}").decode().strip()
        run("git", "-C", source, "checkout", "--quiet", "--detach", base)
        for name in launch.HARNESS:
            target = measure / launch.PREFIX / name
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(HERE / name, target)
        revision = commit(measure, "measurement")
        runner = self.root / "runner.sh"
        runner.write_text("#!/usr/bin/env bash\nexit 99\n")
        packet = self.root / "packet"
        prepare_command = ["python3", HERE / "launch.py", "prepare", "--source", source,
                           "--measurement-repo", measure, "--runner-repo", source, "--candidate", candidate,
                           "--tree", tree, "--base", base, "--measurement", revision, "--runner-ref", base,
                           "--base-kind", "pull-request", "--registry-mode", "head", "--expected-userns-exit", "1",
                           "--runner", runner, "--runner-sha256", proof.sha256(runner)]
        run(*prepare_command, "--destination", packet)
        payload = packet / "input.tar.gz"
        staged = self.root / "bootstrap"
        staged.mkdir()
        with tarfile.open(payload) as archive:
            for member in archive.getmembers():
                self.assertNotIn("/", member.name)
                with archive.extractfile(member) as data:
                    (staged / member.name).write_bytes(data.read())
        out, root = self.root / "evidence", self.root / "remote"
        command = ["python3", staged / "launch.py", "materialize", "--input", payload, "--staged", staged,
                   "--root", root, "--out", out, "--candidate", candidate, "--tree", tree,
                   "--measurement", revision, "--runner-ref", base, "--runner-sha256", proof.sha256(runner),
                   "--purpose", "parity", "--input-pin", "example/object#7@" + proof.sha256(payload),
                   "--input-bytes", str(payload.stat().st_size)]
        command.extend(("--resources-sha256", launch.resource_sha256(json.loads((staged / "seal.json").read_text()))))
        run(*command, cwd=source)
        self.assertEqual(json.loads((out / "runner-input-binding.json").read_text())["resources"], resource_fixture())
        wrong_resources = [str(self.root / "remote-resource-wrong") if value == root else
                           str(self.root / "resource-evidence-wrong") if value == out else os.fspath(value)
                           for value in command]
        wrong_resources[wrong_resources.index("--resources-sha256") + 1] = "0" * 64
        refused = subprocess.run(wrong_resources, cwd=source, capture_output=True, check=False)
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn(b"resource profile differs", refused.stderr)
        self.assertFalse((self.root / "remote-resource-wrong/source").exists())
        self.assertEqual(launch.git(root / "source", "rev-parse", "HEAD").decode().strip(), candidate)
        self.assertEqual(launch.git(root / "source", "rev-parse", "HEAD^{tree}").decode().strip(), tree)
        self.assertEqual(launch.git(root / "source", "cat-file", "-t", base).decode().strip(), "commit")
        self.assertEqual((root / "source/packages/dispatch/web-dist.bzl").read_bytes(), HELPER.read_bytes())
        wrong_purpose = [str(self.root / "remote-purpose-wrong") if value == root else
                         str(self.root / "purpose-evidence-wrong") if value == out else os.fspath(value)
                         for value in command]
        wrong_purpose[wrong_purpose.index("--purpose") + 1] = "capture"
        refused = subprocess.run(wrong_purpose, cwd=source, capture_output=True, check=False)
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn(b"remote source binding differs: purpose", refused.stderr)
        self.assertFalse((self.root / "remote-purpose-wrong/source").exists())
        self.assertFalse((root / "source" / launch.PREFIX).exists())
        inventory = self.root / "producer-outputs.json"
        capture = self.capture_fixture("sealed-capture")
        inventory.write_text(json.dumps([{
            "kind": 4, "path": "bazel-out/bin/packages/dispatch/route_budget_web_dist",
            "files": [{"path": row["path"], "digest": {"bytes": row["bytes"], "hash": row["sha256"]}}
                      for row in capture["rows"]]}]))
        capture_packet = self.root / "capture-packet"
        capture_prepare = [*prepare_command, "--purpose", "capture", "--capture-inventory", inventory,
                           "--failed-artifact-sha256", "a" * 64, "--destination", capture_packet]
        for extra in ([], ["--expected-install-sha256", "bad"]):
            refused = subprocess.run([*capture_prepare, *extra], capture_output=True, check=False)
            self.assertNotEqual(refused.returncode, 0)
            self.assertFalse(capture_packet.exists())
        expected_install = "a663d31311d5e65c639bcb754f0433183c1d635ed764dbab546a88055b60de7b"
        run(*capture_prepare, "--expected-install-sha256", expected_install)
        prepared = json.loads((capture_packet / "prepared.json").read_text())
        self.assertEqual(prepared["capture_reference"]["expected_install_sha256"], expected_install)
        with tarfile.open(capture_packet / "input.tar.gz") as archive:
            sealed = json.load(archive.extractfile("seal.json"))
        self.assertEqual(sealed["capture_reference"], prepared["capture_reference"])
        (staged / "candidate.commit").write_bytes(b"tampered\n")
        wrong = [str(self.root / "remote-wrong") if value == root else
                 str(self.root / "evidence-wrong") if value == out else os.fspath(value) for value in command]
        failed = subprocess.run(wrong, cwd=source, capture_output=True, check=False)
        self.assertNotEqual(failed.returncode, 0)
        self.assertIn(b"input-sha256sums exited", failed.stderr)


def main():
    global HELPER
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--helper", type=Path, required=True)
    parser.add_argument("--check", action="append", metavar="TEST_METHOD")
    args = parser.parse_args()
    HELPER = args.helper.resolve(strict=True)
    if args.check and any(not name.startswith("test_") or not callable(getattr(Boundaries, name, None))
                          for name in args.check):
        parser.error("--check must name an existing Boundaries test method")
    suite = (unittest.TestSuite(Boundaries(name) for name in args.check) if args.check
             else unittest.defaultTestLoader.loadTestsFromTestCase(Boundaries))
    result = unittest.TextTestRunner(verbosity=2).run(suite)
    raise SystemExit(0 if result.wasSuccessful() else 1)


if __name__ == "__main__":
    main()
