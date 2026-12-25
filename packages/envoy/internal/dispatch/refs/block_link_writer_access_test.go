package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var (
	writerOutsider = model.Actor{Kind: "user", ID: "bob",
		Viewer: &model.Viewer{Person: "bob", Open: true, AnyPrivate: true, Sees: []string{"WPUB"}}}
	writerInsider = model.Actor{Kind: "user", ID: "alice",
		Viewer: &model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: []string{"WPUB", "WPRIV"}}}
	writerRunInsider = model.Actor{Kind: "user", ID: "bob",
		Viewer: &model.Viewer{Person: "bob", Open: true, AnyPrivate: true, Sees: []string{"WPUB", "WPRIV"}}}
	writerEpoch   = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	writerOrigins = text.NewOrigins("https://dispatch.example")
)

// writerSeed writes documents as the API does: each version through the block index, with the
// event of the version that the store's tuples name as their cause.
type writerSeed struct {
	t   *testing.T
	ctx context.Context
	tx  pgx.Tx
	seq map[string]int
}

func (s *writerSeed) document(issue, slug string, minute int) string {
	s.t.Helper()
	return scanFixture(s.t, s.tx, "create "+issue+"/"+slug, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by, created_at)
		select $1, i.project_key, $2, $2, 'doc', '{"kind":"user","id":"alice"}', $3 from issues i where i.key = $1
		returning id::text`, issue, slug, writerEpoch.Add(time.Duration(minute)*time.Minute))
}

func (s *writerSeed) move(document, issue string) {
	s.t.Helper()
	execFixture(s.t, s.tx, "move "+document+" to "+issue, `
		update artifacts set issue_key = $2, project_key = (select project_key from issues where key = $2) where id = $1::uuid`, document, issue)
}

func (s *writerSeed) version(document string, number, minute int, paragraphs ...string) {
	s.t.Helper()
	s.versionFor("", document, number, minute, paragraphs...)
}

// versionFor writes the version as version does, for the run of the command bar run names, so its
// write appends a changed_by_run out of each block it adds or changes; "" names no run.
func (s *writerSeed) versionFor(run, document string, number, minute int, paragraphs ...string) {
	s.t.Helper()
	at := writerEpoch.Add(time.Duration(minute) * time.Minute)
	markdown := strings.Join(paragraphs, "\n")
	var blocks []model.ArtifactBlock
	from := 0
	for index, paragraph := range paragraphs {
		blocks = append(blocks, model.ArtifactBlock{ID: "b" + strconv.Itoa(index+1), Type: "paragraph", From: from, To: from + len(paragraph)})
		from += len(paragraph) + 1
	}
	execFixture(s.t, s.tx, "write version "+strconv.Itoa(number)+" of "+document, `
		insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
		values ($1::uuid, $2, $3, '[{"kind":"user","id":"alice"}]', $4)`, document, number, markdown, at)
	issue := scanFixture(s.t, s.tx, "read the issue of "+document, `select issue_key from artifacts where id = $1::uuid`, document)
	s.seq[issue]++
	kind, payload := "artifact.version", map[string]any{"artifact_id": document, "version": map[string]any{"number": number}}
	if number == 1 {
		kind, payload = "artifact.created", map[string]any{"artifact": map[string]any{"id": document}}
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		s.t.Fatalf("encode the event of version %d of %s: %v", number, document, err)
	}
	var event int64
	if err := s.tx.QueryRow(s.ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ($1, $2, $3, '{"kind":"user","id":"alice"}', $4, false, $5) returning id`,
		issue, s.seq[issue], kind, encoded, at).Scan(&event); err != nil {
		s.t.Fatalf("record the event of version %d of %s: %v", number, document, err)
	}
	_, won, write, err := IndexBlocks(s.ctx, s.tx, versions.HeadForm, document, number, at, markdown, blocks,
		text.ExtractAt(markdown, writerOrigins), nil, writerOrigins, TypedFacts{})
	if err != nil || !won {
		s.t.Fatalf("index version %d of %s (won %t): %v", number, document, won, err)
	}
	ctx := s.ctx
	if run != "" {
		ctx = store.WithRun(ctx, run)
	}
	if err := graphstore.Caused(ctx, s.tx, write, event); err != nil {
		s.t.Fatalf("append what version %d of %s stated: %v", number, document, err)
	}
}

