# renumber.py <root> <first new version> [<lowest allowed>]: gives our three migrations the next three numbers, in every file that names them.
import datetime, os, re, sys
root, first = sys.argv[1], sys.argv[2]; floor = int(sys.argv[3]) if len(sys.argv) > 3 else 20270102101050
titles = ["agreements_old_places_cut", "drop_decision_keeps", "graph_tuples_old_agreements"]
M = f"{root}/packages/envoy/internal/dispatch/store/migrations"
new = [str(int(first) + i) for i in range(3)]
for v in new: datetime.datetime.strptime(v, "%Y%m%d%H%M%S")
names = os.listdir(M); old = []
for t in titles:
    found = [n for n in names if re.fullmatch(r"\d{14}_" + t + r"\.up\.sql", n)]; assert len(found) == 1, (t, found); old.append(found[0][:14])
others = [n for n in names if re.match(r"\d{14}_", n) and n[:14] not in old]
newest = max(n[:14] for n in others)
assert int(new[0]) > max(int(newest), floor), f"{new[0]} is not above {newest} and {floor}"
move = dict(zip(old, new)); changed = []
for top in ("packages/envoy", "bazel", "docs/site/src/content/docs/dispatch"):
    for d, dirs, files in os.walk(f"{root}/{top}"):
        dirs[:] = [x for x in dirs if x != "node_modules"]
        for f in files:
            p = os.path.join(d, f)
            if os.path.islink(p): continue
            b = open(p, "rb").read()
            if not any(o.encode() in b for o in old): continue
            s = re.sub("|".join(old), lambda m: move[m[0]], b.decode())
            if f == "lock_form_migrations.txt":
                rows = s.split("\n"); head = [r for r in rows if not re.match(r"\d{4,14}_", r)]; listed = [r for r in rows if re.match(r"\d{14}_", r)]
                at = [i for i, r in enumerate(rows) if re.match(r"\d{14}_", r)]; 
                for i, r in zip(at, sorted(listed)): rows[i] = r
                s = "\n".join(rows)
            open(p, "w").write(s); changed.append(os.path.relpath(p, root))
for o, n, t in zip(old, new, titles): os.rename(f"{M}/{o}_{t}.up.sql", f"{M}/{n}_{t}.up.sql")
print(f"{' '.join(old)} -> {' '.join(new)}; newest other file {newest}"); print("\n".join(changed))
