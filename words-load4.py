"""words-load4.py, run by words2.py with then=words-load4.py: searches five at once without a pause, while versions are replaced and autovacuum does its own work.
options: load=<form of the searches, or auto: the fastest of F, H, G and P here> rate=<versions an hour, 15000> words=<different words on average, 2855> docs=<the documents with the most words, 3000> fewest=<refuse fewer different documents, 1000> equal=<yes: more versions an hour where they have fewer words on average> vacuums=<2> first=<minutes until the first vacuum must have ended, 20> most=<minutes, 75> least=<minutes, 15>
The searches are words.py's groups with the most documents: words alone in every project and a phrase in one project. The memory is not emptied between them.
Each version is saved as today's program saves it and then written by words-step3.py's write_version: one transaction with the new rows, the removal of the old ones and the last step.
Autovacuum has 0.01 for replaced and for new rows of z_places.document_words; nothing starts it by hand.
Beside it stand how busy the server's processors and the disks were, the sizes before and after, and whether a row of words belongs to a number that no document has.
A first round replaces each document once and counts for nothing. Then begins the counted time: first, least and most are minutes from there, and only a vacuum that begins in it is one of the <vacuums>.
Another process that saves begins each time they fall 20 s behind, up to <writers=4>.
Pass, all of it: 95 of 100 counted searches within 1 s in both sorts together, 95 % of the words an hour really written in the counted time, the vacuums, and the same answers."""
import datetime as D, threading
LOAD = opt.get('load', 'auto'); RATE = float(opt.get('rate', 15000)) / 3600; WANT = int(opt.get('vacuums', 2)); FIRST = float(opt.get('first', 20)) * 60; MOST = float(opt.get('most', 75)) * 60; LEAST = float(opt.get('least', 15)) * 60; MEAN = int(opt.get('words', 2855)); DOCS = int(opt.get('docs', 3000)); FEWEST = int(opt.get('fewest', 1000)); STEP_ = float(opt.get('each', 120))
source = open(os.path.join(HERE, 'words-step3.py')).read(); psql(re.search(r'PROCEDURES = r"""(.*?)"""', source, re.S).group(1)); WORDS_ = 'z_places.document_words'
psql(f"alter table {WORDS_} set (autovacuum_vacuum_scale_factor = 0.01, autovacuum_vacuum_insert_scale_factor = 0.01, log_autovacuum_min_duration = 0);")
psql(f"""create table if not exists z_places.lengths as select d.artifact_id, length(d.search) as n from z_places.documents d join public.artifacts a on a.id = d.artifact_id where a.kind = 'doc' and a.slug not like 'z-large-%';
drop table if exists z_places.turns, z_places.ended; create table z_places.ended (at timestamptz); drop sequence if exists z_places.turn; create sequence z_places.turn;
create table z_places.turns as with least as (select min(n) as n from (select n from z_places.lengths order by n desc limit {DOCS}) x),
 chosen as (select l.artifact_id, l.n, row_number() over (order by md5(l.artifact_id::text || 'load')) as o from z_places.lengths l, least where l.n >= least.n), large as (select md5('z-large-' || i)::uuid as artifact_id, i from generate_series(1, 10) i)
 select (row_number() over (order by o))::int as turn, artifact_id from (select artifact_id, o::numeric from chosen union all select g.artifact_id, k * 300 + g.i * 30 + 0.5 from large g cross join generate_series(0, (select max(o) / 300 from chosen)) k) x;
create unique index on z_places.turns (turn); analyze z_places.turns;
create or replace procedure z_places.load(v_from timestamptz, rate float, v_process int) language plpgsql as $$
declare i bigint; n int; doc uuid; due timestamptz; begin
  if exists (select from z_places.ended) then return; end if;
  select count(*) into n from z_places.turns; i := nextval('z_places.turn'); due := v_from + (i - 1) / rate * interval '1 second'; select artifact_id into doc from z_places.turns where turn = 1 + (i - 1) % n; commit;
  if due > clock_timestamp() then perform pg_sleep(extract(epoch from due - clock_timestamp())); commit; end if;
  call z_places.write_version(doc, i, due, v_process); end $$;""")
