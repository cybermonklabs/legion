"""words-moment3.py, run by words.py with early=words-moment3.py: every form in one transaction while writers replace versions. What the writers may write is bound by a number of saves, never by time alone.
Each replacement gives a document the words of quite another document, and several writers take the same few documents, so a form that reads rows of another version shows it.
A save has two steps: the document's new text, then its words. Every second writer rests for up to <hold> seconds between the two, so a moment meets documents whose words are behind; the others rest after the save.
It goes in rounds: <saves> saves by all writers together, moments beside them, then a vacuum of the words and the documents. It ends after a round with <enough> moments in all, of which <hits> met a document behind that the search finds, and the control wrong in three; or after <rounds> rounds; or after <seconds>.
options: writers=<8> documents=<200, those that are replaced> saves=<5600> rounds=<6> enough=<18> hits=<10> hold=<2> rest=<0.15> seconds=<3600, at most> most=<MB, by which the words and the documents may grow in all>
The writers end with the script, whatever ends it."""
import random, threading
N = int(opt.get('writers', 8)); DOCS = int(opt.get('documents', 200)); SECONDS = float(opt.get('seconds', 3600)); ENOUGH = int(opt.get('enough', 18)); HITS = int(opt.get('hits', 10)); SAVES = int(opt.get('saves', 5600)); ROUNDS = int(opt.get('rounds', 6)); HOLD = float(opt.get('hold', 2)); REST = float(opt.get('rest', .15)); MOST = float(opt.get('most', 12000))
source = open(os.path.join(HERE, 'words-step.py')).read(); STEPS = re.search(r'PROCEDURES = r"""(.*?)"""', source, re.S).group(1); psql(STEPS)
body = re.search(r"create or replace procedure z_places.write_version\(.*?end \$\$;", STEPS, re.S).group(0); first = "where artifact_id = doc; commit;\n  t[2] := "; assert body.count(first) == 1
psql(body.replace('z_places.write_version(', 'z_places.write_version_held(').replace(first, f"where artifact_id = doc; commit;\n  perform pg_sleep(random() * {HOLD}); commit;\n  t[2] := "))
psql(f"""drop table if exists z_places.others, z_places.few; create table z_places.others as select (row_number() over (order by md5(artifact_id::text)))::int as n, search from public.document_search where length(search) between 30 and 3000; create unique index on z_places.others (n);
create table z_places.few as select artifact_id from z_places.documents where length(search) between 30 and 3000 order by md5(artifact_id::text || 'few') limit {DOCS}; analyze z_places.others;
create or replace function z_places.edit(v_words tsvector, i bigint) returns tsvector language sql stable as $$ select search from z_places.others where n = 1 + (i * 7919 + 13) % (select max(n) from z_places.others) $$;""")
few = psql('select artifact_id from z_places.few order by 1').split()
common = psql("select word from (select u.lexeme as word, count(*) as c from (select search from z_places.others limit 1500) o cross join lateral unnest(o.search) u where u.lexeme ~ '^[a-z]{4,10}$' and plainto_tsquery('english', u.lexeme)::text = quote_literal(u.lexeme) group by 1) x order by c desc limit 40").split()
pairs = [l.split('\t') for l in psql("with w as (select o.n, u.lexeme as word, p.at from (select n, search from z_places.others limit 600) o cross join lateral unnest(o.search) u cross join lateral unnest(u.positions) p(at) where u.lexeme ~ '^[a-z]{3,12}$' and plainto_tsquery('english', u.lexeme)::text = quote_literal(u.lexeme)) select a.word, b.word from w a join w b on b.n = a.n and b.at = a.at + 1 and b.word <> a.word group by 1, 2 order by count(distinct a.n) desc limit 4").strip().split('\n')]
project = psql("select project_key from public.artifacts where kind = 'doc' group by 1 order by count(*) desc limit 1").strip(); last = '2027-01-02T00:00:00Z'
ask = lambda text, project='': dict(query=text, target='/x?q=x' + ('&project=' + project if project else ''), as_of=last, n='moment')
asked = [('one word', ask(common[0])), ('one word, less common', ask(common[39])), ('two words', ask(common[10] + ' ' + common[20])), ('one of two words', ask(common[30] + ' or ' + common[35])), ('a word and one left out', ask(common[5] + ' -' + common[15]))] + [(f'a phrase {i + 1}', ask('"' + ' '.join(x) + '"', project if i == 3 else '')) for i, x in enumerate(pairs)]
FORMS_ = ['V', 'F', 'H', 'G', 'P', 'Z']; seen = {f: [0, 0, 0] for f in FORMS_}; moments = with_behind = hit = most = found = 0; numbers_seen = set(); ending = threading.Event(); errors = []; took = {}
made = [0] * (N + 1)
def writer(k, quota):
    pick = random.Random(k * 1000 + made[k]); p = subprocess.Popen(['psql', dsn, '-XqAt'], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True); held = k % 2
    drain = threading.Thread(target=lambda: [errors.append(re.sub(r'[^A-Za-z ]+', ' ', l)[:90]) for l in p.stderr if 'ERROR' in l], daemon=True); drain.start()
    while not ending.is_set() and quota.take():
        made[k] += 1; p.stdin.write(f"call z_places.write_version{'_held' if held else ''}('{pick.choice(few)}', {k * 1000003 + made[k]});\nselect 1;\n"); p.stdin.flush()
        if not p.stdout.readline(): break
        if not held: time.sleep(REST)
    p.stdin.close(); p.wait(); drain.join()
