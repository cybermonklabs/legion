package docs

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// anchorSpellingFillFinished is the one line the rewrite logs when it is over, and
// anchorSpellingFillNothing the line a pass whose record reads done writes instead.
const (
	anchorSpellingFillFinished = "dispatch: the anchor artifact spelling fill finished"
	anchorSpellingFillNothing  = "dispatch: the anchor artifact spelling fill has nothing to do: every anchor names its document in the canonical spelling"
)

// The rewrite gives every anchor whose artifact_id casts to a uuid the canonical spelling of
// that id, and leaves every other value exactly as it stands. An upper-case, a braced and an
// unhyphenated spelling all cast, so each is rewritten; the canonical one needs nothing; a value
// that casts to no uuid names no document and is left; and a JSON number of 32 digits, which
// reads through ->> as an unhyphenated uuid while the anchor it stands in names no document at
// all (model.DecodeAnchor), is left too, where the same digits quoted are rewritten.
//
// A comment's row is written beside its anchored_to tuple, which names the artifact the row
// already named, so the comment's edges are the same before and after; a comment the store holds
// no node of - one past the store's address bound, and one no writer has given a node yet -
// keeps its null node columns and answers its edges off its row, as it did before.
func TestTheAnchorArtifactSpellingFillCanonicalisesEveryCastableSpelling(t *testing.T) {
	// Not parallel: it reads the line the rewrite logs, which goes to the process's default
	// logger (logtest.SetDefault).
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	service, document := newTestService(t)
	seedServiceText(t, service, document, "Alpha beta.\n")

	// A document whose address is past the store's bound: a comment anchored to it is left whole
	// out of the store, so no writer gives it a node (refs.CommentInTheStore).
	var longDocument string
	if err := service.store.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('DOC-1', 'DOC', $1, 'Long', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`, strings.Repeat("s", graphstore.MaxAddressBytes)).Scan(&longDocument); err != nil {
		t.Fatalf("seed the document whose address is past the store's bound: %v", err)
	}

	// The spellings of one document id that ::uuid takes, and a run of 32 digits, which it takes
	// as a uuid too.
	const digits = "12345678901234567890123456789012"
	const digitsCanonical = "12345678-9012-3456-7890-123456789012"
	quoted := func(spelling string) string { return `"` + spelling + `"` }
	seeded := []struct {
		name     string
		table    string
		id       string
		stored   string // the raw JSON the row's anchor holds under artifact_id
		want     string // the raw JSON it must hold once the rewrite has run
		owned    string // the document a document-owned comment belongs to, "" for an issue's
		block    string // the ask's block_artifact_id, "" for none
		noNode   bool   // the store holds no node of this comment, and no writer gives it one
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
			giveTheCommentItsNode(t, service.store, row.id, graphstore.NoEvent)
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

// A pass stopped after it committed one row leaves that row counted on the record, and the pass
// that finishes counts its own beside it: the record's counts and the line the finishing pass
// logs are the whole rewrite's, not one pass's.
func TestTheAnchorArtifactSpellingFillCountsTheWholeRewriteAcrossAStop(t *testing.T) {
	// Not parallel, for TestTheAnchorArtifactSpellingFillCanonicalisesEveryCastableSpelling's
	// reason: it reads the line the rewrite logs.
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	service, document := newTestService(t)
	seedServiceText(t, service, document, "Alpha beta.\n")
	// A second issue, so that the two rows have two owners and the test can hold one of them.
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

	// The comment's owner, held by this test: the pass rewrites the ask, which is DOC-1's, and
	// then parks on this lock, so the stop below can never land past one row.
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

// The settlement's sweep keeps the mark of a row the rewrite reached. The sweep removes a mark no
// comment, ask or suggestion row records, and it finds the rows of a document by the text its
// anchors name it with, so before the rewrite a row spelled in a legacy form records nothing: its
// own mark, restored on its own words, reads as a stranger's and is swept, which orphans the
// comment. After the rewrite the row is found, the mark is kept however long the document settles
// and the comment stands on the words it was restored to.
func TestTheSweepKeepsARewrittenRowsRestoredMark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, artifactID, age := newUnrecordedMarkService(t)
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

	// The marked words deleted and then restored with the mark, which is what makes the mark one
	// the sweep sees for the first time and would age from the settlement below.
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

// anchorArtifactID is the raw JSON the row's anchor holds under artifact_id, so a test tells a
// quoted spelling from a JSON number of the same digits.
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

// commentEdges is every edge graph_edges answers out of the comment, in one sorted list, so a
// test holds the edges a row answers before a write against the ones it answers after it.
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

// commentNamesANode is whether the comments row names its node in the store.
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

// anchorSpellingRecord is the rewrite's record of how many comments and asks it has rewritten.
func anchorSpellingRecord(t *testing.T, service *Service) (comments, asks int64) {
	t.Helper()
	if err := service.store.Pool.QueryRow(context.Background(),
		`select comments, asks from anchor_artifact_spelling_fill`).Scan(&comments, &asks); err != nil {
		t.Fatalf("read the anchor artifact spelling fill's record: %v", err)
	}
	return comments, asks
}

// anchorSpellingRecordDone is whether the rewrite has recorded itself finished.
func anchorSpellingRecordDone(t *testing.T, service *Service) bool {
	t.Helper()
	var done bool
	if err := service.store.Pool.QueryRow(context.Background(),
		`select done from anchor_artifact_spelling_fill`).Scan(&done); err != nil {
		t.Fatalf("read whether the anchor artifact spelling fill is finished: %v", err)
	}
	return done
}

// oneSpellingFillLine is the one record of message in records, failing t where the rewrite logged
// that line any other number of times.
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

// loggedCounts are the comments and asks a finishing line reports, and it fails t unless the line
// also reports how long the whole rewrite ran.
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
