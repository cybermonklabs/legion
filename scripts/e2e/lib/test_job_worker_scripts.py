#!/usr/bin/env python3
"""Run the complete Job scripts against local client stand-ins."""
import json
from pathlib import Path
import shlex
import shutil
import sys
import unittest

import yaml

from test_job_worker_capture import CLIENT, IMAGE, ROOT, CaptureRig


SETUP_CLIENT = r'''import json, os, shutil, sys, time
from pathlib import Path
s=Path(os.environ["CAPTURE_CONTROL_STATE"])
a=sys.argv[1:]

def admitted():
    container={"name":"cache","resources":{"requests":{"cpu":"1"},"limits":{"cpu":"1"}}}
    return {"metadata":{"name":"fixture-job","uid":"manager-job-uid"},
            "spec":{"managedBy":"kueue.x-k8s.io/multikueue",
                    "template":{"spec":{"containers":[container],
                                        "securityContext":{"runAsNonRoot":True}}}}}

if "auth" in a:
    with (s/"setup-calls").open("a") as out:
        out.write(json.dumps(a)+"\n")
    print(os.environ.get("FULL_SCRIPT_CAN_CREATE","yes"))
    raise SystemExit(0)
if any(arg.startswith("--dry-run=") for arg in a):
    shutil.copyfile(a[a.index("-f")+1],s/"manifest.yaml")
    with (s/"setup-calls").open("a") as out:
        out.write(json.dumps(a)+"\n")
    if "json" in a:
        print(json.dumps(admitted()))
    else:
        print("job.batch/fixture-job created (dry run)")
    raise SystemExit(0)
if "create" in a:
    shutil.copyfile(a[a.index("-f")+1],s/"manifest.yaml")
    if os.environ["CAPTURE_TEST_FAMILY"]=="cache":
        with (s/"calls").open("a") as out:
            out.write(json.dumps({"pid":os.getpid(),"kind":"manager","argv":a,
                "context":a[a.index("--context")+1] if "--context" in a else "manager",
                "namespace":a[a.index("-n")+1] if "-n" in a else "",
                "time":time.monotonic()})+"\n")
        print(json.dumps(admitted()))
        raise SystemExit(0)
if "get" in a and "job" in a and any(".status.conditions" in arg for arg in a):
    end=time.monotonic()+8
    while not (s/"terminal").exists() and not (s/"dispose").exists():
        if time.monotonic()>=end:
            raise RuntimeError("the worker did not supply terminal evidence")
        time.sleep(.005)
'''


