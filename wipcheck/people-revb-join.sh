set -uo pipefail
cat > "$TMPDIR/revb-join.patch" <<'JOINPATCH'
--- a/packages/envoy/cmd/cipherd/connection_people.go
+++ b/packages/envoy/cmd/cipherd/connection_people.go
@@ -8,7 +8,6 @@
 
 	"github.com/jackc/pgx/v5"
 
-	"github.com/sjawhar/envoy/accesswire"
 	"github.com/sjawhar/envoy/internal/cipher/closer"
 	"github.com/sjawhar/envoy/internal/cipher/ends"
 	"github.com/sjawhar/envoy/internal/cipher/natscallout"
@@ -31,8 +30,8 @@
 	failing bool
 }
 
-func newDispatchLosses(store people.Store, keys accesswire.Keys) *dispatchLosses {
-	return &dispatchLosses{store: store, access: &people.Access{Keys: keys, CutOn: store.CutOn}, read: func(ctx context.Context, tx pgx.Tx) (people.Authorities, error) {
+func newDispatchLosses(store people.Store, access *people.Access) *dispatchLosses {
+	return &dispatchLosses{store: store, access: access, read: func(ctx context.Context, tx pgx.Tx) (people.Authorities, error) {
 		held, err := (sessionlist.Store{Schema: store.Schema}).ReadHeld(ctx, tx)
 		if err != nil {
 			return people.Authorities{}, err
--- a/packages/envoy/cmd/cipherd/connection_people_test.go
+++ b/packages/envoy/cmd/cipherd/connection_people_test.go
@@ -81,7 +81,7 @@
 }
 
 func (d dispatchSource) losses() *dispatchLosses {
-	return newDispatchLosses(d.store, d.keys)
+	return newDispatchLosses(d.store, &people.Access{Keys: d.keys, CutOn: d.store.CutOn})
 }
 
 func (r *looksRig) dispatch(t *testing.T) dispatchSource {
--- a/packages/envoy/cmd/cipherd/dispatch_follower.go
+++ b/packages/envoy/cmd/cipherd/dispatch_follower.go
@@ -24,7 +24,7 @@
 	if cut != nil {
 		store.StartCuts = cut.looks.begin
 		cut.looks.begins = make(chan chan struct{})
-		cut.looks.resolveBy(newDispatchLosses(store, access.Keys))
+		cut.looks.resolveBy(newDispatchLosses(store, access))
 	}
 	return &people.Follower{Store: store, Keys: access.Keys, Ask: askForAccessList(client), Clock: clock.Real(), Log: slog.Default(),
 		Metrics: people.NewMetrics(registry)}
--- a/packages/envoy/internal/login/people/testdata/mutants/nats-people-composition-losses-unwired.patch
+++ b/packages/envoy/internal/login/people/testdata/mutants/nats-people-composition-losses-unwired.patch
@@ -7,7 +7,7 @@
  	if cut != nil {
  		store.StartCuts = cut.looks.begin
  		cut.looks.begins = make(chan chan struct{})
--		cut.looks.resolveBy(newDispatchLosses(store, access.Keys))
+-		cut.looks.resolveBy(newDispatchLosses(store, access))
  	}
  	return &people.Follower{Store: store, Keys: access.Keys, Ask: askForAccessList(client), Clock: clock.Real(), Log: slog.Default(),
  		Metrics: people.NewMetrics(registry)}
--- a/scripts/e2e/lib/login-dispatch-outage.go.txt
+++ b/scripts/e2e/lib/login-dispatch-outage.go.txt
@@ -196,7 +196,7 @@
 		whileTheTestRuns(t, "the follower of the service "+s.name+" to end", follower.Run)
 	}
 	testwait.Until(t, "the first signed list to be applied", func() (people.State, bool) {
-		state, err := people.Store{Pool: o.pool, Schema: o.schema}.Read(testwait.Context(t), keys)
+		state, err := readAppliedList(testwait.Context(t), o.pool, o.schema, &people.Access{Keys: keys})
 		return state, err == nil && state.Usable && state.Source.Record.Number() == 10
 	})
 	return o
JOINPATCH
git apply --check "$TMPDIR/revb-join.patch" && git apply "$TMPDIR/revb-join.patch"; echo "JOIN_APPLY $?"
(cd packages/envoy && go vet ./cmd/cipherd/ && go vet -tags testhooks ./cmd/cipherd/) 2>&1 | cut -c1-300 | tail -20; echo "JOIN_VET ${PIPESTATUS[0]}"
(cd packages/envoy && go test -tags testhooks -count=1 -v -timeout 600s -run 'TestApplyingDispatchLossStarts|TestALookResolves|TestACutHasBegunOnce|TestTheFollowersQuestionSays|TestOneLostProjectGetsNewAuthority|TestALateAnswer' ./cmd/cipherd/ 2>&1) | grep -E '^--- |_test.go:[0-9]+:|^(ok|FAIL|panic)' | cut -c1-300 | tail -40; echo "JOIN_TEST ${PIPESTATUS[0]}"
git -c user.name=t -c user.email=t@example.com commit -qam 'test: the joined state' 
bash scripts/e2e/login-dispatch-follower.sh --case dispatch-outage --compile-only --evidence-dir "$(mktemp -d)" 2>&1 | cut -c1-300 | tail -15; echo "JOIN_DRIVER ${PIPESTATUS[0]}"
