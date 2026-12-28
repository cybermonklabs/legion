from difflib import unified_diff
from hashlib import sha256
from io import BytesIO
from pathlib import Path
from tempfile import TemporaryDirectory
import json
import os
import subprocess


root = Path(__file__).resolve().parent
worktree = Path(__import__("os").environ["RECOVERY_SEND_WORKTREE"])
base = "fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44"
head = "7ee0342e02fabb0e044799cbe7aff5ebe27b4968"
candidate = root / "send-receipt-candidate.patch"
manifest = root / "send-receipt-candidate.json"
control = root / "send-replay-control.patch"
source_path = "packages/claude-envoy/src/legion/codex-phase-news.ts"
candidate_digest = "97b845ebd150b2126b087d19bc027428e9d03ecb3b0da085167592c28125a7c9"
manifest_digest = "192b58ff727d1e2bd66bddda880f1a0b00cacfa7a6e20add26ee86b4dc769de8"


def require(ok, reason):
    if not ok:
        raise SystemExit(reason)


def same_or_new(path, content):
    if path.exists():
        require(path.read_bytes() == content, f"existing {path.name} differs")
        return
    with path.open("xb") as stream:
        stream.write(content)


def git(*args, data=None, check=True):
    return subprocess.run(["git", "-C", str(worktree), *args], env=env, input=data,
                          stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=check)


require(sha256(candidate.read_bytes()).hexdigest() == candidate_digest, "wrong candidate patch")
require(sha256(manifest.read_bytes()).hexdigest() == manifest_digest, "wrong source manifest")
record = json.loads(manifest.read_text())
require((record["base"], record["head"], record["patch_sha256"]) == (base, head, candidate_digest),
        "manifest source pins disagree")
entries = {entry["path"]: entry for entry in record["paths"]}
require(len(entries) == len(record["paths"]) == 917, "manifest did not enumerate 917 distinct paths")

with TemporaryDirectory(prefix="send-source-index-") as tmp:
    env = dict(os.environ, GIT_INDEX_FILE=str(Path(tmp) / "index"))
    merge_index = (worktree / ".git").read_text().strip().removeprefix("gitdir: ")
    index_path = Path(merge_index) / "index"
    before = sha256(index_path.read_bytes()).hexdigest()
    require(git("rev-parse", "HEAD", "MERGE_HEAD").stdout.decode().splitlines() == [head, base],
            "the actual merge parents changed")
    git("read-tree", head)
    wrong_parent = git("apply", "--cached", "--check", "--binary", str(candidate), check=False)
    require(wrong_parent.returncode != 0, "candidate applied to the Send parent")
    git("read-tree", base)
    git("apply", "--cached", "--binary", "--whitespace=nowarn", str(candidate))
    tree = git("write-tree").stdout.decode().strip()
    listed = git("diff", "--cached", "--no-renames", "--name-only", "-z", base).stdout
    changed = set(listed.decode().strip("\0").split("\0"))
    require(changed == entries.keys(), f"candidate scope differs: {sorted(changed ^ entries.keys())}")
    tree_entries = {}
    for row in git("ls-tree", "-rz", tree).stdout.split(b"\0"):
        if row:
            meta, path = row.split(b"\t", 1)
            mode, role, oid = meta.decode().split()
            tree_entries[path.decode()] = (mode, role, oid)
    to_read = []
    guard = None
    for path, expected in entries.items():
        if expected.get("state") == "deleted":
            require(path not in tree_entries, f"deleted {path} still exists")
            continue
        mode, role, oid = tree_entries[path]
        require(role == "blob" and mode == expected["mode"], f"mode for {path} differs")
        to_read.append((path, oid, expected["sha256"]))
    blob_ids = "".join(oid + "\n" for path, oid, digest in to_read).encode()
    blobs = BytesIO(git("cat-file", "--batch", data=blob_ids).stdout)
    for path, oid, digest in to_read:
        got_oid, role, size = blobs.readline().decode().split()
        require(got_oid == oid and role == "blob", f"missing object for {path}")
        content = blobs.read(int(size))
        require(blobs.read(1) == b"\n" and sha256(content).hexdigest() == digest, f"bytes for {path} differ")
        if path == source_path:
            guard = content.decode()
    require(not blobs.read(), "unbound object output")
    git("apply", "--cached", "--check", "--reverse", "--binary", str(candidate))
    whitespace = git("diff", "--cached", "--check", base, check=False)
    require(whitespace.returncode in (0, 2), "unexpected whitespace checker result")
    same_or_new(root / "send-candidate-diff-check.log", whitespace.stdout + whitespace.stderr)

    block = '''          if (request.eventId !== eventId) {
            throw new Error("The retained Codex acceptance belongs to another relay event")
          }
'''
    require(guard is not None and guard.count(block) == 1, "retained-request guard changed")
    unchecked = guard.replace(block, "", 1)
    fault = "".join(unified_diff(guard.splitlines(keepends=True), unchecked.splitlines(keepends=True),
                                  fromfile="a/" + source_path, tofile="b/" + source_path)).encode()
    same_or_new(control, fault)
    git("apply", "--cached", "--binary", str(control))
    fault_tree = git("write-tree").stdout.decode().strip()
    require(fault_tree != tree, "control tree did not change")
    require(git("diff", "--name-only", tree, fault_tree).stdout.decode().splitlines() == [source_path],
            "control affected other files")
    git("apply", "--cached", "--reverse", "--binary", str(control))
    require(git("write-tree").stdout.decode().strip() == tree, "control reverse application changed candidate")
    require(sha256(index_path.read_bytes()).hexdigest() == before, "the real merge index changed")

print(f"candidate tree {tree}: 917 changed paths, {len(to_read)} hashed blobs, real merge index unchanged")
print(f"whitespace exit {whitespace.returncode}, output bytes {len(whitespace.stdout + whitespace.stderr)}")
print(f"control tree {fault_tree}, patch SHA-256 {sha256(fault).hexdigest()}")
