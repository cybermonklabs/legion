#!/usr/bin/env bash
# start-own.sh <commit file> <log name>
S=/legion/scratch/tmp/bc; H=$(cat $S/$1); OLD=$(cat $S/C9)
R=$(gzip -9c $S/proof/own.sh | base64 -w0); F=$(base64 -w0 $S/jobfilter.py)
NEW='TestAPassIndexesTheTextOfAVersion|TestAPassKeepsTheRowsOfAVersion|TestABlockWhoseWordsNothingElseHolds'
DOCS="$NEW|TestEachIndexStepWaits|CloseOfADeletedRoom|UnlockedRoomCloses|LastBatchIsNotStopped|StepThatEnds|ThreeEnds|OnlyACompleteIndex|TryWindow|BackgroundLock|TestBlockIndex|TestHeldVersionBlocks|TestClosedVersionBlocks|BackgroundPassesAnswer|IssueCloseIsReread|EditNotice|ReadsLocks|OwnerLock"
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $H --title "INFRA-7364 background-callers: own tests at ${H:0:8}" --out $S/jobs/$2.log \
	--request-limits --cpus 12 --mem 32Gi --work-disk 60Gi --postgres-cpus 6 --postgres-mem 8Gi --postgres-data-disk 40Gi --deadline 7200 \
	--sh "export OLDPASS=$OLD DOCS='$DOCS' NEWTESTS='$NEW' FILTER=$F; echo $R | base64 -d | gzip -d > /tmp/own.sh; bash /tmp/own.sh" > $S/jobs/$2.err 2>&1
