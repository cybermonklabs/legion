package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	anchorSpellingFillFinished = "dispatch: the anchor artifact spelling fill finished"
	anchorSpellingFillNothing  = "dispatch: the anchor artifact spelling fill has nothing to do: every anchor names its document in the canonical spelling"
)

const (
	letteredDocumentID     = "abcdef01-2345-4678-9abc-def012345678"
	letteredLongDocumentID = "fedcba98-7654-4321-8fed-cba987654321"
)

func newServiceOnALetteredDocument(t *testing.T) (*Service, string) {
	t.Helper()
	database := storetest.Open(t)
	document := createIssueDocumentAs(t, database, 1, letteredDocumentID, "# First")
	return newTestServiceOnTo(t, database, nil), document
}

//nolint:paralleltest // it sets the process's default logger (logtest.SetDefault).
func TestTheAnchorArtifactSpellingFillCanonicalisesEveryCastableSpelling(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	service, document := newServiceOnALetteredDocument(t)
	facts.LetRowsDiffer(t, service.store.Pool)
	seedServiceText(t, service, document, "Alpha beta.\n")

	var longDocument string
	if err := service.store.Pool.QueryRow(ctx, `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		values ($2, 'DOC-1', 'DOC', $1, 'Long', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`, strings.Repeat("s", graphstore.MaxAddressBytes), letteredLongDocumentID).Scan(&longDocument); err != nil {
		t.Fatalf("seed the document whose address is past the store's bound: %v", err)
	}

	const digits = "12345678901234567890123456789012"
	const digitsCanonical = "12345678-9012-3456-7890-123456789012"
	quoted := func(spelling string) string { return `"` + spelling + `"` }
	seeded := []struct {
		name     string
		table    string
		id       string
		stored   string
		want     string
		owned    string
		block    string
		noNode   bool
		rewrites bool
	}{
		{name: "the comment spelled in upper case", table: "comments", id: "00000000-0000-4000-8000-0000000000c1",
			stored: quoted(strings.ToUpper(document)), want: quoted(document), rewrites: true},
		{name: "the comment spelled inside braces", table: "comments", id: "00000000-0000-4000-8000-0000000000c2",
			stored: quoted("{" + document + "}"), want: quoted(document), rewrites: true},
		{name: "the comment spelled without hyphens", table: "comments", id: "00000000-0000-4000-8000-0000000000c3",
			stored: quoted(strings.ReplaceAll(document, "-", "")), want: quoted(document), rewrites: true},
		{name: "the comment spelled as the server writes it", table: "comments", id: "00000000-0000-4000-8000-0000000000c4",
			stored: quoted(document), want: quoted(document)},
		{name: "the comment the store cannot hold", table: "comments", id: "00000000-0000-4000-8000-0000000000c5",
			stored: quoted(strings.ToUpper(longDocument)), want: quoted(longDocument), noNode: true, rewrites: true},
		{name: "the document-owned comment that names no node", table: "comments", id: "00000000-0000-4000-8000-0000000000c6",
			stored: quoted(strings.ToUpper(document)), want: quoted(document), owned: document, noNode: true, rewrites: true},
		{name: "the ask spelled in upper case", table: "asks", id: "00000000-0000-4000-8000-0000000000a1",
			stored: quoted(strings.ToUpper(document)), want: quoted(document), rewrites: true},
		{name: "the ask spelled inside braces", table: "asks", id: "00000000-0000-4000-8000-0000000000a2",
			stored: quoted("{" + document + "}"), want: quoted(document), rewrites: true},
		{name: "the ask spelled without hyphens", table: "asks", id: "00000000-0000-4000-8000-0000000000a3",
			stored: quoted(strings.ReplaceAll(document, "-", "")), want: quoted(document), rewrites: true},
		{name: "the ask spelled as the server writes it", table: "asks", id: "00000000-0000-4000-8000-0000000000a4",
			stored: quoted(document), want: quoted(document)},
		{name: "the ask whose artifact_id casts to no uuid", table: "asks", id: "00000000-0000-4000-8000-0000000000a5",
			stored: quoted("not-a-uuid"), want: quoted("not-a-uuid"), block: document},
		{name: "the ask whose artifact_id is a JSON number", table: "asks", id: "00000000-0000-4000-8000-0000000000a6",
			stored: digits, want: digits, block: document},
		{name: "the ask whose artifact_id is those digits quoted", table: "asks", id: "00000000-0000-4000-8000-0000000000a7",
			stored: quoted(digits), want: quoted(digitsCanonical), rewrites: true},
	}
	wantComments, wantAsks := 0, 0
	for _, row := range seeded {
		anchor := fmt.Sprintf(`{"artifact_id":%s,"mark_id":"m-%s","version":1,"quote":"beta"}`, row.stored, row.id)
		switch {
		case row.table == "comments" && row.owned != "":
			if _, err := service.store.Pool.Exec(ctx, `
				insert into comments (id, artifact_id, author, body, anchor)
				values ($1, $2::uuid, '{"kind":"user","id":"alice"}', 'A document comment', $3::jsonb)
			`, row.id, row.owned, anchor); err != nil {
				t.Fatalf("seed %s: %v", row.name, err)
			}
		case row.table == "comments":
			if _, err := service.store.Pool.Exec(ctx, `
				insert into comments (id, issue_key, author, body, anchor)
				values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'A comment', $2::jsonb)
			`, row.id, anchor); err != nil {
				t.Fatalf("seed %s: %v", row.name, err)
			}
		default:
			if _, err := service.store.Pool.Exec(ctx, `
				insert into asks (id, issue_key, author, question, anchor, state, block_artifact_id)
				values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'A question?', $2::jsonb, 'open', nullif($3, '')::uuid)
			`, row.id, anchor, row.block); err != nil {
				t.Fatalf("seed %s: %v", row.name, err)
			}
		}
		if row.table == "comments" && !row.noNode {
			giveTheCommentItsNode(t, service.store, row.id)
		}
		if !row.rewrites {
			continue
		}
		if row.table == "comments" {
			wantComments++
		} else {
			wantAsks++
		}
	}
	edgesBefore := map[string][]string{}
	for _, row := range seeded {
		if row.table == "comments" {
			edgesBefore[row.id] = commentEdges(t, service, row.id)
		}
	}

	rewritten, err := service.FillAnchorArtifactSpellings(ctx)
	if err != nil {
		t.Fatalf("run the anchor artifact spelling fill: %v", err)
	}
	if want := int64(wantComments + wantAsks); rewritten != want {
		t.Errorf("the fill rewrote %d row(s), want %d", rewritten, want)
	}
	for _, row := range seeded {
		if held := anchorArtifactID(t, service, row.table, row.id); held != row.want {
			t.Errorf("%s holds artifact_id %s after the fill, want %s", row.name, held, row.want)
		}
		if row.table != "comments" {
			continue
		}
		if got := commentEdges(t, service, row.id); !slices.Equal(got, edgesBefore[row.id]) {
			t.Errorf("%s answers the edges %v after the fill, want %v, the edges it answered before",
				row.name, got, edgesBefore[row.id])
		}
		named := commentNamesANode(t, service, row.id)
		if named == row.noNode {
			t.Errorf("%s names a node = %t after the fill, want %t", row.name, named, !row.noNode)
		}
	}
	if comments, asks := anchorSpellingRecord(t, service); comments != int64(wantComments) || asks != int64(wantAsks) {
		t.Errorf("the record counts %d comment(s) and %d ask(s), want %d and %d", comments, asks, wantComments, wantAsks)
	}
	line := oneSpellingFillLine(t, records, anchorSpellingFillFinished)
	if comments, asks := loggedCounts(t, line); comments != int64(wantComments) || asks != int64(wantAsks) {
		t.Errorf("the finishing line says %d comment(s) and %d ask(s), want %d and %d", comments, asks, wantComments, wantAsks)
	}

	again, err := service.FillAnchorArtifactSpellings(ctx)
	if err != nil {
		t.Fatalf("run the anchor artifact spelling fill again: %v", err)
	}
	if again != 0 {
		t.Errorf("the second run rewrote %d row(s), want none", again)
	}
	oneSpellingFillLine(t, records, anchorSpellingFillNothing)
}

