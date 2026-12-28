import base64
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import sys


folder = Path(__file__).parent
base = "f2be48733b4501da3a1104e9fb513640be69f132"
base_tree = "3daadce55052be2a911ddb45620d2322260eccb9"
standalone_tree = "b161302338ecfb0056098d536fcdd1022bef2bd0"
joined_tree, patch_digest, generation, *modes = sys.argv[1:]
assert len(modes) <= 1
mode = modes[0] if modes else "browser"
delivery_inputs = {
    "cases": ("a4c739290b37c8bddb1ebc36c257af2c88525286394f1f9e2d03c50788114435", ["--expect-secs", "540"]),
    "callers": ("1c297564acd3216fffccdf568268601d7253bd6846aaa33aab78042d5ebcd49b", ["--mem", "9Gi", "--expect-secs", "700"]),
    "bazel": ("e4bdd2557d4ecc7367f30ae96be83a3113e70d5705fa2aac0ef279f7a0723555", ["--class", "build-nosandbox", "--mem", "9Gi", "--work-disk", "48Gi", "--expect-secs", "700"]),
}
assert mode in {"browser", "controls", "renewal", "matrix", "cases-repaired", "callers-repaired", "replay-census", *delivery_inputs}
assert re.fullmatch(r"[1-9][0-9]{0,18}", generation)
assert re.fullmatch(r"[0-9a-f]{40}", joined_tree)
assert re.fullmatch(r"[0-9a-f]{64}", patch_digest)
patch = (folder / "InvitedAccess-reader-compatibility.patch").read_bytes()
assert hashlib.sha256(patch).hexdigest() == patch_digest

def compressed(data: bytes) -> str:
    return shlex.quote(base64.b64encode(gzip.compress(data, mtime=0)).decode())


def browser_checks() -> str:
    original = Path(__file__).with_name("invited-01-group-browser.sh").read_bytes()
    assert hashlib.sha256(original).hexdigest() == "1f3c08bdc954380bed0571e071aacae9c2371c8e431ddd539b6a7ebae333d394"
    fixture = subprocess.check_output([sys.executable, str(folder / "InvitedAccess-reader-fixture.py")])
    fixture_digest = hashlib.sha256(fixture).hexdigest()
    assert fixture_digest == "fa1db93e224e57d0a13c55acd8ef275f1eb2dd28c7e768d6a52651c93d5ca888"
    _, marker, checks = original.decode().partition("|| exit 88;")
    assert marker and checks.count(standalone_tree) == 1
    compiled_checks, replaced = re.subn(
        r"(?<=printf %s )[A-Za-z0-9+/=]{256,}(?= \| base64 -d)",
        compressed(fixture),
        checks,
    )
    assert replaced == 1
    compiled_checks = compiled_checks.replace("0af8da32ff398db8757461a8c97b8328b8a8a3ba2fd37a1214c8dfcd94a240e1", fixture_digest)
    compiled_checks = compiled_checks.replace(standalone_tree, joined_tree)
    console_markers = (
        'READER_PROJECTS admin-before ["OTHER","PRIV"]',
        'READER_PROJECTS restricted-1 ["PRIV"]',
        'READER_PROJECTS restricted-2 ["PRIV"]',
        "READER_PROJECTS restricted-after-removal []",
        'READER_PROJECTS admin-after-removal ["OTHER","PRIV"]',
    )
    end_checks = "(cd ../.. && git diff --quiet"
    assert compiled_checks.count(end_checks) == 1
    required_markers = " ".join(f'grep -F {shlex.quote(marker)} "$RUNNER_TEMP/group.log";' for marker in console_markers)
    compiled_checks = compiled_checks.replace(end_checks, f"{required_markers} {end_checks}")
    assert compiled_checks.count("git ") == 3
    return compiled_checks.replace("git ", "reader_git ")


