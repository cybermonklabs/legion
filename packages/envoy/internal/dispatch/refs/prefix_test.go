package refs

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	storeReferenceVersion(t, tx, artifactID, version)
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
	whole, ambiguous := shortIDAnswers(t, tx, id, viewer)
	if got, ok := whole[id]; !ok || !reflect.DeepEqual(got, candidate) || len(ambiguous) != 0 {
		t.Fatalf("ResolvePrefixes answers the %s prefix %q in %#v with %#v, ambiguous %v; ResolvePrefix names %#v", kind, prefix, scope, whole, ambiguous, candidate)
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
	_, err := ResolvePrefix(context.Background(), tx, model.Actor{}, "comment", Scope{}, "4c9f3e12", Viewer{Human: true, Projects: everyProject})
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
	if got := resolvedPrefix(t, tx, "comment", Scope{IssueKey: "CORE-1"}, "7a000000", Viewer{Human: true, Projects: everyProject}); !reflect.DeepEqual(got, want) {
		t.Fatalf("the comment of CORE-1 = %#v, want %#v", got, want)
	}
	_, err := ResolvePrefix(context.Background(), tx, model.Actor{}, "comment", Scope{}, "7a000000", Viewer{Human: true, Projects: everyProject})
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
	if got := resolvedPrefix(t, tx, "ask", Scope{Document: handbook}, "9b000000", Viewer{Human: true, Projects: everyProject}); !reflect.DeepEqual(got, wantAsk) {
		t.Fatalf("the ask of the project document = %#v, want %#v", got, wantAsk)
	}
	if got := resolvedPrefix(t, tx, "ask", Scope{IssueKey: "CORE-1"}, "9b000000", Viewer{Human: true, Projects: everyProject}); got.ID != issueAsk {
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
	if got := resolvedPrefix(t, tx, "block", Scope{Document: spec}, "bbbb1111", Viewer{Human: true, Projects: everyProject}); !reflect.DeepEqual(got, wantSpec) {
		t.Fatalf("the block of the spec = %#v, want %#v", got, wantSpec)
	}
	wantNotes := Candidate{
		Kind: "block", ID: "bbbb11111", Ref: "dispatch://CORE-1/artifact/notes#b-bbbb11111",
		IssueKey: "CORE-1", FirstLine: "The notes block.", FirstLinePiece: true,
	}
	if got := resolvedPrefix(t, tx, "block", Scope{Document: notes}, "bbbb1111", Viewer{Human: true, Projects: everyProject}); !reflect.DeepEqual(got, wantNotes) {
		t.Fatalf("the block of the notes = %#v, want %#v", got, wantNotes)
	}
	requireNoPrefixMatch(t, tx, "block", Scope{}, "bbbb1111", Viewer{Human: true, Projects: everyProject})

	insertPrefixBlock(t, tx, specID, spec, "abcd1234", "The short block.", 1)
	insertPrefixBlock(t, tx, specID, spec, "abcd12345", "The longer block.", 1)
	if got := resolvedPrefix(t, tx, "block", Scope{Document: spec}, "abcd1234", Viewer{Human: true, Projects: everyProject}); got.ID != "abcd1234" {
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
	if got := resolvedPrefix(t, tx, "block", Scope{Document: spec, Version: 1}, "cccc1111", Viewer{Human: true, Projects: everyProject}); !reflect.DeepEqual(got, wantPinned) {
		t.Fatalf("the block of the spec at version 1 = %#v, want %#v", got, wantPinned)
	}
	if got := resolvedPrefix(t, tx, "block", Scope{Document: notes, Version: 1}, "cccc1111", Viewer{Human: true, Projects: everyProject}); got.ID != "cccc11111" || got.FirstLine != notesOne {
		t.Fatalf("the block of the notes at version 1 = %#v, want cccc11111", got)
	}
	if got := resolvedPrefix(t, tx, "block", Scope{Document: spec, Version: 2}, "dddd1111", Viewer{Human: true, Projects: everyProject}); got.ID != "dddd11110" || got.FirstLine != two {
		t.Fatalf("the block the spec gained at version 2 = %#v, want dddd11110", got)
	}
	requireNoPrefixMatch(t, tx, "block", Scope{Document: spec, Version: 2}, "cccc1111", Viewer{Human: true, Projects: everyProject})
	requireNoPrefixMatch(t, tx, "block", Scope{Document: spec, Version: 1}, "dddd1111", Viewer{Human: true, Projects: everyProject})
	requireNoPrefixMatch(t, tx, "block", Scope{Document: spec, Version: 3}, "dddd1111", Viewer{Human: true, Projects: everyProject})
	requireNoPrefixMatch(t, tx, "block", Scope{Document: spec}, "cccc1111", Viewer{Human: true, Projects: everyProject})
	requireNoPrefixMatch(t, tx, "block", Scope{}, "cccc1111", Viewer{Human: true, Projects: everyProject})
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
		if got := resolvedPrefix(t, tx, "block", Scope{Document: spec}, want.ID, Viewer{Human: true, Projects: everyProject}); !reflect.DeepEqual(got, want) {
			t.Fatalf("the block %q names = %#v, want %#v", want.ID, got, want)
		}
	}
	var ambiguous *ErrPrefixAmbiguous
	candidate, err := ResolvePrefix(context.Background(), tx, model.Actor{}, "block", Scope{Document: spec}, "DEADbeef", Viewer{Human: true, Projects: everyProject})
	if !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != 2 {
		t.Fatalf("the block prefix %q = %#v, %v; want both blocks listed", "DEADbeef", candidate, err)
	}
	requireShortIDAmbiguous(t, tx, "block", Scope{Document: spec}, "DEADbeef")
}

func TestResolvePrefixAnswersADirectMessageFirstLineOnlyToTheConversation(t *testing.T) {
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
	for name, viewer := range map[string]Viewer{
		"a human":                 {Human: true},
		"the session it targets":  {Session: "sess-one"},
		"a session that replied":  {Session: "sess-two"},
		"a human with a session":  {Human: true, Session: "sess-nine"},
		"another session":         {Session: "sess-nine"},
		"the index-time resolver": {},
	} {
		viewer.Projects = everyProject
		want := Candidate{Kind: "message", ID: root, FirstLine: "The secret plan."}
		if name == "another session" || name == "the index-time resolver" {
			want.FirstLine = ""
		}
		if got := resolvedPrefix(t, tx, "message", Scope{}, "6d000000", viewer); !reflect.DeepEqual(got, want) {
			t.Fatalf("the direct message %s reads = %#v, want %#v", name, got, want)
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
	if got := resolvedPrefix(t, tx, "artifact", Scope{}, "8a000000", Viewer{Human: true, Projects: everyProject}); !reflect.DeepEqual(got, want) {
		t.Fatalf("the document 8a000000 names = %#v, want %#v", got, want)
	}
	if got := resolvedPrefix(t, tx, "artifact", Scope{IssueKey: "CORE-1"}, "8a000000", Viewer{Human: true, Projects: everyProject}); !reflect.DeepEqual(got, want) {
		t.Fatalf("the document of CORE-1 = %#v, want %#v", got, want)
	}
	requireNoPrefixMatch(t, tx, "artifact", Scope{IssueKey: "CORE-2"}, "8a000000", Viewer{Human: true, Projects: everyProject})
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

	_, err := ResolvePrefix(context.Background(), tx, prefixReader, "comment", Scope{}, "7a110000", Viewer{Human: true, Projects: everyProject})
	var before *ErrPrefixAmbiguous
	if !errors.As(err, &before) || len(before.Candidates) != 2 || before.Candidates[1].ID != deleted ||
		before.Candidates[1].FirstLine != "Withdrawn later." {
		t.Fatalf("the two comments under one prefix before the marks = %v, want the second's first line", err)
	}
	if got := resolvedPrefix(t, tx, "message", Scope{}, "7c330000", Viewer{Human: true, Projects: everyProject}); got.FirstLine != "Status?" {
		t.Fatalf("the message before the marks = %#v, want its first line", got)
	}

	editedAt := time.Date(2026, 11, 1, 9, 30, 0, 0, time.UTC)
	withdrawnEditedAt := time.Date(2026, 11, 2, 8, 15, 0, 0, time.UTC)
	deletedAt := time.Date(2026, 11, 2, 10, 45, 0, 0, time.UTC)
	markPrefixPost(t, tx, "comments", edited, &editedAt, nil)
	markPrefixPost(t, tx, "comments", deleted, &withdrawnEditedAt, &deletedAt)
	markPrefixPost(t, tx, "messages", message, &editedAt, &deletedAt)

	_, err = ResolvePrefix(context.Background(), tx, prefixReader, "comment", Scope{}, "7a110000", Viewer{Human: true, Projects: everyProject})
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

	if got := resolvedPrefix(t, tx, "comment", Scope{}, "7b220000", Viewer{Human: true, Projects: everyProject}); got.EditedAt != nil || got.DeletedAt != nil || got.DeletedBy != nil {
		t.Fatalf("the standing comment = %#v, want no mark", got)
	}
	got := resolvedPrefix(t, tx, "message", Scope{}, "7c330000", Viewer{Human: true, Projects: everyProject})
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
	if got := resolvedPrefix(t, tx, "message", Scope{}, "b2000000-d", Viewer{Projects: everyProject}); got.ID != direct {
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
		"the zero Viewer":                    {Viewer{}, false},
		"a human whose Projects is zero":     {Viewer{Human: true}, false},
		"a viewer that sees another project": {seeingProjects("WEB"), true},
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

func TestBlockPrefixesUseCanonicalDocumentAddresses(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Rollback(ctx)
	createReferenceProject(t, seed, "BPUBLIC")
	createReferenceProject(t, seed, "BPRIVATE")
	if _, err := seed.Exec(ctx, `update projects set visibility = 'private', owner = 'bob' where key = 'BPRIVATE'`); err != nil {
		t.Fatal(err)
	}
	document, refKey := createReferenceArtifact(t, seed, "", "BPUBLIC", "prefixes")
	_, other := createReferenceArtifact(t, seed, "", "BPUBLIC", "other")
	for _, block := range []string{"ab12cd34ef", "ab12cd34ff"} {
		insertPrefixBlock(t, seed, document, document, block, "The block "+block+".", 1)
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, database)
	who := model.Actor{Kind: "user", ID: "alice"}
	viewer := Viewer{Projects: everyProject}
	visibility := store.WithViewer(ctx, store.Viewer{Person: "alice", Open: true, Sees: []string{"BPUBLIC"}})
	check := func(scope Scope, count int) {
		t.Helper()
		_, err := ResolvePrefix(visibility, request.Pool, who, "block", scope, "ab12cd34", viewer)
		var ambiguous *ErrPrefixAmbiguous
		if count == 0 {
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("ResolvePrefix in %s = %v, want no match", scope.Document, err)
			}
		} else if !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != count {
			t.Fatalf("ResolvePrefix in %s = %v, want %d candidates", scope.Document, err, count)
		}
		short := ShortID{Kind: "block", Scope: scope, Prefix: "ab12cd34"}
		whole, many, err := ResolvePrefixes(visibility, request.Pool, &who, viewer, []ShortID{short})
		if err != nil || len(whole) != 0 || many[short] != (count > 1) {
			t.Fatalf("ResolvePrefixes in %s = %v, %v, %v", scope.Document, whole, many, err)
		}
	}
	check(Scope{Document: refKey}, 2)
	check(Scope{Document: other}, 0)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into graph_nodes (
			kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event,
			subject_project, target_project_keys, target_owner_required, target_parties,
			copied_project_keys, copied_owner_required, copied_parties)
			values ('block', $1, 'block', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0,
				'BPRIVATE', '{}', false, '{}', '{}', false, '{}')`, refKey+"#ab12cd34ef")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resolved, err := ResolvePrefix(visibility, request.Pool, who, "block", Scope{Document: refKey}, "ab12cd34", viewer)
	if err != nil || resolved.ID != "ab12cd34ff" {
		t.Fatalf("the prefix with one hidden projection = %+v, %v, want ab12cd34ff", resolved, err)
	}
	short := ShortID{Kind: "block", Scope: Scope{Document: refKey}, Prefix: "ab12cd34"}
	whole, many, err := ResolvePrefixes(visibility, request.Pool, &who, viewer, []ShortID{short})
	if err != nil || len(whole) != 1 || whole[short].ID != "ab12cd34ff" || len(many) != 0 {
		t.Fatalf("the batched prefix with one hidden projection = %v, %v, %v", whole, many, err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update artifacts set subject_project = 'BPRIVATE' where id = $1::uuid`, document)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check(Scope{Document: refKey}, 0)
}
