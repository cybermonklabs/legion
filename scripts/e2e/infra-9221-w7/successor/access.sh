set -euo pipefail
umask 077
out=/work/w7
mkdir -p "$out"
[[ $(git rev-parse HEAD) == 0877b5197195f111da3adfa9670a4656215b43cb ]]
[[ $(git rev-parse HEAD^{tree}) == 38e3800ed7314edf505081a0fb5c875a4954b44f ]]
git diff --exit-code HEAD
printf 'Access parent %s\n' "$(git rev-parse HEAD)" | tee "$out/source.txt"
git apply --index --binary "$RT_INPUTS/w7.patch"
[[ $(git write-tree) == 7397625d586cc7c863dcd04e6cdcd37f4b7248d7 ]]
printf 'W7 tree %s\n' "$(git write-tree)" | tee -a "$out/source.txt"
sha256sum "$RT_INPUTS/w7.patch" | tee -a "$out/source.txt"
df -B1 /work | tee "$out/scratch-start.txt"
GIT_INDEX_FILE="$out/proof.index" git read-tree 7397625d586cc7c863dcd04e6cdcd37f4b7248d7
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
python3 - "$out" <<'PY'
import json,pathlib,sys
out=pathlib.Path(sys.argv[1])
source=pathlib.Path('packages/envoy/internal/dispatch/api/issue_list_scale_test.go').resolve()
scale=source.read_text()
assert scale.count('"alice@d.example"')==3 and 'IssueSessionCookie("alice@d.example"' in scale
signed=out/source.name
signed.write_text(scale.replace('"alice@d.example"', 'snapshotReader'))
overlay=json.loads((out/'observed.json').read_text())
overlay['Replace'][str(source)]=str(signed)
(out/'signed.json').write_text(json.dumps(overlay))
PY
rc=0
failed_cases='TestListSnapshotAfterProjectLoss|TestChangedAfterHoldsTheSnapshotGrants'
if (cd packages/envoy && go test -p 4 -parallel 1 -tags issuescale -count=1 -overlay="$out/observed.json" -timeout=8m -v -run "^($failed_cases)$" ./internal/dispatch/api) 2>&1 | tee "$out/reader-control.log"; then
  echo 'wrong-reader overlay unexpectedly passed'
  rc=1
fi
grep -Fq 'UNKNOWN: no list statement matched the snapshot viewer' "$out/reader-control.log" || rc=1
grep -Fq 'keys [BRK-2 BRK-3] through ' "$out/reader-control.log" || rc=1
names="$failed_cases|TestListCursorHoldsTheSnapshotViewer|TestListCursorPagesHoldEachIssueOnce|TestIssueListsStartAgainWithTheGrantsOfTheirSnapshot|TestOrderFillWaitsAndResumesAfterTheLastCommit|TestIssueResolvedCopiesFollowIssues"
(cd packages/envoy && go test -p 4 -parallel 1 -tags issuescale -count=1 -overlay="$out/signed.json" -timeout=8m -v -run "^($names)$" ./internal/dispatch/api) 2>&1 | tee "$out/transition.log" || rc=$?
python3 - "$out" "$names" <<'PY' || rc=$?
import pathlib,re,sys
out=pathlib.Path(sys.argv[1]); log=(out/'transition.log').read_text()
seen=set(re.findall(r'^--- PASS: ([^ ]+) ',log,re.M)); want=set(sys.argv[2].split('|'))
assert seen==want and not re.search(r'^--- (FAIL|SKIP):',log,re.M),(seen,want)
assert len(re.findall(r'role observed=true',log))>=2
assert 'UNKNOWN: no list statement matched the snapshot viewer' not in log
print('Seven transition tests passed with signed snapshot instrumentation')
PY
df -B1 /work | tee "$out/scratch-end.txt"
printf '%s\n' "$rc" > "$out/command-exit.txt"
exit "$rc"
