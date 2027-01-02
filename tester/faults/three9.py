"""Merge notes (old) into tags (new), parent boxes, by store/README.md "Merging two tables", with tables that
have what the two small tables of merge_strict.py lack: a trigger of old that fills a column only before insert,
a foreign key with no action, and rows of new whose kind is null.
Switches (env NO, comma separated) take one repair out: fill, fkey, null, default, value, first, again. FK: the actions of both foreign keys.
STEP4=text: the trigger of step 4 updates first only for an update, as the step says; else for an insert too."""
import os, random, re, sys, threading, time
import psycopg
from psycopg import errors as E
DB = os.environ.get('DBNAME', 't2_three')
DSN = re.sub(r'/[^/?]+(\?|$)', rf'/{DB}\1', os.environ['LEGION_TEST_PG_DSN'], count=1)
NO = set(filter(None, os.environ.get('NO', '').split(','))); FK = os.environ.get('FK', ''); RACE = float(os.environ.get('RACE', '4'))
DEF = "language plpgsql security definer set search_path = pg_catalog, public, pg_temp"
bad = []
def say(ok, text):
    print(('ok    ' if ok else 'WRONG ') + text, flush=True)
    if not ok: bad.append(text)
def conn(auto=True): return psycopg.connect(DSN, autocommit=auto)
def run(sql):
    with conn(False) as c: c.execute(sql)
