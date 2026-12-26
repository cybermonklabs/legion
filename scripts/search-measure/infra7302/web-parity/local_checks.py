#!/usr/bin/env python3
"""Exercise proof boundaries without Bazel, Bun, cloud calls or a Job."""

import argparse
import copy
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
        binding = {"candidate": "1" * 40, "tree": "2" * 40, "measurement": "3" * 40,
                   "base": "4" * 40, "runner_ref": "5" * 40, "runner_sha256": "0" * 64, "payload": str(payload),
                   "input": {"pin": "parity/object#7@" + proof.sha256(payload), "bytes": 6,
                             "readback_sha256": proof.sha256(payload)}}
        binding_file = self.root / "binding.json"
        for pin in ("object#0@" + "a" * 64, "../object#1@" + "a" * 64, "object#1@bad"):
            binding["input"]["pin"] = pin
            binding_file.write_text(json.dumps(binding))
            status = subprocess.run(["python3", HERE / "launch.py", "invoke", "dry-run",
                                     "--runner", runner, "--binding", binding_file,
                                     "--log", self.root / "remote.log", "--expect-secs", "7200",
                                     "--runner-class", "example-class", "--owner", "example", "--project", "example"],
                                    capture_output=True, check=False).returncode
            self.assertNotEqual(status, 0)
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
        binding = {"candidate": "1" * 40, "tree": "2" * 40, "measurement": "3" * 40,
                   "base": "4" * 40, "runner_ref": "5" * 40, "runner_sha256": proof.sha256(runner),
                   "input": {"pin": "parity/object#7@" + "a" * 64, "bytes": 10, "readback_sha256": "a" * 64}}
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
        runner = self.root / "runner.sh"
        marker = self.root / "called"
        runner.write_text(f'#!/usr/bin/env bash\nprintf called > "{marker}"\n')
        payload = self.root / "input.tar.gz"
        payload.write_bytes(b"sealed")
        binding = {"candidate": "1" * 40, "tree": "2" * 40, "measurement": "3" * 40,
                   "base": "4" * 40, "runner_ref": "5" * 40, "runner_sha256": proof.sha256(runner), "payload": str(payload),
                   "input": {"pin": "parity/object#7@" + proof.sha256(payload), "bytes": 6,
                             "readback_sha256": proof.sha256(payload)}}
        binding_file = self.root / "binding.json"
        binding_file.write_text(json.dumps(binding))
        job, forecast = self.root / "job.json", self.root / "forecast.md"
        job.write_text("{}\n")
        forecast.write_text("Reviewed bound.\n")
        dry = {"binding_sha256": proof.sha256(binding_file), "expect_secs": 7200,
               "runner_sha256": proof.sha256(runner), "runner_class": "example-class", "namespace": None,
               "job": str(job), "job_sha256": proof.sha256(job), "owner": "example", "project": "example"}
        (self.root / "dry-run.record.json").write_text(json.dumps(dry))
        job.write_text('{"changed":true}\n')
        failed = subprocess.run(["python3", HERE / "launch.py", "invoke", "run", "--runner", runner,
                                 "--binding", binding_file, "--log", self.root / "remote.log",
                                 "--expect-secs", "7200", "--forecast", forecast,
                                 "--forecast-sha256", proof.sha256(forecast),
                                 "--reviewed-job-sha256", dry["job_sha256"],
                                 "--runner-class", "example-class", "--owner", "example",
                                 "--project", "example"], capture_output=True, check=False)
        self.assertNotEqual(failed.returncode, 0)
        self.assertIn(b"binding differs", failed.stderr)
        self.assertFalse(marker.exists())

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
        run("python3", HERE / "launch.py", "prepare", "--source", source, "--measurement-repo", measure,
            "--runner-repo", source, "--candidate", candidate, "--tree", tree, "--base", base,
            "--measurement", revision, "--runner-ref", base, "--base-kind", "pull-request",
            "--registry-mode", "head", "--expected-userns-exit", "1", "--runner", runner,
            "--runner-sha256", proof.sha256(runner), "--destination", packet)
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
                   "--input-pin", "example/object#7@" + proof.sha256(payload), "--input-bytes", str(payload.stat().st_size)]
        run(*command, cwd=source)
        self.assertEqual(launch.git(root / "source", "rev-parse", "HEAD").decode().strip(), candidate)
        self.assertEqual(launch.git(root / "source", "rev-parse", "HEAD^{tree}").decode().strip(), tree)
        self.assertEqual(launch.git(root / "source", "cat-file", "-t", base).decode().strip(), "commit")
        self.assertEqual((root / "source/packages/dispatch/web-dist.bzl").read_bytes(), HELPER.read_bytes())
        self.assertFalse((root / "source" / launch.PREFIX).exists())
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
    args = parser.parse_args()
    HELPER = args.helper.resolve(strict=True)
    suite = unittest.defaultTestLoader.loadTestsFromTestCase(Boundaries)
    result = unittest.TextTestRunner(verbosity=2).run(suite)
    raise SystemExit(0 if result.wasSuccessful() else 1)


if __name__ == "__main__":
    main()
