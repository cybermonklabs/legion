from pathlib import Path
import hashlib
import json
import os
import re
import subprocess
import sys


BASELINE = "e2b55f4e921354993e6e3e592532bc1cb7e76799"
FIRST_PUBLISHED_MERGE = "5ea6104556f6ca90174f590f8f253ed56961911c"
PUBLISHED = "89a9c164c0a6374edba102a40b2e794114d0774d"
CHECKOUT = Path(os.environ["QUOTE_WORKTREE"])


def git(*args, **kwargs):
    return subprocess.check_output(["git", "-C", str(CHECKOUT), *args], **kwargs)


def names(raw):
    return {os.fsdecode(part) for part in raw.split(b"\0") if part}


def changed(*args):
    return names(git("diff", "--name-only", "-z", *args))


def ref(value):
    assert re.fullmatch(r"[0-9a-f]{40}", value), value
    return value


def merge(left, right, base=None):
    flag = [] if base is None else [f"--merge-base={base}"]
    return ref(git("merge-tree", "--write-tree", *flag, left, right).decode().strip())


def write(path, data):
    with path.open("xb") as stream:
        stream.write(data)


base, allowlist, output = sys.argv[1:]
ref(base)
output = Path(output).resolve(strict=True)
requested = Path(allowlist).read_text().splitlines()
expected = set(requested)
assert len(expected) == len(requested) and expected, requested
assert all(name.startswith(("packages/", "docs/")) and not name.startswith("/") and ".." not in Path(name).parts for name in expected)
changed_paths = changed(BASELINE) | names(git("ls-files", "-z", "--others", "--exclude-standard"))
assert changed_paths == expected, {"missing": sorted(expected - changed_paths), "extra": sorted(changed_paths - expected)}
git("diff", "--check", BASELINE)
private_index = output / "sealed.index"
assert not private_index.exists(), private_index
private = dict(os.environ, GIT_INDEX_FILE=str(private_index))
git("read-tree", BASELINE, env=private)
git("add", "-A", "--", *sorted(expected), env=private)
local_tree = ref(git("write-tree", env=private).decode().strip())
assert changed(BASELINE, local_tree) == expected
public = merge(base, PUBLISHED)
repaired = merge(public, BASELINE, FIRST_PUBLISHED_MERGE)
sealed = merge(repaired, local_tree, BASELINE)
assert changed(repaired, sealed).issubset(expected)
patch = git("diff", "--binary", "--full-index", base, sealed)
assert patch
write(output / "source.patch", patch)
write(output / "base.txt", (base + "\n").encode())
write(output / "tree.txt", (sealed + "\n").encode())
record = {
    "base": base,
    "published": PUBLISHED,
    "published_merge": public,
    "preserved_tree": BASELINE,
    "preserved_tree_on_base": repaired,
    "local_tree": local_tree,
    "sealed_source_tree": sealed,
    "source_patch_sha256": hashlib.sha256(patch).hexdigest(),
    "changed_paths": sorted(changed(base, sealed)),
    "successor_paths": sorted(expected),
}
receipt = json.dumps(record, indent=2) + "\n"
write(output / "seal.json", receipt.encode())
print(receipt, end="")
