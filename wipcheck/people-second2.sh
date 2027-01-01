#!/usr/bin/env bash
# people-second2.sh BASE LABEL...: vet, the packages and the faults of the second reading; then people-fix2.sh, with an unlisted test in place of the broken ones
set -uo pipefail; bad=0; export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
for tags in "" testhooks "testhooks multiprocess"; do go -C packages/envoy vet -tags "$tags" ./... >/tmp/v.log 2>&1; rc=$?; grep -v '^#' /tmp/v.log | cut -c1-300 | head -40; echo "FIX vet[$tags] $rc"; [ $rc = 0 ] || bad=1; done
go -C packages/envoy test -tags testhooks -count=1 -timeout 25m ./internal/cipher/dispatchread ./internal/cipher/projectaccess ./internal/cipher/oauthstore ./internal/cipher/oauth ./internal/dispatch/access/... ./internal/dispatch/cipher >/tmp/t.log 2>&1; rc=$?; grep -E '^(ok|FAIL|panic)|--- FAIL|_test.go:.*want' /tmp/t.log | cut -c1-300 | head -60; echo "FIX packages $rc"; [ $rc = 0 ] || bad=1
cp packages/envoy/internal/dispatch/access/lossnotes/lossnotes.go /tmp/n.go; cp packages/envoy/internal/dispatch/cipher/client.go /tmp/c.go
python3 - <<'PY'
p='packages/envoy/internal/dispatch/access/lossnotes/lossnotes.go'; s=open(p).read()
for a,b in [('append([]any{"oldest_seconds", s.oldestSeconds()}, apirefusal.LogFields(err)...)...)','"oldest_seconds", s.oldestSeconds(), "error", err)'),('	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"\n','')]:
    assert s.count(a)==1,a; s=s.replace(a,b)
open(p,'w').write(s)
PY
red() { go -C packages/envoy test -tags testhooks -count=1 -run '^TestEachLossIsSentUntilItsYes$' ./internal/dispatch/access/lossnotes >/tmp/r.log 2>&1; rc=$?; grep -E '_test.go:.*(wrote|kept)|^(ok|FAIL)|\.go:[0-9]+:[0-9]+' /tmp/r.log | cut -c1-400; echo "FIX red $1 $rc (has to be 1)"; [ $rc = 1 ] || bad=1; }
red "the old warning"; cp /tmp/n.go packages/envoy/internal/dispatch/access/lossnotes/lossnotes.go
sed -i 's|return &Error{Status: status}|return fmt.Errorf("answered with %d, want 204", status)|' packages/envoy/internal/dispatch/cipher/client.go; red "the old error"; cp /tmp/c.go packages/envoy/internal/dispatch/cipher/client.go; git diff --stat
bash wipcheck/why.sh nats-loss-dispatch-redirect-followed nats-loss-any-success-is-a-yes nats-loss-redirect-followed nats-loss-losses-cut-off-early nats-loss-all-rows-deleted nats-loss-oldest-forgotten-on-failure nats-loss-one-note-for-a-person nats-loss-sent-once nats-loss-out-of-a-group-writes-none nats-loss-deleted-group-writes-none nats-loss-retired-login-deletes-its-tokens >/tmp/m.log 2>&1; rc=$?; grep -E '^(WHY|PASS|FAIL|UNKNOWN|MISS)|mutants, each|airlock-mutants:' /tmp/m.log | cut -c1-360; echo "FIX faults $rc"; [ $rc = 0 ] || bad=1
base=$1; shift; D=packages/envoy/cmd/cipherd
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
printf '\nfunc TestAnUnlistedLoss(t *testing.T) { t.Error("broken on purpose") }\n' >>$D/loss_notes_live_test.go
"${B[@]}" test --keep_going --jobs=8 --local_test_jobs=3 --spawn_strategy=local --test_output=errors //$D:cipherd_loss_away_test //$D:cipherd_loss_door_test //$D:cipherd_loss_notes_test >/tmp/bt.log 2>&1; rc=$?; grep -E '^//|^--- FAIL|runs nowhere|^ERROR' /tmp/bt.log | cut -c1-200 | sort | uniq -c; echo "FIX unlisted $rc"; [ $rc = 3 ] || bad=1
git checkout -q -- $D; "${B[@]}" shutdown; echo "FIX2_EXIT $bad"; exit $bad
