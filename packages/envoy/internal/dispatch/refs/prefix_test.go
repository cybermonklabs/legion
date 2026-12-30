package refs

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func prefixFixture(t *testing.T) pgx.Tx {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin fixture transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	return tx
}

type refusedQueryer struct{ t *testing.T }

func (q refusedQueryer) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	q.t.Helper()
	q.t.Errorf("a prefix that matches nothing asked the database: %s", sql)
	return nil
}

func (q refusedQueryer) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	q.t.Helper()
	q.t.Errorf("a prefix that matches nothing asked the database: %s", sql)
	return nil, errors.New("the database must not be asked")
}

func insertPrefixComment(t *testing.T, tx pgx.Tx, id, issueKey, body string) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		insert into comments (id, issue_key, author, body)
		values ($1::uuid, $2, '{"kind":"user","id":"alice"}', $3)
	`, id, issueKey, body); err != nil {
		t.Fatalf("insert comment %s: %v", id, err)
	}
}

func insertPrefixDocumentComment(t *testing.T, tx pgx.Tx, id, artifactID, body string) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		insert into comments (id, artifact_id, author, body)
		values ($1::uuid, $2::uuid, '{"kind":"user","id":"alice"}', $3)
	`, id, artifactID, body); err != nil {
		t.Fatalf("insert document comment %s: %v", id, err)
	}
}

func insertPrefixAsk(t *testing.T, tx pgx.Tx, id string, issueKey, artifactID *string, question string) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		insert into asks (id, issue_key, artifact_id, author, question)
		values ($1::uuid, $2, $3::uuid, '{"kind":"user","id":"alice"}', $4)
	`, id, issueKey, artifactID, question); err != nil {
		t.Fatalf("insert ask %s: %v", id, err)
	}
}

func insertPrefixMessage(t *testing.T, tx pgx.Tx, id string, issueKey *string, author, body string, target *string, inReplyTo *string) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		insert into messages (id, issue_key, author, body, target, in_reply_to)
		values ($1::uuid, $2, $3::jsonb, $4, $5, $6::uuid)
	`, id, issueKey, author, body, target, inReplyTo); err != nil {
		t.Fatalf("insert message %s: %v", id, err)
	}
}

func insertPrefixDocument(t *testing.T, tx pgx.Tx, id string, issueKey *string, project, slug, name string, primary bool) string {
	t.Helper()
	var refKey string
	if err := tx.QueryRow(context.Background(), `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1::uuid, $2, $3, $4, $5, 'doc', $6, '{"kind":"user","id":"alice"}')
		returning ref_key
	`, id, issueKey, project, slug, name, primary).Scan(&refKey); err != nil {
		t.Fatalf("insert document %s: %v", slug, err)
	}
	return refKey
}

func insertPrefixBlock(t *testing.T, tx pgx.Tx, artifactID, refKey, blockID, excerpt string, version int) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1::uuid, $2, $3, 'paragraph', '', $4, $5, now())
	`, artifactID, blockID, refKey+"#"+blockID, excerpt, version); err != nil {
		t.Fatalf("insert block %s: %v", blockID, err)
	}
}

func insertPrefixBlockText(t *testing.T, tx pgx.Tx, artifactID, blockID string, version int, body *string) {
	t.Helper()
	ctx := context.Background()
	if _, err := tx.Exec(ctx, `
		insert into document_block_texts (artifact_id, block_id, version, text) values ($1::uuid, $2, $3, $4)
	`, artifactID, blockID, version, body); err != nil {
		t.Fatalf("record block %s at version %d: %v", blockID, version, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into document_indexed_versions (artifact_id, version) values ($1::uuid, $2) on conflict do nothing
	`, artifactID, version); err != nil {
		t.Fatalf("record version %d indexed: %v", version, err)
	}
}

var prefixReader = model.Actor{}

var everyProject = *model.ServerViewer

var everyConversation = Conversations{Every: true}

var prefixAuthor = model.Actor{Kind: "user", ID: "alice"}

func resolvedPrefix(t *testing.T, tx pgx.Tx, kind string, scope Scope, prefix string, viewer Viewer) Candidate {
	t.Helper()
	candidate, err := ResolvePrefix(context.Background(), tx, prefixReader, kind, scope, prefix, viewer)
	if err != nil {
		t.Fatalf("resolve the %s prefix %q in %#v: %v", kind, prefix, scope, err)
	}
	id := ShortID{Kind: kind, Scope: scope, Prefix: prefix}
	if !bothResolve(id) {
		return candidate
	}
	want := asShortIDsName(candidate)
	whole, ambiguous := shortIDAnswers(t, tx, id, viewer)
	if got, ok := whole[id]; !ok || !reflect.DeepEqual(got, want) || len(ambiguous) != 0 {
		t.Fatalf("ResolvePrefixes answers the %s prefix %q in %#v with %#v, ambiguous %v; want %#v", kind, prefix, scope, whole, ambiguous, want)
	}
	return candidate
}

func asShortIDsName(candidate Candidate) Candidate {
	if candidate.Kind == "block" {
		candidate.FirstLine, candidate.FirstLinePiece = "", false
	}
	return candidate
}

func requireNoPrefixMatch(t *testing.T, q store.Queryer, kind string, scope Scope, prefix string, viewer Viewer) {
	t.Helper()
	candidate, err := ResolvePrefix(context.Background(), q, prefixReader, kind, scope, prefix, viewer)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("the %s prefix %q in %#v = %#v, %v; want pgx.ErrNoRows", kind, prefix, scope, candidate, err)
	}
	id := ShortID{Kind: kind, Scope: scope, Prefix: prefix}
	if !bothResolve(id) {
		return
	}
	if whole, ambiguous := shortIDAnswers(t, q, id, viewer); len(whole) != 0 || len(ambiguous) != 0 {
		t.Fatalf("ResolvePrefixes answers the %s prefix %q in %#v with %#v, ambiguous %v; ResolvePrefix names nothing", kind, prefix, scope, whole, ambiguous)
	}
}

func requireShortIDAmbiguous(t *testing.T, q store.Queryer, kind string, scope Scope, prefix string) {
	t.Helper()
	id := ShortID{Kind: kind, Scope: scope, Prefix: prefix}
	if whole, ambiguous := shortIDAnswers(t, q, id, Viewer{Projects: everyProject}); len(whole) != 0 || len(ambiguous) != 1 || !ambiguous[id] {
		t.Fatalf("ResolvePrefixes answers the %s prefix %q in %#v with %#v, ambiguous %v; want the id ambiguous alone", kind, prefix, scope, whole, ambiguous)
	}
}

func shortIDAnswers(t *testing.T, q store.Queryer, id ShortID, viewer Viewer) (map[ShortID]Candidate, map[ShortID]bool) {
	t.Helper()
	reader := prefixReader
	whole, ambiguous, err := ResolvePrefixes(context.Background(), q, &reader, viewer, []ShortID{id})
	if err != nil {
		t.Fatalf("ResolvePrefixes of the %s prefix %q in %#v: %v", id.Kind, id.Prefix, id.Scope, err)
	}
	return whole, ambiguous
}

func bothResolve(id ShortID) bool {
	return id.Kind != "message" || id.Scope.IssueKey != ""
}

