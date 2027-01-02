"""unprepare-a.py <list> <folder> db= [with=<database of an older schema>]: takes back what prepare-a.sql gave a database by hand, so that the program's own migrations can make it. Stops, changing nothing, where a column holds a value, where the older database has it too, or where anything but the named index stands on it."""
import os, re, subprocess, sys, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); HERE = os.path.dirname(os.path.abspath(__file__))
def psql(text, db=opt['db']):
    g = subprocess.run(['psql', U.urlunsplit(p._replace(path='/' + db)), '-XAtq', '-v', 'ON_ERROR_STOP=1'], input=text, capture_output=True, text=True)
    if g.returncode: print('PROVES NOTHING: a statement failed:', g.stderr[:400], flush=True); sys.exit(2)
    return g.stdout.strip()
def stop(why): print('PROVES NOTHING, nothing was changed:', why, flush=True); sys.exit(2)
text = re.sub(r'--[^\n]*', '', open(os.path.join(HERE, 'prepare-a.sql')).read()); made = []
for part in re.findall(r'alter table public\.(\w+)([^;]*);', text): made += [(part[0], c) for c in re.findall(r'add column if not exists (\w+)', part[1])]
if len(made) < 10: stop(f'only {len(made)} columns found in prepare-a.sql')
have = {tuple(l.split('|')) for l in psql("select table_name, column_name from information_schema.columns where table_schema = 'public'").splitlines()}
there = [m for m in made if m in have]; print(f'HAND-MADE: {len(made)} columns named, {len(there)} stand here', flush=True)
if opt.get('with'):
    old = {tuple(l.split('|')) for l in psql("select table_name, column_name from information_schema.columns where table_schema = 'public'", opt['with']).splitlines()}; both = [m for m in made if m in old]
    print(f"IN {opt['with']}: {len(both)} of them", flush=True)
    if both: stop('the older schema has ' + ', '.join('.'.join(m) for m in both))
for t in sorted({m[0] for m in there}):
    full = psql(f"select count(*) from public.{t} where " + ' or '.join(f'{c} is not null' for a, c in there if a == t))
    if full != '0': stop(f'{full} rows of {t} hold a value in them')
lean = psql("select count(*) from pg_depend d join pg_attribute a on a.attrelid = d.refobjid and a.attnum = d.refobjsubid where d.refclassid = 'pg_class'::regclass and d.deptype <> 'i' and (a.attrelid::regclass::text, a.attname) in (" + ', '.join(f"('{t}', '{c}')" for t, c in there) + ')') if there else '0'
if lean != '0': stop(f'{lean} things stand on these columns')
psql("set lock_timeout = '60s'; begin; drop index if exists public.artifact_versions_without_words; drop function if exists public.document_version_words(text); drop function if exists public.session_addressed_visible(text, jsonb); " + ' '.join(f'alter table public.{t} drop column {c};' for t, c in there) + ' commit;')
left = {tuple(l.split('|')) for l in psql("select table_name, column_name from information_schema.columns where table_schema = 'public'").splitlines()} & set(made)
rest = psql("select count(*) from pg_proc where pronamespace = 'public'::regnamespace and proname in ('document_version_words', 'session_addressed_visible')") + ' functions, ' + psql("select count(*) from pg_class where relname = 'artifact_versions_without_words'") + ' index'
print(f'TAKEN BACK: {len(there)} columns, {len(left)} left | {rest} of that name left'); sys.exit(2 if left or rest != '0 functions, 0 index' else 0)
