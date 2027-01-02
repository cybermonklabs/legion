"""prepare-a.py <list> <folder> db=: gives a database of 1 January the columns, the functions and the index that the program's statement of 2 January names (prepare-a.sql), and says what it adds."""
import os, subprocess, sys, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db'])); HERE = os.path.dirname(os.path.abspath(__file__))
def psql(text):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1'], input=text, capture_output=True, text=True)
    if g.returncode: print('PROVES NOTHING: a statement failed:', g.stderr[:400], flush=True); sys.exit(2)
    return g.stdout.strip()
COLS = "select count(*) from information_schema.columns where table_schema = 'public' and table_name in ('comments', 'messages')"
was = psql(COLS); psql(open(os.path.join(HERE, 'prepare-a.sql')).read()); print('PREPARED: columns of comments and messages', was, 'before,', psql(COLS), 'now | versions without words', psql('select count(*) from public.artifact_versions where search is null and mime is null'), flush=True)
