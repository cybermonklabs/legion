import sys
path, anchor, block = sys.argv[1], sys.argv[2], sys.stdin.read()
s = open(path).read()
assert s.count(anchor) == 1, s.count(anchor)
open(path, "w").write(s.replace(anchor, block + anchor))
