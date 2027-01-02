//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

type graphEdgesArm struct {
	relation string
	fate     string
	projects string
	renders  string
	text     string
}

const movedArmsDeletedBy = "the child that moves issues and their documents"

const askArmsDeletedBy = "the root's own pull request"

const membershipArmFate = "a block's part_of its document for a row that carries its node, which the row itself states; it stays"

var graphEdgesArms = []graphEdgesArm{
	{relation: "refs", fate: "a mention of any node from an item; no child has moved it"},
	{relation: "issues", fate: "child_of; the change that makes an issue's relations typed edges takes it"},
	{relation: "issue_links", fate: "blocked_by; the change that makes an issue's relations typed edges takes it"},
	{relation: "artifacts", fate: "attached_to; no child has moved it"},
	{relation: "asks", projects: "ask", renders: "anchored_to", fate: "an ask's anchored_to; the store answers it for a row that carries its node, and " + askArmsDeletedBy + " deletes this arm"},
	{relation: "comments", projects: "comment", renders: "anchored_to", fate: "a comment's anchored_to; the store answers it for a row that carries its node, and " + movedArmsDeletedBy + " deletes this arm"},
	{relation: "asks", projects: "ask", renders: "owned_by", fate: "an ask's owned_by; the store answers it for a row that carries its node, and " + askArmsDeletedBy + " deletes this arm"},
	{relation: "comments", projects: "comment", renders: "owned_by", fate: "a comment's owned_by; the store answers it for a row that carries its node, and " + movedArmsDeletedBy + " deletes this arm"},
	{relation: "comments", fate: "a reply's replies_to its thread; the child that moves the inbox, the messages and the read state writes it"},
	{relation: "comments", fate: "a reply's answers; the child that moves the inbox, the messages and the read state writes it"},
	{relation: "comments", fate: "a reply's replies_to an ask; the child that moves the inbox, the messages and the read state writes it"},
	{relation: "messages", fate: "a message's replies_to; the child that moves the inbox, the messages and the read state writes it"},
	{relation: "ask_followers", projects: "ask_follower", renders: "followed_by", fate: "followed_by; the store answers it for a row that carries its ask's node, and " + askArmsDeletedBy + " deletes this arm"},
	{relation: "components", fate: "a component's part_of; no child has moved it"},
	{relation: "component_depends", fate: "depends_on; no child has moved it"},
	{relation: "issue_component_members", fate: "affects; no child has moved it"},
	{relation: "block_refs", projects: "block_ref", fate: "a block's links; the store answers them for a row that carries its node, and " + movedArmsDeletedBy + " deletes this arm"},
	{relation: "document_blocks", projects: "block", fate: "a block's part_of its document; the store answers it for a row that carries its node, and " + movedArmsDeletedBy + " deletes this arm"},
	{relation: "document_blocks", fate: membershipArmFate},
	{relation: "comment_blocks", fate: "a comment block's part_of; the child that moves the inbox, the messages and the read state writes an item's blocks"},
	{relation: "message_blocks", fate: "a message block's part_of; the child that moves the inbox, the messages and the read state writes an item's blocks"},
	{relation: "ask_blocks", fate: "an ask part's part_of; the child that moves the inbox, the messages and the read state writes an item's blocks"},
	{relation: "comment_block_refs", fate: "a comment block's links; the child that moves the inbox, the messages and the read state writes an item's blocks"},
	{relation: "message_block_refs", fate: "a message block's links; the child that moves the inbox, the messages and the read state writes an item's blocks"},
	{relation: "ask_block_refs", fate: "an ask part's links; the child that moves the inbox, the messages and the read state writes an item's blocks"},
	{relation: "comments", fate: "a reply's replies_to a comment's block; the child that moves the inbox, the messages and the read state writes it"},
	{relation: "comments", fate: "a reply's replies_to an ask's part; the child that moves the inbox, the messages and the read state writes it"},
	{relation: "messages", fate: "a message's replies_to a message's block; the child that moves the inbox, the messages and the read state writes it"},
	{relation: "graph_tuples", fate: "the store itself, which answers an edge of a moved kind while the row that names it carries its node, and the store's own relations, which no row projects; it stays"},
	{relation: "graph_tuples", fate: "the store's own relations out of a finding of a lens, answered as a lens_block; it stays"},
}

type graphEdgeRow struct {
	fromKind, fromID, kind, toKind, toID string
	createdAt                            time.Time
	sourceSeq                            *int64
}

func (r graphEdgeRow) String() string {
	seq := "no source_seq"
	if r.sourceSeq != nil {
		seq = fmt.Sprintf("source_seq %d", *r.sourceSeq)
	}
	return fmt.Sprintf("%s at %s, %s", r.edge(), r.createdAt.UTC().Format(time.RFC3339Nano), seq)
}

func (r graphEdgeRow) edge() graphEdge {
	return graphEdge{r.fromKind, r.fromID, r.kind, r.toKind, r.toID}
}

type graphEdge struct{ fromKind, fromID, kind, toKind, toID string }

func (e graphEdge) String() string {
	return fmt.Sprintf("%s %s -%s-> %s %s", e.fromKind, e.fromID, e.kind, e.toKind, e.toID)
}

const projectedGraphEdges = "projected_graph_edges"

const projectedCountedEdges = "projected_counted_graph_edges"

// The view answers each row exactly once, from the arm the row itself decides, and reads what the
// projection rows state, while some of them name no node, once every one names its node, and after a
// rollback.
//
// The arm list is read back out of the catalogue, split on its top-level UNION ALL and compared
// with the one declared above, so no arm over a source column can be added anywhere in this branch
// without this test naming it, and the list is printed with the child that deletes each arm that
// remains. Each of the four arms over a moved kind is held to its `node_kind is null` test and to
// the child that deletes it, and the tuple arm to its join to each projection table it reads;
// no arm may read a table that decides the switch by kind.
//
// Every reading reads the whole view, projectedGraphEdges over the same rows, which is the view's
// own arms over the projection tables with their `node_kind is null` tests taken out, and each of
// the four arms, the arm over the document_blocks rows that carry their node and the tuple arm on
// their own. The whole view must equal projectedGraphEdges, row for row with each row's time and
// causing write. Each row of a moved kind goes to exactly one arm, decided by its own projection
// row: the four arms answer exactly the rows whose row carries no node. Of those whose row carries
// it, the arm over document_blocks answers exactly a block's part_of its document, and the tuple
// arm exactly the rest, so neither answers an edge whose row is gone or names no node. Beside them the
// tuple arm answers its class `store`, the relations the store holds with no projection row behind
// them: one tuple of each such kind, and a part_of out of a lens, which the fixture states, and in
// every reading exactly those, from the tuple arm alone. Every reading counts as well: for every
// node kind its arm table declares, refs.BacklinkCounts must answer what a count over
// projectedGraphEdges and the rows of the class `store` beside it answers, at every id of the kind
// an edge of that view, a tuple or a block reference points at and at one id nothing points at.
//
// The readings, in order. First one document's rows and the comments name no node beside documents
// the index wrote, and each of the four arms answers rows of its own. Then every row is stamped, the
// four arms answer nothing and the two other arms answer every row, and the whole view is the reading before it. A comment and a block reference then written as
// the previous release writes them, naming no node, come from their old arms. Then the rollback:
// a stamped block row, a stamped block reference and a stamped comment deleted with no
// retraction, as a build of the previous release deletes them, answer from no arm; a second
// stamped block row and block reference deleted and written again naming no node answer once
// each, from the old arm. The store census then reports a difference for each of the three
// deleted rows, which is what the release that deletes an old arm reads first.
//
// Last, the announcement: a build of the previous release announced itself naming only its
// commit, and once every live process serves this build its announcement lists the kinds the
// tuple arm renders (refs.TupleKinds), while the earlier one lists none.
// If this test fails because it is brittle, delete it.
func TestGraphEdgesLosesEveryArmOverAMovedKind(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)

	read := readGraphEdgesArms(t, database)
	t.Logf("graph_edges has %d arms:\n  %s", len(read), strings.Join(armReport(read), "\n  "))
	if want := armRelations(graphEdgesArms); !slices.Equal(armRelations(read), want) {
		t.Fatalf("graph_edges reads %v; this test declares %v.\nAn arm over a source column is a kind that would have to be moved twice: "+
			"write the kind's tuples and let the store's own arm answer it, or declare the new arm here with the child that takes it.",
			armRelations(read), want)
	}
	moved := movedArms(t, read, movedArmsDeletedBy, 4)
	membership, tuple := membershipArm(t, read), tupleArm(t, read)
	createProjectedGraphEdges(t, database, read)

	fixture := seedGraphEdgeFixture(t, database, service)
	unwriteTheStoreOfADocument(t, database, graphEdgeLegacyRefKey)
	requireTheIndexStampedTheOtherDocuments(t, database)
	before := readEachArm(t, database, "while some rows name no node", moved, membership, tuple, fixture.stored)
	if stamped, _ := splitStoreClass(before.tuple); len(stamped) == 0 {
		t.Errorf("the tuple arm answers no row while some rows name no node, so its comparison with the stamped rows proves nothing")
	}
	projected := before.view
	projectedCounts := before.counts
	for index, arm := range moved {
		t.Logf("arm %d (%s) answers %d rows while some rows name no node", arm.place, arm.relation, len(before.arms[index]))
		if len(before.arms[index]) == 0 {
			t.Errorf("arm %d (%s) answers no row while some rows name no node, so finding it empty later would prove nothing",
				arm.place, arm.relation)
		}
	}

	stampTheStoreOfADocument(t, database, graphEdgeLegacyRefKey)
	writeCommentNodes(t, database)
	after := readEachArm(t, database, "once every row names its node", moved, membership, tuple, fixture.stored)
	stored := after.view
	for index, arm := range moved {
		if rows := after.arms[index]; len(rows) != 0 {
			t.Errorf("arm %d (%s, %s) answers %d rows once every row of its table names a node, want none: the store's arm answers them now",
				arm.place, arm.relation, arm.fate, len(rows))
		}
	}

	if len(projected) == 0 {
		t.Fatal("the view answers no row while some rows name no node, so this test would prove nothing")
	}
	t.Logf("the view answers %d rows while some rows name no node and %d once every row names its node:\n  %s",
		len(projected), len(stored), strings.Join(edgeShapes(projected), "\n  "))
	requireEveryMovedKind(t, projected)
	requireSameEdges(t, "naming every row's node", "the view answers it while some rows name no node", projected, "the view answers it once every row names its node", stored)
	for _, kind := range []string{"artifact", "issue", refs.BlockNodeKind} {
		if len(projectedCounts[kind]) == 0 {
			t.Errorf("the %s backlink counts while some rows name no node are empty, so their comparison proves nothing", kind)
		}
	}
	requireTheTupleArmRendersTheList(t, slices.Concat(after.membership, after.tuple), graphstore.TupleFollowedBy, "from_ask", graphstore.TupleDecidedBy)

	written := writeAsThePreviousRelease(t, database, fixture)
	beside := readEachArm(t, database, "beside rows the previous release wrote", moved, membership, tuple, fixture.stored)
	for _, edge := range written {
		requireAnsweredOnceByItsOldArm(t, "a row the previous release wrote", beside, moved, edge)
	}

	deleted, rewritten := rollBackAsThePreviousRelease(t, database, fixture)
	rolledBack := readEachArm(t, database, "after the rollback", moved, membership, tuple, fixture.stored)
	for _, edge := range deleted {
		if view, arms, marked := rolledBack.answering(edge); view != 0 || marked != 0 || slices.ContainsFunc(arms, func(n int) bool { return n != 0 }) {
			t.Errorf("after the rollback the view answers the deleted row %s %d times (the four arms %v, the arms of a row that carries its node %d), want no arm: a build of the previous release deleted it",
				edge, view, arms, marked)
		}
	}
	for _, edge := range rewritten {
		requireAnsweredOnceByItsOldArm(t, "a row the previous release deleted and wrote again", rolledBack, moved, edge)
	}
	requireTheCensusReportsEachDeletedRow(t, takeStoreCensus(t, database), deleted)

	requireTheAnnouncementListsTheArmsKinds(t, database)
}

