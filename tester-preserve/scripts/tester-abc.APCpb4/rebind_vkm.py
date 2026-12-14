"""Rebind the keyed-message driver to head H: new base, tree, bundle and control commits.

Usage: rebind_vkm.py H TREE. Reads vkm-data-cea10dbb.json (the cea10dbb data less its bundle), the
cea10dbb driver code and vkm-controls-<H8>.bundle, and writes vkm.<H8>.py. Every control's id, run
selector, packages, expected failures and patch stay as they were; only the commit identities change.
"""
import base64, hashlib, json, re, subprocess, sys, zlib

S = "/legion/scratch/tmp/tester-abc.APCpb4"
R = "/legion/scratch/tmp/tester-newsctl.t7Frlo/repo"
W = "/legion/scratch/tmp/c2-preflight.1g6rxB"
H, TREE = sys.argv[1], sys.argv[2]
h8 = H[:8]
d = json.load(open(f"{S}/vkm-data-cea10dbb.json"))
blob = open(f"{S}/vkm-controls-{h8}.bundle", "rb").read()
m = d["manifest"]
print("manifest keys:", sorted(m))
tags = {"v-key-messages-1-news": "news", "v-key-messages-2-merge-forward": "merge", "v-key-messages-3-await-children": "children"}
for cid, ctl in m["controls"].items():
    branch = f"legion/INFRA-4113.control-vkm-{tags[cid]}-{h8}"
    sha = subprocess.check_output(["git", "-C", R, "rev-parse", f"refs/heads/{branch}"], text=True).strip()
    tree = subprocess.check_output(["git", "-C", R, "rev-parse", f"{sha}^{{tree}}"], text=True).strip()
    parents = subprocess.check_output(["git", "-C", R, "show", "-s", "--format=%P", sha], text=True).split()
    paths = subprocess.check_output(["git", "-C", R, "diff", "--name-only", H, sha], text=True).split()
    patch = [c for c in d["spec"] if c["id"] == cid][0]["patch_b64"]
    assert parents == [H] and paths == ctl["changed_paths"], (cid, parents, paths)
    assert hashlib.sha256(base64.b64decode(patch)).hexdigest() == ctl["patch_sha256"], cid
    ctl.update({"branch": branch, "sha": sha, "tree": tree, "sole_parent": H})
m["bundle"] = {**m.get("bundle", {}), "sha256": hashlib.sha256(blob).hexdigest(), "bytes": len(blob),
               "refs": [c["branch"] for c in m["controls"].values()], "prerequisite": H}
m["isolated_clone"] = f"{R} (temporary index per control; refs only in that clone)"
m["base"] = H
d["base"], d["tree"] = H, TREE
d["bundle_b64"] = base64.b64encode(blob).decode()
code = open(f"{W}/vkm.code.py").read()
line = "DATA=json.loads(zlib.decompress(base64.b64decode('" + base64.b64encode(zlib.compress(json.dumps(d).encode(), 9)).decode() + "')))"
new, n = re.subn(r"(?m)^DATA=.*$", lambda _: line, code)
assert n == 1
open(f"{S}/vkm.{h8}.py", "w").write(new)
print("bundle", m["bundle"]["sha256"], "controls", {k: v["sha"] for k, v in m["controls"].items()})
