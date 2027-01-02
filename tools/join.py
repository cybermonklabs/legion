"""join.py <repo> <base> <ours> <theirs> <package directory> <out directory> <file>...: puts each declaration that only ours changed into theirs' files."""
import importlib.util, sys
repo, base, ours, theirs, folder, out = sys.argv[1:7]
files = sys.argv[7:]
source = open(__file__.replace("join.py", "decls.py")).read().split("\nb, o, t, m = ")[0]
argv, sys.argv = sys.argv, ["decls.py", repo, base, ours, theirs, theirs, folder]
space = {}
exec(source, space)
b, o, t = (space["decls"](c) for c in (base, ours, theirs))
text = {}
for entry in space["git"]("ls-tree", theirs, folder + "/").splitlines():
    name = entry.split("/")[-1]
    if name in files:
        text[name] = space["blob"](entry.split()[2])
for key in sorted(t):
    body, name = t[key]
    if name not in files:
        continue
    mine, old = o.get(key), b.get(key)
    if old is None:
        print("only on theirs:", key, name)
    elif old[0] != body:
        print("changed on theirs:", key, name, "" if mine and mine[0] == old[0] else "AND ON OURS")
    elif mine is None or mine[1] not in files and mine[1] != old[1]:
        assert text[name].count(body + "\n") == 1, key
        text[name] = text[name].replace("\n" + body + "\n", "", 1)
        print("taken out:", key, name, "->", mine and mine[1])
    elif mine[0] != body:
        assert text[name].count(body + "\n") == 1, key
        text[name] = text[name].replace(body + "\n", mine[0] + "\n", 1)
        print("ours:", key, name)
import os
os.makedirs(f"{out}/{folder}", exist_ok=True)
for name in files:
    open(f"{out}/{folder}/{name}", "w").write(text[name])
