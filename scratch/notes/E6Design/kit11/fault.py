import sys
path, old, new = sys.argv[1], sys.argv[2].encode().decode('unicode_escape'), sys.argv[3].encode().decode('unicode_escape')
s = open(path).read()
if s.count(old) != 1:
    sys.exit(f"{path}: {s.count(old)} places hold {old!r}")
open(path, "w").write(s.replace(old, new))
