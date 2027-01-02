package outbox

import (
	"context"
	"errors"
	"fmt"
	"net"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestLoadPrimaryDocumentAuthorsReadsEveryIssueOfABatchInOneQuery(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	seedSecondIssue(t, database, "T-2")
	alice := model.Actor{Kind: "user", ID: "alice"}
	writer := model.Actor{Kind: "session", ID: "session-writer"}
	editor := model.Actor{Kind: "session", ID: "session-editor"}
	seedSpec(t, database, "T-1", alice, []model.Actor{writer, alice}, []model.Actor{editor, writer})
	reviewer := model.Actor{Kind: "session", ID: "session-reviewer"}
	proven := model.Actor{Kind: "session", ID: reviewer.ID, Proven: true}
	seedSpec(t, database, "T-2", editor, []model.Actor{alice}, nil, []model.Actor{{Kind: "session"}, reviewer, writer},
		[]model.Actor{writer, proven}, []model.Actor{proven, writer})
	seedDocument(t, database, new("T-1"), "notes", model.Actor{Kind: "session", ID: "session-notes"})

	want := map[string][]string{
		"T-1": {writer.ID, editor.ID},
		"T-2": {editor.ID, reviewer.ID, writer.ID},
	}
	for _, read := range []string{"by the index of session lists", "with no such index"} {
		authors, err := loadPrimaryDocumentAuthors(context.Background(), database.Pool, []string{"T-1", "T-2", "T-9"})
		if err != nil {
			t.Fatalf("load primary document authors %s: %v", read, err)
		}
		if !reflect.DeepEqual(authors, want) {
			t.Errorf("authors %s = %v, want %v", read, authors, want)
		}
		if _, err := database.Pool.Exec(context.Background(), `drop index if exists `+recipients.SessionListsIndex); err != nil {
			t.Fatalf("drop the index of session lists: %v", err)
		}
	}
}

// A reader under the row policies reads every version of a document, and every other one visits each list of sessions once
// where the index of those lists stands.
func TestEachReadingOfADocumentsCreditsGivesTheSame(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	seedSecondIssue(t, database, "T-2")
	alice, creator := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "session", ID: "session-creator"}
	writer, editor := model.Actor{Kind: "session", ID: "session-writer"}, model.Actor{Kind: "session", ID: "session-editor"}
	seedSpec(t, database, "T-1", creator, []model.Actor{writer, alice}, nil, []model.Actor{{Kind: "session"}}, []model.Actor{editor, writer},
		[]model.Actor{writer, alice}, []model.Actor{writer, editor}, []model.Actor{creator, editor})
	spec := seedSpec(t, database, "T-2", alice, []model.Actor{alice}, []model.Actor{editor})
	notes := seedDocument(t, database, new("T-1"), "notes", alice, []model.Actor{editor, creator}, []model.Actor{editor}, []model.Actor{writer, editor})
	onSpec, onNotes := seedThreadComment(t, database, "T-2", spec, alice, nil), seedThreadComment(t, database, "T-1", notes, alice, nil)
	seedThreadComment(t, database, "T-1", "", writer, &onNotes)
	read := func(statement string, ids []string) []string {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), statement, ids)
		if err != nil {
			t.Fatal(err)
		}
		found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
			values, err := row.Values()
			return fmt.Sprint(values...), err
		})
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	threads, issues := []string{onSpec, onNotes}, []string{"T-1", "T-2"}
	recipientsOf, authorsOf := read(recipients.Recipients("$1::uuid[]"), threads), read(recipients.PrimaryDocumentAuthors("$1::text[]"), issues)
	if len(recipientsOf) != 4 || len(authorsOf) != 4 {
		t.Fatalf("the walk of the session lists gives the recipients %v and the authors %v, want 4 of each", recipientsOf, authorsOf)
	}
	same := func(reading, ofThreads, ofIssues string) {
		t.Helper()
		if is := read(ofThreads, threads); !slices.Equal(is, recipientsOf) {
			t.Errorf("the recipients %s are %v, want %v", reading, is, recipientsOf)
		}
		if is := read(ofIssues, issues); !slices.Equal(is, authorsOf) {
			t.Errorf("the authors %s are %v, want %v", reading, is, authorsOf)
		}
	}
	same("for a request", recipients.RequestRecipients("$1::uuid[]"), recipients.RequestPrimaryDocumentAuthors("$1::text[]"))
	if _, err := database.Pool.Exec(t.Context(), `drop index `+recipients.SessionListsIndex); err != nil {
		t.Fatal(err)
	}
	same("with no index of session lists", recipients.Recipients("$1::uuid[]"), recipients.PrimaryDocumentAuthors("$1::text[]"))
}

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
	found, err := loadLookups(context.Background(), database.Pool, nil, want)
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
		{"session ended for sitting idle in a transaction", live, statement(pgerrcode.IdleInTransactionSessionTimeout), false},
		{"an earlier statement aborted the transaction", live, statement(pgerrcode.InFailedSQLTransaction), false},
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