func TestResolvePrefixNamesTheOneItemAndRefusesWhatCanStartNoID(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	const id = "3b8e2d01-2a5f-4b3c-8d4e-6f70819a2b3c"
	insertPrefixComment(t, tx, id, "CORE-1", "Ship it.\nAnd then the rest.")
	want := Candidate{
		Kind: "comment", ID: id, Ref: "dispatch://CORE-1/comment/" + id,
		IssueKey: "CORE-1", FirstLine: "Ship it.",
	}
	for _, prefix := range []string{"3b8e2d01", "3B8E2D01", "3b8e2d01-2a5f", "3b8e2d01-2a5f-4b3c-8d4e-6f70819a2b3"} {
		if got := resolvedPrefix(t, tx, "comment", Scope{}, prefix, Viewer{Projects: everyProject}); !reflect.DeepEqual(got, want) {
			t.Fatalf("the comment %q names = %#v, want %#v", prefix, got, want)
		}
	}
	requireNoPrefixMatch(t, tx, "comment", Scope{}, "deadbeef", Viewer{Projects: everyProject})
	refused := refusedQueryer{t: t}
	for _, prefix := range []string{"3b8e2d0", "3b8e-2d01", "3b8e2d01-2a5f-4b3c-8d4e-6f70819a2b3c", "3b8e2d012a5f4b3c8d4e6f70819a2b3c"} {
		requireNoPrefixMatch(t, refused, "comment", Scope{}, prefix, Viewer{})
	}
}

func TestResolvePrefixRefusesAnAmbiguousPrefixWithItsCandidates(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	const first = "4c9f3e12-3b60-4c4d-9e5f-70819a2b3c4d"
	const second = "4c9f3e12-3b60-4c4d-9e5f-70819a2b3c9f"
	insertPrefixComment(t, tx, second, "CORE-1", "The second body.")
	insertPrefixComment(t, tx, first, "CORE-1", "The first body.")
	_, err := ResolvePrefix(context.Background(), tx, model.Actor{}, "comment", Scope{}, "4c9f3e12", Viewer{Conversations: everyConversation, Projects: everyProject})
	var ambiguous *ErrPrefixAmbiguous
	if !errors.As(err, &ambiguous) {
		t.Fatalf("two comments under one prefix = %v, want ErrPrefixAmbiguous", err)
	}
	want := []Candidate{
		{Kind: "comment", ID: first, Ref: "dispatch://CORE-1/comment/" + first, IssueKey: "CORE-1", FirstLine: "The first body."},
		{Kind: "comment", ID: second, Ref: "dispatch://CORE-1/comment/" + second, IssueKey: "CORE-1", FirstLine: "The second body."},
	}
	if ambiguous.Prefix != "4c9f3e12" || !reflect.DeepEqual(ambiguous.Candidates, want) {
		t.Fatalf("the refusal = %#v, want the prefix with %#v", ambiguous, want)
	}
	if message := ambiguous.Error(); !strings.Contains(message, "4c9f3e12") || !strings.Contains(message, "2") {
		t.Fatalf("the refusal reads %q, want the prefix and the count in it", message)
	}
	requireShortIDAmbiguous(t, tx, "comment", Scope{}, "4c9f3e12")
}

func TestResolvePrefixLooksWithinTheOwnerAlone(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	createReferenceProject(t, tx, "WEB")
	createReferenceIssue(t, tx, "WEB-1", "WEB")
	const core = "7a000000-0000-4000-8000-000000000001"
	const web = "7a000000-0000-4000-8000-000000000002"
	insertPrefixComment(t, tx, core, "CORE-1", "The core comment.")
	insertPrefixComment(t, tx, web, "WEB-1", "The web comment.")
	want := Candidate{
		Kind: "comment", ID: core, Ref: "dispatch://CORE-1/comment/" + core,
		IssueKey: "CORE-1", FirstLine: "The core comment.",
	}
	if got := resolvedPrefix(t, tx, "comment", Scope{IssueKey: "CORE-1"}, "7a000000", Viewer{Conversations: everyConversation, Projects: everyProject}); !reflect.DeepEqual(got, want) {
		t.Fatalf("the comment of CORE-1 = %#v, want %#v", got, want)
	}
	_, err := ResolvePrefix(context.Background(), tx, model.Actor{}, "comment", Scope{}, "7a000000", Viewer{Conversations: everyConversation, Projects: everyProject})
	var ambiguous *ErrPrefixAmbiguous
	if !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != 2 {
		t.Fatalf("the same prefix across both issues = %v, want both listed", err)
	}
	requireShortIDAmbiguous(t, tx, "comment", Scope{}, "7a000000")

	document := "8a000000-0000-4000-8000-00000000000a"
	handbook := insertPrefixDocument(t, tx, document, nil, "CORE", "handbook", "Handbook", false)
	if handbook != "CORE/handbook" {
		t.Fatalf("the project document's ref_key = %q, want CORE/handbook", handbook)
	}
	issueKey := "CORE-1"
	const documentAsk = "9b000000-0000-4000-8000-000000000001"
	const issueAsk = "9b000000-0000-4000-8000-000000000002"
	insertPrefixAsk(t, tx, documentAsk, nil, &document, "Which vendor?")
	insertPrefixAsk(t, tx, issueAsk, &issueKey, nil, "Which region?")
	wantAsk := Candidate{
		Kind: "ask", ID: documentAsk, Ref: "dispatch://CORE/artifact/handbook/ask/" + documentAsk,
		Document: "dispatch://CORE/artifact/handbook", FirstLine: "Which vendor?",
	}
	if got := resolvedPrefix(t, tx, "ask", Scope{Document: handbook}, "9b000000", Viewer{Conversations: everyConversation, Projects: everyProject}); !reflect.DeepEqual(got, wantAsk) {
		t.Fatalf("the ask of the project document = %#v, want %#v", got, wantAsk)
	}
	if got := resolvedPrefix(t, tx, "ask", Scope{IssueKey: "CORE-1"}, "9b000000", Viewer{Conversations: everyConversation, Projects: everyProject}); got.ID != issueAsk {
		t.Fatalf("the ask of CORE-1 = %#v, want %s", got, issueAsk)
	}
}

