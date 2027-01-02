"""Merge box_notes (old) into tags (new), parent boxes, by store/README.md "Merging two tables"."""
import os, random, re, sys, threading, time
import psycopg
DSN = re.sub(r'/[^/?]+(\?|$)', r'/t2_strict2\1', os.environ['LEGION_TEST_PG_DSN'], count=1)
RACE = float(os.environ.get('RACE', '5')); PLAIN = os.environ.get('PLAIN') == '1'
SKIP = set(os.environ.get('SKIP', '').split(','))
DEF = "language plpgsql security definer set search_path = pg_catalog, public, pg_temp"
bad = []
def say(ok, text):
    print(('ok    ' if ok else 'WRONG ') + text, flush=True)
    if not ok: bad.append(text)
def conn(auto=True): return psycopg.connect(DSN, autocommit=auto)
def run(sql):
    with conn(False) as c: c.execute(sql)
START = """
drop schema public cascade; create schema public;
create table boxes (id text primary key, project text not null);
create table box_notes (box text not null references boxes on delete cascade on update cascade, name text not null, project text not null,
  label text not null, hits int not null, primary key (box, name));
create table tags (id bigserial primary key, box text not null references boxes on delete cascade on update cascade, kind text not null, name text not null,
  project text not null, label text not null, hits int not null, unique (box, kind, name));
create table stamps (id bigserial primary key, box text not null, name text not null,
  constraint stamps_note foreign key (box, name) references box_notes on delete cascade on update cascade);
create function move_box() returns trigger language plpgsql as $$ begin
  update box_notes set project = new.project where box = new.id; update tags set project = new.project where box = new.id; return null; end $$;
create trigger move_box after update of project on boxes for each row execute function move_box();
-- STAMP
create function box_hits(b text) returns bigint language plpgsql as $$ begin return (select sum(hits) from box_notes where box = b); end $$;
create function clear_notes(b text, n text) returns void language sql as $$ delete from box_notes where box = b and name = n $$;
create view note_list as select box, name, hits from box_notes;
create table note_log (box text, name text);
create function keep_log() returns trigger language plpgsql as $$ begin insert into note_log values (new.box, new.name); return null; end $$;
create trigger keep_log after insert on box_notes for each row execute function keep_log();
-- BTRIG
create function add_note(b text, n text) returns void language sql as $$ insert into box_notes (box, name, project, label, hits) select id, n, project, 'fn', 1 from boxes where id = b on conflict (box, name) do update set label = excluded.label $$;
insert into boxes select b, 'P' from unnest(array['a', 'k', 'churn']) b;
insert into box_notes values ('a', 'same', 'P', 'x', 1), ('a', 'differs', 'P', 'of old', 2), ('a', 'only old', 'P', 'o', 3), ('k', 'c1', 'P', 'c', 0), ('k', 'c2', 'P', 'c', 0);
insert into tags (box, kind, name, project, label, hits) values ('a', 'note', 'same', 'P', 'x', 1), ('a', 'note', 'differs', 'P', 'of new', 9), ('a', 'note', 'only new', 'P', 'n', 4),
  ('a', 'mark', 'same', 'P', 'm', 7), ('a', 'mark', 'no note', 'P', 'm', 8), ('k', 'mark', 'c1', 'P', 'm', 0);
"""
if os.environ.get('BTRIG'): START = START.replace('-- BTRIG', "create function tidy() returns trigger language plpgsql as $$ begin new.label := replace(new.label, '~', ''); return new; end $$; create trigger tidy before insert or update of label on box_notes for each row execute function tidy();")
if os.environ.get('STAMP'):
    START = START.replace('-- STAMP', '''create function stamp() returns trigger language plpgsql as $$ begin
  perform from boxes where id = new.box for key share; select project into new.project from boxes where id = new.box; return new; end $$;
create trigger zz_stamp before insert or update of box, project on box_notes for each row execute function stamp();
create trigger zz_stamp before insert or update of box, project on tags for each row execute function stamp();''').replace('language plpgsql as $$ begin\n  update box_notes set project', 'language plpgsql as $$ begin perform from boxes where id = new.id for update;\n  perform from box_notes where box = new.id order by name for update;\n  update box_notes set project')
if os.environ.get('NEWFIRST'):
    parts = START.split('create table ')
    i = next(k for k, p in enumerate(parts) if p.startswith('box_notes')); parts[i], parts[i + 1] = parts[i + 1], parts[i]; START = 'create table '.join(parts)
