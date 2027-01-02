git update-index -q --really-refresh > /dev/null 2>&1; git apply --index $TMPDIR/own.patch || { echo "the patch does not apply"; echo END; exit 1; }; echo "own files: $(git diff --cached --name-only | wc -l), tree $(git write-tree)"
git -c user.name=t -c user.email=t@example.com commit -q --no-verify -m own; git tag -f tested > /dev/null
T=./internal/dispatch/api/tests
run() { name=$1; packages=$2; pattern=$3; start=$(date +%s)
  (cd packages/envoy && go test -count=1 -timeout 50m -tags testhooks $packages -json -run "$pattern") > $TMPDIR/$name.json 2> $TMPDIR/$name.err; code=$?
  echo "== $name exit $code, $(( $(date +%s) - start )) s"; grep -v '^go: downloading' $TMPDIR/$name.err | cut -c1-400 | sed -n 1,20p
  python3 -I $TMPDIR/reds.py $TMPDIR/$name.json > $TMPDIR/$name.reds; cut -c1-1200 $TMPDIR/$name.reds | sed -n 1,160p
  grep -q '^passed 0,' $TMPDIR/$name.reds && { echo "NOTHING PASSED IN $name"; case $name in control*) ;; *) bad=1;; esac; }; echo; }
control() { python3 -I $TMPDIR/mutate.py $1 || { echo "CONTROL $1 DOES NOT FIT"; bad=1; return; }
  echo "CONTROL $1, RED EXPECTED: $(git diff --stat | tail -1)"; run control-$1 "$2" "$3"
  grep -qE '^passed [0-9]+, failed [1-9]' $TMPDIR/control-$1.reds || { echo "CONTROL $1 IS NOT RED"; bad=1; }; git reset -q --hard tested; }