told = lambda s: [l.split('\t') for l in psql(s).split('\n') if l]
kinds_, AVERAGE = (float(x) for x in psql("select count(distinct artifact_id), avg(length(d.search)) from z_places.turns t join z_places.documents d using (artifact_id)").split())
if kinds_ < FEWEST: print(f'PROVES NOTHING: {kinds_:.0f} different documents to replace, and at least {FEWEST} are wanted'); sys.exit(2)
if opt.get('equal') == 'yes': RATE *= max(1, MEAN / AVERAGE)
print(f'LOAD: each version has {AVERAGE:.0f} different words on average, the ten large ones with their share; {RATE * 3600:.0f} versions an hour make {RATE * 3600 * AVERAGE / 1e6:.1f} million words, and 15,000 of 2,855 would make 42.8')
print('LOAD: documents to replace, one after the other:', psql("select count(distinct artifact_id) || ', their different words on average ' || round(avg(length(d.search))) || ', the largest have ' || pg_size_pretty(max(pg_column_size(d.search))::bigint) || ' of words' from z_places.turns t join z_places.documents d using (artifact_id)").strip(), '| versions an hour', round(RATE * 3600))
print('LOAD SETTINGS', psql("select string_agg(name || ' ' || setting, ', ' order by name) from pg_settings where name in ('server_version', 'shared_buffers', 'debug_io_direct', 'autovacuum', 'autovacuum_naptime', 'autovacuum_vacuum_cost_delay', 'autovacuum_vacuum_cost_limit', 'vacuum_cost_limit', 'autovacuum_max_workers', 'maintenance_work_mem', 'checkpoint_timeout', 'max_wal_size', 'checkpoint_completion_target', 'full_page_writes', 'wal_compression', 'data_checksums', 'synchronous_commit')").strip())
asked = [(k, i, r) for k in ('words alone, every project', 'a phrase, one project') for i, r in enumerate(GROUPS[k])]
if len(asked) != 10: stop('the load needs five searches of each sort')
if LOAD == 'auto':
    quick = {f: S.median(min(numbers(f, r)[0] for _ in range(3)) for _, _, r in asked) for f in 'FHGP'}; LOAD = min(quick, key=quick.get); print('THE FORM OF THE SEARCHES is', LOAD, '| alone, in memory, middle of the ten, ms:', ', '.join(f'{f} {v:.0f}' for f, v in quick.items()))
psql('checkpoint;'); T0 = time.time(); stamp = psql("select clock_timestamp()").strip(); halt = threading.Event(); ending = threading.Event(); searches, fetches, marks, vac, failed = [], [], [], [], []; C0 = None; from_ = None; WRITERS = int(opt.get('writers', 4)); PER_HOUR = RATE * 3600 * AVERAGE; added = 0
def timed(f, r, more=''):
    began = time.time(); got = psql(BEGIN + prepared(f, r, COUNTED) + f"explain (analyze, buffers, timing off, format json) execute z_d({args(r)[1]});\nrollback;\n", may=True)
    if got is None: return dict(at=began - T0, ms=float(LIMIT) * 1000, disk=None, blocks=None, plan=None)
    plan = json.loads(got)[0]; top = plan['Plan']; return dict(at=began - T0, ms=plan['Planning Time'] + plan['Execution Time'], disk=top['Shared Read Blocks'], blocks=top['Shared Hit Blocks'] + top['Shared Read Blocks'], plan=top)
WHERE_ = psql('show data_directory').strip()
def machine():  # jiffies of the server's own processors, busy and in all, and of each disk: reads, sectors read, writes, sectors written, ms with work at hand
    own = os.sched_getaffinity(int(open(os.path.join(WHERE_, 'postmaster.pid')).readline()))
    cpu = {int(m[1]): list(map(int, m[2].split())) for m in re.finditer(r'^cpu(\d+) (.*)$', open('/proc/stat').read(), re.M)}; idle = lambda v: v[3] + v[4]
    disks = {} if not os.path.exists('/proc/diskstats') else {c[2]: [int(c[i]) for i in (3, 5, 7, 9, 12)] for c in (l.split() for l in open('/proc/diskstats')) if re.fullmatch(r'md\d+|nvme\d+n\d+', c[2])}
    mine = [v for k, v in cpu.items() if k in own]; rest = [v for k, v in cpu.items() if k not in own]
    return dict(own=len(mine), busy=sum(sum(v[:8]) - idle(v) for v in mine), all=sum(sum(v[:8]) for v in mine), rest_busy=sum(sum(v[:8]) - idle(v) for v in rest), rest_all=sum(sum(v[:8]) for v in rest), disks=disks, at=time.time())