COMPARE = """do $$ begin if exists (select from box_notes o full join (select * from tags where kind = 'note') n on (n.box, n.name) = (o.box, o.name)
  where o.box is null or n.box is null or (o.label, o.hits) is distinct from (n.label, n.hits)) then raise exception 'the tables differ'; end if; end $$;"""
KIND4 = "if (case when tg_op = 'DELETE' then old.kind else new.kind end) is distinct from 'note' then return null; end if;"
STEP5 = f"""create trigger tags_note_first before insert on tags for each row {'' if 'kind5' in SKIP else "when (new.kind = 'note')"} execute function tags_note_first();"""
UPD4B = "if tg_op = 'UPDATE' then update box_notes set label = new.label, hits = new.hits where (box, name) = (new.box, new.name); if found then return null; end if; end if;" if os.environ.get('UPD4') else ''
UPD4 = "if tg_op = 'UPDATE' then update tags set label = new.label, hits = new.hits where (box, kind, name) = (new.box, 'note', new.name); if found then return null; end if; end if;" if os.environ.get('UPD4') else ''
STEP7 = """create trigger boxes_notes_first before delete or update of id on boxes for each row execute function boxes_notes_first();"""
RULE = os.environ.get("RULE", "old")
R1 = f"""
lock table box_notes, tags, boxes in share row exclusive mode nowait;
-- Where both have an item, old decides: every build so far reads and writes old.
insert into tags (box, kind, name, project, label, hits) select box, 'note', name, project, label, hits from box_notes
  on conflict (box, kind, name) {'do nothing' if RULE == 'new' else 'do update set label = excluded.label, hits = excluded.hits'};
insert into box_notes select box, name, project, label, hits from tags where kind = 'note' on conflict {'(box, name) do update set label = excluded.label, hits = excluded.hits' if RULE == 'new' else 'do nothing'};
{COMPARE}
create function notes_to_tags() returns trigger {DEF} as $$ begin
  if current_setting('merge.making', true) = 'on' then return null; end if;
  if tg_op = 'DELETE' then delete from tags where (box, kind, name) = (old.box, 'note', old.name); return null; end if;
  if exists (select from tags where (box, kind, name, label, hits) = (new.box, 'note', new.name, new.label, new.hits)) then return null; end if;
  {UPD4}
  insert into tags (box, kind, name, project, label, hits) values (new.box, 'note', new.name, new.project, new.label, new.hits)
    on conflict (box, kind, name) do update set label = excluded.label, hits = excluded.hits; return null; end $$;
create trigger a_notes_to_tags after insert or update of label, hits or delete on box_notes for each row execute function notes_to_tags();
create function tags_to_notes() returns trigger {DEF} as $$ begin
  {'' if 'kind4' in SKIP else KIND4}
  if tg_op = 'DELETE' then delete from box_notes where (box, name) = (old.box, old.name); return null; end if;
  if exists (select from box_notes where (box, name, label, hits) = (new.box, new.name, new.label, new.hits)) then return null; end if;
  {UPD4B}
  insert into box_notes values (new.box, new.name, new.project, new.label, new.hits)
    on conflict (box, name) do update set label = excluded.label, hits = excluded.hits; return null; end $$;
create trigger a_tags_to_notes after insert or update of label, hits or delete on tags for each row execute function tags_to_notes();
create function tags_note_first() returns trigger {DEF} as $$ declare made box_notes; begin
  perform set_config('merge.making', 'on', true);
  for i in 1..100 loop
    perform from box_notes where (box, name) = (new.box, new.name) for update;
    exit when found;
    insert into box_notes values (new.box, new.name, new.project, new.label, new.hits) on conflict (box, name) do nothing;
    if found then select * into made from box_notes where (box, name) = (new.box, new.name); {'new.label := made.label;' if os.environ.get('BTRIG') else ''} exit; end if;
    if i = 100 then raise exception 'the row %/% comes and goes', new.box, new.name; end if;
  end loop;
  perform set_config('merge.making', 'off', true); return new; end $$;
{'' if 'step5' in SKIP else STEP5}
create function note_exists(b text, n text) returns boolean {DEF} as $$ begin
  for i in 1..100 loop
    perform from box_notes where (box, name) = (b, n) for update;
    if found then return true; end if;
    perform from tags where (box, name) = (b, n) {'' if 'kind6' in SKIP else "and kind = 'note'"};
    if not found then return false; end if;
  end loop;
  raise exception 'the two tables differ at %/%', b, n; end $$;
create function boxes_notes_first() returns trigger {DEF} as $$ begin
  perform from box_notes where box = old.id order by name for update;
  if tg_op = 'UPDATE' then return new; end if;
  return old; end $$;
{'' if 'step7' in SKIP else STEP7}
"""
LOG = '' if os.environ.get('LOGSTAYS') else "drop trigger keep_log on box_notes; create trigger keep_log after insert on tags for each row when (new.kind = 'note') execute function keep_log();"
if os.environ.get('BTRIG'): LOG += " drop trigger tidy on box_notes; create trigger tidy before insert or update of label on tags for each row when (new.kind = 'note') execute function tidy();"
FN = "" if os.environ.get("LITERAL") else "and kind = 'note'"
REDIRECT = os.environ.get("REDIRECT", "before")
ORDER = os.environ.get('ORDER', 'guide')
FIRSTP = 'perform from boxes where id = b for key share; if not found then return; end if; ' if os.environ.get('PARENT') else ''
def functions_at_new(ask):
    q = lambda then: f"if note_exists(b, n) then perform from tags t where t.box = b and t.name = n {FN.replace('kind', 't.kind')} for update; {then} end if;" if ask else f"perform from tags t where t.box = b and t.name = n {FN.replace('kind', 't.kind')} for update; {then}"
    gone = f"delete from tags t where t.box = b and t.name = n {FN.replace('kind', 't.kind')};"
    made = "insert into tags as t (box, kind, name, project, label, hits) select id, 'note', n, project, 'fn', 1 from boxes where id = b on conflict on constraint tags_box_kind_name_key do update set label = excluded.label;"
    plain = ask and ORDER == 'plain'
    return f"""
create or replace function box_hits(b text) returns bigint language plpgsql as $$ begin return (select sum(hits) from tags where box = b {FN}); end $$;
create or replace view note_list as select box, name, hits from tags where true {FN};
drop function clear_notes(text, text); drop function add_note(text, text);
create function clear_notes(b text, n text) returns void language plpgsql as $$ begin {gone if plain else q(gone)} end $$;
create function add_note(b text, n text) returns void language plpgsql as $$ begin {FIRSTP}{'' if plain else q('')} {made} end $$;"""
MOVE_NEW = "create or replace function move_box() returns trigger language plpgsql as $$ begin perform from boxes where id = new.id for update; perform from tags where box = new.id order by kind, name for update; update tags set project = new.project where box = new.id; return null; end $$;"
BEFORE2 = functions_at_new(True) + (MOVE_NEW if os.environ.get('MOVE') == 'new' else '')
BEFORE3 = functions_at_new(False)
R2 = f"""
lock table box_notes, tags, stamps in access exclusive mode nowait;
{COMPARE}
alter table stamps drop constraint stamps_note;
alter table stamps add column kind text not null default 'note' check (kind = 'note'), add constraint stamps_tag foreign key (box, kind, name) references tags (box, kind, name) on delete cascade on update cascade;
create or replace function note_exists(b text, n text) returns boolean {DEF} as $$ begin return true; end $$;
drop trigger a_notes_to_tags on box_notes; {'' if 'oldtrigger' in SKIP else 'drop trigger a_tags_to_notes on tags;'} drop trigger {'if exists' if 'step5' in SKIP else ''} tags_note_first on tags;
create function notes_refuse() returns trigger {DEF} as $$ begin raise exception 'box_notes takes no writes'; end $$;
create trigger notes_refuse before insert or update of label, hits on box_notes for each statement execute function notes_refuse();
create trigger notes_refuse_delete before delete or update of box on box_notes
  for each statement {'' if 'when' in SKIP else 'when (pg_trigger_depth() = 0)'} execute function notes_refuse();
"""
BODY7 = """if tg_op = 'UPDATE' then return new; end if;
return old;"""
END7 = lambda body: f"create or replace function boxes_notes_first() returns trigger {DEF} as $$ begin {body} end $$;"
R3A = END7(BODY7)
R3 = f"""
lock table boxes, box_notes in access exclusive mode nowait;
{R3A if os.environ.get('ONEMIG') else ''}
drop table box_notes; drop function note_exists(text, text);
{MOVE_NEW}
"""
class Gone(Exception): pass
class Old:
    where = ''; column = ''; value = ''; key = '(box, name)'
    """The build before the merge: reads and writes old alone."""
    table, name = 'box_notes', 'build 0'
    def ask(self, c, b, n): return True
    def lock(self, c, b, n): return c.execute(f'select label, hits from {self.table} where (box, name) = (%s, %s){self.where} for update', (b, n)).fetchone()
    def read(self, c, b, n): return c.execute(f'select label, hits from {self.table} where (box, name) = (%s, %s){self.where}', (b, n)).fetchone()
    def put(self, c, b, n, label, hits, to, exists=True):
        conflict = '' if (PLAIN and not exists) else f' on conflict {self.key} do update set {to}'
        c.execute(f"insert into {self.table} (box, {self.column}name, project, label, hits) select id, {self.value}%(n)s, project, %(l)s, %(h)s from boxes where id = %(b)s{conflict}", dict(b=b, n=n, l=label, h=hits))
    def parent(self, c, b):
        if os.environ.get('PARENT') and self.name != 'build 0' and not c.execute('select 1 from boxes where id = %s for key share', (b,)).fetchone(): raise Gone()
    def update(self, c, b, n, label): c.execute(f'update {self.table} set label = %s where (box, name) = (%s, %s){self.where}', (label, b, n)) if self.name == 'build 0' else self.change(c, b, n, label)
    fair = bool(os.environ.get('STAMP'))
    def old(self): return self.fair and self.name in ('build 0', 'marks')
    def save(self, c, b, n, label):
        self.parent(c, b)
        e = self.ask(c, b, n); e and not self.old() and self.lock(c, b, n); self.put(c, b, n, label, 0, 'label = excluded.label', e)
    def bump(self, c, b, n):
        self.parent(c, b)
        e = self.ask(c, b, n); e and not self.old() and self.lock(c, b, n); self.put(c, b, n, 'c', 1, f'hits = {self.table}.hits + 1', e)
    def change(self, c, b, n, label):
        if self.old(): c.execute('select 1 from boxes where id = %s for key share', (b,))
        self.parent(c, b)
        if not self.ask(c, b, n): return
        row = self.lock(c, b, n)
        if row: self.put(c, b, n, label, row[1] + 10, 'label = excluded.label, hits = excluded.hits')
    def remove(self, c, b, n):
        if self.ask(c, b, n): self.lock(c, b, n); c.execute(f'delete from {self.table} where (box, name) = (%s, %s){self.where}', (b, n))
    def again(self, c, b, n, label):
        if os.environ.get('ASKFIRST'): self.ask(c, b, n) and self.lock(c, b, n)
        if c.execute('select 1 from boxes where id = %s for key share', (b,)).fetchone(): self.remove(c, b, n); self.save(c, b, n, label)
    def drop_box(self, c, b): return c.execute('delete from boxes where id = %s', (b,)).rowcount
    def rename(self, c, b, to): return c.execute('update boxes set id = %s where id = %s', (to, b)).rowcount
    def move(self, c, b, p): c.execute('update boxes set project = %s where id = %s', (p, b))
