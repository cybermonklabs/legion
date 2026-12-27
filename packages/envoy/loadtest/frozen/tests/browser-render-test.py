import base64
import gzip
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

from external_runner_fixture import check_receipt, pin_fixture


tools = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent
with tempfile.TemporaryDirectory() as directory:
    work = Path(directory)
    frozen = work / "frozen"
    shutil.copytree(tools / "render", frozen / "render")
    shutil.copytree(tools / "runtime", frozen / "runtime")
    shutil.copytree(tools / "inputs/step2-m9", frozen / "inputs/step2-m9")
    external = work / "external"
    external.mkdir()
    runner = external / "legion-remote-test.sh"
    runner.write_text('''#!/usr/bin/env python3
import json
from pathlib import Path
import sys
args = sys.argv[1:]
out = Path(args[args.index("--out") + 1])
out.with_suffix(".args.json").write_text(json.dumps(args))
out.with_suffix(".job.json").write_text(json.dumps({"metadata": {"generateName": "fixture-"}, "spec": {"template": {"metadata": {"labels": {}}, "spec": {"volumes": [{"name": "work", "emptyDir": {}}], "containers": [{"name": "test", "env": [], "command": ['"PROOF_POD_NAME=$$PROOF_POD_NAME"']} ]}}}}))
''')
    runner.chmod(0o755)
    bundle = pin_fixture(tools, frozen, runner)
    repo = work / "repo"
    package = repo / "packages/dispatch"
    package.mkdir(parents=True)
    (package / "BUILD.bazel").write_text('''load("@bazel_skylib//lib:shell.bzl", "shell")

genrule(
    name = "quoted",
    cmd = " ".join(["cp", shell.quote("a b"), "$@"]),
)

browser_test(name = "e2e_full_shard_19", command = ["runner", "--", "e2e/backlink-count-first-drawing.e2e.ts"])
''')
    environment = {**os.environ, "FROZEN_REMOTE_TEST_DIR": str(bundle), "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1"}

    def git(*args):
        result = subprocess.run(["git", "-C", str(repo), *args], env=environment, text=True, capture_output=True)
        assert result.returncode == 0, result.stdout + result.stderr
        return result.stdout.strip()

    git("init", "-q")
    git("add", ".")
    git("-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "base fixture")
    base = git("rev-parse", "HEAD")
    git("-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--allow-empty", "-qm", "head fixture")
    head = git("rev-parse", "HEAD")
    controls = work / "controls.txt"
    controls.write_text("".join(f"ctl{number} {head}\n" for number in range(1, 11)))
    environment.update(HEAD=head, CPAGE_HEAD=head, BASE=base, SEED_TREE=base,
                       CPAGE_CONTROLS=str(controls), CPAGE_POOL_IDLE="production",
                       CPAGE_FIRST_SAVE_POOL_IDLE="15s", CPAGE_SAMPLE_JOBS="2", REPO_GIT=str(repo / ".git"))
    page = frozen / "inputs/step2-m9/page"
    modes = [path.name.removeprefix("fz-M9-").removesuffix(".pre") for path in sorted(page.glob("fz-M9-*.pre"))]
    modes.remove("trm")
    modes += ["v25fct", "v25fcn", "v25fit", "v25fin", "trm1", "shard", "ctl7"]
    helper = (frozen / "runtime/browser-provider.sh").read_text()
    for mode in modes:
        output = work / (mode + ".json")
        result = subprocess.run(["bash", str(frozen / "render/cpage.sh"), mode],
                                env={**environment, "OUT": str(output)}, text=True, capture_output=True)
        assert result.returncode == 0, (mode, result.stdout, result.stderr)
        check_receipt(output.with_suffix(".remote-test.receipt"), runner)
        args = json.loads((work / (mode + ".rt.args.json")).read_text())
        assert "--browser" not in args and not any(arg.startswith("--postgres-") for arg in args), (mode, args)
        assert args[args.index("--ref") + 1] == head, (mode, args)
        command = args[args.index("--sh") + 1]
        if mode in ("shard", "ctl7"):
            assert helper in command, mode
            assert "//packages/dispatch:e2e_full_shard_19" in command, command
            assert "npx" not in command, command
        else:
            assert args[args.index("--second-ref") + 1] == base, (mode, args)
            assert args[args.index("--cpus") + 1] == "12", args
            assert args[args.index("--mem") + 1] == "24Gi", args
            assert args[args.index("--deadline") + 1] == "14400", args
            encoded, = re.findall(r"echo ([A-Za-z0-9+/=]+) \| base64 -d", command)
            payload = gzip.decompress(base64.b64decode(encoded)).decode()
            assert helper in payload and (page / "cpagefz.sh").read_text() in payload, mode
            assert "PLAN=" in payload and f"SEED_TREE={base}" in payload, mode
    for mode, change, reason in (("unknown", {}, "unknown"), ("trm", {}, "not trm"), ("trm1", {"CPAGE_SAMPLE_JOBS": ""}, "CPAGE_SAMPLE_JOBS")):
        output = work / f"refused-{mode}.json"
        result = subprocess.run(["bash", str(frozen / "render/cpage.sh"), mode],
                                env={**environment, **change, "OUT": str(output)}, text=True, capture_output=True)
        assert result.returncode != 0 and not output.exists() and reason in result.stderr, (mode, result.stdout, result.stderr)
    lag_controls = work / "lag-controls.txt"
    lag_controls.write_text("")
    output = work / "lag"
    result = subprocess.run(["bash", str(frozen / "inputs/step2-m9/write-lag/clag/make-clag.sh"),
                             head, base, base, str(lag_controls), str(output)],
                            env=environment, text=True, capture_output=True)
    assert result.returncode == 0, result.stdout + result.stderr
    check_receipt(output.with_suffix(".remote-test.receipt"), runner)
    args = json.loads(output.with_suffix(".args.json").read_text())
    assert "--browser" not in args and not any(arg.startswith("--postgres-") for arg in args), args
    assert args[args.index("--second-ref") + 1] == base, args
    assert args[args.index("--cpus") + 1] == "8" and args[args.index("--deadline") + 1] == "14400", args
    payload = output.with_suffix(".sh").read_text()
    assert helper in payload and (frozen / "inputs/step2-m9/write-lag/clag/clag-body.sh").read_text() in payload
    timed = json.loads(output.with_suffix(".timed.json").read_text())
    pod = timed["spec"]["template"]
    assert pod["metadata"]["labels"]["infra-7290-freeze"] == "timed", pod
    assert pod["spec"]["affinity"]["podAntiAffinity"]["requiredDuringSchedulingIgnoredDuringExecution"][0]["topologyKey"] == "kubernetes.io/hostname", pod
    assert '"PROOF_NODE_NAME=$$PROOF_NODE_NAME"' in pod["spec"]["containers"][0]["command"][-1], pod
    specs = work / "run/specs"
    specs.mkdir(parents=True)
    output = specs / "clag.rendered.json"
    result = subprocess.run(["bash", str(frozen / "render/clag.sh")],
                            env={**environment, "OUT": str(output), "CLAG_CONTROLS": str(lag_controls)},
                            text=True, capture_output=True)
    assert result.returncode == 0, result.stdout + result.stderr
    assert json.loads(output.read_text()) == timed
    check_receipt(specs / "clag.rendered.clag.remote-test.receipt", runner)

print("PASS browser-render-test: all page lines retain payloads/bounds, shard/query use pinned Bazel, lag retains timed isolation and explicit runtimes, receipts persist beside run specs, unknown line refused")
