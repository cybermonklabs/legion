diff --git a/packages/envoy/cmd/cipherd/BUILD.bazel b/packages/envoy/cmd/cipherd/BUILD.bazel
index 724cbebbe14..68a6f07dc62 100644
--- a/packages/envoy/cmd/cipherd/BUILD.bazel
+++ b/packages/envoy/cmd/cipherd/BUILD.bazel
@@ -29,6 +29,7 @@ go_library(
         "profilescheck.go",
         "profilescheck_store.go",
         "rdsauth.go",
+        "reconcile_service_ends.go",
         "result_entry.go",
         "revoke_dispatch_signins.go",
         "session_paths_boot.go",
@@ -475,6 +476,7 @@ go_test(
         "proxy_chain_test.go",
         "proxy_url_port_zero_test.go",
         "rdsauth_test.go",
+        "reconcile_service_ends_test.go",
         "released_scalar_client_test.go",
         "requester_rule_e2e_test.go",
         "restricted_member_test.go",
@@ -648,7 +650,6 @@ go_test(
             "//packages/envoy/hosttool",
             "//packages/envoy/internal/bus/signedrecord",
             "//packages/envoy/internal/cipher/natshold",
-            "//packages/envoy/internal/cipher/store/serviceends",
             "//packages/envoy/internal/contracts",
             "//packages/envoy/internal/holdrecord",
             "//packages/envoy/internal/testpg/testdb",
@@ -666,7 +667,6 @@ go_test(
             "//packages/envoy/hosttool",
             "//packages/envoy/internal/bus/signedrecord",
             "//packages/envoy/internal/cipher/natshold",
-            "//packages/envoy/internal/cipher/store/serviceends",
             "//packages/envoy/internal/contracts",
             "//packages/envoy/internal/holdrecord",
             "//packages/envoy/internal/testpg/testdb",
@@ -684,7 +684,6 @@ go_test(
             "//packages/envoy/hosttool",
             "//packages/envoy/internal/bus/signedrecord",
             "//packages/envoy/internal/cipher/natshold",
-            "//packages/envoy/internal/cipher/store/serviceends",
             "//packages/envoy/internal/contracts",
             "//packages/envoy/internal/holdrecord",
             "//packages/envoy/internal/testpg/testdb",
@@ -702,7 +701,6 @@ go_test(
             "//packages/envoy/hosttool",
             "//packages/envoy/internal/bus/signedrecord",
             "//packages/envoy/internal/cipher/natshold",
-            "//packages/envoy/internal/cipher/store/serviceends",
             "//packages/envoy/internal/contracts",
             "//packages/envoy/internal/holdrecord",
             "//packages/envoy/internal/testpg/testdb",
@@ -720,7 +718,6 @@ go_test(
             "//packages/envoy/hosttool",
             "//packages/envoy/internal/bus/signedrecord",
             "//packages/envoy/internal/cipher/natshold",
-            "//packages/envoy/internal/cipher/store/serviceends",
             "//packages/envoy/internal/contracts",
             "//packages/envoy/internal/holdrecord",
             "//packages/envoy/internal/testpg/testdb",
@@ -738,7 +735,6 @@ go_test(
             "//packages/envoy/hosttool",
             "//packages/envoy/internal/bus/signedrecord",
             "//packages/envoy/internal/cipher/natshold",
-            "//packages/envoy/internal/cipher/store/serviceends",
             "//packages/envoy/internal/contracts",
             "//packages/envoy/internal/holdrecord",
             "//packages/envoy/internal/testpg/testdb",
@@ -756,7 +752,6 @@ go_test(
             "//packages/envoy/hosttool",
             "//packages/envoy/internal/bus/signedrecord",
             "//packages/envoy/internal/cipher/natshold",
-            "//packages/envoy/internal/cipher/store/serviceends",
             "//packages/envoy/internal/contracts",
             "//packages/envoy/internal/holdrecord",
             "//packages/envoy/internal/testpg/testdb",
@@ -774,7 +769,6 @@ go_test(
             "//packages/envoy/hosttool",
             "//packages/envoy/internal/bus/signedrecord",
             "//packages/envoy/internal/cipher/natshold",
-            "//packages/envoy/internal/cipher/store/serviceends",
             "//packages/envoy/internal/contracts",
             "//packages/envoy/internal/holdrecord",
             "//packages/envoy/internal/testpg/testdb",
@@ -792,7 +786,6 @@ go_test(
             "//packages/envoy/hosttool",
             "//packages/envoy/internal/bus/signedrecord",
             "//packages/envoy/internal/cipher/natshold",
-            "//packages/envoy/internal/cipher/store/serviceends",
             "//packages/envoy/internal/contracts",
             "//packages/envoy/internal/holdrecord",
             "//packages/envoy/internal/testpg/testdb",
@@ -810,7 +803,6 @@ go_test(
             "//packages/envoy/hosttool",
             "//packages/envoy/internal/bus/signedrecord",
             "//packages/envoy/internal/cipher/natshold",
-            "//packages/envoy/internal/cipher/store/serviceends",
             "//packages/envoy/internal/contracts",
             "//packages/envoy/internal/holdrecord",
             "//packages/envoy/internal/testpg/testdb",
@@ -828,7 +820,6 @@ go_test(
             "//packages/envoy/hosttool",
             "//packages/envoy/internal/bus/signedrecord",
             "//packages/envoy/internal/cipher/natshold",
-            "//packages/envoy/internal/cipher/store/serviceends",
             "//packages/envoy/internal/contracts",
             "//packages/envoy/internal/holdrecord",
             "//packages/envoy/internal/testpg/testdb",
diff --git a/packages/envoy/cmd/cipherd/main.go b/packages/envoy/cmd/cipherd/main.go
index e91d46dbaa9..e3561e763f3 100644
--- a/packages/envoy/cmd/cipherd/main.go
+++ b/packages/envoy/cmd/cipherd/main.go
@@ -2072,8 +2072,9 @@ func checkSignInClient(ctx context.Context, signIn approval.SignIn, arm oidc.Wai
 // (issuerKeysCommand, issuer_keys.go), `profiles check` (profilesCommand, profilescheck.go),
 // `approvals count` (approvalsCommand, approvals.go), `policy-config` (policyConfigCommand,
 // policyconfig.go), `policy-head` (policyHeadCommand, policyhead.go), `policy-addresses`
-// (policyAddressesCommand, policyaddresses.go) and `end-restored-rights`
-// (endRestoredRightsCommand, end_restored_rights.go).
+// (policyAddressesCommand, policyaddresses.go), `end-restored-rights`
+// (endRestoredRightsCommand, end_restored_rights.go) and `reconcile-service-ends`
+// (reconcileServiceEndsCommand, reconcile_service_ends.go).
 const (
 	endSessionsCommand = "end-sessions"
 	versionsCommand    = "versions"
@@ -2109,6 +2110,11 @@ func runSubcommand(ctx context.Context, args []string, stdout, stderr io.Writer)
 			return 2
 		}
 		return oldSessions(ctx, stdout, stderr)
+	case reconcileServiceEndsCommand:
+		if !noArgument(args, stderr) {
+			return 2
+		}
+		return runReconcileServiceEnds(ctx, stdout, stderr)
 	case profilesCommand:
 		if len(args) < 2 || args[1] != profilesCheckCommand {
 			fmt.Fprintln(stderr, profilesCheckUsage)
@@ -2136,8 +2142,8 @@ func runSubcommand(ctx context.Context, args []string, stdout, stderr io.Writer)
 			removedAirlockCheckCommand, profilesCheckForm)
 		return 2
 	}
-	fmt.Fprintf(stderr, "broker: unknown subcommand %q; the subcommands are %s <login>, %s, %s, %s, %s add|activate <id>|list, %s, %s, %s, %s, %s, %s and %s, and broker with no argument serves\n",
-		args[0], endSessionsCommand, versionsCommand, revokeDispatchSignInsCommand, oldSessionsCommand, issuerKeysCommand, profilesCheckForm, approvalsCountForm, policyConfigForm, policyHeadForm, judgeDispatchCheckCommand, policyAddressesForm, endRestoredRightsForm)
+	fmt.Fprintf(stderr, "broker: unknown subcommand %q; the subcommands are %s <login>, %s, %s, %s, %s add|activate <id>|list, %s, %s, %s, %s, %s, %s, %s and %s, and broker with no argument serves\n",
+		args[0], endSessionsCommand, versionsCommand, revokeDispatchSignInsCommand, oldSessionsCommand, issuerKeysCommand, profilesCheckForm, approvalsCountForm, policyConfigForm, policyHeadForm, judgeDispatchCheckCommand, policyAddressesForm, endRestoredRightsForm, reconcileServiceEndsCommand)
 	return 2
 }
 
diff --git a/packages/envoy/cmd/cipherd/reconcile_service_ends.go b/packages/envoy/cmd/cipherd/reconcile_service_ends.go
new file mode 100644
index 00000000000..ba42d4b0a4f
--- /dev/null
+++ b/packages/envoy/cmd/cipherd/reconcile_service_ends.go
@@ -0,0 +1,138 @@
+package main
+
+import (
+	"context"
+	"fmt"
+	"io"
+	"os"
+	"slices"
+	"time"
+
+	"github.com/jackc/pgx/v5"
+
+	"github.com/sjawhar/envoy/internal/cipher/config"
+	"github.com/sjawhar/envoy/internal/cipher/ends"
+	"github.com/sjawhar/envoy/internal/cipher/enroll"
+	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
+	"github.com/sjawhar/envoy/internal/cipher/requests"
+	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
+	"github.com/sjawhar/envoy/internal/oidc"
+)
+
+const reconcileServiceEndsCommand = "reconcile-service-ends"
+
+func runReconcileServiceEnds(ctx context.Context, stdout, stderr io.Writer) int {
+	cfg, err := config.Load(os.Getenv)
+	if err != nil {
+		fmt.Fprintf(stderr, "%s: %v\n", reconcileServiceEndsCommand, err)
+		return 2
+	}
+	st, err := openStore(ctx, cfg)
+	if err != nil {
+		fmt.Fprintf(stderr, "%s: the broker's database: %v\n", reconcileServiceEndsCommand, err)
+		return 1
+	}
+	defer st.Close()
+	login, err := openLoginDatabase(ctx, cfg, st, nil)
+	if err != nil {
+		fmt.Fprintf(stderr, "%s: %v\n", reconcileServiceEndsCommand, err)
+		return 1
+	}
+	defer login.Close()
+	// This command verifies no token, so it asks no issuer for its keys.
+	identities, err := identityboot.Open(ctx, cfg.Identity, func(_ context.Context, issuer string) (*oidc.Keys, error) { return oidc.NewKeysAt(issuer), nil })
+	if err != nil {
+		fmt.Fprintf(stderr, "%s: %v\n", reconcileServiceEndsCommand, err)
+		return 2
+	}
+	enrollments, err := enroll.New(&enroll.Service{
+		Store: st, Skew: time.Duration(cfg.ProofSkewSeconds) * time.Second, Subjects: identities.Registry, ActorPilot: cfg.ActorPilot,
+	}, requests.PendingEnder{})
+	if err != nil {
+		fmt.Fprintf(stderr, "%s: %v\n", reconcileServiceEndsCommand, err)
+		return 1
+	}
+	r := reconciler{login: ends.Store{Pool: login.Pool, Schema: login.Schema}, broker: serviceends.Store{Pool: st.Pool}, enrollments: enrollments}
+	changed, failed, err := r.run(ctx)
+	if err != nil {
+		fmt.Fprintf(stderr, "%s: changed nothing: %v\n", reconcileServiceEndsCommand, err)
+		return 1
+	}
+	fmt.Fprintf(stdout, "ends stored in the login's database: %d\nends stored in the broker's database: %d\nmachine logins ended: %d\nenrollments ended: %d\n",
+		changed.login, changed.broker, changed.logins, changed.enrollments)
+	for _, err := range failed {
+		fmt.Fprintf(stderr, "%s: %v\n", reconcileServiceEndsCommand, err)
+	}
+	if len(failed) != 0 {
+		fmt.Fprintf(stderr, "%s: not finished: run it again\n", reconcileServiceEndsCommand)
+		return 1
+	}
+	return 0
+}
+
+type reconciler struct {
+	login       ends.Store
+	broker      serviceends.Store
+	enrollments *enroll.Service
+}
+
+type reconciled struct{ login, broker, logins, enrollments int }
+
+// run gives each side what the other one has, and goes on after an end that it could not give. It ends what an
+// end takes on the broker's side also where that side has the end already: a restore of an older backup can
+// bring back a machine login or an enrollment beside it.
+func (r reconciler) run(ctx context.Context) (changed reconciled, failed []error, err error) {
+	atLogin, err := r.login.Ends(ctx)
+	if err != nil {
+		return reconciled{}, nil, fmt.Errorf("the login's database: %w", err)
+	}
+	atBroker, err := r.broker.Ends(ctx)
+	if err != nil {
+		return reconciled{}, nil, fmt.Errorf("the broker's database: %w", err)
+	}
+	for _, end := range mergeEnds(atLogin, atBroker) {
+		met, err := r.endAtBroker(ctx, end)
+		if err != nil {
+			failed = append(failed, fmt.Errorf("the broker's database: the end of the %s %s: %w", end.Kind, end.Record, err))
+		} else {
+			changed.logins += met.NewLogins
+			changed.enrollments += met.NewEnrollments
+			if !slices.ContainsFunc(atBroker, func(stored serviceends.End) bool { return sameRecord(stored, end) && stored.At.Equal(end.At) }) {
+				changed.broker++
+			}
+		}
+		taken, err := r.login.Take(ctx, end)
+		if err != nil {
+			failed = append(failed, fmt.Errorf("the login's database: the end of the %s %s: %w", end.Kind, end.Record, err))
+		} else if taken {
+			changed.login++
+		}
+	}
+	return changed, failed, nil
+}
+
+func (r reconciler) endAtBroker(ctx context.Context, end serviceends.End) (met enroll.Inspection, err error) {
+	err = pgx.BeginTxFunc(ctx, r.broker.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
+		met, err = r.enrollments.EndService(ctx, tx, end)
+		return err
+	})
+	return met, err
+}
+
+func sameRecord(a, b serviceends.End) bool { return a.Kind == b.Kind && a.Record == b.Record }
+
+// mergeEnds answers one end for each pod and each account of both sides: a pod's earliest and an account's
+// latest, with the reason and the operator of that one.
+func mergeEnds(sides ...[]serviceends.End) []serviceends.End {
+	var merged []serviceends.End
+	for _, end := range slices.Concat(sides...) {
+		i := slices.IndexFunc(merged, func(have serviceends.End) bool { return sameRecord(have, end) })
+		switch {
+		case i < 0:
+			merged = append(merged, end)
+		case end.Kind == serviceends.KindPod && end.At.Before(merged[i].At), end.Kind == serviceends.KindAccount && end.At.After(merged[i].At):
+			merged[i] = end
+		}
+	}
+	return merged
+}
diff --git a/packages/envoy/cmd/cipherd/reconcile_service_ends_test.go b/packages/envoy/cmd/cipherd/reconcile_service_ends_test.go
new file mode 100644
index 00000000000..c71d7a61749
--- /dev/null
+++ b/packages/envoy/cmd/cipherd/reconcile_service_ends_test.go
@@ -0,0 +1,217 @@
+package main
+
+import (
+	"fmt"
+	"maps"
+	"os"
+	"slices"
+	"strings"
+	"testing"
+	"time"
+
+	"github.com/jackc/pgx/v5"
+
+	"github.com/sjawhar/envoy/internal/cipher/config"
+	"github.com/sjawhar/envoy/internal/cipher/logindb"
+	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
+	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
+	"github.com/sjawhar/envoy/internal/testwait"
+)
+
+const (
+	loginEnds  = "nats_ended"
+	brokerEnds = "service_ends"
+)
+
+func loginDatabaseWithTables(t *testing.T) string {
+	t.Helper()
+	databaseURL := storetest.DatabaseURL(t)
+	login, err := logindb.Open(testwait.Context(t), config.NATSLoginDatabaseVariable, databaseURL, time.Minute)
+	if err != nil {
+		t.Fatal(err)
+	}
+	defer login.Close()
+	if err := login.Migrate(testwait.Context(t)); err != nil {
+		t.Fatal(err)
+	}
+	return databaseURL
+}
+
+func runReconcile(t *testing.T, binary string, settings []string, args ...string) ranAtStart {
+	t.Helper()
+	env := slices.Concat(os.Environ(), productionEnv(t, nil), []string{"BROKER_LISTEN_ADDR=127.0.0.1:0", "BROKER_PUBLIC_URL=http://127.0.0.1:9"}, settings)
+	return runAtStart(t, "broker "+reconcileServiceEndsCommand, binary, env, append([]string{reconcileServiceEndsCommand}, args...)...)
+}
+
+func endsChanged(login, broker, logins, enrollments int) string {
+	return fmt.Sprintf("ends stored in the login's database: %d\nends stored in the broker's database: %d\nmachine logins ended: %d\nenrollments ended: %d\n",
+		login, broker, logins, enrollments)
+}
+
+func storeEndIn(t *testing.T, db *pgx.Conn, table string, end serviceends.End) {
+	t.Helper()
+	if _, err := db.Exec(testwait.Context(t), `insert into `+table+` (kind, record, ended_at, reason, ended_by) values ($1, $2, $3, $4, $5)
+		on conflict (kind, record) do update set ended_at = excluded.ended_at, reason = excluded.reason`,
+		end.Kind, end.Record, end.At, end.Reason, end.By); err != nil {
+		t.Fatal(err)
+	}
+}
+
+func endsIn(t *testing.T, db *pgx.Conn, table string) map[string]string {
+	t.Helper()
+	rows, err := db.Query(testwait.Context(t), `select kind || ' ' || record, ended_at, reason || ' by ' || ended_by from `+table)
+	if err != nil {
+		t.Fatal(err)
+	}
+	stored := map[string]string{}
+	var record, why string
+	var at time.Time
+	if _, err := pgx.ForEachRow(rows, []any{&record, &at, &why}, func() error {
+		stored[record] = at.UTC().Format(time.RFC3339Nano) + " " + why
+		return nil
+	}); err != nil {
+		t.Fatal(err)
+	}
+	return stored
+}
+
+func TestEachDatabaseGetsTheEndsOfTheOther(t *testing.T) {
+	t.Parallel()
+	binary := buildBroker(t)
+	early := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Microsecond)
+	late, never := early.Add(time.Hour), time.Time{}
+	const byLogin, byBroker = "stored at the login", "stored at the broker"
+	for _, databases := range []string{"two databases", "one database"} {
+		t.Run(databases, func(t *testing.T) {
+			t.Parallel()
+			brokerURL := storetest.URL(t)
+			loginURL, settings := brokerURL, []string{"BROKER_DATABASE_URL=" + brokerURL}
+			if databases == "two databases" {
+				loginURL = loginDatabaseWithTables(t)
+				settings = append(settings, config.NATSLoginDatabaseVariable+"="+loginURL)
+			}
+			login, broker := connectTo(t, loginURL), connectTo(t, brokerURL)
+			want, cut := map[string]string{}, []string{}
+			for _, row := range []struct {
+				kind, record  string
+				login, broker time.Time
+				at            time.Time
+				reason        string
+				cut           bool
+			}{
+				{"pod", "only-the-login", early, never, early, byLogin, false},
+				{"pod", "only-the-broker", never, early, early, byBroker, true},
+				{"pod", "earlier-at-the-login", early, late, early, byLogin, false},
+				{"pod", "earlier-at-the-broker", late, early, early, byBroker, false},
+				{"service", "only-the-login@example.com", early, never, early, byLogin, false},
+				{"service", "only-the-broker@example.com", never, early, early, byBroker, true},
+				{"service", "later-at-the-login@example.com", late, early, late, byLogin, false},
+				{"service", "later-at-the-broker@example.com", early, late, late, byBroker, true},
+			} {
+				for _, side := range []struct {
+					db     *pgx.Conn
+					table  string
+					at     time.Time
+					reason string
+				}{{login, loginEnds, row.login, byLogin}, {broker, brokerEnds, row.broker, byBroker}} {
+					if !side.at.IsZero() {
+						storeEndIn(t, side.db, side.table, serviceends.End{Kind: row.kind, Record: row.record, At: side.at, Reason: side.reason, By: pathOperator})
+					}
+				}
+				want[row.kind+" "+row.record] = row.at.Format(time.RFC3339Nano) + " " + row.reason + " by " + pathOperator
+				if row.cut {
+					cut = append(cut, row.kind+" "+row.record)
+				}
+			}
+			slices.Sort(cut)
+			for run, printed := range []string{endsChanged(4, 4, 0, 0), endsChanged(0, 0, 0, 0)} {
+				if ran := runReconcile(t, binary, settings); ran.exit != 0 || ran.stdout != printed {
+					t.Errorf("run %d exited %d and printed %q (%s), want 0 and %q", run+1, ran.exit, ran.stdout, ran.stderr, printed)
+				}
+				for side, stored := range map[string]map[string]string{"login's": endsIn(t, login, loginEnds), "broker's": endsIn(t, broker, brokerEnds)} {
+					for record, end := range want {
+						if stored[record] != end {
+							t.Errorf("after run %d the %s database has the end of %s as %q, want %q", run+1, side, record, stored[record], end)
+						}
+					}
+				}
+				rows, err := login.Query(testwait.Context(t), `select kind || ' ' || record from nats_cuts order by 1`)
+				if err != nil {
+					t.Fatal(err)
+				}
+				if cuts, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(cuts, cut) {
+					t.Errorf("after run %d the hub has to cut the connections of %q (%v), want %q", run+1, cuts, err, cut)
+				}
+			}
+		})
+	}
+}
+
+func TestAnEndThatCannotBeStoredLeavesTheOthersStoredAndTheCommandUnfinished(t *testing.T) {
+	t.Parallel()
+	binary, brokerURL, loginURL := buildBroker(t), storetest.URL(t), loginDatabaseWithTables(t)
+	settings := []string{"BROKER_DATABASE_URL=" + brokerURL, config.NATSLoginDatabaseVariable + "=" + loginURL}
+	login, broker := connectTo(t, loginURL), connectTo(t, brokerURL)
+	at := time.Now().Add(-time.Hour)
+	for _, pod := range []string{"1-refused-by-the-broker", "2-of-the-login"} {
+		storeEndIn(t, login, loginEnds, serviceends.End{Kind: "pod", Record: pod, At: at, Reason: "a test ends it", By: pathOperator})
+	}
+	for _, pod := range []string{"1-refused-by-the-login", "2-of-the-broker"} {
+		storeEndIn(t, broker, brokerEnds, serviceends.End{Kind: "pod", Record: pod, At: at, Reason: "a test ends it", By: pathOperator})
+	}
+	change := func(db *pgx.Conn, sql string) {
+		t.Helper()
+		if _, err := db.Exec(testwait.Context(t), sql); err != nil {
+			t.Fatal(err)
+		}
+	}
+	change(login, `alter table nats_ended add constraint refused check (record <> '1-refused-by-the-login')`)
+	change(broker, `alter table service_ends add constraint refused check (record <> '1-refused-by-the-broker')`)
+
+	ran := runReconcile(t, binary, settings)
+	if ran.exit != 1 || ran.stdout != endsChanged(1, 1, 0, 0) {
+		t.Errorf("with one end refused on each side the command exited %d and printed %q, want 1 and %q", ran.exit, ran.stdout, endsChanged(1, 1, 0, 0))
+	}
+	for _, names := range []string{"the login's database: the end of the pod 1-refused-by-the-login", "the broker's database: the end of the pod 1-refused-by-the-broker", "not finished"} {
+		if !strings.Contains(ran.stderr, names) {
+			t.Errorf("the command said %q, want %q in it", ran.stderr, names)
+		}
+	}
+
+	change(login, `alter table nats_ended drop constraint refused`)
+	change(broker, `alter table service_ends drop constraint refused`)
+	if ran := runReconcile(t, binary, settings); ran.exit != 0 || ran.stdout != endsChanged(1, 1, 0, 0) {
+		t.Errorf("the run after it exited %d and printed %q (%s), want 0 and %q", ran.exit, ran.stdout, ran.stderr, endsChanged(1, 1, 0, 0))
+	}
+	if there, here := endsIn(t, login, loginEnds), endsIn(t, broker, brokerEnds); len(there) != 4 || !maps.Equal(there, here) {
+		t.Errorf("the login's database has the ends %v and the broker's %v, want the same four", there, here)
+	}
+}
+
+func TestReconcileServiceEndsNamesWhatItCannotUse(t *testing.T) {
+	t.Parallel()
+	const away = "postgres://broker@127.0.0.1:9/broker?sslmode=disable"
+	binary := buildBroker(t)
+	for _, row := range []struct {
+		name          string
+		broker, login string
+		args          []string
+		exit          int
+		names         string
+	}{
+		{"an argument", away, away, []string{"extra"}, 2, reconcileServiceEndsCommand},
+		{"no database of the broker", "", "", nil, 2, "BROKER_DATABASE_URL"},
+		{"the broker database is away", away, "", nil, 1, "the broker's database"},
+		{"the login database is away", storetest.URL(t), away, nil, 1, "the login's database"},
+		{"the broker database has no table", storetest.DatabaseURL(t), loginDatabaseWithTables(t), nil, 1, brokerEnds},
+		{"the login database has no table", storetest.URL(t), storetest.DatabaseURL(t), nil, 1, loginEnds},
+	} {
+		t.Run(row.name, func(t *testing.T) {
+			t.Parallel()
+			ran := runReconcile(t, binary, []string{"BROKER_DATABASE_URL=" + row.broker, config.NATSLoginDatabaseVariable + "=" + row.login}, row.args...)
+			if ran.exit != row.exit || ran.stdout != "" || !strings.Contains(ran.stderr, row.names) {
+				t.Errorf("exit %d, %q, %q; want %d, nothing printed as done and %q named", ran.exit, ran.stdout, ran.stderr, row.exit, row.names)
+			}
+		})
+	}
+}
diff --git a/packages/envoy/cmd/cipherd/stored_ends_live_test.go b/packages/envoy/cmd/cipherd/stored_ends_live_test.go
index 97cb3eba85c..1c55412f7b9 100644
--- a/packages/envoy/cmd/cipherd/stored_ends_live_test.go
+++ b/packages/envoy/cmd/cipherd/stored_ends_live_test.go
@@ -8,6 +8,7 @@ import (
 	"maps"
 	"net/http"
 	"net/url"
+	"os"
 	"slices"
 	"strings"
 	"testing"
@@ -20,6 +21,7 @@ import (
 	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
 	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
 	"github.com/sjawhar/envoy/internal/oidc/oidctest"
+	"github.com/sjawhar/envoy/internal/testpg/testdb"
 	"github.com/sjawhar/envoy/internal/testwait"
 	"github.com/sjawhar/envoy/natscred"
 )
@@ -30,6 +32,9 @@ const (
 	unendedPod       = "0f7c1c0e-1111-4222-8333-444455558888"
 	unendedRegistrar = "0f7c1c0e-1111-4222-8333-444455559999"
 	unendedSession   = "ses_unended"
+	endedOperatorPod = "0f7c1c0e-1111-4222-8333-44445555aaaa"
+	endedMoverPod    = "0f7c1c0e-1111-4222-8333-44445555bbbb"
+	lateEndedPod     = "0f7c1c0e-1111-4222-8333-44445555cccc"
 
 	storedEndsServices = "BROKER_NATS_SERVICES=operator/-/*=" + pathOperator + " jsread/-/*=" + podAccount
 )
@@ -229,6 +234,7 @@ func TestStoredEndsAcrossCopiesAndRestores(t *testing.T) {
 		s.requireEachCopyDecides(t, loginURL)
 	})
 	t.Run("a-restart-without-the-logins-database", restartWithoutTheLoginsDatabase)
+	t.Run("ends-of-the-login-alone-and-a-restored-broker", endsOfTheLoginAloneAndARestoredBroker)
 }
 
 func (s *endsStand) requireEachCopyDecides(t *testing.T, loginURL string) {
@@ -285,3 +291,115 @@ func restartWithoutTheLoginsDatabase(t *testing.T) {
 		t.Errorf("a token names the path %q and the problem %q without the login's database, want none and try_again", path, problem)
 	}
 }
+
+func (s *endsStand) reconcile(t *testing.T, databaseURL, when, want string) {
+	t.Helper()
+	ran := runAtStart(t, "broker "+reconcileServiceEndsCommand, s.binary, slices.Concat(productionEnv(t, s.env), s.env, []string{"BROKER_DATABASE_URL=" + databaseURL}), reconcileServiceEndsCommand)
+	if ran.exit != 0 || ran.stdout != want {
+		t.Fatalf("%s the command exited %d and printed %q (%s), want 0 and %q", when, ran.exit, ran.stdout, ran.stderr, want)
+	}
+}
+
+func (s *endsStand) requireAtThePaths(t *testing.T, when string) {
+	t.Helper()
+	for _, caller := range []struct {
+		name, account, pod string
+		refused            bool
+	}{
+		{"the operator from its ended pod", pathOperator, endedOperatorPod, true}, {"the operator from another pod", pathOperator, unendedPod, false},
+		{"the mover from its ended pod", pathMover, endedMoverPod, true}, {"the mover from another pod", pathMover, unendedPod, false},
+	} {
+		status, answer := newPlainBroker(s.brokers[0].Addr).callAs(t, http.MethodGet, "/v1/nats/sessions/"+unendedSession+"/path",
+			mintPodToken(t, s.cluster, s.key, caller.account, pathHubAudience, caller.pod), "", "")
+		if ended := status == http.StatusForbidden && answer["error"] == "service_ended"; ended != caller.refused || !ended && status != http.StatusOK {
+			t.Errorf("%s: a read of a path by %s = %d %v, want it refused as ended: %t", when, caller.name, status, answer, caller.refused)
+		}
+	}
+}
+
+func endsOfTheLoginAloneAndARestoredBroker(t *testing.T) {
+	t.Parallel()
+	s, loginURL := newEndsStand(t), storetest.DatabaseURL(t)
+	s.env = append(s.env, config.NATSLoginDatabaseVariable+"="+loginURL, "BROKER_SERVICES="+registrarService+"="+podAccount)
+	settings := append(s.cuts(t), storedEndsServices+" connection-cut/-/*="+cutBroker+" session-move/-/*="+pathMover)
+	s.start(t, settings)
+	callers := s.tradeBeforeTheEnds(t, s.brokers[0])
+	pods := podBroker{t: t, base: "http://" + s.brokers[0].Addr, issuer: s.cluster, key: s.key, audience: enrolmentAudience}
+	daemon := pods.logIn(registrarService, registrarAccount)
+	dormant, live, other := pods.enroll(daemon, endedPod, podAccount, "ses_dormant"), pods.enroll(daemon, endedPod+"-", podAccount, "ses_live"), pods.enroll(daemon, unendedPod, podAccount, "ses_other")
+	own := connectTo(t, s.databaseURL)
+	change := func(db *pgx.Conn, sql string, args ...any) {
+		t.Helper()
+		if _, err := db.Exec(testwait.Context(t), sql, args...); err != nil {
+			t.Fatal(err)
+		}
+	}
+	change(own, `update enrollments set revoked_at = now(), dormant_since = now(), carry_principal = coalesce(carry_principal, 'example') where id = $1`, dormant.enrollmentID)
+	change(own, `update enrollments set runtime_id = $2 where id = $1`, live.enrollmentID, endedPod)
+	change(own, `update launcher_credentials set pod_uid = $2 where id = $1`, daemon.credentialID, endedRegistrar)
+	if err := own.Close(t.Context()); err != nil {
+		t.Fatal(err)
+	}
+	stopBroker(t, s.brokers[0])
+	s.brokers = nil
+	from, err := url.Parse(s.databaseURL)
+	if err != nil {
+		t.Fatal(err)
+	}
+	backupURL := testdb.DatabaseOn(t, os.Getenv(storetest.DatabaseURLEnv), strings.TrimPrefix(from.Path, "/"), "broker_test", "search_path="+from.Query().Get("search_path"))
+	s.start(t, settings)
+
+	login := connectTo(t, loginURL)
+	own = connectTo(t, s.databaseURL)
+	first := s.cutoff.Add(10 * time.Minute)
+	atLogin := func(kind, record string, at time.Time) {
+		t.Helper()
+		storeEndIn(t, login, loginEnds, serviceends.End{Kind: kind, Record: record, At: at, Reason: "a release before this one stored it", By: pathOperator})
+	}
+	for _, pod := range []string{endedPod, endedRegistrar, endedOperatorPod, endedMoverPod} {
+		atLogin("pod", pod, first)
+	}
+	atLogin("service", poolFleetAccount, s.cutoff.Add(-20*time.Second))
+	s.requireDecides(t, "before the first copy", s.brokers[0], callers, false)
+	s.requireAtThePaths(t, "before the first copy")
+
+	s.reconcile(t, s.databaseURL, "at the first copy", endsChanged(0, 5, 2, 2))
+	s.requireDecides(t, "after the first copy", s.brokers[0], callers, true)
+	s.requireAtThePaths(t, "after the first copy")
+
+	atLogin("pod", lateEndedPod, first.Add(time.Minute))
+	atLogin("service", poolFleetAccount, s.cutoff.Add(-10*time.Second))
+	s.reconcile(t, s.databaseURL, "at the last copy", endsChanged(0, 2, 0, 0))
+	want := endsIn(t, login, loginEnds)
+	if stored := endsIn(t, own, brokerEnds); len(want) != 6 || !maps.Equal(stored, want) {
+		t.Errorf("after the last copy the broker's database has the ends %v, want the six of the login's %v", stored, want)
+	}
+
+	s.reconcile(t, backupURL, "on the restored database", endsChanged(0, 6, 2, 2))
+	restored := connectTo(t, backupURL)
+	if stored := endsIn(t, restored, brokerEnds); !maps.Equal(stored, want) {
+		t.Errorf("the restored database has the ends %v, want %v", stored, want)
+	}
+	requireEnded := func(when string) {
+		t.Helper()
+		rows, err := restored.Query(testwait.Context(t), `select id::text from enrollments where revoked_at is null or dormant_since is not null`)
+		if err != nil {
+			t.Fatal(err)
+		}
+		if going, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(going, []string{other.enrollmentID}) {
+			t.Errorf("%s the enrollments %v go on (%v), want that of the pod that has not ended alone: %s", when, going, err, other.enrollmentID)
+		}
+		if logins := countRows(t, restored, `select count(*) from launcher_credentials where id = $1 and revoked_at is null and expires_at > now()`, daemon.credentialID); logins != 0 {
+			t.Errorf("%s %d machine logins of the ended pod are live, want none", when, logins)
+		}
+	}
+	requireEnded("after the restore")
+	change(restored, `update enrollments set revoked_at = null where id = $1`, live.enrollmentID)
+	change(restored, `update launcher_credentials set expires_at = now() + interval '1 hour' where id = $1`, daemon.credentialID)
+	s.reconcile(t, backupURL, "with rights beside an end that both databases have", endsChanged(0, 0, 1, 1))
+	requireEnded("after the second run on the restored database")
+
+	s.databaseURL, s.env = backupURL, append(s.env, "BROKER_DATABASE_URL="+backupURL)
+	s.start(t, settings)
+	s.requireDecides(t, "on the restored database", s.brokers[0], callers, true)
+}
diff --git a/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-broker-gets-nothing.patch b/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-broker-gets-nothing.patch
new file mode 100644
index 00000000000..ae7ad123c84
--- /dev/null
+++ b/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-broker-gets-nothing.patch
@@ -0,0 +1,15 @@
+# service-end-reconcile-broker-gets-nothing: the broker's database does not get the ends of the login's.
+# package: ./cmd/cipherd/
+# must fail: TestEachDatabaseGetsTheEndsOfTheOther/two_databases
+# must fail: TestStoredEndsAcrossCopiesAndRestores/ends-of-the-login-alone-and-a-restored-broker
+--- a/packages/envoy/cmd/cipherd/reconcile_service_ends.go
++++ b/packages/envoy/cmd/cipherd/reconcile_service_ends.go
+@@ -91,7 +91,7 @@
+ 		return reconciled{}, nil, fmt.Errorf("the broker's database: %w", err)
+ 	}
+ 	for _, end := range mergeEnds(atLogin, atBroker) {
+-		met, err := r.endAtBroker(ctx, end)
++		met, err := enroll.Inspection{}, error(nil)
+ 		if err != nil {
+ 			failed = append(failed, fmt.Errorf("the broker's database: the end of the %s %s: %w", end.Kind, end.Record, err))
+ 		} else {
diff --git a/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-copies-the-row-alone.patch b/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-copies-the-row-alone.patch
new file mode 100644
index 00000000000..fc58d39cab8
--- /dev/null
+++ b/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-copies-the-row-alone.patch
@@ -0,0 +1,14 @@
+# service-end-reconcile-copies-the-row-alone: an end is copied to the broker's database and takes no login and no enrollment.
+# package: ./cmd/cipherd/
+# must fail: TestStoredEndsAcrossCopiesAndRestores/ends-of-the-login-alone-and-a-restored-broker
+--- a/packages/envoy/cmd/cipherd/reconcile_service_ends.go
++++ b/packages/envoy/cmd/cipherd/reconcile_service_ends.go
+@@ -113,7 +113,7 @@
+ 
+ func (r reconciler) endAtBroker(ctx context.Context, end serviceends.End) (met enroll.Inspection, err error) {
+ 	err = pgx.BeginTxFunc(ctx, r.broker.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
+-		met, err = r.enrollments.EndService(ctx, tx, end)
++		_, err = serviceends.StoreEnd(ctx, tx, end)
+ 		return err
+ 	})
+ 	return met, err
diff --git a/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-counts-from-its-run.patch b/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-counts-from-its-run.patch
new file mode 100644
index 00000000000..b7c1287c5ec
--- /dev/null
+++ b/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-counts-from-its-run.patch
@@ -0,0 +1,13 @@
+# service-end-reconcile-counts-from-its-run: an end that is copied to the broker's database counts from the time of the run.
+# package: ./cmd/cipherd/
+# must fail: TestEachDatabaseGetsTheEndsOfTheOther/two_databases
+--- a/packages/envoy/cmd/cipherd/reconcile_service_ends.go
++++ b/packages/envoy/cmd/cipherd/reconcile_service_ends.go
+@@ -112,6 +112,7 @@
+ }
+ 
+ func (r reconciler) endAtBroker(ctx context.Context, end serviceends.End) (met enroll.Inspection, err error) {
++	end.At = time.Time{}
+ 	err = pgx.BeginTxFunc(ctx, r.broker.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
+ 		met, err = r.enrollments.EndService(ctx, tx, end)
+ 		return err
diff --git a/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-login-gets-nothing.patch b/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-login-gets-nothing.patch
new file mode 100644
index 00000000000..62eca39f317
--- /dev/null
+++ b/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-login-gets-nothing.patch
@@ -0,0 +1,15 @@
+# service-end-reconcile-login-gets-nothing: the login's database does not get the ends of the broker's.
+# package: ./cmd/cipherd/
+# must fail: TestEachDatabaseGetsTheEndsOfTheOther/two_databases
+# must fail: TestEachDatabaseGetsTheEndsOfTheOther/one_database
+--- a/packages/envoy/cmd/cipherd/reconcile_service_ends.go
++++ b/packages/envoy/cmd/cipherd/reconcile_service_ends.go
+@@ -101,7 +101,7 @@
+ 				changed.broker++
+ 			}
+ 		}
+-		taken, err := r.login.Take(ctx, end)
++		taken, err := false, error(nil)
+ 		if err != nil {
+ 			failed = append(failed, fmt.Errorf("the login's database: the end of the %s %s: %w", end.Kind, end.Record, err))
+ 		} else if taken {
diff --git a/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-says-done-after-a-failure.patch b/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-says-done-after-a-failure.patch
new file mode 100644
index 00000000000..7b932b16a93
--- /dev/null
+++ b/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-says-done-after-a-failure.patch
@@ -0,0 +1,14 @@
+# service-end-reconcile-says-done-after-a-failure: the command leaves with 0 although an end could not be stored.
+# package: ./cmd/cipherd/
+# must fail: TestAnEndThatCannotBeStoredLeavesTheOthersStoredAndTheCommandUnfinished
+--- a/packages/envoy/cmd/cipherd/reconcile_service_ends.go
++++ b/packages/envoy/cmd/cipherd/reconcile_service_ends.go
+@@ -65,7 +65,7 @@
+ 	}
+ 	if len(failed) != 0 {
+ 		fmt.Fprintf(stderr, "%s: not finished: run it again\n", reconcileServiceEndsCommand)
+-		return 1
++		return 0
+ 	}
+ 	return 0
+ }
diff --git a/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-stops-at-a-failure.patch b/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-stops-at-a-failure.patch
new file mode 100644
index 00000000000..14672d0422e
--- /dev/null
+++ b/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-stops-at-a-failure.patch
@@ -0,0 +1,14 @@
+# service-end-reconcile-stops-at-a-failure: one end that cannot be stored keeps the ends after it from both databases.
+# package: ./cmd/cipherd/
+# must fail: TestAnEndThatCannotBeStoredLeavesTheOthersStoredAndTheCommandUnfinished
+--- a/packages/envoy/cmd/cipherd/reconcile_service_ends.go
++++ b/packages/envoy/cmd/cipherd/reconcile_service_ends.go
+@@ -93,7 +93,7 @@
+ 	for _, end := range mergeEnds(atLogin, atBroker) {
+ 		met, err := r.endAtBroker(ctx, end)
+ 		if err != nil {
+-			failed = append(failed, fmt.Errorf("the broker's database: the end of the %s %s: %w", end.Kind, end.Record, err))
++			return changed, append(failed, fmt.Errorf("the broker's database: the end of the %s %s: %w", end.Kind, end.Record, err)), nil
+ 		} else {
+ 			changed.logins += met.NewLogins
+ 			changed.enrollments += met.NewEnrollments
diff --git a/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-takes-a-pods-later-end.patch b/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-takes-a-pods-later-end.patch
new file mode 100644
index 00000000000..b620f5ce8c5
--- /dev/null
+++ b/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-takes-a-pods-later-end.patch
@@ -0,0 +1,14 @@
+# service-end-reconcile-takes-a-pods-later-end: of two ends of a pod the later one wins.
+# package: ./cmd/cipherd/
+# must fail: TestEachDatabaseGetsTheEndsOfTheOther/two_databases
+--- a/packages/envoy/cmd/cipherd/reconcile_service_ends.go
++++ b/packages/envoy/cmd/cipherd/reconcile_service_ends.go
+@@ -130,7 +130,7 @@
+ 		switch {
+ 		case i < 0:
+ 			merged = append(merged, end)
+-		case end.Kind == serviceends.KindPod && end.At.Before(merged[i].At), end.Kind == serviceends.KindAccount && end.At.After(merged[i].At):
++		case end.Kind == serviceends.KindPod && end.At.After(merged[i].At), end.Kind == serviceends.KindAccount && end.At.After(merged[i].At):
+ 			merged[i] = end
+ 		}
+ 	}
diff --git a/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-takes-an-accounts-earlier-end.patch b/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-takes-an-accounts-earlier-end.patch
new file mode 100644
index 00000000000..8611869c34e
--- /dev/null
+++ b/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-takes-an-accounts-earlier-end.patch
@@ -0,0 +1,14 @@
+# service-end-reconcile-takes-an-accounts-earlier-end: of two ends of an account the earlier one wins, so tokens from between them live again.
+# package: ./cmd/cipherd/
+# must fail: TestEachDatabaseGetsTheEndsOfTheOther/two_databases
+--- a/packages/envoy/cmd/cipherd/reconcile_service_ends.go
++++ b/packages/envoy/cmd/cipherd/reconcile_service_ends.go
+@@ -130,7 +130,7 @@
+ 		switch {
+ 		case i < 0:
+ 			merged = append(merged, end)
+-		case end.Kind == serviceends.KindPod && end.At.Before(merged[i].At), end.Kind == serviceends.KindAccount && end.At.After(merged[i].At):
++		case end.Kind == serviceends.KindPod && end.At.Before(merged[i].At), end.Kind == serviceends.KindAccount && end.At.Before(merged[i].At):
+ 			merged[i] = end
+ 		}
+ 	}
diff --git a/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-trusts-a-stored-end.patch b/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-trusts-a-stored-end.patch
new file mode 100644
index 00000000000..d36b7e00582
--- /dev/null
+++ b/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-trusts-a-stored-end.patch
@@ -0,0 +1,15 @@
+# service-end-reconcile-trusts-a-stored-end: an end that the broker's database has already is not applied again, so what a restore brought back beside it goes on.
+# package: ./cmd/cipherd/
+# must fail: TestStoredEndsAcrossCopiesAndRestores/ends-of-the-login-alone-and-a-restored-broker
+--- a/packages/envoy/cmd/cipherd/reconcile_service_ends.go
++++ b/packages/envoy/cmd/cipherd/reconcile_service_ends.go
+@@ -91,6 +91,9 @@
+ 		return reconciled{}, nil, fmt.Errorf("the broker's database: %w", err)
+ 	}
+ 	for _, end := range mergeEnds(atLogin, atBroker) {
++		if slices.ContainsFunc(atBroker, func(stored serviceends.End) bool { return sameRecord(stored, end) && stored.At.Equal(end.At) }) {
++			continue
++		}
+ 		met, err := r.endAtBroker(ctx, end)
+ 		if err != nil {
+ 			failed = append(failed, fmt.Errorf("the broker's database: the end of the %s %s: %w", end.Kind, end.Record, err))
diff --git a/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-unread-login-has-no-end.patch b/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-unread-login-has-no-end.patch
new file mode 100644
index 00000000000..fb9ba4aa718
--- /dev/null
+++ b/packages/envoy/cmd/cipherd/testdata/mutants/service-end-reconcile-unread-login-has-no-end.patch
@@ -0,0 +1,14 @@
+# service-end-reconcile-unread-login-has-no-end: a login's database that cannot be read counts as one without an end.
+# package: ./cmd/cipherd/
+# must fail: TestReconcileServiceEndsNamesWhatItCannotUse/the_login_database_has_no_table
+--- a/packages/envoy/cmd/cipherd/reconcile_service_ends.go
++++ b/packages/envoy/cmd/cipherd/reconcile_service_ends.go
+@@ -84,7 +84,7 @@
+ func (r reconciler) run(ctx context.Context) (changed reconciled, failed []error, err error) {
+ 	atLogin, err := r.login.Ends(ctx)
+ 	if err != nil {
+-		return reconciled{}, nil, fmt.Errorf("the login's database: %w", err)
++		atLogin = nil
+ 	}
+ 	atBroker, err := r.broker.Ends(ctx)
+ 	if err != nil {
diff --git a/packages/envoy/internal/cipher/ends/BUILD.bazel b/packages/envoy/internal/cipher/ends/BUILD.bazel
index 8af5f7aac4c..63a2bd68a83 100644
--- a/packages/envoy/internal/cipher/ends/BUILD.bazel
+++ b/packages/envoy/internal/cipher/ends/BUILD.bazel
@@ -7,6 +7,7 @@ go_library(
     visibility = ["//packages/envoy:__subpackages__"],
     deps = [
         "//packages/envoy/internal/cipher/logindb",
+        "//packages/envoy/internal/cipher/store/serviceends",
         "@com_github_jackc_pgx_v5//:pgx",
         "@com_github_jackc_pgx_v5//pgxpool",
     ],
@@ -21,6 +22,7 @@ go_test(
     deps = [
         ":ends",
         "//packages/envoy/internal/cipher/logindb",
+        "//packages/envoy/internal/cipher/store/serviceends",
         "//packages/envoy/internal/cipher/store/storetest",
         "//packages/envoy/internal/testwait",
         "//packages/envoy/testpool",
diff --git a/packages/envoy/internal/cipher/ends/ends.go b/packages/envoy/internal/cipher/ends/ends.go
index aab97c8451d..ed683d3476b 100644
--- a/packages/envoy/internal/cipher/ends/ends.go
+++ b/packages/envoy/internal/cipher/ends/ends.go
@@ -17,6 +17,7 @@ import (
 	"github.com/jackc/pgx/v5/pgxpool"
 
 	"github.com/sjawhar/envoy/internal/cipher/logindb"
+	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
 )
 
 const (
@@ -182,6 +183,52 @@ func (s Store) end(ctx context.Context, kind, record, reason, by, cause string)
 	return ended, nil
 }
 
+// Ends answers each pod and each account that has ended.
+func (s Store) Ends(ctx context.Context) ([]serviceends.End, error) {
+	rows, err := s.Pool.Query(ctx, `select kind, record, reason, ended_by, ended_at from `+s.table("nats_ended")+` order by kind, record`)
+	if err != nil {
+		return nil, fmt.Errorf("ends: read the ended pods and accounts: %w", err)
+	}
+	stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[serviceends.End])
+	if err != nil {
+		return nil, fmt.Errorf("ends: read the ended pods and accounts: %w", err)
+	}
+	return stored, nil
+}
+
+// Take stores an end that the broker's own database has, with the time that it counts from there, and answers
+// whether this database had none or another one. A pod keeps its earliest end and an account its latest. The
+// row that has the connections cut is written only where a connection can be left: for a pod that had not ended
+// here, and for an account whose tokens end later than before.
+func (s Store) Take(ctx context.Context, end serviceends.End) (changed bool, err error) {
+	cause := causePod
+	if end.Kind == kindAccount {
+		cause = causeAccount
+	}
+	err = logindb.InTx(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
+		stored, err := tx.Exec(ctx, `insert into `+s.table("nats_ended")+` (kind, record, ended_at, reason, ended_by)
+			values ($1, $2, $3, $4, $5) on conflict (kind, record) do nothing`, end.Kind, end.Record, end.At, end.Reason, end.By)
+		if err != nil {
+			return false, fmt.Errorf("ends: take the end of a %s: %w", end.Kind, err)
+		}
+		first := stored.RowsAffected() == 1
+		if !first {
+			stored, err = tx.Exec(ctx, `update `+s.table("nats_ended")+` set ended_at = $3, reason = $4, ended_by = $5
+				where kind = $1 and record = $2 and case kind when 'pod' then ended_at > $3 else ended_at < $3 end`,
+				end.Kind, end.Record, end.At, end.Reason, end.By)
+			if err != nil {
+				return false, fmt.Errorf("ends: take the end of a %s: %w", end.Kind, err)
+			}
+		}
+		changed = stored.RowsAffected() == 1
+		if first || changed && end.Kind == kindAccount {
+			_, err = s.Write(ctx, tx, end.Kind, end.Record, cause)
+		}
+		return err == nil, err
+	})
+	return changed && err == nil, err
+}
+
 func (s Store) selectIsEnded() string {
 	return `select exists (select from ` + s.table("nats_ended") + ` where kind = 'pod' and record = $1)
 		or exists (select from ` + s.table("nats_ended") + ` where kind = 'service' and record = $2 and ended_at >= $3)`
diff --git a/packages/envoy/internal/cipher/ends/ends_test.go b/packages/envoy/internal/cipher/ends/ends_test.go
index 90e44c9d3b7..51bd31cfb51 100644
--- a/packages/envoy/internal/cipher/ends/ends_test.go
+++ b/packages/envoy/internal/cipher/ends/ends_test.go
@@ -14,6 +14,7 @@ import (
 
 	"github.com/sjawhar/envoy/internal/cipher/ends"
 	"github.com/sjawhar/envoy/internal/cipher/logindb"
+	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
 	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
 	"github.com/sjawhar/envoy/internal/testwait"
 	"github.com/sjawhar/envoy/testpool"
@@ -307,3 +308,44 @@ func TestEachProcessReadsWhenAnyOfThemLastLooked(t *testing.T) {
 	require.NoError(t, err)
 	require.Less(t, since, time.Minute)
 }
+
+func TestAnEndOfTheBrokersDatabaseIsTakenWithItsTimeAndCutsOnlyWhatCanBeLeft(t *testing.T) {
+	t.Parallel()
+	s := fixture(t)
+	at := time.Now().Add(-time.Hour).Truncate(time.Microsecond)
+	end := func(kind, record string, at time.Time) serviceends.End {
+		return serviceends.End{Kind: kind, Record: record, Reason: "at " + at.UTC().Format(time.TimeOnly), By: by, At: at}
+	}
+	for _, step := range []struct {
+		name         string
+		end          serviceends.End
+		stored       time.Time
+		changed, cut bool
+	}{
+		{"a pod that had not ended", end("pod", podUID, at), at, true, true},
+		{"the same end of the pod", end("pod", podUID, at), at, false, false},
+		{"a later end of the pod", end("pod", podUID, at.Add(time.Minute)), at, false, false},
+		{"an earlier end of the pod", end("pod", podUID, at.Add(-time.Minute)), at.Add(-time.Minute), true, false},
+		{"an account that had not ended", end("service", account, at), at, true, true},
+		{"the same end of the account", end("service", account, at), at, false, false},
+		{"an earlier end of the account", end("service", account, at.Add(-time.Minute)), at, false, false},
+		{"a later end of the account", end("service", account, at.Add(time.Minute)), at.Add(time.Minute), true, true},
+	} {
+		before := len(open(t, s))
+		changed, err := s.Take(t.Context(), step.end)
+		require.NoError(t, err, step.name)
+		require.Equal(t, step.changed, changed, step.name)
+		rows := open(t, s)
+		if step.cut {
+			require.Len(t, rows, before+1, "%s: no row has its connections cut", step.name)
+			require.Equal(t, [2]string{step.end.Kind, step.end.Record}, [2]string{rows[before].Kind, rows[before].Record}, step.name)
+		} else {
+			require.Len(t, rows, before, "%s: a row cuts connections that had to go before", step.name)
+		}
+		stored, err := s.Ends(t.Context())
+		require.NoError(t, err)
+		i := slices.IndexFunc(stored, func(e serviceends.End) bool { return e.Kind == step.end.Kind })
+		require.True(t, stored[i].At.Equal(step.stored), "%s: the end counts from %s, want %s", step.name, stored[i].At, step.stored)
+		require.Equal(t, "at "+step.stored.UTC().Format(time.TimeOnly), stored[i].Reason, "%s: the reason is another end's", step.name)
+	}
+}
diff --git a/packages/envoy/internal/cipher/ends/testdata/mutants/service-end-taken-end-counts-from-its-run.patch b/packages/envoy/internal/cipher/ends/testdata/mutants/service-end-taken-end-counts-from-its-run.patch
new file mode 100644
index 00000000000..4b35f16ab55
--- /dev/null
+++ b/packages/envoy/internal/cipher/ends/testdata/mutants/service-end-taken-end-counts-from-its-run.patch
@@ -0,0 +1,16 @@
+# service-end-taken-end-counts-from-its-run: an end that is copied to the login's database counts from the time of the run.
+# package: ./internal/cipher/ends/
+# must fail: TestAnEndOfTheBrokersDatabaseIsTakenWithItsTimeAndCutsOnlyWhatCanBeLeft
+# package: ./cmd/cipherd/
+# must fail: TestEachDatabaseGetsTheEndsOfTheOther/two_databases
+--- a/packages/envoy/internal/cipher/ends/ends.go
++++ b/packages/envoy/internal/cipher/ends/ends.go
+@@ -207,7 +207,7 @@
+ 	}
+ 	err = logindb.InTx(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
+ 		stored, err := tx.Exec(ctx, `insert into `+s.table("nats_ended")+` (kind, record, ended_at, reason, ended_by)
+-			values ($1, $2, $3, $4, $5) on conflict (kind, record) do nothing`, end.Kind, end.Record, end.At, end.Reason, end.By)
++			values ($1, $2, $3, $4, $5) on conflict (kind, record) do nothing`, end.Kind, end.Record, time.Now(), end.Reason, end.By)
+ 		if err != nil {
+ 			return false, fmt.Errorf("ends: take the end of a %s: %w", end.Kind, err)
+ 		}
diff --git a/packages/envoy/internal/cipher/ends/testdata/mutants/service-end-taken-end-cuts-at-each-run.patch b/packages/envoy/internal/cipher/ends/testdata/mutants/service-end-taken-end-cuts-at-each-run.patch
new file mode 100644
index 00000000000..9230322d2f7
--- /dev/null
+++ b/packages/envoy/internal/cipher/ends/testdata/mutants/service-end-taken-end-cuts-at-each-run.patch
@@ -0,0 +1,16 @@
+# service-end-taken-end-cuts-at-each-run: each run has the connections of each end cut again.
+# package: ./internal/cipher/ends/
+# must fail: TestAnEndOfTheBrokersDatabaseIsTakenWithItsTimeAndCutsOnlyWhatCanBeLeft
+# package: ./cmd/cipherd/
+# must fail: TestEachDatabaseGetsTheEndsOfTheOther/two_databases
+--- a/packages/envoy/internal/cipher/ends/ends.go
++++ b/packages/envoy/internal/cipher/ends/ends.go
+@@ -221,7 +221,7 @@
+ 			}
+ 		}
+ 		changed = stored.RowsAffected() == 1
+-		if first || changed && end.Kind == kindAccount {
++		if first || end.Kind != "" {
+ 			_, err = s.Write(ctx, tx, end.Kind, end.Record, cause)
+ 		}
+ 		return err == nil, err
diff --git a/packages/envoy/internal/cipher/ends/testdata/mutants/service-end-taken-end-moves-a-pods-end.patch b/packages/envoy/internal/cipher/ends/testdata/mutants/service-end-taken-end-moves-a-pods-end.patch
new file mode 100644
index 00000000000..ea426ec0850
--- /dev/null
+++ b/packages/envoy/internal/cipher/ends/testdata/mutants/service-end-taken-end-moves-a-pods-end.patch
@@ -0,0 +1,14 @@
+# service-end-taken-end-moves-a-pods-end: a later end of a pod replaces its first one.
+# package: ./internal/cipher/ends/
+# must fail: TestAnEndOfTheBrokersDatabaseIsTakenWithItsTimeAndCutsOnlyWhatCanBeLeft
+--- a/packages/envoy/internal/cipher/ends/ends.go
++++ b/packages/envoy/internal/cipher/ends/ends.go
+@@ -214,7 +214,7 @@
+ 		first := stored.RowsAffected() == 1
+ 		if !first {
+ 			stored, err = tx.Exec(ctx, `update `+s.table("nats_ended")+` set ended_at = $3, reason = $4, ended_by = $5
+-				where kind = $1 and record = $2 and case kind when 'pod' then ended_at > $3 else ended_at < $3 end`,
++				where kind = $1 and record = $2 and ended_at <> $3`,
+ 				end.Kind, end.Record, end.At, end.Reason, end.By)
+ 			if err != nil {
+ 				return false, fmt.Errorf("ends: take the end of a %s: %w", end.Kind, err)
diff --git a/packages/envoy/internal/cipher/ends/testdata/mutants/service-end-taken-end-of-an-account-cuts-nothing.patch b/packages/envoy/internal/cipher/ends/testdata/mutants/service-end-taken-end-of-an-account-cuts-nothing.patch
new file mode 100644
index 00000000000..e8fbb082ea1
--- /dev/null
+++ b/packages/envoy/internal/cipher/ends/testdata/mutants/service-end-taken-end-of-an-account-cuts-nothing.patch
@@ -0,0 +1,16 @@
+# service-end-taken-end-of-an-account-cuts-nothing: an account's later end leaves the connections that tokens from between the two ends opened.
+# package: ./internal/cipher/ends/
+# must fail: TestAnEndOfTheBrokersDatabaseIsTakenWithItsTimeAndCutsOnlyWhatCanBeLeft
+# package: ./cmd/cipherd/
+# must fail: TestEachDatabaseGetsTheEndsOfTheOther/two_databases
+--- a/packages/envoy/internal/cipher/ends/ends.go
++++ b/packages/envoy/internal/cipher/ends/ends.go
+@@ -221,7 +221,7 @@
+ 			}
+ 		}
+ 		changed = stored.RowsAffected() == 1
+-		if first || changed && end.Kind == kindAccount {
++		if first {
+ 			_, err = s.Write(ctx, tx, end.Kind, end.Record, cause)
+ 		}
+ 		return err == nil, err
diff --git a/packages/envoy/internal/cipher/enroll/enroll.go b/packages/envoy/internal/cipher/enroll/enroll.go
index 5556d8f2221..9c39f81b4a0 100644
--- a/packages/envoy/internal/cipher/enroll/enroll.go
+++ b/packages/envoy/internal/cipher/enroll/enroll.go
@@ -1617,36 +1617,35 @@ func (s *Service) RetireCredential(ctx context.Context, id, actor string) error
 		return err
 	}
 	defer tx.Rollback(ctx)
-	if err := retireTx(ctx, tx, id, actor); err != nil {
+	if _, err := retireTx(ctx, tx, id, actor); err != nil {
 		return err
 	}
 	return tx.Commit(ctx)
 }
 
-func retireTx(ctx context.Context, tx pgx.Tx, id, actor string) error {
+func retireTx(ctx context.Context, tx pgx.Tx, id, actor string) (wasLive bool, err error) {
 	var host string
 	var service *string
-	var live bool
-	err := tx.QueryRow(ctx, `select host, service, revoked_at is null and expires_at > now() from launcher_credentials
-		where id = $1 for no key update`, id).Scan(&host, &service, &live)
+	err = tx.QueryRow(ctx, `select host, service, revoked_at is null and expires_at > now() from launcher_credentials
+		where id = $1 for no key update`, id).Scan(&host, &service, &wasLive)
 	if errors.Is(err, pgx.ErrNoRows) {
-		return ErrNoCredential
+		return false, ErrNoCredential
 	}
 	if err != nil {
-		return err
+		return false, err
 	}
 	if err := oauthstore.DeleteCredentialTokens(ctx, tx, id); err != nil {
-		return err
+		return false, err
 	}
-	if !live {
-		return nil
+	if !wasLive {
+		return false, nil
 	}
 	if _, err := tx.Exec(ctx, `update launcher_credentials set expires_at = now() where id = $1`, id); err != nil {
-		return err
+		return false, err
 	}
 	_, err = tx.Exec(ctx, `insert into audit (kind, actor, detail) values ('launcher_credential.retired',$1,
 		jsonb_strip_nulls(jsonb_build_object('credential_id',$2::text,'host',$3::text,'service',$4::text)))`, actor, id, host, service)
-	return err
+	return err == nil, err
 }
 
 const ReuseActor = "broker:refresh-token-reuse"
diff --git a/packages/envoy/internal/cipher/enroll/service_end.go b/packages/envoy/internal/cipher/enroll/service_end.go
index c20365b594f..85778da8e47 100644
--- a/packages/envoy/internal/cipher/enroll/service_end.go
+++ b/packages/envoy/internal/cipher/enroll/service_end.go
@@ -91,6 +91,8 @@ type Inspection struct {
 	Binding *LiveBinding
 	// Enrollments is how many enrollments of the pod all calls for it have ended.
 	Enrollments int64
+	// NewLogins and NewEnrollments are how many live machine logins and how many enrollments this call ended.
+	NewLogins, NewEnrollments int
 }
 
 // EndedLogin is a machine login of an Inspection. The sessions that run under it go on.
@@ -128,10 +130,15 @@ func (s *Service) EndService(ctx context.Context, tx pgx.Tx, end serviceends.End
 	if err != nil {
 		return Inspection{}, fmt.Errorf("enroll: find the logins of an ended %s: %w", end.Kind, err)
 	}
+	met := Inspection{Logins: logins}
 	for _, login := range logins {
-		if err := retireTx(ctx, tx, login.ID.String(), end.By); err != nil {
+		wasLive, err := retireTx(ctx, tx, login.ID.String(), end.By)
+		if err != nil {
 			return Inspection{}, fmt.Errorf("enroll: retire a login of an ended %s: %w", end.Kind, err)
 		}
+		if wasLive {
+			met.NewLogins++
+		}
 	}
 	var enrollments []string
 	if end.Kind == serviceends.KindPod {
@@ -149,11 +156,10 @@ func (s *Service) EndService(ctx context.Context, tx pgx.Tx, end serviceends.End
 			return Inspection{}, fmt.Errorf("enroll: end an enrollment of an ended pod: %w", err)
 		}
 	}
-	total, err := serviceends.AddEnrollments(ctx, tx, end, len(enrollments))
-	if err != nil {
+	met.NewEnrollments = len(enrollments)
+	if met.Enrollments, err = serviceends.AddEnrollments(ctx, tx, end, len(enrollments)); err != nil {
 		return Inspection{}, err
 	}
-	met := Inspection{Logins: logins, Enrollments: total}
 	if err := s.inspectEnd(ctx, tx, end, account, &met); err != nil {
 		return Inspection{}, fmt.Errorf("enroll: read what an ended %s meets: %w", end.Kind, err)
 	}
diff --git a/packages/envoy/internal/cipher/enroll/service_end_test.go b/packages/envoy/internal/cipher/enroll/service_end_test.go
index 1c3a9fcff42..11c8b022cf3 100644
--- a/packages/envoy/internal/cipher/enroll/service_end_test.go
+++ b/packages/envoy/internal/cipher/enroll/service_end_test.go
@@ -469,6 +469,7 @@ func TestWhatAnEndEnds(t *testing.T) {
 			met := r.end(t, podEnd(endingPod))
 			require.EqualValues(t, 4, met.Enrollments, "call %d counts the enrollments that the pod's end has ended", call+1)
 			require.Empty(t, met.Logins, "call %d names a login of another pod", call+1)
+			require.Equal(t, [][2]int{{0, 4}, {0, 0}}[call], [2]int{met.NewLogins, met.NewEnrollments}, "call %d counts the logins and the enrollments that it ended itself", call+1)
 		}
 		for name, enrolled := range map[string]Enrollment{"dormant": dormant, "plain": plain, "slot": slot, "lapsed": lapsed} {
 			require.Equal(t, carryState{Ended: true}, func() carryState {
@@ -502,6 +503,7 @@ func TestWhatAnEndEnds(t *testing.T) {
 		for call := range 2 {
 			met := r.end(t, podEnd(endingPod))
 			require.Equal(t, []EndedLogin{{ID: daemon.ID, Subject: launcherAccount, Host: daemon.Host, Sessions: 1}}, met.Logins, "call %d", call+1)
+			require.Equal(t, [][2]int{{1, 0}, {0, 0}}[call], [2]int{met.NewLogins, met.NewEnrollments}, "call %d counts the logins and the enrollments that it ended itself", call+1)
 			require.Zero(t, met.Enrollments)
 		}
 		require.False(t, r.serves(t, daemon))
@@ -549,6 +551,7 @@ func TestWhatAnEndEnds(t *testing.T) {
 		for call := range 2 {
 			met := r.end(t, accountEnd(cutoff))
 			require.Equal(t, inOrder(ending[0].ID, ending[1].ID, ending[2].ID), loginIDs(met), "call %d", call+1)
+			require.Equal(t, [][2]int{{2, 0}, {0, 0}}[call], [2]int{met.NewLogins, met.NewEnrollments}, "call %d counts the live logins that it ended itself, and not the one that had run out", call+1)
 			for _, login := range met.Logins {
 				want := int64(0)
 				if login.ID == ending[0].ID {
diff --git a/packages/envoy/internal/cipher/enroll/testdata/mutants/service-end-counts-a-lapsed-login-as-ended.patch b/packages/envoy/internal/cipher/enroll/testdata/mutants/service-end-counts-a-lapsed-login-as-ended.patch
new file mode 100644
index 00000000000..cb41709744e
--- /dev/null
+++ b/packages/envoy/internal/cipher/enroll/testdata/mutants/service-end-counts-a-lapsed-login-as-ended.patch
@@ -0,0 +1,17 @@
+# service-end-counts-a-lapsed-login-as-ended: an end counts a login that had run out before as one that it ended.
+# package: ./internal/cipher/enroll/
+# must fail: TestWhatAnEndEnds/each_login_of_an_account
+--- a/packages/envoy/internal/cipher/enroll/service_end.go
++++ b/packages/envoy/internal/cipher/enroll/service_end.go
+@@ -136,9 +136,8 @@
+ 		if err != nil {
+ 			return Inspection{}, fmt.Errorf("enroll: retire a login of an ended %s: %w", end.Kind, err)
+ 		}
+-		if wasLive {
+-			met.NewLogins++
+-		}
++		_ = wasLive
++		met.NewLogins++
+ 	}
+ 	var enrollments []string
+ 	if end.Kind == serviceends.KindPod {
diff --git a/packages/envoy/internal/cipher/enroll/testdata/mutants/service-end-counts-the-enrollments-of-one-call.patch b/packages/envoy/internal/cipher/enroll/testdata/mutants/service-end-counts-the-enrollments-of-one-call.patch
index b889784fe5d..1f3f46a09d7 100644
--- a/packages/envoy/internal/cipher/enroll/testdata/mutants/service-end-counts-the-enrollments-of-one-call.patch
+++ b/packages/envoy/internal/cipher/enroll/testdata/mutants/service-end-counts-the-enrollments-of-one-call.patch
@@ -3,12 +3,11 @@
 # must fail: TestWhatAnEndEnds/the_enrollments_of_a_pod_in_each_slot_and_state
 --- a/packages/envoy/internal/cipher/enroll/service_end.go
 +++ b/packages/envoy/internal/cipher/enroll/service_end.go
-@@ -153,7 +153,7 @@
- 	if err != nil {
+@@ -160,6 +160,7 @@
+ 	if met.Enrollments, err = serviceends.AddEnrollments(ctx, tx, end, len(enrollments)); err != nil {
  		return Inspection{}, err
  	}
--	met := Inspection{Logins: logins, Enrollments: total}
-+	met := Inspection{Logins: logins, Enrollments: min(total, int64(len(enrollments)))}
++	met.Enrollments = min(met.Enrollments, int64(len(enrollments)))
  	if err := s.inspectEnd(ctx, tx, end, account, &met); err != nil {
  		return Inspection{}, fmt.Errorf("enroll: read what an ended %s meets: %w", end.Kind, err)
  	}
diff --git a/packages/envoy/internal/cipher/enroll/testdata/mutants/service-end-lapsed-login-keeps-its-tokens.patch b/packages/envoy/internal/cipher/enroll/testdata/mutants/service-end-lapsed-login-keeps-its-tokens.patch
index 3ff648e9330..457bcf54210 100644
--- a/packages/envoy/internal/cipher/enroll/testdata/mutants/service-end-lapsed-login-keeps-its-tokens.patch
+++ b/packages/envoy/internal/cipher/enroll/testdata/mutants/service-end-lapsed-login-keeps-its-tokens.patch
@@ -3,19 +3,18 @@
 # must fail: TestWhatAnEndEnds/each_login_of_an_account
 --- a/packages/envoy/internal/cipher/enroll/enroll.go
 +++ b/packages/envoy/internal/cipher/enroll/enroll.go
-@@ -1635,12 +1635,12 @@
+@@ -1634,11 +1634,11 @@
  	if err != nil {
- 		return err
+ 		return false, err
  	}
--	if err := oauthstore.DeleteCredentialTokens(ctx, tx, id); err != nil {
--		return err
++	if !wasLive {
++		return false, nil
++	}
+ 	if err := oauthstore.DeleteCredentialTokens(ctx, tx, id); err != nil {
+ 		return false, err
 -	}
- 	if !live {
- 		return nil
+-	if !wasLive {
+-		return false, nil
  	}
-+	if err := oauthstore.DeleteCredentialTokens(ctx, tx, id); err != nil {
-+		return err
-+	}
  	if _, err := tx.Exec(ctx, `update launcher_credentials set expires_at = now() where id = $1`, id); err != nil {
- 		return err
- 	}
+ 		return false, err
diff --git a/packages/envoy/internal/cipher/store/serviceends/serviceends.go b/packages/envoy/internal/cipher/store/serviceends/serviceends.go
index c63755d6590..aea5104a222 100644
--- a/packages/envoy/internal/cipher/store/serviceends/serviceends.go
+++ b/packages/envoy/internal/cipher/store/serviceends/serviceends.go
@@ -108,6 +108,19 @@ func (s Store) Ended(ctx context.Context, origins ...Origin) ([]bool, error) {
 	return ended(ctx, s.Pool, origins)
 }
 
+// Ends answers each pod and each account that has ended.
+func (s Store) Ends(ctx context.Context) ([]End, error) {
+	rows, err := s.Pool.Query(ctx, `select kind, record, reason, ended_by, ended_at from service_ends order by kind, record`)
+	if err != nil {
+		return nil, fmt.Errorf("serviceends: read the ended pods and accounts: %w", err)
+	}
+	stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[End])
+	if err != nil {
+		return nil, fmt.Errorf("serviceends: read the ended pods and accounts: %w", err)
+	}
+	return stored, nil
+}
+
 type querier interface {
 	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
 }
diff --git a/packages/envoy/internal/cipher/store/serviceends/serviceends_test.go b/packages/envoy/internal/cipher/store/serviceends/serviceends_test.go
index dd3b44cb41e..1d5eda35bf3 100644
--- a/packages/envoy/internal/cipher/store/serviceends/serviceends_test.go
+++ b/packages/envoy/internal/cipher/store/serviceends/serviceends_test.go
@@ -332,3 +332,26 @@ func TestAMachineLoginIsJudgedByWhenItRunsOut(t *testing.T) {
 		})
 	}
 }
+
+func TestEndsAnswersEachPodAndEachAccountAsItIsStored(t *testing.T) {
+	t.Parallel()
+	s := fixture(t)
+	stored, err := s.Ends(t.Context())
+	require.NoError(t, err)
+	require.Empty(t, stored)
+	want := []serviceends.End{
+		end(serviceends.KindPod, podUID, cutoff),
+		end(serviceends.KindPod, otherPod, cutoff.Add(time.Second)),
+		end(serviceends.KindAccount, account, cutoff.Add(time.Minute)),
+	}
+	want[1].Reason, want[1].By = "another reason", "another operator"
+	for _, end := range want {
+		storeEnd(t, s, end)
+	}
+	stored, err = s.Ends(t.Context())
+	require.NoError(t, err)
+	for i := range stored {
+		stored[i].At = stored[i].At.UTC()
+	}
+	require.Equal(t, want, stored)
+}
