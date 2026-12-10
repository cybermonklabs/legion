package embedqueue

import (
	"context"
	"hash/fnv"
	"math"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// currentCodes is the current vector set's meaning codes (store migration 20261210033016).
var currentCodes = store.MeaningCodeSet{Store: store.MeaningCodeStoreEmbeddings, Dimension: embed.Dimension}

// textEmbedder is a fake embedder of a chosen identity that answers each text its own vector,
// drawn from the text, so two windows' codes differ and a stale key reads as one.
type textEmbedder struct {
	identity string
	limits   embed.Limits
}

func newTextEmbedder(identity string) *textEmbedder {
	return &textEmbedder{identity: identity, limits: new(embed.BedrockClient).Limits()}
}

func (e *textEmbedder) Identity() string     { return e.identity }
func (e *textEmbedder) Limits() embed.Limits { return e.limits }

func (e *textEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	vectors := make([][]float32, len(texts))
	for i, text := range texts {
		vectors[i] = textVector(e.identity + "\x00" + text)
	}
	return vectors, nil
}

// textVector is a vector drawn from text.
func textVector(text string) []float32 {
	hash := fnv.New64a()
	hash.Write([]byte(text))
	seed := float64(hash.Sum64()%100000) + 1
	vector := make([]float32, embed.Dimension)
	for i := range vector {
		vector[i] = float32(math.Sin(seed*0.731 + float64(i+1)*1.3))
	}
	return vector
}

// embedAllPending claims every pending row and commits each one's vector as the queue does
// (scanPending, then commitEmbeddings), with embedder's identity, until none is left to claim.
func embedAllPending(t *testing.T, database *store.Store, embedder embed.Embedder) {
	t.Helper()
	ctx := context.Background()
	deps := Deps{Store: database, Embedder: embedder}
	for range 20 {
		claimed, settled, err := scanPending(ctx, deps)
		if err != nil {
			t.Fatalf("scanPending: %v", err)
		}
		if len(claimed) == 0 && settled == 0 {
			return
		}
		if len(claimed) == 0 {
			continue
		}
		texts := make([]string, len(claimed))
		for i, row := range claimed {
			texts[i] = row.text
		}
		vectors, err := embedder.Embed(ctx, texts, embed.InputDocument)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := commitEmbeddings(ctx, deps, claimed, vectors); err != nil {
			t.Fatalf("commitEmbeddings: %v", err)
		}
	}
	t.Fatal("rows were still pending after twenty claims")
}

// requireCodesTrue fails the test unless the current set's tables hold exactly what embeddings
// and meaning_code_owner say they should (store.MeaningCodesDifferences), naming what differs.
// coded is how many half-precision rows they should hold, so a comparison of two empty sides is
// no pass.
func requireCodesTrue(t *testing.T, database *store.Store, after string, coded int64) {
	t.Helper()
	ctx := context.Background()
	differences, err := database.MeaningCodesDifferences(ctx, currentCodes)
	if err != nil {
		t.Fatalf("%s: %v", after, err)
	}
	if len(differences) > 0 {
		t.Errorf("after %s the meaning codes differ from embeddings:\n%s", after, strings.Join(differences, "\n"))
	}
	var halves int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_halfvecs`).Scan(&halves); err != nil {
		t.Fatal(err)
	}
	if halves != coded {
		t.Errorf("after %s meaning_halfvecs holds %d rows; want %d", after, halves, coded)
	}
}

// meaningFixture is a project with an issue, a document of the project with two sections'
// windows written by their one writer (refs.WriteDocumentWindows), and two comments on the issue
// with a window each, written by the function that writer calls for each window
// (embeddings_enqueue_window).
type meaningFixture struct {
	project, issue, document string
	comments                 [2]string
}

func seedMeaningFixture(t *testing.T, database *store.Store, project string) meaningFixture {
	t.Helper()
	ctx := context.Background()
	fixture := meaningFixture{project: project, issue: project + "-1"}
	seedIssue(t, database, project, fixture.issue, "An issue of windows")
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by, ref_key)
		values ($1, 'notes', 'notes.md', 'doc', '{"kind":"user","id":"dora"}', $1 || '/notes')
		returning id::text`, project).Scan(&fixture.document); err != nil {
		t.Fatalf("seed the document: %v", err)
	}
	for i := range fixture.comments {
		if err := database.Pool.QueryRow(ctx, `
			insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"carl"}', 'A remark')
			returning id::text`, fixture.issue).Scan(&fixture.comments[i]); err != nil {
			t.Fatalf("seed a comment: %v", err)
		}
	}
	markdown, blocks := documentOf(
		[3]string{"h1", "heading", "# Survey"}, [3]string{"p1", "paragraph", "The first section's paragraph."},
		[3]string{"h2", "heading", "# Findings"}, [3]string{"p2", "paragraph", "The second section's paragraph."})
	writeDocumentWindows(t, database, fixture.document, markdown, blocks)
	for i, comment := range fixture.comments {
		enqueueWindow(t, database.Pool, "comment_block", "comment/"+comment, "b1", "A remark, the window of comment "+string(rune('A'+i)), "b1")
	}
	return fixture
}

