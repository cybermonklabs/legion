package refs

import (
	"context"
	"fmt"
	"math/rand/v2"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// mainClosureQuery is main's closure statement at commit d36289cb84b1, the eight-hop walk the
// references read ran there, held here letter for letter as the oracle of the comparisons below.
// Every fragment it was built from (documentOfTarget, documentBlockHeld, documentTarget, and the
// from and the where of its read of an ask's current parts) is written out, so it names no
// identifier of the package: a statement built from those would move with them, and the two
// sides would agree however the reach of the read changed.
const mainClosureQuery = `
		with recursive closure as (
			select case when r.to_kind = 'block' then split_part(r.to_id, '#', 1) else r.to_id end as ref_key, 1 as depth, r.from_kind as via_kind, r.from_id as via_id
			from refs r
			left join lateral (
				select 1 as held from document_blocks d
				where r.to_kind = 'block' and d.node_id = r.to_id
				limit 1
			) block_target on true
			where (r.to_kind in ('artifact', 'block') and (r.to_kind = 'artifact' or block_target.held is not null)) and (
				  (r.from_kind = 'ask'      and r.from_id in (select id::text from asks      where issue_key = $1))
				or (r.from_kind = 'comment'  and r.from_id in (select id::text from comments  where issue_key = $1))
				or (r.from_kind = 'message'  and r.from_id in (select id::text from messages  where issue_key = $1))
				or (r.from_kind = 'artifact' and r.from_id in (select id::text from artifacts where issue_key = $1))
			)
			union
			select case when r.to_kind = 'block' then split_part(r.to_id, '#', 1) else r.to_id end, 1, 'ask', r.ask_id::text
		from ask_block_refs r
		join ask_blocks b on b.ask_id = r.ask_id and b.block_id = r.block_id
			left join lateral (
				select 1 as held from document_blocks d
				where r.to_kind = 'block' and d.node_id = r.to_id
				limit 1
			) block_target on true
		where b.position is not null
			  and r.ask_id in (select id from asks where issue_key = $1)
			  and (r.to_kind in ('artifact', 'block') and (r.to_kind = 'artifact' or block_target.held is not null))
			union
			select case when r.to_kind = 'block' then split_part(r.to_id, '#', 1) else r.to_id end, c.depth + 1, 'artifact', a.id::text
			from closure c
			join artifacts a on a.ref_key = c.ref_key
			join refs r on r.from_kind = 'artifact' and r.from_id = a.id::text
			left join lateral (
				select 1 as held from document_blocks d
				where r.to_kind = 'block' and d.node_id = r.to_id
				limit 1
			) block_target on true
			where c.depth < 9 and (r.to_kind in ('artifact', 'block') and (r.to_kind = 'artifact' or block_target.held is not null))
		)
		select distinct on (c.ref_key) c.ref_key, c.depth, c.via_kind, c.via_id
		from closure c
		join artifacts a on a.ref_key = c.ref_key
		where a.issue_key is distinct from $1
		order by c.ref_key, c.depth, c.via_kind, c.via_id
	`

// mainDepthOneQuery is mainClosureQuery cut to its rows of depth 1, the only rows the comparisons
// of the one-hop read take from it (mainsDepthOneMembers). Its one change is the bound of the
// recursive term, `c.depth < 9` written `c.depth < 1`, and it fails t unless mainClosureQuery
// holds that bound exactly once.
//
// Its rows are main's rows of depth 1, row for row, by the statement's own shape. Both terms of
// closure before its recursive one, the read of refs and the read of an ask's current parts,
// answer depth 1, and the recursive term answers c.depth + 1 for a row c of closure, 2 or more:
// so closure's rows of depth 1 are those two terms' rows whatever bound the recursive term has,
// and under `c.depth < 1` the recursive term reads none of them and closure holds them alone. The
// final select keeps one row for each ref_key, its first by depth, via_kind and via_id: a ref_key
// with a row of depth 1 keeps its least row of depth 1 under either bound, and one with none
// keeps a row of depth 2 or more under main's bound, which the comparisons drop, and no row under
// the cut. The join to artifacts and the test of issue_key read each row alone, so they keep the
// same rows under both. TestTheClosureAnswersWhatMainsStatementDid and the random graphs' case
// hold the two statements to the same rows of depth 1 on data where main's walk answers rows past
// depth 1 (requireTheCutAgrees).
//
// The cut is what makes the comparisons cheap: main's walk follows each document to its ninth
// hop.
func mainDepthOneQuery(t testing.TB) string {
	t.Helper()
	const bound, cut = "c.depth < 9", "c.depth < 1"
	if held := strings.Count(mainClosureQuery, bound); held != 1 {
		t.Fatalf("mainClosureQuery holds %q %d times; its cut to depth 1 replaces exactly one", bound, held)
	}
	return strings.Replace(mainClosureQuery, bound, cut, 1)
}

// closureRow is one row of the closure statement, before Closure reduces it to a Member.
type closureRow struct {
	refKey  string
	depth   int
	viaKind string
	viaID   string
}

// closureFixture is the data both tests below read: an issue whose comment cites a document and
// two document blocks, one of which no current version holds, and a chain of documents ten deep,
// which main's walk follows to its ninth hop and the one-hop read to its first document alone.
type closureFixture struct {
	database *store.Store
	// heldBlockDocument is the ref_key of the document whose block a current version holds,
	// droppedBlock the ref_key of the document whose cited block none holds, and comment the id
	// of the issue's comment that cites both.
	heldBlockDocument string
	droppedBlock      string
	comment           string
}

// newClosureFixture writes the fixture and commits it, so that the plan test can read the
// statement's plan on a connection of its own.
func newClosureFixture(t *testing.T) closureFixture {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the closure fixture: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")

	// A chain of ten documents: the comment reaches the first, and each cites the next, so main's
	// walk reaches the ninth at depth nine, the last its bound reaches, where the one-hop read
	// reaches the first alone.
	ids := make(map[string]string)
	refs := make(map[string]string)
	for index := 1; index <= 10; index++ {
		slug := "d" + strconv.Itoa(index)
		ids[slug], refs[slug] = createReferenceArtifact(t, tx, "", "CORE", slug)
	}
	for index := 1; index < 10; index++ {
		insertReference(t, tx, "artifact", ids["d"+strconv.Itoa(index)], "artifact", refs["d"+strconv.Itoa(index+1)])
	}

	// Two block targets of the same shape, one held by a current version of its document and
	// one not: the held one reaches its document and the dropped one reaches nothing, which is
	// the answer the document_blocks probe decides.
	held, heldRef := createReferenceArtifact(t, tx, "", "CORE", "held-md")
	_, droppedRef := createReferenceArtifact(t, tx, "", "CORE", "dropped-md")
	insertDocumentBlock(t, tx, held, "b1", heldRef+"#b1")
	comment := createReferenceComment(t, tx, "CORE-1")
	insertReference(t, tx, "comment", comment, "artifact", refs["d1"])
	insertReference(t, tx, "comment", comment, "block", heldRef+"#b1")
	insertReference(t, tx, "comment", comment, "block", droppedRef+"#b1")
	// The recursive term meets a block target too: the first document cites a block of the
	// held document, and a block of the dropped one.
	insertReference(t, tx, "artifact", ids["d1"], "block", heldRef+"#b1")
	insertReference(t, tx, "artifact", ids["d1"], "block", droppedRef+"#b1")
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the closure fixture: %v", err)
	}
	return closureFixture{database: database, heldBlockDocument: heldRef, droppedBlock: droppedRef, comment: comment}
}

