package outbox

import (
	"context"
	"errors"
	"fmt"
	"net"
	"reflect"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// One query reads the sessions the primary documents of a whole batch's issues credit, keyed by
// issue: a document that is not primary credits no session here, and an issue with no primary
// document, or with no row, has no entry.
func TestLoadPrimaryDocumentAuthorsReadsEveryIssueOfABatchInOneQuery(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	seedSecondIssue(t, database, "T-2")
	alice := model.Actor{Kind: "user", ID: "alice"}
	writer := model.Actor{Kind: "session", ID: "session-writer"}
	editor := model.Actor{Kind: "session", ID: "session-editor"}
	seedSpec(t, database, "T-1", alice, []model.Actor{writer, alice}, []model.Actor{editor, writer})
	seedSpec(t, database, "T-2", editor)
	seedDocument(t, database, new("T-1"), "notes", model.Actor{Kind: "session", ID: "session-notes"})

	authors, err := loadPrimaryDocumentAuthors(context.Background(), database.Pool, []string{"T-1", "T-2", "T-9"})
	if err != nil {
		t.Fatalf("load primary document authors: %v", err)
	}
	want := map[string][]string{
		"T-1": {writer.ID, editor.ID},
		"T-2": {editor.ID},
	}
	if !reflect.DeepEqual(authors, want) {
		t.Fatalf("authors = %v, want %v", authors, want)
	}
}

// One query reads the recipients of a whole batch's replies, keyed by the comment each replies
// under, each marked with where the read found it: two threads give two entries, a legacy nested
// reply finds its thread's root, a comment with no row gives none, and a cyclic reply_to chain
// ends at the depth bound rather than spinning, with the authors of the comments the walk visited.
// A session that wrote in the thread is marked from it, one the thread's document credits alone
// is not, and one that is both is marked from the thread, which is what tells the destinations
// which rows to leave out on an issue a session claims (addAuthorRoutes).
func TestLoadCommentRecipientsReadsEveryThreadOfABatchInOneQuery(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	alice := model.Actor{Kind: "user", ID: "alice"}
	writer := model.Actor{Kind: "session", ID: "session-writer"}
	rooter := model.Actor{Kind: "session", ID: "session-rooter"}
	replier := model.Actor{Kind: "session", ID: "session-replier"}
	keeper := model.Actor{Kind: "session", ID: "session-keeper"}
	spec := seedDocument(t, database, new("T-1"), "spec", writer, []model.Actor{writer, alice}, nil, []model.Actor{keeper})
	first := seedThreadComment(t, database, "T-1", spec, alice, nil)
	seedThreadComment(t, database, "T-1", "", replier, &first)
	seedThreadComment(t, database, "T-1", "", keeper, &first)
	second := seedThreadComment(t, database, "T-1", "", rooter, nil)
	nested := seedThreadComment(t, database, "T-1", "", replier, &second)
	seedThreadComment(t, database, "T-1", "", writer, &nested)
	cyclic := seedThreadComment(t, database, "T-1", "", rooter, nil)
	loop := seedThreadComment(t, database, "T-1", "", replier, &cyclic)
	if _, err := database.Pool.Exec(context.Background(), `update comments set reply_to = $1 where id = $2`, loop, cyclic); err != nil {
		t.Fatalf("create a reply_to cycle: %v", err)
	}

	done := make(chan struct{})
	var recipients map[string][]threadRecipient
	var err error
	go func() {
		defer close(done)
		recipients, err = loadCommentRecipients(context.Background(), database.Pool,
			[]string{first, nested, cyclic, "00000000-0000-0000-0000-000000000099"})
	}()
	testwait.Receive(t, "loadCommentRecipients ending on a cyclic reply_to chain", done)
	if err != nil {
		t.Fatalf("load comment recipients: %v", err)
	}
	want := map[string][]threadRecipient{
		first: {
			{sessionID: replier.ID, fromThread: true},
			{sessionID: keeper.ID, fromThread: true},
			{sessionID: writer.ID},
		},
		nested: {
			{sessionID: rooter.ID, fromThread: true},
			{sessionID: replier.ID, fromThread: true},
			{sessionID: writer.ID, fromThread: true},
		},
		cyclic: {
			{sessionID: rooter.ID, fromThread: true},
			{sessionID: replier.ID, fromThread: true},
		},
	}
	if !reflect.DeepEqual(recipients, want) {
		t.Fatalf("recipients = %v, want %v", recipients, want)
	}
}

// A message.* event names the post it replies to by its id (in_reply_to), and every stored message
// is a comment with the same id: the batch reads each such post's author from its comment, so a
// message the base stored and a post only a comment holds both answer their author, and an id no
// post holds answers none.
func TestTheBatchReadsTheAuthorOfAMessageItRepliesToFromItsComment(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	moved := seedMessage(t, database, "T-1", model.Actor{Kind: "session", ID: "session-writer"}, "Draft done.", nil)
	posted := seedThreadComment(t, database, "T-1", "", model.Actor{Kind: "session", ID: "session-poster"}, nil)
	const unknown = "00000000-0000-0000-0000-000000000099"
	want := newWanted()
	for _, id := range []string{moved, posted, unknown} {
		if _, _, err := want.messageAuthor(id); err != nil {
			t.Fatalf("ask for the author of %s: %v", id, err)
		}
	}
	found, err := loadLookups(context.Background(), database.Pool, want)
	if err != nil {
		t.Fatalf("load the batch's lookups: %v", err)
	}
	for id, session := range map[string]string{moved: "session-writer", posted: "session-poster"} {
		if author, held, err := found.messageAuthor(id); err != nil || !held || author.Kind != "session" || author.ID != session {
			t.Errorf("the author of %s = %+v (held %t, %v); want session %s", id, author, held, err, session)
		}
	}
	if author, held, err := found.messageAuthor(unknown); err != nil || held {
		t.Errorf("the author of a post nothing holds = %+v (held %t, %v); want none", author, held, err)
	}
}

// refusingServer listens for Postgres connections and refuses each at its startup message with a
// FATAL error of code, as a server at max_connections (53300) or still starting (57P03) does, and
// returns its address.
func refusingServer(t *testing.T, code string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				backend := pgproto3.NewBackend(conn, conn)
				for {
					startup, err := backend.ReceiveStartupMessage()
					if err != nil {
						return
					}
					switch startup.(type) {
					case *pgproto3.SSLRequest, *pgproto3.GSSEncRequest:
						if _, err := conn.Write([]byte("N")); err != nil {
							return
						}
						continue
					}
					break
				}
				backend.Send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: code, Message: "sorry, too many clients already"})
				_ = backend.Flush()
			}()
		}
	}()
	return listener.Addr().String()
}