ISNT = '<>' if 'null' in NO else 'is distinct from'
KIND4 = f"if (case when tg_op = 'DELETE' then old.kind else new.kind end) {ISNT} 'note' then return null; end if;"
VALS = 'label, hits, written_version, state, seal'
FIRST = '' if 'first' in NO else 'a_'
UPD = "tg_op = 'UPDATE'" if os.environ.get('STEP4') == 'text' else 'true'
START = f"""
create table boxes (id text primary key, version int not null);
create table notes (box text not null references boxes {FK}, name text not null, label text not null, hits int not null default 0, written_version int, state text default 'open', seal text, primary key (box, name));
create table tags (id bigserial primary key, box text not null references boxes {FK}, kind text, name text not null, label text not null, hits int not null default 0, written_version int, state text{'' if 'default' in NO else " default 'open'"}, seal text, unique (box, kind, name));
create function fill_version() returns trigger language plpgsql as $$ begin
  if new.written_version is null then select version into new.written_version from boxes where id = new.box; end if; return new; end $$;
create trigger fill_version before insert on notes for each row execute function fill_version();
create function seal_note() returns trigger language plpgsql as $$ begin update notes set seal = 'sealed ' || new.label where (box, name) = (new.box, new.name); return null; end $$;
create trigger k_seal after insert on notes for each row execute function seal_note();
insert into boxes values ('k', 3), ('churn', 4); insert into notes (box, name, label) values ('k', 'n', 'before');
"""
R1 = f"""
lock table notes, tags, boxes in share row exclusive mode nowait;
insert into tags (box, kind, name, {VALS}) select box, 'note', name, {VALS} from notes;
do $$ begin if exists (select from notes o full join (select * from tags where kind = 'note') n on (n.box, n.name) = (o.box, o.name)
  where (o.label, o.hits, o.written_version, o.state, o.seal) is distinct from (n.label, n.hits, n.written_version, n.state, n.seal)) then raise exception 'the tables differ'; end if; end $$;
create function notes_to_tags() returns trigger {DEF} as $$ begin
  if current_setting('merge.making', true) = 'on' then return null; end if;
  if tg_op = 'DELETE' then delete from tags where (box, kind, name) = (old.box, 'note', old.name); return null; end if;
  if exists (select from tags where (box, kind, name) = (new.box, 'note', new.name) and ({VALS}) is not distinct from (new.label, new.hits, new.written_version, new.state, new.seal)) then return null; end if;
  if {UPD} then update tags set ({VALS}) = row(new.label, new.hits, new.written_version, new.state, new.seal) where (box, kind, name) = (new.box, 'note', new.name); if found then return null; end if; end if;
  insert into tags (box, kind, name, {VALS}) values (new.box, 'note', new.name, new.label, new.hits, new.written_version, new.state, new.seal)
    on conflict (box, kind, name) do update set ({VALS}) = row(excluded.label, excluded.hits, excluded.written_version, excluded.state, excluded.seal); return null; end $$;
create trigger {FIRST}notes_to_tags after insert or update of {VALS} or delete on notes for each row execute function notes_to_tags();
create function tags_to_notes() returns trigger {DEF} as $$ begin
  {KIND4}
  if tg_op = 'DELETE' then delete from notes where (box, name) = (old.box, old.name); return null; end if;
  if exists (select from notes where (box, name) = (new.box, new.name) and ({VALS}) is not distinct from (new.label, new.hits, new.written_version, new.state, new.seal)) then return null; end if;
  if {UPD} then update notes set ({VALS}) = row(new.label, new.hits, new.written_version, new.state, new.seal) where (box, name) = (new.box, new.name); if found then return null; end if; end if;
  insert into notes (box, name, {VALS}) values (new.box, new.name, new.label, new.hits, new.written_version, new.state, new.seal)
    on conflict (box, name) do update set ({VALS}) = row(excluded.label, excluded.hits, excluded.written_version, excluded.state, excluded.seal); return null; end $$;
create trigger {FIRST}tags_to_notes after insert or update of {VALS} or delete on tags for each row execute function tags_to_notes();
create function tags_note_first() returns trigger {DEF} as $$ declare made notes; begin
  perform set_config('merge.making', 'on', true);
  for i in 1..100 loop
    perform from notes where (box, name) = (new.box, new.name) for update;
    exit when found;
    insert into notes (box, name, {VALS}) values (new.box, new.name, new.label, new.hits, new.written_version, new.state, new.seal) on conflict (box, name) do nothing{' returning * into made' if 'again' in NO else ''};
    {'exit when found;' if 'fill' in NO else 'if found then ' + ('' if 'again' in NO else 'select * into made from notes where (box, name) = (new.box, new.name); ') + 'new.written_version := made.written_version; new.seal := made.seal; exit; end if;'}
    if i = 100 then raise exception 'the row %/% comes and goes', new.box, new.name; end if;
  end loop;
  perform set_config('merge.making', 'off', true); return new; end $$;
create trigger tags_note_first before insert on tags for each row when (new.kind = 'note') execute function tags_note_first();
create function note_exists(b text, n text) returns boolean {DEF} as $$ begin
  for i in 1..100 loop
    perform from notes where (box, name) = (b, n) for update;
    if found then return true; end if;
    perform from tags where (box, kind, name) = (b, 'note', n);
    if not found then return false; end if;
  end loop;
  raise exception 'the two tables differ at %/%', b, n; end $$;
create function boxes_notes_first() returns trigger {DEF} as $$ begin
  perform from notes where box = old.id order by name for update;
  if tg_op = 'UPDATE' then return new; end if;
  return old; end $$;
create trigger boxes_notes_first before delete or update of id on boxes for each row execute function boxes_notes_first();
"""
FKEY = "lock table boxes, notes in access exclusive mode nowait; alter table notes drop constraint notes_box_fkey;"
R2 = f"""
lock table notes, tags, boxes in access exclusive mode nowait;
{'' if 'fkey' in NO else 'alter table notes drop constraint if exists notes_box_fkey;'}
do $$ begin if exists (select from notes o full join (select * from tags where kind = 'note') n on (n.box, n.name) = (o.box, o.name)
  where (o.label, o.hits, o.written_version, o.state, o.seal) is distinct from (n.label, n.hits, n.written_version, n.state, n.seal)) then raise exception 'the tables differ'; end if; end $$;
create or replace function note_exists(b text, n text) returns boolean {DEF} as $$ begin return true; end $$;
drop trigger {FIRST}notes_to_tags on notes; drop trigger {FIRST}tags_to_notes on tags; drop trigger tags_note_first on tags;
drop trigger fill_version on notes; create trigger fill_version before insert on tags for each row when (new.kind = 'note') execute function fill_version();
drop trigger k_seal on notes; create function seal_tag() returns trigger language plpgsql as $$ begin update tags set seal = 'sealed ' || new.label where id = new.id; return null; end $$;
create trigger k_seal after insert on tags for each row when (new.kind = 'note') execute function seal_tag();
create function notes_refuse() returns trigger {DEF} as $$ begin raise exception 'notes takes no writes'; end $$;
create trigger notes_refuse before insert or update of {VALS} on notes for each statement execute function notes_refuse();
create trigger notes_refuse_delete before delete {'or update of box ' if 'cascade' in FK.split('update')[-1] and 'update' in FK else ''}on notes for each statement when (pg_trigger_depth() = 0) execute function notes_refuse();
"""
R3A = f"create or replace function boxes_notes_first() returns trigger {DEF} as $$ begin if tg_op = 'UPDATE' then return new; end if; return old; end $$;"
R3 = "lock table boxes, notes in access exclusive mode nowait; drop table notes; drop function note_exists(text, text);"
class Build:
    def __init__(s, name, table, asks): s.name, s.table, s.asks = name, table, asks; s.new = table == 'tags'; s.w = " and kind = 'note'" if s.new else ''; s.k = '(box, kind, name)' if s.new else '(box, name)'
    def ask(s, c, b, n): return c.execute('select note_exists(%s, %s)', (b, n)).fetchone()[0] if s.asks else True
    def lock(s, c, b, n):
        if not s.ask(c, b, n): return False
        if s.new: c.execute(f'select from {s.table} where (box, name) = (%s, %s){s.w} for update', (b, n))
        return True
    def read(s, c, b, n): return c.execute(f'select label, hits, coalesce(written_version::text, {chr(39)*2}) || coalesce(state, {chr(39)}-{chr(39)}) || {chr(39)} {chr(39)} || coalesce(seal, {chr(39)}no seal{chr(39)}) from {s.table} where (box, name) = (%s, %s){s.w}', (b, n)).fetchone()
    def put(s, c, b, n, label, to):
        c.execute(f"insert into {s.table} (box, {'kind, ' if s.new else ''}name, label, hits) values (%s, {chr(39)+'note'+chr(39)+', ' if s.new else ''}%s, %s, 1) on conflict {s.k} do update set {to}", (b, n, label))
    def save(s, c, b, n, label): s.lock(c, b, n); s.put(c, b, n, label, 'label = excluded.label')
    def full(s, c, b, n, label):
        """A save that names every value in its do update. The guide: it gives the filled column its value. Build 0 leaves that to the trigger of old."""
        s.lock(c, b, n); own = s.new and 'value' not in NO
        c.execute(f"insert into {s.table} (box, {'kind, ' if s.new else ''}name, label, hits{', written_version' if own else ''}) select id, {chr(39)+'note'+chr(39)+', ' if s.new else ''}%s, %s, 5{', version' if own else ''} from boxes where id = %s on conflict {s.k} do update set label = excluded.label, hits = excluded.hits, written_version = excluded.written_version", (n, label, b))
    def bump(s, c, b, n): s.lock(c, b, n); s.put(c, b, n, 'c', f'hits = {s.table}.hits + 1')
    def remove(s, c, b, n):
        if s.lock(c, b, n): c.execute(f'delete from {s.table} where (box, name) = (%s, %s){s.w}', (b, n))
    def again(s, c, b, n, label):
        if c.execute('select 1 from boxes where id = %s for key share', (b,)).fetchone(): s.remove(c, b, n); s.save(c, b, n, label)
    def clear(s, c, b):
        """What the program does before it deletes a parent whose foreign key has no action: the children go first, in the order of their names."""
        if not c.execute('select 1 from boxes where id = %s for update', (b,)).fetchone(): return
        for (n,) in c.execute(f'select name from {s.table} where box = %s{s.w} order by name', (b,)).fetchall(): s.remove(c, b, n)
        c.execute("delete from tags where box = %s and kind is distinct from 'note'", (b,))