//nolint:paralleltest // it sets the process's default logger (logtest.SetDefault).
func TestTheAnchorArtifactSpellingFillCountsTheWholeRewriteAcrossAStop(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	service, document := newServiceOnALetteredDocument(t)
	seedServiceText(t, service, document, "Alpha beta.\n")
	createIssueDocument(t, service.store, 2, "Other.\n")

	const askID = "00000000-0000-4000-8000-0000000000b1"
	const commentID = "00000000-0000-4000-8000-0000000000b2"
	anchor := fmt.Sprintf(`{"artifact_id":"%s","mark_id":"m-stop","version":1,"quote":"beta"}`, strings.ToUpper(document))
	if _, err := service.store.Pool.Exec(ctx, `
		insert into asks (id, issue_key, author, question, anchor, state)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'A question?', $2::jsonb, 'open')
	`, askID, anchor); err != nil {
		t.Fatalf("seed the ask the first pass rewrites: %v", err)
	}
	if _, err := service.store.Pool.Exec(ctx, `
		insert into comments (id, issue_key, author, body, anchor)
		values ($1, 'DOC-2', '{"kind":"user","id":"alice"}', 'A comment', $2::jsonb)
	`, commentID, anchor); err != nil {
		t.Fatalf("seed the comment the first pass never reaches: %v", err)
	}

	hold, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold of the comment's owner: %v", err)
	}
	defer func() { _ = hold.Rollback(ctx) }()
	if err := store.LockOwners(ctx, hold, store.IssueOwner("DOC-2")); err != nil {
		t.Fatalf("hold the comment's owner lock: %v", err)
	}

	stopping, stop := context.WithCancel(ctx)
	defer stop()
	stopped := make(chan error, 1)
	go func() {
		_, err := service.FillAnchorArtifactSpellings(stopping)
		stopped <- err
	}()
	testwait.Until(t, "the first pass to commit the ask's row", func() (string, bool) {
		comments, asks := anchorSpellingRecord(t, service)
		return fmt.Sprintf("the record counts %d comment(s) and %d ask(s)", comments, asks), asks == 1
	})
	stop()
	if err := testwait.Receive(t, "the stopped pass to return", stopped); err == nil {
		t.Fatal("the stopped pass returned no error, so it was never stopped inside its run")
	}
	if comments, asks := anchorSpellingRecord(t, service); comments != 0 || asks != 1 {
		t.Fatalf("after the stop the record counts %d comment(s) and %d ask(s), want 0 and 1", comments, asks)
	}
	if done := anchorSpellingRecordDone(t, service); done {
		t.Fatal("the stopped pass marked the record done")
	}
	if err := hold.Rollback(ctx); err != nil {
		t.Fatalf("release the comment's owner lock: %v", err)
	}

	rewritten, err := service.FillAnchorArtifactSpellings(ctx)
	if err != nil {
		t.Fatalf("run the pass that finishes the rewrite: %v", err)
	}
	if rewritten != 1 {
		t.Errorf("the pass that finished rewrote %d row(s), want the one the stop left", rewritten)
	}
	if comments, asks := anchorSpellingRecord(t, service); comments != 1 || asks != 1 {
		t.Errorf("the record counts %d comment(s) and %d ask(s), want the rewrite's own 1 and 1", comments, asks)
	}
	line := oneSpellingFillLine(t, records, anchorSpellingFillFinished)
	if comments, asks := loggedCounts(t, line); comments != 1 || asks != 1 {
		t.Errorf("the finishing line says %d comment(s) and %d ask(s), want the whole rewrite's 1 and 1", comments, asks)
	}
}

