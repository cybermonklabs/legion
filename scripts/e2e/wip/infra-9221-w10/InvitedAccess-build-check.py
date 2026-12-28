import base64
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys


base = "d47049f41ef4d769d762e8f5d24868a91b3c4e59"
second = "637c299e4a99f6eeffc2a3ac6c5b11fe58af7ef3"
inputs = Path(__file__).parent
runner = os.environ["W10_REMOTE_TEST"]
manager = os.environ["W10_BUILD_CONTEXT"]
checks = {
    "cases": (
        "a4c739290b37c8bddb1ebc36c257af2c88525286394f1f9e2d03c50788114435",
        ["--expect-secs", "540"],
    ),
    "callers": (
        "1c297564acd3216fffccdf568268601d7253bd6846aaa33aab78042d5ebcd49b",
        ["--mem", "9Gi", "--expect-secs", "700"],
    ),
    "bazel": (
        "e4bdd2557d4ecc7367f30ae96be83a3113e70d5705fa2aac0ef279f7a0723555",
        ["--class", "build-nosandbox", "--mem", "9Gi", "--work-disk", "48Gi", "--expect-secs", "700"],
    ),
    "group-browser": (
        "1f3c08bdc954380bed0571e071aacae9c2371c8e431ddd539b6a7ebae333d394",
        ["--browser", "--mem", "7Gi", "--shm", "2Gi", "--expect-secs", "420"],
    ),
}
name, = sys.argv[1:]
direct_only = name == "repaired-direct-only-control"
final_candidate = name.startswith("final-")
check_name = "cases" if direct_only else name.removeprefix("repaired-").removeprefix("final-")
digest, resources = checks[check_name]
source = (inputs / f"invited-01-{check_name}.sh").read_bytes()
assert hashlib.sha256(source).hexdigest() == digest, name
if name != check_name:
    original_tree = "b161302338ecfb0056098d536fcdd1022bef2bd0"
    revised_tree = "06aa6dc505dd9725128a48659599f19b87bbb9af"
    patch = (Path(__file__).parent / "InvitedAccess-store-compile.patch").read_bytes()
    assert hashlib.sha256(patch).hexdigest() == "9034f6d22c1019b2f654c2b126fca50ad3153ead2a1795ee5bb4e13cb73866f4"
    patch_input = base64.b64encode(patch).decode()
    reconstruction, separator, original_checks = source.decode().partition("|| exit 88;")
    assert separator and original_tree in reconstruction
    overlay = (
        f' printf %s {patch_input} | base64 -d | git apply --index - && '
        'tree=$(git write-tree) && printf "REPAIRED_TREE=%s\\n" "$tree" && '
        f'test "$tree" = {revised_tree} && git diff --cached --check && git diff --quiet || exit 89;'
    )
    if final_candidate:
        patch = (Path(__file__).parent / "InvitedAccess-maintenance-test-callers.patch").read_bytes()
        assert hashlib.sha256(patch).hexdigest() == "b6930faa3aa7d1109c6f3785401be86936d469c8364cd51c7dbbe67ff96002dc"
        revised_tree = "4cc15c72e0844313d882d5d6baeffafa08fd7665"
        patch_input = base64.b64encode(patch).decode()
        overlay += (
            f' printf %s {patch_input} | base64 -d | git apply --index - && '
            'tree=$(git write-tree) && printf "FINAL_TREE=%s\\n" "$tree" && '
            f'test "$tree" = {revised_tree} && git diff --cached --check && git diff --quiet || exit 90;'
        )
    if direct_only:
        original_checks = "\n" + (Path(__file__).parent / "InvitedAccess-direct-only-control.sh").read_text()
    source = (reconstruction + separator + overlay + original_checks.replace(original_tree, revised_tree)).encode()
    digest = hashlib.sha256(source).hexdigest()
out = Path(__file__).parent / f"InvitedAccess-{name}.log"
dry = Path(__file__).parent / f"InvitedAccess-{name}-dry.log"
assert not out.exists(), f"recover existing result at {out} before any new submission"
env = {k: v for k, v in os.environ.items() if k not in {"VIRTUAL_ENV", "UV_PROJECT_ENVIRONMENT", "PYTHONPATH", "DOCKER_CONFIG"}}
env["KUBECONFIG"] = os.environ["W10_BUILD_KUBECONFIG"]
common = ["bash", runner, "--ref", base, "--second-ref", second, "--owner", os.environ["W10_BUILD_OWNER"], "--project", os.environ["W10_BUILD_PROJECT"], "--title", f"INFRA-9221 W10 {name}", "--namespace", os.environ["W10_BUILD_NAMESPACE"], "--one-shot", *resources]
command = ["--sh", source.decode()]
print(f"W10 checking {name} {digest}", flush=True)
if not dry.with_suffix(".job.json").is_file():
    subprocess.run([*common, "--out", str(dry), "--dry-run", *command], env=env, check=True)
manifest = dry.with_suffix(".job.json")
admitted = json.loads(subprocess.check_output([
    "kubectl", "--context", manager, "--request-timeout=15s", "-n", os.environ["W10_BUILD_NAMESPACE"], "create", "--dry-run=server",
    "-f", str(manifest), "-o", "json",
], env=env, text=True))
controller = admitted["spec"]["managedBy"]
labels = admitted["metadata"]["labels"]
assert controller == "kueue.x-k8s.io/multikueue" and labels["owner"] == os.environ["W10_BUILD_OWNER"] and labels["theorem.dev/omp-session"]
assert not out.exists(), f"recover existing result at {out} before any new submission"
print(f"W10 admitting {name} via {controller}", flush=True)
raise SystemExit(subprocess.call([*common, "--out", str(out), *command], env=env))
