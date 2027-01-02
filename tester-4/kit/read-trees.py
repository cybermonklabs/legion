import os, re, subprocess, sys
gitdir, *commits = sys.argv[1:]
base = "packages/envoy/internal/dispatch/"
dirs = [base + d for d in ("mergewindow", "mergebot", "store/advisorystore")]
def git(*a, stdin=None):
    return subprocess.run(["git", "--git-dir=" + gitdir, *a], check=True, capture_output=True, input=stdin).stdout
for c in commits:
    rows = [r for r in git("ls-tree", "-r", c, "--", *dirs).decode().splitlines() if r.endswith(".go") and not r.endswith("_test.go")]
    raw = git("cat-file", "--batch", stdin="".join(r.split()[2] + "\n" for r in rows).encode())
    at = 0
    for r in rows:
        eol = raw.index(b"\n", at); size = int(raw[at:eol].split()[2])
        out = "src-" + c[:8] + "/" + r.split("\t")[1][len(base):]
        os.makedirs(os.path.dirname(out), exist_ok=True)
        open(out, "wb").write(raw[eol + 1:eol + 1 + size]); at = eol + 2 + size
    print(c[:8], len(rows), "files")