// seedBlockLinkWriters writes the shapes in which two documents hold one block address: a document
// moved out of an issue keeps the node ids of its blocks, and its tuples and links are stated out
// of the address its ref_key and block id spell when it is indexed, so a later document at that
// issue and slug, or one moved there, states and holds the same address. WPRIV is private and
// alice's; bob may read WPUB alone. Each document of WPRIV was a document of WPUB when it wrote.
//
//   - WPUB-11: WPRIV's c1-md holds WPUB-1/c1-md#b1 as its block's node id, and WPUB's c1-md, written
//     at that issue and slug after it moved, cites WPUB-11 from that address.
//   - WPUB-12: c2-md of WPRIV, indexed once at WPUB-4 and again at WPUB-2, cites WPUB-12 from
//     WPUB-2/c2-md#b1, the node id of the block of WPUB's c2-md, which moved to WPUB-3 before.
//   - WPUB-13: WPUB's c3-md cites WPUB-13 from WPUB-5/c3-md#b1 and moves to WPUB-6; c3-md of WPRIV,
//     moved to WPUB-5, cites WPUB-13 from that address and then retracts the link, the newest tuple
//     of that relation, before it moves into WPRIV.
//   - WPUB-8/t-md: WPRIV's c4-md holds WPUB-9/c4-md#b1, and WPUB's c4-md, written there after it
//     moved, cites the block of t-md from that address.
//   - writerFirstRun, bob's: WPRIV's c5-md holds WPUB-10/c5-md#b1 as its block's node id, and
//     WPUB's c5-md, written there for the run after it moved, records a changed_by_run out of it.
//   - writerSecondRun, bob's: c6-md of WPRIV, indexed at WPUB-16 and again for the run at WPUB-14,
//     where WPUB's c6-md, since moved to WPUB-15, holds WPUB-14/c6-md#b1 as its block's node id.
//   - WPUB-18: WPRIV's c7-md holds a link to WPUB-18 from WPUB-17/c7-md#b1 in a row that names no
//     node, as a build before the store wrote one, beside WPUB's c7-md, whose block holds that
//     address.
func seedBlockLinkWriters(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed: %v", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	execFixture(t, tx, "create the projects", `insert into projects (key, name, default_assignee, owner, visibility) values
		('WPUB', 'WPUB', 'alice', null, 'public'), ('WPRIV', 'WPRIV', 'alice', 'alice', 'private')`)
	execFixture(t, tx, "create the issues", `insert into issues (key, project_key, number, title, created_by, rank)
		select 'WPUB-' || n, 'WPUB', n, 'Public ' || n, '{"kind":"user","id":"alice"}'::jsonb, 'U' from generate_series(1, 18) n
		union all select 'WPRIV-1', 'WPRIV', 1, 'Private 1', '{"kind":"user","id":"alice"}'::jsonb, 'U'`)
	for _, run := range []string{writerFirstRun, writerSecondRun} {
		nodes, tuples := graphstore.InteractionFacts(graphstore.Interaction{ID: run, Author: model.Actor{Kind: "user", ID: "bob"},
			Project: "WPUB", Words: "Rewrite the note.", At: writerEpoch, EndsAt: writerEpoch.Add(time.Hour)})
		if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
			t.Fatalf("write the run %s: %v", run, err)
		}
	}
	s := &writerSeed{t: t, ctx: ctx, tx: tx, seq: map[string]int{}}

	held := s.document("WPUB-1", "c1-md", 1)
	s.version(held, 1, 1, "A note.\n")
	s.move(held, "WPRIV-1")
	reused := s.document("WPUB-1", "c1-md", 2)
	s.version(reused, 1, 2, "A note on dispatch://WPUB-11.\n")

	left := s.document("WPUB-2", "c2-md", 3)
	s.version(left, 1, 3, "A plain note.\n")
	s.move(left, "WPUB-3")
	writer := s.document("WPUB-4", "c2-md", 4)
	s.version(writer, 1, 4, "A draft.\n")
	s.move(writer, "WPUB-2")
	s.version(writer, 2, 5, "A note on dispatch://WPUB-12.\n")
	s.move(writer, "WPRIV-1")

	live := s.document("WPUB-5", "c3-md", 6)
	s.version(live, 1, 6, "A note on dispatch://WPUB-13.\n")
	s.move(live, "WPUB-6")
	retracting := s.document("WPUB-7", "c3-md", 7)
	s.version(retracting, 1, 7, "A draft.\n")
	s.move(retracting, "WPUB-5")
	s.version(retracting, 2, 8, "A note on dispatch://WPUB-13.\n")
	s.version(retracting, 3, 9, "A note.\n")
	s.move(retracting, "WPRIV-1")

	target := s.document("WPUB-8", "t-md", 10)
	s.version(target, 1, 10, "A target.\n")
	heldBlock := s.document("WPUB-9", "c4-md", 11)
	s.version(heldBlock, 1, 11, "A note.\n")
	s.move(heldBlock, "WPRIV-1")
	citing := s.document("WPUB-9", "c4-md", 12)
	s.version(citing, 1, 12, "A note on dispatch://WPUB-8/artifact/t-md#b-b1.\n")

	firstChanged := s.document("WPUB-10", "c5-md", 13)
	s.version(firstChanged, 1, 13, "A note.\n")
	s.move(firstChanged, "WPRIV-1")
	laterChanged := s.document("WPUB-10", "c5-md", 14)
	s.versionFor(writerFirstRun, laterChanged, 1, 14, "Another note.\n")

	stayed := s.document("WPUB-14", "c6-md", 15)
	s.version(stayed, 1, 15, "A plain note.\n")
	s.move(stayed, "WPUB-15")
	changing := s.document("WPUB-16", "c6-md", 16)
	s.version(changing, 1, 16, "A draft.\n")
	s.move(changing, "WPUB-14")
	s.versionFor(writerSecondRun, changing, 2, 17, "A changed draft.\n")
	s.move(changing, "WPRIV-1")

	beside := s.document("WPUB-17", "c7-md", 18)
	s.version(beside, 1, 18, "A plain note.\n")
	legacy := s.document("WPRIV-1", "c7-md", 19)
	execFixture(t, tx, "write c7-md's link as a build before the store wrote it", `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, created_at)
		values ($1::uuid, 'b1', 'WPUB-17/c7-md#b1', 'issue', 'WPUB-18', 'mentions', 1, $2)`, legacy, writerEpoch.Add(19*time.Minute))
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
}

const (
	writerFirstRun  = "5a1e0000-1e45-4000-8000-0000000000f1"
	writerSecondRun = "5a1e0000-1e45-4000-8000-0000000000f2"
)

// TestEachBlockLinkIsHeldToTheDocumentThatWroteIt holds a block's link to the document that wrote
// it, not to every document that holds the link's address now. Each read of bob's is the read of
// the data without WPRIV's documents and the tuples they wrote: WPUB-11 lists the readable link
// that WPRIV's document beside it at its address would otherwise withhold; WPUB-12 lists nothing,
// where the link WPRIV's document wrote would otherwise show as the block of WPUB's document at
// that address, at the time WPRIV's document wrote it; WPUB-13 lists the readable document's live
// link at its own time, where the retraction WPRIV's document appended after it would otherwise
// withhold it; and the block of t-md lists the readable link into it, which WPRIV's document beside
// it would otherwise withhold. An outbound read of WPUB-2/c2-md#b1 answers none of the links WPRIV's
// document wrote out of that address. The edges out of a block node itself take the same rule: a
// readable document's block is part_of it beside WPRIV's document at its address, and a run lists
// its change of a readable document's block there, but not, inbound or outbound, its change of
// WPRIV's document's block written from the address of a readable document's block. A reader who
// may read every row here reads what the same person reads with a viewer that sees every row.
func TestEachBlockLinkIsHeldToTheDocumentThatWroteIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedBlockLinkWriters(t, database)
	target := scanFixtureOnPool(t, database.Pool, "read the ref_key of t-md", `select ref_key from artifacts where slug = 't-md'`)

	rows := func(t *testing.T, who model.Actor, query Query) []string {
		t.Helper()
		edges, err := Edges(ctx, database.Pool, who, query)
		if err != nil {
			t.Fatalf("read %+v as %s: %v", query, who.ID, err)
		}
		listed := []string{}
		for _, edge := range edges {
			row := fmt.Sprintf("%s %s %s @%s", edge.Kind, edge.Node.Kind, edge.Node.ID, edge.CreatedAt.Sub(writerEpoch))
			if edge.Kind == graphstore.TuplePartOf {
				// A block's membership is dated by the clock of the write that stated it.
				row = fmt.Sprintf("%s %s %s", edge.Kind, edge.Node.Kind, edge.Node.ID)
			}
			if edge.Block != nil {
				row += " at " + edge.Block.ID
			}
			listed = append(listed, row)
		}
		slices.Sort(listed)
		return listed
	}
	in := func(kind, id string) Query {
		return Query{Direction: "in", Kind: kind, ID: id, ExcludeKinds: []string{"part_of"}}
	}
	runIn := func(run string) Query { return Query{Direction: "in", Kind: graphstore.KindInteraction, ID: run} }
	for _, read := range []struct {
		name    string
		query   Query
		bob     []string
		insider model.Actor
	}{
		{"a readable link beside a private document that holds its address", in("issue", "WPUB-11"),
			[]string{"mentions block WPUB-1/c1-md#b1 @2m0s"}, writerInsider},
		{"a private document's link from the address of a readable document's block", in("issue", "WPUB-12"),
			[]string{}, writerInsider},
		{"a readable live link at an address whose newest tuple a private document's retraction is", in("issue", "WPUB-13"),
			[]string{"mentions block WPUB-5/c3-md#b1 @6m0s"}, writerInsider},
		{"a readable link into a document's block beside a private document that holds its address", in("artifact", target),
			[]string{"mentions block WPUB-9/c4-md#b1 @12m0s at WPUB-8/t-md#b1"}, writerInsider},
		{"the links out of a readable block's address that a private document wrote", Query{Direction: "out", Kind: BlockNodeKind, ID: "WPUB-2/c2-md#b1"},
			[]string{}, writerInsider},
		{"a readable document's block beside a private document that holds its address", Query{Direction: "in", Kind: "artifact", ID: "WPUB-1/c1-md", Kinds: []string{"part_of"}},
			[]string{"part_of block WPUB-1/c1-md#b1"}, writerInsider},
		{"a run's change of a readable block beside a private document that holds its address", runIn(writerFirstRun),
			[]string{"changed_by_run block WPUB-10/c5-md#b1 @14m0s"}, writerRunInsider},
		{"a run's change of a private document's block at the address of a readable document's block", runIn(writerSecondRun),
			[]string{}, writerRunInsider},
		{"the runs that changed a private document's block, read out of a readable block's address", Query{Direction: "out", Kind: BlockNodeKind, ID: "WPUB-14/c6-md#b1", Kinds: []string{graphstore.TupleChangedByRun}},
			[]string{}, writerRunInsider},
		{"a private document's link in a row that names no node, from the address of a readable document's block", in("issue", "WPUB-18"),
			[]string{}, writerInsider},
	} {
		t.Run(read.name, func(t *testing.T) {
			if got := rows(t, writerOutsider, read.query); !slices.Equal(got, read.bob) {
				t.Errorf("bob reads %v, want %v, as on the data without WPRIV's documents", got, read.bob)
			}
			everyRow := model.Actor{Kind: read.insider.Kind, ID: read.insider.ID, Viewer: model.ServerViewer}
			if got, want := rows(t, read.insider, read.query), rows(t, everyRow, read.query); !slices.Equal(got, want) {
				t.Errorf("%s, who may read WPRIV, reads %v, want %v, the read of a viewer who sees every row", read.insider.ID, got, want)
			}
		})
	}
}

func scanFixtureOnPool(t *testing.T, pool *store.Pool, what, statement string, args ...any) string {
	t.Helper()
	var value string
	if err := pool.QueryRow(context.Background(), statement, args...).Scan(&value); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return value
}
