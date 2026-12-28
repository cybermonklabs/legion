import os
import subprocess

main = "fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44"
branch = "90cc34a7103ba54529b8c5006b96a19634a7c30b"
remote = "https://github.com/cybermonklabs/legion.git"
env = {**os.environ, "GIT_NO_LAZY_FETCH": "1"}


def git(*args, input=None):
    return subprocess.run(["git", *args], input=input, env=env, capture_output=True, text=True, check=True).stdout


base = git("merge-base", branch, main).strip()
ours = set(git("diff", "--no-renames", "--name-only", base, branch).splitlines())
theirs = set(git("diff", "--no-renames", "--name-only", base, main).splitlines())
shared = sorted(ours & theirs)
assert len(shared) >= 2, shared
blobs = set()
for ref in (base, main, branch):
    for line in git("ls-tree", "-r", ref, "--", *shared).splitlines():
        meta, path = line.split("\t", 1)
        mode, kind, oid = meta.split()
        if kind == "blob":
            blobs.add(oid)
results = git("cat-file", "--batch-check", input="\n".join(sorted(blobs)) + "\n")
missing = [line.split()[0] for line in results.splitlines() if line.endswith(" missing")]
print(f"merge base {base}, {len(shared)} jointly edited paths, {len(blobs)} unique blobs, {len(missing)} missing")
if missing:
    subprocess.run(["git", "fetch", "--no-tags", "--no-write-fetch-head", "--no-auto-maintenance", remote, *missing], check=True, env=env)
    after = git("cat-file", "--batch-check", input="\n".join(missing) + "\n")
    assert len(after.splitlines()) == len(missing) and all(" blob " in line for line in after.splitlines()), after
