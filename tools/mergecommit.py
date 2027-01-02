import filecmp
import os
import subprocess
import sys

repo, edits, parent, message_file, out = sys.argv[1:6]
base_tree, second = sys.argv[6:8]
gone = sys.argv[8:]
env = dict(os.environ, GIT_INDEX_FILE=out + ".index", GIT_CONFIG_COUNT="2",
           GIT_CONFIG_KEY_0="pack.threads", GIT_CONFIG_VALUE_0="1",
           GIT_CONFIG_KEY_1="index.threads", GIT_CONFIG_VALUE_1="1")


def git(*args, **kw):
    r = subprocess.run(["git", "-C", repo, *args], env=env, capture_output=True, text=True, **kw)
    if r.returncode:
        sys.exit(f"git {' '.join(args[:2])}: {r.returncode} {r.stderr[:400]}")
    return r.stdout.strip()


if os.path.exists(env["GIT_INDEX_FILE"]):
    os.remove(env["GIT_INDEX_FILE"])
git("read-tree", base_tree)
lines = []
for folder, _, files in os.walk(edits):
    for name in files:
        full = os.path.join(folder, name)
        if name.endswith(".was"):
            continue
        if os.path.exists(full + ".was") and filecmp.cmp(full, full + ".was", shallow=False):
            continue
        path = os.path.relpath(full, edits)
        blob = git("hash-object", "-w", "--no-filters", full)
        lines.append(f"100644 {blob}\t{path}")
git("update-index", "--add", "--index-info", input="\n".join(sorted(lines)) + "\n")
if gone:
    git("update-index", "--force-remove", "--", *gone)
tree = git("write-tree")
commit = git("commit-tree", tree, "-p", parent, "-p", second, "-F", message_file)
with open(out, "w") as handle:
    handle.write(commit + "\n")
os.remove(env["GIT_INDEX_FILE"])
print(commit)
print(git("diff", "--stat", base_tree, commit))