func TestResolvePrefixReadsTheBlocksOfTheDocumentVersionNamed(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	issueKey := "CORE-1"
	const specID = "8a000000-0000-4000-8000-000000000011"
	const notesID = "8a000000-0000-4000-8000-000000000012"
	spec := insertPrefixDocument(t, tx, specID, &issueKey, "CORE", "spec", "Spec", true)
	notes := insertPrefixDocument(t, tx, notesID, &issueKey, "CORE", "notes", "Notes", false)
	insertPrefixBlock(t, tx, specID, spec, "bbbb11110", "The spec block.", 1)
	insertPrefixBlock(t, tx, notesID, notes, "bbbb11111", "The notes block.", 1)
	wantSpec := Candidate{
		Kind: "block", ID: "bbbb11110", Ref: "dispatch://CORE-1/spec#b-bbbb11110",
		IssueKey: "CORE-1", FirstLine: "The spec block.", FirstLinePiece: true,
	}
	if got := resolvedPrefix(t, tx, "block", Scope{Document: spec}, "bbbb1111", Viewer{Conversations: everyConversation, Projects: everyProject}); !reflect.DeepEqual(got, wantSpec) {
		t.Fatalf("the block of the spec = %#v, want %#v", got, wantSpec)
	}
	wantNotes := Candidate{
		Kind: "block", ID: "bbbb11111", Ref: "dispatch://CORE-1/artifact/notes#b-bbbb11111",
		IssueKey: "CORE-1", FirstLine: "The notes block.", FirstLinePiece: true,
	}
	if got := resolvedPrefix(t, tx, "block", Scope{Document: notes}, "bbbb1111", Viewer{Conversations: everyConversation, Projects: everyProject}); !reflect.DeepEqual(got, wantNotes) {
		t.Fatalf("the block of the notes = %#v, want %#v", got, wantNotes)
	}
	requireNoPrefixMatch(t, tx, "block", Scope{}, "bbbb1111", Viewer{Conversations: everyConversation, Projects: everyProject})

	insertPrefixBlock(t, tx, specID, spec, "abcd1234", "The short block.", 1)
	insertPrefixBlock(t, tx, specID, spec, "abcd12345", "The longer block.", 1)
	if got := resolvedPrefix(t, tx, "block", Scope{Document: spec}, "abcd1234", Viewer{Conversations: everyConversation, Projects: everyProject}); got.ID != "abcd1234" {
		t.Fatalf("the whole block id = %#v, want abcd1234 itself", got)
	}

	one, two := "Version one of the spec.", "Version two of the spec."
	insertPrefixBlockText(t, tx, specID, "cccc11110", 1, &one)
	insertPrefixBlockText(t, tx, specID, "cccc11110", 2, nil)
	insertPrefixBlockText(t, tx, specID, "dddd11110", 2, &two)
	notesOne := "Version one of the notes."
	insertPrefixBlockText(t, tx, notesID, "cccc11111", 1, &notesOne)
	wantPinned := Candidate{
		Kind: "block", ID: "cccc11110", Ref: "dispatch://CORE-1/spec#b-cccc11110",
		IssueKey: "CORE-1", FirstLine: one, FirstLinePiece: true,
	}
	if got := resolvedPrefix(t, tx, "block", Scope{Document: spec, Version: 1}, "cccc1111", Viewer{Conversations: everyConversation, Projects: everyProject}); !reflect.DeepEqual(got, wantPinned) {
		t.Fatalf("the block of the spec at version 1 = %#v, want %#v", got, wantPinned)
	}
	if got := resolvedPrefix(t, tx, "block", Scope{Document: notes, Version: 1}, "cccc1111", Viewer{Conversations: everyConversation, Projects: everyProject}); got.ID != "cccc11111" || got.FirstLine != notesOne {
		t.Fatalf("the block of the notes at version 1 = %#v, want cccc11111", got)
	}
	if got := resolvedPrefix(t, tx, "block", Scope{Document: spec, Version: 2}, "dddd1111", Viewer{Conversations: everyConversation, Projects: everyProject}); got.ID != "dddd11110" || got.FirstLine != two {
		t.Fatalf("the block the spec gained at version 2 = %#v, want dddd11110", got)
	}
	requireNoPrefixMatch(t, tx, "block", Scope{Document: spec, Version: 2}, "cccc1111", Viewer{Conversations: everyConversation, Projects: everyProject})
	requireNoPrefixMatch(t, tx, "block", Scope{Document: spec, Version: 1}, "dddd1111", Viewer{Conversations: everyConversation, Projects: everyProject})
	requireNoPrefixMatch(t, tx, "block", Scope{Document: spec, Version: 3}, "dddd1111", Viewer{Conversations: everyConversation, Projects: everyProject})
	requireNoPrefixMatch(t, tx, "block", Scope{Document: spec}, "cccc1111", Viewer{Conversations: everyConversation, Projects: everyProject})
	requireNoPrefixMatch(t, tx, "block", Scope{}, "cccc1111", Viewer{Conversations: everyConversation, Projects: everyProject})
}

func TestResolvePrefixNamesTheBlockWrittenExactlyAsThePrefix(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	issueKey := "CORE-1"
	const specID = "8a000000-0000-4000-8000-000000000021"
	spec := insertPrefixDocument(t, tx, specID, &issueKey, "CORE", "spec", "Spec", true)
	insertPrefixBlock(t, tx, specID, spec, "deadbeef", "The lowercase block.", 1)
	insertPrefixBlock(t, tx, specID, spec, "Deadbeef", "The capitalised block.", 1)
	for _, want := range []Candidate{
		{
			Kind: "block", ID: "deadbeef", Ref: "dispatch://CORE-1/spec#b-deadbeef",
			IssueKey: "CORE-1", FirstLine: "The lowercase block.", FirstLinePiece: true,
		},
		{
			Kind: "block", ID: "Deadbeef", Ref: "dispatch://CORE-1/spec#b-Deadbeef",
			IssueKey: "CORE-1", FirstLine: "The capitalised block.", FirstLinePiece: true,
		},
	} {
		if got := resolvedPrefix(t, tx, "block", Scope{Document: spec}, want.ID, Viewer{Conversations: everyConversation, Projects: everyProject}); !reflect.DeepEqual(got, want) {
			t.Fatalf("the block %q names = %#v, want %#v", want.ID, got, want)
		}
	}
	var ambiguous *ErrPrefixAmbiguous
	candidate, err := ResolvePrefix(context.Background(), tx, model.Actor{}, "block", Scope{Document: spec}, "DEADbeef", Viewer{Conversations: everyConversation, Projects: everyProject})
	if !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != 2 {
		t.Fatalf("the block prefix %q = %#v, %v; want both blocks listed", "DEADbeef", candidate, err)
	}
	requireShortIDAmbiguous(t, tx, "block", Scope{Document: spec}, "DEADbeef")
}

func TestResolvePrefixNamesADirectMessageOnlyToAReaderOfItsConversation(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	root := "6d000000-0000-4000-8000-000000000001"
	const reply = "9e000000-0000-4000-8000-000000000002"
	const onIssue = "5c000000-0000-4000-8000-000000000003"
	target := "session:sess-one"
	issueKey := "CORE-1"
	insertPrefixMessage(t, tx, root, nil, `{"kind":"user","id":"alice"}`, "The secret plan.", &target, nil)
	insertPrefixMessage(t, tx, reply, nil, `{"kind":"session","id":"sess-two"}`, "On it.", &target, &root)
	insertPrefixMessage(t, tx, onIssue, &issueKey, `{"kind":"user","id":"alice"}`, "Status?", nil, nil)
	replacedBy := func(successor string, err error) func(context.Context, string) (bool, error) {
		return func(_ context.Context, asked string) (bool, error) {
			return asked == target && successor == "sess-new", err
		}
	}
	for name, view := range map[string]struct {
		conversations Conversations
		reads         bool
	}{
		"a holder of the person scope":            {Conversations{Every: true}, true},
		"the session it targets":                  {Conversations{Session: "sess-one"}, true},
		"a session that replied":                  {Conversations{Session: "sess-two"}, true},
		"a holder of the person scope naming one": {Conversations{Every: true, Session: "sess-nine"}, true},
		"the session that replaced its recipient": {Conversations{Session: "sess-new", Replaced: replacedBy("sess-new", nil)}, true},
		"a successor the listener cannot confirm": {Conversations{Session: "sess-new", Replaced: replacedBy("sess-new", errors.New("listener silent"))}, false},
		"another session":                         {Conversations{Session: "sess-nine", Replaced: replacedBy("sess-nine", nil)}, false},
		"the index-time resolver":                 {Conversations{}, false},
	} {
		viewer := Viewer{Conversations: view.conversations, Projects: everyProject}
		if view.reads {
			want := Candidate{Kind: "message", ID: root, FirstLine: "The secret plan."}
			if got := resolvedPrefix(t, tx, "message", Scope{}, "6d000000", viewer); !reflect.DeepEqual(got, want) {
				t.Fatalf("the direct message %s reads = %#v, want %#v", name, got, want)
			}
		} else {
			requireNoPrefixMatch(t, tx, "message", Scope{}, "6d000000", viewer)
		}
		wantIssue := Candidate{
			Kind: "message", ID: onIssue, Ref: "dispatch://CORE-1/message/" + onIssue,
			IssueKey: "CORE-1", FirstLine: "Status?",
		}
		if got := resolvedPrefix(t, tx, "message", Scope{}, "5c000000", viewer); !reflect.DeepEqual(got, wantIssue) {
			t.Fatalf("the issue message %s reads = %#v, want %#v", name, got, wantIssue)
		}
	}
}

