"""Rebind my cea10dbb drivers to head H: replace the head and tree literals (each must appear once),
relabel h9- artifact groups to h21-, and write <lab>.<H8>.py plus the runner command <lab>.<H8>.cmd.

Usage: rebind_all.py H TREE. vkm is rebound separately (rebind_vkm.py), after its control commits are
rebuilt on H. Every control, selector, expectation and assertion is left byte for byte as it was.
"""
import base64, sys, zlib

W = "/legion/scratch/tmp/c2-preflight.1g6rxB"
S = "/legion/scratch/tmp/tester-abc.APCpb4"
OLD_HEAD, OLD_TREE = "cea10dbb55ee48c0525f8e5fce7f60818acb5650", "2cce277199576596b97e11d77e89ba7b2c17b778"
H, TREE = sys.argv[1], sys.argv[2]
labs = ["tasks-1", "joined-a", "joined-b", "core", "claims-a", "claims-b", "static", "upgrade", "news",
        "release", "parallel", "role", "p5", "designnews"]
for lab in labs:
    code = open(f"{W}/{lab}.code.py").read()
    assert code.count(OLD_HEAD) == 1 and code.count(OLD_TREE) == 1, (lab, code.count(OLD_HEAD), code.count(OLD_TREE))
    new = code.replace(OLD_HEAD, H).replace(OLD_TREE, TREE).replace("'h9-", "'h21-")
    open(f"{S}/{lab}.{H[:8]}.py", "w").write(new)
    blob = base64.b64encode(zlib.compress(new.encode(), 9)).decode()
    open(f"{S}/{lab}.{H[:8]}.cmd", "w").write(f"python3 -c 'import base64,zlib;exec(zlib.decompress(base64.b64decode(\"{blob}\")))'")
    print(lab, len(new), "relabelled" if "'h21-" in new else "label kept")
