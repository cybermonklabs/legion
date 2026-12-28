import hashlib
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile

root = Path(__file__).resolve().parent
source = (root / "phase-owner-observed.sh").read_text()
if hashlib.sha256(source.encode()).hexdigest() != "ef651a7c70ffeda00ff7211ff34f9081bf0078bd3261e122bdfe1c154a357e36":
    raise SystemExit("unexpected fixture input")
archive = Path(__import__("os").environ["RECOVERY_ORIGINAL_ARCHIVE"])
required = {
    "pause_held_role_message_test.go": ("daemon", "991a2330000dfccd2c6b31e103b91c46cb4d47f9d9e2b2d9ef9ad36b93c0eb99"),
    "registered_architect_live_test.go": ("answerloop", "bb6241291629c55c4752e8e4a15f91728b4c084a3f21c0a02aaf992af9e166b7"),
}
with tempfile.TemporaryDirectory(prefix="task62-injector-") as temporary, tarfile.open(archive) as tar:
    work = Path(temporary)
    for name, (package, expected) in required.items():
        raw = tar.extractfile("receipt-evidence/" + name).read()
        if hashlib.sha256(raw).hexdigest() != expected:
            raise SystemExit(f"archive preimage changed for {name}")
        path = work / "packages/daemon/internal" / package / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(raw)
    opener = source.index("from pathlib import Path", source.index("<<'PYDIAGNOSTIC'"))
    closer = source.index("\nPYDIAGNOSTIC", opener)
    subprocess.run([sys.executable, "-c", source[opener:closer]], cwd=work, check=True)
    bridge = (work / "packages/daemon/internal/daemon/pause_held_role_message_test.go").read_text()
    ordered = ('original architect is parked at its pod start gate', 'if !podClock.fireNext()', 'architect started after its phase owner', 'r.ready(worker)')
    print('private fixture injection verified:', [bridge.index(check, bridge.index('func TestRegisteredPauseBridge')) for check in ordered])
    offsets = [bridge.index(check, bridge.index('func TestRegisteredPauseBridge')) for check in ordered]
    if offsets != sorted(set(offsets)):
        raise SystemExit("gate-wait, timer, successful start and readiness are out of order")
