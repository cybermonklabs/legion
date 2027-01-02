"""usage: compare-decls.py <git dir> <old commit> <new commit> <directory>...
Compares the top-level Go declarations of two commits, wherever they stand, and prints each that differs."""
import difflib, re, subprocess, sys

gitdir, old, new, dirs = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4:]


def git(*args, stdin=None):
    return subprocess.run(["git", "--git-dir=" + gitdir, *args], check=True, capture_output=True, input=stdin).stdout


def files(commit):
    rows = git("ls-tree", "-r", commit, "--", *dirs).decode().splitlines()
    return {r.split("\t")[1]: r.split()[2] for r in rows if r.endswith(".go")}


def decls(tree):
    out, names = {}, sorted(tree)
    raw = git("cat-file", "--batch", stdin="".join(tree[n] + "\n" for n in names).encode())
    at = 0
    for name in names:
        eol = raw.index(b"\n", at)
        size = int(raw[at:eol].split()[2])
        lines = raw[eol + 1:eol + 1 + size].decode().splitlines()
        at = eol + 2 + size
        kind = "test" if name.endswith("_test.go") else "product"
        package, i = name.rsplit("/", 1)[0], 0
        while i < len(lines):
            if not re.match(r"(func|type|var|const)\b", lines[i]):
                i += 1
                continue
            j = i + 1
            while j < len(lines) and not re.match(r"(func|type|var|const)\b|//", lines[j]):
                j += 1
            j -= 1
            while j > i and not lines[j].strip():
                j -= 1
            text = "\n".join(lines[i:j + 1])
            key = re.sub(r"\s+", " ", lines[i])[:110]
            if re.match(r"(var|const|type) \($", lines[i]):
                key += " " + lines[min(i + 1, j)].strip()[:60]
            out.setdefault((kind, package, key), []).append((text, name))
            i = j + 1
    return out


fa, fb = files(old), files(new)
equal = [n for n in fa if fb.get(n) == fa[n]]
print(f"{len(equal)} files are the same; {len(fa) - len(equal)} of {len(fa)} old and {len(fb) - len(equal)} of {len(fb)} new files are compared")
for n in equal:
    del fa[n], fb[n]
a, b = decls(fa), decls(fb)
for kind in ("product", "test"):
    ka = {k for k in a if k[0] == kind}
    kb = {k for k in b if k[0] == kind}
    same = sum(1 for k in ka & kb if sorted(t for t, _ in a[k]) == sorted(t for t, _ in b[k]))
    print(f"== {kind}: {len(ka)} declarations at {old[:8]}, {len(kb)} at {new[:8]}, {same} the same text")
    for k in sorted(ka - kb):
        print("GONE", k[1].split("/dispatch/")[-1], "|", k[2], "|", a[k][0][1].rsplit("/", 1)[1])
    for k in sorted(kb - ka):
        print("NEW ", k[1].split("/dispatch/")[-1], "|", k[2], "|", b[k][0][1].rsplit("/", 1)[1])
    for k in sorted(ka & kb):
        ta, tb = sorted(t for t, _ in a[k]), sorted(t for t, _ in b[k])
        if ta != tb:
            print("DIFF", k[1].split("/dispatch/")[-1], "|", k[2], "|", b[k][0][1].rsplit("/", 1)[1])
            if kind == "product":
                for line in difflib.unified_diff("\n".join(ta).splitlines(), "\n".join(tb).splitlines(), lineterm="", n=1):
                    if not line.startswith(("---", "+++")):
                        print("    " + line[:220])
