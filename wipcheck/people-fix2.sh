#!/usr/bin/env bash
# people-fix2.sh BASE LABEL...: people-losscipher-bazel.sh, then which target runs each test of cmd/cipherd, which target needs Dispatch, and the loss tests broken on purpose
set -uo pipefail; bad=0; base=$1; shift; D=packages/envoy/cmd/cipherd
bash wipcheck/people-losscipher-bazel.sh "$base" "$@"; rc=$?; echo "FIX bazel $rc"; [ $rc = 0 ] || bad=1
command -v bazel >/dev/null || { . .github/scripts/ci-tools.sh; t=$(mktemp -d); ci_tools_fetch bazel "$t/bazel"; chmod +x "$t/bazel"; PATH="$t:$PATH"; }
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
python3 - "$D" "$(find -L "$TMPDIR/bazel" -type d -path "*testlogs/$D" 2>/dev/null | head -1)" <<'PY'
import collections,glob,os,re,sys
src,logs=sys.argv[1:]; ran=collections.defaultdict(set); none=[]
for x in glob.glob(logs+'/*/test.xml')+glob.glob(logs+'/*/*/test.xml'):
    t=x[len(logs)+1:].split('/')[0]; text=open(x,errors='replace').read()
    names=set(re.findall(r'<testcase [^>]*name="(Test\w+)"',text)) or set(re.findall(r'(?:=== RUN|--- (?:PASS|FAIL|SKIP):) +(Test\w+)',text))
    if not names: none.append(t)
    for n in names: ran[n].add(t)
have={}
for f in glob.glob(src+'/*_test.go'):
    s=open(f).read(); tag=re.search(r'^//go:build (.*)$',s,re.M)
    for n in re.findall(r'^func (Test\w+)\(\w+ \*testing\.T\)',s,re.M): have[n]=(os.path.basename(f),tag[1] if tag else '')
print('ONCE tests in the sources',len(have),'that ran',len(ran),'targets with no name in their log',sorted(none))
for n in sorted(have):
    if len(ran[n])!=1: print('ONCE',n,have[n],'ran in',sorted(ran[n]))
for n in sorted(ran):
    if have.get(n,('',))[0]=='loss_notes_live_test.go': print('LOSS',n,sorted(ran[n]))
PY
for p in internal/dispatch/api internal/lossdispatchtest internal/dispatch/store; do echo "NEEDS $p: $("${B[@]}" query "kind('.*test.*', //$D:all) intersect rdeps(//$D:all, //packages/envoy/$p)" 2>/tmp/q.log | paste -sd' ' || tail -5 /tmp/q.log)"; done
printf '#!/usr/bin/env bash\nexec "%s" --output_user_root="%s/bazel" --host_jvm_args=-Xmx1536m "$@"\n' "$(command -v bazel)" "$TMPDIR" >/tmp/bazel-inventory; chmod +x /tmp/bazel-inventory
LEGION_BASE_SHA="$base" BAZEL=/tmp/bazel-inventory timeout 1500 bash bazel/test-inventory.sh >/tmp/inv.log 2>&1; rc=$?; tail -25 /tmp/inv.log | cut -c1-400; echo "FIX inventory $rc"; [ $rc = 0 ] || bad=1
sed -i -E 's/^(func (TestALoss|TestWithoutContact)\w+\(t \*testing\.T\) \{)$/\1\n\tt.Error("broken on purpose")/' $D/loss_notes_live_test.go; git diff --stat -- $D | tail -2
"${B[@]}" test --keep_going --jobs=8 --local_test_jobs=3 --spawn_strategy=local --test_output=errors //$D:cipherd_loss_away_test //$D:cipherd_loss_door_test //$D:cipherd_loss_notes_test >/tmp/bt.log 2>&1; rc=$?; grep -E '^//|^--- FAIL|broken on purpose' /tmp/bt.log | cut -c1-200 | sort | uniq -c; echo "FIX broken $rc"; [ $rc = 3 ] || bad=1
git checkout -q -- $D; "${B[@]}" shutdown; echo "FIX2_EXIT $bad"; exit $bad