def used(a, b):
    if not a or not b: return 'not read'
    t = b['at'] - a['at']; d = {k: [y - x for x, y in zip(a['disks'][k], b['disks'][k])] for k in b['disks'] if k in a['disks']}; md = next((v for k, v in d.items() if k.startswith('md')), None); nv = [v for k, v in d.items() if k.startswith('nvme') and (v[0] or v[2])]
    return f"the server's {b['own']} processors busy {100 * (b['busy'] - a['busy']) / max(1, b['all'] - a['all']):.0f} %, the others {100 * (b['rest_busy'] - a['rest_busy']) / max(1, b['rest_all'] - a['rest_all']):.0f} %" + (f" | disk: {md[1] / 2048 / t:.0f} MB and {md[0] / t:.0f} reads a second, {md[3] / 2048 / t:.0f} MB and {md[2] / t:.0f} writes a second" if md else '') + (f", its {len(nv)} parts at work {100 * max(v[4] for v in nv) / 1000 / t:.0f} % of the time at most" if nv else '')
def looked():
    try: return machine()
    except Exception as e: print('THE MACHINE was not read:', type(e).__name__, e, flush=True)
def sizes(when): print(f'SIZES {when}:', psql(f"select string_agg(c.relname || ' ' || pg_size_pretty(pg_relation_size(c.oid)) || ', outside ' || pg_size_pretty(coalesce(pg_relation_size(c.reltoastrelid), 0)) || ', indexes ' || pg_size_pretty(pg_indexes_size(c.oid)) || ', rows that died ' || s.n_dead_tup, ' | ' order by c.relname) from pg_class c join pg_stat_all_tables s on s.relid = c.oid where c.oid in ('{WORDS_}'::regclass, 'z_places.documents'::regclass)").strip(), flush=True)
def without(): return int(psql(f"select count(*) from (select distinct no from {WORDS_}) w where not exists (select from z_places.documents d where d.words_no = w.no)"))
sizes('before'); left = without(); print('NUMBERS in the rows of words that no document has, before:', left, flush=True)
def guard(what):
    def run(*a):
        try: what(*a)
        except BaseException as e: failed.append(f'{what.__name__} {type(e).__name__} {e}'[:200]); halt.set()
    return run
@guard
def searcher(k):
    i = k * 2
    while not halt.is_set():
        sort, n, r = asked[i % 10]; x = timed(LOAD, r); x.pop('plan'); searches.append(dict(x, sort=sort, n=n)); i += 3
@guard
def writer(k):  # one call for each version: a connection tells its counts of dead and new rows only between two calls, and autovacuum goes by them
    p = subprocess.Popen(['psql', dsn, '-XqAt', '-v', 'ON_ERROR_STOP=1'], stdin=subprocess.PIPE, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True)
    try:
        while not ending.is_set(): p.stdin.write(f"call z_places.load('{stamp}', {RATE}, {k});\n"); p.stdin.flush()
        p.stdin.close()
    except BrokenPipeError: pass
    said = p.stderr.read()
    if p.wait(): raise RuntimeError('a version was not written: ' + ' '.join(w for w in said.split() if re.fullmatch(r'[a-z_]+', w))[:140])
@guard
def looker():  # Heap Fetches stand in the plan of the statement by itself, not in that of the function
    while not halt.wait(60):
        for sort in ('words alone, every project', 'a phrase, one project'):
            x = timed('V', GROUPS[sort][0]); p = x.pop('plan')
            if p: fetches.append(dict(x, sort=sort, fetches=sum(n.get('Heap Fetches', 0) * n['Actual Loops'] for n in nodes(p)), rows=sum(round(n['Actual Rows'] * n['Actual Loops']) for n in nodes(p) if n['Node Type'] == 'Index Only Scan' and n.get('Relation Name') == 'document_words')))
