"""Compare what each analysis wrote: the base's facts files with the facts part of the change's."""
import collections, glob, os, struct, sys
def read(arm):
    found = {}
    for root in glob.glob(sys.argv[1] + "/*-" + arm + "/*/execroot/_main/bazel-out"):
      for top, dirs, files in os.walk(root):
        for name in files:
            if name.endswith(".facts"):
                path = os.path.join(top, name); found[path.split("/bazel-out/", 1)[1]] = open(path, "rb").read()
    return found
old, new = read("old"), read("new")
count = collections.Counter(); differ = []; types = 0
for path in sorted(old.keys() | new.keys()):
    if path not in new: count["only base"] += 1; continue
    if path not in old: count["only change"] += 1; continue
    data = new[path]; facts = data[8:8 + struct.unpack(">Q", data[:8])[0]] if data else b""
    types += len(data) - len(facts)
    same = facts == old[path]; count["same" if same else "DIFFERENT"] += 1
    if not same: differ.append((path, len(old[path]), len(facts)))
print("RESULT facts", dict(count), "base bytes", sum(map(len, old.values())), "types bytes in the change", types)
for row in differ[:40]: print("DIFFERS", *row)