type movedArm struct {
	place int
	graphEdgesArm
}

var nodelessRowTest = regexp.MustCompile(`(?:([a-z_]+)\.)?node_kind IS NULL`)

var switchedByKind = regexp.MustCompile(`graph_store_cutover`)

func movedArms(t *testing.T, read []graphEdgesArm, deletedBy string, want int) []movedArm {
	t.Helper()
	for index, arm := range read {
		if switchedByKind.MatchString(arm.text) {
			t.Errorf("arm %d (%s) reads a table that decides the switch by kind, not by row:\n%s",
				index+1, arm.relation, arm.text)
		}
	}
	var moved []movedArm
	for index, declared := range graphEdgesArms {
		if declared.projects == "" {
			continue
		}
		arm := read[index]
		arm.fate, arm.projects, arm.renders = declared.fate, declared.projects, declared.renders
		if !nodelessRowTest.MatchString(arm.text) {
			t.Errorf("arm %d (%s) over the moved kind %s carries no `node_kind is null` test, so it answers rows the store answers too:\n%s",
				index+1, arm.relation, declared.projects, arm.text)
		}
		if !strings.Contains(declared.fate, movedArmsDeletedBy) && !strings.Contains(declared.fate, askArmsDeletedBy) {
			t.Errorf("arm %d (%s) over the moved kind %s is declared with the fate %q, which names neither %s nor %s, the children that delete the moved arms",
				index+1, arm.relation, declared.projects, declared.fate, movedArmsDeletedBy, askArmsDeletedBy)
		}
		if !strings.Contains(declared.fate, deletedBy) {
			continue
		}
		moved = append(moved, movedArm{place: index + 1, graphEdgesArm: arm})
	}
	if len(moved) != want {
		t.Fatalf("this test declares %d arms over a moved kind that %s deletes, want %d", len(moved), deletedBy, want)
	}
	return moved
}

var tupleJoins = map[string]*regexp.Regexp{
	"block_refs": regexp.MustCompile(`FROM \( SELECT (\w+)\.kind, (\w+)\.to_kind, (\w+)\.to_id FROM block_refs (\w+)` +
		` WHERE (\w+)\.node_kind = edge\.from_kind AND (\w+)\.node_address = edge\.from_id OFFSET 0\) (\w+)` +
		` WHERE (\w+)\.kind = edge\.stated AND (\w+)\.to_kind = edge\.to_kind AND (\w+)\.to_id = edge\.to_id`),
	"comments": regexp.MustCompile(`FROM comments (\w+) WHERE (\w+)\.node_kind = edge\.from_kind AND (\w+)\.node_address = edge\.from_id`),
	"asks":     regexp.MustCompile(`FROM asks (\w+) WHERE (\w+)\.node_kind = edge\.from_kind AND (\w+)\.node_address = edge\.from_id`),
	"ask_followers": regexp.MustCompile(`FROM ask_followers (\w+) WHERE (\w+)\.node_kind = edge\.from_kind AND (\w+)\.node_address = edge\.from_id` +
		` AND (\w+)\.session_id = edge\.to_id`),
}

func membershipArm(t *testing.T, read []graphEdgesArm) movedArm {
	t.Helper()
	index := slices.IndexFunc(graphEdgesArms, func(arm graphEdgesArm) bool { return arm.fate == membershipArmFate })
	return movedArm{place: index + 1, graphEdgesArm: read[index]}
}

func tupleArm(t *testing.T, read []graphEdgesArm) movedArm {
	t.Helper()
	for index, arm := range read {
		if arm.relation != "graph_tuples" {
			continue
		}
		folded := strings.Join(strings.Fields(arm.text), " ")
		for _, table := range slices.Sorted(maps.Keys(tupleJoins)) {
			if !tupleJoins[table].MatchString(folded) {
				t.Errorf("arm %d (graph_tuples) answers the kinds %s projects with no join to that table's row carrying the tuple's node:\n%s",
					index+1, table, arm.text)
			}
		}
		return movedArm{place: index + 1, graphEdgesArm: arm}
	}
	t.Fatal("graph_edges has no arm over graph_tuples")
	return movedArm{}
}

