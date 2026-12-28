set -euo pipefail
umask 077
out=/work/w7
mkdir -p "$out"
[[ $(git rev-parse HEAD) == 9b79388431f8951b42a87f7a585f4ce8e85188b9 ]]
[[ $(git rev-parse HEAD^{tree}) == b8ca4e2ff836ecffc07dcad9a81ebba27bb7e1e2 ]]
git diff --exit-code HEAD
printf 'Access parent %s\n' "$(git rev-parse HEAD)" | tee "$out/source.txt"
git apply --index --binary "$RT_INPUTS/w7.patch"
[[ $(git write-tree) == c2929d22f6beeed810ff64e51169f0a9c6a31ebf ]]
printf 'W7 tree %s\n' "$(git write-tree)" | tee -a "$out/source.txt"
sha256sum "$RT_INPUTS/w7.patch" | tee -a "$out/source.txt"
df -B1 /work | tee "$out/scratch-start.txt"
python3 - "$out" "$RT_INPUTS" <<'PY'
import pathlib,sys,json
out,inputs=map(pathlib.Path,sys.argv[1:])
p=pathlib.Path('packages/envoy/internal/dispatch/api/w7_policy_pair_test.go').resolve()
assert not p.exists()
for key in ('fillpair','priority'):
    (out/(key+'.json')).write_text(json.dumps({'Replace':{str(p):str(inputs/(key+'.go'))}}))
PY
rc=0
migration=packages/envoy/internal/dispatch/store/migrations/20261227113804_issue_order_values.up.sql
cp "$migration" "$out/order-fixed.sql"
python3 - "$migration" <<'PY'
import pathlib,sys
path=pathlib.Path(sys.argv[1]); text=path.read_text()
needle="priority_members_trigger_lock('issue_order_on_change', false)"
assert text.count(needle)==1
path.write_text(text.replace(needle,"priority_members_lock()"))
PY
if (cd packages/envoy && go test -p 4 -count=1 -parallel 1 -timeout=8m -v -run '^TestIssueOrderRefreshSharesThePriorityWriterLock$' ./internal/dispatch/api) 2>&1 | tee "$out/lock-red.log"; then
  echo 'original exclusive lock unexpectedly allowed the second writer'
  rc=1
