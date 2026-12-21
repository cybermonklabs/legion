"""Split a Go file with a gosplit registry directory, write the parts into a tree, and check the join.

usage: python3 runsplit.py <registry dir> <repo root> <shared path> <local prefix>
"""

import os
import subprocess
import sys

reg, root, shared, local = sys.argv[1:5]
env = dict(os.environ, GOTOOLCHAIN="local", GOPROXY="off", GOSUMDB="off", GOWORK="off",
           GOFLAGS=(os.environ.get("GOFLAGS", "") + " -trimpath").strip())
src = open(os.path.join(root, shared), "rb").read()
args = ["-local", local, "table", shared]
split = subprocess.run(["go", "run", "split.go", "common.go", *args], cwd=reg, input=src,
                       capture_output=True, env=env)
if split.returncode:
    sys.stderr.write(split.stderr.decode())
    sys.exit(f"split exit {split.returncode}")
fields = split.stdout.split(b"\0")
assert fields[-1] == b"", "split output does not end with NUL"
fields = fields[:-1]
assert len(fields) % 2 == 0, "odd field count"
pairs = [(fields[i].decode(), fields[i + 1]) for i in range(0, len(fields), 2)]
assert pairs[-1][0] == shared, f"last path {pairs[-1][0]} is not the shared file"
for path, content in pairs:
    with open(os.path.join(root, path), "wb") as f:
        f.write(content)
    print(f"{path} {content.count(b'\n')} lines")
join = subprocess.run(["go", "run", "join.go", "common.go", *args], cwd=reg, input=split.stdout,
                      capture_output=True, env=env)
if join.returncode:
    sys.stderr.write(join.stderr.decode())
    sys.exit(f"join exit {join.returncode}")
out = join.stdout.split(b"\0")
print("join gives back the shared file:", out[0] == src)
starts = out[1:-1]
print("join starts:", len(starts) // 2, "runs over", len({starts[i] for i in range(0, len(starts), 2)}), "parts")
skel = pairs[-1][1]
again = subprocess.run(["go", "run", "split.go", "common.go", *args], cwd=reg, input=skel,
                       capture_output=True, env=env)
again_fields = again.stdout.split(b"\0")[:-1]
print("skeleton splits to itself:", again.returncode == 0 and again_fields == [shared.encode(), skel])
