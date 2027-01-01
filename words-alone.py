"""words-alone.py <recorded searches, not read> <folder> db=<database> [most=60] [blocks=8] [each=50] [pause=0.25]: W's writes alone, at the rate of the load test, with no search beside them.
1  The index: it writes until the size of document_words' indexes changes by less than 1 % between the ends of two vacuums, for at most <most> minutes. Limit: 40 % over the size at its own start.
2  Saves: the program's own statement for a new version of a document, with all its triggers and the forced writing of the log that a commit needs, then taken back. The same documents with and without W's writes, in turns (without, with, with, without ...). More than 15 % slower counts as slower.
The set-up of the writes is that of words-load4.py, taken from that file."""
import datetime as D, json, os, re, statistics as S, subprocess, sys, threading, time
opt = dict(x.split('=', 1) for x in sys.argv[3:]); opt.setdefault('equal', 'yes'); HERE = os.path.dirname(os.path.abspath(__file__)); dsn = opt.get('dsn') or os.environ['DISPATCH_TEST_DATABASE_URL'].rsplit('/', 1)[0] + '/' + opt['db']
def stop(text): print('PROVES NOTHING:', text); sys.exit(2)
def psql(text, may=False):
    r = subprocess.run(['psql', dsn, '-XqAt', '-F', '\t', '-v', 'ON_ERROR_STOP=1', '-v', 'VERBOSITY=terse'], input=text, capture_output=True, text=True)
    if r.returncode: stop('a statement failed: ' + re.sub(r"'[^']{24,}'", "'…'", r.stderr)[:200])
    return r.stdout
source = open(os.path.join(HERE, 'words-load4.py')).read(); first, last = source.index("LOAD = opt.get('load'"), source.index('asked = [(k, i, r)')
MOST_ = float(opt.pop('most', 60)) * 60; exec(compile(source[first:last], 'words-load4.py', 'exec')); WRITERS_ = int(opt.get('writers', 4)); keep = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w')
def note(**x): keep.write(json.dumps(x) + '\n'); keep.flush()
MB = 1048576; state = dict(threads=[], procs=[], failed=[]); stopping = threading.Event()
def write(stamp_, k):
    p = subprocess.Popen(['psql', dsn, '-XqAt', '-v', 'ON_ERROR_STOP=1'], stdin=subprocess.PIPE, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True)
    try:
        while not stopping.is_set(): p.stdin.write(f"call z_places.load('{stamp_}', {RATE}, {k});\n"); p.stdin.flush()
        p.stdin.close()
    except BrokenPipeError: pass
    said = p.stderr.read()
    if p.wait(): state['failed'].append(' '.join(w for w in said.split() if re.fullmatch(r'[a-z_]+', w))[:140])
def on():
    stopping.clear(); stamp_ = psql(f"truncate z_places.ended; select clock_timestamp() - (case when is_called then last_value else 0 end) / {RATE}::float * interval '1 second' from z_places.turn").strip()
    state['threads'] = [threading.Thread(target=write, args=(stamp_, k)) for k in range(WRITERS_)]; [t.start() for t in state['threads']]
def off(): psql('insert into z_places.ended values (now())'); stopping.set(); [t.join() for t in state['threads']]; state['threads'] = []
def look():
    a = told(f"select (select count(*) from z_places.writes), pg_table_size('{WORDS_}'), pg_indexes_size('{WORDS_}'), pg_wal_lsn_diff(pg_current_wal_insert_lsn(), '0/0'), (select autovacuum_count from pg_stat_all_tables where relid = '{WORDS_}'::regclass), (select count(*) from pg_stat_progress_vacuum where relid = '{WORDS_}'::regclass)")[0]
    return dict(at=time.time(), versions=int(a[0]), table=int(a[1]), index=int(a[2]), log=float(a[3]), vacuums=int(a[4]), running=int(a[5]))