fi
cp "$out/order-fixed.sql" "$migration"
git diff --exit-code -- "$migration"
grep -Fq 'order refresh blocked by an ordinary priority writer' "$out/lock-red.log" || rc=1
grep -Fq '55P03' "$out/lock-red.log" || rc=1
(cd packages/envoy && go test -p 4 -count=1 -parallel 1 -timeout=8m -v -run '^TestIssueOrderRefreshSharesThePriorityWriterLock$' ./internal/dispatch/api) 2>&1 | tee "$out/lock-green.log" || rc=$?
grep -q '^--- PASS: TestIssueOrderRefreshSharesThePriorityWriterLock ' "$out/lock-green.log" || rc=1
python3 - "$out" <<'PY'
import pathlib,sys,json
out=pathlib.Path(sys.argv[1]); original=pathlib.Path('packages/envoy/internal/dispatch/api/issue_order_values_test.go').resolve(); src=original.read_text(); needle='\tcheck(0)'; assert src.count(needle)==2
bad=out/'stale.go'; bad.write_text(src.replace(needle,'\tseedExec(t, database, "inject a stale copy", `update issue_resolved set rank=null where issue_key=\'AA-1\'`)\n'+needle,1))
(out/'stale.json').write_text(json.dumps({'Replace':{str(original):str(bad)}}))
PY
if (cd packages/envoy && go test -overlay="$out/stale.json" -p 4 -count=1 -timeout=9m -v -run '^TestIssueResolvedCopiesFollowIssues$' ./internal/dispatch/api) 2>&1 | tee "$out/control.log"; then echo 'stale copy unexpectedly accepted'; rc=1; fi
grep -q 'matched 1 of 2 stored issue rows at P0' "$out/control.log" || rc=1
python3 - "$out" <<'PY'
import json,pathlib,sys
out=pathlib.Path(sys.argv[1]); s=pathlib.Path('packages/envoy/internal/dispatch/api/issue_list_keys.go').resolve(); before=s.read_text();needle='s.writeIssueListPageV2(w, r, page, steps)';assert before.count(needle)==1
pp=out/'dropsteps.go';pp.write_text(before.replace(needle, 's.writeIssueListPageV2(w, r, page, false)'));(out/'dropsteps.json').write_text(json.dumps({'Replace':{str(s):str(pp)}}))
PY
if (cd packages/envoy && go test -overlay="$out/dropsteps.json" -p 4 -count=1 -timeout=8m -v -run '^TestIssueListIncludeStepsCarriesEachIssuesRuns$' ./internal/dispatch/api) 2>&1 | tee "$out/dropsteps.log"; then echo 'suppressed steps unexpectedly accepted'; rc=1; fi
grep -q 'with no steps member' "$out/dropsteps.log" || rc=1
(cd packages/envoy && go test -p 4 -count=1 -timeout=9m -v -run '^(TestOrderFillRunsAsABootRepair|TestEachJobStartsOnlyInTheRolesOfItsRow|TestTheDeclaredCallersOfEachRoleSetAreTheStoresCount)$' ./cmd/dispatch) 2>&1 | tee "$out/boot.log" || rc=$?
(cd packages/envoy && env COMPARE_W7=yes go test -overlay="$out/fillpair.json" -p 4 -count=1 -timeout=9m -v -run '^TestPublishedProjectPolicyWithBothListReaders$' ./internal/dispatch/api) 2>&1 | tee "$out/filled.log" || rc=$?
(cd packages/envoy && go test -p 4 -parallel 1 -count=1 -timeout=9m -v -overlay="$out/priority.json" -run '^(TestSignedPriorityAcrossNewListingCalls|TestAPlansPriorityRefusalNamesNoHiddenSource|TestIssueWritesRefuseAHiddenTargetInTheOrderOfAMissingOne|TestAnIssueCreateRefusesAHiddenTargetInTheOrderOfAMissingOne|TestAnIssuesLegionLiveViewNamesItsReaderWhatTheRouteDoes|TestALegionIssueViewSharedWhileEverythingWasPublicSplitsOnceAProjectIsPrivate|TestALostReaderSeesNothingAndIsReported|TestAReaderNobodyResolvedIsReadOnceNoConnectionIsHeld|TestARepeatedWriteNamesNoRecipientOfAParentThatBecameHidden|TestASearchHoldsItsRowsToTheGrantsOfItsOwnSnapshot)$' ./internal/dispatch/api) 2>&1 | tee "$out/caller.log" || rc=$?
(cd packages/envoy && go test -p 3 -parallel 2 -count=1 -timeout=10m -v -run '^(TestAPageRefusedALegionViewIsAnsweredWhenItResumesOnceItsReaderIsLetInAgain|TestAReaderWhoJoinsALegionIssueViewDuringItsReadIsCheckedBeforeItAnswers|TestALiveLegionAnswerReadUnderAGrantTakenAwaySinceIsNotSent|TestAReaderWhoJoinsAHiddenIssuesViewDuringItsReadIsNotRefusedUnchecked|TestALiveLegionViewIsReadForOneCredentialAlone|TestALegionBoardOpenedWhileEverythingWasPublicNamesNothingMadePrivateSince|TestListedWritesFindTheirAdmittedIssue|TestShortCardKeepsItsLeaseWhileItsModelIsSilent|TestShortCardReleasesItsLeaseWhenItEnds|TestIssueListIncludeStepsCarriesEachIssuesRuns|TestIssueListIncludeStepsRefusesAChangedAfterPollForTheStepsRoute|TestEachBoardFilterAnswersOnlyWhatItsReaderMayRead)$' ./internal/dispatch/api) 2>&1 | tee "$out/changed.log" || rc=$?
(cd packages/envoy && go test -p 3 -parallel 2 -count=1 -timeout=10m -v -run '^(TestTheServerRefusesToStartWhereTheRequestRoleHoldsAnOwnersPrivileges)$' ./cmd/dispatch) 2>&1 | tee "$out/startup.log" || rc=$?
python3 - "$out" <<'PY' || rc=$?
import sys,pathlib
out=pathlib.Path(sys.argv[1]); expected={'changed': ['TestAPageRefusedALegionViewIsAnsweredWhenItResumesOnceItsReaderIsLetInAgain', 'TestAReaderWhoJoinsALegionIssueViewDuringItsReadIsCheckedBeforeItAnswers', 'TestALiveLegionAnswerReadUnderAGrantTakenAwaySinceIsNotSent', 'TestAReaderWhoJoinsAHiddenIssuesViewDuringItsReadIsNotRefusedUnchecked', 'TestALiveLegionViewIsReadForOneCredentialAlone', 'TestALegionBoardOpenedWhileEverythingWasPublicNamesNothingMadePrivateSince', 'TestListedWritesFindTheirAdmittedIssue', 'TestShortCardKeepsItsLeaseWhileItsModelIsSilent', 'TestShortCardReleasesItsLeaseWhenItEnds', 'TestIssueListIncludeStepsCarriesEachIssuesRuns', 'TestIssueListIncludeStepsRefusesAChangedAfterPollForTheStepsRoute', 'TestEachBoardFilterAnswersOnlyWhatItsReaderMayRead'], 'startup': ['TestTheServerRefusesToStartWhereTheRequestRoleHoldsAnOwnersPrivileges']}
miss=[]
for log,names in expected.items():
 text=(out/(log+'.log')).read_text();miss.extend([name for name in names if '--- PASS: '+name+' ' not in text]);print('additional group',log,'expected',len(names))