func TestTheSweepKeepsARewrittenRowsRestoredMark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, artifactID, age := newUnrecordedMarkServiceAs(t, letteredDocumentID)
	seedServiceText(t, service, artifactID, "The quick brown fox")
	commentID := insertAnchoredComment(t, service, artifactID, "brown")
	if _, err := service.store.Pool.Exec(ctx, `
		update comments set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb($2::text)) where id = $1
	`, commentID, strings.ToUpper(artifactID)); err != nil {
		t.Fatalf("store the comment's document in a legacy spelling: %v", err)
	}
	if _, err := service.FillAnchorArtifactSpellings(ctx); err != nil {
		t.Fatalf("run the anchor artifact spelling fill: %v", err)
	}
	if held := anchorArtifactID(t, service, "comments", commentID); held != `"`+artifactID+`"` {
		t.Fatalf("the comment holds artifact_id %s after the fill, want the canonical spelling", held)
	}

	editLiveTree(t, service, artifactID, deleteRun("brown"))
	editLiveTree(t, service, artifactID, replaceRun("quick ", "quick brown"))
	browserMark(t, service, artifactID, "proofComment", commentID, "brown")

	settleCurrentGeneration(t, service, artifactID)
	age(2 * markSweepTTL)
	settleCurrentGeneration(t, service, artifactID)

	if !markIsInTheDocument(t, service, artifactID, commentID) {
		t.Fatal("the sweep removed the restored mark of a row the rewrite reached, so the row recorded nothing")
	}
	if anchor := loadCommentAnchor(t, service, commentID); anchor.Quote != "brown" || anchor.Orphaned {
		t.Fatalf("the comment after the sweep = %#v, want it on %q and not orphaned", anchor, "brown")
	}
}