class First(Old):
    """The build of the first release: asks the function, then reads and writes new alone."""
    where = " and kind = 'note'"; column = 'kind, '; value = "'note', "; key = '(box, kind, name)'
    table, name = 'tags', 'build 1'
    def ask(self, c, b, n): return c.execute('select note_exists(%s, %s)', (b, n)).fetchone()[0]
class Second(Old):
    """The build of the second release, and of the third: never touches old."""
    where = " and kind = 'note'"; column = 'kind, '; value = "'note', "; key = '(box, kind, name)'
    table, name = 'tags', 'build 2'
class Mark(Old):
    """How every build writes the other kind: in new alone, with no function asked."""
    table, name = 'tags', 'marks'; where = " and kind = 'mark'"; column = 'kind, '; value = "'mark', "; key = '(box, kind, name)'
marks = Mark()
def equal(c): return c.execute("select count(*) from box_notes o full join (select * from tags where kind = 'note') n on (n.box, n.name) = (o.box, o.name) where (o.label, o.hits, o.project) is distinct from (n.label, n.hits, n.project)").fetchone()[0]
def serial(release, builds, both):
    with conn() as c:
        for w in builds:
            b = f'{release} {w.name}'
            def see(what, n, want, box=b):
                got = {r.name: r.read(c, box, n) for r in builds}; same = not both or equal(c) == 0; m = marks.read(c, box if c.execute('select 1 from boxes where id = %s', (box,)).fetchone() else b, 'n')
                if m != ('mk', 5) and 'item is gone' not in what: say(False, f'{release}: {w.name} {what}: the mark of the same name is {m}')
                say(all(v == want for v in got.values()) and same, f'{release}: {w.name} {what}: {got}' + (', both tables equal' if both and same else ', TABLES DIFFER' if both else ''))
            def do(f, *a):
                with c.transaction(): return f(c, *a)
            try:
                c.execute("insert into boxes values (%s, 'P')", (b,)); c.execute("insert into tags (box, kind, name, project, label, hits) values (%s, 'mark', 'n', 'P', 'mk', 5)", (b,)); was = None if not both else c.execute('select count(*) from box_notes where box = %s', (b,)).fetchone()[0]
                if both: say(was == 0, f'{release}: {w.name} writes a mark, and old gets no row')
                do(w.save, b, 'n', 'one'); see('saves an item with no row', 'n', ('one', 0))
                do(w.save, b, 'n', 'two'); see('saves it again', 'n', ('two', 0))
                do(w.bump, b, 'n'); see('adds one', 'n', ('two', 1))
                do(w.change, b, 'n', 'three'); see('reads, then updates', 'n', ('three', 11))
                other = [x for x in builds if x is not w][0]
                do(other.bump, b, 'n'); see(f'then {other.name} adds one', 'n', ('three', 12))
                do(w.move, b, 'Q'); got = c.execute('select project from tags where box = %s', (b,)).fetchone()[0]
                say(got == 'Q' and (not both or equal(c) == 0), f'{release}: {w.name} moves the box to another project: {got}')
                do(w.again, b, 'n', 'four'); see('deletes and inserts in one transaction', 'n', ('four', 0))
                do(w.remove, b, 'n'); see('deletes', 'n', None)
                do(marks.bump, b, 'n'); do(marks.change, b, 'n', 'mk2'); say(marks.read(c, b, 'n') == ('mk2', 16) and all(r.read(c, b, 'n') is None for r in builds), f'{release}: {w.name} changes the mark, and no note appears'); do(marks.again, b, 'n', 'mk'); c.execute("update tags set hits = 5 where (box, kind, name) = (%s, 'mark', 'n')", (b,))
                do(w.save, b, 'm', 'five'); c.execute('insert into stamps (box, name) values (%s, %s)', (b, 'm'))
                say(do(w.rename, b, b + '!') == 1, f'{release}: {w.name} changes the key of the parent'); see('and the item follows', 'm', ('five', 0), b + '!')
                n = do(w.drop_box, b + '!'); left = c.execute('select count(*) from stamps where box = %s', (b + '!',)).fetchone()[0]
                say(n == 1 and left == 0, f'{release}: {w.name} deletes the parent: {n} row, {left} stamps left'); see('and its item is gone', 'm', None, b + '!')
            except psycopg.Error as e:
                c.rollback(); say(False, f'{release}: {w.name}: {type(e).__name__}: {str(e).splitlines()[0]}')