func writeDocumentWindows(t *testing.T, database *store.Store, document, markdown string, blocks []model.ArtifactBlock) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return refs.WriteDocumentWindows(ctx, tx, document, markdown, blocks)
	}); err != nil {
		t.Fatalf("write the document's windows: %v", err)
	}
}

// T1. After each write of embeddings that can move a comment's or a document's window vector -
// the queue's embed (commitEmbeddings) and its settling of a window with nothing to embed
// (scanPending), the window writer's drop of a window and its change of a window's covers
// (refs.WriteDocumentWindows, embeddings_enqueue_window), an embedder's change of identity
// (dropForeignVectors, then commitEmbeddings), the coverage pass's other steps, a deleted comment's
// tombstone (refs.TombstoneItem), a document's removal and a truncate - the current set's tables
// equal what embeddings says they should hold, with no fold, fill or recount between: every write
// keeps them in its own transaction, through the triggers.
//
// Negative control: with meaning_codes_b_update disabled, the embed of a window leaves a
// difference the comparison reports.
func TestMeaningCodesFollowEveryVectorWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	fixture := seedMeaningFixture(t, database, "FLOW")
	embedder := newTextEmbedder(configuredIdentity)

	embedAllPending(t, database, embedder)
	requireCodesTrue(t, database, "the queue's embed of every window (scanPending, commitEmbeddings)", 4)

	shorter, shorterBlocks := documentOf(
		[3]string{"h1", "heading", "# Survey"}, [3]string{"p1", "paragraph", "The first section's paragraph, rewritten."})
	writeDocumentWindows(t, database, fixture.document, shorter, shorterBlocks)
	requireCodesTrue(t, database, "a document's window dropped and another rewritten (refs.WriteDocumentWindows)", 3)

	enqueueWindow(t, database.Pool, "comment_block", "comment/"+fixture.comments[0], "b1", "A remark, rewritten", "b1", "b2")
	requireCodesTrue(t, database, "a comment window's text and covers changed (embeddings_enqueue_window)", 3)

	embedAllPending(t, database, embedder)
	requireCodesTrue(t, database, "the embed of the rewritten windows", 3)

	enqueueWindow(t, database.Pool, "comment_block", "comment/"+fixture.comments[1], "b1", " \t ", "b1")
	embedAllPending(t, database, embedder)
	requireCodesTrue(t, database, "a window whose text became blank, settled with nothing to embed (scanPending)", 2)

	other := newTextEmbedder(foreignIdentity)
	for _, kind := range coverageKinds {
		if _, err := database.Pool.Exec(ctx, dropForeignVectors, kind, other.Identity(), coverageStatementRows); err != nil {
			t.Fatalf("dropForeignVectors of %s: %v", kind, err)
		}
	}
	requireCodesTrue(t, database, "an embedder's change of identity dropped the other identity's vectors (dropForeignVectors)", 0)
	embedAllPending(t, database, other)
	requireCodesTrue(t, database, "the new identity's embed", 2)
	for _, step := range []struct{ name, statement string }{
		{"readmitForeignDead", readmitForeignDead},
		{"settleDeadNothingToEmbed", settleDeadNothingToEmbed},
	} {
		for _, kind := range coverageKinds {
			if _, err := database.Pool.Exec(ctx, step.statement, kind, other.Identity(), coverageStatementRows); err != nil {
				t.Fatalf("%s of %s: %v", step.name, kind, err)
			}
		}
		requireCodesTrue(t, database, "the coverage pass's "+step.name, 2)
	}

	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			return refs.TombstoneItem(b, refs.ItemComment, fixture.comments[0])
		})
	}); err != nil {
		t.Fatalf("tombstone the comment: %v", err)
	}
	requireCodesTrue(t, database, "a deleted comment's tombstone of its windows (refs.TombstoneItem)", 1)

	for _, table := range []string{"artifact_versions", "doc_updates", "doc_snapshots", "doc_checkpoints", "document_search",
		"doc_compaction_owed", "search_term_queue", "user_threads"} {
		mustExec(t, database.Pool, `delete from `+table+` where artifact_id = $1`, fixture.document)
	}
	mustExec(t, database.Pool, `delete from artifacts where id = $1`, fixture.document)
	var left int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1`, fixture.document).Scan(&left); err != nil || left != 0 {
		t.Errorf("the removed document leaves %d windows (%v); want none", left, err)
	}
	requireCodesTrue(t, database, "a document's removal (api/artifact_removal.go)", 0)

	// The control.
	enqueueWindow(t, database.Pool, "comment_block", "comment/"+fixture.comments[1], "b1", "A remark with words again", "b1")
	mustExec(t, database.Pool, `alter table embeddings disable trigger meaning_codes_b_update`)
	embedAllPending(t, database, other)
	differences, err := database.MeaningCodesDifferences(ctx, currentCodes)
	if err != nil {
		t.Fatal(err)
	}
	if len(differences) != 1 || !strings.HasSuffix(differences[0], ": missing") {
		t.Errorf("with meaning_codes_b_update disabled the comparison reports %v; want the embedded window missing", differences)
	} else {
		t.Logf("control: with meaning_codes_b_update disabled the comparison reports %v", differences)
	}
	mustExec(t, database.Pool, `alter table embeddings enable trigger meaning_codes_b_update`)

	mustExec(t, database.Pool, `truncate embeddings`)
	if differences, err := database.MeaningCodesDifferences(ctx, currentCodes); err != nil || len(differences) != 0 {
		t.Errorf("after a truncate of embeddings the comparison reports %v (%v); want none", differences, err)
	}
	var codes int64
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from meaning_codes_comment) + (select count(*) from meaning_codes_document) + (select count(*) from meaning_halfvecs)`).Scan(&codes); err != nil || codes != 0 {
		t.Errorf("after a truncate of embeddings the code tables hold %d rows (%v); want none", codes, err)
	}
}

