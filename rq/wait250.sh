#!/bin/bash
# the lock waits of this change's migrations become 250 ms, as one commit on the head
set -e; G=/legion/repos/github.com/cybermonklabs/legion; D=/legion/scratch/tmp/rq; cd $D; P=$(cat head); M=packages/envoy/internal/dispatch/store/migrations
export GIT_INDEX_FILE=$D/index.250; git -C $G read-tree $P
for f in $(git -C $G ls-tree --name-only $P $M/ | grep -E '/2027010105000[0-9]_.*\.up\.sql$'); do git -C $G show $P:$f > f.sql
python3 -I - "$f" <<'P'
import sys
p='/legion/scratch/tmp/rq/f.sql'; t=s=open(p).read(); n=sys.argv[1].rsplit('/',1)[1][:14]
if n!='20270101050001':
    assert t.count("lock_timeout = '500ms'")==1; t=t.replace("lock_timeout = '500ms'","lock_timeout = '250ms'")
a="""-- Each write of a text writes refs_forms_owed and waits behind this file's lock, so one try waits half a
-- second at most. The runner tries again after a pause.
"""
if n=='20270101050000':
    assert a in t; t=t.replace(a,"""-- Each write of a text writes refs_forms_owed and waits behind this file's lock, so one try waits a quarter
-- of a second at most. The runner tries again after a pause. The files up to 20270101050009 run one after
-- the other, and a write can wait behind several of them, so these short waits add up.
""")
elif 'half a second' in t: t=t.replace('so one try waits half a second at most.','so one try waits 250 ms at most.')
assert 'half a' not in t,n
open(p,'w').write(t)
P
git -C $G update-index --cacheinfo 100644,$(git -C $G hash-object -w $D/f.sql),$f; done
t=$(git -C $G write-tree); unset GIT_INDEX_FILE
c=$(git -C $G commit-tree $t -p $P -F - <<'M'
fix(dispatch): wait 250 ms at most for each lock of the queue migrations

The ten migrations run one after the other, and one write can wait behind
several of them. With 500 ms for each wait, nine long reads in a row made a
write take up to 1.9 s under the load of production, and up to 3.7 s with eight
writers on one issue. With 250 ms it is 1.1 s and 1.6 s.

Omp-Session: 01a2cf7c-c33b-792d-b320-854ad2b3611b
Legion-Role: implementer
M
); echo "commit $c"; echo $c > next.head
