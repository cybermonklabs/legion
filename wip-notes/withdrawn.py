import re, sys
path, identities = sys.argv[1:3]
s = open(path).read()
old = '{name: "dispatch", dir: "packages/envoy/internal/dispatch/store/migrations"},'
assert s.count(old) == 1, "the line of Dispatch's store has changed"
rows = [re.fullmatch(r"((\d{14})_\S+\.up\.sql) sha256:([0-9a-f]{64})", l.strip()) for l in open(identities)]
assert len(rows) == 3 and all(rows), rows
entries = "".join(f'\t\t{{Version: {r[2]}, Identity: pgmigrate.Identity{{Name: "{r[1]}", Checksum: "{r[3]}"}}}},\n' for r in rows)
open(path, "w").write(s.replace(old, old[:-2] + ", withdrawn: []pgmigrate.Withdrawn{\n" + entries + "\t}},"))