if miss:print('MISSING OR FAILED',miss);sys.exit(1)
PY
git diff --exit-code
GIT_INDEX_FILE="$out/proof.index" git read-tree c2929d22f6beeed810ff64e51169f0a9c6a31ebf
GIT_INDEX_FILE="$out/proof.index" git apply --cached --binary --exclude=packages/envoy/internal/dispatch/api/issue_list_scale_test.go "$RT_INPUTS/ownerProof.patch"
proof=$(GIT_INDEX_FILE="$out/proof.index" git write-tree)
echo "proof tree=$proof" | tee -a "$out/source.txt"
expected_paths=$(printf '%s\n' packages/envoy/internal/dispatch/api/issue_list_keys_test.go packages/envoy/internal/dispatch/api/v2_issue_filters_test.go)
[[ $(git diff --name-only "$(git write-tree)" "$proof") == "$expected_paths" ]]
python3 - "$out" "$proof" <<'PY'
import json,pathlib,subprocess,sys
out=pathlib.Path(sys.argv[1]);proof=sys.argv[2];remap={}
for name in ('issue_list_keys_test.go','v2_issue_filters_test.go'):
 src='packages/envoy/internal/dispatch/api/'+name;dst=out/name;dst.write_bytes(subprocess.check_output(['git','show',proof+':'+src]));remap[str(pathlib.Path(src).resolve())]=str(dst)
(out/'observed.json').write_text(json.dumps({'Replace':remap}))
PY
(cd packages/envoy && go test -p 4 -count=1 -parallel 1 -tags issuescale -overlay="$out/observed.json" -timeout=9m -v -run '^(TestIssueResolvedCopiesFollowIssues|TestOrderFillWaitsAndResumesAfterTheLastCommit|TestListSnapshotAfterProjectLoss|TestListCursorHoldsTheSnapshotViewer|TestChangedAfterHoldsTheSnapshotGrants|TestIssueListsStartAgainWithTheGrantsOfTheirSnapshot|TestListCursorPagesHoldEachIssueOnce)$' ./internal/dispatch/api) 2>&1 | tee "$out/transition.log" || rc=$?
git diff --exit-code
python3 - "$out" <<'PY' || rc=$?
import pathlib,sys
out=pathlib.Path(sys.argv[1]); read=lambda key:(out/(key+'.log')).read_text()
for name in 'TestIssueResolvedCopiesFollowIssues|TestOrderFillWaitsAndResumesAfterTheLastCommit|TestListSnapshotAfterProjectLoss|TestListCursorHoldsTheSnapshotViewer|TestChangedAfterHoldsTheSnapshotGrants|TestIssueListsStartAgainWithTheGrantsOfTheirSnapshot|TestListCursorPagesHoldEachIssueOnce'.split('|'): assert '--- PASS: '+name+' ' in read('transition'), name
assert '--- PASS: TestOrderFillRunsAsABootRepair ' in read('boot')
for name in 'TestAPlansPriorityRefusalNamesNoHiddenSource|TestIssueWritesRefuseAHiddenTargetInTheOrderOfAMissingOne|TestAnIssueCreateRefusesAHiddenTargetInTheOrderOfAMissingOne|TestAnIssuesLegionLiveViewNamesItsReaderWhatTheRouteDoes|TestALegionIssueViewSharedWhileEverythingWasPublicSplitsOnceAProjectIsPrivate|TestALostReaderSeesNothingAndIsReported|TestAReaderNobodyResolvedIsReadOnceNoConnectionIsHeld|TestARepeatedWriteNamesNoRecipientOfAParentThatBecameHidden|TestASearchHoldsItsRowsToTheGrantsOfItsOwnSnapshot|TestSignedPriorityAcrossNewListingCalls'.split('|'): assert '--- PASS: '+name+' ' in read('caller'),name
for name in 'TestOrderFillRunsAsABootRepair|TestEachJobStartsOnlyInTheRolesOfItsRow|TestTheDeclaredCallersOfEachRoleSetAreTheStoresCount'.split('|'): assert '--- PASS: '+name+' ' in read('boot'),name
for phase in ('true','false'):
    lines=[s for s in read('caller').splitlines() if 'private='+phase+' checked=' in s]
    assert len(lines)==8 and any('/api/v1/issues?project=BRK&limit=10&priority=none' in s for s in lines),lines