OLD, B1, B2, B3 = Build('build 0', 'notes', False), Build('build 1', 'tags', True), Build('build 2', 'tags', False), Build('build 3', 'tags', False)
def differ(c): return c.execute("select count(*) from notes o full join (select * from tags where kind = 'note') n on (n.box, n.name) = (o.box, o.name) where (o.label, o.hits, o.written_version, o.state, o.seal) is distinct from (n.label, n.hits, n.written_version, n.state, n.seal)").fetchone()[0]
def serial(release, builds, both):
    with conn() as c:
        for w, other in (builds, builds[::-1]):
            b = f'{release} {w.name}'
            def see(what, want):
                got = {r.name: r.read(c, b, 'n') for r in builds}; same = not both or differ(c) == 0
                say(all(v == want for v in got.values()) and same, f'{release}: {w.name} {what}: wanted {want}, {got}' + ('' if same else ', TABLES DIFFER'))
            def do(what, f, *a):
                try:
                    with c.transaction(): f(c, *a)
                    return True
                except psycopg.Error as e: say(False, f'{release}: {w.name} {what}: {type(e).__name__}: {str(e).splitlines()[0]}')
            c.execute('insert into boxes values (%s, 7)', (b,)); c.execute("insert into tags (box, kind, name, label) values (%s, 'mark', 'n', 'mk'), (%s, null, 'n', 'no kind')", (b, b))
            if both: n = c.execute('select count(*) from notes where box = %s', (b,)).fetchone()[0]; say(n == 0, f'{release}: {w.name} adds a mark and a row with no kind: {n} rows of old')
            do('saves', w.save, b, 'n', 'one'); see('saves an item with no row', ('one', 1, '7open sealed one'))
            c.execute('update boxes set version = 8 where id = %s', (b,))
            do('saves', w.save, b, 'n', 'two'); see('saves it again, the parent is at 8 by now', ('two', 1, '7open sealed one'))
            do('adds one', w.bump, b, 'n'); see('adds one', ('two', 2, '7open sealed one'))
            do('saves', other.save, b, 'n', 'three'); see(f'then {other.name} saves it', ('three', 2, '7open sealed one'))
            do('saves every value', w.full, b, 'n', 'full'); see('saves every value, the parent is at 8', ('full', 5, '8open sealed one')); do('saves', w.save, b, 'n', 'three'); c.execute(f"update {w.table} set hits = 2, written_version = 7 where box = %s{w.w}", (b,))
            do('deletes a null kind', lambda c: c.execute("delete from tags where box = %s and kind is null", (b,))); see('deletes the row of the same name whose kind is null', ('three', 2, '7open sealed one'))
            do('deletes a mark', lambda c: c.execute("delete from tags where box = %s and kind = 'mark'", (b,))); see('deletes the mark of the same name', ('three', 2, '7open sealed one'))
            do('deletes and inserts', w.again, b, 'n', 'four'); see('deletes and inserts in one transaction', ('four', 1, '8open sealed four'))
            def key(c): w.clear(c, b); c.execute('update boxes set id = %s where id = %s', (b + '!', b)); c.execute('update boxes set id = %s where id = %s', (b, b + '!'))
            if do('deletes the item, then changes the key of the parent', key): say(True, f'{release}: {w.name} deletes the item, then changes the key of the parent')
            do('saves', w.save, b, 'n', 'five')
            if 'update cascade' in FK:
                c.execute("update boxes set id = %s where id = %s", (b + '~', b)); k = b + '~'
                got = {r.name: r.read(c, k, 'n') for r in builds}; stale = {r.name: r.read(c, b, 'n') for r in builds}
                say(all(v and v[0] == 'five' for v in got.values()) and not any(stale.values()) and (not both or differ(c) == 0), f'{release}: the key of the parent changes under an item: by the new key {got}, by the old key {stale}')
                do('adds one under the new key', other.bump, k, 'n'); got = {r.name: r.read(c, k, 'n') for r in builds}
                say(all(v and v[:2] == ('five', 2) for v in got.values()), f'{release}: then {other.name} adds one: {got}')
                c.execute("update boxes set id = %s where id = %s", (b, k))
            if 'delete cascade' in FK:
                c.execute('insert into boxes values (%s, 7)', (b + '^',)); do('saves', w.save, b + '^', 'n', 'gone'); do('deletes the parent with its item', lambda c: c.execute('delete from boxes where id = %s', (b + '^',)))
                left = {r.name: r.read(c, b + '^', 'n') for r in builds}; say(not any(left.values()), f'{release}: the parent goes with its item: left {left}')
            def go(c): w.clear(c, b); c.execute('delete from boxes where id = %s', (b,))
            if do('deletes the item, then the parent', go): say(c.execute('select count(*) from boxes where id = %s', (b,)).fetchone()[0] == 0, f'{release}: {w.name} deletes the item, then the parent')