func insertDocumentBlock(t *testing.T, tx pgx.Tx, artifactID, blockID, nodeID string) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1::uuid, $2, $3, 'paragraph', 'sha', 'excerpt', 1, now())
	`, artifactID, blockID, nodeID); err != nil {
		t.Fatalf("index block %q: %v", nodeID, err)
	}
}

// closureStatementRows runs statement with args and answers its rows in the order it gave them.
func closureStatementRows(t *testing.T, database *store.Store, statement string, args ...any) []closureRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), statement, args...)
	if err != nil {
		t.Fatalf("run the closure statement: %v", err)
	}
	defer rows.Close()
	var got []closureRow
	for rows.Next() {
		var row closureRow
		if err := rows.Scan(&row.refKey, &row.depth, &row.viaKind, &row.viaID); err != nil {
			t.Fatalf("scan a closure row: %v", err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the closure rows: %v", err)
	}
	return got
}

// documentMember is the member the references read answers for the document stored at refKey,
// read through q, reached at depth 1 through via: kind artifact at the document's own address
// (ArtifactRef).
func documentMember(t *testing.T, q store.Queryer, refKey string, via model.ReferenceVia) Member {
	t.Helper()
	var issue, session *string
	var project, slug, kind string
	var primary bool
	if err := q.QueryRow(context.Background(), `
		select issue_key, coalesce(project_key, ''), session_id, slug, kind, is_primary from artifacts where ref_key = $1
	`, refKey).Scan(&issue, &project, &session, &slug, &kind, &primary); err != nil {
		t.Fatalf("read the document at %s: %v", refKey, err)
	}
	return Member{Kind: graphstore.KindArtifact, Address: ArtifactRef(issue, project, session, slug, kind, primary),
		RefKey: refKey, Depth: 1, Via: via}
}

// Closure's members are main's rows of depth 1 over the same data, each at depth 1 with main's
// via: a block its document still holds reaches that document, one no version holds reaches
// nothing, and the documents of the chain past its first, which main's walk answered at depths
// two to nine, are no member. No document of this data moved, so each member is the document of
// kind artifact at its own address. It reads as somebody who proves no author, and no node of
// this data is reserved for one, so the predicates it binds leave every row main answered. Main's
// rows here are its whole walk's, and the cut the other comparisons read (mainDepthOneQuery)
// answers the same rows of depth 1 over the chain's rows past depth 1 (requireTheCutAgrees).
func TestTheClosureAnswersWhatMainsStatementDid(t *testing.T) {
	t.Parallel()
	fixture := newClosureFixture(t)
	wantMembers := requireTheCutAgrees(t, fixture.database, "CORE-1")
	references, err := Closure(context.Background(), fixture.database.Pool, model.Actor{}, *model.ServerViewer, "CORE-1", text.Origins{})
	if err != nil {
		t.Fatalf("read the closure: %v", err)
	}
	members := references.Members
	if !reflect.DeepEqual(members, wantMembers) {
		t.Fatalf("Closure = %#v; want main's rows of depth 1 %#v", members, wantMembers)
	}
	for _, member := range members {
		if member.RefKey == fixture.droppedBlock {
			t.Errorf("the closure holds %s, whose only citation names a block no current version holds", fixture.droppedBlock)
		}
	}
}

func TestClosureWithoutProjectAccessOmitsReferencedIssues(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	createReferenceProject(t, tx, "VAULT")
	createReferenceIssue(t, tx, "VAULT-1", "VAULT")
	spec, _ := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
	insertReference(t, tx, "artifact", spec, "issue", "VAULT-1")
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	read := func(viewer model.Viewer) References {
		t.Helper()
		answer, err := Closure(ctx, database.Pool, model.Actor{}, viewer, "CORE-1", text.Origins{})
		if err != nil {
			t.Fatal(err)
		}
		return answer
	}
	if got := read(model.Viewer{Sees: []string{"CORE", "VAULT"}}); len(got.Links) != 1 || got.Links[0].Node.ID != "VAULT-1" {
		t.Fatalf("the visible control did not read VAULT-1: %+v", got.Links)
	}
	if got := read(model.Viewer{}); len(got.Links) != 0 {
		t.Errorf("a caller without project access saw %+v", got.Links)
	}
}

// A link whose source is a block of the issue's own content leaves that block out of the issue's
// LinkedFrom, and the block's document with it, as every own node is left out. No writer stores
// such a source today: every source the writers store is a document, an item or another node. The
// in statement's anti-join reads only the own targets that are no block, and its test of a row of
// a block kind against every own target is what leaves the block out (linksInQuery). Here a block
// of the issue's spec links into the issue and into the spec, its own document, through refs, and
// a document outside the issue links into the issue, which LinkedFrom lists, so the read is shown
// to read the links into the issue at all.
//
// Negative control: with the block-kind clause removed from the in statement's test, the anti-join
// over the targets that are no block left alone, LinkedFrom lists the spec's block, and the test
// fails naming it.
func TestTheReferencesReadLeavesOutALinkFromABlockOfTheIssuesOwnContent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fixture: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	spec, specRef := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
	block := specRef + "#b1"
	insertDocumentBlock(t, tx, spec, "b1", block)
	insertReference(t, tx, "block", block, "issue", "CORE-1")
	insertReference(t, tx, "block", block, "artifact", specRef)
	outside, _ := createReferenceArtifact(t, tx, "", "CORE", "outside")
	insertReference(t, tx, "artifact", outside, "issue", "CORE-1")
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the fixture: %v", err)
	}

	references, err := Closure(ctx, database.Pool, model.Actor{}, *model.ServerViewer, "CORE-1", text.Origins{})
	if err != nil {
		t.Fatalf("read the references of CORE-1: %v", err)
	}
	listed := false
	for _, link := range references.LinkedFrom {
		switch node := [2]string{link.Node.Kind, link.Node.ID}; node {
		case [2]string{"block", block}:
			t.Errorf("linked_from lists block %s, a block of the issue's own spec, through its links into the issue and into %s", block, specRef)
		case [2]string{"artifact", spec}:
			t.Errorf("linked_from lists the issue's own spec %s", specRef)
		case [2]string{"artifact", outside}:
			listed = true
		}
	}
	if !listed {
		t.Errorf("linked_from %v does not list the document outside the issue that links into it, so the read answers nothing of its links in", references.LinkedFrom)
	}
}

// A document of the issue whose own refs mention a target that one of its blocks links answers
// that target once through the block's link where it counts (listed and visible to the reader)
// and not at all through the document's own mention when the block's link is unlisted (a typed
// pointer whose target is not of an allowed type) or held by a block reserved for another author:
// heldByABlock's rule, which linksOutQuery makes by an anti-join against its block_links CTE.
// For the author of the reserved block, that block's link counts and answers the target once.
func TestTheReferencesReadOutStatementHidesMentionsHeldByABlock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fixture: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	doc, docRef := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
	for _, id := range []string{"b1", "b2", "b3"} {
		insertDocumentBlock(t, tx, doc, id, docRef+"#"+id)
	}
	// Three targets outside the issue: a requirement block the listed pointer serves, a paragraph
	// block an unlisted pointer (allowing requirements alone) points at, and a third document
	// mentioned from a block reserved for privateAuthor.
	targetListed, targetListedRef := createReferenceArtifact(t, tx, "", "CORE", "listed-md")
	insertDocumentBlock(t, tx, targetListed, "r1", targetListedRef+"#r1")
	if _, err := tx.Exec(ctx, `update document_blocks set type = 'requirement' where artifact_id = $1::uuid and block_id = 'r1'`, targetListed); err != nil {
		t.Fatalf("retype r1 to requirement: %v", err)
	}
	targetUnlisted, targetUnlistedRef := createReferenceArtifact(t, tx, "", "CORE", "unlisted-md")
	insertDocumentBlock(t, tx, targetUnlisted, "p1", targetUnlistedRef+"#p1")
	targetHidden, targetHiddenRef := createReferenceArtifact(t, tx, "", "CORE", "hidden-md")

	// The document's own refs mention all three targets.
	insertReference(t, tx, "artifact", doc, "block", targetListedRef+"#r1")
	insertReference(t, tx, "artifact", doc, "block", targetUnlistedRef+"#p1")
	insertReference(t, tx, "artifact", doc, "artifact", targetHiddenRef)

	// b1 holds a listed serves pointer to targetListed#r1; b2 holds an unlisted serves pointer
	// (to_types = '{requirement}') to targetUnlisted#p1 (type 'paragraph'); b3 is reserved for
	// privateAuthor and holds a mention of targetHidden.
	for _, row := range []struct {
		block, kind, toKind, toID string
		toTypes                   any
	}{
		{"b1", "serves", "block", targetListedRef + "#r1", "{requirement}"},
		{"b2", "serves", "block", targetUnlistedRef + "#p1", "{requirement}"},
		{"b3", "mentions", "artifact", targetHiddenRef, nil},
	} {
		if _, err := tx.Exec(ctx, `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, to_types)
			values ($1::uuid, $2, $3, $4, $5, $6, 1, $7)
		`, doc, row.block, docRef+"#"+row.block, row.toKind, row.toID, row.kind, row.toTypes); err != nil {
			t.Fatalf("insert block_refs for %s: %v", row.block, err)
		}
	}
	reserveForAuthor(t, tx, "block", docRef+"#b3")
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the fixture: %v", err)
	}

	via := model.ReferenceVia{Kind: "artifact", ID: doc}
	summarize := func(links []model.ReferenceLink) []string {
		out := make([]string, 0, len(links))
		for _, link := range links {
			out = append(out, relatedSummary(link.Node.Kind, link.Node.ID, link.Name, link.Kinds, link.Via))
		}
		slices.Sort(out)
		return out
	}

	other, err := Closure(ctx, database.Pool, privateReader, *model.ServerViewer, "CORE-1", text.Origins{})
	if err != nil {
		t.Fatalf("read the references of CORE-1 as another person: %v", err)
	}
	wantOther := []string{
		relatedSummary("artifact", targetListed, "listed-md", []string{"serves"}, via),
	}
	if got := summarize(other.Links); !slices.Equal(got, wantOther) {
		t.Errorf("another person's links = %v; want %v (listed pointer alone, with neither the unlisted pointer nor the reserved block's target falling back to mentions)", got, wantOther)
	}

	author, err := Closure(ctx, database.Pool, privateAuthor, *model.ServerViewer, "CORE-1", text.Origins{})
	if err != nil {
		t.Fatalf("read the references of CORE-1 as the block's author: %v", err)
	}
	wantAuthor := []string{
		relatedSummary("artifact", targetListed, "listed-md", []string{"serves"}, via),
		relatedSummary("artifact", targetHidden, "hidden-md", []string{"mentions"}, via),
	}
	slices.Sort(wantAuthor)
	if got := summarize(author.Links); !slices.Equal(got, wantAuthor) {
		t.Errorf("the block's author's links = %v; want %v (listed pointer and reserved block's mention, without the unlisted pointer)", got, wantAuthor)
	}
}

// The out statement of the read, the one statement of it that reduces a link to a document's
// block to its document, reaches document_blocks through document_blocks_node_id, the hash index
// on exactly the column it probes, and never reads that table whole. An `exists` probe written in
// the predicate may be planned as a hashed subplan instead, which reads all of document_blocks to
// build its hash and cannot use that index at all; the lateral join is what keeps the probe a
// keyed one. Every read of refs is keyed too.
func TestTheClosureProbesDocumentBlocksThroughItsNodeIndex(t *testing.T) {
	t.Parallel()
	fixture := newClosureFixture(t)
	ctx := context.Background()
	tx, err := fixture.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plan's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	// A fixture this small is read fastest whole, so sequential scans are off: what is left is
	// the index each read is written for, and a read no index serves still shows as a scan
	// carrying no index condition.
	if _, err := tx.Exec(ctx, "set local enable_seqscan = off"); err != nil {
		t.Fatalf("set local enable_seqscan = off: %v", err)
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+linksOutQuery(), closureArgs("CORE-1", model.Actor{})...).Scan(&raw); err != nil {
		t.Fatalf("explain the out statement: %v", err)
	}
	plan := explaintest.OnePlan(t, raw)

	if explaintest.SeqScansRelation(t, plan, "document_blocks") {
		t.Errorf("the closure reads document_blocks whole:\n%s", plan)
	}
	explaintest.NewIndexKeys(fixture.database.Pool).RequireIndexKeyed(t, plan,
		"document_blocks_node_id", "the closure", explaintest.CondRequired)
	for _, scan := range explaintest.IndexScans(t, plan) {
		if scan.Relation == "refs" && scan.Cond == "" {
			t.Errorf("the closure reads %s with no index condition, so it reads every refs row:\n%s", scan, plan)
		}
	}
	if explaintest.SeqScansRelation(t, plan, "refs") {
		t.Errorf("the closure reads refs whole:\n%s", plan)
	}
}

// The out statement of the read (linksOutQuery) resolves a link to a block (documentBlockHeld):
// it probes document_blocks for the block, and follows the block's moves (moved_to_reach) where no
// row holds it. It does neither for a link whose target is no block. Over the one-hop fixture
// (newOneHopFixture), whose issue's own content links to 25 documents, an issue of another
// project, an ask, the issue itself and its spec, and to two blocks, the plan of the statement
// Closure sends, read by EXPLAIN (ANALYZE, BUFFERS) under each plan-cache mode
// (explaintest.PlanCacheModes), runs each scan of document_blocks through document_blocks_node_id
// and each Function Scan of moved_to_reach at most as many times as the issue's content holds
// links to blocks. That count is 4 for the two blocks: each is linked once in block_refs and once
// by the mention its document's own refs row holds, which the statement drops by its anti-join
// against block_links, so it is an upper bound. The count is of loops, not of time, so it holds
// on any machine.
//
// The read once ran both for every link. The planner pulled documentBlockHeld's lateral up into
// the left join, so the lateral's own test of to_kind became the join's Join Filter, which runs
// after the probe and the call. On production's database (PostgreSQL 18.7), under the generic
// plan, for the issue with the most 503s, the statement read 20,342 links and called
// moved_to_reach 20,170 times; the Join Filter then kept 217 of the 20,342 rows. That was 549 ms
// of the statement's 746 ms, and 862 ms of 1,136 ms for the next issue. With the in statement and
// the node loaders, the two reads took 1.76 s and 2.18 s of database time before their round
// trips, close to and past the route's 2 s bound (referencesClosureBound).
//
// Negative control: the statement with the `offset 0` taken out of documentBlockHeld
// (documentBlockHeldBefore), under each mode, fails the check: each scan of
// document_blocks_node_id and the Function Scan of moved_to_reach run once for each link the
// statement reads.
func TestTheOutStatementResolvesOnlyALinkToABlockAsABlock(t *testing.T) {
	t.Parallel()
	fixture := newOneHopFixture(t)
	ctx := context.Background()
	recorder := &statementRecorder{Queryer: fixture.database.Pool}
	if _, err := Closure(ctx, recorder, model.Actor{}, *model.ServerViewer, fixture.issue, text.Origins{}); err != nil {
		t.Fatalf("read the references of %s: %v", fixture.issue, err)
	}
	if len(recorder.statements) < 1 || recorder.statements[0].sql != ClosureTag+linksOutQuery() {
		t.Fatalf("Closure sent %d statements, and not the out statement first", len(recorder.statements))
	}
	out := explaintest.Statement{SQL: recorder.statements[0].sql, Args: recorder.statements[0].args}
	// The links the issue's own content holds, and those of them to a block, counted by keyed reads
	// of the three tables the out statement reads them from; the statement reads each at most once.
	var links, blockLinks float64
	if err := fixture.database.Pool.QueryRow(ctx, `
		with sources (kind, id) as (
			select 'artifact', a.id::text from artifacts a where a.issue_key = $1
			union all select 'comment', x.id::text from comments x where x.issue_key = $1
			union all select 'message', x.id::text from messages x where x.issue_key = $1
			union all select 'ask', x.id::text from asks x where x.issue_key = $1
		), held (to_kind) as (
			select r.to_kind from sources s join refs r on r.from_kind = s.kind and r.from_id = s.id
			union all select r.to_kind from artifacts a join block_refs r on r.artifact_id = a.id where a.issue_key = $1
			union all select r.to_kind from asks x join ask_block_refs r on r.ask_id = x.id where x.issue_key = $1
		)
		select count(*), count(*) filter (where to_kind = 'block') from held`, fixture.issue).Scan(&links, &blockLinks); err != nil {
		t.Fatalf("count the links of %s's own content: %v", fixture.issue, err)
	}
	// A count the fixture cannot fail is no check: the links to no block must outnumber the bound.
	if blockLinks == 0 || links < blockLinks+10 {
		t.Fatalf("%s's own content holds %.0f links, %.0f of them to blocks; the test needs links to blocks and ten more to other nodes", fixture.issue, links, blockLinks)
	}
	// check holds the plan of the out statement to probing and following links to blocks alone.
	check := func(tb testing.TB, mode string, nodes []explaintest.Node) {
		tb.Helper()
		var probes, calls int
		var faults, ran []string
		for _, node := range nodes {
			resolves := node.Relation == "document_blocks" && node.Index == "document_blocks_node_id"
			follows := node.Type == "Function Scan" && node.FunctionName == "moved_to_reach"
			if !resolves && !follows {
				continue
			}
			if resolves {
				probes++
			} else {
				calls++
			}
			described := fmt.Sprintf("%s ran %.0f times", node, node.Loops)
			ran = append(ran, described)
			if node.Loops > blockLinks {
				faults = append(faults, "  "+described)
			}
		}
		t.Logf("under %s, over %.0f links, %.0f of them to blocks: %s", mode, links, blockLinks, strings.Join(ran, "; "))
		// The plan must hold both reads, or a renamed function or index would pass unread.
		if probes == 0 || calls == 0 {
			tb.Errorf("under %s, the out statement's plan holds %d scans of document_blocks_node_id and %d calls of moved_to_reach; want both", mode, probes, calls)
		}
		if len(faults) > 0 {
			tb.Errorf("under %s, the out statement resolves links to no block as blocks: %s's content holds %.0f links, %.0f of them to blocks, and\n%s",
				mode, fixture.issue, links, blockLinks, strings.Join(faults, "\n"))
		}
	}
	control := explaintest.Statement{SQL: explaintest.Spliced(t, out.SQL, documentBlockHeldBefore), Args: out.Args}
	for _, mode := range explaintest.PlanCacheModes {
		check(t, mode, explaintest.Nodes(t, explaintest.ExplainBuffered(t, ctx, fixture.database.Pool, out, mode, "json")))
		plan := explaintest.ExplainBuffered(t, ctx, fixture.database.Pool, control, mode, "json")
		explaintest.RequireControlFails(t, "the out statement without documentBlockHeld's offset 0 under "+mode, "the control",
			"a probe of every link from a probe of links to blocks", plan, func(tb testing.TB) { check(tb, mode, explaintest.Nodes(t, plan)) })
	}
}

// documentBlockHeldBefore is documentBlockHeld's lateral as it stood before its `offset 0`, put
// back into the out statement the read sends now: the lateral the planner pulls up into the left
// join.
var documentBlockHeldBefore = explaintest.Part{
	Name: "documentBlockHeld's lateral without offset 0", Opens: "where r.to_kind = 'block'\n\t\t\t\toffset 0",
	Closes: "\n\t\t\t) block_target on true", Text: "where r.to_kind = 'block'",
}

// The in statement of the read (linksInQuery) reads the current blocks of the issue's own
// comments, messages and asks, which it counts among the issue's own targets, item by item, under
// each plan-cache mode (explaintest.PlanCacheModes): each read of comment_blocks, message_blocks
// and ask_blocks in its plan is an index scan or a bitmap heap scan keyed by the item's column
// (comment_id, message_id, ask_id), and none is a Seq Scan. Over an issue of 2,000 comments of
// three blocks, 300 messages of two and 300 asks of three parts, among ten times as many items of
// other issues (seedOwnItemBlocks), the statement Closure sends is read by EXPLAIN (ANALYZE,
// BUFFERS).
//
// For an issue whose items are a small share of each table, as every issue's are, a read item by
// item is the cheaper one, but the planner does not always see it. On production's database
// (PostgreSQL 18.7), under a custom plan, for the issue with the most 503s, it estimated the
// issue's comments at 2,810 (they are 2,473) and their current blocks at 119,139, 42 each (they
// hold 7,158, 2.89 each). So it read all 3.8 million rows of comment_blocks by a Seq Scan for a
// Hash Join: 967 ms of the in statement's 1,971 ms, against 15 ms item by item under the generic
// plan. pgx prepares each statement on its connection, and Postgres plans the first five runs of
// a prepared statement custom, so every new pooled connection's first reads of a large issue
// passed the route's 2 s bound (referencesClosureBound).
//
// Negative control: the statement with each item kind's lateral put back to the plain join it
// replaced (ownItemBlocksJoinBefore), under each mode over this fixture, fails the check: it reads
// comment_blocks, message_blocks and ask_blocks each by a Seq Scan under a Hash Join.
func TestTheInStatementReadsTheBlocksOfEachOwnItemByItsItem(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	issue := seedOwnItemBlocks(t, database.Pool)
	recorder := &statementRecorder{Queryer: database.Pool}
	if _, err := Closure(ctx, recorder, model.Actor{}, *model.ServerViewer, issue, text.Origins{}); err != nil {
		t.Fatalf("read the references of %s: %v", issue, err)
	}
	if len(recorder.statements) < 2 || recorder.statements[1].sql != ClosureTag+linksInQuery() {
		t.Fatalf("Closure sent %d statements, and not the in statement second", len(recorder.statements))
	}
	in := explaintest.Statement{SQL: recorder.statements[1].sql, Args: recorder.statements[1].args}
	itemColumns := map[string]string{}
	var before []explaintest.Part
	for _, item := range itemKinds {
		tables, err := item.tables()
		if err != nil {
			t.Fatal(err)
		}
		itemColumns[tables.blocks] = tables.item
		before = append(before, ownItemBlocksJoinBefore(item, tables))
	}
	// check holds every read of an item block table in the plan to a read keyed by the item.
	check := func(tb testing.TB, mode string, nodes []explaintest.Node) {
		tb.Helper()
		read := map[string]int{}
		var faults []string
		for _, node := range nodes {
			column, held := itemColumns[node.Relation]
			if !held {
				continue
			}
			read[node.Relation]++
			keyed := column + " = "
			switch {
			case node.Type == "Index Scan" || node.Type == "Index Only Scan":
				if strings.Contains(node.IndexCond, keyed) {
					continue
				}
			case node.Type == "Bitmap Heap Scan":
				if strings.Contains(node.RecheckCond, keyed) {
					continue
				}
			}
			faults = append(faults, fmt.Sprintf("  %s, %.0f loops of %.0f rows, Index Cond `%s`, Recheck Cond `%s`",
				node.String(), node.Loops, node.Rows, node.IndexCond, node.RecheckCond))
		}
		t.Logf("under %s, the in statement reads the item block tables %v times", mode, read)
		for table := range itemColumns {
			if read[table] == 0 {
				tb.Errorf("under %s, the in statement reads nothing of %s, so the test reads none of its reads", mode, table)
			}
		}
		if len(faults) > 0 {
			tb.Errorf("under %s, the in statement reads the blocks of the issue's items otherwise than item by item:\n%s", mode, strings.Join(faults, "\n"))
		}
	}
	control := explaintest.Statement{SQL: explaintest.Spliced(t, in.SQL, before...), Args: in.Args}
	for _, mode := range explaintest.PlanCacheModes {
		check(t, mode, explaintest.Nodes(t, explaintest.ExplainBuffered(t, ctx, database.Pool, in, mode, "json")))
		plan := explaintest.ExplainBuffered(t, ctx, database.Pool, control, mode, "json")
		explaintest.RequireControlFails(t, "the in statement with each item's blocks joined plainly under "+mode, "the control",
			"a read item by item from a read of the whole table", plan, func(tb testing.TB) { check(tb, mode, explaintest.Nodes(t, plan)) })
	}
}

// ownItemBlocksJoinBefore is the arm of linksInQuery's targets that reads the current blocks of
// each own item of kind, as it stood before its lateral, put back into the in statement the read
// sends now: the item's blocks table joined plainly, which the planner may read whole.
func ownItemBlocksJoinBefore(kind ItemKind, tables itemTables) explaintest.Part {
	return explaintest.Part{
		Name:   "the plain join of each own " + string(kind) + "'s blocks",
		Opens:  "cross join lateral (\n\t\t\t\tselect b.node_id from " + tables.blocks + " b",
		Closes: unhiddenKind(kind.BlockKind(), `b.node_id`, closureSeen),
		Text:   "join " + tables.blocks + " b on b." + tables.item + " = o.id\n\t\t\twhere " + itemBlockCurrent + " and ",
	}
}

// seedOwnItemBlocks writes in bulk (loadFixture) the issue CORE-1 with 2,000 comments of three
// blocks, 300 messages of two blocks and 300 asks of three parts, and ten times as many of each
// in 100 issues of project OPS, and answers the issue's key: the issue holds one item in eleven of
// each table, where a large issue holds far fewer of production's.
func seedOwnItemBlocks(t *testing.T, pool *store.Pool) string {
	t.Helper()
	at := time.Date(2026, 12, 17, 15, 0, 0, 0, time.UTC)
	random := rand.New(rand.NewPCG(7284, 503))
	rows := map[string][][]any{}
	add := func(table string, values ...any) { rows[table] = append(rows[table], values) }
	add("projects", "CORE", "CORE project", "alice")
	add("projects", "OPS", "OPS project", "alice")
	add("issues", "CORE-1", "CORE", 1, "The issue", edgesFixtureActor, "CORE00000001", nil)
	for number := 1; number <= 100; number++ {
		add("issues", "OPS-"+strconv.Itoa(number), "OPS", number, "Other issue "+strconv.Itoa(number), edgesFixtureActor, fmt.Sprintf("OPS%08d", number), nil)
	}
	items := []struct {
		kind         ItemKind
		count, parts int
	}{{ItemComment, 2000, 3}, {ItemMessage, 300, 2}, {ItemAsk, 300, 3}}
	for _, item := range items {
		itemTables, err := item.kind.tables()
		if err != nil {
			t.Fatal(err)
		}
		for index := range item.count * 11 {
			owner := "CORE-1"
			if index >= item.count {
				owner = "OPS-" + strconv.Itoa(index%100+1)
			}
			id := seededUUID(random).String()
			add(itemTables.items, id, owner, edgesFixtureActor, "Item "+strconv.Itoa(index))
			for position := range item.parts {
				part := "paragraph"
				if item.kind == ItemAsk {
					part = AskOptionPart
					if position == 0 {
						part = AskQuestionPart
					}
				}
				add(itemTables.blocks, fixtureItemBlockRow(item.kind, id, "b"+strconv.Itoa(position+1), position, part, "words", at)...)
			}
		}
	}
	var tables []copyTable
	for _, table := range oneHopTables {
		if _, written := rows[table.name]; written {
			tables = append(tables, table)
		}
	}
	loadFixture(t, pool, tables, rows)
	return "CORE-1"
}

// The in statement of the read (linksInQuery) reads the links into the blocks of the issue's own
// documents and items by a range of their node ids, one range for each document or item, through
// each link table's index of the links into blocks by node id in byte order (blockRangeIndexes,
// migrations 20261215080457 to 20261215080501), under each plan-cache mode
// (explaintest.PlanCacheModes). Over the one-hop fixture (newOneHopFixture), whose every link
// table holds oneHopMinimumRows rows or more and whose sources outside the issue link into the
// blocks of its documents, of its ask, of its comment and of its message, the statement Closure
// sends, explained as the planner plans it with no setting of its own
// (explaintest.ExplainBuffered), holds a range read of each of the five link tables: a scan of
// it whose conditions read the bounds of ranges, low and high. Every such scan is an index scan of
// that table's index whose Index Cond names to_kind, the index's first key column, and both bounds
// of to_id, `to_id >= <low>` and `to_id < <high>`. Each of the indexes keys to_id, its second
// column, in "C" (pg_index.indcollation), the one collation whose order makes the ids of a
// document's or an item's blocks a range, and an index serves a range only in its own column's
// collation, so the index read is the "C" range.
//
// Negative controls: with the range written in the database's collation, `r.to_id >= g.low and
// r.to_id < g.high`, each range read reads the table's index of targets with to_kind and both
// bounds in its Index Cond, refs refs_to and block_refs block_refs_to_source by an Index Scan and
// the three tables of items' block links ask_block_refs_to, comment_block_refs_to and
// message_block_refs_to by a Bitmap Heap Scan, under each mode, so the test fails naming each of
// the five reads and the index it reads. With the five indexes dropped after the read and before
// its plans are read, each range read reads the table's index of targets by a Bitmap Heap Scan by
// to_kind alone, with the bounds left in its Filter, under each mode, and the test fails naming
// each; with refs_to_block_range alone dropped, it fails naming the read of refs alone.
func TestTheInStatementReadsEachRangeOfBlockNodeIDsThroughItsIndex(t *testing.T) {
	t.Parallel()
	fixture := newOneHopFixture(t)
	ctx := context.Background()
	recorder := &statementRecorder{Queryer: fixture.database.Pool}
	if _, err := Closure(ctx, recorder, model.Actor{}, *model.ServerViewer, fixture.issue, text.Origins{}); err != nil {
		t.Fatalf("read the references of %s: %v", fixture.issue, err)
	}
	if len(recorder.statements) < 2 || recorder.statements[1].sql != ClosureTag+linksInQuery() {
		t.Fatalf("Closure sent %d statements, and not the in statement second", len(recorder.statements))
	}
	in := explaintest.Statement{SQL: recorder.statements[1].sql, Args: recorder.statements[1].args}
	keys := explaintest.NewIndexKeys(fixture.database.Pool)
	for _, table := range linkTables {
		var key, collation string
		if err := fixture.database.Pool.QueryRow(ctx, `
			select pg_get_indexdef(c.oid, 2, true), coalesce((select l.collname from pg_collation l where l.oid = i.indcollation[1]), '')
			from pg_index i join pg_class c on c.oid = i.indexrelid where c.relname = $1`,
			blockRangeIndexes[table]).Scan(&key, &collation); err != nil {
			t.Fatalf("read the second key column of %s: %v", blockRangeIndexes[table], err)
		}
		if key != "to_id" || collation != "C" {
			t.Errorf("%s keys %s in collation %q as its second column, not to_id in \"C\"", blockRangeIndexes[table], key, collation)
		}
	}
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainBuffered(t, ctx, fixture.database.Pool, in, mode, "json")
		read := map[string]int{}
		var astray []string
		nodes := explaintest.Nodes(t, plan)
		children := explaintest.Children(nodes)
		for at, node := range nodes {
			if !slices.Contains(linkTables, node.Relation) ||
				!rangeLow.MatchString(node.IndexCond+" "+node.Filter+" "+node.RecheckCond) {
				continue
			}
			read[node.Relation]++
			// A bitmap heap scan reads its index through the Bitmap Index Scan directly under it;
			// a BitmapOr or a BitmapAnd there reads more than one index, which no range needs.
			name, index, cond := node.String(), node.Index, node.IndexCond
			for _, child := range children[at] {
				if node.Type == "Bitmap Heap Scan" && nodes[child].Type == "Bitmap Index Scan" {
					name, index, cond = name+" through "+nodes[child].String(), nodes[child].Index, nodes[child].IndexCond
				}
			}
			if index == blockRangeIndexes[node.Relation] && explaintest.CondNamesFirstKey(cond, keys.FirstKey(t, index)) &&
				rangeLow.MatchString(cond) && rangeHigh.MatchString(cond) {
				continue
			}
			astray = append(astray, fmt.Sprintf("  %s, Index Cond `%s`, Filter `%s`", name, cond, node.Filter))
		}
		t.Logf("under %s, the in statement reads a range of block node ids %v times of each link table", mode, read)
		for _, table := range linkTables {
			if read[table] == 0 {
				t.Errorf("under %s, the in statement reads no range of block node ids from %s", mode, table)
			}
		}
		if len(astray) > 0 {
			t.Errorf("under %s, the in statement reads a range of block node ids otherwise than by to_kind and the range through the table's index of the links into blocks:\n%s",
				mode, strings.Join(astray, "\n"))
		}
	}
}

