package main

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// agent-edit-share runs as a read login that ends a session idle past its idle_session_timeout
// and allows two connections, and its classification of one document can outlast that limit. So
// the command holds a connection only across reads with nothing computed between them and closes
// it before it computes on what it read: for each document, one connection for the history and
// docs.TreesAtVersions, one for docs.MarkdownTreesAtVersions and one for docs.CurrentStoredTree,
// one at a time.
//
// The test runs the command as a login made as that read login is: SELECT on the two tables the
// command reads and nothing else, every transaction read-only, and a session ended once it has
// sat a second idle, in a transaction or out of one. It shows first that the login's sessions end
// so and that the login cannot write. Then it runs the command over two documents whose requests
// the fold classes exactly, so each of the three groups of reads runs as the login, pausing two
// seconds at each computation that follows a group (agentEditBetweenReads). During each pause
// the login holds no session, as pg_stat_activity reads from the owner's connection, and the
// command holds no connection open, as the connections it opened through agentEditConnect say;
// it opens one only while it holds none. The run passes, and prints what the same run with no
// pause prints.
//
//nolint:paralleltest // it sets agentEditBetweenReads and agentEditConnect, which every run of the command calls, and a run points the process's own stdin at the lines the command reads.
func TestAgentEditShareHoldsNoConnectionIdle(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedEditCostIssue(t, ctx, database)
	login, reader := agentEditReadLogin(t, ctx, database)

	// The query after two seconds idle, and after two seconds idle in a transaction, finds its
	// session ended.
	idle := agentEditConnectAs(t, ctx, reader)
	inTransaction := agentEditConnectAs(t, ctx, reader)
	if _, err := inTransaction.Exec(ctx, `begin`); err != nil {
		t.Fatalf("begin a transaction as the read login: %v", err)
	}
	time.Sleep(2 * time.Second)
	for what, conn := range map[string]*pgx.Conn{"idle": idle, "idle in a transaction": inTransaction} {
		if _, err := conn.Exec(ctx, `select 1`); err == nil {
			t.Fatalf("a session of the read login %s for two seconds answered a query, want it ended by the login's limit of one second", what)
		}
	}

	// An insert is refused as read-only, and in a transaction opened read-write as a write to a
	// table the login may only read.
	writer := agentEditConnectAs(t, ctx, reader)
	const insert = `insert into doc_updates (artifact_id, version, update, content_changed) values (gen_random_uuid(), 1, '\x00', true)`
	if _, err := writer.Exec(ctx, insert); !store.ReadSQLState(err).Is(pgerrcode.ReadOnlySQLTransaction) {
		t.Fatalf("an insert as the read login answered %v, want it refused as read_only_sql_transaction (%s)", err, pgerrcode.ReadOnlySQLTransaction)
	}
	tx, err := writer.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadWrite})
	if err != nil {
		t.Fatalf("begin a read-write transaction as the read login: %v", err)
	}
	if _, err := tx.Exec(ctx, insert); !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Fatalf("an insert as the read login in a read-write transaction answered %v, want it refused as insufficient_privilege (%s)", err, pgerrcode.InsufficientPrivilege)
	}
	_ = tx.Rollback(ctx)
	_ = writer.Close(ctx)

	// Two documents of plain text, each edited once: the fold reads every state each request
	// could have read, so the command reads each document's stored markdown too.
	from := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
	at := time.Now().UTC()
	var lines []string
	for _, slug := range []string{"idle-first", "idle-second"} {
		marker := editCostDiagnosticMarker(slug)
		id, _ := seedEditCostDocument(t, ctx, database, editCostDocument{
			slug: slug, name: slug + ".md", marker: marker, versionAgo: 30 * time.Minute,
			tree: editCostDoc(editCostParagraph(editCostText("A document of plain text.")), editCostEdited(marker)),
		})
		lines = append(lines, requestLine{
			at: at, elapsed: 120 * time.Millisecond, method: http.MethodPost,
			route: "/api/v1/artifacts/{id}/edits", path: "/api/v1/artifacts/" + id + "/edits",
			callerKind: accesslog.KindSession, caller: editCostSession, status: http.StatusOK,
		}.text(t))
	}
	run := func() (int, string) {
		t.Helper()
		return runAgentEditShare(t, map[string]string{"DATABASE_URL": reader}, strings.Join(lines, "\n")+"\n",
			"--from", from.Format(time.RFC3339), "--hours", "24")
	}

	var opened []*pgx.Conn
	open := func() int {
		count := 0
		for _, conn := range opened {
			if !conn.IsClosed() {
				count++
			}
		}
		return count
	}
	connect := agentEditConnect
	t.Cleanup(func() { agentEditConnect = connect })
	agentEditConnect = func(ctx context.Context, databaseURL string) (*pgx.Conn, error) {
		if held := open(); held > 0 {
			t.Errorf("the command opened a connection while it held %d open, want one at a time", held)
		}
		conn, err := connect(ctx, databaseURL)
		if err == nil {
			opened = append(opened, conn)
		}
		return conn, err
	}

	code, want := run()
	if code != 0 {
		t.Fatalf("the run with no pause exited %d, want 0:\n%s", code, want)
	}
	requireOutputLine(t, want, "agent-edit-share: agent edits=2 flagged=0 not_flagged=2 uncertain=0")
	requireOutputLine(t, want, "agent-edit-share: narrowed agent edits=2 flagged=0 not_flagged=2 uncertain=0")
	unpaused := len(opened)

	// Each pause lasts twice the login's idle limit. A session the command still held would
	// stand until that limit ended it a second into the pause, so the login holds none well
	// before then.
	const pause, cleared = 2 * time.Second, 800 * time.Millisecond
	pauses := 0
	betweenReads := agentEditBetweenReads
	t.Cleanup(func() { agentEditBetweenReads = betweenReads })
	agentEditBetweenReads = func() {
		pauses++
		if held := open(); held > 0 {
			t.Errorf("pause %d: the command holds %d connections open while it computes, want none", pauses, held)
		}
		began, none := time.Now(), false
		for time.Since(began) < pause {
			var sessions int
			if err := database.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where usename = $1`, login).Scan(&sessions); err != nil {
				t.Errorf("pause %d: read the read login's sessions: %v", pauses, err)
				return
			}
			none = none || sessions == 0 && time.Since(began) < cleared
			time.Sleep(20 * time.Millisecond)
		}
		if !none {
			t.Errorf("pause %d: the read login held a session through the first %v of the command's computation, want none", pauses, cleared)
		}
	}
	opened = nil
	code, out := run()
	if code != 0 {
		t.Errorf("the run that pauses %v at each computation exited %d, want 0:\n%s", pause, code, out)
	}
	if out != want {
		t.Errorf("the run that pauses at each computation printed\n%s\nwant what the same run with no pause printed\n%s", out, want)
	}
	if pauses != 3*len(lines) || len(opened) != 3*len(lines) || unpaused != 3*len(lines) {
		t.Errorf("the run paused %d times and opened %d connections, and %d with no pause, want three of each for each of its %d documents",
			pauses, len(opened), unpaused, len(lines))
	}
	if held := open(); held > 0 {
		t.Errorf("the command left %d connections open, want every one closed", held)
	}
}

// agentEditReadLogin makes a login as the measurement's read login is made: SELECT on the two
// tables agent-edit-share reads and nothing else, every transaction read-only, and a session
// ended once it has sat a second idle, in a transaction or out of one. It answers the login's
// name and a URL that connects to the test's database as it, and drops the login when the test
// ends.
func agentEditReadLogin(t *testing.T, ctx context.Context, database *store.Store) (string, string) {
	t.Helper()
	login := "agent_edit_reader_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	password := strings.ReplaceAll(uuid.NewString(), "-", "")
	name := pgx.Identifier{login}.Sanitize()
	const tables = `artifact_versions, doc_updates`
	t.Cleanup(func() {
		for _, statement := range []string{`revoke all on ` + tables + ` from ` + name, `drop role ` + name} {
			if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
				t.Errorf("drop the read login: %s: %v", statement, err)
			}
		}
	})
	for _, statement := range []string{
		`create role ` + name + ` login password '` + password + `'`,
		`alter role ` + name + ` set idle_session_timeout = '1s'`,
		`alter role ` + name + ` set idle_in_transaction_session_timeout = '1s'`,
		`alter role ` + name + ` set default_transaction_read_only = on`,
		`grant select on ` + tables + ` to ` + name,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("make the read login: %s: %v", statement, err)
		}
	}
	parsed, err := url.Parse(database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	parsed.User = url.UserPassword(login, password)
	return login, parsed.String()
}

// agentEditConnectAs opens a connection with databaseURL, which the test closes when it ends.
func agentEditConnectAs(t *testing.T, ctx context.Context, databaseURL string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect as the read login: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}
