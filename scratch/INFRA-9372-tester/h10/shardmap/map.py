#!/usr/bin/env python3
"""Tester's throwaway: map api test names to rules_go shard labels at a commit (index mod 48 + 1)."""
import re, subprocess, sys
REPO = "/legion/workspaces/cybermonklabs/legion/infra-9372"
PKG = "packages/envoy/internal/dispatch/api"
def git(*a): return subprocess.run(["git", "-C", REPO, *a], capture_output=True, text=True, check=True).stdout
def tests(commit):
    files = sorted(f for f in git("ls-tree", "--name-only", f"{commit}:{PKG}/").split() if f.endswith("_test.go"))
    out = []
    for f in files:
        src = git("show", f"{commit}:{PKG}/{f}")
        head = src.split("\npackage ", 1)[0]
        if re.search(r"^//go:build .*!race", head, re.M): continue
        out += re.findall(r"^func (Test[A-Z0-9_]\w*)\(\w+ \*testing\.T\)", src, re.M)
    return out
commit = sys.argv[1]
names = tests(commit)
print(f"{commit[:8]}: {len(names)} tests", file=sys.stderr)
for n in sys.argv[2:]:
    print(n, (names.index(n) % 48) + 1 if n in names else "absent")
