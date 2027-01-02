#!/usr/bin/env python3
"""Race the imports and source removals of two builds over components and component_facts, with the triggers of the migration.

usage: components-race.py <dsn of an empty database> <seconds> <form: built | no-mirror | no-drop>
"""
import pathlib, subprocess, sys, tempfile, re
DSN, SECS, FORM = sys.argv[1], sys.argv[2], sys.argv[3]
HERE = pathlib.Path(__file__).parent
import time; T0=time.time()
def step(m): print(f"{time.time()-T0:.1f}s {m}", file=sys.stderr, flush=True)
def psql(sql, ok=True):
    step(sql.strip().split("\n")[0][:60])
    r = subprocess.run(["psql", "-X", "-q", "-A", "-t", "-v", "ON_ERROR_STOP=1", "-d", DSN], input=sql, capture_output=True, text=True)
    if ok and r.returncode: sys.exit(r.stderr)
    return r.stdout.strip() if ok else r.stderr.strip()
if psql("select current_database()") != "sc_race": sys.exit("not the race database")
psql("""set client_min_messages = error;
drop schema public cascade; create schema public;
create table projects (key text primary key);
create table architecture_sources (project_key text not null references projects(key) on delete cascade, id bigint generated always as identity, repo bigint not null, primary key (project_key, id), unique (project_key, repo));
create table components (project_key text not null references projects(key) on delete cascade, id text not null, source_id bigint not null,
  primary key (project_key, id), foreign key (project_key, source_id) references architecture_sources(project_key, id) on delete cascade);
create table component_facts (project_key text not null references projects(key) on delete cascade, id text not null,
  made_at timestamptz, changed_at timestamptz, digest text, primary key (project_key, id));
create table log_t (n bigint generated always as identity primary key, project_key text, id text, made_at timestamptz, changed_at timestamptz, digest text, who text);
insert into projects values ('A'), ('B');
insert into architecture_sources (project_key, repo) select p, s from unnest(array['A','B']) p, generate_series(1,2) s;
insert into components select project_key, repo || '-' || c, id from architecture_sources, generate_series(1,4) c;
insert into component_facts select project_key, id, now(), now(), 'd0' from components;""")
for f in ("20270101182000_component_time_columns.sql", "20270101182001_components_hold_their_facts.sql"):
    psql("begin;\n" + (HERE / f).read_text() + "\ncommit;")
if FORM == "no-mirror":
    psql("drop trigger components_mirror_facts on components; drop trigger component_facts_mirror on component_facts;")
if FORM == "no-drop":
    psql("drop trigger components_drop_facts on components;")
psql("""
create function note(p text, s bigint, who text) returns void language sql as $$
  insert into log_t (project_key, id, made_at, changed_at, digest, who)
  select project_key, id, made_at, changed_at, digest, who from components where project_key = p and source_id = s order by id $$;
create function note_old(p text, s bigint) returns void language sql as $$
  insert into log_t (project_key, id, made_at, changed_at, digest, who)
  select c.project_key, c.id, f.made_at, f.changed_at, f.digest, 'old import' from components c left join component_facts f using (project_key, id)
  where c.project_key = p and c.source_id = s order by c.id $$;
create function locked(p text, r bigint) returns bigint language plpgsql as $$ declare wanted bigint; held bigint[]; begin
  select id into wanted from architecture_sources where project_key = p and repo = r;
  select array_agg(id) into held from (select id from architecture_sources where project_key = p order by id for update) l;
  return case when wanted = any(held) then wanted end; end $$;
create function old_import(p text, r bigint, d text) returns void language plpgsql as $$ declare s bigint := locked(p, r); begin
  if s is null then return; end if;
  delete from components where project_key = p and source_id = s;
  for c in 1..4 loop insert into components (project_key, id, source_id) values (p, r || '-' || c, s); end loop;
  for c in 1..4 loop
    insert into component_facts (project_key, id, made_at, changed_at, digest) values (p, r || '-' || c, now(), now(), d)
    on conflict (project_key, id) do update set digest = excluded.digest,
      changed_at = case when component_facts.digest is null then component_facts.changed_at else excluded.changed_at end
    where component_facts.digest is distinct from excluded.digest;
  end loop;
  delete from component_facts f where f.project_key = p
    and not exists (select 1 from components c where c.project_key = f.project_key and c.id = f.id);
  perform note_old(p, s); end $$;
create function new_import(p text, r bigint, d text) returns void language plpgsql as $$ declare s bigint := locked(p, r); begin
  if s is null then return; end if;
  delete from components where project_key = p and source_id = s and id <> all(array[r || '-1', r || '-2', r || '-3', r || '-4']);
  for c in 1..4 loop
    insert into components as held (project_key, id, source_id, made_at, changed_at, digest) values (p, r || '-' || c, s, now(), now(), d)
    on conflict (project_key, id) do update set source_id = excluded.source_id, digest = excluded.digest,
      changed_at = case when held.digest is null or held.digest = excluded.digest then held.changed_at else excluded.changed_at end;
  end loop;
  perform note(p, s, 'new import'); end $$;
create function remove_source(p text, s bigint, build text) returns void language plpgsql as $$ begin
  perform 1 from architecture_sources where project_key = p and repo = s for update;
  if not found then return; end if;
  delete from architecture_sources where project_key = p and repo = s;
  if build = 'old' then
    delete from component_facts f where f.project_key = p
      and not exists (select 1 from components c where c.project_key = f.project_key and c.id = f.id);
  end if;
  insert into log_t (project_key, id, who) select p, s || '-' || c, build || ' removal' from generate_series(1,4) c; end $$;
create function add_source(p text, s bigint) returns void language sql as $$
  insert into architecture_sources (project_key, repo) values (p, s) on conflict (project_key, repo) do nothing $$;""")