@guard
def marker():
    while True:
        a = told(f"select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), '0/0'), (select count(*) from z_places.writes where at >= '{stamp}'), (select extract(epoch from clock_timestamp() - min(due)) from (select '{stamp}'::timestamptz + (last_value - 1) / {RATE} * interval '1 second' as due from z_places.turn) x), pg_table_size('{WORDS_}'), pg_indexes_size('{WORDS_}'), (select n_dead_tup || ' ' || autovacuum_count || ' ' || n_ins_since_vacuum || ' ' || coalesce(extract(epoch from last_autovacuum), 0) from pg_stat_all_tables where relid = '{WORDS_}'::regclass), (select num_timed || ' ' || num_requested from pg_stat_checkpointer), (select wal_fpi from pg_stat_wal)")[0]
        dead, came, fresh, last = a[5].split(' '); marks.append(dict(at=time.time() - T0, wal=float(a[0]), versions=int(a[1]), late=max(0.0, float(a[2])), table=int(a[3]), index=int(a[4]), dead=int(dead), came=int(came), fresh=int(fresh), last=float(last), checkpoints=sum(map(int, a[6].split(' '))), whole=int(a[7])))
        if halt.wait(10): return
@guard
def vacuums():
    now = None
    while not halt.is_set():
        x = told(f"select p.pid, p.phase, p.heap_blks_total, p.heap_blks_scanned, p.index_vacuum_count, (select string_agg(object || ' ' || context || ' ' || reads || ' ' || coalesce(read_bytes, 0), ';') from pg_stat_get_backend_io(p.pid) i(backend_type, object, context, reads, read_bytes) where reads > 0) from pg_stat_progress_vacuum p where p.relid = '{WORDS_}'::regclass")
        if x and (now is None or now['pid'] != x[0][0]): now = dict(pid=x[0][0], begin=time.time() - T0, phases={}); vac.append(now)
        if x: now['phases'].setdefault(x[0][1], time.time() - T0); now['io'] = x[0][5] if len(x[0]) > 5 else ''
        elif now: now['end'] = time.time() - T0; now = None
        time.sleep(1)
# PostgreSQL's own columns of a backend's reads are not the same in each version, so the progress alone is asked where that fails
try: psql(f"select count(*) from pg_stat_get_backend_io(pg_backend_pid()) i(backend_type, object, context, reads, read_bytes)")
except SystemExit: pass
base_came = int(told(f"select autovacuum_count from pg_stat_all_tables where relid = '{WORDS_}'::regclass")[0][0]); before_hot = told("select n_tup_upd, n_tup_hot_upd from pg_stat_all_tables where relid = 'z_places.documents'::regclass")[0]
T = [threading.Thread(daemon=True, target=searcher, args=(k,)) for k in range(5)] + [threading.Thread(daemon=True, target=f) for f in (looker, marker, vacuums)]; W_ = [threading.Thread(daemon=True, target=writer, args=(1,))]; [t.start() for t in T + W_]; why = None; told_at = asked_at = 0; seen_ = [looked()]; first_ = seen_[0]
def line(a, b):
    s = [x for x in searches if a <= x['at'] < b]; m = [x for x in marks if a <= x['at'] < b]; f = [x for x in fetches if a <= x['at'] < b]
    if not s or len(m) < 2: return None
    ms_ = sorted(x['ms'] for x in s); v = m[-1]['versions'] - m[0]['versions']; of = lambda k: (lambda y: f"{S.median(y):.0f}" if y else '-')([x['ms'] for x in s if x['sort'].startswith(k)])
    return f"MINUTE {a / 60:.0f} to {b / 60:.0f} | searches {len(s)}, middle {S.median(ms_):.0f} (words {of('words')}, phrase {of('a phrase')}), p95 {ms_[max(0, -(-len(ms_) * 95 // 100) - 1)]:.0f}, largest {ms_[-1]:.0f}, over 1 s {100 * sum(x > 1000 for x in ms_) / len(ms_):.1f} % | blocks from disk, middle {S.median(x['disk'] or 0 for x in s):.0f} of {S.median(x['blocks'] or 0 for x in s):.0f} | Heap Fetches {', '.join(('words ' if x['sort'][0] == 'w' else 'phrase ') + str(x['fetches']) + ' of ' + str(x['rows']) for x in f[-2:])} | versions {v}, {v / (m[-1]['at'] - m[0]['at']):.2f} a second, behind by {m[-1]['late']:.1f} s | log a version {(m[-1]['wal'] - m[0]['wal']) / max(1, v) / 1048576:.2f} MB, whole pages {(m[-1]['whole'] - m[0]['whole']) / max(1, v):.0f} | checkpoints {m[-1]['checkpoints'] - m[0]['checkpoints']} | dead rows {m[-1]['dead']}, table {m[-1]['table'] / 1048576:.0f} MB, index {m[-1]['index'] / 1048576:.0f} MB | autovacuum came {m[-1]['came'] - base_came} times"