func createProjectedGraphEdges(t *testing.T, database *store.Store, read []graphEdgesArm) {
	t.Helper()
	var arms []string
	for index, arm := range read {
		if arm.relation != "graph_tuples" && graphEdgesArms[index].fate != membershipArmFate {
			arms = append(arms, nodelessRowTest.ReplaceAllString(arm.text, "true"))
		}
	}
	if _, err := database.Pool.Exec(context.Background(), "create view "+projectedGraphEdges+
		" (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq) as "+strings.Join(arms, "\nunion all\n")); err != nil {
		t.Fatalf("create the view over the projection rows alone: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `create view `+projectedCountedEdges+` as
		select from_kind, from_id, kind, to_kind, to_id from `+projectedGraphEdges+`
		union all
		select from_kind, from_id, kind, to_kind, to_id from graph_edges
		where kind in (`+store.QuoteLiterals(storeClassKinds)+`)
		   or (kind in (`+store.QuoteLiterals(storeClassOwnKinds)+`) and from_kind in (`+store.QuoteLiterals(storeClassSources)+`))`); err != nil {
		t.Fatalf("create the view over the projection rows with the class store beside it: %v", err)
	}
}

type graphEdgesReading struct {
	view, projected []graphEdgeRow
	arms            [][]graphEdgeRow
	membership      []graphEdgeRow
	tuple           []graphEdgeRow
	counts          map[string]map[string]int
}

func (r graphEdgesReading) answering(edge graphEdge) (view int, arms []int, marked int) {
	count := func(rows []graphEdgeRow) int {
		n := 0
		for _, row := range rows {
			if row.edge() == edge {
				n++
			}
		}
		return n
	}
	arms = make([]int, len(r.arms))
	for index, rows := range r.arms {
		arms[index] = count(rows)
	}
	return count(r.view), arms, count(r.membership) + count(r.tuple)
}

func readEachArm(t *testing.T, database *store.Store, stage string, moved []movedArm, membership, tuple movedArm, stored []graphEdgeRow) graphEdgesReading {
	t.Helper()
	reading := graphEdgesReading{
		view:       graphEdgeRows(t, database, "graph_edges"),
		projected:  graphEdgeRows(t, database, projectedGraphEdges),
		arms:       make([][]graphEdgeRow, len(moved)),
		membership: armAnswers(t, database, membership),
		tuple:      armAnswers(t, database, tuple),
	}
	view, viewStored := splitStoreClass(reading.view)
	tupled, tupleStored := splitStoreClass(reading.tuple)
	requireSameEdges(t, stage, "graph_edges answers it", view, "the view over the projection rows alone reads it", reading.projected)
	requireSameEdges(t, stage+", the store class", "graph_edges answers it", viewStored, "the fixture states it", stored)
	requireSameEdges(t, fmt.Sprintf("%s, arm %d (graph_tuples), the store class", stage, tuple.place),
		"the tuple arm answers it", tupleStored, "the fixture states it", stored)
	unmarked := make([][]graphEdgeRow, len(moved))
	var members, marked []graphEdgeRow
	for _, row := range reading.projected {
		index, ok := movedArmOf(moved, row)
		if !ok {
			continue
		}
		switch {
		case !carriesItsNode(t, database, moved[index], row):
			unmarked[index] = append(unmarked[index], row)
		case moved[index].projects == "block":
			members = append(members, row)
		default:
			marked = append(marked, row)
		}
	}
	for index, arm := range moved {
		reading.arms[index] = armAnswers(t, database, arm)
		requireSameEdges(t, fmt.Sprintf("%s, arm %d (%s: %s)", stage, arm.place, arm.relation, arm.fate),
			"the arm answers it", reading.arms[index], "a row of the arm's table that carries no node states it", unmarked[index])
	}
	requireSameEdges(t, fmt.Sprintf("%s, arm %d (%s: %s)", stage, membership.place, membership.relation, membershipArmFate),
		"the arm answers it", reading.membership, "a block's row that carries its node states it", members)
	requireSameEdges(t, fmt.Sprintf("%s, arm %d (graph_tuples)", stage, tuple.place),
		"the tuple arm answers it", tupled, "a row that carries its node states it", marked)
	reading.counts = requireBacklinkCountsOfTheProjectionRows(t, database, stage)
	return reading
}

func storeClass(row graphEdgeRow) bool {
	return slices.Contains(storeClassKinds, row.kind) ||
		slices.Contains(storeClassOwnKinds, row.kind) && slices.Contains(storeClassSources, row.fromKind)
}

var (
	storeClassKinds = []string{
		graphstore.TupleChangedByRun, graphstore.TupleHasKind, graphstore.TupleTriggeredBy,
		graphstore.TupleConstrainedBy, graphstore.TuplePreventedBy,
	}
	storeClassOwnKinds = []string{graphstore.TuplePartOf, graphstore.TupleAuthoredBy}
	storeClassSources  = []string{
		graphstore.KindInteraction, graphstore.KindLens, graphstore.KindLensBlock, graphstore.KindRisk, graphstore.KindConstraint,
	}
)

func splitStoreClass(rows []graphEdgeRow) (rest, stored []graphEdgeRow) {
	for _, row := range rows {
		if storeClass(row) {
			stored = append(stored, row)
		} else {
			rest = append(rest, row)
		}
	}
	return rest, stored
}

func movedArmOf(moved []movedArm, row graphEdgeRow) (int, bool) {
	membership := row.kind == "part_of" && row.toKind == "artifact"
	for index, arm := range moved {
		switch {
		case arm.projects == "block" && row.fromKind == refs.BlockNodeKind && membership,
			arm.projects == "block_ref" && row.fromKind == refs.BlockNodeKind && !membership,
			arm.projects == "comment" && row.fromKind == "comment" && row.kind == arm.renders,
			arm.projects == "ask" && row.fromKind == graphstore.KindAsk && row.kind == arm.renders,
			arm.projects == "ask_follower" && row.fromKind == graphstore.KindAsk && row.kind == arm.renders:
			return index, true
		}
	}
	return 0, false
}

func carriesItsNode(t *testing.T, database *store.Store, arm movedArm, row graphEdgeRow) bool {
	t.Helper()
	var statement string
	args := []any{row.fromID}
	switch arm.projects {
	case "block":
		statement = `select node_kind is not null from document_blocks where node_id = $1`
	case "block_ref":
		statement = `select node_kind is not null from block_refs where from_node = $1 and kind = $2 and to_kind = $3 and to_id = $4`
		args = append(args, row.kind, row.toKind, row.toID)
	case "comment":
		statement = `select node_kind is not null from comments where id = $1::uuid`
	case "ask":
		statement = `select node_kind is not null from asks where id = $1::uuid`
	case "ask_follower":
		statement = `select node_kind is not null from ask_followers where ask_id = $1::uuid and session_id = $2`
		args = append(args, row.toID)
	}
	var marked bool
	if err := database.Pool.QueryRow(context.Background(), statement, args...).Scan(&marked); err != nil {
		t.Fatalf("read the %s row behind %s: %v", arm.relation, row, err)
	}
	return marked
}

func requireAnsweredOnceByItsOldArm(t *testing.T, what string, reading graphEdgesReading, moved []movedArm, edge graphEdge) {
	t.Helper()
	index, ok := movedArmOf(moved, graphEdgeRow{fromKind: edge.fromKind, fromID: edge.fromID, kind: edge.kind, toKind: edge.toKind, toID: edge.toID})
	if !ok {
		t.Fatalf("%s, %s, is of no kind a moved arm carries", what, edge)
	}
	view, arms, marked := reading.answering(edge)
	if view != 1 || arms[index] != 1 || marked != 0 {
		t.Errorf("%s, %s, is answered %d times by the view, %d by arm %d (%s) and %d by the arms of a row that carries its node; want once, from that arm alone",
			what, edge, view, arms[index], moved[index].place, moved[index].relation, marked)
	}
}

func armAnswers(t *testing.T, database *store.Store, arm movedArm) []graphEdgeRow {
	t.Helper()
	return scanGraphEdgeRows(t, database, fmt.Sprintf("arm %d (%s)", arm.place, arm.relation),
		`select from_kind, from_id, kind, to_kind, to_id, created_at, source_seq
		 from (`+arm.text+`) arm (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq)`)
}

func requireEveryMovedKind(t *testing.T, rows []graphEdgeRow) {
	t.Helper()
	held := map[string]int{}
	for _, row := range rows {
		held[row.fromKind+" -"+row.kind+"-> "+row.toKind]++
	}
	for _, shape := range []string{
		"block -part_of-> artifact",
		"block -mentions-> issue",
		"block -serves-> block",
		"comment -anchored_to-> artifact",
		"comment -owned_by-> artifact",
	} {
		if held[shape] == 0 {
			t.Fatalf("the fixture left %q out of the view, so the comparison would prove nothing about that arm:\n  %s",
				shape, strings.Join(edgeShapes(rows), "\n  "))
		}
	}
}

func requireTheTupleArmRendersTheList(t *testing.T, rows []graphEdgeRow, unwritten ...string) {
	t.Helper()
	list := refs.TupleKinds()
	answered := map[string]int{}
	for _, row := range rows {
		kind := row.kind
		if row.fromKind == refs.BlockNodeKind && kind == "part_of" && row.toKind == "artifact" {
			kind = graphstore.TupleInDocument
		}
		answered[kind]++
		if !slices.Contains(list, kind) {
			t.Errorf("the tuple arm answers %s, of the kind %s, which refs.TupleKinds %v does not list", row, kind, list)
		}
	}
	pointers := pmdoc.LinkKinds()
	for _, kind := range list {
		if answered[kind] == 0 && !slices.Contains(unwritten, kind) && (!slices.Contains(pointers, kind) || kind == "serves") {
			t.Errorf("the tuple arm answers no %s edge, which refs.TupleKinds lists and the fixture writes: %v", kind, answered)
		}
	}
	t.Logf("the tuple arm renders %v, out of the list %v", answered, list)
}

func edgeShapes(rows []graphEdgeRow) []string {
	held := map[string]int{}
	for _, row := range rows {
		held[row.fromKind+" -"+row.kind+"-> "+row.toKind]++
	}
	shapes := make([]string, 0, len(held))
	for shape, count := range held {
		shapes = append(shapes, fmt.Sprintf("%s: %d", shape, count))
	}
	slices.Sort(shapes)
	return shapes
}

func requireSameEdges(t *testing.T, stage, leftSays string, left []graphEdgeRow, rightSays string, right []graphEdgeRow) {
	t.Helper()
	leftCounts, rightCounts := edgeCounts(left), edgeCounts(right)
	for _, row := range slices.Sorted(maps.Keys(leftCounts)) {
		if over, under := leftCounts[row], rightCounts[row]; over != under {
			t.Errorf("%s: %q: %s %d times, and %s %d times", stage, row, leftSays, over, rightSays, under)
		}
	}
	for _, row := range slices.Sorted(maps.Keys(rightCounts)) {
		if leftCounts[row] == 0 {
			t.Errorf("%s: %q: %s 0 times, and %s %d times", stage, row, leftSays, rightSays, rightCounts[row])
		}
	}
	if len(left) != len(right) {
		t.Errorf("%s: %d rows where %s, and %d where %s", stage, len(left), leftSays, len(right), rightSays)
	}
}

func edgeCounts(rows []graphEdgeRow) map[string]int {
	counts := make(map[string]int, len(rows))
	for _, row := range rows {
		counts[row.String()]++
	}
	return counts
}

func armRelations(arms []graphEdgesArm) []string {
	relations := make([]string, len(arms))
	for index, arm := range arms {
		relations[index] = arm.relation
	}
	return relations
}

func armReport(read []graphEdgesArm) []string {
	lines := make([]string, len(read))
	for index, arm := range read {
		fate := "undeclared: this test does not know this arm"
		if index < len(graphEdgesArms) && graphEdgesArms[index].relation == arm.relation {
			fate = graphEdgesArms[index].fate
		}
		lines[index] = fmt.Sprintf("%2d. %s - %s", index+1, arm.relation, fate)
	}
	return lines
}

func readGraphEdgesArms(t *testing.T, database *store.Store) []graphEdgesArm {
	t.Helper()
	var definition string
	if err := database.Pool.QueryRow(context.Background(),
		`select pg_get_viewdef('graph_edges'::regclass, true)`).Scan(&definition); err != nil {
		t.Fatalf("read the graph_edges definition: %v", err)
	}
	var arms []graphEdgesArm
	for index, text := range strings.Split(strings.TrimSuffix(strings.TrimRight(definition, "\n"), ";"), "\nUNION ALL\n") {
		lines := strings.Split(text, "\n")
		relation := ""
		for position, line := range lines {
			rest, found := strings.CutPrefix(line, "   FROM ")
			if !found {
				continue
			}
			fields := strings.Fields(rest)
			if len(fields) == 0 {
				t.Fatalf("arm %d of graph_edges names no relation after its FROM: %q", index+1, line)
			}
			relation = fields[0]
			if relation == "(" {
				relation = subSelectFirstRelation(t, index+1, lines[position:])
			}
			break
		}
		if relation == "" {
			t.Fatalf("arm %d of graph_edges has no FROM of its own:\n%s", index+1, text)
		}
		arms = append(arms, graphEdgesArm{relation: relation, text: text})
	}
	return arms
}

func subSelectFirstRelation(t *testing.T, arm int, lines []string) string {
	t.Helper()
	for _, line := range lines {
		trimmed := strings.TrimLeft(line, " ")
		if len(line)-len(trimmed) <= len("   ") {
			continue
		}
		if rest, found := strings.CutPrefix(trimmed, "FROM "); found {
			if fields := strings.Fields(rest); len(fields) > 0 && fields[0] != "(" {
				return fields[0]
			}
		}
	}
	t.Fatalf("arm %d of graph_edges opens a sub-select that names no relation:\n%s", arm, strings.Join(lines, "\n"))
	return ""
}

func graphEdgeRows(t *testing.T, database *store.Store, view string) []graphEdgeRow {
	t.Helper()
	return scanGraphEdgeRows(t, database, view, `
		select from_kind, from_id, kind, to_kind, to_id, created_at, source_seq from `+view+`
		order by from_kind, from_id, kind, to_kind, to_id, created_at, source_seq
	`)
}

func scanGraphEdgeRows(t *testing.T, database *store.Store, what, statement string) []graphEdgeRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), statement)
	if err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (graphEdgeRow, error) {
		var edge graphEdgeRow
		err := row.Scan(&edge.fromKind, &edge.fromID, &edge.kind, &edge.toKind, &edge.toID, &edge.createdAt, &edge.sourceSeq)
		return edge, err
	})
	if err != nil {
		t.Fatalf("scan %s: %v", what, err)
	}
	return read
}

func backlinkTargets(t *testing.T, database *store.Store, kind string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select to_id from `+projectedGraphEdges+` where to_kind = $1
		union select to_id from graph_tuples where to_kind = $1
		union select to_id from block_refs where to_kind = $1
		order by to_id
	`, kind)
	if err != nil {
		t.Fatalf("read the %s ids an edge, a tuple or a block reference points at: %v", kind, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the %s ids an edge, a tuple or a block reference points at: %v", kind, err)
	}
	return append(ids, "nothing-points-at-this")
}

func requireBacklinkCountsOfTheProjectionRows(t *testing.T, database *store.Store, stage string) map[string]map[string]int {
	t.Helper()
	kinds := refstest.BacklinkKinds()
	counts := make(map[string]map[string]int, len(kinds))
	for _, kind := range kinds {
		ids := backlinkTargets(t, database, kind)
		count, err := refs.BacklinkCounts(context.Background(), database.Pool, model.Actor{}, kind, ids, nil)
		if err != nil {
			t.Fatalf("%s: count %s backlinks: %v", stage, kind, err)
		}
		projected := refstest.ViewBacklinkCounts(t, database.Pool, projectedCountedEdges, kind, ids, kinds, nil)
		if !maps.Equal(count, projected) {
			named := false
			for _, id := range ids {
				if count[id] != projected[id] {
					named = true
					t.Errorf("%s: refs.BacklinkCounts counts %d at the %s %s, and the count statement over %s counts %d",
						stage, count[id], kind, id, projectedCountedEdges, projected[id])
				}
			}
			if !named {
				t.Errorf("%s: refs.BacklinkCounts counts the %s backlinks %v, and the count statement over %s counts %v",
					stage, kind, count, projectedCountedEdges, projected)
			}
		}
		counts[kind] = count
	}
	return counts
}

func requireTheCensusReportsEachDeletedRow(t *testing.T, census *graphcensus.StoreReport, deleted []graphEdge) {
	t.Helper()
	var found []string
	for _, kind := range census.Kinds {
		for _, difference := range append(slices.Clone(kind.ReportedRows), kind.ReportedNodes...) {
			found = append(found, kind.Kind+": "+difference.At+": "+difference.Cause)
		}
	}
	t.Logf("the store census after the rollback reports %d differences:\n  %s", census.Differences(), strings.Join(found, "\n  "))
	for _, edge := range deleted {
		var at, cause string
		switch {
		case edge.kind == "part_of" && edge.fromKind == refs.BlockNodeKind:
			at, cause = refs.BlockNodeKind+": block "+edge.fromID, "a live node no row projects"
		case edge.fromKind == refs.BlockNodeKind:
			at, cause = "block_ref: block_ref "+edge.fromID+" ", "the row and its node disagree"
		default:
			at, cause = "comment: comment "+edge.fromID, "a live node no row projects"
		}
		if !slices.ContainsFunc(found, func(line string) bool {
			return strings.HasPrefix(line, at) && strings.Contains(line, cause)
		}) {
			t.Errorf("the store census reports no difference for the deleted row %s (want %q at %q)", edge, cause, at)
		}
	}
}

func requireTheAnnouncementListsTheArmsKinds(t *testing.T, database *store.Store) {
	t.Helper()
	const (
		previousBuild = "0000000000000000000000000000000000000001"
		thisBuild     = "0000000000000000000000000000000000000002"
	)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into server_build_announcements (commit) values ($1)`, previousBuild); err != nil {
		t.Fatalf("announce the previous release's build as it announces itself: %v", err)
	}
	registration, err := processes.Register(ctx, database.Pool, processes.Instance{
		Commit: thisBuild, SigningKeys: []string{"graph-edges-test-key"}, SchemaVersion: pmdoc.SchemaVersion(), SchemaCreatable: pmdoc.SchemaCreatable(),
	}, nil)
	if err != nil {
		t.Fatalf("register a process serving this build: %v", err)
	}
	defer func() { _ = registration.Deregister(context.Background()) }()
	running, stop := context.WithCancel(ctx)
	defer stop()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		startup.New(startup.Deps{Pool: database.Pool, Commit: thisBuild, TupleKinds: refs.TupleKinds}).Run(running)
	}()
	testwait.Until(t, "this build's announcement", func() (int, bool) {
		var announced int
		if err := database.Pool.QueryRow(ctx, `select count(*) from server_build_announcements where commit = $1`, thisBuild).Scan(&announced); err != nil {
			t.Fatalf("read the announcements: %v", err)
		}
		return announced, announced != 0
	})
	stop()
	testwait.Receive(t, "the announcer to return once its context ended", stopped)
	rows, err := database.Pool.Query(ctx, `select commit, tuple_kinds from server_build_announcements order by seq`)
	if err != nil {
		t.Fatalf("read the announcements: %v", err)
	}
	type announcement struct {
		commit string
		kinds  []string
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (announcement, error) {
		var a announcement
		err := row.Scan(&a.commit, &a.kinds)
		return a, err
	})
	if err != nil {
		t.Fatalf("scan the announcements: %v", err)
	}
	if len(read) != 2 || read[0].commit != previousBuild || read[1].commit != thisBuild {
		t.Fatalf("the announcements are %+v, want the previous release's build and then this one's", read)
	}
	if want := refs.TupleKinds(); !slices.Equal(read[1].kinds, want) {
		t.Errorf("the newest announcement lists the kinds %v, want %v, the list the tuple arm renders", read[1].kinds, want)
	}
	if read[0].kinds != nil {
		t.Errorf("the previous release's announcement lists the kinds %v, want none", read[0].kinds)
	}
	t.Logf("the newest announcement, of %s, lists %v; the previous release's, of %s, lists none", thisBuild, read[1].kinds, previousBuild)
}

func unwriteTheStoreOfADocument(t *testing.T, database *store.Store, refKey string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the unwriting of %s: %v", refKey, err)
	}
	defer tx.Rollback(ctx)
	var rows, links int64
	for _, unwritten := range []struct {
		what, statement string
		touched         *int64
	}{
		{"document_blocks", `update document_blocks d set node_kind = null, node_address = null, parent_block_id = null
		 from artifacts a where a.id = d.artifact_id and a.ref_key = $1`, &rows},
		{"block_refs", `update block_refs r set node_kind = null, node_address = null
		 from artifacts a where a.id = r.artifact_id and a.ref_key = $1`, &links},
	} {
		tag, err := tx.Exec(ctx, unwritten.statement, refKey)
		if err != nil {
			t.Fatalf("take the node columns off the %s rows of %s: %v", unwritten.what, refKey, err)
		}
		*unwritten.touched = tag.RowsAffected()
	}
	for _, statement := range []string{
		`delete from graph_tuples where from_kind = $1 and starts_with(from_id, $2)`,
		`delete from graph_nodes where kind = $1 and starts_with(id, $2)`,
	} {
		if _, err := tx.Exec(ctx, statement, refs.BlockNodeKind, refKey+"#"); err != nil {
			t.Fatalf("take the store's rows of the blocks of %s away: %v", refKey, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the unwriting of %s: %v", refKey, err)
	}
	if rows == 0 || links == 0 {
		t.Fatalf("unwriting %s left %d block rows and %d link rows naming no node, want some of each", refKey, rows, links)
	}
	t.Logf("%s holds %d block rows and %d link rows that name no node", refKey, rows, links)
}

func stampTheStoreOfADocument(t *testing.T, database *store.Store, refKey string) {
	t.Helper()
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			select d.node_id, d.created_at from document_blocks d join artifacts a on a.id = d.artifact_id where a.ref_key = $1
		`, refKey)
		if err != nil {
			return err
		}
		var nodes []graphstore.Node
		tuples, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (graphstore.Tuple, error) {
			member := graphstore.Tuple{
				FromKind: refs.BlockNodeKind, Kind: graphstore.LinkInDocument, ToKind: graphstore.KindArtifact, ToID: refKey,
				Who: alice, SourceEvent: graphstore.NoEvent, Asserted: true,
			}
			err := row.Scan(&member.FromID, &member.At)
			nodes = append(nodes, graphstore.Node{
				Type: graphstore.TypeBlock, ID: member.FromID, Visibility: graphstore.VisibilityProject,
				State: graphstore.StateLive, Project: "CORE", MadeBy: alice, MadeAt: member.At, SourceEvent: graphstore.NoEvent,
			})
			return member, err
		})
		if err != nil {
			return err
		}
		if rows, err = tx.Query(ctx, `
			select r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
			from block_refs r join artifacts a on a.id = r.artifact_id where a.ref_key = $1
		`, refKey); err != nil {
			return err
		}
		links, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (graphstore.Tuple, error) {
			link := graphstore.Tuple{FromKind: refs.BlockNodeKind, Who: alice, SourceEvent: graphstore.NoEvent, Asserted: true}
			var kind string
			err := row.Scan(&link.FromID, &kind, &link.ToKind, &link.ToID, &link.At, &link.LegacySourceSeq)
			link.Kind = graphstore.SchemaLink(kind)
			return link, err
		})
		if err != nil {
			return err
		}
		if err := graphstore.Write(ctx, tx, nodes, append(tuples, links...)); err != nil {
			return err
		}
		for _, statement := range []string{
			`update document_blocks d set node_kind = $2, node_address = d.node_id from artifacts a where a.id = d.artifact_id and a.ref_key = $1`,
			`update block_refs r set node_kind = $2, node_address = r.from_node from artifacts a where a.id = r.artifact_id and a.ref_key = $1`,
		} {
			if _, err := tx.Exec(ctx, statement, refKey, refs.BlockNodeKind); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("write the store's rows of the blocks of %s: %v", refKey, err)
	}
}

