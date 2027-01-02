import os, re, subprocess, sys
mig, dsn = sys.argv[1], sys.argv[2]
ups = sorted(f for f in os.listdir(mig) if f.endswith('.up.sql'))
bases = [f for f in ups if 'baseline' in f]
base = bases[-1]
covered = set(re.findall(r'^-- pgmigrate:covers (\S+)', open(os.path.join(mig, base)).read(), re.M))
todo = [base] + [f for f in ups if f not in covered and f not in bases]
print(base, len(covered), 'covered;', len(todo), 'to run')
def q(sql):
    r=subprocess.run(['psql', dsn, '-X', '-q', '-v', 'ON_ERROR_STOP=1', '-c', sql], capture_output=True, text=True)
    if r.returncode: print(r.stderr); sys.exit(1)
q("create table if not exists public.schema_migrations(version bigint primary key, name text, checksum text, applied_at timestamptz default now())")
q("insert into public.schema_migrations(version,name) values " + ",".join("(%d,'%s')" % (int(c.split('_')[0]), c) for c in covered) + " on conflict do nothing")
for f in todo:
    p = os.path.join(mig, f)
    first = open(p).readline().strip()
    args = ['psql', dsn, '-X', '-q', '-v', 'ON_ERROR_STOP=1', '-f', p]
    if first != '-- pgmigrate:non-transactional': args.insert(4, '-1')
    r = subprocess.run(args, capture_output=True, text=True, env=dict(os.environ, PGOPTIONS='-c client_min_messages=error'))
    if r.returncode:
        print('FAILED', f, r.stderr[:1500]); sys.exit(1)
    q("insert into public.schema_migrations(version,name) values (%d,'%s') on conflict do nothing" % (int(f.split('_')[0]), f))
print('done')