d = pathlib.Path(tempfile.mkdtemp()); head = "\\set s random(1, 2)\n\\set d random(1, 3)\n\\set q random(1, 2)\n"
P = "(array['A','B'])[:q]"
scripts = {"oi": (8, f"select old_import({P}, :s, 'd' || :d);"), "ni": (8, f"select new_import({P}, :s, 'd' || :d);"),
  "or": (1, f"select remove_source({P}, :s, 'old');"), "nr": (1, f"select remove_source({P}, :s, 'new');"), "ad": (4, f"select add_source({P}, :s);")}
args = []
for n, (w, sql) in scripts.items():
    (d / n).write_text(head + sql + "\n"); args += ["-f", f"{d / n}@{w}"]
step("pgbench"); r = subprocess.run(["pgbench", "-n", "-c", "12", "-j", "2", "-T", SECS, "--max-tries=1", "--failures-detailed", *args, DSN], capture_output=True, text=True)
out = r.stdout + r.stderr; step("pgbench ended " + str(r.returncode)); (HERE / f"pgbench-{FORM}.txt").write_text(out)
g = lambda p: (re.search(p, out) or [0, "?"])[1]
print(FORM, "| transactions", g(r"number of transactions actually processed: (\d+)"), "| deadlocks", g(r"deadlock failures: (\d+)"), "| other errors", len(re.findall(r"ERROR", out)), "| slowest not measured")
print(psql("""
with last as (select distinct on (project_key, id) * from log_t order by project_key, id, n desc)
select 'logged writes ' || (select count(*) from log_t)
  || ' | components that differ from facts ' || (select count(*) from components c full join component_facts f using (project_key, id) where c.id is not null and (c.made_at, c.changed_at, c.digest) is distinct from (f.made_at, f.changed_at, f.digest))
  || ' | facts of no component ' || (select count(*) from component_facts f where not exists (select from components c where c.project_key = f.project_key and c.id = f.id))
  || ' | last write lost ' || (select count(*) from last l left join components c using (project_key, id) where (l.made_at, l.changed_at, l.digest) is distinct from (c.made_at, c.changed_at, c.digest));
with w as (select *, lag(who) over k pw, lag(made_at) over k pm, lag(changed_at) over k pc, lag(digest) over k pd from log_t window k as (partition by project_key, id order by n))
select 'made_at moved without a removal ' || count(*) filter (where who like '%import' and pw like '%import' and made_at is distinct from pm)
  || ' | changed_at moved with the same digest ' || count(*) filter (where who like '%import' and pw like '%import' and digest = pd and changed_at is distinct from pc)
  || ' | changed_at kept with another digest ' || count(*) filter (where who like '%import' and pw like '%import' and digest <> pd and changed_at = pc)
  || ' | old times after a removal ' || count(*) filter (where who like '%import' and pw like '%removal' and exists (select from log_t l where l.project_key = w.project_key and l.id = w.id and l.n < w.n and l.made_at = w.made_at)) from w"""))
if FORM == "built":
    psql("select add_source('A', 1); select new_import('A', 1, 'd1');")
    print("a change of a project's key:", psql("update projects set key = 'C' where key = 'A';", ok=False).split("\n")[0])
    print("a change of a component's project key:", psql("begin; update components set project_key = 'B' where project_key = 'A' and id = '1-1'; rollback;", ok=False).split("\n")[0])