// blockRangeIndexes is each link table's index of the links into blocks by to_kind and to_id in
// "C" (migrations 20261215080457 to 20261215080501), which the in statement reads each range of
// the node ids of a document's or an item's blocks through. rangeLow and rangeHigh match a
// condition on to_id at each bound of such a range, as a plan writes it: the statement reads the
// bounds from ranges, aliased g, which the plan names g, g_1 and on.
var (
	blockRangeIndexes = map[string]string{
		"refs":               "refs_to_block_range",
		"block_refs":         "block_refs_to_block_range",
		"ask_block_refs":     "ask_block_refs_to_block_range",
		"comment_block_refs": "comment_block_refs_to_block_range",
		"message_block_refs": "message_block_refs_to_block_range",
	}
	rangeLow  = regexp.MustCompile(`\bto_id\)?(?:::text)? >= g(?:_\d+)?\.low\b`)
	rangeHigh = regexp.MustCompile(`\bto_id\)?(?:::text)? < g(?:_\d+)?\.high\b`)
)

// head is the statement's first line of SQL after any leading comment, which names it in a log.
func (s recordedStatement) head() string {
	for line := range strings.Lines(s.sql) {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "/*") {
			return line
		}
	}
	return ""
}

// untimedAnalyze is the explain options the plans of TestTheReferencesReadReadsOnlyTheIssuesOwnLinks
// are read with: timing off leaves the rows and loops every count reads, and spares the clock
// reads of each row.
const untimedAnalyze = "analyze, timing off, format json"