while not halt.wait(2):
    at = time.time() - T0; ended = [v for v in vac if 'end' in v and C0 is not None and v['begin'] >= C0]
    if at - told_at >= STEP_: text = line(told_at, told_at + STEP_); seen_.append(looked()); print('' if C0 is not None and told_at >= C0 else 'NOT COUNTED |', text or 'NO LINE', '|', used(seen_[-2], seen_[-1]), flush=True); told_at += STEP_
    late = marks[-1]['late'] if marks else 0
    if late > 20 and len(W_) < WRITERS and at - added >= 60: print(f'{len(W_)} PROCESS(ES) FALL BEHIND by {late:.0f} s after {at / 60:.1f} minutes: another one begins', flush=True); W_.append(threading.Thread(daemon=True, target=writer, args=(len(W_) + 1,))); W_[-1].start(); added = at
    if C0 is None:
        if marks and marks[-1]['versions'] >= kinds_ and at - asked_at >= 5:
            asked_at = at; once = int(psql(f"select count(distinct artifact_id) from z_places.writes where at >= '{stamp}'"))
            if once >= kinds_: C0 = time.time() - T0; from_ = psql('select clock_timestamp()').strip(); print(f'THE COUNTED TIME BEGINS after {C0 / 60:.1f} minutes: each of {once} documents was replaced at least once, with {marks[-1]["versions"]} versions', flush=True)
        if C0 is None and at >= MOST: why = None; print('PROVES NOTHING: the first round has no end'); break
        continue
    at -= C0
    if len(ended) >= WANT and at >= LEAST and at + C0 - ended[WANT - 1]['end'] >= 90: why = f'autovacuum has vacuumed the table {len(ended)} times'
    elif at >= FIRST and not [v for v in vac if v['begin'] >= C0]: why = f'autovacuum has not come in {FIRST / 60:.0f} minutes'
    elif at >= MOST: why = f'{MOST / 60:.0f} minutes are over'
    if why: break
searching = time.time() - T0; last_ = looked(); until = psql('select clock_timestamp()').strip(); C0 = searching if C0 is None else C0; from_ = from_ or until; counted = [x for x in searches if x['at'] >= C0]; inside = [v for v in vac if 'end' in v and v['begin'] >= C0]
if why:  # the same answers while the versions go on being replaced: both forms in one transaction, so they see the same moment
    halt.set(); [t.join() for t in T]; halt.clear(); same, states = [], []
    for _ in range(3):
        for sort, n, r in asked:
            both = lambda f: prepared(f, r, 'select coalesce(md5(string_agg(x.id::text || x.created_at::text || x.r::text, \',\' order by x.r desc, x.created_at desc, x.id)), \'none\'), count(*) from (select m.id, m.created_at, m.r').replace(') m;', ') m) x;').replace('z_d(', 'z_d_' + f + '(') + f"execute z_d_{f}({args(r)[1]});\n"
            got = psql(BEGIN + both('A') + both(LOAD) + "select count(*) filter (where words_version is distinct from number), sum(number) from z_places.documents;\nrollback;\n", may=True); got = [l.split('\t') for l in got.strip('\n').split('\n')] if got else []; ok = len(got) == 3
            same.append((ok, ok and got[0] == got[1], ok and int(got[0][1]) > 0)); states.append((ok and int(got[2][0]) > 0, got[2][1] if ok else None))
    print('WHILE VERSIONS ARE REPLACED, rows, ranks and order as today in one moment:', sum(x[1] for x in same), 'of', len(same), '| answered by both', sum(x[0] for x in same), '| of the same ones with a row', sum(x[1] and x[2] for x in same), '| different moments', len({x[1] for x in states}), '| with a document behind', sum(x[0] for x in states), flush=True); bad += any(x[0] and not x[1] for x in same); why = why if sum(x[1] and x[2] for x in same) >= 10 else None; weak_ = '' if why else 'too few searches gave an answer with a row in both forms while versions were replaced'; print(weak_) if weak_ else None