def standing(make):
    """Items that the first release made, and whose parent goes, or gets another key, in the second."""
    with conn() as c:
        for w in (B1, B2):
            for what in ('the parent', 'the key of the parent', 'the parent with its items'):
                b = f'{what} {w.name}'
                if make: c.execute('insert into boxes values (%s, 7)', (b,)); B1.save(c, b, 'n', 'of release 1'); continue
                def go(c):
                    if what == 'the parent with its items':
                        try:
                            with c.transaction(): c.execute('delete from boxes where id = %s', (b,))
                            n = c.execute('select count(*) from tags where box = %s', (b,)).fetchone()[0]; say('cascade' in FK and n == 0, f'R2: {w.name} deletes the parent of an item of release 1 with it: {n} rows left in new')
                        except E.IntegrityError as e: say('cascade' not in FK and '"tags"' in str(e), f'R2: {w.name} deletes the parent of an item of release 1: refused, {str(e).splitlines()[0]}')
                        return
                    w.clear(c, b); c.execute('delete from boxes where id = %s' if what == 'the parent' else "update boxes set id = id || '!' where id = %s", (b,))
                try:
                    with c.transaction(): go(c)
                    say(True, f'R2: {w.name} deletes an item of release 1, then {what}')
                except psycopg.Error as e: say(False, f'R2: {w.name} deletes an item of release 1, then {what}: {str(e).splitlines()[0]}')