def race(release, builds, both, functions=False):
    if RACE <= 0: return
    with conn() as c: before = {n: (builds[-1].read(c, 'k', n) or (0, 0))[1] for n in ('c1', 'c2', release)}; mark0 = marks.read(c, 'k', 'c1')[1]
    gone = [0]; doing = {}; added, errors, done, lock, end = {}, {}, [0], threading.Lock(), time.time() + RACE
    def work(i):
        w, rnd = builds[i % len(builds)], random.Random(i)
        with conn() as c:
            pid = c.info.backend_pid
            while time.time() < end:
                op = rnd.choice((['fn add', 'fn clear'] * 3 if functions else []) + ['mark bump', 'mark bump', 'mark save', 'mark remove'] + ['bump'] * 4 + ['save', 'change', 'remove', 'again', 'drop_box', 'rename', 'move', 'move', 'update', 'update', 'stamped', 'stamped']); n = rnd.choice(['x', 'y', 'z']); counter = rnd.choice(list(before))
                doing[pid] = f'{w.name} {op} {n}'
                try:
                    with c.transaction():
                        if op == 'fn add': c.execute('select add_note(%s, %s)', ('churn', n))
                        elif op == 'fn clear': c.execute('select clear_notes(%s, %s)', ('churn', n))
                        elif op == 'mark bump': marks.bump(c, 'k', 'c1')
                        elif op == 'mark save': marks.save(c, 'churn', n, 'm')
                        elif op == 'mark remove': marks.remove(c, 'churn', n)
                        elif op == 'bump': w.bump(c, 'k', counter)
                        elif op == 'remove': w.remove(c, 'churn', n)
                        elif op == 'drop_box': w.drop_box(c, 'churn')
                        elif op == 'move': w.move(c, 'churn', rnd.choice('PQ'))
                        elif op == 'rename': w.rename(c, 'churn', f'gone {release} {i} {done[0]} {rnd.random()}')
                        elif op == 'stamped': w.save(c, 'churn', n, f'{i}~'); c.execute('insert into stamps (box, name) values (%s, %s)', ('churn', n))
                        else: getattr(w, op)(c, 'churn', n, f'{i}~')
                    if op in ('drop_box', 'rename'): c.execute("insert into boxes values ('churn', 'P') on conflict do nothing")
                    with lock:
                        done[0] += 1
                        if op == 'mark bump': added['the mark c1'] = added.get('the mark c1', 0) + 1
                        if op == 'bump': added[counter] = added.get(counter, 0) + 1
                except (psycopg.errors.ForeignKeyViolation, psycopg.errors.NotNullViolation, Gone):
                    with lock: gone[0] += 1
                except psycopg.Error as e:
                    if os.environ.get('WHY'):
                        who = {p: doing.get(int(p)) for p in re.findall(r'[Pp]rocess (\d+)', e.diag.message_detail or '')}
                        print('   WHY', type(e).__name__, '| victim', pid, doing[pid], '|', who, '|', (e.diag.message_detail or '').replace('\n', ' ; '), '|', (e.diag.context or '').replace('\n', ' < ')[:700], flush=True)
                    with lock: errors[(w.name, op, type(e).__name__)] = errors.get((w.name, op, type(e).__name__), 0) + 1
    ts = [threading.Thread(target=work, args=(i,)) for i in range(8)]; [t.start() for t in ts]; [t.join() for t in ts]
    with conn() as c:
        lost = {n: before[n] + added.get(n, 0) - (builds[-1].read(c, 'k', n) or (0, 0))[1] for n in before}; lost['the mark c1'] = mark0 + added.get('the mark c1', 0) - marks.read(c, 'k', 'c1')[1]; differ = equal(c) if both else 0
    say(not errors and not any(lost.values()) and not differ, f'{release}: race of 8 connections, {RACE:g} s: {done[0]} writes done, {gone[0]} whose parent had just gone, errors {errors or "none"}, added and lost {lost}' + (f', rows that differ {differ}' if both else ''))
