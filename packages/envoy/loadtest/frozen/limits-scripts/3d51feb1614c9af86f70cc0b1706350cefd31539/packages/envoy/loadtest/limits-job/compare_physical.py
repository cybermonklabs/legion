#!/usr/bin/env python3
"""compare_physical.py: the physical readings of a copy and the carry gate's comparison of them.

  compare_physical.py read [--relations LIST] PSQL-ARGS... > READINGS
      The readings of v30's c-limits, on the database the psql arguments name, for each relation
      of schema public, each pg_catalog relation LIST names, and each such table's TOAST table and
      TOAST index (named toast:<schema.table> and toast-index:<schema.table>, since their pg_toast
      names differ between copies); with LIST, only the relations it names (and their TOAST).
        TABLE <name> pages=<n> bytes=<n> all_visible=<n> dead=<n>
        INDEX <name> on=<table> pages=<n> bytes=<n>
      pages: the main fork's size / 8192; bytes: the sum of the relation's forks (main, fsm, vm,
      init), both from its files; all_visible: pg_visibility_map_summary(rel).all_visible, from its
      visibility map; dead: pgstattuple(rel).dead_tuple_count, counted in the relation. Needs the
      extensions pg_visibility and pgstattuple in the database.
  compare_physical.py FRESH CARRIED [--relations LIST]
      The gate. FRESH and CARRIED are readings files (a file of several "== <label>" sections is
      read as FILE#<n> for its n-th section, from 1). LIST names the relations compared (one per
      line, # lines comments, an unqualified name is in schema public); without it, every relation
      of FRESH.

Faster side, per relation (C carried, F fresh); a reading beyond its tolerance fails:
  pages              C < F - max(1% of F, 16 pages)
  bytes (size)       C < F - max(1% of F, 131072 bytes)
  all-visible share  C > F + max(1 point, 16 pages of F's pages)   (all_visible / pages, tables)
  dead               C < F - max(10% of F, 1000 rows)              (tables)
A relation of LIST that FRESH holds and CARRIED lacks fails. Slower-side differences are printed
as RECORDED and pass; a relation FRESH lacks is printed ABSENT-IN-FRESH and not compared.
"""
import re
import subprocess
import sys

PAGE = 8192


def qualify(name):
    if ":" in name or "." in name:
        return name
    return "public." + name


def lines(path):
    with open(path) as f:
        return f.read().splitlines()


def listed(path):
    """The relation names of a list file, qualified; # lines are comments."""
    return [qualify(l.strip()) for l in lines(path) if l.strip() and not l.startswith("#")]


def read_file(spec):
    path, _, section = spec.partition("#")
    want = int(section) if section else None
    out, n = {}, 0
    for line in lines(path):
        if line.startswith("=="):
            n += 1
            continue
        if want is not None and n != want:
            continue
        m = re.match(r"(TABLE|INDEX) (\S+) (.*)", line)
        if not m:
            continue
        fields = dict(re.findall(r"(\w+)=(\S+)", m.group(3)))
        r = {"kind": m.group(1)}
        for k in ("pages", "all_visible", "bytes", "dead"):
            if k in fields and fields[k].lstrip("-").isdigit():
                r[k] = int(fields[k])
        if r["kind"] == "INDEX" and "pages" not in r and "bytes" in r:
            r["pages"] = r["bytes"] // PAGE
        out[qualify(m.group(2))] = r
    return out


