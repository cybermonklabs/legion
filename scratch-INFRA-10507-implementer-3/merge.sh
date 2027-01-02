#!/usr/bin/env bash
set -euo pipefail
D=$TMPDIR/ds; cd /legion/workspaces/cybermonklabs/legion/infra-10507.daemon-step
K=4523fb85a4aa86f3a1d6a5ed8bf0808d4c8542a1; S=3649c04d487fed345185a6fe4882faab882979d1; X=packages/daemon/cmd/migration-rollback-check
T=$(head -1 $D/mt2.out); mkdir -p $D/r3; git show $T:$X/rollback_test.go > $D/r3/rollback_test.go
python3 -I - $D/r3/rollback_test.go <<'P'
import sys,re
p=sys.argv[1]; s=open(p).read()
hunks=list(re.finditer(r'<<<<<<< [0-9a-f]{40}\n(.*?)=======\n(.*?)>>>>>>> [0-9a-f]{40}\n',s,re.S))
assert len(hunks)==2
comment='''// a record's migration, with that record alone and a previous commit whose daemon reads claims and holds
// each of the record's words. For a compiled-in record the migration is the one this commit embeds; for
// the probe's record it is probeSQL.
'''
ours,mine=hunks[1].group(1),hunks[1].group(2)
last='\t\tgitRepository(t, claimsReader, map[string]string{path: list[i].SQL})\n'
mylast='\t\tgitRepository(t, audited, map[string]string{record.path: list[i].SQL})\n'
assert ours.count(last)==1 and mine.count(mylast)==1
body=ours.replace(last,'')+mine.replace(mylast,'\t\tgitRepository(t, audited, map[string]string{path: list[i].SQL})\n')
s=s[:hunks[0].start()]+comment+s[hunks[0].end():hunks[1].start()]+body+s[hunks[1].end():]
open(p,'w').write(s)
P
! grep -nE '^(<<<<<<<|=======|>>>>>>>)' $D/r3/rollback_test.go
echo "gofmt: [$(gofmt -l $D/r3)]"; grep -nE '^	"(maps|slices|strings)"' $D/r3/rollback_test.go
export GIT_INDEX_FILE=$D/r3.index; rm -f $GIT_INDEX_FILE; git read-tree $T
git update-index --cacheinfo "100644,$(git hash-object -w $D/r3/rollback_test.go),$X/rollback_test.go"
printf 'Merge legion/INFRA-10507.step-values into legion/INFRA-10507.daemon-step (INFRA-10507)\n\nThe test of each shipped record keeps the check of the record path and puts the words of the record\ninto the repository that it makes.\n\nOmp-Session: 01a2d44b-a54a-7858-a89c-0e3837eac146\nLegion-Role: implementer\n' > $D/merge-msg.txt
C=$(git commit-tree $(git write-tree) -p $K -p $S -F $D/merge-msg.txt); echo $C > $D/merge.commit; echo "merge $C"
git diff --shortstat $S $C; git diff --name-only $S $C | sort | diff - <(cut -f2 $D/files.txt | sort) && echo "the same 33 paths against #20252's head"
echo "the change, before and after the merge:"; diff <(git diff 84b6fc4112afe8742fc174e6369f217b77972009 $K -- . | grep -E '^[-+]' | grep -vE '^(\+\+\+|---)') <(git diff $S $C -- . | grep -E '^[-+]' | grep -vE '^(\+\+\+|---)') || true
grep -rnE 'taskwayRecord|taskwaySQL' $D/r3/rollback_test.go | head -3 || true
