"""pairs-save.py <recorded searches, not read> <out dir> db=<database> when=before|all|common|after [saves=3000] [edits=1000]: what one saved comment writes into search_text_versions, with and without an index of neighbouring words (pairs.sql).
A save goes through the table's own triggers, in a transaction of its own. Three sorts: a NEW comment, one row; an EDIT of a comment that the copy was loaded with, a new version beside which the trigger sets the end of the old one; an EDIT OF A FRESH one, a comment that this run wrote before, so its page was filled with the table's fillfactor in force.
Each sort begins right after a checkpoint and goes on without another one. So the log of the first n saves tells what n saves between two checkpoints write, whole pages included: for any number of saves an hour.
The texts are standing comments of 30 to 300 different words, the same ones each time. Every row that it writes is taken out at the end, and the old versions stand as before: 1 if not.
Also: the time of each save, how often the old row moved to another page, the time of the function alone, the size of each index, and the pairs for each different word."""
import json, os, re, statistics as S, subprocess, sys
opt = dict(x.split('=', 1) for x in sys.argv[3:]); WHEN = opt['when']; N = int(opt.get('saves', 3000)); E = int(opt.get('edits', 1000)); dsn = opt.get('dsn') or os.environ['DISPATCH_TEST_DATABASE_URL'].rsplit('/', 1)[0] + '/' + opt['db']
def stop(text): print('PROVES NOTHING:', text); sys.exit(2)
def sure(sql):
    got = subprocess.run(['psql', dsn, '-XAtq', '-F', '\t', '-v', 'ON_ERROR_STOP=1'], input=sql, capture_output=True, text=True, timeout=7000)
    if got.returncode: stop('a statement failed: ' + re.sub(r"'[^']{24,}'", "'…'", got.stderr)[:400])
    return [l.split('\t') for l in got.stdout.splitlines() if l]
sure(open(os.path.join(os.path.dirname(os.path.abspath(__file__)), 'pairs.sql')).read())  # the functions alone: they must stand before the first build too
T = 'public.search_text_versions'; wanted = {'before': set(), 'all': {'z_pairs_all'}, 'common': {'z_pairs_common'}, 'after': set()}[WHEN]; have = {r[0] for r in sure(f"select indexrelid::regclass::text from pg_index where indrelid = '{T}'::regclass")}
if {h for h in have if 'pairs' in h} != wanted: stop(f'the indexes of pairs here are {sorted(h for h in have if "pairs" in h)}, wanted {sorted(wanted)}')
print('ROOM: the table has', sure(f"select coalesce(array_to_string(reloptions, ' '), 'no options') from pg_class where oid = '{T}'::regclass")[0][0]); print('SETTINGS', sure("select string_agg(name || ' ' || setting, ', ' order by name) from pg_settings where name in ('full_page_writes', 'wal_compression', 'checkpoint_timeout', 'max_wal_size', 'autovacuum', 'shared_buffers', 'gin_pending_list_limit', 'server_version')")[0][0])
share = min(100.0, 100 * 60000 / max(1.0, float(sure(f"select reltuples from pg_class where oid = '{T}'::regclass")[0][0])))
sure(f"""create table if not exists z_places.pairs_from as select row_number() over (order by md5(v.id || 'pairs'))::int as no, v.id, v.event_seq from {T} v tablesample system ({share}) repeatable (7377) where v.kind = 'comment' and v.ended_at = 'infinity' and length(v.search) between 30 and 300 and not exists (select from {T} o where o.kind = v.kind and o.id = v.id and o.event_seq > v.event_seq);
create unique index if not exists pairs_from_no on z_places.pairs_from (no); analyze z_places.pairs_from;
drop table if exists z_places.pairs_saves; create table z_places.pairs_saves (sort text, n int, id text, event_seq int, ms float8, log pg_lsn);
create or replace procedure z_places.pairs_save(v_sort text, v_most int) language plpgsql as $$
declare r {T}; f record; began timestamptz; i int := 0; k int; begin
  select count(*) into k from z_places.pairs_from;
  while i < v_most loop
    i := i + 1; if v_sort = 'fresh' then select s.n as no, s.id, s.event_seq into f from z_places.pairs_saves s where s.sort = 'new' and s.n = i; else select * into f from z_places.pairs_from p where p.no = 1 + (i - 1) % k; end if; select * into r from {T} v where v.kind = 'comment' and v.id = f.id and v.event_seq = f.event_seq; commit;
    if v_sort = 'new' then r.id := gen_random_uuid()::text; r.event_seq := 1; else r.event_seq := r.event_seq + 1; end if;
    r.started_at := clock_timestamp(); r.ended_at := 'infinity'; r.event_id := 9000000000000 + i; began := clock_timestamp();
    insert into {T} select r.*; commit;
    insert into z_places.pairs_saves values (v_sort, i, r.id, r.event_seq, extract(epoch from clock_timestamp() - began) * 1000, pg_current_wal_insert_lsn()); commit;
  end loop; end $$;""")
