"""words-kept.py, run by words2.py with then=words-kept.py: a document keeps its number, and the step writes only the rows of the words whose places or weights differ.
It is words-load4.py with these changes, each made in its text and refused where the text is not found once:
1  The step is the implementer's (form-b/6-step-kept-number.sql): both word lists are compared with EXCEPT, the rows of the changed words go, the new ones come, then words_version is set. One transaction under the document's lock.
2  The documents are drawn at random, each as often as it got versions in the last <days=30> days of the copy; each 30th version is of one of the ten large ones. None comes in turn.
3  Five kinds of versions, by chance: 73 of 100 put a line in at a random place and take two places out there, so the places of all that follow move; 15 put a paragraph in at the very top, which moves every word; 8 get two to four versions before the one step; 3 have a step that is rolled back whole and done again; 1 is a document removed with its rows and, in a transaction of its own, made again with a new number. (Real edits of one plan of 400 to 690 kB changed 18 to 47 % of its words.)
4  The index is built again before, so that its start is that of a new one.
5  The first part has no search beside it: at least <quiet=15> minutes and three vacuums, at most 42 minutes. Then five searches at once for <least=15> minutes.
6  After it, with no search, no vacuum and no whole pages in the log, one writer: <alone=60> versions of each kind in turns, for the log and the time of each kind by itself.
It ends with at least <versions=9000> versions and a level index, or after an hour.
Rules: index at most 10 % over its start, and at most 1 % more over the last three vacuums; the log of a version without a vacuum beside it at most 1.0 MB; the step within 47 ms in the middle and 77 ms for 95 of 100; 95 of 100 searches within 1 s; the same answers. Whether each document has the rows of its text is counted after it by words-whole.sql."""
import threading
QUIET_, MIN_VERSIONS, DAYS_ = float(opt.get('quiet', 15)) * 60, int(opt.get('versions', 9000)), int(opt.get('days', 30)); go_ = threading.Event()
KEPT = r"""create or replace function z_places.edit_at(v_words tsvector, i bigint, top boolean) returns tsvector language sql volatile as $$
  with n as materialized (select u.lexeme, a.at, a.w from unnest(to_tsvector('english', case when top then 'Note ' || i || ': the search answers with the same result as before, because a document keeps its number and the step writes only those rows whose words have other places or weights in the newest version; a row that stays the same is not touched, and a search sees one state or the other' else 'line ' || i || ' put in somewhere' end)) u cross join lateral unnest(u.positions, u.weights) a(at, w)), p as materialized (select u.lexeme, a.at, a.w from unnest(v_words) u left join lateral unnest(u.positions, u.weights) a(at, w) on true), c as materialized (select case when top then 1 else 1 + floor(random() * coalesce((select max(at) from p), 1))::int end as cut, (select max(at) from n) as more),
   one as (
   select lexeme, case when at >= cut then least(at + more, 16383) else at end as at, w from p, c where at is null or top or at not between cut and cut + 1 union all select lexeme, least(cut + at - 1, 16383), w from n, c)
  select string_agg('''' || replace(replace(lexeme, '\', '\\'), '''', '''''') || '''' || places, ' ')::tsvector from (select lexeme, coalesce(':' || string_agg(at || case w when 'D' then '' else w end, ',' order by at), '') as places from one group by lexeme) x $$;
alter table z_places.writes add column if not exists kind text;
create or replace function z_places.step_rows(v_no int, old_ tsvector, new_ tsvector, out n int, out gone int, out mid timestamptz, out midlog pg_lsn) language plpgsql as $$ begin
  delete from z_places.document_words w using (select u.lexeme, u.positions, u.weights from unnest(old_) u except select u.lexeme, u.positions, u.weights from unnest(new_) u) changed where w.word = changed.lexeme collate "C" and w.no = v_no; get diagnostics gone = row_count;
  mid := clock_timestamp(); midlog := pg_current_wal_insert_lsn();
  insert into z_places.document_words (word, no, places) select u.lexeme, v_no, case when u.positions is null then '' when 'D' = all (u.weights) then array_to_string(u.positions[place:place + 63], ',')
     else (select string_agg(p.at::text || case p.weight when 'D' then '' else p.weight end, ',' order by p.n) from unnest(u.positions[place:place + 63], u.weights[place:place + 63]) with ordinality p(at, weight, n)) end
   from (select u.lexeme, u.positions, u.weights from unnest(new_) u except select u.lexeme, u.positions, u.weights from unnest(old_) u) u cross join lateral generate_series(1, coalesce(array_length(u.positions, 1), 1), 64) place; get diagnostics n = row_count; end $$;
create or replace procedure z_places.write_kind(doc uuid, i bigint, v_due timestamptz, v_process int, v_kind text) language plpgsql as $$
declare old z_places.documents; fresh tsvector; r record; saves int := 1; v_no int; t timestamptz[]; l pg_lsn[]; begin
  if not pg_try_advisory_lock(7377, hashtext(doc::text)) then insert into z_places.leased values (now(), doc); commit; return; end if;
  select * into old from z_places.documents where artifact_id = doc; fresh := z_places.edit_at(old.search, i, v_kind = 'at the top'); if v_kind = 'several versions' then saves := 2 + floor(random() * 3)::int; end if; v_no := old.words_no; commit;
  t[1] := clock_timestamp(); l[1] := pg_current_wal_insert_lsn();
  for k in 1..saves loop if k > 1 then fresh := z_places.edit_at(fresh, i + k, false); end if; update z_places.documents set search = fresh, number = number + 1 where artifact_id = doc; commit; end loop;
  if v_kind = 'rolled back' then r := z_places.step_rows(v_no, old.search, fresh); update z_places.documents set words_version = old.number + 1 where artifact_id = doc; rollback; end if;
  if v_kind = 'removed' then delete from z_places.documents where artifact_id = doc; perform z_places.step_rows(v_no, old.search, ''::tsvector); commit; v_no := nextval('z_places.next_words_no'); old.search := ''; end if;
  t[2] := clock_timestamp(); l[2] := pg_current_wal_insert_lsn();
  if v_kind = 'removed' then insert into z_places.documents (artifact_id, number, created_at, search, project_key, owner, parties, words_no) values (doc, old.number + 1, old.created_at, fresh, old.project_key, old.owner, old.parties, v_no); end if;
  r := z_places.step_rows(v_no, old.search, fresh);
  t[4] := clock_timestamp(); l[4] := pg_current_wal_insert_lsn();
  update z_places.documents set words_version = old.number + saves where artifact_id = doc and number = old.number + saves;
  if not found then raise exception 'no row was switched'; end if;
  t[5] := clock_timestamp(); l[5] := pg_current_wal_insert_lsn(); commit; t[6] := clock_timestamp();
  insert into z_places.writes (at, due, artifact_id, process, words, wrote, gone, save_ms, insert_ms, delete_ms, last_ms, commit_ms, save_log, insert_log, delete_log, last_log, kind) values (t[2], v_due, doc, v_process, length(fresh), r.n, r.gone,
    extract(epoch from t[2] - t[1]) * 1000, extract(epoch from t[4] - r.mid) * 1000, extract(epoch from r.mid - t[2]) * 1000, extract(epoch from t[5] - t[4]) * 1000, extract(epoch from t[6] - t[5]) * 1000, l[2] - l[1], l[4] - r.midlog, r.midlog - l[2], l[5] - l[4], v_kind); commit; perform pg_advisory_unlock(7377, hashtext(doc::text)); end $$;
create or replace procedure z_places.write_version(doc uuid, i bigint, v_due timestamptz default null, v_process int default 0) language plpgsql as $$ declare c float := random(); begin
  call z_places.write_kind(doc, i, v_due, v_process, case when c < .15 then 'at the top' when c < .23 then 'several versions' when c < .26 then 'rolled back' when c < .27 then 'removed' else 'at a random place' end); end $$;"""
