#!/usr/bin/env bash
# start-own12.sh <commit file> <log name>
S=/legion/scratch/tmp/bc; H=$(cat $S/$1)
R=$(gzip -9c $S/proof/fix15.sh | base64 -w0); F=$(base64 -w0 $S/jobfilter.py)
NEW='TestAPassIndexesTheTextOfAVersion|TestAPassKeepsTheRowsOfAVersion|TestABlockWhoseWordsNothingElseHolds'
DOCS="$NEW|TestEachIndexStepWaits|CloseOfADeletedRoom|UnlockedRoomCloses|LastBatchIsNotStopped|StepThatEnds|ThreeEnds|OnlyACompleteIndex|TooSlowAtEachSize|ListedBlocks|EventCursorWaits|ObjectPassStaysOwed|BackgroundLock|TestBlockIndex|TestHeldVersionBlocks|TestClosedVersionBlocks|BackgroundPassesAnswer|ReadsLocks|OwnerLock|Window|Retire|FormsDrain|Scope|OneSource|TransactionSchema"
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $H --title "INFRA-7364 background-callers: repaired tests at ${H:0:8}" --out $S/jobs/$2.log \
	--request-limits --cpus 14 --mem 48Gi --work-disk 60Gi --postgres-cpus 6 --postgres-mem 8Gi --postgres-data-disk 40Gi --deadline 9000 \
	--sh "export DOCS='$DOCS' NEWTESTS='$NEW' FILTER=$F; echo $R | base64 -d | gzip -d > /tmp/own.sh; bash /tmp/own.sh" > $S/jobs/$2.err 2>&1
