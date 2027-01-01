#!/usr/bin/env bash
# people-rejoin-old.sh COMMIT...: the case of an old program on native at each commit, then at the last one with the corrected expectation, then with that and the fault that takes the label out
set -uo pipefail; export GOMAXPROCS=8
out=$(mktemp -d); run='^TestASessionHasOneListOfProjectsAtATime$/^a_program_that_is_too_old_for_native$'
case_at() { go -C "$2/packages/envoy" test -tags testhooks -count=1 -v -timeout 300s -run "${3:-$run}" ./cmd/cipherd/ >"$out/log" 2>&1; local rc=$?; grep -E '^ *--- |^(ok|FAIL|panic)|has the label|the hub lists' "$out/log" | cut -c1-300; echo "REJOIN_OLD $1 EXIT $rc"; }
for c in "$@"; do git cat-file -e "$c^{commit}" 2>/dev/null || git fetch -q --depth=1 origin "$c"; git worktree add -q --detach "$out/$c" "$c" || exit 2; case_at "$c" "$out/$c"; last=$out/$c; done
cat >"$out/test.patch" <<'PATCH'
--- a/packages/envoy/cmd/cipherd/session_lists_live_test.go
+++ b/packages/envoy/cmd/cipherd/session_lists_live_test.go
@@ -23,6 +23,7 @@
 	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
 	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
 	"github.com/sjawhar/envoy/internal/cipher/wire"
+	"github.com/sjawhar/envoy/internal/login/people"
 	"github.com/sjawhar/envoy/internal/oidc/oidctest"
 	"github.com/sjawhar/envoy/internal/testwait"
 )
@@ -151,6 +152,14 @@
 
 func (s *pathStand) requireLabelLeadsTo(t *testing.T, db *pgx.Conn, conn *nats.Conn, stored *storedList) {
 	t.Helper()
+	if stored == nil {
+		t.Fatal("no list is stored for a connected session")
+	}
+	s.requireListLabel(t, db, conn, stored.id)
+}
+
+func (s *pathStand) requireListLabel(t *testing.T, db *pgx.Conn, conn *nats.Conn, id string) {
+	t.Helper()
 	var key []byte
 	if err := db.QueryRow(t.Context(), `select key from connection_label_key`).Scan(&key); err != nil {
 		t.Fatal(err)
@@ -159,12 +168,9 @@
 	if err != nil {
 		t.Fatal(err)
 	}
-	if stored == nil {
-		t.Fatal("no list is stored for a connected session")
+	if got, want := s.listLabel(t, conn), label("list", id); got != want {
+		t.Errorf("the hub lists the connection with %s, and the label of the list %s is %s", got, id, want)
 	}
-	if got, want := s.listLabel(t, conn), label("list", stored.id); got != want {
-		t.Errorf("the hub lists the connection with %s, and the label of the stored list is %s", got, want)
-	}
 }
 
 func (s *pathStand) listOfToken(t *testing.T, token string) sessionlist.List {
@@ -423,17 +429,15 @@
 		if _, err := db.Exec(t.Context(), `delete from session_lists where session = $1`, p.name); err != nil {
 			t.Fatal(err)
 		}
-		requireTwoSubscribes := func(when string) {
+		requireTwoSubscribes := func() {
 			t.Helper()
 			old := p.admitted(t, p.releasedToken(t, s.brokers[1]), "legacy")
-			if label := s.labels(t, old)["envoy-list"]; label != "" {
-				t.Errorf("%s the program that is too old has the label %s of a list, want none", when, label)
-			}
+			s.requireListLabel(t, db, old, people.NoList)
 		}
-		requireTwoSubscribes("before the good program")
+		requireTwoSubscribes()
 		good := p.admittedOn(t, s.brokers[0], "native")
 		held := storedListOf(t, db, p.name)
-		requireTwoSubscribes("beside the good program")
+		requireTwoSubscribes()
 		requireRunning(t, good, "the good program")
 		if after := storedListOf(t, db, p.name); !reflect.DeepEqual(after, held) {
 			t.Errorf("the list is %+v beside the program that is too old, want the good one's, %+v", after, held)
PATCH
git -C "$last" apply "$out/test.patch" || exit 2
case_at corrected "$last"; case_at corrected-whole-test "$last" '^TestASessionHasOneListOfProjectsAtATime$'
git -C "$last" apply packages/envoy/internal/cipher/natscallout/testdata/mutants/nats-people-old-program-says-nothing-of-its-list.patch || (cd "$last" && patch -p1 < packages/envoy/internal/cipher/natscallout/testdata/mutants/nats-people-old-program-says-nothing-of-its-list.patch) || exit 2
git -C "$last" diff --stat; case_at corrected-with-the-fault "$last"
