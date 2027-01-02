"""labels.py <ref> <package>...: each go_test of the packages with each of its shards (a split test's own name is a suite), and each go_test_part by a literal name."""
import re
import subprocess
import sys

GIT = "/legion/repos/github.com/cybermonklabs/legion"
ref, packages = sys.argv[1], sys.argv[2:]
for package in packages:
    text = subprocess.run(
        ["git", "-C", GIT, "show", f"{ref}:{package}/BUILD.bazel"],
        check=True, capture_output=True, text=True,
    ).stdout
    for rule in re.finditer(r"^(go_test|go_test_part|go_tagged_test)\((.*?)^\)", text, re.M | re.S):
        kind, body = rule.groups()
        name = re.search(r'^    name = "([^"]+)"', body, re.M)
        shards = re.search(r"^    shards = (\d+)", body, re.M)
        count = int(shards.group(1)) if shards else 1
        if name is None:
            print(f"# {package}: a {kind} with no literal name", file=sys.stderr)
            continue
        if count == 1:
            print(f"//{package}:{name.group(1)}")
        for n in range(1, count + 1) if count > 1 else ():
            print(f"//{package}:{name.group(1)}_shard_{n}")
