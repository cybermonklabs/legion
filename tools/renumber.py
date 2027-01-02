"""renumber.py <folder> <old=new>...: give migrations later numbers, in names, in text and in the sorted list."""
import os
import sys

root, pairs = sys.argv[1], [p.split("=") for p in sys.argv[2:]]
changed = 0
for folder, _, files in os.walk(root):
    for name in files:
        path = os.path.join(folder, name)
        raw = open(path, encoding="utf-8").read()
        t = raw
        for old, new in pairs:
            t = t.replace(old, new)
        if name == "lock_form_migrations.txt":
            lines = t.splitlines()
            notes = [l for l in lines if l.startswith("#") or not l.strip()]
            t = "\n".join(notes + sorted(l for l in lines if l not in notes)) + "\n"
        if t != raw:
            open(path, "w", encoding="utf-8").write(t)
            print("text", name)
        for old, new in pairs:
            if name.startswith(old):
                os.rename(path, os.path.join(folder, name.replace(old, new)))
                changed += 1
                print("file", name.replace(old, new))
if changed != len(pairs):
    sys.exit(f"{changed} files renamed, want {len(pairs)}")