func requireTheIndexStampedTheOtherDocuments(t *testing.T, database *store.Store) {
	t.Helper()
	for _, held := range []struct{ table, refKey string }{
		{"document_blocks", "CORE-1/target"},
		{"document_blocks", "CORE-1/plan"},
		{"block_refs", "CORE-1/plan"},
	} {
		var rows, stamped int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*), count(*) filter (where r.node_kind is not null and r.node_address is not null)
			from `+held.table+` r join artifacts a on a.id = r.artifact_id
			where a.ref_key = $1
		`, held.refKey).Scan(&rows, &stamped); err != nil {
			t.Fatalf("read the %s rows of %s: %v", held.table, held.refKey, err)
		}
		if rows == 0 || stamped != rows {
			t.Errorf("%s holds %d %s row(s), %d of them naming the node the block index stamped, want some and every one",
				held.refKey, rows, held.table, stamped)
			continue
		}
		t.Logf("%s holds %d %s row(s), each naming its node", held.refKey, rows, held.table)
	}
}

func writeAsThePreviousRelease(t *testing.T, database *store.Store, fixture graphEdgeFixture) []graphEdge {
	t.Helper()
	ctx := context.Background()
	comment := scanGraphEdgeFixture(t, database, "the previous release's comment", `
		insert into comments (artifact_id, author, body)
		values ($1::uuid, '{"kind":"user","id":"alice"}', 'written by the previous release')
		returning id::text
	`, fixture.plan)
	if _, err := database.Pool.Exec(ctx, `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		values ($1::uuid, 'r1', 'CORE-1/target#r1', 'issue', 'CORE-2', 'mentions', 2)
	`, fixture.target); err != nil {
		t.Fatalf("write the previous release's block reference: %v", err)
	}
	return []graphEdge{
		{"comment", comment, "owned_by", "artifact", "CORE-1/plan"},
		{refs.BlockNodeKind, "CORE-1/target#r1", "mentions", "issue", "CORE-2"},
	}
}

func rollBackAsThePreviousRelease(t *testing.T, database *store.Store, fixture graphEdgeFixture) (deleted, rewritten []graphEdge) {
	t.Helper()
	ctx := context.Background()
	var paragraphs []string
	rows, err := database.Pool.Query(ctx, `
		delete from document_blocks d using artifacts a
		where a.id = d.artifact_id and a.ref_key = 'CORE-1/target' and d.type = 'paragraph'
		  and d.parent_block_id is null and d.node_kind is not null
		returning d.node_id
	`)
	if err == nil {
		paragraphs, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil || len(paragraphs) != 1 {
		t.Fatalf("delete the target's paragraph: deleted %v, %v; want its one stamped row", paragraphs, err)
	}
	cites, inner := paragraphOf(t, database, "t1"), paragraphOf(t, database, "inner")
	if tag, err := database.Pool.Exec(ctx, `
		delete from block_refs where from_node = $1 and kind = 'mentions' and to_kind = 'issue' and to_id = 'CORE-2'
		  and node_kind is not null
	`, cites); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("delete the mention of CORE-2 out of t1's paragraph: %d rows, %v", tag.RowsAffected(), err)
	}
	if tag, err := database.Pool.Exec(ctx, `delete from comments where id = $1::uuid and node_kind is not null`, fixture.anchored); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("delete the anchored comment: %d rows, %v", tag.RowsAffected(), err)
	}
	rewriteAsThePreviousRelease(t, database, "the plan's outer block", "document_blocks", `node_id = $1`, "CORE-1/plan#outer")
	rewriteAsThePreviousRelease(t, database, "the mention out of the inner block's paragraph", "block_refs",
		`from_node = $1 and kind = 'mentions' and to_kind = 'issue' and to_id = 'CORE-2'`, inner)
	deleted = []graphEdge{
		{refs.BlockNodeKind, paragraphs[0], "part_of", "artifact", "CORE-1/target"},
		{refs.BlockNodeKind, cites, "mentions", "issue", "CORE-2"},
		{"comment", fixture.anchored, "anchored_to", "artifact", "CORE-1/plan"},
	}
	rewritten = []graphEdge{
		{refs.BlockNodeKind, "CORE-1/plan#outer", "part_of", "artifact", "CORE-1/plan"},
		{refs.BlockNodeKind, inner, "mentions", "issue", "CORE-2"},
	}
	return deleted, rewritten
}

func paragraphOf(t *testing.T, database *store.Store, parent string) string {
	t.Helper()
	return scanGraphEdgeFixture(t, database, "the paragraph of the plan's "+parent, `
		select d.node_id from document_blocks d join artifacts a on a.id = d.artifact_id
		where a.ref_key = 'CORE-1/plan' and d.parent_block_id = $1 and d.type = 'paragraph'
	`, parent)
}

func rewriteAsThePreviousRelease(t *testing.T, database *store.Store, what, table, key string, args ...any) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the rewrite of %s: %v", what, err)
	}
	defer tx.Rollback(ctx)
	unset := "node_kind = null, node_address = null, created_at = clock_timestamp()"
	if table == "document_blocks" {
		unset += ", parent_block_id = null"
	}
	for _, statement := range []struct {
		sql   string
		bound bool
	}{
		{`create temp table rewritten on commit drop as select * from ` + table + ` where ` + key + ` and node_kind is not null`, true},
		{`delete from ` + table + ` where ` + key, true},
		{`update rewritten set ` + unset, false},
		{`insert into ` + table + ` select * from rewritten`, false},
	} {
		var bound []any
		if statement.bound {
			bound = args
		}
		tag, err := tx.Exec(ctx, statement.sql, bound...)
		if err != nil {
			t.Fatalf("rewrite %s: %s: %v", what, statement.sql, err)
		}
		if !strings.HasPrefix(statement.sql, "create") && tag.RowsAffected() != 1 {
			t.Fatalf("rewrite %s: %s touched %d rows, want the one", what, statement.sql, tag.RowsAffected())
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the rewrite of %s: %v", what, err)
	}
}

const (
	graphEdgeTarget = ":::requirement{#r1}\nThe view answers one row per edge.\n:::\n\n" +
		":::requirement{#r2}\nA requirement a later version retypes.\n:::\n\n" +
		"A paragraph of the target.\n\n" +
		":::check{#c1}\nThe view answers the risk's check.\n:::\n"

	graphEdgeRetyped = ":::requirement{#r1}\nThe view answers one row per edge.\n:::\n\n" +
		":::callout{#r2 kind=\"note\" title=\"\"}\nA requirement a later version retypes.\n:::\n\n" +
		"A paragraph of the target.\n\n" +
		":::check{#c1}\nThe view answers the risk's check.\n:::\n"

	graphEdgePlanPointers = ":::plan_task{#t1 serves=\"dispatch://CORE-1/artifact/target#b-r1\"}\n" +
		"Serve the requirement, after dispatch://CORE-2 and dispatch://CORE-1/artifact/target.\n:::\n\n" +
		":::plan_task{#t2 serves=\"dispatch://CORE-1/artifact/target#b-r2\"}\nServe the one that is retyped.\n:::\n\n" +
		"::::callout{#outer kind=\"note\" title=\"\"}\nOuter.\n\n" +
		":::callout{#inner kind=\"note\" title=\"\"}\nInner, after dispatch://CORE-2.\n:::\n\n::::\n"

	graphEdgePlanWhole = graphEdgePlanPointers + "\n" +
		":::callout{#revive kind=\"note\" title=\"\"}\nA block a version drops and another brings back, citing dispatch://CORE-2.\n:::\n\n" +
		":::callout{#dropped kind=\"note\" title=\"\"}\nA block a version drops for good, citing dispatch://CORE-2.\n:::\n"

	graphEdgePlanRestored = graphEdgePlanPointers + "\n" +
		":::callout{#revive kind=\"note\" title=\"\"}\nA block a version drops and another brings back, citing dispatch://CORE-2.\n:::\n"

	graphEdgeLegacy = "::::callout{#held kind=\"note\" title=\"\"}\nA block that holds another.\n\n" +
		":::callout{#inside kind=\"note\" title=\"\"}\nInside, after dispatch://CORE-2.\n:::\n\n::::\n"
)

const graphEdgeLegacyRefKey = "CORE-1/legacy"

type graphEdgeFixture struct {
	target, plan, anchored string
	stored                 []graphEdgeRow
}

func seedGraphEdgeFixture(t *testing.T, database *store.Store, service *Service) graphEdgeFixture {
	t.Helper()
	ctx := context.Background()
	target := createOwedDocument(t, database, service, "CORE-1", "", "target", graphEdgeTarget, "")
	settle(t, database, target)
	if ticks := drainBlockIndex(t, service, "the target document"); ticks == 0 {
		t.Fatal("the fixture indexed no document")
	}
	plan := createOwedDocument(t, database, service, "CORE-1", "", "plan", graphEdgePlanWhole, "")
	settle(t, database, plan)
	if ticks := drainBlockIndex(t, service, "the document that points at it"); ticks == 0 {
		t.Fatal("the fixture indexed no document holding a pointer")
	}

	legacy := createOwedDocument(t, database, service, "CORE-1", "", "legacy", graphEdgeLegacy, "")
	settle(t, database, legacy)
	if ticks := drainBlockIndex(t, service, "the document the store is unwritten of"); ticks == 0 {
		t.Fatal("the fixture indexed no document to unwrite the store of")
	}

	writeVersionAsAnOlderBuild(t, database, service, target, "target.md", graphEdgeRetyped)
	if ticks := drainBlockIndex(t, service, "the version that retypes r2"); ticks == 0 {
		t.Fatal("the version that retypes r2 was not indexed")
	}

	writeVersionAsAnOlderBuild(t, database, service, plan, "plan.md", graphEdgePlanPointers)
	if ticks := drainBlockIndex(t, service, "the version that drops two blocks"); ticks == 0 {
		t.Fatal("the version that drops two blocks was not indexed")
	}
	writeVersionAsAnOlderBuild(t, database, service, plan, "plan.md", graphEdgePlanRestored)
	if ticks := drainBlockIndex(t, service, "the version that brings one back"); ticks == 0 {
		t.Fatal("the version that brings one back was not indexed")
	}

	requireTheRestoredBlockIsLive(t, database, "CORE-1/plan", "revive")

	var gone, live int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) filter (where state = 'gone'), count(*) filter (where state = 'live')
		from graph_nodes where kind = $1
	`, refs.BlockNodeKind).Scan(&gone, &live); err != nil {
		t.Fatalf("count the block nodes: %v", err)
	}
	if gone == 0 || live == 0 {
		t.Fatalf("the fixture left %d gone and %d live block nodes; it must hold both", gone, live)
	}
	var pointers int
	if err := database.Pool.QueryRow(ctx,
		`select count(*) from block_refs where to_types is not null`).Scan(&pointers); err != nil {
		t.Fatalf("count the pointers: %v", err)
	}
	if pointers != 2 {
		t.Fatalf("the fixture stored %d pointers with targets; want the two plan_task serves rows", pointers)
	}

	owner := scanGraphEdgeFixture(t, database, "the owned comment", `
		insert into comments (artifact_id, author, body)
		values ($1::uuid, '{"kind":"user","id":"alice"}', 'owned by the plan')
		returning id::text
	`, plan)
	anchored := scanGraphEdgeFixture(t, database, "the anchored comment", `
		insert into comments (issue_key, author, body, anchor)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'anchored on the plan', jsonb_build_object('artifact_id', $1::text))
		returning id::text
	`, plan)
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (artifact_id, author, body, reply_to)
		values ($1::uuid, '{"kind":"user","id":"alice"}', 'a reply', $2::uuid)
	`, plan, owner); err != nil {
		t.Fatalf("write the reply: %v", err)
	}
	stored := writeTheStoreClass(t, database)
	return graphEdgeFixture{target: target, plan: plan, anchored: anchored, stored: stored}
}

var graphEdgeStoredAt = time.Date(2026, time.November, 16, 9, 0, 0, 0, time.UTC)

const (
	graphEdgeConstrained = "CORE-1/target#r1"
	graphEdgeChecked     = "CORE-1/target#c1"
)

func writeTheStoreClass(t *testing.T, database *store.Store) []graphEdgeRow {
	t.Helper()
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	const (
		lens       = "5a1e0000-0000-4000-8000-000000000001"
		trigger    = "5a1e0000-0000-4000-8000-000000000002"
		risk       = "5a1e0000-0000-4000-8000-000000000003"
		constraint = "5a1e0000-0000-4000-8000-000000000004"
		run        = "5a1e0000-0000-4000-8000-000000000005"
	)
	var nodes []graphstore.Node
	for _, node := range [][2]string{
		{graphstore.KindLens, lens}, {graphstore.KindLens, trigger}, {graphstore.KindRisk, risk},
		{graphstore.KindConstraint, constraint}, {graphstore.KindInteraction, run},
	} {
		nodes = append(nodes, graphstore.Node{
			Type: graphseedtest.Type(node[0], node[0]), ID: node[1],
			Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, Project: "CORE",
			MadeAt: graphEdgeStoredAt, MadeBy: alice, SourceEvent: graphstore.NoEvent,
		})
	}
	authorKind, author, named := graphstore.AuthorOf(alice)
	if !named {
		t.Fatalf("alice names no author node: %#v", alice)
	}
	edges := []graphEdge{
		{graphstore.KindLens, trigger, graphstore.TuplePartOf, "issue", "CORE-1"},
		{graphstore.KindLens, lens, graphstore.TuplePartOf, "issue", "CORE-1"},
		{graphstore.KindLens, lens, graphstore.TupleAuthoredBy, authorKind, author},
		{graphstore.KindLens, lens, graphstore.TupleHasKind, graphstore.KindLensKind, "pre-mortem"},
		{graphstore.KindLens, lens, graphstore.TupleTriggeredBy, graphstore.KindLens, trigger},
		{graphstore.KindLens, lens, graphstore.TupleChangedByRun, graphstore.KindInteraction, run},
		{refs.BlockNodeKind, graphEdgeConstrained, graphstore.TupleConstrainedBy, graphstore.KindConstraint, constraint},
		{graphstore.KindRisk, risk, graphstore.TuplePreventedBy, refs.BlockNodeKind, graphEdgeChecked},
	}
	tuples := make([]graphstore.Tuple, 0, len(edges))
	rows := make([]graphEdgeRow, 0, len(edges))
	for _, edge := range edges {
		tuples = append(tuples, graphseedtest.Named(edge.kind, graphstore.Tuple{
			FromKind: edge.fromKind, FromID: edge.fromID, ToKind: edge.toKind, ToID: edge.toID,
			At: graphEdgeStoredAt, Who: alice, SourceEvent: graphstore.NoEvent, Asserted: true,
		}))
		rows = append(rows, graphEdgeRow{
			fromKind: edge.fromKind, fromID: edge.fromID, kind: edge.kind, toKind: edge.toKind, toID: edge.toID,
			createdAt: graphEdgeStoredAt,
		})
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the store's own relations: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
		t.Fatalf("write the store's own relations: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the store's own relations: %v", err)
	}
	for _, row := range rows {
		if !storeClass(row) {
			t.Fatalf("the fixture states %s as of the class store, which the view's rule does not read it as", row)
		}
	}
	return append(rows, seededStoreClass(t, database)...)
}

func seededStoreClass(t *testing.T, database *store.Store) []graphEdgeRow {
	t.Helper()
	seeded, err := database.Pool.Query(context.Background(), `
		select from_id, to_id, at from graph_tuples
		where from_kind = $1 and kind = $2 and to_kind = $3 and asserted
		order by from_id`, graphstore.KindLensKind, graphstore.TupleConstrainedBy, graphstore.KindConstraint)
	if err != nil {
		t.Fatalf("read the lens catalogue's seeded sources: %v", err)
	}
	defer seeded.Close()
	var rows []graphEdgeRow
	for seeded.Next() {
		row := graphEdgeRow{fromKind: graphstore.KindLensKind, kind: graphstore.TupleConstrainedBy, toKind: graphstore.KindConstraint}
		if err := seeded.Scan(&row.fromID, &row.toID, &row.createdAt); err != nil {
			t.Fatalf("read a seeded source of the lens catalogue: %v", err)
		}
		rows = append(rows, row)
	}
	if err := seeded.Err(); err != nil {
		t.Fatalf("read the lens catalogue's seeded sources: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("the migrated store holds no constrained_by tuple of the lens catalogue, which its migrations seed")
	}
	return rows
}

func writeVersionAsAnOlderBuild(t *testing.T, database *store.Store, service *Service, artifactID, name, markdown string) {
	t.Helper()
	ctx := context.Background()
	browserReplaceText(t, service, artifactID, markdown, model.Actor{Kind: "user", ID: "alice"})
	waitForLandedAppends(t, service, artifactID)
	live, _, err := service.TextWithBlocks(ctx, artifactID)
	if err != nil {
		t.Fatalf("read the live text of %s: %v", artifactID, err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the version: %v", err)
	}
	defer tx.Rollback(ctx)
	var number int
	if err := tx.QueryRow(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select $1, max(number) + 1, $2, '[{"kind":"user","id":"alice"}]' from artifact_versions where artifact_id = $1
		returning number
	`, artifactID, live).Scan(&number); err != nil {
		t.Fatalf("write the version of %s: %v", artifactID, err)
	}
	appendDocumentEvent(t, ctx, tx, "artifact.version", versionEventPayload(t, artifactID, name, number))
	if _, err := tx.Exec(ctx, `delete from doc_settlements_pending where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("settle %s: %v", artifactID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the version of %s: %v", artifactID, err)
	}
}

func scanGraphEdgeFixture(t *testing.T, database *store.Store, what, statement string, args ...any) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(), statement, args...).Scan(&id); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return id
}

// The three arms over an ask's relations answer each row once, from the arm the row itself
// decides: the asks arms of anchored_to and owned_by and the
// ask_followers arm of followed_by answer only the rows whose node_kind is null, and the tuple arm
// answers those relations from an ask's node only while the asks row, or the ask_followers row of
// that ask and that session, carries the node.
//
// It is TestGraphEdgesLosesEveryArmOverAMovedKind's reading over the asks and their followers:
// every reading reads the whole view, projectedGraphEdges over the same rows, each of the seven
// moved arms and the tuple arm on their own, and holds the whole view to projectedGraphEdges row
// for row, each row of a moved kind to exactly one arm, decided by its own projection row, the rows
// of the class `store` to the lens catalogue's seeded sources, which are the only ones this fixture
// holds (seededStoreClass), and refs.BacklinkCounts, for every node kind, to what the count
// statement answers over the same rows (requireBacklinkCountsOfTheProjectionRows).
//
// The readings, in order. Three asks and two followers written as a build of an earlier release
// wrote them, naming no node, come from the three old arms, each of which answers rows of its own,
// while the two asks this release opens (asks.Open), whose rows and whose authors' follower rows
// it marks, come from the tuple arm alone. An ask and a follower then written naming no node come
// from their old arms alone. Then the rollback, as a build of the previous release does it,
// retracting nothing in the store: a marked ask (with its follower row) deleted answers from no
// arm, and a marked follower row deleted and written again naming no node answers once, from the
// old arm.
//
// Each case fails when its arm's marker test is taken out of the view: an old arm without its
// `node_kind is null` answers a marked row beside the tuple arm, and a tuple arm without its join
// to asks or ask_followers answers a deleted row.
// If this test fails because it is brittle, delete it.
func TestTheAsksArmsAnswerEachRowOnce(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)

	read := readGraphEdgesArms(t, database)
	if want := armRelations(graphEdgesArms); !slices.Equal(armRelations(read), want) {
		t.Fatalf("graph_edges reads %v; this test declares %v", armRelations(read), want)
	}
	asked := movedArms(t, read, askArmsDeletedBy, 3)
	moved := append(movedArms(t, read, movedArmsDeletedBy, 4), asked...)
	firstAsked := len(moved) - len(asked)
	membership, tuple := membershipArm(t, read), tupleArm(t, read)
	createProjectedGraphEdges(t, database, read)

	fixture := seedAskArmsFixture(t, database, service)
	stored := seededStoreClass(t, database)
	before := readEachArm(t, database, "beside marked rows", moved, membership, tuple, stored)
	for index, arm := range asked {
		if len(before.arms[firstAsked+index]) == 0 {
			t.Errorf("arm %d (%s, %s) answers no row, want the rows that name no node", arm.place, arm.relation, arm.renders)
		}
	}
	for _, edge := range fixture.made {
		if view, arms, tupled := before.answering(edge); view != 1 || tupled != 1 || slices.ContainsFunc(arms, func(n int) bool { return n != 0 }) {
			t.Errorf("the view answers %s, which this release's writer marked, %d times (the moved arms %v, the tuple arm %d); want once, from the tuple arm",
				edge, view, arms, tupled)
		}
	}
	for _, kind := range []string{"artifact", graphstore.KindSession} {
		if len(before.counts[kind]) == 0 {
			t.Errorf("the %s backlink counts are empty, so their comparison with the projection rows proves nothing", kind)
		}
	}

	written := writeAsksAsThePreviousRelease(t, database, fixture)
	beside := readEachArm(t, database, "beside rows the previous release wrote", moved, membership, tuple, stored)
	for _, edge := range written {
		requireAnsweredOnceByItsOldArm(t, "a row the previous release wrote", beside, moved, edge)
	}

	deleted, rewritten := rollBackAsksAsThePreviousRelease(t, database, fixture)
	rolledBack := readEachArm(t, database, "after the rollback", moved, membership, tuple, stored)
	for _, edge := range deleted {
		if view, arms, tupled := rolledBack.answering(edge); view != 0 || tupled != 0 || slices.ContainsFunc(arms, func(n int) bool { return n != 0 }) {
			t.Errorf("after the rollback the view answers the deleted row %s %d times (the moved arms %v, the tuple arm %d), want no arm: a build of the previous release deleted it",
				edge, view, arms, tupled)
		}
	}
	for _, edge := range rewritten {
		requireAnsweredOnceByItsOldArm(t, "a row the previous release deleted and wrote again", rolledBack, moved, edge)
	}
}

type askArmsFixture struct {
	document, runbook                         string
	anchored, owned, block, created, runbooks string
	made                                      []graphEdge
}

const (
	askArmsSession    = "session-legacy"
	createdAskSession = "session-made"
)

func seedAskArmsFixture(t *testing.T, database *store.Store, service *Service) askArmsFixture {
	t.Helper()
	ctx := context.Background()
	var fixture askArmsFixture
	fixture.document = createOwedDocument(t, database, service, "CORE-1", "", "choices", "Choices.\n", "")
	settle(t, database, fixture.document)
	fixture.runbook = scanGraphEdgeFixture(t, database, "the project's document", `
		insert into artifacts (project_key, slug, name, kind, is_primary, created_by)
		values ('CORE', 'runbook', 'runbook.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text
	`)
	fixture.anchored = scanGraphEdgeFixture(t, database, "the anchored ask", `
		insert into asks (issue_key, author, question, anchor)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Anchored on the document?', jsonb_build_object('artifact_id', $1::text))
		returning id::text
	`, fixture.document)
	fixture.owned = scanGraphEdgeFixture(t, database, "the owned ask", `
		insert into asks (artifact_id, author, question)
		values ($1::uuid, '{"kind":"user","id":"alice"}', 'Owned by the runbook?')
		returning id::text
	`, fixture.runbook)
	fixture.block = scanGraphEdgeFixture(t, database, "the block ask", `
		insert into asks (issue_key, author, question, block_id, block_artifact_id)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Held by the document?', 'legacy-block', $1::uuid)
		returning id::text
	`, fixture.document)
	for _, ask := range []string{fixture.anchored, fixture.owned} {
		if _, err := database.Pool.Exec(ctx, `insert into ask_followers (ask_id, session_id) values ($1::uuid, $2)`, ask, askArmsSession); err != nil {
			t.Fatalf("follow ask %s as the release before follows it: %v", ask, err)
		}
	}

	issue := "CORE-1"
	author := model.Actor{Kind: "session", ID: createdAskSession}
	fixture.created = openGraphAsk(t, service, fixture.document, asks.New{
		IssueKey: &issue, Author: author, Kind: "question", Question: "Opened by this release?", Options: []model.AskOption{}, Urgency: "med",
		Block: &asks.Block{ID: "made", Document: model.AskBlockArtifact{ID: fixture.document, Slug: "choices"}}, Project: "CORE",
	})
	fixture.runbooks = openGraphAsk(t, service, fixture.runbook, asks.New{
		ArtifactID: &fixture.runbook, Author: author, Kind: "question", Question: "Owned by the runbook too?", Options: []model.AskOption{}, Urgency: "med", Project: "CORE",
	})
	documentKey := scanGraphEdgeFixture(t, database, "the document's address", `select ref_key from artifacts where id = $1::uuid`, fixture.document)
	fixture.made = []graphEdge{
		{graphstore.KindAsk, fixture.created, graphstore.TupleAnchoredTo, graphstore.KindArtifact, documentKey},
		{graphstore.KindAsk, fixture.created, graphstore.TupleFollowedBy, graphstore.KindSession, createdAskSession},
		{graphstore.KindAsk, fixture.runbooks, graphstore.TupleOwnedBy, graphstore.KindArtifact, "CORE/runbook"},
		{graphstore.KindAsk, fixture.runbooks, graphstore.TupleFollowedBy, graphstore.KindSession, createdAskSession},
	}
	return fixture
}

func openGraphAsk(t *testing.T, service *Service, document string, new asks.New) string {
	t.Helper()
	var id string
	if err := joinedWrite(service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		unsent, lock, err := lockedAsks(ctx, tx, document)
		if err != nil {
			return err
		}
		ask, event, err := asks.Open(ctx, unsent, lock, new)
		if err != nil {
			return err
		}
		id = ask.ID
		return appendAskEvent(ctx, tx, service.events, event)
	}); err != nil {
		t.Fatalf("open the ask %q: %v", new.Question, err)
	}
	return id
}

func writeAsksAsThePreviousRelease(t *testing.T, database *store.Store, fixture askArmsFixture) []graphEdge {
	t.Helper()
	later := scanGraphEdgeFixture(t, database, "the previous release's ask", `
		insert into asks (artifact_id, author, question)
		values ($1::uuid, '{"kind":"user","id":"alice"}', 'Written by the previous release?')
		returning id::text
	`, fixture.runbook)
	if _, err := database.Pool.Exec(context.Background(), `insert into ask_followers (ask_id, session_id) values ($1::uuid, $2)`, later, askArmsSession); err != nil {
		t.Fatalf("follow the previous release's ask: %v", err)
	}
	return []graphEdge{
		{graphstore.KindAsk, later, graphstore.TupleOwnedBy, graphstore.KindArtifact, "CORE/runbook"},
		{graphstore.KindAsk, later, graphstore.TupleFollowedBy, graphstore.KindSession, askArmsSession},
	}
}

func rollBackAsksAsThePreviousRelease(t *testing.T, database *store.Store, fixture askArmsFixture) (deleted, rewritten []graphEdge) {
	t.Helper()
	ctx := context.Background()
	if tag, err := database.Pool.Exec(ctx, `delete from asks where id = $1::uuid and node_kind is not null`, fixture.runbooks); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("delete the owned ask: %d rows, %v", tag.RowsAffected(), err)
	}
	if tag, err := database.Pool.Exec(ctx, `delete from ask_followers where ask_id = $1::uuid and session_id = $2 and node_kind is not null`,
		fixture.created, createdAskSession); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("delete the ask block's follower as the previous release deletes it: %d rows, %v", tag.RowsAffected(), err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into ask_followers (ask_id, session_id, since) values ($1::uuid, $2, clock_timestamp())`,
		fixture.created, createdAskSession); err != nil {
		t.Fatalf("write the ask block's follower again as the previous release writes it: %v", err)
	}
	deleted = []graphEdge{
		{graphstore.KindAsk, fixture.runbooks, graphstore.TupleOwnedBy, graphstore.KindArtifact, "CORE/runbook"},
		{graphstore.KindAsk, fixture.runbooks, graphstore.TupleFollowedBy, graphstore.KindSession, createdAskSession},
	}
	rewritten = []graphEdge{
		{graphstore.KindAsk, fixture.created, graphstore.TupleFollowedBy, graphstore.KindSession, createdAskSession},
	}
	return deleted, rewritten
}

