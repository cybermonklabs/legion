"""decls.py <repo> <base> <ours> <theirs> <merged> <package directory>

Compares every top-level declaration of a Go package on the two sides of a merge with the merged tree, whichever file holds it.
"""
import re, subprocess, sys

repo, base, ours, theirs, merged, folder = sys.argv[1:7]


def git(*args):
    return subprocess.run(["git", "-C", repo, *args], capture_output=True, text=True, check=True).stdout


cat = subprocess.Popen(["git", "-C", repo, "cat-file", "--batch"], stdin=subprocess.PIPE, stdout=subprocess.PIPE)
seen = {}


def blob(sha):
    if sha not in seen:
        cat.stdin.write(sha.encode() + b"\n")
        cat.stdin.flush()
        size = int(cat.stdout.readline().split()[2])
        seen[sha] = cat.stdout.read(size + 1)[:-1].decode()
    return seen[sha]


def decls(commit):
    out = {}
    for entry in git("ls-tree", commit, folder + "/").splitlines():
        sha, path = entry.split()[2], entry.split("\t")[1]
        if not path.endswith(".go"):
            continue
        lines = blob(sha).split("\n")
        i, note = 0, []
        while i < len(lines):
            line = lines[i]
            if line.startswith("//"):
                note.append(line)
                i += 1
                continue
            m = re.match(r"(func|type|var|const)\b(.*)", line)
            if not m:
                note = []
                i += 1
                continue
            j = i
            if line.rstrip().endswith(("{", "(", "`")) and not re.search(r"\}$", line):
                j += 1
                while lines[j] not in ("}", ")") and not re.match(r"[})]\S*$", lines[j]) and not (line.rstrip().endswith("`") and "`" in lines[j]):
                    j += 1
            body = "\n".join(lines[i:j + 1])
            f = re.match(r"func (\((?:\w+ )?\*?(\w+)[^)]*\) )?(\w+)", line)
            key = f"func {f[2] or ''}.{f[3]}" if f else f"{m[1]} {' '.join(body.split())[:60] if line.rstrip().endswith('(') else m[2].split()[0]}"
            if key in out:
                key += f" #{path.rsplit('/', 1)[1]}"
            out[key] = ("\n".join(note + [body]), path.rsplit("/", 1)[1])
            note = []
            i = j + 1
    return out


b, o, t, m = (decls(c) for c in (base, ours, theirs, merged))
text = lambda side, key: side.get(key, (None, ""))[0]
ok = bad = both = 0
for key in sorted(set(b) | set(o) | set(t) | set(m)):
    vb, vo, vt, vm = (text(s, key) for s in (b, o, t, m))
    if vo == vt:
        want = vo
    elif vb == vo:
        want = vt
    elif vb == vt:
        want = vo
    else:
        both += 1
        print(f"BOTH CHANGED  {key}  ours {o.get(key, ('', '-'))[1]}  theirs {t.get(key, ('', '-'))[1]}  merged {m.get(key, ('', '-'))[1]}")
        continue
    if vm == want:
        ok += 1
    else:
        bad += 1
        print(f"DIFFERS       {key}  merged {m.get(key, ('', 'gone'))[1]}  want from {'ours' if want == vo else 'theirs'}")
print(f"{ok} as expected, {bad} differ, {both} changed on both sides")
