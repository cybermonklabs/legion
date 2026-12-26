import base64
import hashlib
import importlib.util
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile


tools = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("kept_compat", tools / "step1/kept-compat.py")
compat = importlib.util.module_from_spec(spec)
spec.loader.exec_module(compat)
overlay = "packages/envoy/internal/dispatch/api/route_api_v1_~test_node-visibility+post.go"
overlay_pin = "ae65ee0464a4b546f9046c1a1be22281fa76c8226c7965a8641f7352d3ccc681"


def sha256(content):
    return hashlib.sha256(content).hexdigest()


def embedded(script, name):
    value, = re.findall(r"^printf '%s' '([^']*)' \| base64 -d > \"\$src/" + re.escape(name) + r'" \|\| exit 3$', script, re.M)
    return base64.b64decode(value, validate=True)


def replace_embedded(script, name, content):
    previous = embedded(script, name)
    script = script.replace(base64.b64encode(previous).decode(), base64.b64encode(content).decode())
    return script.replace(sha256(previous), sha256(content))


with tempfile.TemporaryDirectory() as directory:
    work = Path(directory)
    root, second, clients, scratch = (work / name for name in ("repo", "base", "bin", "scratch with spaces"))
    for path in (root / Path(overlay).parent, second / Path(overlay).parent, clients, scratch):
        path.mkdir(parents=True)
    (root / overlay).write_text("package api\n")
    (clients / "git").write_text('''#!/usr/bin/env bash
case " $* " in *' rev-parse '*) printf '%040d\\n' 1 ;; esac
''')
    (clients / "python3").write_text('#!/usr/bin/env bash\necho TestExcluded\n')
    for name in ("pg_dump", "pg_restore", "psql"):
        (clients / name).write_text('#!/usr/bin/env bash\necho fixture-version\n')
    (clients / "go").write_text('''#!/usr/bin/env bash
case "$1" in
  build) [ "$2" = -o ] || exit 91; echo 'base binary' > "$3" ;;
  test) [ -f "$DISPATCH_BASE_BINARY" ] || exit 92; echo "BASE=$DISPATCH_BASE_BINARY ARGS=$*"; exit "${GO_TEST_STATUS:-0}" ;;
  *) exit 93 ;;
esac
''')
    for path in clients.iterdir():
        path.chmod(0o755)
    blocked = work / "not-a-directory"
    blocked.write_text("")
    artifacts = work / "artifacts"
    base_binary = scratch / "base-dispatch"
    environment = {
        **os.environ, "PATH": f"{clients}:{os.environ['PATH']}", "TEST_TMPDIR": str(scratch), "RT_SECOND_ROOT": str(second),
        "FIXTURE_ARTIFACTS": str(artifacts), "PROOF_JOB_NAME": "job", "PROOF_POD_NAME": "pod", "PROOF_NAMESPACE": "namespace", "PROOF_IMAGE": "image",
    }

    def run(*command, **changes):
        return subprocess.run(["bash", *command], cwd=root, env={**environment, **changes}, text=True, capture_output=True)

    same = (str(tools / "inputs/step1-m9/csame-job.sh"), "^TestReadForm$")
    want = f"BASE={base_binary} ARGS=test -v -count=1 -timeout 60m -skip TestExcluded ./internal/dispatch/refs/ ./internal/dispatch/api/ ./internal/dispatch/accesslog/ -run ^TestReadForm$"
    result = run(*same)
    assert result.returncode == 0 and want in result.stdout.splitlines(), result.stdout + result.stderr
    assert run(*same, GO_TEST_STATUS="7").returncode == 7
    result = run(*same, TEST_TMPDIR=str(blocked))
    assert result.returncode == 3 and "ARGS=test" not in result.stdout, result.stdout + result.stderr

    job = compat.adapt((tools / "inputs/step1-m9/kept-nv/combined-job.sh").read_text())
    selector = embedded(job, "ckept.re").decode().strip()
    kept = embedded(job, "ckept-job.sh").decode()
    assert overlay_pin in kept
    job = replace_embedded(job, "ckept-job.sh", kept.replace(overlay_pin, sha256((root / overlay).read_bytes())).encode())
    job = replace_embedded(job, "nv-case.sh", b"echo 'head binary' > packages/envoy/dispatch-e2e\n")
    assert "\nart=/work/out/kept-nv\n" in job
    job = job.replace("\nart=/work/out/kept-nv\n", '\nart="$FIXTURE_ARTIFACTS"\n')
    want = f"BASE={base_binary} ARGS=test -v -count=1 -timeout 60m ./internal/dispatch/refs/ ./internal/dispatch/api/ ./internal/dispatch/docs/ ./internal/dispatch/store/ -run {selector}"
    base_binary.unlink()
    result = run("-c", job)
    assert result.returncode == 0, result.stdout + result.stderr
    assert want in (artifacts / "ckept.log").read_text().splitlines(), result.stdout
    assert not (second / overlay).exists()
    assert (artifacts / "binary-sha256.txt").read_text().splitlines() == [
        f"{sha256(b'base binary' + bytes([10]))}  {base_binary}",
        f"{sha256(b'head binary' + bytes([10]))}  {root / 'packages/envoy/dispatch-e2e'}",
    ]
    result = run("-c", job, GO_TEST_STATUS="7")
    assert result.returncode == 1 and "KNV-CHILD c-kept=1 tee=0" in result.stdout, result.stdout + result.stderr
    result = run("-c", job, TEST_TMPDIR=str(blocked))
    assert result.returncode == 3 and "KNV-BEGIN" not in result.stdout, result.stdout + result.stderr
    base_binary.unlink()
    base_binary.mkdir()
    result = run(*same)
    assert result.returncode == 3 and "ARGS=test" not in result.stdout, result.stdout + result.stderr
    result = run("-c", job)
    assert result.returncode == 1 and "KNV-CHILD c-kept=3 tee=0" in result.stdout, result.stdout + result.stderr
    assert "ARGS=test" not in (artifacts / "ckept.log").read_text()

print("PASS step1-writable-test: c-same and c-kept build, run and hash the base binary in the service scratch, selections and child failures are retained, a refused write runs no test")