// lineDiff says, of two sorted lists, how many lines each holds that the other does not, and the
// first few of each.
func lineDiff(got, want []string) string {
	var missing, unexpected []string
	for _, line := range want {
		if _, found := slices.BinarySearch(got, line); !found {
			missing = append(missing, line)
		}
	}
	for _, line := range got {
		if _, found := slices.BinarySearch(want, line); !found {
			unexpected = append(unexpected, line)
		}
	}
	first := func(lines []string) string {
		if len(lines) > 5 {
			return strings.Join(lines[:5], "; ") + "; …"
		}
		return strings.Join(lines, "; ")
	}
	return fmt.Sprintf("%d missing [%s], %d unexpected [%s]", len(missing), first(missing), len(unexpected), first(unexpected))
}

// memberLines is each member as "<ref_key> <kind> <address> depth <depth> via <kind> <id>",
// sorted.
func memberLines(members []Member) []string {
	lines := make([]string, len(members))
	for index, member := range members {
		lines[index] = fmt.Sprintf("%s %s %s depth %d via %s %s", member.RefKey, member.Kind, member.Address, member.Depth, member.Via.Kind, member.Via.ID)
	}
	slices.Sort(lines)
	return lines
}

// membersDiff says how members differ from want, which is by ref_key and every member of which is
// at depth 1, "" when they do not, with members by ref_key: a member beyond depth 1, and a member
// or a via want does not hold. wantName names want in what it says.
func membersDiff(members, want []Member, wantName string) (string, []Member) {
	got := slices.Clone(members)
	sort.Slice(got, func(left, right int) bool { return got[left].RefKey < got[right].RefKey })
	var problems []string
	if deeper := slices.DeleteFunc(slices.Clone(got), func(member Member) bool { return member.Depth == 1 }); len(deeper) > 0 {
		problems = append(problems, fmt.Sprintf("%d members beyond depth 1, the first %s at depth %d, where every member is at depth 1",
			len(deeper), deeper[0].RefKey, deeper[0].Depth))
	}
	if !reflect.DeepEqual(got, want) {
		problems = append(problems, fmt.Sprintf("%d members against the %d %s: %s",
			len(got), len(want), wantName, lineDiff(memberLines(got), memberLines(want))))
	}
	return strings.Join(problems, "; "), got
}