func TestARespellWhoseFillRecordIsGoneCommitsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, document := newServiceOnALetteredDocument(t)
	seedServiceText(t, service, document, "Alpha beta.\n")
	const commentID = "00000000-0000-4000-8000-0000000000b3"
	legacy := `"` + strings.ToUpper(document) + `"`
	if _, err := service.store.Pool.Exec(ctx, `
		insert into comments (id, issue_key, author, body, anchor)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'A comment', $2::jsonb)
	`, commentID, fmt.Sprintf(`{"artifact_id":%s,"mark_id":"m-gone-record","version":1,"quote":"beta"}`, legacy)); err != nil {
		t.Fatalf("seed the comment spelled in upper case: %v", err)
	}
	if _, err := service.store.Pool.Exec(ctx, `delete from anchor_artifact_spelling_fill`); err != nil {
		t.Fatalf("delete the fill's record: %v", err)
	}
	if _, err := service.respellAnchorArtifact(ctx, commentAnchorSpelling, commentID); !errors.Is(err, ErrAnchorArtifactSpellingFillGone) {
		t.Fatalf("the respell with no fill record = %v, want ErrAnchorArtifactSpellingFillGone", err)
	}
	if held := anchorArtifactID(t, service, "comments", commentID); held != legacy {
		t.Errorf("the comment holds artifact_id %s after the refused respell, want %s, its spelling before", held, legacy)
	}
}

func anchorArtifactID(t *testing.T, service *Service, table, id string) string {
	t.Helper()
	var held *string
	if err := service.store.Pool.QueryRow(context.Background(),
		"select (anchor->'artifact_id')::text from "+table+" where id = $1", id).Scan(&held); err != nil {
		t.Fatalf("read the artifact_id of the %s row %s: %v", table, id, err)
	}
	if held == nil {
		return "null"
	}
	return *held
}