class FullScriptTests(unittest.TestCase):
    def setUp(self):
        self.rig = CaptureRig()
        self.rig.setUp()
        self.addCleanup(self.rig.dispose)
        self.tree = self.rig.root / "checkout"
        files = [
            "scripts/e2e/pack-memory-job.sh",
            "scripts/e2e/pack-memory-probe.sh",
            "scripts/e2e/repository-cache-burst-job.sh",
            "scripts/e2e/repository-cache-burst-probe.sh",
            "scripts/e2e/lib/pack-memory-peak.py",
            "scripts/e2e/lib/job-worker-capture.sh",
            "scripts/e2e/lib/job-worker-capture.py",
            "packages/daemon/docker/worker.Dockerfile",
            "packages/daemon/go.mod",
            "packages/pi-shared/src/handoff-record.ts",
        ]
        source = ROOT / "packages/daemon/internal/repocache/fakegcs"
        for directory in (source, source / "cmd/fakegcs"):
            files.extend(str(path.relative_to(ROOT)) for path in directory.iterdir()
                         if path.suffix == ".go" and not path.name.endswith("_test.go"))
        for relative in files:
            target = self.tree / relative
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(ROOT / relative, target)
        client = self.rig.bin / "kubectl"
        client.write_text("#!" + sys.executable + "\n" + SETUP_CLIENT + "\n" + CLIENT)
        self.stub("go", """[ "$*" = 'run ./internal/runtime/sandbox/rolegitconfig' ] || exit 97
printf 'GIT_CONFIG_COUNT=1\\nGIT_CONFIG_KEY_0=core.packedGitWindowSize\\nGIT_CONFIG_VALUE_0=32m\\n'
""")
        self.stub("git", """case " $* " in
  *' rev-parse HEAD '*) printf '%040d\\n' 0 ;;
  *' status --porcelain '*) ;;
  *) exit 97 ;;
esac
""")
        self.stub("crane", "echo 'fixture image metadata unavailable' >&2\nexit 1\n")
        python = shlex.quote(sys.executable)
        wrapper = shlex.quote(str(self.rig.wrapper))
        self.stub("python3", f"""if [ "${{1:-}}" = -B ] && [[ ${{2:-}} = */job-worker-capture.py ]]; then
  exec {python} -B {wrapper} "${{@:2}}"
fi
exec {python} "$@"
""")

    def stub(self, name, body):
        path = self.rig.bin / name
        path.write_text("#!/bin/bash\nset -euo pipefail\n" + body)
        path.chmod(0o755)

    def run_script(self, family, *, dry_run=None, bad_image=False, missing_helper=False):
        state = self.rig.state("success")
        if missing_helper:
            (self.tree / "scripts/e2e/lib/job-worker-capture.sh").unlink()
        name = "pack-memory-job.sh" if family == "pack" else "repository-cache-burst-job.sh"
        command = ["/bin/bash", str(self.tree / "scripts/e2e" / name),
                   "--image", "not-a-digest" if bad_image else IMAGE,
                   "--namespace", "fixture-builds", "--node-selector", "example.org/compute=fixture",
                   "--storage-class", "fixture-storage", "--deadline", "30"]
        env = dict(self.rig.env(state, family), CAPTURE_CONTROL_OBSERVE="", TMPDIR=str(self.rig.root))
        if dry_run:
            command.append("--dry-run")
            env["FULL_SCRIPT_CAN_CREATE"] = "yes" if dry_run == "server" else "no"
        child = self.rig.own(command, env=env, stdout=-1, stderr=-1, text=True)
        out, err = child.communicate(timeout=20)
        return child.returncode, out, err, state

    def assert_manifest(self, state, family):
        manifest = yaml.safe_load((state / "manifest.yaml").read_text())
        self.assertEqual(manifest["kind"], "Job")
        self.assertNotIn("namespace", manifest["metadata"])
        spec = manifest["spec"]["template"]["spec"]
        self.assertEqual(spec["nodeSelector"], {"example.org/compute": "fixture"})
        self.assertFalse(spec["automountServiceAccountToken"])
        for container in spec["containers"] + spec.get("initContainers", []):
            self.assertEqual(container["image"], IMAGE)
        if family == "pack":
            probe = (self.tree / "scripts/e2e/pack-memory-probe.sh").read_text()
            self.assertIn(probe, spec["containers"][0]["args"][1])
        else:
            self.assertEqual([row["name"] for row in spec["initContainers"]], ["stage-double", "stage-probe"])
            self.assertEqual([row["name"] for row in spec["containers"]], ["double", "cache", "fetchers"])
            probe = (self.tree / "scripts/e2e/repository-cache-burst-probe.sh").read_text()
            self.assertIn(probe, spec["initContainers"][1]["args"][0])

    def routed(self, family):
        code, out, err, state = self.run_script(family)
        self.assertEqual(code, 0, (out, err))
        self.assertIn("pass:", out)
        self.assert_manifest(state, family)
        calls = [json.loads(line) for line in (state / "calls").read_text().splitlines()]
        for verb in ("create", "delete"):
            requests = [row for row in calls if verb in row["argv"]]
            self.assertEqual(len(requests), 1, (verb, calls))
            self.assertEqual((requests[0]["context"], requests[0]["namespace"]),
                             ("manager", "fixture-builds"), requests)
        argv = json.loads((state / "collector-argv").read_text())
        self.assertEqual(argv[argv.index("--worker-context") + 1], "worker")
        self.assertEqual(argv[argv.index("--manager-workload") + 1], "job-fixture-job-manager-uid")
        self.assertEqual(json.loads((state / "delete-active").read_text()), [])
        directory = Path(argv[argv.index("--directory") + 1])
        self.assertFalse(directory.parent.exists())

    def dry_run(self, family, side):
        code, out, err, state = self.run_script(family, dry_run=side)
        self.assertEqual(code, 0, (out, err))
        self.assert_manifest(state, family)
        self.assertFalse((state / "collector-argv").exists())
        requests = state / "calls"
        real_calls = [json.loads(line) for line in requests.read_text().splitlines()] if requests.exists() else []
        creates = [row for row in real_calls if "create" in row["argv"]]
        self.assertEqual(creates, [], "dry run created a Job: " + json.dumps(creates))
        self.assertEqual(real_calls, [])
        calls = [json.loads(line) for line in (state / "setup-calls").read_text().splitlines()]
        self.assertEqual(sum("--dry-run=" + side in call for call in calls), 1)

    def missing_helper(self, family):
        code, out, err, state = self.run_script(family, missing_helper=True)
        self.assertEqual(code, 2, (out, err))
        self.assertIn("could not be loaded", err)
        self.assertFalse((state / "setup-calls").exists())
        self.assertFalse((state / "calls").exists())

    def bad_image(self, family):
        code, out, err, state = self.run_script(family, bad_image=True)
        self.assertEqual(code, 2, (out, err))
        self.assertIn("not a digest reference", err)
        self.assertFalse((state / "setup-calls").exists())
        self.assertFalse((state / "calls").exists())

    def test_pack_routed(self):
        self.routed("pack")

    def test_cache_routed(self):
        self.routed("cache")

    def test_pack_server_dry_run(self):
        self.dry_run("pack", "server")

    def test_cache_server_dry_run(self):
        self.dry_run("cache", "server")

    def test_pack_client_dry_run(self):
        self.dry_run("pack", "client")

    def test_cache_client_dry_run(self):
        self.dry_run("cache", "client")

    def test_pack_missing_helper(self):
        self.missing_helper("pack")

    def test_cache_missing_helper(self):
        self.missing_helper("cache")

    def test_pack_bad_image(self):
        self.bad_image("pack")

    def test_cache_bad_image(self):
        self.bad_image("cache")


class DryRunControls(unittest.TestCase):
    def test_extra_create_is_observed(self):
        for family in ("pack", "cache"):
            for side in ("client", "server"):
                with self.subTest(family=family, side=side):
                    class ExtraCreate(FullScriptTests):
                        def runTest(inner):
                            name = "pack-memory-job.sh" if family == "pack" else "repository-cache-burst-job.sh"
                            script = inner.tree / "scripts/e2e" / name
                            script.write_text(script.read_text().replace(
                                "  exit 0\nfi\n",
                                '  kubectl -n "$namespace" create -o json -f "$manifest"\n  exit 0\nfi\n',
                                1))
                            inner.dry_run(family, side)

                    result = unittest.TestResult()
                    ExtraCreate().run(result)
                    self.assertFalse(result.errors, result.errors)
                    self.assertEqual(len(result.failures), 1, result.failures)
                    self.assertIn("dry run created a Job:", result.failures[0][1])


if __name__ == "__main__":
    unittest.main()