text_ = open(os.path.join(HERE, 'words-load4.py')).read()
def change(old, new, upto=None):
    global text_
    if text_.count(old) != 1: stop('words-load4.py has changed: ' + old[:60])
    i = text_.index(old); j = i + len(old) if upto is None else text_.index(upto, i); text_ = text_[:i] + new + text_[j:]
change("WORDS_ = 'z_places.document_words'\n", """WORDS_ = 'z_places.document_words'; psql(KEPT)
b0 = time.time(); psql(f"set maintenance_work_mem = '{opt.get('build', '2GB')}'; reindex table {WORDS_}; vacuum (analyze) {WORDS_}; vacuum (analyze) z_places.documents;"); print(f'THE INDEX WAS BUILT AGAIN in {time.time() - b0:.0f} s', flush=True)
""")
change('create table z_places.turns as', """create table z_places.turns as with pool as (select l.artifact_id, count(*) as k from public.artifact_versions v join z_places.lengths l using (artifact_id) where l.n > 0 and v.created_at > (select max(created_at) from public.artifact_versions) - {DAYS_} * interval '1 day' group by 1),
 drawn as (select p.artifact_id, row_number() over (order by random()) as o from pool p cross join lateral generate_series(1, p.k) g1 cross join generate_series(1, (select ceil(40000 / sum(k))::int from pool)) g2)
 select (row_number() over (order by o))::int as turn, artifact_id from (select artifact_id, o::numeric from drawn where o <= 40000 union all select md5('z-large-' || (1 + floor(random() * 10))::int)::uuid, 30 * g + 0.5 from generate_series(1, 1333) g) x;
""", 'create unique index on z_places.turns (turn)')
change("    i = k * 2\n", "    i = k * 2\n    while not halt.is_set() and not go_.wait(1): pass\n")
change("    while not halt.wait(60):\n", "    while not halt.wait(60):\n        if not go_.is_set(): continue\n")
change("    if not s or len(m) < 2: return None\n", """    if len(m) < 2: return None
    if not s: v = m[-1]['versions'] - m[0]['versions']; return f"MINUTE {a / 60:.0f} to {b / 60:.0f} | no search beside | versions {v}, in all {m[-1]['versions']}, behind by {m[-1]['late']:.1f} s | log a version {(m[-1]['wal'] - m[0]['wal']) / max(1, v) / 1048576:.2f} MB | index {m[-1]['index'] / 1048576:,.0f} MB, {100 * (m[-1]['index'] / marks[0]['index'] - 1):+.1f} % | table {m[-1]['table'] / 1048576:,.0f} MB | dead rows {m[-1]['dead']:,} | autovacuum came {m[-1]['came'] - base_came} times"
""")
change("    if C0 is None:\n", """    if C0 is None:
        if (at >= QUIET_ and sum('end' in v for v in vac) >= 3) or at >= 2520: C0 = time.time() - T0; from_ = psql('select clock_timestamp()').strip(); go_.set(); print(f'THE SEARCHES BEGIN after {C0 / 60:.1f} minutes, {marks[-1]["versions"]} versions and {sum("end" in v for v in vac)} vacuums', flush=True)
        continue
""", "    at -= C0\n")
change("    if len(ended) >= WANT and", """    many_, flat_ = marks[-1]['versions'], level()
    if at >= LEAST and many_ >= MIN_VERSIONS and flat_ is not None and abs(flat_) <= .01: why = f'{many_} versions and a level index'
    elif at >= LEAST and at + C0 >= MOST: why = f'{MOST / 60:.0f} minutes are over'
""", "    if why: break\n")
change("def line(a, b):\n", """def size_at(t): return next((x['index'] for x in marks if x['at'] >= t), marks[-1]['index'])
def level():  # the growth from the end of the vacuum three before the last one to the end of the last one
    e = [size_at(v['end']) for v in vac if 'end' in v]; return None if len(e) < 4 else e[-1] / e[-4] - 1
def line(a, b):
""")
i_ = text_.index("passed('load'); quickly"); text_ = text_[:i_] + r"""
quickly = sum(x['ms'] <= 1000 for x in counted) / max(1, len(counted)); i0 = marks[0]['index']; grown = marks[-1]['index'] / i0 - 1; most_ = max(x['index'] for x in marks) / i0 - 1; flat_ = level()
print('THE INDEX, MB: start', round(i0 / 1048576), '| at the end of each vacuum', [round(size_at(v['end']) / 1048576) for v in vac if 'end' in v], '| at the end', round(marks[-1]['index'] / 1048576), f'= {100 * grown:+.2f} %, at most {100 * most_:+.2f} %', '| over the last three vacuums', 'fewer than four vacuums' if flat_ is None else f'{100 * flat_:+.2f} %')
busy_ = lambda a, b: any(v['begin'] < b and v.get('end', 1e9) > a for v in vac); pairs_ = list(zip(marks, marks[1:])); checked = [b['at'] for a, b in pairs_ if b['checkpoints'] > a['checkpoints']]
def log_(test): x = [(b['wal'] - a['wal'], b['versions'] - a['versions']) for a, b in pairs_ if test(a, b)]; return (sum(v for v, _ in x) / 1048576 / max(1, sum(n for _, n in x)), sum(n for _, n in x))
free = log_(lambda a, b: not busy_(a['at'], b['at'])); calm = log_(lambda a, b: not busy_(a['at'], b['at']) and not any(c <= b['at'] and a['at'] < c + 120 for c in checked)); whole_ = log_(lambda a, b: True)
print(f'LOG OF A VERSION, MB: without a vacuum beside it {free[0]:.3f} ({free[1]} versions) | and not within two minutes after a checkpoint {calm[0]:.3f} ({calm[1]}) | all {whole_[0]:.3f} ({whole_[1]})')
z = told(f"select count(*), count(distinct artifact_id), max(k), round(avg(words)), round(avg(wrote)), round(avg(gone)), round((100 * avg(wrote::float / greatest(words, 1)))::numeric, 1), percentile_cont(array[.1, .5, .9]) within group (order by wrote::float / greatest(words, 1)), percentile_cont(array[.5, .95]) within group (order by insert_ms + delete_ms + last_ms + commit_ms) from (select *, count(*) over (partition by artifact_id) as k from z_places.writes where at >= '{stamp}') x")[0]
print(f'ALL VERSIONS {z[0]} of {z[1]} documents, one of them {z[2]} times | different words on average {z[3]}, rows written {z[4]}, rows gone {z[5]}, share of the words {z[6]} % on average, 10, 50 and 90 of 100 within {z[7]} | the step, middle and 95 of 100: {z[8]} ms')
took = [float(v) for v in re.findall(r'[0-9.]+', z[8])]
for lo, hi in ((0, 500), (500, 1500), (1500, 4000), (4000, 99999)):
    y = told(f"select count(*), round(avg(wrote)), coalesce(percentile_cont(array[.5, .95]) within group (order by insert_ms + delete_ms + last_ms + commit_ms)::text, '-') from z_places.writes where at >= '{stamp}' and words >= {lo} and words < {hi}")[0]; print(f'  documents of {lo} to {hi} different words: {y[0]} versions, rows written on average {y[1]}, the step {y[2]} ms')
y = told(f"select kind, count(*), round(avg(words)), round(avg(wrote)), round(avg(gone)), percentile_cont(array[.5, .95]) within group (order by insert_ms + delete_ms + last_ms + commit_ms) from z_places.writes where at >= '{stamp}' group by 1 order by 2 desc")
for k in y: print(f'  UNDER THE LOAD, {k[0]}: {k[1]} versions, different words {k[2]}, rows written {k[3]}, rows gone {k[4]}, the step, middle and 95 of 100: {k[5]} ms')
def alone():
    n = int(opt.get('alone', 60)); psql(f"alter table {WORDS_} set (autovacuum_enabled = off); alter system set full_page_writes = off; select pg_reload_conf();"); until_ = time.time() + 600
    while time.time() < until_ and int(psql(f"select count(*) from pg_stat_progress_vacuum where relid = '{WORDS_}'::regclass")): time.sleep(2)
    try:
        psql('checkpoint;'); i9 = psql('select clock_timestamp()').strip(); names = ('at a random place', 'at the top', 'several versions', 'rolled back', 'removed')
        psql(f"select format('call z_places.write_kind(%L, %s, null, 9, %L)', t.artifact_id, j, k.kind) from generate_series(0, {n - 1}) j cross join unnest(array{list(names)}) with ordinality k(kind, o) join z_places.turns t on t.turn = 1 + (7 * j * {len(names)} + 7919 + k.o) % 30000 order by j, k.o \\gexec\n")
        for k in names:
            a = told(f"select count(*), round(avg(words)), round(avg(wrote)), round(avg(gone)), round((avg(save_log) / 1048576)::numeric, 3), round((avg(insert_log + delete_log + last_log) / 1048576)::numeric, 3), round((sum(insert_log + delete_log + last_log) / greatest(1, sum(wrote + gone)))::numeric), percentile_cont(array[.5, .95]) within group (order by insert_ms + delete_ms + last_ms + commit_ms) from z_places.writes where at >= '{i9}' and kind = '{k}'")[0]
            print(f'  BY ITSELF, {k}: {a[0]} versions, different words {a[1]}, rows written {a[2]}, rows gone {a[3]} | log without whole pages, MB a version: the save {a[4]}, the step {a[5]}, that is {a[6]} bytes for each row written or gone | the step, middle and 95 of 100: {a[7]} ms', flush=True)
    finally: psql(f"alter system reset full_page_writes; select pg_reload_conf(); alter table {WORDS_} reset (autovacuum_enabled);")
alone()
rules = {f'index at most 10 % over its start ({100 * most_:.2f})': most_ <= .10, f'level over the last three vacuums ({"-" if flat_ is None else f"{100 * flat_:.2f} %"})': flat_ is not None and flat_ <= .01, f'log of a version without a vacuum at most 1.0 MB ({free[0]:.3f})': free[0] <= 1.0,
  f'the step within 47 ms in the middle and 77 for 95 of 100 ({took[0]:.1f}, {took[1]:.1f})': took[0] <= 47 and took[1] <= 77, f'95 of 100 searches within 1 s ({100 * quickly:.2f})': quickly >= .95, 'the same answers': not bad, f'95 % of the words an hour while searches ran ({100 * reached:.1f})': reached >= .95, 'no part failed and it ended as meant': bool(why and not failed)}
print('A DOCUMENT KEEPS ITS NUMBER:', 'ALL RULES MET' if all(rules.values()) else 'NOT ALL MET', '|', ' | '.join(f"{k}: {'yes' if v else 'NO'}" for k, v in rules.items())); sys.stdout.flush(); sys.exit(2 if failed or not why else 1 if bad else 0)
"""
exec(compile(text_, 'words-load4.py as changed by words-kept.py', 'exec'))