// A recipient statement is run again over fewer ids only when Postgres refused it over the rows it
// read (refusedStatement). A connection Postgres refused - a *pgconn.ConnectError that carries the
// server's too_many_connections as a *pgconn.PgError - and a server or connection failure on a live
// connection, the admin_shutdown a failover sends or a connection_failure, would fail every run
// alike, and so is no refused statement; nor is any error once ctx ended. invalid_parameter_value,
// what jsonb_array_elements answers a credit list that is no array with, is.
func TestARefusedConnectionOrAFailingServerIsNoRefusedStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	host, port, err := net.SplitHostPort(refusingServer(t, pgerrcode.TooManyConnections))
	if err != nil {
		t.Fatalf("split the server's address: %v", err)
	}
	_, refusedConnection := pgconn.Connect(testwait.Context(t), fmt.Sprintf("host=%s port=%s user=outbox database=dispatch sslmode=disable", host, port))
	var connect *pgconn.ConnectError
	if !errors.As(refusedConnection, &connect) || !store.ReadSQLState(refusedConnection).Is(pgerrcode.TooManyConnections) {
		t.Fatalf("connecting to the refusing server answered %v, want a *pgconn.ConnectError carrying a *pgconn.PgError of code %s", refusedConnection, pgerrcode.TooManyConnections)
	}
	ended, end := context.WithCancel(ctx)
	end()
	statement := func(code string) error {
		return fmt.Errorf("load document session authors: %w", &pgconn.PgError{Severity: "ERROR", Code: code})
	}
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{name: "a connection refused for too_many_connections (" + pgerrcode.TooManyConnections + ")", ctx: ctx, err: fmt.Errorf("load document session authors: %w", refusedConnection), want: false},
		{name: "admin_shutdown (" + pgerrcode.AdminShutdown + ") on a live connection", ctx: ctx, err: statement(pgerrcode.AdminShutdown), want: false},
		{name: "connection_failure (" + pgerrcode.ConnectionFailure + ")", ctx: ctx, err: statement(pgerrcode.ConnectionFailure), want: false},
		{name: "invalid_parameter_value (" + pgerrcode.InvalidParameterValue + ")", ctx: ctx, err: statement(pgerrcode.InvalidParameterValue), want: true},
		{name: "invalid_parameter_value (" + pgerrcode.InvalidParameterValue + ") once ctx ended", ctx: ended, err: statement(pgerrcode.InvalidParameterValue), want: false},
	} {
		if got := refusedStatement(tc.ctx, tc.err); got != tc.want {
			t.Errorf("refusedStatement(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRefusedStatementKeepsTheServerClasses(t *testing.T) {
	t.Parallel()
	live := context.Background()
	ended, cancel := context.WithCancel(live)
	cancel()
	statement := func(code string) error {
		return fmt.Errorf("load document session authors: %w", &pgconn.PgError{Code: code})
	}
	canceled := statement(pgerrcode.QueryCanceled)
	for _, tt := range []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"connection failure", live, statement(pgerrcode.ConnectionFailure), false},
		{"serialization failure", live, statement(pgerrcode.SerializationFailure), false},
		{"unlisted transaction rollback", live, statement(pgerrcode.TransactionRollback[:2] + "ZZZ"), false},
		{"too many connections", live, statement(pgerrcode.TooManyConnections), false},
		{"statement timeout", live, canceled, false},
		{"query canceled after caller left", ended, canceled, false},
		{"admin shutdown", live, statement(pgerrcode.AdminShutdown), false},
		{"I/O error", live, statement(pgerrcode.IOError), false},
		{"file name too long", live, statement(pgerrcode.SystemError[:2] + "P03"), false},
		{"unique violation", live, statement(pgerrcode.UniqueViolation), true},
		{"invalid text representation", live, statement(pgerrcode.InvalidTextRepresentation), true},
		{"undefined table", live, statement(pgerrcode.UndefinedTable), true},
		{"unique violation after caller left", ended, statement(pgerrcode.UniqueViolation), false},
		{"context error", ended, context.Canceled, false},
		{"no Postgres error", live, errors.New("not a Postgres error"), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := refusedStatement(tt.ctx, tt.err); got != tt.want {
				t.Errorf("refusedStatement(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}