class Quota:
    def __init__(self, n): self.n, self.lock = n, threading.Lock()
    def take(self):
        with self.lock: self.n -= 1; return self.n >= 0
size = lambda: [int(x) for x in psql("select pg_total_relation_size('z_places.document_words') / 1048576, pg_total_relation_size('z_places.documents') / 1048576").split()]
def moment(r):
    both = lambda x: prepared(x, r, "select coalesce(jsonb_object_agg(m.id::text, jsonb_build_array(m.r::text, m.created_at::text)), '{}')").replace('z_d(', 'z_d_' + x + '(') + f"execute z_d_{x}({args(r)[1]});\n"
    got = psql(BEGIN + ''.join(both(x) for x in ['A'] + FORMS_) + "select coalesce(jsonb_object_agg(artifact_id::text, jsonb_build_array(number, words_version, words_no)) filter (where words_version is distinct from number), '{}'), sum(number) from z_places.documents;\nrollback;\n").strip('\n').split('\n')
    last_ = got[-1].split('\t'); return [json.loads(x) for x in got[:-1]], json.loads(last_[0]), int(last_[1])
lost = lambda: int(psql("select count(*) from (select distinct no from z_places.document_words) w where not exists (select from z_places.documents d where d.words_no = w.no)"))
lost_before = lost(); stamp = psql('select clock_timestamp()').strip()
before = int(psql('select count(*) from z_places.writes')); began = time.time(); per = {k: 0 for k, _ in asked}; size0 = size(); why = 'the rounds are used up'; print(f'SIZE before the writers, MB: words {size0[0]}, documents {size0[1]}', flush=True)
spoke, EVERY = began, float(opt.get('every', 120))
for turn in range(1, ROUNDS + 1):
    quota = Quota(SAVES); T = [threading.Thread(target=writer, args=(k, quota), daemon=True) for k in range(1, N + 1)]; [t.start() for t in T]; t0 = time.time(); m0, h0, w0 = moments, hit, sum(made)
    while any(t.is_alive() for t in T) and time.time() - began < SECONDS:
        kind, r = asked[moments % len(asked)]; t = time.time(); all_, behind, number = moment(r); a = all_[0]; moments += 1; took[kind] = max(took.get(kind, 0), time.time() - t); numbers_seen.add(number); with_behind += bool(behind); most = max(most, len(behind)); hit += any(x in a for x in behind); found += len(a); per[kind] = max(per[kind], len(a))
        for f, b in zip(FORMS_, all_[1:]):
            odd = [x for x in a.keys() | b.keys() if a.get(x) != b.get(x)]; seen[f][0] += not odd; seen[f][1] += len(odd); seen[f][2] += sum(x in behind for x in odd)
            if odd and f != 'Z' and seen[f][1] - len(odd) < 5: print('ONE THAT DIFFERS', f, kind, odd[0][:8], 'today', a.get(odd[0]), 'here', b.get(odd[0]), 'number, words_version, words_no', behind.get(odd[0]), flush=True)
        if time.time() - spoke >= EVERY:
            spoke = time.time(); z = size(); files = subprocess.run(['du', '-sxB1G', opt.get('files', '/work')], capture_output=True, text=True).stdout.split('\t')[0]
            print(f"SO FAR after {spoke - began:.0f} s, round {turn}: {sum(made)} saves, {moments} moments compared, {hit} of them found a document behind | wrong: " + ', '.join(f"{'the control' if f == 'Z' else f} {moments - seen[f][0]}" for f in FORMS_) + f" | MB: words {z[0]}, documents {z[1]}; the pod's files {files} GiB", flush=True)
    full = size(); late = time.time() - began >= SECONDS; ending.set() if late else None; [t.join() for t in T]; t1 = time.time(); psql('vacuum z_places.document_words'); psql('vacuum z_places.documents'); now_ = size()
    print(f'ROUND {turn}: {sum(made) - w0} saves in {t1 - t0:.0f} s, {moments - m0} moments, {hit - h0} of them found a document behind, the control wrong in {moments - seen["Z"][0]} so far | MB: words {full[0]}, documents {full[1]}; after the vacuum of {time.time() - t1:.0f} s {now_[0]}, {now_[1]}', flush=True)
    if late: why = 'the time is over'; break
    if sum(now_) - sum(size0) > MOST: why = f'the tables grew by more than {MOST:.0f} MB'; break
    if any(seen[f][0] != moments for f in FORMS_ if f != 'Z'): why = 'a form is wrong'; break
    if moments >= ENOUGH and hit >= HITS and moments - seen['Z'][0] >= 3: why = 'enough was seen'; break
