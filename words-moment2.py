"""words-moment2.py, run by words.py with early=words-moment2.py: every form in one transaction while writers replace versions without a pause.
Each replacement gives a document the words of quite another document, and several writers take the same few documents, so a form that reads rows of another version shows it.
options: writers=<4> documents=<200, those that are replaced> seconds=<240, at most> enough=<45, moments after which it may end earlier, once 30 of them met a document behind>
The writers end with the script, whatever ends it."""
import random, threading
N = int(opt.get('writers', 4)); DOCS = int(opt.get('documents', 200)); SECONDS = float(opt.get('seconds', 240)); ENOUGH = int(opt.get('enough', 45))
source = open(os.path.join(HERE, 'words-step.py')).read(); psql(re.search(r'PROCEDURES = r"""(.*?)"""', source, re.S).group(1))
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
def writer(k):
    pick = random.Random(k); p = subprocess.Popen(['psql', dsn, '-XqAt'], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True); i = k * 1000003
    drain = threading.Thread(target=lambda: [errors.append(re.sub(r'[^A-Za-z ]+', ' ', l)[:90]) for l in p.stderr if 'ERROR' in l], daemon=True); drain.start()
    while not ending.is_set(): p.stdin.write(''.join(f"call z_places.write_version('{pick.choice(few)}', {i + j});\n" for j in range(5))); p.stdin.write("select 1;\n"); p.stdin.flush(); i += 5; p.stdout.readline()  # the next five wait for these, so nothing is queued when the script ends
    p.stdin.close(); p.wait(); drain.join()
def moment(r):
    both = lambda x: prepared(x, r, "select coalesce(jsonb_object_agg(m.id::text, jsonb_build_array(m.r::text, m.created_at::text)), '{}')").replace('z_d(', 'z_d_' + x + '(') + f"execute z_d_{x}({args(r)[1]});\n"
    got = psql(BEGIN + ''.join(both(x) for x in ['A'] + FORMS_) + "select coalesce(jsonb_object_agg(artifact_id::text, jsonb_build_array(number, words_version, words_no)) filter (where words_version is distinct from number), '{}'), sum(number) from z_places.documents;\nrollback;\n").strip('\n').split('\n')
    last_ = got[-1].split('\t'); return [json.loads(x) for x in got[:-1]], json.loads(last_[0]), int(last_[1])
lost = lambda: int(psql("select count(*) from (select distinct no from z_places.document_words) w where not exists (select from z_places.documents d where d.words_no = w.no)"))
lost_before = lost(); stamp = psql('select clock_timestamp()').strip()
before = int(psql('select count(*) from z_places.writes')); T = [threading.Thread(target=writer, args=(k,), daemon=True) for k in range(1, N + 1)]; [t.start() for t in T]; began = time.time(); per = {k: 0 for k, _ in asked}
while time.time() - began < SECONDS and not (moments >= ENOUGH and hit >= 30):
    for kind, r in asked:
        if time.time() - began >= SECONDS and moments >= len(asked): break
        t = time.time();         all_, behind, number = moment(r); a = all_[0]; moments += 1; took[kind] = max(took.get(kind, 0), time.time() - t); numbers_seen.add(number); with_behind += bool(behind); most = max(most, len(behind)); hit += any(x in a for x in behind); found += len(a); per[kind] = max(per[kind], len(a))
        for f, b in zip(FORMS_, all_[1:]):
            odd = [x for x in a.keys() | b.keys() if a.get(x) != b.get(x)]; seen[f][0] += not odd; seen[f][1] += len(odd); seen[f][2] += sum(x in behind for x in odd)
            if odd and f != 'Z' and seen[f][1] - len(odd) < 5: print('ONE THAT DIFFERS', f, kind, odd[0][:8], 'today', a.get(odd[0]), 'here', b.get(odd[0]), 'number, words_version, words_no', behind.get(odd[0]), flush=True)
ending.set(); [t.join() for t in T]
print(f'MOMENTS {moments}, each another one {len(numbers_seen)} | versions replaced meanwhile', int(psql('select count(*) from z_places.writes')) - before, f'by {N} writers over {len(few)} documents | moments with documents behind {with_behind}, at most {most} at once | moments in which the search finds one of them {hit} | the errors of the writers:', {e: errors.count(e) for e in set(errors)})
print('EACH KIND, most documents found:', per); print('THE LONGEST MOMENT of each kind, all forms together, s:', {k: round(v, 1) for k, v in took.items()})
for f in FORMS_: print(f'FORM {f}{" (control: does not ask the version)" if f == "Z" else ""}: as today in {seen[f][0]} of {moments} moments | documents that differ {seen[f][1]}, of them behind {seen[f][2]}')
print('AFTER IT, at rest, the replaced documents:', psql("""with f as (select d.artifact_id, d.words_no, d.words_version = d.number as fresh, length(d.search) as words, (select coalesce(sum(coalesce(array_length(u.positions, 1), 0)), 0) from unnest(d.search) u) as places from z_places.documents d join z_places.few using (artifact_id)),
  r as (select no, count(distinct word) as words, sum(case when places = '' then 0 else array_length(string_to_array(places, ','), 1) end) as places from z_places.document_words where no in (select words_no from f) group by no)
  select count(*), 'behind', count(*) filter (where not fresh), 'of the others with other rows than their words', count(*) filter (where fresh and (coalesce(r.words, 0) <> f.words or coalesce(r.places, 0) <> f.places)) from f left join r on r.no = f.words_no""").strip().replace('\t', ' '), '| numbers whose rows no document holds', lost(), 'and before the writers', lost_before, '| a writer found the lease taken', psql(f"select count(*) from z_places.leased where at >= '{stamp}'").strip(), 'times')
LOST = lost() > lost_before
psql('drop table z_places.others, z_places.few'); psql('vacuum z_places.document_words'); psql('vacuum (analyze) z_places.documents'); print('the words and the documents are vacuumed, so what follows begins clean')
wrong = sum(seen[f][0] != moments for f in FORMS_ if f != 'Z') + LOST; weak = seen['Z'][0] == moments or hit < 20
print('PROVES NOTHING: the control was not seen, or too few moments met a document behind' if weak else 'A FORM IS WRONG, or a writer left rows that no document holds' if wrong else 'EVERY FORM IS AS TODAY IN EVERY MOMENT'); sys.exit(2 if weak else 1 if wrong else 0)