func requireTheRestoredBlockIsLive(t *testing.T, database *store.Store, refKey, blockID string) {
	t.Helper()
	ctx := context.Background()
	address := refKey + "#" + blockID
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, refs.BlockNodeKind, address)
	if err != nil || !held {
		t.Fatalf("read the node of the restored block %s: held %t, %v", address, held, err)
	}
	if node.State != graphstore.StateLive {
		t.Errorf("the restored block %s is %s, want %s", address, node.State, graphstore.StateLive)
	}
	history, err := graphstore.History(ctx, database.Pool, refs.BlockNodeKind, address, graphstore.AttributeState)
	if err != nil {
		t.Fatalf("read the state history of %s: %v", address, err)
	}
	states := make([]string, 0, len(history))
	for _, stated := range history {
		states = append(states, stated.ToID)
	}
	gone := slices.Index(states, graphstore.StateGone)
	if gone < 0 || states[len(states)-1] != graphstore.StateLive {
		t.Errorf("the restored block %s states %v, want gone once a version dropped it and live last, once one brought it back",
			address, states)
	}
	var nodeKind, nodeAddress *string
	if err := database.Pool.QueryRow(ctx, `
		select d.node_kind, d.node_address from document_blocks d join artifacts a on a.id = d.artifact_id
		where a.ref_key = $1 and d.block_id = $2
	`, refKey, blockID).Scan(&nodeKind, &nodeAddress); err != nil {
		t.Fatalf("read the row of the restored block %s: %v", address, err)
	}
	if nodeKind == nil || nodeAddress == nil || *nodeKind != refs.BlockNodeKind || *nodeAddress != address {
		t.Errorf("the row of the restored block %s names node %s/%s, want %s/%s", address,
			deref(nodeKind), deref(nodeAddress), refs.BlockNodeKind, address)
	}
	t.Logf("the restored block %s is %s, its state history %v, and its row names it", address, node.State, states)
}

func deref(text *string) string {
	if text == nil {
		return "null"
	}
	return *text
}
