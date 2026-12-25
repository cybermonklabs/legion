import hashlib
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile


tools = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent
repo = os.environ.get("REPO_GIT")
if not repo:
    result = subprocess.run(["git", "-C", str(tools), "rev-parse", "--path-format=absolute", "--git-common-dir"], text=True, capture_output=True)
    assert result.returncode == 0, result.stderr
    repo = result.stdout.strip()


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


with tempfile.TemporaryDirectory() as directory:
    work = Path(directory)
    local, source, destination = (work / name for name in ("tools", "source", "destination"))
    (local / "inputs").mkdir(parents=True)
    source.mkdir()
    destination.mkdir()
    for name in ("sync-committed.sh", "collect-inputs.sh"):
        shutil.copy2(tools / name, local / name)
    paths = ("step2-m9/page/analyze_v29.py", "step1-m9/gate-record.py", "step1-m9/shard-of.py")
    for path in paths:
        target = local / "inputs" / path
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(tools / "inputs" / path, target)
    public = local / "inputs/public.txt"
    public.write_text("public input\n")
    inventory = local / "inputs/SOURCES"
    inventory.write_text("".join(f"{path} {digest(local / 'inputs' / path)} {digest(local / 'inputs' / path)}\n" for path in (*paths, "public.txt")))
    original_inventory = inventory.read_text()
    original_public = public.read_text()
    env = {**os.environ, "INPUTS_SOURCE": str(source), "REPO_GIT": repo}
    env.pop("FROZEN_REMOTE_TEST_DIR", None)

    def run(script, *args):
        return subprocess.run(["bash", str(local / script), *map(str, args)], env=env, text=True, capture_output=True)

    old_runner = destination / "inputs/legion-remote-test.sh"
    old_runner.parent.mkdir()
    old_runner.write_text("obsolete deployment artifact\n")
    result = run("sync-committed.sh", destination)
    assert result.returncode == 0 and not old_runner.exists(), result.stdout + result.stderr
    assert (destination / "inputs/SOURCES").read_text() == original_inventory

    for forbidden in ("legion-remote-test.sh", "pkgcache-env.json", "nested/legion-remote-test.sh", "nested/pkgcache-env.json"):
        target = source / forbidden
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text("external fixture\n")
        (source / "public.txt").write_text("changed public input\n")
        result = run("collect-inputs.sh", "public.txt", forbidden)
        assert result.returncode != 0 and "external runtime input" in result.stderr, result.stdout + result.stderr
        assert inventory.read_text() == original_inventory and public.read_text() == original_public
        assert not (local / "inputs" / forbidden).exists()

    (source / "public.txt").unlink()
    for defect in ("missing", "changed-copy", "changed-source", "unlisted", "forbidden-file", "forbidden-runner", "forbidden-row", "source-of-record"):
        before_destination = {path.relative_to(destination): digest(path) for path in destination.rglob("*") if path.is_file()}
        if defect == "missing":
            public.unlink()
        elif defect == "changed-copy":
            public.write_text("wrong copy\n")
        elif defect == "changed-source":
            (source / "public.txt").write_text("wrong source\n")
        elif defect == "unlisted":
            (local / "inputs/unlisted.txt").write_text("unlisted\n")
        elif defect == "forbidden-runner":
            (local / "inputs/legion-remote-test.sh").write_text("external fixture\n")
        elif defect in ("forbidden-file", "forbidden-row"):
            forbidden = local / "inputs/pkgcache-env.json"
            forbidden.write_text("external fixture\n")
            if defect == "forbidden-row":
                inventory.write_text(original_inventory + f"pkgcache-env.json {digest(forbidden)} {digest(forbidden)}\n")
        elif defect == "source-of-record":
            target = local / "inputs" / paths[0]
            target.write_text("incorrect canonical input\n")
            inventory.write_text(original_inventory.replace(original_inventory.splitlines()[0], f"{paths[0]} {digest(target)} {digest(target)}"))
        result = run("sync-committed.sh", destination)
        assert result.returncode != 0 and "nothing copied" in result.stderr, (defect, result.stdout, result.stderr)
        assert before_destination == {path.relative_to(destination): digest(path) for path in destination.rglob("*") if path.is_file()}, defect
        if defect in ("missing", "changed-copy"):
            public.write_text(original_public)
        (source / "public.txt").unlink(missing_ok=True)
        (local / "inputs/unlisted.txt").unlink(missing_ok=True)
        (local / "inputs/pkgcache-env.json").unlink(missing_ok=True)
        (local / "inputs/legion-remote-test.sh").unlink(missing_ok=True)
        inventory.write_text(original_inventory)
        shutil.copy2(tools / "inputs" / paths[0], local / "inputs" / paths[0])

    inventory.write_text(original_inventory + "legion-remote-test.sh " + "0" * 64 + " " + "0" * 64 + "\n")
    result = run("collect-inputs.sh", "--check")
    assert result.returncode != 0 and "external runtime input" in result.stderr, result.stdout + result.stderr
    inventory.write_text(original_inventory)
    result = run("sync-committed.sh", destination)
    assert result.returncode == 0, result.stdout + result.stderr

print("PASS external-sync-test: synchronization needs no external bundle, removes obsolete vendored runner, rejects recollection and forbidden inventory, retains missing/copy/source/census/source-of-record checks")