def live(release, w, sql, both):
    """Apply a migration while four connections of the build before it write; run it again after each refused lock."""
    if not os.environ.get('LIVE'): return run(sql)
    with conn() as c: w.save(c, 'k', 'live', 'c'); start = w.read(c, 'k', 'live')[1]
    added, errors, stop, lock, tries = [0], {}, threading.Event(), threading.Lock(), 0
    def work(i):
        rnd = random.Random(i)
        with conn() as c:
            while not stop.is_set():
                op = rnd.choice(['bump', 'save', 'remove', 'change', 'parent goes'])
                try:
                    if op == 'parent goes':
                        b = f'gone {release} {i} {rnd.random()}'; c.execute("insert into boxes values (%s, 'P')", (b,)); w.save(c, b, 'n', 'v'); w.drop_box(c, b); continue
                    with c.transaction(): w.bump(c, 'k', 'live') if op == 'bump' else getattr(w, op)(*((c, 'a', f'l{rnd.randrange(3)}') + (() if op == 'remove' else (op,))))
                    with lock: added[0] += op == 'bump'
                except psycopg.Error as e:
                    with lock: errors[(op, type(e).__name__, str(e).splitlines()[0])] = errors.get((op, type(e).__name__, str(e).splitlines()[0]), 0) + 1
                time.sleep(rnd.random() / 200)
    ts = [threading.Thread(target=work, args=(i,)) for i in range(4)]; [t.start() for t in ts]; time.sleep(1)
    while True:
        tries += 1
        try: run(sql); break
        except psycopg.errors.LockNotAvailable: time.sleep(0.02)
    time.sleep(1); stop.set(); [t.join() for t in ts]
    with conn() as c: now = w.read(c, 'k', 'live')[1]; differ = equal(c) if both else 0
    say(not errors and now == start + added[0] and not differ, f'{release}: applied at try {tries} while {w.name} wrote: errors {errors or "none"}, {added[0]} added, {start + added[0] - now} lost' + (f', rows that differ {differ}' if both else ''))
