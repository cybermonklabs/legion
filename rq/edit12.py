s=open('merge11.py').read()
s=s.replace("H=open(R+'head').read().strip()","H=open(R+'head14fix').read().strip()",1)
a=s.index("S='packages/envoy/cmd/dispatch-seed/'"); b=s.index("assert set(fixed)|set(deleted)")
new='''F='bazel/casecap/fragments/packages/envoy/internal/dispatch/store/store_test.tsv'
for p in (F,'bazel/test-case-exceptions.tsv'):
    o,m,h=(show(c,p).split('\\n') for c in (O,N,H)); gone=set(o)-set(h); mine=[l for l in h if l and l not in set(o)]; assert not mine,mine[:3]
    left=[l for l in m if l not in gone]; print(p,'main',len(m),'mine took',len(gone),'left',len(left)); fixed[p]='\\n'.join(left)
def first_then_mine(x):
    def f(a,b):
        i=b.index(x); return b[:i]+a
    return f
conflict('packages/dispatch/e2e/document-delete-processes.ts',first_then_mine('  "refs-forms-one-source"'))
conflict('packages/envoy/cmd/dispatch/multiprocess_test.go',first_then_mine('\\t\\t{"refs-forms-one-source"'))
conflict(D+'store/pool.go',first_then_mine('//   - refs-forms-one-source'))
conflict(D+'store/migration_locks_test.go',lambda a,b: b+'\\t\\t},\\n'+a)
deleted=[]; extra=[]
'''
s=s[:a]+new+s[b:]
i=s.index("msg='''"); j=s.index("Omp-Session")
s=s[:i]+"""msg='''Merge main into legion/INFRA-10507.ref-queues

Both sides stand. The lists of leases name main's new object pass and this
branch's one lease of the forms. The lists of case limits are main's without
the tests that this branch deleted.

"""+s[j:]
open('merge12.py','w').write(s)
