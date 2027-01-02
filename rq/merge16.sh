set -e
G=/legion/repos/github.com/cybermonklabs/legion; cd /legion/scratch/tmp/rq
N=$(git -C $G rev-parse refs/rq/main2); H=$(cat mergehead); T=$(head -1 mt2.txt); S=packages/envoy/internal/dispatch/store
export GIT_INDEX_FILE=/legion/scratch/tmp/rq/m16.index; rm -f $GIT_INDEX_FILE; git -C $G read-tree $T
put() { B=$(git -C $G hash-object -w --path "$1" "/legion/scratch/tmp/rq/$2"); git -C $G update-index --cacheinfo 100644,$B,"$1"; }
git -C $G show $T:packages/dispatch/e2e/reset.ts > m16.reset.ts; git -C $G show $T:$S/migration_locks_test.go > m16.locks.go; git -C $G show $T:$S/testdata/lock_form_migrations.txt > m16.forms.txt
git -C $G show $N:$S/pool.go > m16.pool.go; git -C $G show $N:$S/pool_leases.go > m16.leases.go
python3 -I - <<'P'
import re
d='/legion/scratch/tmp/rq/m16.'
pat=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def one(f,fn):
    t=open(d+f).read(); m=pat.findall(t); assert len(m)==1,(f,len(m)); t=pat.sub(lambda m:fn(m[1],m[2]),t); assert '<<<<' not in t and '>>>>' not in t; open(d+f,'w').write(t)
one('reset.ts',lambda a,b:(a+b).replace('  // kept for one release: decisions-ref-repair\n',''))
one('locks.go',lambda a,b:a+'\t\t},\n'+b)
one('forms.txt',lambda a,b:a+b)
t=open(d+'leases.go').read()
a='''//   - refs-forms-one-source: the reference forms drain (docs.RefsFormsLease), at the block index's
//     pace, on a goroutine of its own, one lease for its five live queues and two bootstrap
//     queues and one pass of each active queue per tick.
'''
assert t.count(a)==1
open(d+'leases.go','w').write(t.replace(a,'''//   - refs-forms-scope: the reference forms drain (docs.RefsFormsLease), at the block index's
//     pace, on a goroutine of its own.
'''))
P
gofmt -l m16.locks.go m16.leases.go m16.pool.go
put packages/dispatch/e2e/reset.ts m16.reset.ts; put $S/migration_locks_test.go m16.locks.go; put $S/testdata/lock_form_migrations.txt m16.forms.txt; put $S/pool.go m16.pool.go; put $S/pool_leases.go m16.leases.go
TREE=$(git -C $G write-tree); unset GIT_INDEX_FILE
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
C=$(printf '%s\n\n%s\n\n%s\n%s\n' "Merge main into legion/INFRA-10507.ref-queues" "main moved the list of leases from store/pool.go to store/pool_leases.go, so the change of the lease refs-forms-scope stands there. The lists of locks and of lock forms keep the rows of both." "Omp-Session: 01a2cf7c-c33b-792d-b320-854ad2b3611b" "Legion-Role: implementer" | git -C $G commit-tree $TREE -p $H -p $N)
echo $C > mergehead16; echo merge $C; git -C $G diff --shortstat $N $C
git -C $G grep -nE 'jobRefsFormsReconciliation' $C -- packages/envoy/cmd/dispatch | sed 's/^[^:]*://' | cut -c1-150
sed -n 150,166p m16.reset.ts
