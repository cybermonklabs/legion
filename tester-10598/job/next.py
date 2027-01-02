import subprocess,os
B='packages/envoy/internal/dispatch/store/cmd/baseline/'
def run(what,rx):
    r=subprocess.run(['go','-C','packages/envoy','test','-v','-tags','testhooks','-count=1','-timeout','20m','./internal/dispatch/store/cmd/baseline','-run',rx],capture_output=True,text=True)
    print('@@',what,'| exit',r.returncode,flush=True)
    for l in (r.stdout+r.stderr).split('\n'):
        if l.startswith('ZZ') or '--- FAIL' in l or '--- PASS' in l or 'passes its assertion' in l or '.go:' in l and ': undefined' in l: print('@@  ',l[:420],flush=True)
BOTH='^(TestZZNextFile|TestAClockTimeLiesInTheRunOfAFileThatWroteIt)$'
run('the head',BOTH)
v=open(B+'varying.go').read(); old='coalesce((select min(later.applied_at) from public.schema_migrations later where later.applied_at > m.applied_at), " + end + ")'
assert v.count(old)==1
broken=v.replace(old,'" + end + "')
open(B+'varying.go','w').write(broken)
run('M15: no next file ends a run',BOTH)
t=open(B+'varying_test.go').read()
o="update schema_migrations set applied_at = applied_at + interval '1 hour' where version > 3; update clocked_t set at = at + interval '30 minutes' where id = 2"
assert t.count(o)==1
open(B+'varying_test.go','w').write(t.replace(o,"update schema_migrations set applied_at = applied_at - interval '1 hour' where version <= 3; update clocked_t set at = at - interval '1 hour'; update clocked_t set at = at + interval '30 minutes' where id = 2"))
run('M15 with the times of that test moved into the past','^TestAClockTimeLiesInTheRunOfAFileThatWroteIt$')
open(B+'varying.go','w').write(v)
run('the head with the times of that test moved into the past','^TestAClockTimeLiesInTheRunOfAFileThatWroteIt$')