def race(release, builds, both):
    if RACE <= 0 or os.environ.get('ONLY', release) != release: return
    with conn() as c: c.execute("insert into boxes values ('churn', 4) on conflict do nothing"); before = (builds[-1].read(c, 'k', release) or (0, 0))[1]
    done, late, added, errs, lock, end = [0], [0], [0], {}, threading.Lock(), time.time() + RACE
    def work(i):
        w, rnd = builds[i % 2], random.Random(i)
        with conn() as c:
            while time.time() < end:
                op, n = rnd.choice(['bump'] * 3 + ['save', 'save', 'remove', 'again', 'parent']), f'c{rnd.randrange(3)}'
                try:
                    with c.transaction():
                        if op == 'bump': w.bump(c, 'k', release)
                        elif op == 'parent':
                            if c.execute("select 1 from boxes where id = 'churn' for update").fetchone(): w.clear(c, 'churn'); c.execute("delete from boxes where id = 'churn'")
                        elif op == 'remove': w.remove(c, 'churn', n)
                        else: getattr(w, op)(c, 'churn', n, f'{i}')
                    if op == 'parent': c.execute("insert into boxes values ('churn', 4) on conflict do nothing")
                    with lock: done[0] += 1; added[0] += op == 'bump'
                except E.ForeignKeyViolation:
                    with lock: late[0] += 1
                except psycopg.Error as e:
                    if os.environ.get('WHY'): print('   WHY', w.name, op, n, '|', (e.diag.message_detail or '').replace('\n', ' ; ')[:330], '|', (e.diag.context or '').replace('\n', ' < ')[:420], flush=True)
                    with lock: k = (w.name, op, type(e).__name__); errs[k] = errs.get(k, 0) + 1
    ts = [threading.Thread(target=work, args=(i,)) for i in range(8)]; [t.start() for t in ts]; [t.join() for t in ts]
    with conn() as c:
        now = builds[-1].read(c, 'k', release); empty = c.execute("select count(*) from tags where kind = 'note' and written_version is null").fetchone()[0]; d = differ(c) if both else 0
    say(not errs and now[1] == before + added[0] and not empty and not d, f'{release}: race of 8 connections, {RACE:g} s: {done[0]} writes, {late[0]} that met a parent coming or going, errors {errs or "none"}, {before + added[0] - now[1]} of {added[0]} added ones lost, {empty} rows with no version, {d} rows differ')