def refused(what, f):
    with conn() as c:
        before = c.execute('select count(*), sum(hits) from tags').fetchone()
        try:
            with c.transaction(): f(c)
            say(False, f'R2: a process of build 0 {what}: taken in silence')
        except psycopg.Error as e: say(c.execute('select count(*), sum(hits) from tags').fetchone() == before, f'R2: a process of build 0 {what}: refused, "{str(e).splitlines()[0]}"')
if os.environ.get('BASE'):
    run(START); run("delete from tags where kind = 'note'"); race('no merge', [Old(), Old()], False, True); sys.exit()
run(START); live('R1', Old(), R1, True)
with conn() as c: say(c.execute("select string_agg(name || '=' || label || hits, ', ' order by name) from tags where box = 'a' and kind = 'note' and name !~ '^l[0-2]$'").fetchone()[0] == ('differs=of new9' if RULE == 'new' else 'differs=of old2') + ', only new=n4, only old=o3, same=x1' and equal(c) == 0, 'R1: the migration copied both ways, and the tables are equal')
serial('R1', [Old(), First()], True); race('R1', [Old(), First()], True)
def now_():
    with conn() as c: return c.execute("select box, kind || name, label, hits from tags where name !~ '^l[0-2]$' and name <> 'live' and box not in ('churn', 'fn') order by 1, 2").fetchall()
