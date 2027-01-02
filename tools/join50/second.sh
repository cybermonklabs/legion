#!/usr/bin/env bash
# second.sh <new head of #17019>: merges it into the second part (join49/second.sha); writes join50/second.sha.
set -euo pipefail; cd /legion/scratch/tmp/edit-size.EMSQLO; unset GIT_INDEX_FILE GIT_NO_LAZY_FETCH; G="git -C push-clone.git"; D=packages/envoy/internal/dispatch/docs
H=$1; P=$(cat join49/second.sha); T=$($G merge-tree --write-tree --name-only $H $P | sed -n 1p || true); mkdir -p join50/sin join50/sout; rm -f join50/sin/* join50/sout/*
for n in two_process_measure_test compaction_large_test owed_parts_test; do $G show $T:$D/$n.go > join50/sin/$n.go; done
python3 -I - <<'P'
import re,pathlib
I,O=pathlib.Path('join50/sin'),pathlib.Path('join50/sout')
def sub(s,*pairs):
    for a,b in pairs:
        assert s.count(a)==1,(s.count(a),a[:110]); s=s.replace(a,b)
    return s
s=(I/'two_process_measure_test.go').read_text()
hs=re.findall(r'<<<<<<< [0-9a-f]{40}\n(.*?)=======\n(.*?)>>>>>>> [0-9a-f]{40}\n',s,re.S); assert len(hs)==4,len(hs)
ans=['',
'''			parks := slices.Contains([]string{awaited, awaitedBold, awaitedRemoval}, c.pageRetypes)
			waits := parks || c.pageRetypes == idAndAwaited
			ontoCopy := c.order == ontoOpenCopy || c.order == ontoStoredCopy
			agentsEdit := model.EditOp{Op: "replace", Find: c.agentReplaces, With: agentsText}
''','',hs[3][0][:hs[3][0].index('			parts := int64(1)\n')]]
it=iter(ans); s=re.sub(r'<<<<<<< [0-9a-f]{40}\n.*?>>>>>>> [0-9a-f]{40}\n',lambda m:next(it),s,flags=re.S)
s=sub(s,
 ('		twoIDs         = "the plan\'s id and the id of the agent\'s heading"\n',''),
 ('		resentID       = "another id for the agent\'s heading, which the page sends twice"\n',''),
 ("		{name: \"the page sets a heading's id in one update with one that waits for the agent's heading\", order: behind, pageRetypes: twoIDs, changed: true},\n",''),
 ('''				sends := 1
				if c.pageRetypes == resentID {
					sends = 2
				}
				for range sends {
					if err := crdt.ApplyUpdateV1(room, update, pageOrigin); err != nil {
						t.Fatalf("the page's edit: %v", err)
					}
				}
''','''				if err := crdt.ApplyUpdateV1(room, update, pageOrigin); err != nil {
					t.Fatalf("the page's edit: %v", err)
				}
'''),
 ('''			case idAndAwaited, twoIDs:
				id := transactedEdit(t, room, setHeadingID("plan"))
				edit := replaceRun(agentsText, strings.TrimSuffix(agentsText, ".")+", bob.")
				if c.pageRetypes == twoIDs {
					edit = setLastHeadingID("agents-plan")
				}
				merged, err := crdt.MergeUpdatesV1(id, transactedEdit(t, agent.srv.GetDoc(document), edit))
''','''			case idAndAwaited:
				id := transactedEdit(t, room, setHeadingID("plan"))
				text := transactedEdit(t, agent.srv.GetDoc(document), replaceRun(agentsText, strings.TrimSuffix(agentsText, ".")+", bob."))
				merged, err := crdt.MergeUpdatesV1(id, text)
'''),
 ('		return state.parked[len(state.parked)-1].update.unmeasuredCredit != nil\n','		return state.parked[len(state.parked)-1].class.unmeasuredCredit != nil\n'))
assert not re.search(r'awaitedID|replacedID|resentID|twoIDs|<<<<|>>>>',s)
(O/'two_process_measure_test.go').write_text(s)
(O/'compaction_large_test.go').write_text(sub((I/'compaction_large_test.go').read_text(),('room, lettersWithGaps(client, count, count), nil)','room, BrowserUpdate{Update: lettersWithGaps(client, count, count)})')))
(O/'owed_parts_test.go').write_text(sub((I/'owed_parts_test.go').read_text(),('room, f.update, arrivedMessage(ranges, deletes, &messageSize{}).record)','room, BrowserUpdate{Update: f.update, message: arrivedMessage(ranges, deletes, &messageSize{}).record})')))
P
n=$(gofmt -l join50/sout/*.go); [[ -z $n ]] || { echo "gofmt $n"; exit 1; }
cat > join50/second.msg <<'M'
Merge the first part's new head into the second part (INFRA-7364)

Omp-Session: 01a2c09a-68b8-71e6-b718-24508eef5626
Legion-Role: implementer
M
X=$PWD/join50/index.second; rm -f $X; GIT_INDEX_FILE=$X $G read-tree $T
for f in join50/sout/*.go; do echo "100644 $($G hash-object -w "$PWD/$f")	$D/$(basename "$f")"; done | GIT_INDEX_FILE=$X $G update-index --index-info
W=$(GIT_INDEX_FILE=$X $G write-tree)
export GIT_AUTHOR_NAME="$($G log -1 --format=%an $H)" GIT_AUTHOR_EMAIL="$($G log -1 --format=%ae $H)" GIT_COMMITTER_NAME="$($G log -1 --format=%cn $H)" GIT_COMMITTER_EMAIL="$($G log -1 --format=%ce $H)"
$G commit-tree $W -p $P -p $H -F $PWD/join50/second.msg | tee join50/second.sha