func commentEdges(t *testing.T, service *Service, id string) []string {
	t.Helper()
	rows, err := service.store.Pool.Query(context.Background(), `
		select kind || ' ' || to_kind || ':' || to_id from graph_edges
		where from_kind = 'comment' and from_id = $1
		order by 1
	`, id)
	if err != nil {
		t.Fatalf("read the edges of comment %s: %v", id, err)
	}
	defer rows.Close()
	var edges []string
	for rows.Next() {
		var edge string
		if err := rows.Scan(&edge); err != nil {
			t.Fatalf("read an edge of comment %s: %v", id, err)
		}
		edges = append(edges, edge)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the edges of comment %s: %v", id, err)
	}
	return edges
}

func commentNamesANode(t *testing.T, service *Service, id string) bool {
	t.Helper()
	var kind, address *string
	if err := service.store.Pool.QueryRow(context.Background(),
		`select node_kind, node_address from comments where id = $1`, id).Scan(&kind, &address); err != nil {
		t.Fatalf("read the node columns of comment %s: %v", id, err)
	}
	if (kind == nil) != (address == nil) {
		t.Fatalf("comment %s names node_kind %v and node_address %v, want both or neither", id, kind, address)
	}
	return kind != nil
}

func anchorSpellingRecord(t *testing.T, service *Service) (comments, asks int64) {
	t.Helper()
	if err := service.store.Pool.QueryRow(context.Background(),
		`select comments, asks from anchor_artifact_spelling_fill`).Scan(&comments, &asks); err != nil {
		t.Fatalf("read the anchor artifact spelling fill's record: %v", err)
	}
	return comments, asks
}

func anchorSpellingRecordDone(t *testing.T, service *Service) bool {
	t.Helper()
	var done bool
	if err := service.store.Pool.QueryRow(context.Background(),
		`select done from anchor_artifact_spelling_fill`).Scan(&done); err != nil {
		t.Fatalf("read whether the anchor artifact spelling fill is finished: %v", err)
	}
	return done
}

func oneSpellingFillLine(t *testing.T, records *logtest.Recorder, message string) slog.Record {
	t.Helper()
	var found []slog.Record
	for _, record := range records.Records() {
		if record.Message == message {
			found = append(found, record)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the rewrite logged %q %d time(s), want once", message, len(found))
	}
	return found[0]
}

func loggedCounts(t *testing.T, line slog.Record) (comments, asks int64) {
	t.Helper()
	var ran time.Duration
	var sawDuration bool
	line.Attrs(func(attr slog.Attr) bool {
		switch attr.Key {
		case "comments":
			comments = attr.Value.Int64()
		case "asks":
			asks = attr.Value.Int64()
		case "duration":
			ran, sawDuration = attr.Value.Duration(), true
		}
		return true
	})
	if !sawDuration || ran < 0 {
		t.Errorf("the finishing line reports the duration %v (present %t), want how long the whole rewrite ran", ran, sawDuration)
	}
	return comments, asks
}

func giveTheCommentItsNode(t *testing.T, database *store.Store, comment string) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		var author model.Actor
		var at time.Time
		var anchored, owner string
		if err := tx.QueryRow(ctx, `
			select c.author, c.created_at, coalesce(anchored.ref_key, ''), coalesce(owner.ref_key, '')
			from comments c left join artifacts owner on owner.id = c.artifact_id
				left join artifacts anchored on anchored.id::text = lower(c.anchor->>'artifact_id')
			where c.id = $1`, comment).Scan(&author, &at, &anchored, &owner); err != nil {
			return err
		}
		node, tuples := graphstore.CommentFacts(nil, comment, author, at, graphstore.NoEvent, anchored, owner, "", nil)
		if err := graphstore.Write(ctx, tx, []graphstore.Node{node}, tuples); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update comments set node_kind = 'comment', node_address = id::text where id = $1`, comment)
		return err
	}); err != nil {
		t.Fatalf("give comment %s its node: %v", comment, err)
	}
}