psql('insert into z_places.ended values (now());'); ending.set(); [t.join() for t in W_]; halt.set()
if failed: print('FAILED PARTS', failed)
with open(os.path.join(sys.argv[2], 'near.jsonl'), 'a') as f: [f.write(json.dumps(dict(kind=k, **x)) + '\n') for k, v in (('search', searches), ('fetches', fetches), ('mark', marks), ('vacuum', vac)) for x in v]
print(f'THE LOAD ENDS after {searching / 60:.1f} minutes, {(searching - C0) / 60:.1f} of them counted: {why or "a part failed, or it proves nothing"}'); print('THE MACHINE over the whole load:', used(first_, last_))
q_ = lambda v, p: sorted(v)[max(0, -(-int(len(v) * p * 1000) // 1000) - 1)]
for sort in (None, 'words alone, every project', 'a phrase, one project'):
    x = [s['ms'] for s in counted if sort in (None, s['sort'])]
    if x: print(f"ALL COUNTED SEARCHES, {sort or 'both sorts'} | {len(x)} | middle {S.median(x):.0f} p95 {q_(x, .95):.0f} p99 {q_(x, .99):.0f} largest {max(x):.0f} ms | within 1 s {100 * sum(v <= 1000 for v in x) / len(x):.2f} % | {'PASS' if sum(v <= 1000 for v in x) >= .95 * len(x) else 'NOT PASSED'} (95 of 100 within 1 s)")
for i, v in enumerate(vac):
    end = v.get('end', searching); near = lambda a, b: (lambda y: f'{len(y)} searches, middle {S.median(y):.0f}, p95 {q_(y, .95):.0f}, over 1 s {100 * sum(z > 1000 for z in y) / len(y):.1f} %' if y else 'none')([s['ms'] for s in searches if a <= s['at'] < b])
    print(f"VACUUM {i + 1} | from minute {v['begin'] / 60:.1f} to {end / 60:.1f}{'' if 'end' in v else ' (not ended)'}, {end - v['begin']:.0f} s | phases {', '.join(f'{k} at {(a - v['begin']):.0f} s' for k, a in v['phases'].items())} | the minute before: {near(v['begin'] - 60, v['begin'])} | while it ran: {near(v['begin'], end)} | the minute after: {near(end, end + 60)}")
w = told(f"select count(*), count(distinct artifact_id), round(avg(words)), round(avg(wrote)), round(avg(gone)), count(*) filter (where gone = 0), count(distinct process), round((sum(save_log) / count(*) / 1048576.0)::numeric, 2), round((sum(insert_log) / count(*) / 1048576.0)::numeric, 2), round((sum(delete_log) / count(*) / 1048576.0)::numeric, 2), round((sum(last_log) / count(*) / 1048576.0)::numeric, 3), " + ', '.join(f"round(percentile_cont({p}) within group (order by {c})::numeric, 1)" for c in ('save_ms', 'insert_ms', 'delete_ms', 'last_ms', 'insert_ms + delete_ms + last_ms + commit_ms') for p in (.5, .95, 1)) + f" from z_places.writes where at >= '{from_}' and at < '{until}'")[0] if searching > C0 else None
if not w: print('NOTHING WAS COUNTED'); sys.exit(2)
hours = (searching - C0) / 3600; written = float(told(f"select coalesce(sum(words), 0) from z_places.writes where at >= '{from_}' and at < '{until}'")[0][0]); reached = written / hours / PER_HOUR
print(f'THE RATE in the counted time: {written / 1e6:.1f} million words in {hours * 60:.1f} minutes = {written / hours / 1e6:.1f} million an hour, {100 * reached:.1f} % of the {PER_HOUR / 1e6:.1f} million wanted, by {len(W_)} process(es)')
print(f'VERSIONS REPLACED {w[0]} of {w[1]} documents, by {w[6]} process(es), due {RATE * (searching - C0):.0f} | different words on average {w[2]}, rows written {w[3]}, rows gone {w[4]}, versions whose old rows were not found {w[5]}')
print('THEIR TIME, ms, middle p95 largest |', ' | '.join(f'{n} {w[11 + 3 * i]} {w[12 + 3 * i]} {w[13 + 3 * i]}' for i, n in enumerate(('the save', 'new rows', 'old rows go', 'last step', 'whole transaction'))))
total = (marks[-1]['wal'] - marks[0]['wal']) / 1048576; done = marks[-1]['versions'] - marks[0]['versions']
print(f"LOG | the whole server {total / 1024:.1f} GB in {(marks[-1]['at'] - marks[0]['at']) / 60:.1f} minutes, {total / max(1, done):.2f} MB a version, with {marks[-1]['checkpoints'] - marks[0]['checkpoints']} checkpoints | seen from inside the writer, which counts all that was written meanwhile, MB a version: the save {w[7]}, new rows {w[8]}, old rows go {w[9]}, last step {w[10]}")
time.sleep(2); after = told("select n_tup_upd, n_tup_hot_upd from pg_stat_all_tables where relid = 'z_places.documents'::regclass")[0]; print(f"UPDATES of the documents' rows {int(after[0]) - int(before_hot[0])}, two for each version; stayed in the page {int(after[1]) - int(before_hot[1])}")
where = psql('show data_directory').strip()
for name in (os.path.join(os.path.dirname(where), 'server.log'),):
    if not os.path.exists(name): print('THE SERVER LOG is not where it was looked for'); continue
    held, take = [], False
    for l in open(name, errors='replace'):
        if 'automatic vacuum of table' in l: take = 'z_places.document_words' in l and l[:19] >= D.datetime.fromtimestamp(T0, D.timezone.utc).strftime('%Y-%m-%d %H:%M:%S'); held += [[l]] if take else []
        elif take and l[:1] in '\t ': held[-1].append(l)
        else: take = False
    for i, h_ in enumerate(held): print(f'THE SERVER SAYS of its vacuum {i + 1}:', ' / '.join(x.strip() for x in h_ if re.match(r'\s*(pages|tuples|index scan|index "|avg|buffer|WAL|system|I/O|delay)', x))[:1100])
    print('THE SERVER LOG has', len(held), 'vacuums of the table')
sizes('after'); now_ = without(); print('NUMBERS in the rows of words that no document has, after:', now_); bad += now_ > left
if opt.get('clean') == 'yes': psql(f'vacuum {WORDS_}'); psql('vacuum (analyze) z_places.documents'); sizes('after a vacuum by hand')
passed('load'); quickly = sum(x['ms'] <= 1000 for x in counted) / max(1, len(counted)); rules = {f'95 of 100 within 1 s ({100 * quickly:.2f})': quickly >= .95, f'95 % of the words an hour ({100 * reached:.1f})': reached >= .95, f'{WANT} vacuums in the counted time ({len(inside)})': len(inside) >= WANT, 'the same answers': not bad, 'no part failed and it ended as meant': bool(why and not failed)}
print('W UNDER LOAD:', 'KEPT' if all(rules.values()) else 'NOT KEPT', '|', ' | '.join(f"{k}: {'yes' if v else 'NO'}" for k, v in rules.items())); sys.stdout.flush(); sys.exit(2 if failed or not why else 1 if bad else 0)