def sums(c): return c.execute("select string_agg(id || box_hits(id), ', ' order by id) from boxes where id in ('a', 'k')").fetchone()[0]
was = None
was0 = sums(conn())
if REDIRECT == 'before': run(BEFORE2); say(sums(conn()) == was0, f'the functions at new: the sum of the notes is {was0} before, {sums(conn())} after'); race('R1 with the functions at new', [Old(), First()], True, True); kept = now_(); was = sums(conn()); live('R2', First(), R2 + LOG, False)
else: race('R1 with the functions at old', [Old(), First()], True, True); kept = now_(); was = sums(conn()); live('R2', First(), R2 + BEFORE2 + LOG, False)
if not os.environ.get('LIVE'):
    with conn() as c: say(sums(c) == was, f'R2: the function that sums the notes: {was} before, {sums(c)} after')
def functions(release):
    with conn() as c:
        First().save(c, 'k', 'log ' + release, 'v') if release != 'R3' else Second().save(c, 'k', 'log ' + release, 'v'); v = c.execute("select count(*) from note_list where box = 'k' and name = %s", ('log ' + release,)).fetchone()[0]; say(v == 1, f'{release}: the view shows the new note {v} time(s)'); n = c.execute("select count(*) from note_log where name = %s", ('log ' + release,)).fetchone()[0]; say(n == 1, f'{release}: the other trigger of old keeps its record of a new note: {n} rows')
        c.execute("insert into boxes values ('fn', 'P') on conflict do nothing"); c.execute("insert into tags (box, kind, name, project, label, hits) values ('fn', 'mark', 'n', 'P', 'mk', 7) on conflict do nothing")
        c.execute("select add_note('fn', 'n')"); r = (Second().read(c, 'fn', 'n'), marks.read(c, 'fn', 'n'), c.execute("select box_hits('fn')").fetchone()[0]); say(r == (('fn', 1), ('mk', 7), 1), f'{release}: a function adds a note beside a mark of that name: note, mark, sum {r}')
        c.execute("select clear_notes('fn', 'n')"); r = (Second().read(c, 'fn', 'n'), marks.read(c, 'fn', 'n')); say(r == (None, ('mk', 7)), f'{release}: a function clears the notes: note, mark {r}')