def apply_matrix_patch() -> tuple[str, str]:
    matrix = (folder / "InvitedAccess-reader-matrix.patch").read_bytes()
    tree = (folder / "InvitedAccess-reader-matrix.tree").read_text().strip()
    assert re.fullmatch(r"[0-9a-f]{40}", tree) and tree != joined_tree
    digest = hashlib.sha256(matrix).hexdigest()
    return tree, (
        f"printf %s {compressed(matrix)} | base64 -d | gzip -d >\"$reader_index_dir/matrix.patch\"; "
        f'printf "%s  %s\\n" {digest} "$reader_index_dir/matrix.patch" | sha256sum -c -; '
        'reader_git apply --index "$reader_index_dir/matrix.patch"; '
        f'test "$(reader_git write-tree)" = {tree}; '
        f'printf "MATRIX_TREE=%s\\n" {tree}; '
        'reader_git diff --cached --check; reader_git diff-files --quiet; '
        'test "$(sha256sum "$shared_index")" = "$shared_index_sum"; '
    )


def repair_held_caller_probe(checks: str) -> str:
    changed = 0

    def repair(match: re.Match[str]) -> str:
        nonlocal changed
        packed = match[0]
        decoded = gzip.decompress(base64.b64decode(packed))
        if b"func TestPrivateHeldRouteRefusedRunNeverCallsHandler" not in decoded:
            return packed
        before = b",routeContext(s.gateCallerScopes("
        assert decoded.count(before) == 1
        changed += 1
        return base64.b64encode(gzip.compress(decoded.replace(before, b",s.routeContext(s.gateCallerScopes("), mtime=0)).decode()

    checks = re.sub(r"[A-Za-z0-9+/=]{500,}", repair, checks)
    assert changed == 1
    return checks


if mode in {"controls", "renewal"}:
    control_script = (folder / "InvitedAccess-joined-controls.sh").read_text()
    if mode == "renewal":
        prior = (folder / f"InvitedAccess-reader-controls-{joined_tree[:12]}.log").read_text()
        assert "CONTROL_TREE login-settlement 47a8016cefa5edc5be07ac1ac45d96aa00cf60f5" in prior
        assert 'passkey_end_test.go:79: answered 403 {"code":"NOT_LISTED"' in prior
        assert "b768/run-record.json generation" in prior
        start = control_script.index("\nrun_direct_only_control login-settlement ")
        next_control = control_script.index("\nrun_direct_only_control session-renewal ", start)
        control_script = control_script[:start] + control_script[next_control:]
        restore = 'reader_git checkout-index -f -- "$path"'
        assert control_script.count(restore) == 1
        control_script = control_script.replace(restore, 'reader_git checkout-index -f -u -- "$path"')
    compiled_checks = f"joined_tree={joined_tree}\n" + control_script
    name = f"reader-{mode}-{joined_tree[:12]}"
    resources = ["--mem", "9Gi", "--expect-secs", "700"]
elif mode == "matrix":
    matrix_tree, apply_patch = apply_matrix_patch()
    compiled_checks = apply_patch + (folder / "InvitedAccess-reader-matrix.sh").read_text()
    name = f"reader-matrix-{matrix_tree[:12]}"
    resources = ["--mem", "12Gi", "--expect-secs", "850"]
elif mode == "replay-census":
    matrix_tree, apply_patch = apply_matrix_patch()
    inventory = (folder / "InvitedAccess-reader-replay-census.patch").read_bytes()
    replay_tree = (folder / "InvitedAccess-reader-replay-census.tree").read_text().strip()
    assert re.fullmatch(r"[0-9a-f]{40}", replay_tree) and replay_tree != matrix_tree
    command = (folder / "InvitedAccess-reader-replay-census.sh").read_text()
    assert command.count("CENSUS_PATCH_BYTES") == 1
    compiled_checks = apply_patch + (
        f"replay_tree={replay_tree}\nreplay_digest={hashlib.sha256(inventory).hexdigest()}\n"
        + command.replace("CENSUS_PATCH_BYTES", compressed(inventory))
    )
    name = f"reader-replay-census-{replay_tree[:12]}"
    resources = ["--mem", "9Gi", "--expect-secs", "630"]
elif mode in delivery_inputs or mode in {"cases-repaired", "callers-repaired"}:
    part = mode.removesuffix("-repaired")
    inputs = Path(__file__).parent
    original = (inputs / f"invited-01-{part}.sh").read_bytes()
    original_digest, resources = delivery_inputs[part]
    assert hashlib.sha256(original).hexdigest() == original_digest
    _, marker, checks = original.decode().partition("|| exit 88;")
    assert marker and checks.count("git ") == 3 and standalone_tree in checks
    if mode == "cases-repaired":
        matrix_tree, apply_patch = apply_matrix_patch()
        compiled_checks = apply_patch + checks.replace(standalone_tree, matrix_tree).replace("git ", "reader_git ")
        name = f"reader-{mode}-{matrix_tree[:12]}"
    else:
        if mode == "callers-repaired":
            checks = repair_held_caller_probe(checks)
        compiled_checks = checks.replace(standalone_tree, joined_tree).replace("git ", "reader_git ")
        name = f"reader-{mode}-{joined_tree[:12]}"