k, words, size = (float(x) for x in sure(f"select count(*), avg(length(v.search)), avg(pg_column_size(v.search)) from z_places.pairs_from f join {T} v on v.kind = 'comment' and v.id = f.id and v.event_seq = f.event_seq")[0]); E = min(E, int(k))
if k < 200: stop(f'only {k:.0f} comments to save')
pairs = sure(f"select avg(cardinality(z_places.word_pairs(v.search, v.kind))) from z_places.pairs_from f join {T} v on v.kind = 'comment' and v.id = f.id and v.event_seq = f.event_seq where f.no <= 1000")[0][0]
print(f'COMMENTS to save: {k:.0f}, different words on average {words:.0f}, their list {size:.0f} bytes, different pairs {float(pairs):.0f}, {float(pairs) / words:.2f} for each word', flush=True)
fn = sorted(float(r[0]) for r in sure(f"""create or replace function z_places.pairs_time(most int) returns setof float8 language plpgsql as $$ declare s tsvector; t timestamptz; c int[]; begin
 for s in select v.search || ''::tsvector from z_places.pairs_from f join {T} v on v.kind = 'comment' and v.id = f.id and v.event_seq = f.event_seq where f.no <= most loop t := clock_timestamp(); c := z_places.word_pairs(s, 'comment'); return next extract(epoch from clock_timestamp() - t) * 1000; end loop; end $$; select * from z_places.pairs_time(1000)"""))
at = lambda v, p: sorted(v)[max(0, -(-int(len(v) * p * 1000) // 1000) - 1)]; print(f'THE FUNCTION alone, ms a comment: middle {S.median(fn):.2f}, 95 of 100 {at(fn, .95):.2f}, largest {fn[-1]:.2f}')
keep = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w')
for sort, most in (('new', N), ('edit', E), ('fresh', min(E, N))):
    sure('create index if not exists pairs_saves_sort on z_places.pairs_saves (sort, n)'); base = sure('checkpoint; select pg_current_wal_insert_lsn()')[0][0]; ups = [int(x) for x in sure(f"select pg_stat_force_next_flush(); select n_tup_upd, n_tup_hot_upd from pg_stat_all_tables where relid = '{T}'::regclass")[-1]]
    sure(f"call z_places.pairs_save('{sort}', {most});"); got = [(int(a), float(b), float(c)) for a, b, c in sure(f"select n, ms, pg_wal_lsn_diff(log, '{base}') from z_places.pairs_saves where sort = '{sort}' order by n")]
    if len(got) != most: stop(f'{len(got)} of {most} saves')
    log = {n: b for n, _, b in got}; points = [n for n in (1, 10, 30, 100, 300, 1000, 2000, 3000, 6000) if n <= most]; ms = [m for _, m, _ in got]; tail = [n for n in points if n < most][-1]
    print(f'{WHEN.upper()}, {sort} | log of the first n saves after a checkpoint, MB | ' + ' | '.join(f'{n}: {log[n] / 1048576:.2f}' for n in points) + f' | a save between {tail} and {most}: {(log[most] - log[tail]) / (most - tail) / 1024:.1f} kB'); keep.write(json.dumps(dict(when=WHEN, sort=sort, log=[log[n] for n in range(1, most + 1)], ms=ms, words=words, pairs=float(pairs))) + '\n')
    print(f'{WHEN.upper()}, {sort} | ms a save, the commit included: middle {S.median(ms):.2f}, 95 of 100 {at(ms, .95):.2f}, largest {max(ms):.1f}')
    if sort != 'new': now = [int(x) for x in sure(f"select pg_stat_force_next_flush(); select n_tup_upd, n_tup_hot_upd from pg_stat_all_tables where relid = '{T}'::regclass")[-1]]; print(f'{WHEN.upper()}, {sort} | the old rows that got their end: {now[0] - ups[0]}, of them stayed in their page {now[1] - ups[1]}, moved {now[0] - ups[0] - now[1] + ups[1]}', flush=True)
for r in sure(f"select indexrelid::regclass, pg_size_pretty(pg_relation_size(indexrelid)) from pg_index where indrelid = '{T}'::regclass order by 1"): print('SIZE', r[0], r[1])
left = sure(f"""delete from {T} v using z_places.pairs_saves s where v.kind = 'comment' and v.id = s.id and v.event_seq = s.event_seq and v.event_id > 9000000000000; update {T} v set ended_at = 'infinity' from z_places.pairs_from f where v.kind = 'comment' and v.id = f.id and v.event_seq = f.event_seq and v.ended_at <> 'infinity';
select (select count(*) from {T} where event_id > 9000000000000), (select count(*) from z_places.pairs_from f join {T} v on v.kind = 'comment' and v.id = f.id and v.event_seq = f.event_seq where v.ended_at = 'infinity')""")[0]; sure(f'vacuum (analyze) {T};')
print('TAKEN OUT: rows left', left[0], '| old versions that stand again', left[1], 'of', int(k)); sys.exit(0 if left == ['0', str(int(k))] else 1)