with conn() as c: say(c.execute("select box, kind || name, label, hits from tags where name !~ '^l[0-2]$' and name <> 'live' and box not in ('churn', 'fn') order by 1, 2").fetchall() == kept, f'R2: each of the {len(kept)} items has its value after the migration')
functions('R2')
if os.environ.get('STOP') == 'R1': sys.exit()
serial('R2', [First(), Second()], False)
with conn() as c: c.execute("insert into boxes values ('late', 'P')"); Second().save(c, 'late', 'new only', 'v'); c.execute("insert into box_notes values ('late', 'x', 'P', 'x', 1)") if False else None
o = Old()
for what, f in {'saves an item with a row': lambda c: o.save(c, 'a', 'same', 'z'), 'saves an item that only new has': lambda c: o.save(c, 'late', 'new only', 'z'),
  'updates a row of old': lambda c: c.execute("update box_notes set hits = 5 where (box, name) = ('a', 'same')"), 'updates a row that only new has': lambda c: c.execute("update box_notes set hits = 5 where (box, name) = ('late', 'new only')"),
  'deletes a row of old': lambda c: c.execute("delete from box_notes where (box, name) = ('a', 'same')"), 'deletes a row that only new has': lambda c: c.execute("delete from box_notes where (box, name) = ('late', 'new only')")}.items(): refused(what, f)
with conn() as c:
    try: say(o.drop_box(c, 'late') == 1, 'R2: a process of build 0 deletes a parent')
    except psycopg.Error as e: say(False, f'R2: a process of build 0 deletes a parent: {str(e).splitlines()[0]}')
race('R2', [First(), Second()], False)
with conn() as c: kept = c.execute("select box, kind || name, label, hits from tags where name !~ '^l[0-2]$' and name <> 'live' and true order by 1, 2").fetchall(); hits = c.execute("select box_hits('k')").fetchone()[0]
run(BEFORE3); None if os.environ.get('ONEMIG') else run(R3A); live('R3', Second(), R3, False)
with conn() as c: say(c.execute("select box, kind || name, label, hits from tags where name !~ '^l[0-2]$' and name <> 'live' and true order by 1, 2").fetchall() == kept and (c.execute("select box_hits('k')").fetchone()[0] == hits or bool(os.environ.get('LIVE'))), f'R3: each of the {len(kept)} items has its value after the drop, and box_hits answers')
third = Second(); third.name = 'build 3'
functions('R3'); serial('R3', [Second(), third], False); race('R3', [Second(), third], False)
if os.environ.get('DROP7'): print('## wrong:', len(bad)); sys.exit()
for what, body in {'begin end': '', 'return null': 'return null;'}.items():
    with conn(False) as c:
        c.execute(END7(body))
        try: n = c.execute("delete from boxes where id = 'a'").rowcount; print(f'control, R3 with the body "{what}": {n} rows deleted, no error')
        except psycopg.Error as e: print(f'control, R3 with the body "{what}": {str(e).splitlines()[0]}')
        c.rollback()
run('drop trigger boxes_notes_first on boxes; drop function boxes_notes_first();')
with conn() as c: say(third.drop_box(c, 'a') == 1, 'after: a later migration drops the trigger, and a delete of a parent works')
print('## wrong:', len(bad))
