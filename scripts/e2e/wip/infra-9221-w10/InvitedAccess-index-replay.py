from hashlib import sha256
import os
from pathlib import Path
import subprocess
import tempfile


repo = Path(os.environ["W10_CHECKOUT"])
objects = Path(os.environ["W10_GIT_ALTERNATE_OBJECTS"])
base = "f2be48733b4501da3a1104e9fb513640be69f132"
base_tree = "3daadce55052be2a911ddb45620d2322260eccb9"
wrong_tree = "4cc15c72e0844313d882d5d6baeffafa08fd7665"
joined = "ae824d8718de9ff2759aa4c10f255c82c45629ac"
patch = Path(__file__).with_name("InvitedAccess-reader-compatibility.patch")
assert sha256(patch.read_bytes()).hexdigest() == "00a827dc1d83e4b73fa1ce40b79dc91aa03432cb7f770e4cd941def955a6e4f0"
root = Path(tempfile.mkdtemp(prefix="w10-copied-index-", dir=repo / ".git"))
worktree = root / "checkout"
worktree.mkdir()
index = root / "index"
shared_index = repo / ".git/index"
shared_index_before = shared_index.read_bytes() if shared_index.exists() else None

env = {key: value for key, value in os.environ.items() if not key.startswith("GIT_")}
env.update(
    GIT_INDEX_FILE=str(index),
    GIT_NO_LAZY_FETCH="1",
    GIT_ALTERNATE_OBJECT_DIRECTORIES=str(objects),
)


def git(*args: str, check: bool = True, index_path: Path = index) -> subprocess.CompletedProcess[str]:
    command = ["git", f"--git-dir={repo / '.git'}", f"--work-tree={worktree}", *args]
    return subprocess.run(command, cwd=worktree, env={**env, "GIT_INDEX_FILE": str(index_path)}, check=check, capture_output=True, text=True)


def result(*args: str, index_path: Path = index) -> str:
    return git(*args, index_path=index_path).stdout.strip()


print(f"PRIVATE_COPY={root}", flush=True)
git("read-tree", base)
assert result("write-tree") == base_tree
git("checkout-index", "--all")
git("update-index", "--refresh")
git("diff-files", "--quiet")

wrong_index = root / "wrong.index"
git("read-tree", wrong_tree, index_path=wrong_index)
assert result("write-tree", index_path=wrong_index) == wrong_tree
wrong_checkout = git("update-index", "--refresh", check=False, index_path=wrong_index)
assert wrong_checkout.returncode == 1 and "needs update" in wrong_checkout.stdout
print("WRONG_TREE_REJECTED: content in copied checkout differs from the wrong private index", flush=True)

selected = "packages/envoy/cmd/dispatch/startup_services.go"
file = worktree / selected
original = file.read_bytes()
file.write_bytes(original + b"\n// mismatch for the local checkout control\n")
wrong_content = git("update-index", "--refresh", check=False)
assert wrong_content.returncode == 1 and f"{selected}: needs update" in wrong_content.stdout
assert result("write-tree") == base_tree
print("WRONG_FILE_REJECTED: private index still has the exact provider tree", flush=True)
file.write_bytes(original)
git("update-index", "--refresh")

stat = file.stat()
os.utime(file, ns=(stat.st_atime_ns, stat.st_mtime_ns + 5_000_000_000))
assert result("hash-object", "--path", selected, selected) == result("rev-parse", f":{selected}")
stale = git("apply", "--index", "--check", str(patch), check=False)
assert stale.returncode != 0 and f"{selected}: does not match index" in stale.stderr
print("STALE_INDEX_REPRODUCED: unchanged file bytes, stale stat metadata", flush=True)

git("update-index", "--refresh")
git("diff-files", "--quiet")
git("apply", "--index", str(patch))
git("diff", "--cached", "--check", base)
git("diff-files", "--quiet")
assert result("write-tree") == joined
changed = result("diff", "--cached", "--name-only", base).splitlines()
assert len(changed) == 337
assert (shared_index.read_bytes() if shared_index.exists() else None) == shared_index_before
print(f"JOINED_TREE={joined} paths={len(changed)} shared index unchanged")