def judge(f, c):
    """The (reading, fresh, carried, verdict) of each reading of one relation; verdict is FAIL
    (faster side beyond tolerance), RECORDED (slower side), WITHIN or SAME."""
    out = []

    def add(reading, fv, cv, faster, slower):
        verdict = "FAIL" if faster else "RECORDED" if slower else "WITHIN" if fv != cv else "SAME"
        out.append((reading, fv, cv, verdict))

    if "pages" in f and "pages" in c:
        add("pages", f["pages"], c["pages"], c["pages"] < f["pages"] - max(f["pages"] // 100, 16), c["pages"] > f["pages"])
    if "bytes" in f and "bytes" in c:
        add("bytes", f["bytes"], c["bytes"], c["bytes"] < f["bytes"] - max(f["bytes"] // 100, 16 * PAGE), c["bytes"] > f["bytes"])
    if "all_visible" in f and "all_visible" in c and f.get("pages") and c.get("pages"):
        fs, cs = 100 * f["all_visible"] / f["pages"], 100 * c["all_visible"] / c["pages"]
        add("share", round(fs, 4), round(cs, 4), cs > fs + max(1.0, 100 * 16 / f["pages"]), cs < fs)
    if "dead" in f and "dead" in c:
        add("dead", f["dead"], c["dead"], c["dead"] < f["dead"] - max(f["dead"] // 10, 1000), c["dead"] > f["dead"])
    return out


def compare(fresh_spec, carried_spec, list_path=None):
    fresh, carried = read_file(fresh_spec), read_file(carried_spec)
    if list_path:
        names = listed(list_path)
    else:
        names = sorted(fresh)
    fails = recorded = compared = 0
    for name in names:
        f, c = fresh.get(name), carried.get(name)
        if f is None:
            print(f"ABSENT-IN-FRESH {name}: not compared")
            continue
        if c is None:
            print(f"FAIL {name}: the carried copy lacks it")
            fails += 1
            continue
        compared += 1
        for reading, fv, cv, verdict in judge(f, c):
            if verdict == "FAIL":
                print(f"FAIL {name} {reading}: fresh {fv}, carried {cv} (faster side, beyond tolerance)")
                fails += 1
            elif verdict == "RECORDED":
                print(f"RECORDED {name} {reading}: fresh {fv}, carried {cv} (slower side)")
                recorded += 1
            elif verdict == "WITHIN":
                print(f"WITHIN {name} {reading}: fresh {fv}, carried {cv}")
    print(f"PHYSICAL compared={compared} fails={fails} recorded={recorded}")
    return fails == 0


READINGS_SQL = """
with listed as (select unnest(:'names'::text[]) as name),
rel as (
  select c.oid, c.relkind, n.nspname || '.' || c.relname as name, null::oid as owner
  from pg_class c join pg_namespace n on n.oid = c.relnamespace
  where c.relkind in ('r', 'm', 'i') and c.relpersistence <> 't'
    and ((n.nspname = 'public' and (:'all' = 'true' or n.nspname || '.' || c.relname in (select name from listed)))
         or (n.nspname = 'pg_catalog' and n.nspname || '.' || c.relname in (select name from listed)))
),
toast as (
  select t.oid, 'r'::"char" as relkind, 'toast:' || r.name as name, r.oid as owner
  from rel r join pg_class c on c.oid = r.oid join pg_class t on t.oid = c.reltoastrelid
  where r.relkind in ('r', 'm')
  union all
  select i.indexrelid, 'i', 'toast-index:' || r.name, r.oid
  from rel r join pg_class c on c.oid = r.oid join pg_index i on i.indrelid = c.reltoastrelid
  where r.relkind in ('r', 'm')
),
every as (select * from rel union all select * from toast)
select case when e.relkind = 'i' then 'INDEX' else 'TABLE' end || ' ' || e.name
  || case when e.relkind = 'i'
       then ' on=' || coalesce((select r2.name from every r2 join pg_index x on x.indrelid = r2.oid where x.indexrelid = e.oid and r2.relkind <> 'i' limit 1),
                               (select 'toast:' || r3.name from rel r3 where r3.oid = e.owner), '-')
       else '' end
  || ' pages=' || pg_relation_size(e.oid, 'main') / 8192
  || ' bytes=' || (pg_relation_size(e.oid, 'main') + pg_relation_size(e.oid, 'fsm') + pg_relation_size(e.oid, 'vm') + pg_relation_size(e.oid, 'init'))
  || case when e.relkind <> 'i'
       then ' all_visible=' || (pg_visibility_map_summary(e.oid)).all_visible || ' dead=' || (pgstattuple(e.oid)).dead_tuple_count
       else '' end
from every e order by e.name
"""


def read(psql, list_path=None):
    names = []
    if list_path:
        names = [n for n in listed(list_path) if ":" not in n]
    arr = "{" + ",".join(names) + "}"
    p = subprocess.run(psql + ["-X", "-q", "-tA", "-v", "ON_ERROR_STOP=1", "-v", f"names={arr}",
                               "-v", f"all={'false' if list_path else 'true'}"],
                       input=READINGS_SQL, capture_output=True, text=True)
    if p.returncode != 0:
        sys.exit("compare_physical.py read: " + " ".join(p.stderr.split())[:400])
    sys.stdout.write(p.stdout)


if __name__ == "__main__":
    args = sys.argv[1:]
    lst = None
    if "--relations" in args:
        i = args.index("--relations")
        lst = args[i + 1]
        del args[i:i + 2]
    if args and args[0] == "read":
        read(["psql"] + args[1:], lst)
    elif len(args) == 2:
        sys.exit(0 if compare(args[0], args[1], lst) else 1)
    else:
        sys.exit(__doc__)
