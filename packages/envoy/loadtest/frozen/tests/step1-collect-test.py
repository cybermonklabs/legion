import hashlib
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile


tools = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent
paths = ("step1-m9/csame-job.sh", "step1-m9/ckept-job.sh", "step1-m9/kept-nv/combined-job.sh")


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


with tempfile.TemporaryDirectory() as directory:
    work = Path(directory)
    local, source, destination = (work / name for name in ("tools", "source", "destination"))
    (local / "inputs").mkdir(parents=True)
    destination.mkdir()
    for name in ("collect-inputs.sh", "sync-committed.sh"):
        shutil.copy2(tools / name, local / name)
    for path in paths:
        target = source / path
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(tools / "inputs" / path, target)
    env = {**os.environ, "INPUTS_SOURCE": str(source)}

    def collect():
        return subprocess.run(["bash", str(local / "collect-inputs.sh"), *paths], env=env, text=True, capture_output=True)

    result = collect()
    assert result.returncode == 0, result.stdout + result.stderr
    for path in paths:
        assert (local / "inputs" / path).read_bytes() == (source / path).read_bytes(), path
    before = {path: digest(local / "inputs" / path) for path in (*paths, "SOURCES")}
    mutations = (
        (paths[0], lambda text: text.replace('"${TEST_TMPDIR:?}/base-dispatch"', '/work/base-dispatch')),
        (paths[1], lambda text: text.replace('"${TEST_TMPDIR:?}/base-dispatch"', '/work/base-dispatch')),
        (paths[2], lambda text: text.replace('"${TEST_TMPDIR:?}/kept-nv-source"', '/work/kept-nv-source')),
        (paths[2], lambda text: text.replace('sha256sum "${TEST_TMPDIR:?}/base-dispatch"', 'sha256sum /work/base-dispatch')),
        (paths[1], lambda text: text + "exit 0\n"),
        (paths[2], lambda text: text.replace(hashlib.sha256((source / paths[1]).read_bytes()).hexdigest(), "0" * 64)),
    )
    for path, change in mutations:
        target = source / path
        original = target.read_text()
        changed = change(original)
        assert changed != original, path
        target.write_text(changed)
        result = collect()
        assert result.returncode != 0 and "Synchronize its active source" in result.stderr, (path, result.stdout, result.stderr)
        assert before == {name: digest(local / "inputs" / name) for name in before}, path
        target.write_text(original)

    for path in ("step2-m9/page/analyze_v29.py", "step1-m9/gate-record.py", "step1-m9/shard-of.py"):
        target = local / "inputs" / path
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(tools / "inputs" / path, target)
        with (local / "inputs/SOURCES").open("a") as inventory:
            inventory.write(f"{path} {digest(target)} {digest(target)}\n")
    result = subprocess.run(["bash", str(local / "sync-committed.sh"), str(destination)], env=env, text=True, capture_output=True)
    assert result.returncode == 0, result.stdout + result.stderr
    before_destination = {path.relative_to(destination): digest(path) for path in destination.rglob("*") if path.is_file()}
    shutil.rmtree(source)
    target = local / "inputs" / paths[2]
    original = target.read_text()
    old_digest = digest(target)
    target.write_text(original.replace('sha256sum "${TEST_TMPDIR:?}/base-dispatch"', 'sha256sum /work/base-dispatch'))
    inventory = local / "inputs/SOURCES"
    inventory.write_text(inventory.read_text().replace(old_digest, digest(target)))
    result = subprocess.run(["bash", str(local / "sync-committed.sh"), str(destination)], env=env, text=True, capture_output=True)
    assert result.returncode != 0 and "nothing copied" in result.stderr, result.stdout + result.stderr
    assert "declared service scratch" in result.stderr, result.stdout + result.stderr
    assert before_destination == {path.relative_to(destination): digest(path) for path in destination.rglob("*") if path.is_file()}

print("PASS step1-collect-test: writable active inputs collect together; root writes, stale embedded commands and checksums are refused before collection or synchronization changes the destination")