psql('checkpoint;'); start = look(); print(f"THE INDEX STARTS at {start['index'] / MB:,.0f} MB, the table at {start['table'] / MB:,.0f} MB; the limit is {1.4 * start['index'] / MB:,.0f} MB", flush=True)
ends, seen, minute, settled, went = [], start, 0, None, None; on(); t0 = time.time()
try:
    while time.time() - t0 < MOST_ and not state['failed']:
        time.sleep(float(opt.get('look', 10))); now = look(); note(kind='look', since=now['at'] - t0, **now)
        if now['vacuums'] > seen['vacuums']:
            change = None if not ends else now['index'] / ends[-1] - 1; ends.append(now['index']); print(f"VACUUM {len(ends)} ended by minute {(now['at'] - t0) / 60:.1f}: the index has {now['index'] / MB:,.0f} MB" + (f', {100 * change:+.2f} % since the one before' if ends[1:] else ''), flush=True)
            if change is not None and abs(change) < .01: settled = now
        if (now['at'] - t0) // 60 > minute:
            minute = (now['at'] - t0) // 60; print(f"MINUTE {minute:.0f} | versions {now['versions'] - start['versions']} | index {now['index'] / MB:,.0f} MB, {100 * (now['index'] / start['index'] - 1):+.1f} % | table {now['table'] / MB:,.0f} MB | log a version {(now['log'] - start['log']) / MB / max(1, now['versions'] - start['versions']):.2f} MB", flush=True)
        seen = now
        if settled: break
    last_ = look(); rate = (last_['versions'] - start['versions']) / (last_['at'] - t0); words = psql(f"select coalesce(sum(words), 0) from z_places.writes where o > (select coalesce(max(o), 0) from z_places.writes) - {last_['versions'] - start['versions']}").strip(); hour = float(words) / (last_['at'] - t0) * 3600 / 1e6
    print(f"THE RATE: {last_['versions'] - start['versions']} versions in {(last_['at'] - t0) / 60:.1f} minutes, {hour:.1f} million words an hour of the 42.8 that are wanted", flush=True)
    grown = last_['index'] / start['index'] - 1; print(f"THE INDEX {'SETTLED' if settled else 'DID NOT SETTLE'} at {last_['index'] / MB:,.0f} MB, {100 * grown:+.1f} % over its own start ({start['index'] / MB:,.0f} MB); above the limit of 40 %: {'YES' if grown > .4 else 'no'}", flush=True)
    psql("""create or replace function z_places.save_once(doc uuid, body text, next_ int) returns float[] language plpgsql as $f$ declare t timestamptz := clock_timestamp(); a float; begin
  with inserted_version as (insert into public.artifact_versions (artifact_id, number, authors, doc_update_version, markdown) values (doc, next_, '[{"kind": "person", "id": "alice"}]', 1, body) returning id)
  insert into public.artifact_version_forms (version_id, schema_version, task_run_starts) select id, (select max(schema_version) from public.artifact_version_forms), null from inserted_version;
  set constraints all immediate; a := extract(epoch from clock_timestamp() - t) * 1000; perform pg_logical_emit_message(false, 'z', ' ', true); return array[a, extract(epoch from clock_timestamp() - t) * 1000]; end $f$;
drop table if exists z_places.saves; create table z_places.saves as select row_number() over (order by md5(x.artifact_id::text || 'save')) as n, x.* from (select d.artifact_id, d.number + 1 as next_, length(d.search) as words, v.markdown is not null as own,
  coalesce(v.markdown, (select string_agg(u.lexeme, ' ') from unnest(d.search) u)) as body, (select max(number) from public.artifact_versions m where m.artifact_id = d.artifact_id) + 1 as free from z_places.documents d join public.artifacts a on a.id = d.artifact_id
  left join lateral (select markdown from public.artifact_versions v where v.artifact_id = d.artifact_id and markdown is not null order by number desc limit 1) v on true where a.kind = 'doc' and a.slug not like 'z-large-%' and length(d.search) > 0 order by md5(d.artifact_id::text || 'save') limit """ + str(int(opt.get('blocks', 8)) // 2 * int(opt.get('each', 50))) + """) x; create unique index on z_places.saves (n); analyze z_places.saves;""")
    BLOCKS, EACH, PAUSE = int(opt.get('blocks', 8)), int(opt.get('each', 50)), float(opt.get('pause', .25)); have = psql("select count(*) || ' documents, ' || count(*) filter (where own) || ' with their own text, different words: middle ' || percentile_cont(.5) within group (order by words) || ', 95 of 100 within ' || percentile_cont(.95) within group (order by words) || ', most ' || max(words) || '; text, kB: middle ' || round((percentile_cont(.5) within group (order by octet_length(body)) / 1024)::numeric) || ', most ' || max(octet_length(body)) / 1024 from z_places.saves").strip(); print('SAVES of', have, flush=True)
    if int(have.split()[0]) < BLOCKS // 2 * EACH: stop('too few documents to save')
    rows = []
    def block(k, with_):
        lines = [f"select 'read', sum(length(body)) from z_places.saves where n between {k * EACH + 1} and {k * EACH + EACH};", f"begin; select 0, save_once[1], save_once[2] from z_places.saves s, z_places.save_once(s.artifact_id, s.body, s.free) where s.n = {k * EACH + 1}; rollback;"] + [f"begin; select s.n, save_once[1], save_once[2] from z_places.saves s, z_places.save_once(s.artifact_id, s.body, s.free) where s.n = {n}; rollback; select pg_sleep({PAUSE});" for n in range(k * EACH + 1, k * EACH + EACH + 1)]
        got = [l.split('\t') for l in psql('\n'.join(lines)).split('\n') if l.count('\t') == 2]
        for n, a, b in got:
            if n != '0': rows.append((with_, int(n), float(b))); note(kind='save', with_=with_, n=int(n), made=float(a), ms=float(b))
    runs = True
    for round_ in range(int(opt.get('rounds', 2))):
        order = [(b // 2, bool((b % 4 in (1, 2)) ^ (round_ % 2 == 1))) for b in range(BLOCKS)]
        for k, with_ in order:
            if with_ and not runs: on(); runs = True; time.sleep(float(opt.get('settle', 30)))
            if not with_ and runs:
                off(); runs = False; until = time.time() + 900
                while look()['running'] and time.time() < until: time.sleep(2)
                psql('checkpoint;'); time.sleep(float(opt.get('settle', 30)) / 3)
            if with_: psql('checkpoint;')
            began = look(); block(k, with_); ended = look(); print(f"SAVES {'WITH' if with_ else 'WITHOUT'} W's writes, documents {k * EACH + 1} to {k * EACH + EACH} | W's versions meanwhile {ended['versions'] - began['versions']} in {ended['at'] - began['at']:.0f} s | middle {S.median(x[2] for x in rows[-EACH:]):.1f} ms, largest {max(x[2] for x in rows[-EACH:]):.1f} | the index {ended['index'] / MB:,.0f} MB", flush=True)
            if with_ and ended['versions'] == began['versions']: stop("W wrote nothing beside these saves")
            if not with_ and ended['versions'] != began['versions']: stop("W wrote beside saves that were to run without it")
finally:
    if state['threads']: off()
    psql('drop function if exists z_places.save_once(uuid, text, int); drop table if exists z_places.saves;')
at = lambda v, p: sorted(v)[max(0, -(-int(len(v) * p * 1000) // 1000) - 1)]; w, o = ([x[2] for x in rows if x[0] is b] for b in (True, False)); pairs = {}
for a, n, v in rows: pairs.setdefault(n, {}).setdefault(a, []).append(v)
ratio = S.median(S.mean(x[True]) / S.mean(x[False]) for x in pairs.values() if len(x) == 2)
for name, v in (('WITHOUT', o), ('WITH', w)): print(f"ALL SAVES {name} W's writes: {len(v)}, middle {S.median(v):.1f} ms, 95 of 100 within {at(v, .95):.1f}, largest {max(v):.1f}", flush=True)
a, b = S.median(w) / S.median(o) - 1, at(w, .95) / at(o, .95) - 1
print(f"W'S WRITES MAKE A SAVE {100 * a:+.1f} % slower in the middle, {100 * b:+.1f} % for 95 of 100, {100 * (ratio - 1):+.1f} % in the middle of the same documents compared one by one | more than 15 % slower: {'YES' if max(a, b) > .15 else 'no'} | parts that failed: {state['failed'] or 'none'}", flush=True)
sys.exit(2 if state['failed'] or len(w) < 200 * (opt.get('small') != 'yes') else 0)