def refused():
    with conn() as c:
        for what, f in {'saves': lambda: OLD.save(c, 'k', 'n', 'z'), 'deletes': lambda: OLD.remove(c, 'k', 'n')}.items():
            try: f(); say(False, f'R2: a process of build 0 {what}: taken in silence')
            except psycopg.Error as e: say('takes no writes' in str(e), f'R2: a process of build 0 {what}: {str(e).splitlines()[0]}')
with psycopg.connect(os.environ['LEGION_TEST_PG_DSN'], autocommit=True) as a: a.execute(f'drop database if exists {DB} with (force)'); a.execute(f'create database {DB}')
print('## taken out:', ', '.join(sorted(NO)) or 'nothing', '| foreign keys:', FK or 'no action', '| step 4 updates first:', UPD)
try:
    run(START)
    if os.environ.get('BASE'): race('no merge', (OLD, OLD), False); raise SystemExit
    run(R1); serial('R1', (OLD, B1), True); race('R1', (OLD, B1), True)
    if os.environ.get('LATE'):
        run(FKEY)
        with conn() as c:
            c.execute("insert into boxes values ('late', 7)"); B1.save(c, 'late', 'n', 'five')
            if os.environ['LATE'] == 'change':
                c.execute("update boxes set id = 'late~' where id = 'late'"); say((B1.read(c, 'late~', 'n') or ('',))[0] == 'five', f"only build 1 runs, old's key is gone, the parent's key changes: {B1.read(c, 'late~', 'n')}")
                B1.bump(c, 'late~', 'n'); say((B1.read(c, 'late~', 'n') or ('',))[:2] == ('five', 2), f"then build 1 adds one: {B1.read(c, 'late~', 'n')}"); print('   tables differ in', differ(c), 'rows')
    standing(True); run(R2); standing(False); serial('R2', (B1, B2), False); race('R2', (B1, B2), False); refused()
    run(R3A)
    if os.environ.get('THIRD'): run(FKEY); serial('R3 before old goes, without the key', (B2, B3), False); race('R3 before old goes, without the key', (B2, B3), False)
    run(R3); serial('R3', (B2, B3), False); race('R3', (B2, B3), False)
    run('drop trigger boxes_notes_first on boxes; drop function boxes_notes_first();')
except psycopg.Error as e: say(False, f'a migration fails: {type(e).__name__}: {str(e).splitlines()[0]}')
with psycopg.connect(os.environ['LEGION_TEST_PG_DSN'], autocommit=True) as a: a.execute(f'drop database if exists {DB} with (force)')
print('## wrong:', len(bad)); sys.exit(1 if bad else 0)