// The references read reads one hop in each direction, keyed by the issue and its own content,
// however large the graph beyond them. On a graph of the size and shape of a real issue's closure
// (newOneHopFixture), Closure answers: its links hold the 25 documents of the first layer, the
// other project's issue and its ask, each once with the kinds of its links and the lowest of its
// near ends as via, the parent's document by its pointer's kind alone; its linked_from holds each
// of the 400 sources outside the issue once, a block or a part as its document or item, with the
// lowest of its targets as via; neither lists the issue or its own content, and the members are
// the 25 documents, each at depth 1. It sends the out statement, the in statement, and at most one
// statement for each kind of node the two fields name.
//
// Each statement it sent is then explained, analyzed, under enable_seqscan off and under the
// default settings, and read for three counts (planCounts): the rows of the link tables it reads
// are at most R, the rows the fixture's link tables hold out of and into the issue's own content
// and the mentions a block holds (oneHopSizes), so a read of any link table not keyed to the
// issue's own sources or targets meets the outside graph and fails; the rows of every plan node
// are at most 20 times the issue's own content, its links out and in and the rows of both fields;
// and every table is read through an index by its first key column, artifacts by ref_key, id or
// the issue's key. Every table a statement reads holds oneHopMinimumRows or more, so the planner
// plans the default settings on tables of a real size.
//
// Closure's members are then held to main's rows of depth 1 over the same fixture (depthOneDiff),
// which hold each document of the first layer: main's statement reads no typed pointer, but the
// spec's text mentions the requirement block its check block points at, and main reaches that
// block's document through the mention.
//
// The control holds main's statement on the same fixture to reading ten times the rows of plan
// nodes the out statement reads, which shows the fixture is as hard as the real graph. Every count
// of every statement, and of main's, is printed.
//
// No verdict reads the clock: the read, each explain and main's walk run with no statement_timeout
// of their own, the test binary's -timeout ends one that hangs, and the times of the read and of
// main's walk are printed. The test runs beside the package's other tests, which share the
// Postgres server and the runner's cores with it. Bound by the route's 2 s, the read failed
// on test-arm64 leg 7 of CI run 49961551135: its in statement ended at the bound (SQLSTATE 57014),
// 4.1 s after the read began, while the same statements, explained a moment later on the same
// fixture, read 13,488.58 rows of plan nodes against count two's bound of 32,600. On a build pod's
// Postgres the read took 110 to 114 ms alone, and 176 to 595 ms with seven copies of this test
// beside it, its backend running or writing out buffers and never waiting on a lock. A count of
// rows does not move with the load on the machine. The route's 2 s budget is held by api's
// TestTheReferencesReadAnswersAnIssueLinkedIntoByTenThousandBlocks, which runs alone and reads the
// median of three of the route's reads.
func TestTheReferencesReadReadsOnlyTheIssuesOwnLinks(t *testing.T) {
	t.Parallel()
	fixture := newOneHopFixture(t)
	ctx := context.Background()
	sizes := fixture.sizes(t)
	bound := sizes.out + sizes.in + sizes.held
	scale := sizes.own + sizes.out + sizes.in + len(fixture.links) + len(fixture.linkedFrom)
	t.Logf("R = %d: %d rows out of the issue's own content, %d rows into it, %d mentions a block holds; "+
		"count two's bound is 20 × %d (%d own nodes, the rows out and in, and %d rows of links and linked_from)",
		bound, sizes.out, sizes.in, sizes.held, scale, sizes.own, len(fixture.links)+len(fixture.linkedFrom))

	tx, err := fixture.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read's transaction: %v", err)
	}
	recorder := &statementRecorder{Queryer: tx}
	read := time.Now()
	references, err := Closure(ctx, recorder, model.Actor{}, *model.ServerViewer, fixture.issue, text.Origins{})
	took := time.Since(read)
	_ = tx.Rollback(ctx)
	if err != nil {
		t.Errorf("Closure failed after %s: %v", took.Round(time.Millisecond), err)
	} else {
		t.Logf("Closure answered in %s", took.Round(time.Millisecond))
	}
	fixture.checkAnswer(t, references)

	statements := recorder.statements
	for index, statement := range statements {
		t.Logf("statement %d: %s", index+1, statement.head())
	}
	if len(statements) < 2 || len(statements)-2 > fixture.namedKinds {
		t.Errorf("Closure sent %d statements; want the out statement, the in statement and at most one statement for each of the %d kinds of node it names",
			len(statements), fixture.namedKinds)
	}
	for index := range min(2, len(statements)) {
		sent := 0
		for _, statement := range statements {
			if statement.sql == statements[index].sql {
				sent++
			}
		}
		if sent > 1 {
			t.Errorf("Closure sent statement %d (%s) %d times; want once", index+1, statements[index].head(), sent)
		}
	}

	keys := explaintest.NewIndexKeys(fixture.database.Pool)
	var readTables []string
	outNodeRows := -1.0
	for _, setting := range []struct {
		name string
		set  []string
	}{
		{"enable_seqscan off", []string{"set local enable_seqscan = off"}},
		{"the default settings", nil},
	} {
		var total planCounts
		for index, statement := range statements {
			plan, err := explainAnalyzedWith(t, fixture.database.Pool, untimedAnalyze, statement, setting.set...)
			if err != nil {
				t.Errorf("under %s, statement %d (%s) failed, so none of its counts is read: %v",
					setting.name, index+1, statement.head(), err)
				continue
			}
			counts := countPlan(t, keys, plan)
			t.Logf("under %s, statement %d: count one %.2f rows of the link tables, count two %.2f rows of plan nodes, count three %d unkeyed reads",
				setting.name, index+1, counts.linkRows, counts.nodeRows, len(counts.unkeyed))
			for _, unkeyed := range counts.unkeyed {
				t.Errorf("count three, under %s, statement %d: %s", setting.name, index+1, unkeyed)
			}
			if index == 0 && setting.set == nil {
				outNodeRows = counts.nodeRows
			}
			total.add(counts)
		}
		t.Logf("under %s, every statement: count one %.2f (R = %d, margin %.3f), count two %.2f (bound %d, margin %.3f)",
			setting.name, total.linkRows, bound, total.linkMargin, total.nodeRows, 20*scale, total.nodeMargin)
		if total.linkRows > float64(bound)+total.linkMargin {
			t.Errorf("count one, under %s: the statements read %.2f rows of the link tables; want at most R = %d, plus %.3f for the plans' rounding",
				setting.name, total.linkRows, bound, total.linkMargin)
		}
		if total.nodeRows > float64(20*scale)+total.nodeMargin {
			t.Errorf("count two, under %s: the statements' plan nodes read %.2f rows; want at most 20 × %d = %d, plus %.3f for the plans' rounding",
				setting.name, total.nodeRows, scale, 20*scale, total.nodeMargin)
		}
		for _, relation := range total.relations {
			if !slices.Contains(readTables, relation) {
				readTables = append(readTables, relation)
			}
		}
	}
	slices.Sort(readTables)
	for _, relation := range readTables {
		var held int
		if err := fixture.database.Pool.QueryRow(ctx, "select count(*) from "+pgx.Identifier{relation}.Sanitize()).Scan(&held); err != nil {
			t.Fatalf("count the rows of %s: %v", relation, err)
		}
		if held < oneHopMinimumRows {
			t.Errorf("the fixture's %s holds %d rows, which a recorded statement reads; every such table holds %d or more", relation, held, oneHopMinimumRows)
		}
	}

	// Closure's members, read again with no bound, against main's rows of depth 1.
	if diff, _ := depthOneDiff(t, fixture.database, fixture.issue, fixture.reached...); diff != "" {
		t.Error(diff)
	}

	// The control: main's whole walk, explained with no bound of its own, reads ten times the rows
	// of plan nodes the out statement reads.
	mainStatement := recordedStatement{sql: mainClosureQuery, args: []any{fixture.issue}}
	mainNodeRows := -1.0
	walked := time.Now()
	if plan, err := explainAnalyzedWith(t, fixture.database.Pool, untimedAnalyze, mainStatement); err != nil {
		t.Errorf("control: mainClosureQuery's counts are not read: its explain failed: %v", err)
	} else {
		counts := countPlan(t, keys, plan)
		mainNodeRows = counts.nodeRows
		t.Logf("mainClosureQuery, under the default settings and no bound (%s): count one %.2f rows of the link tables, count two %.2f rows of plan nodes, count three %d unkeyed reads",
			time.Since(walked).Round(time.Millisecond), counts.linkRows, counts.nodeRows, len(counts.unkeyed))
	}
	if mainNodeRows < 0 || outNodeRows < 0 || mainNodeRows < 10*outNodeRows {
		t.Errorf("control: main's statement's plan nodes read %.2f rows, not ten times the out statement's %.2f (-1: not read): the fixture is not as hard as the real graph",
			mainNodeRows, outNodeRows)
	} else {
		t.Logf("control: main's statement read %.2f rows of plan nodes, ten times or more the out statement's %.2f", mainNodeRows, outNodeRows)
	}
}