(cd packages/envoy && go mod download) > /dev/null 2>&1
echo "gofmt: [$(cd packages/envoy && gofmt -l dispatchops internal/dispatch internal/frameprojects cmd/dispatch | tr '\n' ' ')]"
(cd packages/envoy && go build ./...) > $TMPDIR/b.log 2>&1; s=$?; echo "build exit $s"; [ $s = 0 ] || { bad=1; tail -20 $TMPDIR/b.log; }
for tags in "" testhooks "twobuild upkeepbuild testhooks"; do (cd packages/envoy && go vet -tags "$tags" ./dispatchops/... ./internal/dispatch/... ./cmd/... ./loadtest/...) > $TMPDIR/v.log 2>&1; s=$?; echo "vet [$tags] exit $s"; [ $s = 0 ] || { bad=1; tail -40 $TMPDIR/v.log | cut -c1-300; }; done
[ $bad = 0 ] || { echo "STOPPED AT THE VET"; echo END; exit 1; }
(cd packages/envoy && go run -tags testhooks ./cmd/dispatch openapi --check) > $TMPDIR/openapi.log 2>&1; s=$?; echo "openapi --check exit $s"; [ $s = 0 ] || { bad=1; tail -8 $TMPDIR/openapi.log | cut -c1-400; }
run units "./internal/frameprojects/... ./internal/dispatch/displaymodel/... ./internal/dispatch/api/humaserve/... ./internal/dispatch/platform/... ./internal/dispatch/asof/... ./dispatchwire/... ./dispatchops/... ./internal/dispatch/app/..." .
for package in conversations access routes sight rest issues; do run $package "$T/$package" .; done
echo "== the callers' requests to this address:"; grep -ohE '"Action":"(pass|fail)"[^}]*"Test":"[^"]*DoesNotAdmitOnReads[^"]*/api/v2/comments[^"]*"' $TMPDIR/routes.json | grep -v 'comments/' | sed -E 's/"Package":"[^"]*",//' | sort | uniq -c | head -40
for file in $(git grep -l 'func TestEachCallMatchesDispatchsDocument(' -- '*_test.go'); do folder=$(dirname $file); module=$folder; while [ ! -f $module/go.mod ]; do module=$(dirname $module); done
  (cd $module && go test -count=1 -timeout 20m -tags testhooks -v -run '^TestEachCallMatchesDispatchsDocument$' ./${folder#$module/}) > $TMPDIR/calls.log 2>&1; s=$?; [ $s = 0 ] && grep -q '^--- PASS' $TMPDIR/calls.log || bad=1
  echo "== TestEachCallMatchesDispatchsDocument in $folder exit $s: $(grep -c '^ *--- PASS' $TMPDIR/calls.log) passed, $(grep -c '^ *--- FAIL' $TMPDIR/calls.log) failed"; [ $s = 0 ] || tail -40 $TMPDIR/calls.log | cut -c1-400; done
cat > $TMPDIR/mutate.py <<'MUTATE'
import sys
C='packages/envoy/internal/dispatch/api/conversations/'; L=C+'comment_list.go'; I=C+'comment_list_ids.go'; R=C+'posts_of_comments.go'; A=C+'posts_at_the_cut.go'
f,a,b={
 'hidden': (L,'viewer.Reads(project) {','viewer.Reads(project) || true {'),
 'snapshot': (L,'s.commentsOfIssue(ctx, tx, in.Issue, page, parts)','s.commentsOfIssue(ctx, s.StoreOf(ctx).Pool, in.Issue, page, parts)'),
 'pool': (L,'s.StoreOf(ctx).Pool.InSnapshot','s.Deps.Store.Pool.InSnapshot'),
 'place': (I,'$1 and `+behind+`','$1 and (true or `+behind+`)'),
 'asked': (L,'slices.Contains(in.Include, "deliveries")','slices.Contains(in.Include, "deliveries") || true'),
 'absent': (R,'	leaveOut(items)\n','	_ = leaveOut\n'),
 'grouped': (A,'for index, attempt := range attempts {\n		if attempt.State != "" {','for index, attempt := range attempts {\n		if attempt.State != "" || index > 0 {'),
 'party': (R,'refs.DirectPostPartySQL("comments", "$3", "$4")','`($3::text is null or true) and ($4::text is null or true)`'),
 'deleted': (I,'from comments where issue_key = $1`','from comments where issue_key = $1 and deleted_at is null`'),
}[sys.argv[1]]
p=open(f).read(); assert p.count(a)==1,(sys.argv[1],p.count(a)); open(f,'w').write(p.replace(a,b))
MUTATE
for c in hidden snapshot pool; do control $c "$T/access" '^TestTheCommentList'; done
control party "$T/access" '^(TestAnAgentOutsideADirect|TestDirectPostsOfAPrivate)'
for c in place deleted asked absent grouped; do control $c "$T/conversations" '^TestTheCommentList'; done
mkdir -p $TMPDIR/bzl $TMPDIR/home
(cd $TMPDIR/bzl && npm init -y > /dev/null 2>&1; npm install --no-audit --no-fund @bazel/bazelisk > $TMPDIR/npm.log 2>&1; echo "== bazelisk install exit $?")
for label in //:gazelle_test //packages/envoy/checks/dead-code:deadcode_test //packages/envoy/checks/dead-code:unused_test //:changelog_fragments_test //packages/envoy/checks/subject-order/...; do log=$TMPDIR/$(basename ${label//:/_}).log
  HOME=$TMPDIR/home $TMPDIR/bzl/node_modules/.bin/bazelisk --output_user_root=$TMPDIR/bz test --spawn_strategy=processwrapper-sandbox --strategy=TestRunner=processwrapper-sandbox --test_output=errors $label > $log 2>&1; s=$?; [ $s = 0 ] || bad=1
  echo "== $label exit $s: $(grep -E "^$label" $log | tr -s ' ')"; [ $s = 0 ] || grep -vE '^(INFO|Loading|Analyzing|\[|DEBUG)' $log | cut -c1-300 | tail -40; done
echo "bad=$bad"; echo END; exit $bad
