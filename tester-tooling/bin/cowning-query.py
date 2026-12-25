"""c-owning's target list, run from the repository root of a checkout at HEAD with BASE as argv[1]: the test
targets, with their tags and size, of each Bazel package under packages/envoy holding a .go file that git diff
BASE HEAD changes, left out where tagged ci-inner, ci-service-inner, ci-step, requires-docker or no-sandbox, or
where natslive (a name holding natslive). Each line also says whether main's CI selects the target's kind of
test (`bazel test --test_tag_filters=-manual --test_size_filters=small` in .github/workflows/ci.yaml): "ci=yes"
for a small test without the manual tag. Prints "RUN label size=... ci=... tags=..." and "LEFT label reason"."""
import os
import subprocess
import sys
import xml.etree.ElementTree as ET

base = sys.argv[1]
bazel = os.environ.get("BAZEL", "bazel")
changed = subprocess.run(["git", "diff", "--name-only", base, "HEAD", "--", "packages/envoy"],
                         capture_output=True, text=True, check=True).stdout.split()
pkgs = set()
for path in changed:
    if not path.endswith(".go"):
        continue
    d = os.path.dirname(path)
    while d and not (os.path.exists(os.path.join(d, "BUILD.bazel")) or os.path.exists(os.path.join(d, "BUILD"))):
        d = os.path.dirname(d)
    if d.startswith("packages/envoy"):
        pkgs.add(d)
print("PACKAGES", len(pkgs), " ".join(sorted(pkgs)), flush=True)
expr = "tests(%s)" % " + ".join("//%s:all" % p for p in sorted(pkgs))
out = subprocess.run([bazel, "query", "--keep_going", "--output=xml", expr], capture_output=True, text=True)
print("QUERY exit", out.returncode, (out.stderr.strip().splitlines() or [""])[-1][:300], flush=True)
OUT = ("ci-inner", "ci-service-inner", "ci-step", "requires-docker", "no-sandbox")
for rule in ET.fromstring(out.stdout):
    if rule.tag != "rule":
        continue
    label = rule.get("name")
    tags = [s.get("value") for l in rule.findall("list") if l.get("name") == "tags" for s in l.findall("string")]
    size = next((s.get("value") for s in rule.findall("string") if s.get("name") == "size"), "medium")
    why = next((t for t in OUT if t in tags), None) or ("natslive" if "natslive" in label else None)
    if why:
        print("LEFT", label, why, "tags=" + ",".join(tags))
    else:
        ci = "yes" if size == "small" and "manual" not in tags else "no"
        print("RUN", label, "size=" + size, "ci=" + ci, "tags=" + ",".join(tags))