// mainsDepthOneMembers is main's rows of depth 1 for issueKey, as the members they make, by
// ref_key, read through mainDepthOneQuery, which answers no row of another depth.
func mainsDepthOneMembers(t *testing.T, database *store.Store, issueKey string) []Member {
	t.Helper()
	rows := closureStatementRows(t, database, mainDepthOneQuery(t), issueKey)
	for _, row := range rows {
		if row.depth != 1 {
			t.Fatalf("mainDepthOneQuery answered %+v for %s, a row of depth %d", row, issueKey, row.depth)
		}
	}
	return depthOneMembers(t, database, rows)
}

// depthOneMembers is the members rows of depth 1 make, by ref_key: no document a fixture
// compares on moved, so each is the document of kind artifact at its own address, read from
// database (documentMember).
func depthOneMembers(t *testing.T, database *store.Store, rows []closureRow) []Member {
	t.Helper()
	members := []Member{}
	for _, row := range rows {
		if row.depth == 1 {
			members = append(members, documentMember(t, database.Pool, row.refKey, model.ReferenceVia{Kind: row.viaKind, ID: row.viaID}))
		}
	}
	sort.Slice(members, func(left, right int) bool { return members[left].RefKey < members[right].RefKey })
	return members
}

// requireTheCutAgrees holds mainDepthOneQuery to the rows of depth 1 of main's whole walk
// (mainClosureQuery) for issueKey, on data where that walk answers a row of depth 1 and a row past
// it, so the cut has rows to keep and rows to leave out, and answers main's rows of depth 1 as the
// members they make, by ref_key.
func requireTheCutAgrees(t *testing.T, database *store.Store, issueKey string) []Member {
	t.Helper()
	walk := closureStatementRows(t, database, mainClosureQuery, issueKey)
	if !slices.ContainsFunc(walk, func(row closureRow) bool { return row.depth > 1 }) {
		t.Fatalf("main's walk answers no row past depth 1 for %s, so the cut has nothing to leave out; its rows: %+v", issueKey, walk)
	}
	want := depthOneMembers(t, database, walk)
	if len(want) == 0 {
		t.Fatalf("main's walk answers no row of depth 1 for %s, so the cut has nothing to keep; its rows: %+v", issueKey, walk)
	}
	if cut := mainsDepthOneMembers(t, database, issueKey); !reflect.DeepEqual(cut, want) {
		t.Fatalf("mainDepthOneQuery answers %+v for %s; main's walk answers %+v at depth 1", cut, issueKey, want)
	}
	return want
}

// depthOneDiff compares Closure's members of issueKey with main's rows of depth 1 over the same
// data, and says how they differ, "" when they do not, with Closure's members by ref_key. It first
// holds main to answering each document of reached at depth 1: a fixture that reaches nothing
// decides nothing, and fails the test.
func depthOneDiff(t *testing.T, database *store.Store, issueKey string, reached ...string) (string, []Member) {
	t.Helper()
	want := mainsDepthOneMembers(t, database, issueKey)
	for _, refKey := range reached {
		if !slices.ContainsFunc(want, func(member Member) bool { return member.RefKey == refKey }) {
			t.Fatalf("main's statement answers %s at no depth 1 for %s, so the fixture decides nothing; its rows of depth 1: %v", refKey, issueKey, want)
		}
	}
	references, err := Closure(context.Background(), database.Pool, model.Actor{}, *model.ServerViewer, issueKey, text.Origins{})
	if err != nil {
		t.Fatalf("read %s's references: %v", issueKey, err)
	}
	return membersDiff(references.Members, want, "rows of depth 1 of main's statement")
}

// memberOf is the member of members whose ref_key is refKey, if any.
func memberOf(members []Member, refKey string) (Member, bool) {
	index := slices.IndexFunc(members, func(member Member) bool { return member.RefKey == refKey })
	if index < 0 {
		return Member{}, false
	}
	return members[index], true
}

// insertItemWithID inserts an ask, a comment or a message of issueKey under the id given, so a
// fixture chooses the order its ids sort in.
func insertItemWithID(t *testing.T, tx pgx.Tx, kind ItemKind, id, issueKey string) {
	t.Helper()
	tables, err := kind.tables()
	if err != nil {
		t.Fatal(err)
	}
	column := "body"
	if kind == ItemAsk {
		column = "question"
	}
	if _, err := tx.Exec(context.Background(), `insert into `+tables.items+` (id, issue_key, author, `+column+`)
		values ($1::uuid, $2, '{"kind":"user","id":"alice"}', 'cites')`, id, issueKey); err != nil {
		t.Fatalf("insert %s %s: %v", kind, id, err)
	}
}

