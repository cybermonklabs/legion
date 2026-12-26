import os
from pathlib import Path
import subprocess
import sys
import tempfile


tools = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent
body = (tools / "inputs/step2-m9/page/cpagefz.sh").read_text()
start = body.index("BASE_OVERLAY=(")
end = body.index("\n# over <sha>", start)
overlay = body[start:end]
paths = (
    "packages/envoy/internal/dispatch/api/route_api_v1_artifacts_{id}_~test_remove+post.go",
    "packages/envoy/internal/dispatch/api/route_api_v1_artifacts_{id}_~test_suggestion-mark+post.go",
    "packages/envoy/internal/dispatch/api/artifact_removal_hook.go",
    "packages/envoy/internal/dispatch/refs/block_nodes_removal.go",
)
with tempfile.TemporaryDirectory() as directory:
    work = Path(directory)
    head = work / "head"
    base = work / "base"
    for root in (head, base):
        for path in paths:
            (root / path).parent.mkdir(parents=True, exist_ok=True)
    for path in paths:
        (head / path).write_text("head hook " + path + "\n")
    (base / paths[2]).write_text("existing base implementation\n")
    environment = {**os.environ, "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1"}
    for args in (("init", "-q"), ("add", "."), ("-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "base fixture")):
        result = subprocess.run(["git", "-C", str(base), *args], env=environment, text=True, capture_output=True)
        assert result.returncode == 0, result.stdout + result.stderr
    checker = work / "check.py"
    checker.write_text('''from pathlib import Path
import sys
head, base = map(Path, sys.argv[1:])
for path in head.rglob("*.go"):
    relative = path.relative_to(head)
    expected = "existing base implementation\\n" if relative.name == "artifact_removal_hook.go" else path.read_text()
    assert (base / relative).read_text() == expected, relative
''')
    prefix = '''set -euo pipefail
HEAD_ROOT=$1 BASE_ROOT=$2 W=$3 CHECKER=$4
say() { printf '%s\\n' "$*"; }
fail() { printf '%s\\n' "$*" >&2; exit 1; }
build_server() { python3 -B "$CHECKER" "$HEAD_ROOT" "$BASE_ROOT"; }
'''
    result = subprocess.run(["bash", "-c", prefix + overlay, "_", str(head), str(base), str(work), str(checker)],
                            env=environment, text=True, capture_output=True)
    assert result.returncode == 0, result.stdout + result.stderr
    assert (base / paths[2]).read_text() == "existing base implementation\n"
    assert not any((base / path).exists() for path in paths if path != paths[2])
    assert result.stdout.count("BASE-OVERLAY ") == 3, result.stdout

print("PASS browser-base-overlay-test: existing base implementation retained, missing hooks present during build, only added hooks removed afterward")