func TestResolvePrefixNamesADocument(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	issueKey := "CORE-1"
	const specID = "8a000000-0000-4000-8000-000000000011"
	insertPrefixDocument(t, tx, specID, &issueKey, "CORE", "spec", "The spec", true)
	want := Candidate{
		Kind: "artifact", ID: specID, Ref: "dispatch://CORE-1/spec",
		IssueKey: "CORE-1", FirstLine: "The spec",
	}
	if got := resolvedPrefix(t, tx, "artifact", Scope{}, "8a000000", Viewer{Conversations: everyConversation, Projects: everyProject}); !reflect.DeepEqual(got, want) {
		t.Fatalf("the document 8a000000 names = %#v, want %#v", got, want)
	}
	if got := resolvedPrefix(t, tx, "artifact", Scope{IssueKey: "CORE-1"}, "8a000000", Viewer{Conversations: everyConversation, Projects: everyProject}); !reflect.DeepEqual(got, want) {
		t.Fatalf("the document of CORE-1 = %#v, want %#v", got, want)
	}
	requireNoPrefixMatch(t, tx, "artifact", Scope{IssueKey: "CORE-2"}, "8a000000", Viewer{Conversations: everyConversation, Projects: everyProject})
}

func markPrefixPost(t *testing.T, tx pgx.Tx, table, id string, edited, deleted *time.Time) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		update `+table+` set edited_at = $2,
		       deleted_at = $3,
		       deleted_by = case when $3::timestamptz is not null then '{"kind":"user","id":"alice"}'::jsonb end,
		       body = case when $3::timestamptz is not null then '' else body end
		where id = $1::uuid
	`, id, edited, deleted); err != nil {
		t.Fatalf("mark %s %s: %v", table, id, err)
	}
}

func TestResolvePrefixCarriesAPostsEditAndDeleteMarks(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	const edited = "7a110000-0000-4000-8000-000000000001"
	const deleted = "7a110000-0000-4000-8000-000000000002"
	const standing = "7b220000-0000-4000-8000-000000000003"
	const message = "7c330000-0000-4000-8000-000000000004"
	issueKey := "CORE-1"
	insertPrefixComment(t, tx, edited, "CORE-1", "The first wording.")
	insertPrefixComment(t, tx, deleted, "CORE-1", "Withdrawn later.")
	insertPrefixComment(t, tx, standing, "CORE-1", "Never touched.")
	insertPrefixMessage(t, tx, message, &issueKey, `{"kind":"user","id":"alice"}`, "Status?", nil, nil)

	_, err := ResolvePrefix(context.Background(), tx, prefixReader, "comment", Scope{}, "7a110000", Viewer{Conversations: everyConversation, Projects: everyProject})
	var before *ErrPrefixAmbiguous
	if !errors.As(err, &before) || len(before.Candidates) != 2 || before.Candidates[1].ID != deleted ||
		before.Candidates[1].FirstLine != "Withdrawn later." {
		t.Fatalf("the two comments under one prefix before the marks = %v, want the second's first line", err)
	}
	if got := resolvedPrefix(t, tx, "message", Scope{}, "7c330000", Viewer{Conversations: everyConversation, Projects: everyProject}); got.FirstLine != "Status?" {
		t.Fatalf("the message before the marks = %#v, want its first line", got)
	}

	editedAt := time.Date(2026, 11, 1, 9, 30, 0, 0, time.UTC)
	withdrawnEditedAt := time.Date(2026, 11, 2, 8, 15, 0, 0, time.UTC)
	deletedAt := time.Date(2026, 11, 2, 10, 45, 0, 0, time.UTC)
	markPrefixPost(t, tx, "comments", edited, &editedAt, nil)
	markPrefixPost(t, tx, "comments", deleted, &withdrawnEditedAt, &deletedAt)
	markPrefixPost(t, tx, "messages", message, &editedAt, &deletedAt)

	_, err = ResolvePrefix(context.Background(), tx, prefixReader, "comment", Scope{}, "7a110000", Viewer{Conversations: everyConversation, Projects: everyProject})
	var ambiguous *ErrPrefixAmbiguous
	if !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != 2 {
		t.Fatalf("two comments under one prefix = %v, want both listed", err)
	}
	if got := ambiguous.Candidates[0]; got.ID != edited || got.FirstLine != "The first wording." ||
		got.EditedAt == nil || !got.EditedAt.Equal(editedAt) || got.DeletedAt != nil || got.DeletedBy != nil {
		t.Fatalf("the edited comment = %#v, want its first line and the edit at %s alone", got, editedAt)
	}
	byAlice := func(actor *model.Actor) bool { return actor != nil && actor.Kind == "user" && actor.ID == "alice" }
	if got := ambiguous.Candidates[1]; got.ID != deleted ||
		got.EditedAt == nil || !got.EditedAt.Equal(withdrawnEditedAt) ||
		got.DeletedAt == nil || !got.DeletedAt.Equal(deletedAt) || !byAlice(got.DeletedBy) {
		t.Fatalf("the edited and deleted comment = %#v, want the edit at %s and alice's delete at %s",
			got, withdrawnEditedAt, deletedAt)
	}

	if got := resolvedPrefix(t, tx, "comment", Scope{}, "7b220000", Viewer{Conversations: everyConversation, Projects: everyProject}); got.EditedAt != nil || got.DeletedAt != nil || got.DeletedBy != nil {
		t.Fatalf("the standing comment = %#v, want no mark", got)
	}
	got := resolvedPrefix(t, tx, "message", Scope{}, "7c330000", Viewer{Conversations: everyConversation, Projects: everyProject})
	if got.ID != message || got.EditedAt == nil || !got.EditedAt.Equal(editedAt) ||
		got.DeletedAt == nil || !got.DeletedAt.Equal(deletedAt) || !byAlice(got.DeletedBy) {
		t.Fatalf("the edited and deleted message = %#v, want both marks", got)
	}
}

func TestResolvePrefixesCarriesAPostsEditAndDeleteMarks(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	const comment = "7d440000-0000-4000-8000-000000000005"
	const message = "7e550000-0000-4000-8000-000000000006"
	issueKey := "CORE-1"
	insertPrefixComment(t, tx, comment, issueKey, "Corrected, then withdrawn.")
	insertPrefixMessage(t, tx, message, &issueKey, `{"kind":"user","id":"alice"}`, "Corrected, then withdrawn.", nil, nil)
	editedAt := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	deletedAt := time.Date(2026, 11, 3, 11, 0, 0, 0, time.UTC)
	markPrefixPost(t, tx, "comments", comment, &editedAt, &deletedAt)
	markPrefixPost(t, tx, "messages", message, &editedAt, &deletedAt)

	for _, post := range []struct{ kind, id, prefix string }{{"comment", comment, "7d440000"}, {"message", message, "7e550000"}} {
		got := resolvedPrefix(t, tx, post.kind, Scope{IssueKey: issueKey}, post.prefix, Viewer{Projects: everyProject})
		if got.ID != post.id || got.EditedAt == nil || !got.EditedAt.Equal(editedAt) ||
			got.DeletedAt == nil || !got.DeletedAt.Equal(deletedAt) || got.DeletedBy == nil || got.DeletedBy.ID != "alice" {
			t.Fatalf("the edited and deleted %s = %#v, want the edit at %s and alice's delete at %s", post.kind, got, editedAt, deletedAt)
		}
	}
}

func TestResolvePrefixesHoldsTheScopeChecksOfResolvePrefix(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	const handbookID = "8a000000-0000-4000-8000-000000000031"
	handbook := insertPrefixDocument(t, tx, handbookID, nil, "CORE", "handbook", "Handbook", false)
	glossary := insertPrefixDocument(t, tx, "8a000000-0000-4000-8000-000000000032", nil, "CORE", "glossary", "Glossary", false)
	const onDocument = "a1000000-0000-4000-8000-000000000001"
	const onIssue = "a1000000-0000-4000-8000-000000000002"
	insertPrefixDocumentComment(t, tx, onDocument, handbookID, "A remark on the handbook.")
	insertPrefixComment(t, tx, onIssue, "CORE-1", "A remark on the issue.")
	wantComment := Candidate{
		Kind: "comment", ID: onDocument, Ref: "dispatch://CORE/artifact/handbook/comment/" + onDocument,
		Document: "dispatch://CORE/artifact/handbook", FirstLine: "A remark on the handbook.",
	}
	if got := resolvedPrefix(t, tx, "comment", Scope{Document: handbook}, "a1000000", Viewer{Projects: everyProject}); !reflect.DeepEqual(got, wantComment) {
		t.Fatalf("the comment of the project document = %#v, want %#v", got, wantComment)
	}
	if got := resolvedPrefix(t, tx, "comment", Scope{IssueKey: "CORE-1"}, "a1000000", Viewer{Projects: everyProject}); got.ID != onIssue {
		t.Fatalf("the comment of CORE-1 = %#v, want %s", got, onIssue)
	}
	requireNoPrefixMatch(t, tx, "comment", Scope{Document: glossary}, "a1000000", Viewer{Projects: everyProject})

	issueKey := "CORE-1"
	const planID = "8a000000-0000-4000-8000-000000000033"
	plan := insertPrefixDocument(t, tx, planID, &issueKey, "CORE", "plan", "Plan", false)
	kept, gone, rewritten := "Kept since version one.", "Deleted at version two.", "Rewritten at version four."
	insertPrefixBlockText(t, tx, planID, "cccc11110", 1, &kept)
	insertPrefixBlockText(t, tx, planID, "eeee11110", 1, &gone)
	insertPrefixBlockText(t, tx, planID, "eeee11110", 2, nil)
	insertPrefixBlockText(t, tx, planID, "cccc11110", 4, &rewritten)
	wantGone := Candidate{
		Kind: "block", ID: "eeee11110", Ref: "dispatch://CORE-1/artifact/plan#b-eeee11110",
		IssueKey: "CORE-1", FirstLine: gone, FirstLinePiece: true,
	}
	if got := resolvedPrefix(t, tx, "block", Scope{Document: plan, Version: 1}, "eeee1111", Viewer{Projects: everyProject}); !reflect.DeepEqual(got, wantGone) {
		t.Fatalf("the block of the plan at version 1 = %#v, want %#v", got, wantGone)
	}
	if got := resolvedPrefix(t, tx, "block", Scope{Document: plan, Version: 2}, "cccc1111", Viewer{Projects: everyProject}); got.ID != "cccc11110" || got.FirstLine != kept {
		t.Fatalf("the kept block of the plan at version 2 = %#v, want cccc11110 as version 1 wrote it", got)
	}
	requireNoPrefixMatch(t, tx, "block", Scope{Document: plan, Version: 2}, "eeee1111", Viewer{Projects: everyProject})
	requireNoPrefixMatch(t, tx, "block", Scope{Document: plan, Version: 4}, "eeee1111", Viewer{Projects: everyProject})
	if got := resolvedPrefix(t, tx, "block", Scope{Document: plan, Version: 4}, "cccc1111", Viewer{Projects: everyProject}); got.ID != "cccc11110" || got.FirstLine != rewritten {
		t.Fatalf("the kept block of the plan at version 4 = %#v, want cccc11110 as version 4 wrote it", got)
	}
	requireNoPrefixMatch(t, tx, "block", Scope{Document: plan, Version: 3}, "cccc1111", Viewer{Projects: everyProject})

	createReferenceProject(t, tx, "WEB")
	createReferenceIssue(t, tx, "WEB-1", "WEB")
	const message = "b2000000-0000-4000-8000-000000000001"
	const direct = "b2000000-d000-4000-8000-000000000002"
	target := "session:sess-one"
	insertPrefixMessage(t, tx, message, &issueKey, `{"kind":"user","id":"alice"}`, "A word on the issue.", nil, nil)
	insertPrefixMessage(t, tx, direct, nil, `{"kind":"user","id":"alice"}`, "A word in private.", &target, nil)
	wantMessage := Candidate{
		Kind: "message", ID: message, Ref: "dispatch://CORE-1/message/" + message,
		IssueKey: "CORE-1", FirstLine: "A word on the issue.",
	}
	if got := resolvedPrefix(t, tx, "message", Scope{IssueKey: "CORE-1"}, "b2000000", Viewer{Projects: everyProject}); !reflect.DeepEqual(got, wantMessage) {
		t.Fatalf("the message of CORE-1 = %#v, want %#v", got, wantMessage)
	}
	requireNoPrefixMatch(t, tx, "message", Scope{IssueKey: "WEB-1"}, "b2000000", Viewer{Projects: everyProject})
	requireNoPrefixMatch(t, tx, "message", Scope{IssueKey: "CORE-1"}, "b2000000-d", Viewer{Projects: everyProject})
	if got := resolvedPrefix(t, tx, "message", Scope{}, "b2000000-d", Viewer{Conversations: everyConversation, Projects: everyProject}); got.ID != direct {
		t.Fatalf("the direct message with no issue named = %#v, want %s", got, direct)
	}
	const first = "b3000000-0000-4000-8000-000000000001"
	const second = "b3000000-0000-4000-8000-000000000002"
	insertPrefixMessage(t, tx, second, &issueKey, `{"kind":"user","id":"alice"}`, "The second word.", nil, nil)
	insertPrefixMessage(t, tx, first, &issueKey, `{"kind":"user","id":"alice"}`, "The first word.", nil, nil)
	_, err := ResolvePrefix(context.Background(), tx, model.Actor{}, "message", Scope{IssueKey: "CORE-1"}, "b3000000", Viewer{Projects: everyProject})
	var ambiguous *ErrPrefixAmbiguous
	if !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != 2 || ambiguous.Candidates[0].ID != first || ambiguous.Candidates[1].ID != second {
		t.Fatalf("two messages of CORE-1 under one prefix = %v, want both listed in id order", err)
	}
	requireShortIDAmbiguous(t, tx, "message", Scope{IssueKey: "CORE-1"}, "b3000000")
}

func TestMessagePrefixReadsOneStateAcrossAnAccessChange(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	const beforeRoot = "bb000000-0000-4000-8000-000000000001"
	const afterRoot = "bb000000-0000-4000-8000-000000000002"
	const hiddenRoot = "bb000000-0000-4000-8000-000000000003"
	const before = "bb100000-0000-4000-8000-000000000011"
	const after = "bb100000-0000-4000-8000-000000000010"
	const issue = "CORE-1"
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "CORE")
		createReferenceIssue(t, tx, issue, "CORE")
		target := "session:another-reader"
		insertPrefixMessage(t, tx, beforeRoot, new(issue), prefixMessageAuthor, "Before root", &target, nil)
		insertPrefixMessage(t, tx, afterRoot, nil, prefixMessageAuthor, "After root", &target, nil)
		insertPrefixMessage(t, tx, hiddenRoot, nil, prefixMessageAuthor, "Hidden root", &target, nil)
		insertPrefixMessage(t, tx, before, new(issue), prefixMessageAuthor, "Before reply", nil, new(beforeRoot))
		insertPrefixMessage(t, tx, after, new(issue), prefixMessageAuthor, "After reply", nil, new(afterRoot))
		if _, err := tx.Exec(ctx, `
			insert into messages (id, issue_key, author, body, in_reply_to)
			select ('bb100000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid,
			       $1, $2::jsonb, 'Hidden reply', $3
			from generate_series(1, 9) n
		`, issue, prefixMessageAuthor, hiddenRoot); err != nil {
			t.Fatalf("write the first nine unreadable replies: %v", err)
		}
	})
	short := ShortID{Kind: "message", Scope: Scope{IssueKey: issue}, Prefix: "bb100000"}
	requireCandidate := func(q store.Queryer, want string) {
		t.Helper()
		candidate, err := ResolvePrefix(ctx, q, prefixReader, short.Kind, short.Scope, short.Prefix, Viewer{Projects: everyProject})
		if err != nil || candidate.ID != want {
			t.Errorf("resolved %q with %v, want %s", candidate.ID, err, want)
		}
	}
	requireCandidate(database.Pool, before)
	changed := false
	during := &messagePrefixTrace{statementRecorder: statementRecorder{Queryer: database.Pool}}
	during.afterRead = func() {
		tag, err := database.Pool.Exec(ctx, `
			update messages set issue_key = case when id = $1::uuid then $3::text end
			where id in ($1::uuid, $2::uuid)`, afterRoot, beforeRoot, issue)
		if err != nil || tag.RowsAffected() != 2 {
			t.Fatalf("swap the roots' access after reading candidates: %s, %v", tag, err)
		}
		changed = true
	}
	requireCandidate(during, before)
	if !changed {
		t.Fatal("the access change did not run")
	}
	requireCandidate(database.Pool, after)
}

func TestMessagePrefixUsesTheSameStateForSessionOwnership(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	const issue = "CORE-1"
	const session = "named-reader"
	const direct = "bd000000-0000-4000-8000-000000000001"
	const before = "bd100000-0000-4000-8000-000000000001"
	const after = "bd100000-0000-4000-8000-000000000002"
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "CORE")
		createReferenceIssue(t, tx, issue, "CORE")
		target := "session:" + session
		insertPrefixMessage(t, tx, direct, nil, prefixMessageAuthor, "Direct root", &target, nil)
		insertPrefixMessage(t, tx, before, new(issue), prefixMessageAuthor, "Direct reply", nil, new(direct))
		insertPrefixMessage(t, tx, after, nil, prefixMessageAuthor, "Initially outside the issue", new("session:someone-else"), nil)
		if _, err := tx.Exec(ctx, `insert into session_owners (session_id, login) values ($1, 'alice')`, session); err != nil {
			t.Fatalf("tie the session to Alice: %v", err)
		}
	})
	conversation := Conversations{Session: session, SessionOwner: "alice",
		CheckSession: func(ctx context.Context) error {
			another, err := access.SessionOfAnotherPerson(ctx, database.Pool, session, "alice")
			if another {
				return errors.New("the named session acts for another person")
			}
			return err
		},
	}
	requireCandidate := func(q store.Queryer, want string) {
		t.Helper()
		candidate, err := ResolvePrefix(ctx, q, prefixReader, "message", Scope{IssueKey: issue}, "bd100000",
			Viewer{Projects: everyProject, Conversations: conversation})
		if err != nil || candidate.ID != want {
			t.Errorf("resolved %q with %v, want %s", candidate.ID, err, want)
		}
	}
	requireCandidate(database.Pool, before)
	during := &messagePrefixTrace{statementRecorder: statementRecorder{Queryer: database.Pool}, afterRead: func() {
		writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
			if _, err := tx.Exec(ctx, `update session_owners set login = 'bob' where session_id = $1`, session); err != nil {
				t.Fatalf("transfer the session to Bob: %v", err)
			}
			if _, err := tx.Exec(ctx, `update messages set issue_key = $1 where id = $2::uuid`, issue, after); err != nil {
				t.Fatalf("move the other message onto the issue: %v", err)
			}
		})
	}}
	requireCandidate(during, before)
	if during.afterRead != nil {
		t.Fatal("the ownership change did not run")
	}
	requireCandidate(database.Pool, after)
}

func TestMessagePrefixChecksOwnershipForAParticipantWithoutARootRecipient(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	const (
		issue   = "CORE-1"
		session = "prefix-reader"
		root    = "bf000000-0000-4000-8000-000000000001"
		direct  = "bf100000-0000-4000-8000-000000000001"
		issueID = "bf100000-0000-4000-8000-000000000002"
	)
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "CORE")
		createReferenceIssue(t, tx, issue, "CORE")
		// A normal write requires a target for a direct root. Exercise admission
		// without that evidence in the isolated fixture.
		if _, err := tx.Exec(ctx, `alter table messages drop constraint messages_issue_or_target`); err != nil {
			t.Fatal(err)
		}
		insertPrefixMessage(t, tx, root, nil, prefixMessageAuthor, "Direct root with no recipient", nil, nil)
		insertPrefixMessage(t, tx, direct, new(issue), `{"kind":"session","id":"prefix-reader"}`, "Private reply", nil, new(root))
		insertPrefixMessage(t, tx, issueID, new(issue), prefixMessageAuthor, "Readable issue message", nil, nil)
		if _, err := tx.Exec(ctx, `insert into session_owners (session_id, login) values ($1, 'alice')`, session); err != nil {
			t.Fatal(err)
		}
	})
	viewer := Viewer{Projects: everyProject, Conversations: Conversations{Session: session, SessionOwner: "alice"}}
	short := ShortID{Kind: "message", Scope: Scope{IssueKey: issue}, Prefix: "bf100000"}
	if _, err := ResolvePrefix(ctx, database.Pool, prefixReader, short.Kind, short.Scope, short.Prefix, viewer); err != nil {
		var ambiguous *ErrPrefixAmbiguous
		if !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != 2 ||
			ambiguous.Candidates[0].ID != direct || ambiguous.Candidates[1].ID != issueID {
			t.Fatalf("owned session must see both matches in order: %v", err)
		}
	} else {
		t.Fatal("owned session's prefix must be ambiguous")
	}
	if tag, err := database.Pool.Exec(ctx, `update session_owners set login = 'bob' where session_id = $1`, session); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("transfer the named session: %s, %v", tag, err)
	}
	candidate, err := ResolvePrefix(ctx, database.Pool, prefixReader, short.Kind, short.Scope, short.Prefix, viewer)
	if err != nil || candidate.ID != issueID {
		t.Errorf("foreign session resolved %q with %v, want only %s", candidate.ID, err, issueID)
	}
	candidates, ambiguous, err := ResolvePrefixes(ctx, database.Pool, &prefixReader, viewer, []ShortID{short})
	if err != nil || ambiguous[short] || candidates[short].ID != issueID {
		t.Errorf("foreign session batch resolved %q, ambiguous=%t with %v, want only %s", candidates[short].ID, ambiguous[short], err, issueID)
	}
}

func TestAMessagePrefixCannotProveParticipationInAReplyCycle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	const (
		issue   = "CORE-1"
		session = "prefix-reader"
		parent  = "bf200000-0000-4000-8000-000000000001"
		reply   = "bf300000-0000-4000-8000-000000000001"
		issueID = "bf300000-0000-4000-8000-000000000002"
	)
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "CORE")
		createReferenceIssue(t, tx, issue, "CORE")
		insertPrefixMessage(t, tx, parent, new(issue), prefixMessageAuthor, "First message in the cycle", nil, nil)
		insertPrefixMessage(t, tx, reply, new(issue), `{"kind":"session","id":"prefix-reader"}`, "The reader's reply in the cycle", nil, new(parent))
		insertPrefixMessage(t, tx, issueID, new(issue), prefixMessageAuthor, "Readable issue message", nil, nil)
		if tag, err := tx.Exec(ctx, `update messages set in_reply_to = $1::uuid where id = $2::uuid`, reply, parent); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("close the test reply cycle: %s, %v", tag, err)
		}
	})
	viewer := Viewer{Projects: everyProject, Conversations: Conversations{Session: session}}
	short := ShortID{Kind: "message", Scope: Scope{IssueKey: issue}, Prefix: "bf300000"}
	candidate, err := ResolvePrefix(ctx, database.Pool, prefixReader, short.Kind, short.Scope, short.Prefix, viewer)
	if err != nil || candidate.ID != issueID {
		t.Errorf("session's prefix in a reply cycle resolved %q with %v, want only %s", candidate.ID, err, issueID)
	}
}

func TestMessagePrefixBoundsWorkAcrossUnreadableSuccessorCandidates(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	const issue = "CORE-1"
	const direct = "bc000000-0000-4000-8000-000000000001"
	const readable = "bc100000-0000-4000-8000-000000100001"
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "CORE")
		createReferenceIssue(t, tx, issue, "CORE")
		target := "session:older-reader"
		insertPrefixMessage(t, tx, direct, nil, prefixMessageAuthor, "Hidden thread", &target, nil)
		insertPrefixMessage(t, tx, readable, new(issue), prefixMessageAuthor, "Readable message", nil, nil)
		if _, err := tx.Exec(ctx, `
			insert into messages (id, issue_key, author, body, in_reply_to)
			select ('bc100000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid,
			       $1, $2::jsonb, 'Hidden reply', $3
			from generate_series(1, 10000) n
		`, issue, prefixMessageAuthor, direct); err != nil {
			t.Fatalf("write 10,000 unreadable replies: %v", err)
		}
	})
	if _, err := database.Pool.Exec(ctx, `analyze messages`); err != nil {
		t.Fatalf("analyze messages: %v", err)
	}
	short := ShortID{Kind: "message", Scope: Scope{IssueKey: issue}, Prefix: "bc100000"}
	for _, session := range []string{"", "reader"} {
		viewer := Viewer{Projects: everyProject, Conversations: Conversations{Session: session}}
		if session != "" {
			viewer.Conversations.Replaced = func(context.Context, string) (bool, error) { return false, nil }
		}
		for _, batch := range []bool{false, true} {
			trace := &messagePrefixTrace{statementRecorder: statementRecorder{Queryer: database.Pool}, stopAfter: 10}
			var err error
			if batch {
				_, _, err = ResolvePrefixes(ctx, trace, &prefixReader, viewer, []ShortID{short})
			} else {
				_, err = ResolvePrefix(ctx, trace, prefixReader, short.Kind, short.Scope, short.Prefix, viewer)
			}
			if !errors.Is(err, ErrMessagePrefixTooBroad) {
				t.Errorf("batch=%t: lookup returned %v, want the short-prefix refusal", batch, err)
			}
			t.Logf("batch=%t: %d attempted statements, %d candidate rows, returned %v", batch, len(trace.statements), trace.rowsRead, err)
			if len(trace.statements) != 1 || trace.rowsRead == 0 || trace.rowsRead > 101 {
				t.Errorf("batch=%t: prefix read %d statements and %d candidate rows, want one statement and at most 101 rows", batch, len(trace.statements), trace.rowsRead)
				continue
			}
			statement := explaintest.Statement{SQL: trace.statements[0].sql, Args: trace.statements[0].args}
			for _, mode := range explaintest.PlanCacheModes {
				plan := explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json")
				var messageRows float64
				for _, scan := range explaintest.ScanReads(t, plan) {
					if scan.Relation == "messages" {
						messageRows += scan.RowsRead
					}
				}
				if messageRows == 0 || messageRows > 5000 {
					t.Errorf("batch=%t %s: PostgreSQL scanned %.0f message rows, want between 1 and 5,000", batch, mode, messageRows)
				}
				t.Logf("batch=%t %s: PostgreSQL scanned %.0f message rows", batch, mode, messageRows)
			}
		}
	}
}

func TestMessagePrefixKeepsProvenParticipationWithManyOffPrefixReplies(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	const issue = "CORE-1"
	const root = "be000000-0000-4000-8000-000000000001"
	const match = "be100000-0000-4000-8000-000000000001"
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "CORE")
		createReferenceIssue(t, tx, issue, "CORE")
		insertPrefixMessage(t, tx, root, nil, prefixMessageAuthor, "Direct root", new("session:older-reader"), nil)
		insertPrefixMessage(t, tx, match, new(issue), `{"kind":"session","id":"reader"}`, "The reader's reply", nil, new(root))
		if _, err := tx.Exec(ctx, `
			insert into messages (id, issue_key, author, body, in_reply_to)
			select ('be200000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid,
			       $1, $2::jsonb, 'Unrelated reply', $3
			from generate_series(1, 1024) n
		`, issue, prefixMessageAuthor, root); err != nil {
			t.Fatalf("write the off-prefix replies: %v", err)
		}
	})
	viewer := Viewer{Projects: everyProject, Conversations: Conversations{
		Session: "reader",
		Replaced: func(context.Context, string) (bool, error) {
			t.Error("the reader already participated in the conversation")
			return false, nil
		},
	}}
	short := ShortID{Kind: "message", Scope: Scope{IssueKey: issue}, Prefix: "be100000"}
	candidate, err := ResolvePrefix(ctx, database.Pool, prefixReader, short.Kind, short.Scope, short.Prefix, viewer)
	if err != nil || candidate.ID != match {
		t.Errorf("single prefix resolved %q with %v, want %s", candidate.ID, err, match)
	}
	candidates, ambiguous, err := ResolvePrefixes(ctx, database.Pool, &prefixReader, viewer, []ShortID{short})
	if err != nil || ambiguous[short] || candidates[short].ID != match {
		t.Errorf("batch prefix resolved %q, ambiguous=%t with %v, want %s", candidates[short].ID, ambiguous[short], err, match)
	}
}

func TestReferencesReadsOwnRepliesOnlyForAnUndecidedDirectRoot(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	const (
		issue         = "CORE-1"
		session       = "plan-reader"
		issueMessage  = "c5100000-0000-4000-8000-000000000001"
		directRoot    = "c5200001-0000-4000-8000-000000000001"
		directMessage = "c5200000-0000-4000-8000-000000000002"
		participant   = "c5200001-0000-4000-8000-000000000003"
		unrelatedRoot = "c5300000-0000-4000-8000-000000000001"
	)
	peer := "session:plan-other"
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "CORE")
		createReferenceIssue(t, tx, issue, "CORE")
		insertPrefixMessage(t, tx, issueMessage, new(issue), prefixMessageAuthor, "Issue message", nil, nil)
		insertPrefixMessage(t, tx, directRoot, nil, prefixMessageAuthor, "Direct root with a different recipient", &peer, nil)
		insertPrefixMessage(t, tx, unrelatedRoot, nil, prefixMessageAuthor, "Unrelated direct root", &peer, nil)
		insertPrefixMessage(t, tx, directMessage, new(issue), prefixMessageAuthor, "Direct thread's matching reply", nil, new(directRoot))
		insertPrefixMessage(t, tx, participant, new(issue), `{"kind":"session","id":"plan-reader"}`, "Other reply by the named reader", nil, new(directRoot))
		if _, err := tx.Exec(ctx, `insert into session_owners (session_id, login) values ($1, 'alice')`, session); err != nil {
			t.Fatal(err)
		}
		if tag, err := tx.Exec(ctx, `
			insert into messages (id, issue_key, author, body, in_reply_to)
			select ('c5400000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, $1,
			       jsonb_build_object('kind', 'session', 'id', case when n <= 25 then $3::text else 'outside-' || n::text end),
			       'Reply in another thread', $2::uuid
			from generate_series(1, 10000) n
		`, issue, unrelatedRoot, session); err != nil || tag.RowsAffected() != 10000 {
			t.Fatalf("seed the unrelated replies: %s: %v", tag, err)
		}
	})
	if _, err := database.Pool.Exec(ctx, `analyze messages`); err != nil {
		t.Fatal(err)
	}
	viewer := Viewer{Projects: everyProject, Conversations: Conversations{Session: session, SessionOwner: "alice"}}
	for _, probe := range []struct {
		name, prefix, want string
		scansOwnReplies    bool
	}{
		{"issue-only", "c5100000", issueMessage, false},
		{"undecided-direct", "c5200000", directMessage, true},
	} {
		for _, batch := range []bool{false, true} {
			short := ShortID{Kind: "message", Scope: Scope{IssueKey: issue}, Prefix: probe.prefix}
			trace := &messagePrefixTrace{statementRecorder: statementRecorder{Queryer: database.Pool}, stopAfter: 3}
			var got string
			var err error
			if batch {
				var ambiguous map[ShortID]bool
				var candidates map[ShortID]Candidate
				candidates, ambiguous, err = ResolvePrefixes(ctx, trace, &prefixReader, viewer, []ShortID{short})
				if ambiguous[short] {
					t.Fatalf("%s returned an ambiguous batch result", probe.name)
				}
				got = candidates[short].ID
			} else {
				var candidate Candidate
				candidate, err = ResolvePrefix(ctx, trace, prefixReader, short.Kind, short.Scope, short.Prefix, viewer)
				got = candidate.ID
			}
			if err != nil || got != probe.want || len(trace.statements) != 1 {
				t.Fatalf("%s batch=%t read %q in %d statements: %v", probe.name, batch, got, len(trace.statements), err)
			}
			statement := explaintest.Statement{SQL: trace.statements[0].sql, Args: trace.statements[0].args}
			for _, mode := range explaintest.PlanCacheModes {
				plan := explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json")
				var loops float64
				var indexes int
				for _, node := range explaintest.Nodes(t, plan) {
					if node.Index == "messages_session_replies" {
						indexes++
						loops += node.Loops
					}
				}
				t.Logf("%s batch=%t %s: %d own-reply index nodes and %.0f actual loops", probe.name, batch, mode, indexes, loops)
				t.Logf("own-reply gate raw plan %s %t %s: %q", probe.name, batch, mode, string(plan))
				if indexes != 1 || (loops > 0) != probe.scansOwnReplies {
					t.Errorf("%s batch=%t %s: own-reply index nodes=%d loops=%.0f, want one node with positive loops=%t",
						probe.name, batch, mode, indexes, loops, probe.scansOwnReplies)
				}
			}
		}
	}
}

const prefixMessageAuthor = `{"kind":"user","id":"alice"}`

type messagePrefixTrace struct {
	statementRecorder
	rowsRead  int
	stopAfter int
	afterRead func()
}

func (trace *messagePrefixTrace) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if trace.stopAfter != 0 && len(trace.statements) == trace.stopAfter {
		trace.statements = append(trace.statements, recordedStatement{sql: sql, args: args})
		return nil, errors.New("the test stopped an attempt to read past the statement budget")
	}
	rows, err := trace.statementRecorder.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return messagePrefixRows{Rows: rows, trace: trace}, nil
}

type messagePrefixRows struct {
	pgx.Rows
	trace *messagePrefixTrace
}

func (rows messagePrefixRows) Next() bool {
	next := rows.Rows.Next()
	if next {
		rows.trace.rowsRead++
	} else if rows.Err() == nil && rows.trace.afterRead != nil {
		afterRead := rows.trace.afterRead
		rows.trace.afterRead = nil
		afterRead()
	}
	return next
}

func TestAViewerThatSeesNoProjectReadsNoItemOfOne(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	issueKey := "CORE-1"
	const (
		comment  = "5e100000-0000-4000-8000-000000000001"
		ask      = "5e200000-0000-4000-8000-000000000001"
		message  = "5e300000-0000-4000-8000-000000000001"
		document = "5e400000-0000-4000-8000-000000000001"
		onIt     = "5e500000-0000-4000-8000-000000000001"
		direct   = "5e600000-0000-4000-8000-000000000001"
	)
	insertPrefixComment(t, tx, comment, issueKey, "A comment of the project's issue.")
	insertPrefixAsk(t, tx, ask, &issueKey, nil, "An ask of the project's issue?")
	insertPrefixMessage(t, tx, message, &issueKey, `{"kind":"user","id":"alice"}`, "A message of the project's issue.", nil, nil)
	handbook := insertPrefixDocument(t, tx, document, nil, "CORE", "handbook", "Handbook", false)
	documentID := document
	insertPrefixAsk(t, tx, onIt, nil, &documentID, "An ask on the project's document?")
	insertPrefixBlock(t, tx, document, handbook, "5e7b10000", "A block of the project's document.", 1)
	pinned := "A block of the project's document at version 1."
	insertPrefixBlockText(t, tx, document, "5e8b10000", 1, &pinned)
	target := "session:sess-one"
	insertPrefixMessage(t, tx, direct, nil, `{"kind":"user","id":"alice"}`, "A direct message.", &target, nil)
	items := []struct {
		kind   string
		scope  Scope
		prefix string
		id     string
	}{
		{"comment", Scope{}, "5e100000", comment},
		{"comment", Scope{IssueKey: issueKey}, "5e100000", comment},
		{"ask", Scope{IssueKey: issueKey}, "5e200000", ask},
		{"message", Scope{IssueKey: issueKey}, "5e300000", message},
		{"artifact", Scope{}, "5e400000", document},
		{"ask", Scope{Document: handbook}, "5e500000", onIt},
		{"block", Scope{Document: handbook}, "5e7b1000", "5e7b10000"},
		{"block", Scope{Document: handbook, Version: 1}, "5e8b1000", "5e8b10000"},
	}
	for name, view := range map[string]struct {
		viewer Viewer
		direct bool
	}{
		"the zero Viewer":                                     {Viewer{}, false},
		"a person whose Projects is zero":                     {Viewer{Conversations: everyConversation}, false},
		"a person that sees another project":                  {Viewer{Conversations: everyConversation, Projects: seeingProjects("WEB").Projects}, true},
		"a viewer that sees another project, no conversation": {seeingProjects("WEB"), false},
	} {
		t.Run(name, func(t *testing.T) {
			for _, item := range items {
				requireNoPrefixMatch(t, tx, item.kind, item.scope, item.prefix, view.viewer)
			}
			if !view.direct {
				requireNoPrefixMatch(t, tx, "message", Scope{}, "5e600000", view.viewer)
			} else if got := resolvedPrefix(t, tx, "message", Scope{}, "5e600000", view.viewer); got.ID != direct {
				t.Errorf("the direct message = %#v, want %s", got, direct)
			}
		})
	}
	for name, viewer := range map[string]Viewer{
		"a viewer that sees the project": seeingProjects("CORE"),
		"the server's own viewer":        {Projects: *model.ServerViewer},
	} {
		t.Run(name, func(t *testing.T) {
			for _, item := range items {
				if got := resolvedPrefix(t, tx, item.kind, item.scope, item.prefix, viewer); got.ID != item.id {
					t.Errorf("the %s prefix %q in %#v = %#v, want %s", item.kind, item.prefix, item.scope, got, item.id)
				}
			}
		})
	}
}

func seeingProjects(projects ...string) Viewer {
	return Viewer{Projects: model.Viewer{Open: true, Sees: projects}}
}