print('ENDED since', why)
ending.set()
print(f'MOMENTS {moments}, each another one {len(numbers_seen)} | versions replaced meanwhile', int(psql('select count(*) from z_places.writes')) - before, f'by {N} writers over {len(few)} documents | moments with documents behind {with_behind}, at most {most} at once | moments in which the search finds one of them {hit} | the errors of the writers:', {e: errors.count(e) for e in set(errors)})
print('EACH KIND, most documents found:', per); print('THE LONGEST MOMENT of each kind, all forms together, s:', {k: round(v, 1) for k, v in took.items()})
for f in FORMS_: print(f'FORM {f}{" (control: does not ask the version)" if f == "Z" else ""}: as today in {seen[f][0]} of {moments} moments | documents that differ {seen[f][1]}, of them behind {seen[f][2]}')
print('AFTER IT, at rest, the replaced documents:', psql("""with f as (select d.artifact_id, d.words_no, d.words_version = d.number as fresh, length(d.search) as words, (select coalesce(sum(coalesce(array_length(u.positions, 1), 0)), 0) from unnest(d.search) u) as places from z_places.documents d join z_places.few using (artifact_id)),
  r as (select no, count(distinct word) as words, sum(case when places = '' then 0 else array_length(string_to_array(places, ','), 1) end) as places from z_places.document_words where no in (select words_no from f) group by no)
  select count(*), 'behind', count(*) filter (where not fresh), 'of the others with other rows than their words', count(*) filter (where fresh and (coalesce(r.words, 0) <> f.words or coalesce(r.places, 0) <> f.places)) from f left join r on r.no = f.words_no""").strip().replace('\t', ' '), '| numbers whose rows no document holds', lost(), 'and before the writers', lost_before, '| a writer found the lease taken', psql(f"select count(*) from z_places.leased where at >= '{stamp}'").strip(), 'times')
LOST = lost() > lost_before
psql('drop procedure z_places.write_version_held'); psql('drop table z_places.others, z_places.few'); psql('vacuum z_places.document_words'); psql('vacuum (analyze) z_places.documents'); print('the words and the documents are vacuumed, so what follows begins clean')
wrong = sum(seen[f][0] != moments for f in FORMS_ if f != 'Z') + LOST; weak = moments - seen['Z'][0] < 3 or moments < ENOUGH or hit < HITS
print('A FORM IS WRONG, or a writer left rows that no document holds' if wrong else 'PROVES NOTHING: the control was not seen, or too few moments met a document behind' if weak else 'EVERY FORM IS AS TODAY IN EVERY MOMENT'); sys.exit(1 if wrong else 2 if weak else 0)