// The references read's members are the documents the issue's own content links to, each at
// depth 1, with the via main's statement answered for it at depth 1: on each fixture below, every
// member Closure answers is at depth 1, and its members and vias are main's rows of depth 1 over
// the same data. Each fixture holds a document the issue's content reaches, which main's statement
// is first checked to answer at depth 1, and each named fixture also holds a second hop, which a
// read past one hop answers. None of the fixtures below holds a typed pointer, which main's
// statement does not read. TestTheReferencesReadReadsOnlyTheIssuesOwnLinks holds the read to
// main's rows of depth 1 on the one-hop fixture, whose one typed pointer out of the issue's content
// has a plain mention of its block beside it in its document's text.
func TestTheReferencesReadAnswersMainsDepthOneMembers(t *testing.T) {
	t.Parallel()
	// Three comments cite one document, written in an order their ids do not sort in; a message,
	// an ask and a comment cite a second; a comment and a document of the issue, whose id sorts
	// last, a third. The via of each is the lowest of its kinds, then of its ids.
	t.Run("many vias at one depth", func(t *testing.T) {
		database := storetest.Open(t)
		ctx := context.Background()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the fixture: %v", err)
		}
		defer tx.Rollback(ctx)
		createReferenceProject(t, tx, "CORE")
		createReferenceIssue(t, tx, "CORE-1", "CORE")
		_, far := createReferenceArtifact(t, tx, "", "CORE", "far-md")
		byComments, byCommentsRef := createReferenceArtifact(t, tx, "", "CORE", "by-comments-md")
		byItems, byItemsRef := createReferenceArtifact(t, tx, "", "CORE", "by-items-md")
		byDocument, byDocumentRef := createReferenceArtifact(t, tx, "", "CORE", "by-document-md")
		for _, id := range []string{"ffffffff-0000-4000-8000-000000000001", "55555555-0000-4000-8000-000000000002", "aaaaaaaa-0000-4000-8000-000000000003"} {
			insertItemWithID(t, tx, ItemComment, id, "CORE-1")
			insertReference(t, tx, "comment", id, "artifact", byCommentsRef)
		}
		for _, cite := range []struct {
			kind ItemKind
			id   string
		}{
			{ItemMessage, "99999999-0000-4000-8000-000000000004"},
			{ItemAsk, "33333333-0000-4000-8000-000000000005"},
			{ItemComment, "11111111-0000-4000-8000-000000000006"},
		} {
			insertItemWithID(t, tx, cite.kind, cite.id, "CORE-1")
			insertReference(t, tx, string(cite.kind), cite.id, "artifact", byItemsRef)
		}
		insertItemWithID(t, tx, ItemComment, "00000000-0000-4000-8000-000000000007", "CORE-1")
		insertReference(t, tx, "comment", "00000000-0000-4000-8000-000000000007", "artifact", byDocumentRef)
		const spec = "eeeeeeee-0000-4000-8000-000000000008"
		if _, err := tx.Exec(ctx, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			values ($1::uuid, 'CORE-1', 'CORE', 'spec', 'spec', 'doc', '{"kind":"user","id":"alice"}')`, spec); err != nil {
			t.Fatalf("insert the issue's document: %v", err)
		}
		insertReference(t, tx, "artifact", spec, "artifact", byDocumentRef)
		for _, id := range []string{byComments, byItems, byDocument} {
			insertReference(t, tx, "artifact", id, "artifact", far)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the fixture: %v", err)
		}
		diff, got := depthOneDiff(t, database, "CORE-1", byCommentsRef, byItemsRef, byDocumentRef)
		if diff != "" {
			t.Error(diff)
		}
		for refKey, via := range map[string]model.ReferenceVia{
			byCommentsRef: {Kind: "comment", ID: "55555555-0000-4000-8000-000000000002"},
			byItemsRef:    {Kind: "ask", ID: "33333333-0000-4000-8000-000000000005"},
			byDocumentRef: {Kind: "artifact", ID: spec},
		} {
			if member, found := memberOf(got, refKey); !found || member.Via != via {
				t.Errorf("the member %s is %+v (found %t); want it via %s %s, the lowest of its near ends", refKey, member, found, via.Kind, via.ID)
			}
		}
	})

	// A comment cites a block its document's current version holds and a block no current version
	// holds: the first document is a member, the second is not.
	t.Run("a link to a block no current version holds", func(t *testing.T) {
		database := storetest.Open(t)
		ctx := context.Background()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the fixture: %v", err)
		}
		defer tx.Rollback(ctx)
		createReferenceProject(t, tx, "CORE")
		createReferenceIssue(t, tx, "CORE-1", "CORE")
		_, far := createReferenceArtifact(t, tx, "", "CORE", "far-md")
		held, heldRef := createReferenceArtifact(t, tx, "", "CORE", "held-md")
		dropped, droppedRef := createReferenceArtifact(t, tx, "", "CORE", "dropped-md")
		insertDocumentBlock(t, tx, held, "b1", heldRef+"#b1")
		comment := createReferenceComment(t, tx, "CORE-1")
		insertReference(t, tx, "comment", comment, "block", heldRef+"#b1")
		insertReference(t, tx, "comment", comment, "block", droppedRef+"#b1")
		insertReference(t, tx, "artifact", held, "artifact", far)
		insertReference(t, tx, "artifact", dropped, "artifact", far)
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the fixture: %v", err)
		}
		diff, got := depthOneDiff(t, database, "CORE-1", heldRef)
		if diff != "" {
			t.Error(diff)
		}
		if _, found := memberOf(got, droppedRef); found {
			t.Errorf("%s is a member, though the only link to it names a block no current version holds", droppedRef)
		}
	})

	// One link from each kind of the issue's own content, each to a document of its own.
	t.Run("one link from each kind of own content", func(t *testing.T) {
		database := storetest.Open(t)
		ctx := context.Background()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the fixture: %v", err)
		}
		defer tx.Rollback(ctx)
		createReferenceProject(t, tx, "CORE")
		createReferenceIssue(t, tx, "CORE-1", "CORE")
		_, far := createReferenceArtifact(t, tx, "", "CORE", "far-md")
		reached := map[string]string{}
		for _, source := range []string{"comment", "comment-block", "message", "message-block", "question", "part", "document"} {
			id, refKey := createReferenceArtifact(t, tx, "", "CORE", "by-"+source+"-md")
			insertReference(t, tx, "artifact", id, "artifact", far)
			reached[source] = refKey
		}
		comment := createReferenceComment(t, tx, "CORE-1")
		insertReference(t, tx, "comment", comment, "artifact", reached["comment"])
		insertIndexedItem(t, tx, ItemComment, "CORE-1", "Intro.\n\nSee dispatch://CORE/artifact/by-comment-block-md.")
		const message = "77777777-0000-4000-8000-000000000001"
		insertItemWithID(t, tx, ItemMessage, message, "CORE-1")
		insertReference(t, tx, "message", message, "artifact", reached["message"])
		insertIndexedItem(t, tx, ItemMessage, "CORE-1", "Intro.\n\nSee dispatch://CORE/artifact/by-message-block-md.")
		question := insertAsk(t, tx, "CORE-1", "Ship dispatch://CORE/artifact/by-question-md first?", model.AskOption{Label: "Yes"})
		mentions := NewReader(ctx, tx, question.Author, "ask", question.ID, testOrigins).Mentions(question.Question)
		if _, err := replaceRefs(ctx, tx, "ask", question.ID, text.Refs(mentions), nil, false); err != nil {
			t.Fatalf("index the ask's own references: %v", err)
		}
		indexAskPartsAt(t, tx, question, 1)
		part := insertAsk(t, tx, "CORE-1", "Which rollout do we take?",
			model.AskOption{Label: "Staged", Description: "As dispatch://CORE/artifact/by-part-md lays out."})
		indexAskPartsAt(t, tx, part, 2)
		spec, _ := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
		insertReference(t, tx, "artifact", spec, "artifact", reached["document"])
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the fixture: %v", err)
		}
		refKeys := make([]string, 0, len(reached))
		for _, refKey := range reached {
			refKeys = append(refKeys, refKey)
		}
		slices.Sort(refKeys)
		if diff, _ := depthOneDiff(t, database, "CORE-1", refKeys...); diff != "" {
			t.Error(diff)
		}
	})

	// An ask and a comment that the issue's document owns, whose issue_key is null, each link to a
	// document the read does not reach, as main's statement does not.
	t.Run("items a document of the issue owns", func(t *testing.T) {
		database := storetest.Open(t)
		ctx := context.Background()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the fixture: %v", err)
		}
		defer tx.Rollback(ctx)
		createReferenceProject(t, tx, "CORE")
		createReferenceIssue(t, tx, "CORE-1", "CORE")
		_, far := createReferenceArtifact(t, tx, "", "CORE", "far-md")
		reached, reachedRef := createReferenceArtifact(t, tx, "", "CORE", "reached-md")
		_, byAskRef := createReferenceArtifact(t, tx, "", "CORE", "by-owned-ask-md")
		_, byCommentRef := createReferenceArtifact(t, tx, "", "CORE", "by-owned-comment-md")
		spec, _ := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
		comment := createReferenceComment(t, tx, "CORE-1")
		insertReference(t, tx, "comment", comment, "artifact", reachedRef)
		insertReference(t, tx, "artifact", reached, "artifact", far)
		var ownedAsk, ownedComment string
		if err := tx.QueryRow(ctx, `insert into asks (artifact_id, author, question)
			values ($1::uuid, '{"kind":"user","id":"alice"}', 'Owned by the spec') returning id::text`, spec).Scan(&ownedAsk); err != nil {
			t.Fatalf("insert the ask the spec owns: %v", err)
		}
		if err := tx.QueryRow(ctx, `insert into comments (artifact_id, author, body)
			values ($1::uuid, '{"kind":"user","id":"alice"}', 'Owned by the spec') returning id::text`, spec).Scan(&ownedComment); err != nil {
			t.Fatalf("insert the comment the spec owns: %v", err)
		}
		insertReference(t, tx, "ask", ownedAsk, "artifact", byAskRef)
		insertReference(t, tx, "comment", ownedComment, "artifact", byCommentRef)
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the fixture: %v", err)
		}
		diff, got := depthOneDiff(t, database, "CORE-1", reachedRef)
		if diff != "" {
			t.Error(diff)
		}
		for _, refKey := range []string{byAskRef, byCommentRef} {
			if _, found := memberOf(got, refKey); found {
				t.Errorf("%s is a member, though only an item the issue's document owns links to it", refKey)
			}
		}
	})

	// The issue's comment links to the issue's own document, which is no member.
	t.Run("a document of the issue its content links to", func(t *testing.T) {
		database := storetest.Open(t)
		ctx := context.Background()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the fixture: %v", err)
		}
		defer tx.Rollback(ctx)
		createReferenceProject(t, tx, "CORE")
		createReferenceIssue(t, tx, "CORE-1", "CORE")
		_, far := createReferenceArtifact(t, tx, "", "CORE", "far-md")
		reached, reachedRef := createReferenceArtifact(t, tx, "", "CORE", "reached-md")
		_, specRef := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
		comment := createReferenceComment(t, tx, "CORE-1")
		insertReference(t, tx, "comment", comment, "artifact", reachedRef)
		insertReference(t, tx, "comment", comment, "artifact", specRef)
		insertReference(t, tx, "artifact", reached, "artifact", far)
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the fixture: %v", err)
		}
		diff, got := depthOneDiff(t, database, "CORE-1", reachedRef)
		if diff != "" {
			t.Error(diff)
		}
		if _, found := memberOf(got, specRef); found {
			t.Errorf("%s, the issue's own document, is a member", specRef)
		}
	})

	// 200 random graphs of 40 documents, each graph an issue of its own whose first two documents
	// are the issue's, each document with up to six links to documents of its graph, a block its
	// document holds or a block none holds, and a comment of the issue citing one to four of them,
	// the first a document that is not the issue's, which main answers at depth 1
	// (loadRandomGraphs). Each chunk of consecutive seeds runs on a database of its own that holds
	// only the RAND project and its chunk's graphs, so a cut reads the refs of that chunk's graphs
	// alone. On the first graph of each chunk, the cut of main's statement the comparisons read is
	// first held to main's whole walk (requireTheCutAgrees).
	t.Run("200 random graphs", func(t *testing.T) {
		const seeds, chunk = 200, 10
		for first := 0; first < seeds; first += chunk {
			t.Run(fmt.Sprintf("seeds %d to %d", first+1, first+chunk), func(t *testing.T) {
				t.Parallel()
				database := storetest.Open(t)
				graphs := loadRandomGraphs(t, database, first, first+chunk)
				requireTheCutAgrees(t, database, graphs[0].issue)
				var differ []string
				for _, graph := range graphs {
					if diff, _ := depthOneDiff(t, database, graph.issue, graph.reached); diff != "" {
						differ = append(differ, graph.issue+": "+diff)
					}
				}
				if len(differ) > 0 {
					t.Errorf("%d of %d random graphs answer other members than main's rows of depth 1; the first:\n%s",
						len(differ), len(graphs), strings.Join(differ[:min(3, len(differ))], "\n"))
				}
			})
		}
	})
}

// A retired document's address names its issue (loadArtifactNodes). A comment of CORE-1 links
// both CORE-2 and CORE-2's retired decisions document, and the references read lists CORE-2 once
// among the links out, with the kinds of both links; two retired documents of CORE-2 each link
// CORE-1, and the read lists CORE-2 once among the links in. Each list holds one row for each
// node, so a client keying its rows by node draws each once.
func TestTheReferencesReadListsTheIssueOfARetiredDocumentOnce(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	ctx := context.Background()
	if _, err := tx.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CORE-2', 'CORE', 2, 'Retired its documents', '{"kind":"user","id":"alice"}', 'V')
	`); err != nil {
		t.Fatalf("create issue CORE-2: %v", err)
	}
	retired := func(slug string) (string, string) {
		t.Helper()
		var id, refKey string
		if err := tx.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ('CORE-2', 'CORE', $1, $1, 'doc', false, '{"kind":"user","id":"alice"}')
			returning id::text, ref_key
		`, slug).Scan(&id, &refKey); err != nil {
			t.Fatalf("create the retired document %s: %v", slug, err)
		}
		if _, err := tx.Exec(ctx, `insert into artifact_retirements (artifact_id) values ($1::uuid)`, id); err != nil {
			t.Fatalf("retire document %s: %v", slug, err)
		}
		return id, refKey
	}
	decisions, decisionsKey := retired(RetiredDecisionsSlug)
	notes, _ := retired("notes")
	comment := createReferenceComment(t, tx, "CORE-1")
	insertReference(t, tx, "comment", comment, "issue", "CORE-2")
	insertReference(t, tx, "comment", comment, "artifact", decisionsKey)
	insertReference(t, tx, "artifact", decisions, "issue", "CORE-1")
	insertReference(t, tx, "artifact", notes, "issue", "CORE-1")

	references, err := Closure(ctx, tx, model.Actor{}, *model.ServerViewer, "CORE-1", text.Origins{})
	if err != nil {
		t.Fatalf("read the references of CORE-1: %v", err)
	}
	listed := func(links []model.ReferenceLink) []string {
		rows := []string{}
		for _, link := range links {
			rows = append(rows, fmt.Sprintf("%s %s %v via %s %s", link.Node.Kind, link.Node.ID, link.Kinds, link.Via.Kind, link.Via.ID))
		}
		return rows
	}
	if got, want := listed(references.Links), []string{"issue CORE-2 [mentions] via comment " + comment}; !slices.Equal(got, want) {
		t.Errorf("the links out of CORE-1 = %q; want %q, the issue once for its own address and its retired document's", got, want)
	}
	if got, want := listed(references.LinkedFrom), []string{"issue CORE-2 [mentions] via issue CORE-1"}; !slices.Equal(got, want) {
		t.Errorf("the links into CORE-1 = %q; want %q, the issue once for its two retired documents", got, want)
	}
	if len(references.Members) != 0 {
		t.Errorf("the members of CORE-1 = %#v; want none, since a retired document's address names its issue", references.Members)
	}

	// A deletion takes precedence over a retirement's redirect until the document is restored.
	archive, archiveKey := retired("archive")
	if _, err := tx.Exec(ctx, `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ($1::uuid, now(), '{"kind":"user","id":"alice"}')
		on conflict (artifact_id) do update set deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by
	`, archive); err != nil {
		t.Fatalf("delete the retired document: %v", err)
	}
	deleted, found, err := Node(ctx, tx, model.Actor{}, "artifact", archiveKey, true)
	if err != nil {
		t.Fatalf("read the deleted retired document's address: %v", err)
	}
	if !found || deleted.Kind != "artifact" || deleted.ID != archive ||
		deleted.Ref != "dispatch://CORE-2/artifact/archive" || deleted.DeletedAt == nil ||
		deleted.DeletedBy == nil || deleted.DeletedBy.Kind != "user" || deleted.DeletedBy.ID != "alice" {
		t.Fatalf("the deleted retired document's address = %+v, found %v; want its artifact and alice's deleted mark", deleted, found)
	}
	if _, err := tx.Exec(ctx, `
		update artifact_deletions set deleted_at = null, deleted_by = null where artifact_id = $1::uuid
	`, archive); err != nil {
		t.Fatalf("restore the retired document: %v", err)
	}
	restored, found, err := Node(ctx, tx, model.Actor{}, "artifact", archiveKey, true)
	if err != nil {
		t.Fatalf("read the restored retired document's address: %v", err)
	}
	if !found || restored.Kind != "issue" || restored.ID != "CORE-2" || restored.Ref != "dispatch://CORE-2" {
		t.Errorf("the restored retired document's address = %+v, found %v; want CORE-2's issue again", restored, found)
	}
}

// randomGraph is one graph loadRandomGraphs writes: its issue, and the document its comment cites
// first, which main answers at depth 1.
type randomGraph struct{ issue, reached string }

// loadRandomGraphs writes into database the RAND project and, for each seed from first up to end,
// the random graph of issue RAND-(seed+1) that the "200 random graphs" case of
// TestTheReferencesReadAnswersMainsDepthOneMembers describes, and answers the graphs in the order
// of their seeds. A seed writes the same rows whichever seeds share its database.
func loadRandomGraphs(t *testing.T, database *store.Store, first, end int) []randomGraph {
	t.Helper()
	rows := map[string][][]any{}
	written := map[[4]string]bool{}
	ref := func(fromKind, fromID, toKind, toID string) {
		if key := [4]string{fromKind, fromID, toKind, toID}; !written[key] {
			written[key] = true
			rows["refs"] = append(rows["refs"], []any{fromKind, fromID, toKind, toID})
		}
	}
	graphs := make([]randomGraph, 0, end-first)
	rows["projects"] = [][]any{{"RAND", "RAND project", "alice"}}
	for seed := first; seed < end; seed++ {
		random := rand.New(rand.NewPCG(uint64(seed+1), 4704))
		issueKey := "RAND-" + strconv.Itoa(seed+1)
		rows["issues"] = append(rows["issues"], []any{issueKey, "RAND", seed + 1, "Random graph " + strconv.Itoa(seed+1), edgesFixtureActor, fmt.Sprintf("r%08d", seed+1)})
		ids := make([]uuid.UUID, 40)
		refKeys := make([]string, 40)
		for index := range ids {
			ids[index] = seededUUID(random)
			var owner any
			slug := fmt.Sprintf("g%d-d%d", seed+1, index)
			refKeys[index] = "RAND/" + slug
			if index < 2 {
				owner = issueKey
				refKeys[index] = issueKey + "/" + slug
			}
			rows["artifacts"] = append(rows["artifacts"], []any{ids[index].String(), owner, "RAND", slug, slug, "doc", edgesFixtureActor, refKeys[index]})
			rows["document_blocks"] = append(rows["document_blocks"], []any{ids[index].String(), "b1", refKeys[index] + "#b1", "paragraph", "sha", slug, 1, time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)})
		}
		target := func(index int) (string, string) {
			switch choice := random.IntN(10); {
			case choice < 7:
				return "artifact", refKeys[index]
			case choice < 9:
				return "block", refKeys[index] + "#b1"
			default:
				return "block", refKeys[index] + "#b9"
			}
		}
		for index, id := range ids {
			for range random.IntN(7) {
				to := random.IntN(len(ids) - 1)
				if to >= index {
					to++
				}
				kind, toID := target(to)
				ref("artifact", id.String(), kind, toID)
			}
		}
		comment := seededUUID(random)
		rows["comments"] = append(rows["comments"], []any{comment.String(), issueKey, edgesFixtureActor, "cites"})
		reached := 2 + random.IntN(len(ids)-2)
		ref("comment", comment.String(), "artifact", refKeys[reached])
		for range random.IntN(4) {
			kind, toID := target(random.IntN(len(ids)))
			ref("comment", comment.String(), kind, toID)
		}
		graphs = append(graphs, randomGraph{issue: issueKey, reached: refKeys[reached]})
	}
	loadFixture(t, database.Pool, []copyTable{
		{"projects", []string{"key", "name", "default_assignee"}},
		{"issues", []string{"key", "project_key", "number", "title", "created_by", "rank"}},
		{"artifacts", []string{"id", "issue_key", "project_key", "slug", "name", "kind", "created_by", "ref_key"}},
		{"document_blocks", []string{"artifact_id", "block_id", "node_id", "type", "text_sha256", "excerpt", "changed_version", "changed_at"}},
		{"comments", []string{"id", "issue_key", "author", "body"}},
		{"refs", []string{"from_kind", "from_id", "to_kind", "to_id"}},
	}, rows)
	return graphs
}