else:
    compiled_checks = browser_checks()
    name = f"reader-browser-refreshed-{joined_tree[:12]}"
    resources = ["--browser", "--mem", "7Gi", "--shm", "2Gi", "--expect-secs", "420"]

source = (
    "set -euo pipefail; "
    f'test "$(git rev-parse HEAD)" = {base}; '
    'shared_index=$(git rev-parse --git-path index); '
    'shared_index_sum=$(sha256sum "$shared_index"); '
    'reader_index_dir=$(mktemp -d "${RUNNER_TEMP:?}/w10-reader-index.XXXXXX"); '
    'reader_git() { GIT_INDEX_FILE="$reader_index_dir/index" git "$@"; }; '
    f'reader_git read-tree {base}; '
    f'test "$(reader_git write-tree)" = {base_tree}; '
    'reader_git update-index --refresh; reader_git diff-files --quiet; '
    f'printf "BASE_TREE=%s\\n" {base_tree}; '
    f'printf "%s  %s\\n" {patch_digest} /work/in/reader.patch | sha256sum -c -; '
    'reader_git apply --index /work/in/reader.patch; '
    f'test "$(reader_git write-tree)" = {joined_tree}; '
    f'printf "JOINED_TREE=%s\\n" {joined_tree}; '
    'reader_git diff --cached --check; reader_git diff-files --quiet; '
    'test "$(sha256sum "$shared_index")" = "$shared_index_sum"; '
    'printf "SHARED_INDEX_UNCHANGED\\n"; '
    + compiled_checks
)
assert len(source.encode()) < 120_000, "combined command exceeds the tested argument size"
output = folder / f"InvitedAccess-{name}.log"
dry = folder / f"InvitedAccess-{name}-dry.log"
assert not output.exists(), f"recover existing result at {output} before submission"
env = {key: value for key, value in os.environ.items() if key not in {"VIRTUAL_ENV", "UV_PROJECT_ENVIRONMENT", "PYTHONPATH", "DOCKER_CONFIG"}}
env["KUBECONFIG"] = os.environ["W10_BUILD_KUBECONFIG"]
runner = os.environ["W10_REMOTE_TEST"]
common = [
    "bash", runner, "--ref", base, "--owner", os.environ["W10_BUILD_OWNER"], "--project", os.environ["W10_BUILD_PROJECT"], "--namespace", os.environ["W10_BUILD_NAMESPACE"],
    "--title", f"INFRA-9221 W10 {name}", "--one-shot", *resources,
]
print(f"W10 checking {name} {hashlib.sha256(source.encode()).hexdigest()} bytes={len(source.encode())}", flush=True)
command = [
    "--input", f"reader.patch={os.environ['W10_BUILD_INPUT_PREFIX']}/{patch_digest}.patch#{generation}@{patch_digest}",
    "--sh", source,
]
manifest = dry.with_suffix(".job.json")
if not manifest.is_file():
    subprocess.run([*common, "--out", str(dry), "--dry-run", *command], env=env, check=True)
admitted = json.loads(subprocess.check_output([
    "kubectl", "--context", os.environ["W10_BUILD_CONTEXT"], "--request-timeout=15s",
    "-n", os.environ["W10_BUILD_NAMESPACE"], "create", "--dry-run=server", "-f", str(manifest), "-o", "json",
], env=env, text=True))
controller = admitted["spec"]["managedBy"]
labels = admitted["metadata"]["labels"]
assert controller == "kueue.x-k8s.io/multikueue" and labels["owner"] == os.environ["W10_BUILD_OWNER"] and labels["theorem.dev/omp-session"]
assert not output.exists(), f"recover existing result at {output} before submission"
print(f"W10 admitting {name} via {controller}", flush=True)
raise SystemExit(subprocess.call([*common, "--out", str(output), *command], env=env))