def rows(key):
    s=read(key)
    assert '--- PASS: TestPublishedProjectPolicyWithBothListReaders' in s and 'effective role dispatch_app, issue row security true' in s and 'grant reads=' in s, key
    return [line.split('PAIR ',1)[1]for line in s.splitlines() if 'PAIR phase=' in line]
a=['phase=empty-grants search= inheritance=', 'phase=public search=BRK-2,PRIV-1 inheritance=BRK-2,PRIV-1', 'phase=public-all keys=BRK-1,PRIV-1,BRK-2 total=3', 'phase=first-root keys=BRK-1 total=2', 'phase=public-second keys=PRIV-1 total=2', 'phase=revoked-second keys=BRK-2 total=2', 'phase=fresh-second keys=BRK-2 total=2', 'phase=private-all keys=BRK-1,BRK-2 total=2', 'phase=by-key keys=BRK-2 total=1', 'phase=hidden-ancestor keys= total=0', 'phase=priority-filter keys=BRK-2 total=1', 'phase=changed keys=BRK-2 total=-1', 'phase=private search=BRK-2 inheritance=BRK-2', 'phase=limited search=BRK-2 inheritance=BRK-2', 'phase=private-empty search= inheritance=']
b=rows('filled'); assert len(set(a))==len(a)==15 and a==b[:15] and len(set(b))==len(b)==22,(a,b)
assert 'signed PATCH matched' in read('filled') and 'priority SQL walked=' in read('filled')
print('15 paired, 7 fill and 7 transition cases plus boot and stale controls checked')
PY
echo "W7 api exit=$rc"
(cd packages/envoy && go run ./cmd/dispatch openapi)
git add -- packages/contracts/schemas
git diff --cached --binary -- packages/contracts/schemas >"$out/generated.patch"
echo W7 generated tree=$(git write-tree) | tee -a "$out/source.txt"
role_cases='TestNoOwnerRunFunctionIsOpenToTheReadLogin|TestAWorkersRequestPoolHoldsRowSecurity|TestRequestPoolRunsAsNoBypassRLSRoleAndFailsClosed|TestTheRequestRolesApplyAsALoginThatMakesNoRole|TestIssuePolicyKeepsOwnerLoginSQLWorkingBesideRequestRole|TestTheReadRoleReadsEveryIssueAndEveryViewBesideThePolicy'
(cd packages/envoy && go test -p 4 -count=1 -timeout=9m -v -run "^($role_cases)$" ./internal/dispatch/store) 2>&1 | tee "$out/readrole.log" || rc=$?
(cd packages/envoy && go test -p 4 -count=1 -timeout=8m -v -run '^TestARequestReadsTheIssueAtAnEdgesEndByItsKey$' ./internal/dispatch/refs) 2>&1 | tee "$out/reference.log" || rc=$?
python3 - "$out" "$role_cases" <<'PY' || rc=$?
import pathlib, re, sys
out = pathlib.Path(sys.argv[1])
for log, tests in (
    ("readrole", set(sys.argv[2].split("|"))),
    ("reference", {"TestARequestReadsTheIssueAtAnEdgesEndByItsKey"}),
):
    completed = set(re.findall(r"^--- PASS: ([^ ]+) ", (out / (log + ".log")).read_text(), re.M))
    if completed != tests:
        raise SystemExit(f"{log}: PASS {sorted(completed)}, expected {sorted(tests)}")
    print(f"{log}: {len(completed)} named checks passed")
PY
df -B1 /work | tee "$out/scratch-end.txt"
printf '%s\n' "$rc" > "$out/command-exit.txt"
exit "$rc"