// The coverage pass's issue-only writes and the project-key fill must not rewrite window codes.
// Each runs over work it can do, while both comment and document codes already exist.
func TestNonWindowWritersLeaveMeaningCodesAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	fixture := seedMeaningFixture(t, database, "NWIN")
	embedder := newTextEmbedder(configuredIdentity)
	embedAllPending(t, database, embedder)
	requireCodesTrue(t, database, "the initial window embeds", 4)

	xmins := func() string {
		t.Helper()
		var value string
		if err := database.Pool.QueryRow(ctx, `
			select string_agg(x, ',' order by x) from (
				select 'comment ' || id || ' ' || xmin::text as x from meaning_codes_comment
				union all select 'document ' || id || ' ' || xmin::text from meaning_codes_document
				union all select 'half ' || kind || ' ' || id || ' ' || xmin::text from meaning_halfvecs
			) rows`).Scan(&value); err != nil {
			t.Fatalf("read coded row xmins: %v", err)
		}
		if value == "" {
			t.Fatal("no coded rows to check")
		}
		return value
	}
	unchanged := func(after, before string) {
		t.Helper()
		requireCodesTrue(t, database, after, 4)
		if got := xmins(); got != before {
			t.Errorf("%s rewrote coded rows:\nbefore %s\nafter  %s", after, before, got)
		} else {
			t.Logf("%s: mirror truth and xmins unchanged", after)
		}
	}

	// Removing only the issue embedding gives the insert step a missing issue to restore.
	tag, err := database.Pool.Exec(ctx, `delete from embeddings where kind = 'issue' and id = $1`, fixture.issue)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("remove the issue embedding: %d rows, %v", tag.RowsAffected(), err)
	}
	before := xmins()
	requireCodesTrue(t, database, "preparing the missing issue", 4)
	var added int64
	if err := (coverStep{&added, insertMissingIssues, []any{issueKind, coverageStatementRows}}).run(ctx, Deps{Store: database}, issueKind); err != nil {
		t.Fatalf("insertMissingIssues: %v", err)
	}
	if added != 1 {
		t.Fatalf("insertMissingIssues added %d rows, want 1", added)
	}
	unchanged("insertMissingIssues", before)

	// Simulate a restored issue whose embedding still has its old title.
	withTableTriggersOff(t, database, "issues", func(q querier) {
		mustExec(t, q, `update issues set title = 'A restored title' where key = $1`, fixture.issue)
	})
	before = xmins()
	requireCodesTrue(t, database, "preparing the stale issue", 4)
	var repaired int64
	if err := (coverStep{&repaired, repairStaleIssues, []any{issueKind, coverageStatementRows}}).run(ctx, Deps{Store: database}, issueKind); err != nil {
		t.Fatalf("repairStaleIssues: %v", err)
	}
	if repaired != 1 {
		t.Fatalf("repairStaleIssues repaired %d rows, want 1", repaired)
	}
	unchanged("repairStaleIssues", before)

	// Give the real fill one coded window of each kind to label.
	tag, err = database.Pool.Exec(ctx, `update embeddings set project_key = null
		where (kind = 'comment_block' and id = $1) or (kind = 'document_block' and id = $2)`,
		"comment/"+fixture.comments[0]+"#b1", fixture.document+"#h1")
	if err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("unlabel the two windows: %d rows, %v", tag.RowsAffected(), err)
	}
	mustExec(t, database.Pool, `update embeddings_project_key_backfill set kind = '', id = '', done = false`)
	before = xmins()
	requireCodesTrue(t, database, "preparing the project-key fill", 4)
	labelled, err := database.FillEmbeddingProjectKeys(ctx)
	if err != nil || labelled != 2 {
		t.Fatalf("FillEmbeddingProjectKeys labelled %d rows, want 2: %v", labelled, err)
	}
	var correctlyLabelled int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings
		where project_key = $3 and ((kind = 'comment_block' and id = $1) or (kind = 'document_block' and id = $2))`,
		"comment/"+fixture.comments[0]+"#b1", fixture.document+"#h1", fixture.project).Scan(&correctlyLabelled); err != nil || correctlyLabelled != 2 {
		t.Fatalf("fill labelled %d of the two windows with their project: %v", correctlyLabelled, err)
	}
	unchanged("FillEmbeddingProjectKeys", before)

	// A real vector write must change the coded xmins and keep the mirror true. This controls
	// the xmin comparison above, rather than suggesting those no-op paths use a trigger branch.
	enqueueWindow(t, database.Pool, "comment_block", "comment/"+fixture.comments[0], "b1", "A new vector for the control", "b1")
	before = xmins()
	embedAllPending(t, database, embedder)
	requireCodesTrue(t, database, "the control's new vector", 4)
	if after := xmins(); after == before {
		t.Error("the control's vector write did not move any coded row's xmin")
	} else {
		t.Log("control: the real vector write moved a coded row's xmin")
	}

	// The same real vector writer with the update trigger disabled must be detected as a
	// mirror difference; this controls the truth comparison, not the issue or project writers.
	enqueueWindow(t, database.Pool, "comment_block", "comment/"+fixture.comments[0], "b1", "A different vector with the trigger disabled", "b1")
	mustExec(t, database.Pool, `alter table embeddings disable trigger meaning_codes_b_update`)
	embedAllPending(t, database, embedder)
	differences, err := database.MeaningCodesDifferences(ctx, currentCodes)
	if err != nil {
		t.Fatal(err)
	}
	if len(differences) != 1 || !strings.Contains(differences[0], fixture.comments[0]) || !strings.Contains(differences[0], "embedding") {
		t.Errorf("disabled-trigger vector control reported %v, want the changed comment window's embedding", differences)
	} else {
		t.Logf("control: disabled-trigger vector write: %v", differences)
	}
	mustExec(t, database.Pool, `alter table embeddings enable trigger meaning_codes_b_update`)
}

// T2. The queue's claims and retries move a row's next_attempt_at, attempt_count and failure
// counts, none of which a code reads, so they write no code: the update trigger finds each row's
// vector kept under its TOAST chunk and writes nothing, and each code row and half-precision row
// keeps its xmin through scanPending's claim, extendClaim and retryRows.
//
// Negative control: commitEmbeddings' write of a new vector moves the xmin of the row's code.
func TestAQueueClaimWritesNoMeaningCode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	fixture := seedMeaningFixture(t, database, "CLAI")
	embedder := newTextEmbedder(configuredIdentity)
	embedAllPending(t, database, embedder)
	window := "comment/" + fixture.comments[0] + "#b1"
	xmins := func() string {
		t.Helper()
		var xmin string
		if err := database.Pool.QueryRow(ctx, `
			select string_agg(x, ',' order by x) from (
				select 'code ' || id || ' ' || xmin::text as x from meaning_codes_comment
				union all select 'code ' || id || ' ' || xmin::text from meaning_codes_document
				union all select 'half ' || id || ' ' || xmin::text from meaning_halfvecs) rows`).Scan(&xmin); err != nil {
			t.Fatal(err)
		}
		return xmin
	}
	// The window's text changes, so its row is pending again with its old vector, and coded.
	enqueueWindow(t, database.Pool, "comment_block", "comment/"+fixture.comments[0], "b1", "A remark, rewritten", "b1")
	before := xmins()
	if before == "" {
		t.Fatal("no code row stands to read the xmin of")
	}
	deps := Deps{Store: database, Embedder: embedder}
	claimed, _, err := scanPending(ctx, deps)
	if err != nil || len(claimed) != 1 || claimed[0].id != window {
		t.Fatalf("scanPending = %v, %v; want %s claimed", claimed, err, window)
	}
	if err := extendClaim(ctx, deps, claimed); err != nil {
		t.Fatalf("extendClaim: %v", err)
	}
	if blocked := retryRows(ctx, deps, claimed, false); blocked {
		t.Fatal("retryRows did not write the claimed row")
	}
	if after := xmins(); after != before {
		t.Errorf("the claim, its renewal and the retry wrote code rows:\nbefore %s\nafter  %s", before, after)
	}

	// The control.
	mustExec(t, database.Pool, `update embeddings set next_attempt_at = now() where kind = 'comment_block' and id = $1`, window)
	claimed, _, err = scanPending(ctx, deps)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("scanPending again = %v, %v", claimed, err)
	}
	if _, _, err := commitEmbeddings(ctx, deps, claimed, [][]float32{textVector("a new vector")}); err != nil {
		t.Fatal(err)
	}
	if after := xmins(); after == before {
		t.Error("commitEmbeddings' new vector left every code row's xmin, so the xmin proves nothing")
	} else {
		t.Logf("control: commitEmbeddings moved the code rows' xmins from %s to %s", before, after)
	}
}

// T7. An embedder's change of identity replaces the old identity's codes: the coverage pass drops
// every vector of another identity (dropForeignVectors), whose trigger deletes the window's codes,
// and the queue's embed under the new identity writes them again under its model.
//
// Negative control: between the drop and the embed, no code of either identity stands, so a scan
// for the new identity finds none until the store, and none of the old one is left behind.
func TestAnEmbedderChangeReplacesTheOldModelsCodes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedMeaningFixture(t, database, "SWAP")
	old := newTextEmbedder(foreignIdentity)
	embedAllPending(t, database, old)
	requireCodesTrue(t, database, "the old identity's embed", 4)
	codesOf := func(model string) int64 {
		t.Helper()
		var codes int64
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from meaning_codes_comment where model = $1) + (select count(*) from meaning_codes_document where model = $1)`,
			model).Scan(&codes); err != nil {
			t.Fatal(err)
		}
		return codes
	}
	current := newTextEmbedder(configuredIdentity)
	for _, kind := range coverageKinds {
		if _, err := database.Pool.Exec(ctx, dropForeignVectors, kind, current.Identity(), coverageStatementRows); err != nil {
			t.Fatalf("dropForeignVectors of %s: %v", kind, err)
		}
	}
	if found, left := codesOf(current.Identity()), codesOf(old.Identity()); found != 0 || left != 0 {
		t.Fatalf("between the drop and the store, %d codes of the new identity and %d of the old stand; the control needs none of either", found, left)
	}
	t.Logf("control: before the store the new identity finds %d codes", codesOf(current.Identity()))
	embedAllPending(t, database, current)
	if found, left := codesOf(current.Identity()), codesOf(old.Identity()); found != 4 || left != 0 {
		t.Errorf("after the store %d codes of the new identity and %d of the old stand; want 4 and none", found, left)
	}
	requireCodesTrue(t, database, "the new identity's embed", 4)
}
