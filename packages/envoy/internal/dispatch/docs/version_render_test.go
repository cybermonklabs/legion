package docs

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// renderWho writes the render rig's tuples and reads its renders.
var renderWho = model.Actor{Kind: "user", ID: "alice"}

// The blocks of the render rig's spec, each as its text value holds it: the whole slice of the
// block, its children included and the blank line after it left out (D9 of the issue-tree plan).
// The memo is the issue's first child; the two criteria are authored nodes at the top; the two
// requirements are authored nodes under the first criterion in the tree, ranked 1a and 1B there,
// and in the text they stand after the second criterion, at the text ranks 1na and 1nB, which byte
// order takes B first; the box is a callout whose text holds the inner callout, a node placed by
// the text under it; the closing paragraph is the last top-level block. The check is a block of
// the Verification document under the first requirement, which no render of the spec takes. The
// intruder is a paragraph a test dates before the version written before the cutover.
const (
	renderMemo     = ":::callout{#memo kind=\"note\" title=\"\"}\nThe memo says why.\n:::"
	renderK1       = ":::criterion{#k1}\nI want the urgent list.\n:::"
	renderR1       = ":::requirement{#r1}\nAn urgent ask comes first.\n:::"
	renderR1Edited = ":::requirement{#r1}\nAn urgent ask comes first, always.\n:::"
	renderR2       = ":::requirement{#r2}\nAn ask keeps its urgency.\n:::"
	renderK2       = ":::criterion{#k2}\nI want it quick.\n:::"
	renderInner    = ":::callout{#inner kind=\"note\" title=\"\"}\nThe inner words.\n:::"
	renderBox      = "::::callout{#box kind=\"note\" title=\"\"}\nThe box holds:\n\n" + renderInner + "\n::::"
	renderP1       = "A closing paragraph."
	renderCheck    = ":::check{#c1}\nThe list reads the urgent asks first.\n:::"
	renderIntruder = "A paragraph dated before the cutover."
	// renderBefore is the version of the spec written before the cutover, which holds no row.
	renderBefore = "The words of the spec before the cutover.\n"
)

// joinRenderings is the rendering of the top-level renderings given, each joined to the next by
// one blank line, and the document's last line ended.
func joinRenderings(renderings ...string) string { return strings.Join(renderings, "\n\n") + "\n" }

// renderRig is the store the render steps share: DOC-1, converted into its room, whose spec a
// real settlement writes; DOC-2, converted too, whose spec's blocks are written as tuples straight
// into the store, version 2 of it written before the cutover and version 3 after, from the tree;
// and DOC-9, an issue that has not converted, whose blocks stand as the release before this one
// stores them.
type renderRig struct {
	database *store.Store
	settled  issueRoom
	room     issueRoom
	// tree is the ref_key of DOC-2's tree artifact, which the blocks of its room are addressed
	// under, and spec the ref_key of its spec, which each block's in_document names.
	tree, spec string
	// before is when version 2, the version before the cutover, was written; first the bytes the
	// first render of version 3 answered, and digest the digest of its record.
	before        time.Time
	first, digest string
	// settledRows is how many version_renders rows DOC-1's settlement left: the rows its room pass
	// recorded for the newest version of each of DOC-1's query documents, which the census of the
	// rendered versions reads beside DOC-2's.
	settledRows int64
}

// address is the store address of block id of DOC-2's room.
func (r *renderRig) address(id string) string { return r.tree + "#" + id }

// now is the database's clock, clock_timestamp(), which dates every tuple the rig writes, so the
// order of the rig's writes and of the versions' times is the database's own.
func (r *renderRig) now(t *testing.T) time.Time {
	t.Helper()
	var at time.Time
	if err := r.database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&at); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return at
}

// write appends tuples straight into the store, in one transaction.
func (r *renderRig) write(t *testing.T, tuples ...graphstore.Tuple) {
	t.Helper()
	if err := pgx.BeginFunc(context.Background(), r.database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(context.Background(), tx, nil, tuples)
	}); err != nil {
		t.Fatalf("write %+v: %v", tuples, err)
	}
}

// relation is a tuple out of block id of DOC-2's room, at.
func (r *renderRig) relation(id, kind, toKind, toID string, asserted bool, at time.Time) graphstore.Tuple {
	return graphstore.Tuple{
		FromKind: refs.BlockNodeKind, FromID: r.address(id), Kind: kind, ToKind: toKind, ToID: toID,
		At: at, Who: renderWho, SourceEvent: graphstore.NoEvent, Asserted: asserted,
	}
}

// value is the value tuple of attribute on block id of DOC-2's room, at.
func (r *renderRig) value(id, attribute, value string, at time.Time) graphstore.Tuple {
	return r.relation(id, attribute, graphstore.KindValue, value, true, at)
}

// block is every tuple a pass states of block id of document, at: its in_document, its part_of
// to parent, its rank, its text_parent to textParent, its text_rank, its text and its placement.
func (r *renderRig) block(id, document string, parent, textParent refs.Target, rank, textRank, text, placement string, at time.Time) []graphstore.Tuple {
	return []graphstore.Tuple{
		r.relation(id, refs.TupleInDocument, graphstore.KindArtifact, document, true, at),
		r.relation(id, graphstore.TuplePartOf, parent.Kind, parent.ID, true, at),
		r.value(id, refs.AttributeRank, rank, at),
		r.relation(id, refs.TupleTextParent, textParent.Kind, textParent.ID, true, at),
		r.value(id, refs.AttributeTextRank, textRank, at),
		r.value(id, graphstore.AttributeText, text, at),
		r.value(id, refs.AttributePlacement, placement, at),
	}
}

// document is the node of DOC-2's spec, the text parent of each of its top-level blocks.
func (r *renderRig) document() refs.Target {
	return refs.Target{Kind: graphstore.KindArtifact, ID: r.spec}
}

// issue is DOC-2's node, and under the block id of its room.
func (r *renderRig) issue() refs.Target {
	return refs.Target{Kind: graphstore.KindIssue, ID: r.room.issue}
}
func (r *renderRig) under(id string) refs.Target {
	return refs.Target{Kind: refs.BlockNodeKind, ID: r.address(id)}
}

// renderVersion is RenderVersion of version number of artifactID.
func (r *renderRig) renderVersion(t *testing.T, artifactID string, number int) Rendering {
	t.Helper()
	rendering, err := RenderVersion(context.Background(), r.database.Pool, renderWho, artifactID, number)
	if err != nil {
		t.Fatalf("render version %d of %s: %v", number, artifactID, err)
	}
	return rendering
}

// renderAt is RenderAt of artifactID as of at.
func (r *renderRig) renderAt(t *testing.T, artifactID string, at time.Time) Rendering {
	t.Helper()
	rendering, err := RenderAt(context.Background(), r.database.Pool, renderWho, artifactID, at)
	if err != nil {
		t.Fatalf("render %s as of %s: %v", artifactID, at, err)
	}
	return rendering
}

// requireVersionFromTree fails unless version 3 of the spec, which stores its first render, renders
// from the tree as want, naming the first byte that differs.
func (r *renderRig) requireVersionFromTree(t *testing.T, what, want string) {
	t.Helper()
	if got := r.renderVersion(t, r.room.spec, 3); got.Source != RenderedFromTree || got.Markdown != want {
		t.Errorf("the render of %s@v3 differs from its stored bytes from byte %d %s: it renders %q from %q, want %q from the tree",
			r.spec, firstDifference(got.Markdown, want), what, got.Markdown, got.Source, want)
	}
}

// requireHead fails unless the spec, rendered as of the database's clock now, reads want.
func (r *renderRig) requireHead(t *testing.T, what, want string) {
	t.Helper()
	if got := r.renderAt(t, r.room.spec, r.now(t)); got.Source != RenderedFromTree || got.Markdown != want {
		t.Errorf("%s: the head renders %q from %q, want %q from the tree", what, got.Markdown, got.Source, want)
	}
}

// versionDigest is artifact_version_text_sha256 of version number of artifactID.
func (r *renderRig) versionDigest(t *testing.T, artifactID string, number int) string {
	t.Helper()
	var digest *string
	if err := r.database.Pool.QueryRow(context.Background(), `select artifact_version_text_sha256($1::uuid, $2)`, artifactID, number).Scan(&digest); err != nil {
		t.Fatalf("read the digest of version %d of %s: %v", number, artifactID, err)
	}
	if digest == nil {
		return ""
	}
	return *digest
}

// writeVersionFromTree writes version number of the spec in tx as this build's version write
// writes one: the spec rendered as of the head's cut, stored as the version's markdown, and its
// version_renders row holding the digest of the spec's record read at that cut. It answers the
// rendering and the record.
func (r *renderRig) writeVersionFromTree(t *testing.T, tx pgx.Tx, number int) (Rendering, QueryRecord) {
	t.Helper()
	ctx := context.Background()
	cut, err := refs.HeadCut(ctx, tx)
	if err != nil {
		t.Fatalf("read the head's cut: %v", err)
	}
	rendering, err := RenderAt(ctx, tx, renderWho, r.room.spec, cut.At)
	if err != nil {
		t.Fatalf("render the spec at the head: %v", err)
	}
	record, err := ReadQueryRecord(ctx, tx, r.room.issue, graphstore.QuerySpec, cut)
	if err != nil {
		t.Fatalf("read the spec's record at the head: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, $2, $3, '[{"kind":"user","id":"alice"}]')`, r.room.spec, number, rendering.Markdown); err != nil {
		t.Fatalf("write version %d of the spec: %v", number, err)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		return QueueVersionRender(b, r.room.spec, number, record)
	}); err != nil {
		t.Fatalf("write the version_renders row of version %d: %v", number, err)
	}
	return rendering, record
}

// versionRows is how many artifact_versions and version_renders rows version number of the spec
// holds.
func (r *renderRig) versionRows(t *testing.T, q Queryer, number int) (versions, renders int) {
	t.Helper()
	if err := q.QueryRow(context.Background(), `
		select (select count(*) from artifact_versions where artifact_id = $1 and number = $2),
		       (select count(*) from version_renders where artifact_id = $1 and number = $2)`,
		r.room.spec, number).Scan(&versions, &renders); err != nil {
		t.Fatalf("count version %d's rows: %v", number, err)
	}
	return versions, renders
}

// writeUnconvertedIssue writes by SQL, as the release before this one stores them, the spec of
// DOC-9, an issue with no issue_trees row and no document_rooms row: one version, the rows of its
// two blocks in document_blocks and document_block_texts, and their nodes, which hold no text
// value; the document indexed at that version by a pass of rule 1, so it owes no index, and stated
// by no pass of rule 2. It answers how many block rows it wrote.
func writeUnconvertedIssue(t *testing.T, database *store.Store) int {
	t.Helper()
	ctx := context.Background()
	words := []string{"The first words of an issue that has not converted.", "Its second words."}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('DOC-9', 'DOC', 9, 'An issue that has not converted', '{"kind":"user","id":"alice"}', 'W')`); err != nil {
			return err
		}
		var id, refKey string
		if err := tx.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ('DOC-9', 'DOC', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
			returning id::text, ref_key`).Scan(&id, &refKey); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1, 1, $2, '[{"kind":"user","id":"alice"}]')`, id, joinRenderings(words...)); err != nil {
			return err
		}
		for index, text := range words {
			block := "u" + string(rune('1'+index))
			address := refKey + "#" + block
			if _, err := tx.Exec(ctx, `
				insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				values ('block', $1, 'block', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)`, address); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address)
				values ($1, $2, $3, 'paragraph', $4, $5, 1, now(), 'block', $3)`, id, block, address, reviewTextHash(text), text); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				insert into document_block_texts (artifact_id, block_id, version, text) values ($1, $2, 1, $3)`, id, block, text); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `
			insert into document_block_versions (artifact_id, version, store_version) values ($1, 1, 1)
			on conflict (artifact_id) do update
			set version = 1, store_version = 1, store_owed_at = null, stated_version = null, stated_rule = null`, id)
		return err
	}); err != nil {
		t.Fatalf("write the issue that has not converted: %v", err)
	}
	return len(words)
}

// writeQueryNode writes the node of the document slug of issue, in project, as the query node of
// query an issue born converted holds (graphstore.QueryNode, as api's create and upload write it),
// part of the issue, and names it on the document's row where that row stands: a version this
// build then writes of the document is a query version, holding its query's definition_version,
// which a query's record covers. A test that writes a document by SQL, which writes no node, calls
// it before the document's first version that should take a version_renders row.
func writeQueryNode(t *testing.T, database *store.Store, project, issue, slug, query string) {
	t.Helper()
	ctx := context.Background()
	refKey := graphstore.ArtifactRefKey(issue, project, "", slug)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		at, err := graphstore.StatementTime(ctx, tx, graphstore.KindArtifact, refKey)
		if err != nil {
			return err
		}
		node := graphstore.Created(graphstore.QueryNode(refKey, project, query, renderWho, at))
		facts := graphstore.AttributeFacts([]graphstore.Tuple{graphstore.ArtifactPartOf(refKey, issue, renderWho, at)}, node)
		if err := graphstore.Write(ctx, tx, []graphstore.Node{node}, facts); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			insert into artifact_nodes (artifact_id, node_kind, node_address)
			select id, $2, ref_key from artifacts where ref_key = $1
			on conflict (artifact_id) do update set node_kind = excluded.node_kind, node_address = excluded.node_address
		`, refKey, graphstore.KindArtifact)
		return err
	}); err != nil {
		t.Fatalf("write %s as the %s query's node: %v", refKey, query, err)
	}
}

// writeRoomQueryNodes writes the node of each of room's spec, Verification document and plan as
// the query node of its query (writeQueryNode), as an issue born converted holds them:
// createIssueRoom writes the rows by SQL with no node.
func writeRoomQueryNodes(t *testing.T, database *store.Store, room issueRoom) {
	t.Helper()
	writeQueryNode(t, database, "DOC", room.issue, "spec", graphstore.QuerySpec)
	writeQueryNode(t, database, "DOC", room.issue, model.ArtifactSlugVerification, graphstore.QueryVerification)
	writeQueryNode(t, database, "DOC", room.issue, model.ArtifactSlugPlan, graphstore.QueryPlan)
}

// A version this build's version write wrote renders again from the tree, in the text order its
// author wrote. The test writes a subtree of DOC-2's spec straight into the store, writes version
// 3 from it - its rendering and its version_renders row, holding the digest of the spec's record,
// in one transaction - and then, one change at a time, edits a requirement's text, re-parents
// another, re-orders the text of two top-level siblings and the tree ranks of two others, and
// retracts a paragraph's in_document, each dated after the version: the version renders its first
// bytes after each, the head renders each change that moves the text and none that moves only the
// tree, and two renders of the version at two times read one byte string. The render prints the
// document's text children, each once, by its text value, in increasing text_rank, a text_rank of
// a and one of B taking B first, byte for byte; it refuses to run where select 'a' < 'B' is false.
// A transaction rolled back leaves neither the version nor its row. The digest of a version with a
// row is its record's, and of one without its stored markdown's. A tuple dated before the version
// written before the cutover moves nothing of it, though the tree at its time holds that tuple; it
// moves the version that holds a row, which the census of the versions then reads as a difference;
// and with that row deleted the version answers its stored bytes and says so. A version whose
// markdown is null says it holds no bytes. The head of a spec a real settlement wrote renders as
// that version's stored markdown, and that settlement's room pass recorded the version's row,
// holding its record's digest, which the census reads beside DOC-2's with no difference. The census
// of document_block_texts reads no difference in either direction over the converted issues, and
// prints the rows of DOC-9 as the class of unstated rows of an issue that has not converted, with
// their count; and document_block_texts keeps the columns 0121_block_graph.up.sql creates.
//
// Then the versions the real version path writes, each holding the row its pass recorded with its
// record's digest. Five versions of the spec of CORE-1 each render their stored bytes
// (renderStepTextOrder): a requirement under the criterion before the paragraph in the tree prints
// after the paragraph, where its text stands; each member prints once at its place in the text,
// whether its parent is a block of another document, an ask, a criterion the version dropped or
// the callout holding it; two members of one text each print at their own place; and a member's
// place in the text is read as of the row's time. And the versions an issue room's settlement
// writes each render their stored bytes, each block's text value being its slice of its own
// fragment's rendering (renderStepFragments).
//
// Last, a version whose tree does not render as its stored markdown keeps its stored bytes, and
// the census refuses on it, until a quiet tick restates it or closes its mark
// (renderStepTreeMismatch), and the reconciliation's pass that states an uploaded version first
// carries the upload's carry to it, naming the version the person approved
// (renderStepCarryOfACarry), on a document of an issue that has not converted; on a converted query
// document an unchanged upload of the approved text carries nothing, and neither does the pass that
// states it, whose artifact.digest reads the approval of the earlier version current
// (renderStepUnchangedUploadCarriesNothing). Each record digest those steps compare is of a record
// that takes a node (requireRecordOfNodes). A render leaves out the blocks its reader may not see, at their own
// offsets (renderStepHidden), and a stored version the blocks it held that its reader may not see,
// placed by what it held of them (renderStepHiddenHistory). A version of 2,001 list items,
// deferred to the reconciliation, renders its stored bytes and is deferred until its pass gives it
// its time and its digest and carries the approval taken before it (renderStepDeferred); and the
// reconciliation, run while a browser's
// paragraph is committed and not classified, states and marks nothing of the document's or of the
// issue room's version it reads as live ahead (renderStepRaceOfADocument, renderStepRaceOfARoom).
func TestTheTreeRendersAPostCutoverVersionFromItsTuples(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	var collated bool
	if err := database.Pool.QueryRow(ctx, `select 'a' < 'B'`).Scan(&collated); err != nil {
		t.Fatalf("read the database's collation of a and B: %v", err)
	}
	if !collated {
		t.Fatal("this database orders 'B' before 'a' by its own collation, so it cannot tell a render that orders ranks byte for byte from one that forgot to: run this test where select 'a' < 'B' is true")
	}
	service, server := newTestServiceInstance(t, database)
	service.SetFormGate(formKept)
	rig := &renderRig{database: database, settled: createIssueRoom(t, database, 1), room: createIssueRoom(t, database, 2)}
	rig.tree, rig.spec = refKeyOf(t, database, rig.room.tree), refKeyOf(t, database, rig.room.spec)
	// An issue room renders its own fragment first, then its documents in the order the room lays
	// them out: the Verification document, the plan, the spec (roomLayoutSQL, roomLayout.fragments).
	requireRoomLayoutOrder(t, database, rig.settled)

	// DOC-1's spec, written by a real settlement of its room once the peer's update has landed. Its
	// documents are query nodes, as a converted issue's are, so the version the settlement writes
	// is a query version, which takes the row its room pass records.
	writeRoomQueryNodes(t, database, rig.settled)
	peer := connectPeer(t, server.URL, rig.settled.spec, "alice")
	stored := storedUpdateCount(t, database, rig.settled.tree)
	// The spec holds a paragraph and a requirement, a node the spec query takes, so the digest the
	// room pass records is a real record's (requireRecordOfNodes).
	settledTree, err := pmdoc.Parse(renderAtVersionSettledSpec)
	if err != nil {
		t.Fatalf("parse DOC-1's spec: %v", err)
	}
	// The fragment is taken before the transaction: GetXmlFragment takes the document's lock, which
	// the transaction holds.
	settledFragment := peer.Doc.GetXmlFragment(rig.settled.spec)
	var updated error
	if _, err := peer.Send(func(txn *crdt.Transaction) {
		updated = pmdoc.Update(txn, settledFragment, settledTree)
	}); err != nil || updated != nil {
		t.Fatalf("write into DOC-1's spec: %v, %v", err, updated)
	}
	if err := peer.WaitForText(fragmentMarkdown(rig.settled.spec), renderAtVersionSettledSpec, roomWait(t)); err != nil {
		t.Fatalf("a peer's copy of DOC-1's room: %v", err)
	}
	settleLandedWrite(t, ctx, database, service, rig.settled, stored)
	// The room pass of DOC-1's settlement records the row of the newest version of each of its query
	// documents, the spec's among them, and the census reads each as its stored bytes.
	settledSpec := savedVersion(t, database, rig.settled.spec)
	requireStatedRow(t, database, rig.settled.issue, graphstore.QuerySpec, rig.settled.spec, settledSpec)
	requireRecordOfNodes(t, database, rig.settled.issue, graphstore.QuerySpec, rig.settled.spec, refKeyOf(t, database, rig.settled.spec), settledSpec)
	settledRenders := rig.readRenderCensus(t)
	if settledRenders.Versions == 0 || settledRenders.Differences != 0 {
		t.Fatalf("after DOC-1's settlement the census of the rendered versions compares %d and reads %d differences (%+v), want DOC-1's versions and none",
			settledRenders.Versions, settledRenders.Differences, settledRenders.Reported)
	}
	rig.settledRows = settledRenders.Versions
	unconverted := writeUnconvertedIssue(t, database)

	// DOC-2: version 2 of the spec, written before the cutover, and then the spec's subtree.
	if err := database.Pool.QueryRow(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
		values ($1, 2, $2, '[{"kind":"user","id":"alice"}]', clock_timestamp()) returning created_at`,
		rig.room.spec, renderBefore).Scan(&rig.before); err != nil {
		t.Fatalf("write the version before the cutover: %v", err)
	}
	at := rig.now(t)
	var subtree []graphstore.Tuple
	spec := rig.document()
	for _, block := range []struct {
		id, document       string
		parent, textParent refs.Target
		rank, textRank     string
		text, how          string
	}{
		{"memo", rig.spec, rig.issue(), spec, "1c", "1c", renderMemo, refs.PlacementText},
		{"k1", rig.spec, rig.issue(), spec, "1g", "1g", renderK1, refs.PlacementAuthored},
		{"r1", rig.spec, rig.under("k1"), spec, "1a", "1na", renderR1, refs.PlacementAuthored},
		{"r2", rig.spec, rig.under("k1"), spec, "1B", "1nB", renderR2, refs.PlacementAuthored},
		{"k2", rig.spec, rig.issue(), spec, "1m", "1m", renderK2, refs.PlacementAuthored},
		{"box", rig.spec, rig.issue(), spec, "1p", "1p", renderBox, refs.PlacementText},
		{"inner", rig.spec, rig.under("box"), rig.under("box"), "1q", "1q", renderInner, refs.PlacementText},
		{"p1", rig.spec, rig.issue(), spec, "1t", "1t", renderP1, refs.PlacementText},
		{"c1", rig.room.issue + "/verification-md", rig.under("r1"),
			refs.Target{Kind: graphstore.KindArtifact, ID: rig.room.issue + "/verification-md"}, "3a", "3a", renderCheck, refs.PlacementAuthored},
	} {
		subtree = append(subtree, rig.block(block.id, block.document, block.parent, block.textParent, block.rank, block.textRank, block.text, block.how, at)...)
	}
	rig.write(t, subtree...)

	for _, step := range []struct {
		name string
		run  func(t *testing.T, rig *renderRig)
	}{
		{"a version written from the tree holds its row, written in the version's own transaction", renderStepVersionRow},
		{"a text edit after the version leaves the version's text as it stood", renderStepText},
		{"a re-parent after the version moves no byte of a render", renderStepParent},
		{"a re-order after the version leaves the version's text ranks as they stood", renderStepRanks},
		{"an in_document retracted after the version leaves the node in it", renderStepRetraction},
		{"a render leaves out the blocks its reader may not see, at their own offsets", renderStepHidden},
		{"a stored version leaves out the blocks its reader may not see, placed by what that version held of them", renderStepHiddenHistory},
		{"two renders of the version at two times read one byte string, and the head is the renderer at now", renderStepTwoTimes},
		{"the digest of a version with a row is its record's, and of one without its stored markdown's", renderStepDigests},
		{"the census reads the converted issues' texts both ways and the unconverted issue's rows as a class", func(t *testing.T, rig *renderRig) {
			renderStepCensus(t, rig, unconverted)
		}},
		{"a tuple dated before the version written before the cutover moves nothing of it", renderStepBoundary},
		{"with its row deleted a version answers its stored bytes and says so", renderStepRowDeleted},
		{"a version whose markdown is null says it holds no bytes", renderStepNoBytes},
		{"document_block_texts keeps the columns 0121_block_graph creates", renderStepTextColumns},
		{"each version the real path writes renders in the text order its author wrote", func(t *testing.T, rig *renderRig) {
			renderStepTextOrder(t, rig, service)
		}},
		{"each version an issue room's settlement writes renders its own fragment's bytes", func(t *testing.T, rig *renderRig) {
			renderStepFragments(t, rig, service, server.URL)
		}},
		{"a version whose tree does not render as its stored markdown keeps its stored bytes until a quiet tick repairs or closes its mark", func(t *testing.T, rig *renderRig) {
			renderStepTreeMismatch(t, rig, service)
		}},
		{"the pass that states an uploaded version first carries the carry to it, naming the version the person approved", func(t *testing.T, rig *renderRig) {
			renderStepCarryOfACarry(t, rig, service)
		}},
		{"an unchanged upload of the approved text over a deferred version of a converted query document carries nothing, and the approval stands by its record's digest", func(t *testing.T, rig *renderRig) {
			renderStepUnchangedUploadCarriesNothing(t, rig, service)
		}},
		{"a deferred version renders its stored bytes until the reconciliation states it, which gives it its time and its digest and carries the approval taken before", func(t *testing.T, rig *renderRig) {
			renderStepDeferred(t, rig, service)
		}},
		{"the reconciliation reads an update its document's room has not stored as live ahead and marks no row", func(t *testing.T, rig *renderRig) {
			renderStepRaceOfADocument(t, rig, service, server.URL)
		}},
		{"the reconciliation reads an update an issue room has not stored as live ahead and marks no row", func(t *testing.T, rig *renderRig) {
			renderStepRaceOfARoom(t, rig, service, server.URL)
		}},
	} {
		t.Run(step.name, func(t *testing.T) { step.run(t, rig) })
	}
}

// renderFirst is the rendering of version 3, the spec's subtree as written, in the order of the
// text ranks: the requirements after the second criterion, the one of text rank 1nB before the one
// of 1na, and the inner callout once, inside the box. The tree's order would print the two
// requirements under the first criterion, before the second.
var renderFirst = joinRenderings(renderMemo, renderK1, renderK2, renderR2, renderR1, renderBox, renderP1)

func renderStepVersionRow(t *testing.T, rig *renderRig) {
	ctx := context.Background()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the version's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	rendering, record := rig.writeVersionFromTree(t, tx, 3)
	if rendering.Source != RenderedFromTree || rendering.Markdown != renderFirst {
		t.Fatalf("the head renders %q from %q, want %q from the tree", rendering.Markdown, rendering.Source, renderFirst)
	}
	if strings.Index(rendering.Markdown, renderR2) > strings.Index(rendering.Markdown, renderR1) {
		t.Errorf("the render takes r1 (text rank 1na) before r2 (text rank 1nB), want B first, byte for byte")
	}
	if strings.Count(rendering.Markdown, renderInner) != 1 {
		t.Errorf("the render holds the inner callout %d times, want once, inside its box", strings.Count(rendering.Markdown, renderInner))
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit version 3: %v", err)
	}
	rig.digest = record.Digest
	var digest string
	var at time.Time
	var readSeq int64
	if err := rig.database.Pool.QueryRow(ctx, `
		select record_sha256, at, read_seq from version_renders where artifact_id = $1 and number = 3`, rig.room.spec).Scan(&digest, &at, &readSeq); err != nil {
		t.Fatalf("read version 3's row: %v", err)
	}
	if digest != record.Digest || !at.Equal(record.Cut.At) || readSeq != record.Cut.ReadSeq {
		t.Errorf("version 3's row holds %s at %s and seq %d, want the record's %s at %s and seq %d",
			digest, at, readSeq, record.Digest, record.Cut.At, record.Cut.ReadSeq)
	}
	// The row's time is no earlier than every text value, text_parent and text_rank the version's
	// tree holds, the ones the write rendered it from.
	requireRowNoEarlierThanItsTexts(t, rig.database, rig.tree, rig.spec+"@v3", at)
	if reviewTextHash(renderFirst) == record.Digest {
		t.Errorf("the record's digest is the sha256 of the version's markdown, %s", record.Digest)
	}

	// The same write rolled back leaves neither the version nor its row.
	rolled, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the rolled back version's transaction: %v", err)
	}
	rig.writeVersionFromTree(t, rolled, 4)
	if versions, renders := rig.versionRows(t, rolled, 4); versions != 1 || renders != 1 {
		t.Errorf("inside its transaction version 4 holds %d versions and %d rows, want one of each", versions, renders)
	}
	if err := rolled.Rollback(ctx); err != nil {
		t.Fatalf("roll version 4 back: %v", err)
	}
	if versions, renders := rig.versionRows(t, rig.database.Pool, 4); versions != 0 || renders != 0 {
		t.Errorf("after its rollback version 4 holds %d versions and %d rows, want neither", versions, renders)
	}
	rig.first = rig.renderVersion(t, rig.room.spec, 3).Markdown
	rig.requireVersionFromTree(t, "as written", renderFirst)
}

func renderStepText(t *testing.T, rig *renderRig) {
	rig.write(t, rig.value("r1", graphstore.AttributeText, renderR1Edited, rig.now(t)))
	rig.requireVersionFromTree(t, "after r1's text edit", renderFirst)
	rig.requireHead(t, "after r1's text edit", joinRenderings(renderMemo, renderK1, renderK2, renderR2, renderR1Edited, renderBox, renderP1))
}

// The render of a document reads no part_of: a node moved under another parent stands at one
// place in the text in both renders.
func renderStepParent(t *testing.T, rig *renderRig) {
	at := rig.now(t)
	rig.write(t,
		rig.relation("r2", graphstore.TuplePartOf, refs.BlockNodeKind, rig.address("k1"), false, at),
		rig.relation("r2", graphstore.TuplePartOf, refs.BlockNodeKind, rig.address("k2"), true, at))
	rig.requireVersionFromTree(t, "after r2 moved under k2", renderFirst)
	rig.requireHead(t, "after r2 moved under k2", joinRenderings(renderMemo, renderK1, renderK2, renderR2, renderR1Edited, renderBox, renderP1))
}

// A re-order of the text moves the head and leaves the version as it stood, whose text ranks are
// the ones its members held at its row's time; a re-order of the tree's ranks moves neither.
func renderStepRanks(t *testing.T, rig *renderRig) {
	ctx := context.Background()
	at := rig.now(t)
	rig.write(t,
		rig.value("box", refs.AttributeTextRank, "1t", at), rig.value("p1", refs.AttributeTextRank, "1p", at),
		rig.value("memo", refs.AttributeRank, "1g", at), rig.value("k1", refs.AttributeRank, "1c", at))
	rig.requireVersionFromTree(t, "after the box and the closing paragraph swapped text ranks", renderFirst)
	rig.requireHead(t, "after the box and the closing paragraph swapped text ranks",
		joinRenderings(renderMemo, renderK1, renderK2, renderR2, renderR1Edited, renderP1, renderBox))
	var rendered time.Time
	if err := rig.database.Pool.QueryRow(ctx, `select at from version_renders where artifact_id = $1 and number = 3`, rig.room.spec).Scan(&rendered); err != nil {
		t.Fatalf("read version 3's row: %v", err)
	}
	box, p1 := rig.under("box"), rig.under("p1")
	facts, err := refs.TreeFactsOf(ctx, rig.database.Pool, []refs.Target{box, p1}, refs.TreeCut{At: rendered, Dated: true})
	if err != nil {
		t.Fatalf("read the box and the closing paragraph as of version 3: %v", err)
	}
	if held := []string{facts[box].Values[refs.AttributeTextRank], facts[p1].Values[refs.AttributeTextRank]}; !slices.Equal(held, []string{"1p", "1t"}) {
		t.Errorf("as of version 3's row the box and the closing paragraph hold the text ranks %v, want the 1p and 1t they held then", held)
	}
}

// An in_document retracted after the version leaves the member in the version, and takes it out
// of the head. Then, with every change of the steps before dated after the version, the row of
// version 3 still holds the digest of the version's record: the spec query's record read again from
// the store at the row's own cut (requireRecordOfNodes), not the record writeVersionFromTree wrote.
func renderStepRetraction(t *testing.T, rig *renderRig) {
	rig.write(t, rig.relation("p1", refs.TupleInDocument, graphstore.KindArtifact, rig.spec, false, rig.now(t)))
	rig.requireVersionFromTree(t, "after the closing paragraph's in_document was retracted", renderFirst)
	rig.requireHead(t, "after the closing paragraph's in_document was retracted",
		joinRenderings(renderMemo, renderK1, renderK2, renderR2, renderR1Edited, renderBox))
	requireRecordOfNodes(t, rig.database, rig.room.issue, graphstore.QuerySpec, rig.room.spec, rig.spec, 3)
}

// hide reserves the blocks ids of DOC-2's room for bob: it writes the node of each as bob's
// author-only node. No writer of this build can: the store refuses a node reserved for its author
// of a kind the read registry does not admit (graphstore.CheckVisibilityAdmitted), and a block of
// a document is such a kind until a release admits it, so the case plants the rows as that
// release's own writer will leave them.
func (r *renderRig) hide(t *testing.T, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if _, err := r.database.Pool.Exec(context.Background(), `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('block', $1, 'block', 'author', 'live', '{}'::jsonb, now(), '{"kind":"user","id":"bob"}', 0)
			on conflict (kind, id) do update set visibility = 'author', made_by = excluded.made_by`, r.address(id)); err != nil {
			t.Fatalf("reserve block %s of DOC-2's room for bob: %v", id, err)
		}
	}
}

// show deletes the nodes hide wrote, so no later step reads them.
func (r *renderRig) show(t *testing.T, ids ...string) {
	t.Helper()
	addresses := make([]string, len(ids))
	for index, id := range ids {
		addresses[index] = r.address(id)
	}
	if _, err := r.database.Pool.Exec(context.Background(), `delete from graph_nodes where kind = 'block' and id = any($1)`, addresses); err != nil {
		t.Fatalf("delete the nodes of %v: %v", ids, err)
	}
}

// A render leaves out what its reader may not see (INFRA-1950's R1), and says nothing of it.
// Version 3, written from the tree, is read as each reader with a block of its text reserved for
// bob (hide): a top-level block, a block inside another's text, the block that holds that one, and
// two together. Alice, carol and a credential that proves no author read the version as if the
// block did not exist: a top-level block prints nowhere, with its text children inside its bytes,
// and a nested one is cut out of the text that holds it at its own offsets, and no other byte
// moves. Bob, whose block it is, and the server's own read, which the census of the versions
// makes, read every byte, so the census reads no difference at the version. The head is cut the
// same way.
func renderStepHidden(t *testing.T, rig *renderRig) {
	ctx := context.Background()
	pool := rig.database.Pool
	carol := model.Actor{Kind: "user", ID: "carol"}
	bob := model.Actor{Kind: "user", ID: "bob"}
	withoutInner := strings.Replace(renderBox, renderInner, "", 1)
	for _, hidden := range []struct {
		what string
		ids  []string
		want string
	}{
		{"a top-level criterion", []string{"k2"}, joinRenderings(renderMemo, renderK1, renderR2, renderR1, renderBox, renderP1)},
		{"the callout inside the box", []string{"inner"}, joinRenderings(renderMemo, renderK1, renderK2, renderR2, renderR1, withoutInner, renderP1)},
		{"the box, and so the callout inside it", []string{"box"}, joinRenderings(renderMemo, renderK1, renderK2, renderR2, renderR1, renderP1)},
		{"a criterion and the callout inside the box", []string{"k2", "inner"}, joinRenderings(renderMemo, renderK1, renderR2, renderR1, withoutInner, renderP1)},
	} {
		rig.hide(t, hidden.ids...)
		for _, reader := range []struct {
			name string
			who  model.Actor
			want string
		}{
			{"alice", renderWho, hidden.want}, {"carol", carol, hidden.want},
			{"a credential that proves no author", model.Actor{}, hidden.want},
			{"bob, whose blocks they are", bob, renderFirst}, {"the server", model.ServerReader, renderFirst},
		} {
			got, err := RenderVersion(ctx, pool, reader.who, rig.room.spec, 3)
			if err != nil {
				t.Fatalf("render version 3 of %s for %s with %s reserved for bob: %v", rig.spec, reader.name, hidden.what, err)
			}
			if got.Source != RenderedFromTree || got.Markdown != reader.want {
				t.Errorf("version 3 of %s renders %q from %s for %s with %s reserved for bob, want %q from the tree: first differing byte %d",
					rig.spec, got.Markdown, got.Source, reader.name, hidden.what, reader.want, firstDifference(got.Markdown, reader.want))
			}
		}
		rig.show(t, hidden.ids...)
	}

	// The head, as alice, with the criterion reserved; and the census, which reads as the server,
	// reads no difference at the version.
	rig.hide(t, "k2")
	head, err := RenderAt(ctx, pool, renderWho, rig.room.spec, rig.now(t))
	if err != nil {
		t.Fatalf("render the head of %s for alice with k2 reserved for bob: %v", rig.spec, err)
	}
	if want := joinRenderings(renderMemo, renderK1, renderR2, renderR1Edited, renderBox); head.Markdown != want {
		t.Errorf("the head of %s renders %q for alice with k2 reserved for bob, want %q", rig.spec, head.Markdown, want)
	}
	if cause := differenceAt(rig.readRenderCensus(t), "version "+rig.spec+"@v3"); cause != "" {
		t.Errorf("the census reads a difference at version %s@v3 with k2 reserved for bob: %s, want the server's read to see every block", rig.spec, cause)
	}
	rig.show(t, "k2")
}

// renderStepHiddenHistory: a version that answers its stored bytes leaves out each block it held
// that its reader may not see, placed by what that version held of the block - the newest row of
// the record of block texts (document_block_texts) at or before the version - whatever the
// document's index holds now. In one transaction, rolled back at its end so no later step reads
// its rows, it writes by SQL, as the release before this one stores them, the spec of DOC-8, an
// issue that has not converted, with five versions: version 1 holds the paragraphs u1 and u2;
// version 2 changes u2's words; version 3 removes u2; version 4, which no pass indexed, holds u1
// alone; version 5 holds u1 and two paragraphs of one text, u4 and u5. The index's rows are those
// of version 5, so they hold no row of u2, and the row of u4 holds other words than u2 ever held.
// The nodes of u2 and u4 are reserved for bob, as hide reserves one (no writer of this build can
// write such a node). Alice and a credential that proves no author read version 1 and version 2
// with u2's bytes of that version left out and every other byte kept - the paragraph a later
// version changed and then removed, which the index no longer holds - and version 3, which holds
// no hidden block, whole. Version 4 is refused (ErrHiddenNotPlaced): no pass indexed it, so the
// record says nothing of the blocks it held, while it records hidden blocks of the document; and
// so is version 5, which holds two paragraphs of u4's words, which the record cannot tell apart.
// Bob and the server read every version whole.
func renderStepHiddenHistory(t *testing.T, rig *renderRig) {
	ctx := context.Background()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction of DOC-8: %v", err)
	}
	defer tx.Rollback(ctx)
	const first, second, changed, fourth = "First words.", "Second words.", "Second words, changed.", "Fourth words."
	stored := []string{
		joinRenderings(first, second), joinRenderings(first, changed), joinRenderings(first),
		joinRenderings(first), joinRenderings(first, fourth, fourth),
	}
	if _, err := tx.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('DOC-8', 'DOC', 8, 'A history with a hidden block', '{"kind":"user","id":"alice"}', 'X')`); err != nil {
		t.Fatalf("write DOC-8: %v", err)
	}
	var spec, ref string
	if err := tx.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('DOC-8', 'DOC', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text, ref_key`).Scan(&spec, &ref); err != nil {
		t.Fatalf("write the spec of DOC-8: %v", err)
	}
	for index, markdown := range stored {
		if _, err := tx.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1, $2, $3, '[{"kind":"user","id":"alice"}]')`, spec, index+1, markdown); err != nil {
			t.Fatalf("write version %d of %s: %v", index+1, ref, err)
		}
	}
	for _, text := range []struct {
		block   string
		version int
		text    *string
	}{
		{"u1", 1, new(first)}, {"u2", 1, new(second)}, {"u2", 2, new(changed)}, {"u2", 3, nil},
		{"u4", 5, new(fourth)}, {"u5", 5, new(fourth)},
	} {
		if _, err := tx.Exec(ctx, `insert into document_block_texts (artifact_id, block_id, version, text) values ($1, $2, $3, $4)`,
			spec, text.block, text.version, text.text); err != nil {
			t.Fatalf("record block %s of %s at version %d: %v", text.block, ref, text.version, err)
		}
	}
	for _, version := range []int{1, 2, 3, 5} {
		if _, err := tx.Exec(ctx, `insert into document_indexed_versions (artifact_id, version) values ($1, $2)`, spec, version); err != nil {
			t.Fatalf("record version %d of %s indexed: %v", version, ref, err)
		}
	}
	for _, node := range []struct {
		block, visibility, state, author string
		// text and version are the text and the changed_version of the block's row, which a
		// block with no row (row false) leaves empty.
		row     bool
		text    string
		version int
	}{
		{"u1", "project", "live", "alice", true, first, 1}, {"u2", "author", "gone", "bob", false, "", 0},
		{"u4", "author", "live", "bob", true, fourth, 5}, {"u5", "project", "live", "alice", true, fourth, 5},
	} {
		address := ref + "#" + node.block
		if _, err := tx.Exec(ctx, `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('block', $1, 'block', $2, $3, now(), jsonb_build_object('kind', 'user', 'id', $4::text), 0)`,
			address, node.visibility, node.state, node.author); err != nil {
			t.Fatalf("write the node of %s: %v", address, err)
		}
		if !node.row {
			continue
		}
		if _, err := tx.Exec(ctx, `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address)
			values ($1, $2, $3, 'paragraph', $4, $5, $6, now(), 'block', $3)`, spec, node.block, address, reviewTextHash(node.text), node.text, node.version); err != nil {
			t.Fatalf("write the index's row of %s: %v", address, err)
		}
	}

	bob := model.Actor{Kind: "user", ID: "bob"}
	cut := []string{strings.Replace(stored[0], second, "", 1), strings.Replace(stored[1], changed, "", 1), stored[2]}
	for number := 1; number <= len(stored); number++ {
		for _, reader := range []struct {
			name string
			who  model.Actor
			sees bool
		}{
			{"alice", renderWho, false}, {"a credential that proves no author", model.Actor{}, false},
			{"bob, whose blocks they are", bob, true}, {"the server", model.ServerReader, true},
		} {
			got, err := RenderVersion(ctx, tx, reader.who, spec, number)
			switch {
			case !reader.sees && number > len(cut):
				if !errors.Is(err, ErrHiddenNotPlaced) {
					t.Errorf("version %d of %s renders %q (%v) for %s, want the refusal of a version whose hidden block it cannot place", number, ref, got.Markdown, err, reader.name)
				}
				continue
			case err != nil:
				t.Fatalf("render version %d of %s for %s: %v", number, ref, reader.name, err)
			}
			want := stored[number-1]
			if !reader.sees {
				want = cut[number-1]
			}
			if got.Source != StoredBytes || got.Markdown != want {
				t.Errorf("version %d of %s renders %q from %s for %s, want %q from %s: first differing byte %d",
					number, ref, got.Markdown, got.Source, reader.name, want, StoredBytes, firstDifference(got.Markdown, want))
			}
		}
	}
}

// memberOf is a member of a document held in memory: its id, the id of its text parent ("" for
// the document), its text rank ("" for none) and its text.
type memberOf struct{ id, parent, rank, text string }

// holdMembers is the members of the document DOC-X/spec of specs, each addressed under DOC-X's
// tree, and what each states as RenderAt reads it (refs.TreeFactsOf): its text, its text_rank where
// it holds one, and its text_parent.
func holdMembers(specs ...memberOf) ([]refs.Target, map[refs.Target]refs.TreeFacts) {
	const tree = "DOC-X/tree#"
	members := make([]refs.Target, 0, len(specs))
	facts := make(map[refs.Target]refs.TreeFacts, len(specs))
	for _, spec := range specs {
		member := refs.Target{Kind: refs.BlockNodeKind, ID: tree + spec.id}
		parent := refs.Target{Kind: graphstore.KindArtifact, ID: "DOC-X/spec"}
		if spec.parent != "" {
			parent = refs.Target{Kind: refs.BlockNodeKind, ID: tree + spec.parent}
		}
		values := map[string]string{graphstore.AttributeText: spec.text}
		if spec.rank != "" {
			values[refs.AttributeTextRank] = spec.rank
		}
		members = append(members, member)
		facts[member] = refs.TreeFacts{Values: values, Relations: []refs.TreeRelation{{Kind: refs.TupleTextParent, To: parent}}}
	}
	return members, facts
}

// hiddenOf is the members ids of DOC-X/spec name, as hiddenNodes answers them.
func hiddenOf(ids ...string) map[refs.Target]struct{} {
	hidden := make(map[refs.Target]struct{}, len(ids))
	for _, id := range ids {
		hidden[refs.Target{Kind: refs.BlockNodeKind, ID: "DOC-X/tree#" + id}] = struct{}{}
	}
	return hidden
}

// TestLeaveOutHiddenCutsOnlyTheHiddenBytesOfEveryTextAroundIt: a render that leaves out a hidden
// member (memberTree.leaveOut) cuts it out of every text that holds it, three levels up, at its
// own offsets in the document's rendering, and no other byte. It takes the one of two equal texts
// that is the hidden member's, by the order of their text ranks; it drops a hidden top-level block
// with the text children inside it; it cuts a hidden paragraph whose words the callout holding it
// also writes in its opening line, and one whose words stand in an earlier block of that callout
// that is no member, and leaves those words where they stand. It refuses (ErrHiddenNotPlaced) a
// hidden member that lies in no place of its parent's text, one whose words another block of its
// parent that is no member also holds, and one under a member that holds no text_rank, rather than
// print bytes it cannot prove it left out.
func TestLeaveOutHiddenCutsOnlyTheHiddenBytesOfEveryTextAroundIt(t *testing.T) {
	t.Parallel()
	const same, deep, top = "Same words.", "Deep words.", "Top words."
	l2 := ":::callout{#l2 kind=\"note\" title=\"\"}\nL2 opens.\n\n" + deep + "\n\nL2 closes.\n:::"
	l1 := "::::callout{#l1 kind=\"note\" title=\"\"}\nL1 opens.\n\n" + same + "\n\nMiddle.\n\n" + same + "\n\n" + l2 + "\n\nL1 closes.\n::::"
	gone := ":::callout{#gone kind=\"note\" title=\"\"}\nA hidden block.\n\nIts child.\n:::"
	c1 := ":::callout{#c1 kind=\"note\" title=\"Risks\"}\nRisks\n:::"
	c2 := ":::callout{#c2 kind=\"note\" title=\"\"}\nWe list the Risks here.\n\nRisks\n:::"
	specs := []memberOf{
		{"l1", "", "a", l1}, {"l1-open", "l1", "a", "L1 opens."}, {"s1", "l1", "c", same}, {"mid", "l1", "d", "Middle."},
		{"s2", "l1", "e", same}, {"l2", "l1", "g", l2}, {"l2-open", "l2", "a", "L2 opens."}, {"l3", "l2", "c", deep},
		{"l2-close", "l2", "e", "L2 closes."}, {"l1-close", "l1", "i", "L1 closes."},
		{"top", "", "b", top},
		{"gone", "", "c", gone}, {"gone-open", "gone", "a", "A hidden block."}, {"gonekid", "gone", "c", "Its child."},
		{"c1", "", "d", c1}, {"risks1", "c1", "a", "Risks"},
		// The paragraph "We list the Risks here." is no member of c2: a block that holds no
		// text_rank, as a pass leaves a block whose address no key of the store fits.
		{"c2", "", "e", c2}, {"risks2", "c2", "c", "Risks"},
	}
	base := []string{l1, top, gone, c1, c2}
	with := func(index int, text string) []string {
		texts := slices.Clone(base)
		texts[index] = text
		return texts
	}
	for _, test := range []struct {
		what   string
		hidden []string
		want   []string
	}{
		{"the block three levels down", []string{"l3"}, with(0, strings.Replace(l1, deep, "", 1))},
		{"the second of two equal texts", []string{"s2"},
			with(0, "::::callout{#l1 kind=\"note\" title=\"\"}\nL1 opens.\n\n"+same+"\n\nMiddle.\n\n\n\n"+l2+"\n\nL1 closes.\n::::")},
		{"the first of two equal texts", []string{"s1"},
			with(0, "::::callout{#l1 kind=\"note\" title=\"\"}\nL1 opens.\n\n\n\nMiddle.\n\n"+same+"\n\n"+l2+"\n\nL1 closes.\n::::")},
		{"the first of two equal texts and the block three levels down", []string{"s1", "l3"},
			with(0, "::::callout{#l1 kind=\"note\" title=\"\"}\nL1 opens.\n\n\n\nMiddle.\n\n"+same+"\n\n"+strings.Replace(l2, deep, "", 1)+"\n\nL1 closes.\n::::")},
		{"a callout inside another", []string{"l2"}, with(0, strings.Replace(l1, l2, "", 1))},
		{"a top-level block with its text children", []string{"gone"}, []string{l1, top, c1, c2}},
		{"the text child of a top-level block", []string{"gonekid"}, with(2, strings.Replace(gone, "Its child.", "", 1))},
		{"a paragraph whose words its callout's opening line writes", []string{"risks1"},
			with(3, ":::callout{#c1 kind=\"note\" title=\"Risks\"}\n\n:::")},
		{"a paragraph whose words an earlier block that is no member holds", []string{"risks2"},
			with(4, ":::callout{#c2 kind=\"note\" title=\"\"}\nWe list the Risks here.\n\n\n:::")},
	} {
		members, facts := holdMembers(specs...)
		got, err := readMemberTree("DOC-X/spec", members, facts, true).leaveOut(hiddenOf(test.hidden...))
		if err != nil {
			t.Errorf("hiding %s: %v", test.what, err)
			continue
		}
		var texts []string
		for _, child := range got {
			texts = append(texts, child.text)
		}
		if !slices.Equal(texts, test.want) {
			t.Errorf("hiding %s leaves the top-level texts %q, want %q", test.what, texts, test.want)
		}
	}

	for _, refused := range []struct {
		what   string
		specs  []memberOf
		hidden string
	}{
		{"a block that lies in no place of its parent's text", append(slices.Clone(specs), memberOf{"lost", "l1", "k", "Not in the text."}), "lost"},
		{"a paragraph whose words a block before it that is no member also holds", []memberOf{
			{"dup", "", "a", ":::callout{#dup kind=\"note\" title=\"\"}\nRisks\n\nRisks\n:::"}, {"risks", "dup", "c", "Risks"},
		}, "risks"},
		{"a paragraph under a member that holds no text_rank", []memberOf{
			{"outer", "", "a", "::::callout{#outer kind=\"note\" title=\"\"}\nOuter.\n\n:::callout{#wrap kind=\"note\" title=\"\"}\nWrapped.\n:::\n::::"},
			{"wrap", "outer", "", ":::callout{#wrap kind=\"note\" title=\"\"}\nWrapped.\n:::"}, {"wrapped", "wrap", "a", "Wrapped."},
		}, "wrapped"},
	} {
		members, facts := holdMembers(refused.specs...)
		got, err := readMemberTree("DOC-X/spec", members, facts, true).leaveOut(hiddenOf(refused.hidden))
		if !errors.Is(err, ErrHiddenNotPlaced) {
			t.Errorf("hiding %s answers %+v (%v), want the refusal of a block whose bytes it cannot leave out", refused.what, got, err)
		}
	}
}

// TestADecisionsEntryLeavesOutTheReadingItsReaderMayNotSee: an entry of a decisions rendering is a
// decision's whole text, its readings included, and a reading the reader may not see is cut out of
// it at the reading's own offsets in its document's rendering (memberTree.withoutHiddenIn, which
// renderDecisions calls through entriesWithoutHidden), every other byte kept; a paragraph the
// reader may not see inside a reading is cut out of the reading's entry and out of the decision's
// alike.
func TestADecisionsEntryLeavesOutTheReadingItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	const words, reads = "We ship.", "The agent reads it as shipping."
	reading := ":::reading{#g1}\n" + reads + "\n:::"
	decision := "::::decision{#d1 replaced=\"false\"}\n" + words + "\n\n" + reading + "\n::::"
	members, facts := holdMembers(
		memberOf{"d1", "", "a", decision}, memberOf{"d1-words", "d1", "a", words},
		memberOf{"g1", "d1", "c", reading}, memberOf{"g1-words", "g1", "a", reads},
		memberOf{"after", "", "b", "After the decision."},
	)
	tree := readMemberTree("DOC-X/spec", members, facts, true)
	back, err := readBackRendering(joinTexts(tree.top))
	if err != nil {
		t.Fatalf("read back the document of the decision: %v", err)
	}
	for _, test := range []struct {
		what, entry, words string
		hidden             string
		want               string
	}{
		{"the decision's reading", "d1", decision, "g1", "::::decision{#d1 replaced=\"false\"}\n" + words + "\n\n\n::::"},
		{"the reading's words, out of the decision", "d1", decision, "g1-words",
			"::::decision{#d1 replaced=\"false\"}\n" + words + "\n\n:::reading{#g1}\n\n:::\n::::"},
		{"the reading's words, out of the reading", "g1", reading, "g1-words", ":::reading{#g1}\n\n:::"},
	} {
		got, err := tree.withoutHiddenIn(back, "DOC-X/tree#"+test.entry, test.words, hiddenOf(test.hidden))
		if err != nil || got != test.want {
			t.Errorf("hiding %s, the entry of %s reads %q (%v), want %q", test.what, test.entry, got, err, test.want)
		}
	}
}

func renderStepTwoTimes(t *testing.T, rig *renderRig) {
	if again := rig.renderVersion(t, rig.room.spec, 3).Markdown; again != rig.first || rig.first != renderFirst {
		t.Errorf("version 3 rendered after every change reads %q, and first read %q, want one byte string, %q", again, rig.first, renderFirst)
	}
	if stored := storedVersionMarkdown(t, rig.database, rig.room.spec, 3); stored != rig.first {
		t.Errorf("version 3 stores %q, want its own render, %q", stored, rig.first)
	}
	// The head of DOC-1's spec, which a real settlement indexed, is that version's markdown.
	_, settled := newestStoredVersion(t, rig.database, rig.settled.spec)
	if settled != renderAtVersionSettledSpec {
		t.Fatalf("DOC-1's newest spec version holds %q, want the settlement's %q", settled, renderAtVersionSettledSpec)
	}
	if head := rig.renderAt(t, rig.settled.spec, rig.now(t)); head.Source != RenderedFromTree || head.Markdown != settled {
		t.Errorf("the head of DOC-1's spec renders %q from %q, want its settled version's %q from the tree", head.Markdown, head.Source, settled)
	}
}

func renderStepDigests(t *testing.T, rig *renderRig) {
	ctx := context.Background()
	if got := rig.versionDigest(t, rig.room.spec, 2); got != reviewTextHash(renderBefore) {
		t.Errorf("the version before the cutover digests to %s, want the sha256 of its stored markdown, %s", got, reviewTextHash(renderBefore))
	}
	if got := rig.versionDigest(t, rig.room.spec, 3); got != rig.digest {
		t.Errorf("version 3 digests to %s, want its record's digest, %s", got, rig.digest)
	}
	for number, want := range map[int]string{2: reviewTextHash(renderBefore), 3: rig.digest} {
		var pinned string
		if err := rig.database.Pool.QueryRow(ctx, `
			insert into artifact_reviews (artifact_id, version, state, actor)
			values ($1, $2, 'approved', '{"kind":"user","id":"alice"}') returning content_sha256`, rig.room.spec, number).Scan(&pinned); err != nil {
			t.Fatalf("approve version %d: %v", number, err)
		}
		if pinned != want {
			t.Errorf("an approval of version %d pins %s, want %s", number, pinned, want)
		}
	}
}

func renderStepCensus(t *testing.T, rig *renderRig, unconverted int) {
	census := takeStoreCensus(t, rig.database)
	texts := censusKind(t, census, "block_text")
	for _, difference := range slices.Concat(texts.ReportedRows, texts.ReportedNodes) {
		t.Errorf("the census reads a block_text difference at %s: %s", difference.At, difference.Cause)
	}
	if texts.RowDifferences != 0 || texts.NodeDifferences != 0 || texts.Rows == 0 || texts.Nodes == 0 {
		t.Errorf("the census reads %d rows and %d nodes of block_text with %d and %d differences, want the converted issues' blocks and none",
			texts.Rows, texts.Nodes, texts.RowDifferences, texts.NodeDifferences)
	}
	if !texts.CountsUnstated || texts.Unstated != int64(unconverted) {
		t.Errorf("the census counts %d unstated block_text rows of an issue that has not converted (held %t), want DOC-9's %d, and no other",
			texts.Unstated, texts.CountsUnstated, unconverted)
	}
	var printed bytes.Buffer
	census.Write(&printed)
	if line := "census: store kind=block_text unstated_rows=" + strconv.Itoa(unconverted) + " "; !strings.Contains(printed.String(), line) {
		t.Errorf("the census prints no line %q:\n%s", line, printed.String())
	}
	renders := rig.readRenderCensus(t)
	if renders.Versions != rig.settledRows+1 || renders.Differences != 0 {
		t.Errorf("the census of the rendered versions compares %d and reads %d differences (%+v), want version 3 beside DOC-1's %d and none",
			renders.Versions, renders.Differences, renders.Reported, rig.settledRows)
	}
}

func renderStepBoundary(t *testing.T, rig *renderRig) {
	rig.write(t, rig.block("intruder", rig.spec, rig.issue(), rig.document(), "1d", "1d", renderIntruder, refs.PlacementText, rig.before.Add(-time.Minute))...)
	if tree := rig.renderAt(t, rig.room.spec, rig.before); !strings.Contains(tree.Markdown, renderIntruder) {
		t.Fatalf("the tree as of the version before the cutover renders %q, without the paragraph dated before it, so this case proves nothing", tree.Markdown)
	}
	if got := rig.renderVersion(t, rig.room.spec, 2); got.Source != StoredBytes || got.Markdown != renderBefore {
		t.Errorf("the version before the cutover renders %q from %q, want its stored %q, the stored bytes", got.Markdown, got.Source, renderBefore)
	}
	// The version that holds a row renders from the tree, which now holds the paragraph dated
	// before it: the census of the rendered versions reads it.
	if got := rig.renderVersion(t, rig.room.spec, 3); got.Source != RenderedFromTree || !strings.Contains(got.Markdown, renderIntruder) {
		t.Errorf("version 3 renders %q from %q, want the tree's, with the paragraph dated before it", got.Markdown, got.Source)
	}
	renders := rig.readRenderCensus(t)
	if renders.Versions != rig.settledRows+1 || renders.Differences != 1 || len(renders.Reported) != 1 || !strings.Contains(renders.Reported[0].At, rig.spec+"@v3") {
		t.Errorf("the census of the rendered versions compares %d and reads %d differences (%+v), want version 3's beside DOC-1's %d versions", renders.Versions, renders.Differences, renders.Reported, rig.settledRows)
	}
}

func renderStepRowDeleted(t *testing.T, rig *renderRig) {
	ctx := context.Background()
	if _, err := rig.database.Pool.Exec(ctx, `delete from version_renders where artifact_id = $1 and number = 3`, rig.room.spec); err != nil {
		t.Fatalf("delete version 3's row: %v", err)
	}
	if got := rig.renderVersion(t, rig.room.spec, 3); got.Source != StoredBytes || got.Markdown != renderFirst {
		t.Errorf("version 3 with no row renders %q from %q, want its stored %q, the stored bytes", got.Markdown, got.Source, renderFirst)
	}
	if got := rig.versionDigest(t, rig.room.spec, 3); got != reviewTextHash(renderFirst) {
		t.Errorf("version 3 with no row digests to %s, want the sha256 of its stored markdown, %s", got, reviewTextHash(renderFirst))
	}
	renders := rig.readRenderCensus(t)
	if renders.Versions != rig.settledRows || renders.Differences != 0 {
		t.Errorf("the census of the rendered versions compares %d and reads %d differences, want DOC-1's %d and none: no version of DOC-2 holds a row", renders.Versions, renders.Differences, rig.settledRows)
	}
}

// readRenderCensus is the census of the versions version_renders holds.
func (r *renderRig) readRenderCensus(t *testing.T) graphcensus.VersionRenderCensus {
	t.Helper()
	renders, err := ReadVersionRenderCensus(context.Background(), r.database.Pool)
	if err != nil {
		t.Fatalf("read the census of the versions version_renders holds: %v", err)
	}
	return renders
}

// The texts of the spec of CORE-1 that renderStepTextOrder writes through the real version path,
// each as its member's text value holds it: the first criterion, the paragraph after it, and the
// requirement after the paragraph whose parent attribute names the criterion; the second
// criterion, a requirement under the callout of the issue's Verification document, a box holding
// a requirement under the first criterion, and a requirement under the second criterion; and the
// paragraph and the rule a version repeats. orderR3 is the requirement under an ask of the issue.
const (
	orderK1        = ":::criterion{#k1}\nI want the urgent list.\n:::"
	orderParagraph = "A paragraph between the two."
	orderR1        = ":::requirement{#r1 parent=\"dispatch://CORE-1/spec#b-k1\"}\nAn urgent ask comes first.\n:::"
	orderK2        = ":::criterion{#k2}\nI want it quick.\n:::"
	orderR2        = ":::requirement{#r2 parent=\"dispatch://CORE-1/artifact/verification-md#b-c1\"}\nThe proof holds the list.\n:::"
	orderR4        = ":::requirement{#r4 parent=\"dispatch://CORE-1/spec#b-k1\"}\nA boxed ask comes first too.\n:::"
	orderBox       = "::::callout{#box kind=\"note\" title=\"\"}\nThe box holds:\n\n" + orderR4 + "\n::::"
	orderR5        = ":::requirement{#r5 parent=\"dispatch://CORE-1/spec#b-k2\"}\nA quick ask is answered first.\n:::"
	orderSame      = "Same words."
	orderRule      = "---"
	// orderProof is the issue's Verification document, whose callout r2 stands under.
	orderProof = ":::callout{#c1 kind=\"note\" title=\"\"}\nThe proof of the urgent list.\n:::\n"
)

func orderR3(ask string) string {
	return ":::requirement{#r3 parent=\"dispatch://CORE-1/ask/" + ask + "\"}\nThe asked ask comes first.\n:::"
}

// firstDifference is the first byte at which got and want differ, the shorter one's length where
// one is the other's prefix.
func firstDifference(got, want string) int {
	for index := range min(len(got), len(want)) {
		if got[index] != want[index] {
			return index
		}
	}
	return min(len(got), len(want))
}

// requireStatedRow fails unless version number of the document artifactID, a document of issue
// whose query is query, holds the version_renders row the pass that stated it wrote: the time and
// the seq of a cut, and the digest of the query's record read at that cut.
func requireStatedRow(t *testing.T, database *store.Store, issue, query, artifactID string, number int) {
	t.Helper()
	ctx := context.Background()
	var digest string
	var cut refs.TreeCut
	if err := database.Pool.QueryRow(ctx, `
		select record_sha256, at, read_seq from version_renders where artifact_id = $1 and number = $2`,
		artifactID, number).Scan(&digest, &cut.At, &cut.ReadSeq); err != nil {
		t.Fatalf("read the version_renders row the pass that stated version %d of %s wrote: %v", number, artifactID, err)
	}
	record, err := ReadQueryRecord(ctx, database.Pool, issue, query, cut)
	if err != nil {
		t.Fatalf("read the %s record of %s at the cut of version %d of %s: %v", query, issue, number, artifactID, err)
	}
	if digest != record.Digest {
		t.Errorf("the pass that stated version %d of %s recorded the digest %s, want its %s record's, %s", number, artifactID, digest, query, record.Digest)
	}
}

// requireRenderedAsStored fails, naming the first byte that differs, unless version number of the
// document artifactID, whose ref_key is refKey, renders from the tree as the bytes it stores, and
// answers the render.
func (r *renderRig) requireRenderedAsStored(t *testing.T, artifactID, refKey string, number int) string {
	t.Helper()
	stored := storedVersionMarkdown(t, r.database, artifactID, number)
	got := r.renderVersion(t, artifactID, number)
	if got.Source != RenderedFromTree || got.Markdown != stored {
		t.Errorf("the render of %s@v%d differs from its stored bytes from byte %d: it renders %q from %s, and stores %q",
			refKey, number, firstDifference(got.Markdown, stored), got.Markdown, got.Source, stored)
	}
	return got.Markdown
}

// requireOnceInPlace fails unless each of texts is held once by the render of version number of
// refKey, at the byte offset its stored bytes hold it.
func requireOnceInPlace(t *testing.T, refKey string, number int, rendered, stored string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if count := strings.Count(rendered, text); count != 1 {
			t.Errorf("the render of %s@v%d holds the text of %q %d times, want once", refKey, number, text, count)
		} else if at, want := strings.Index(rendered, text), strings.Index(stored, text); at != want {
			t.Errorf("the render of %s@v%d holds the text of %q at byte %d, want the byte %d its stored bytes hold it at", refKey, number, text, at, want)
		}
	}
}

// requireSameWordsInPlace fails unless version number of the document refKey, whose tree as of at
// is that version's, holds two top-level paragraphs reading orderSame and two orderRule rules as
// four members of their own, which its text order (text_rank) takes paragraph, rule, paragraph,
// rule, and unless its render, rendered, holds each of the two texts as a line of its own twice, at
// the bytes written, the text the version was written from, holds it at: each of the four once, at
// its own place.
func requireSameWordsInPlace(t *testing.T, database *store.Store, refKey string, number int, rendered, written string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	cut := refs.TreeCut{At: at, Dated: true}
	members, err := refs.TreeMembers(ctx, database.Pool, refKey, cut)
	if err != nil {
		t.Fatalf("read the members of %s@v%d: %v", refKey, number, err)
	}
	facts, err := refs.TreeFactsOf(ctx, database.Pool, members, cut)
	if err != nil {
		t.Fatalf("read the members of %s@v%d: %v", refKey, number, err)
	}
	type member struct{ id, text, rank string }
	var held []member
	for _, node := range members {
		text := facts[node].Values[graphstore.AttributeText]
		if text != orderSame && text != orderRule {
			continue
		}
		if !slices.ContainsFunc(facts[node].Relations, func(relation refs.TreeRelation) bool {
			return relation.Kind == refs.TupleTextParent && relation.To.Kind == graphstore.KindArtifact && relation.To.ID == refKey
		}) {
			t.Errorf("the member %s of %s@v%d reading %q names no text parent at the top level, want it at the top level", node.ID, refKey, number, text)
		}
		held = append(held, member{node.ID, text, facts[node].Values[refs.AttributeTextRank]})
	}
	slices.SortFunc(held, func(a, b member) int { return strings.Compare(a.rank, b.rank) })
	var ids, texts []string
	for _, kept := range held {
		ids, texts = append(ids, kept.id), append(texts, kept.text)
	}
	if want := []string{orderSame, orderRule, orderSame, orderRule}; !slices.Equal(texts, want) {
		t.Errorf("%s@v%d holds the members %v, reading %q in its text order, want four members of their own reading %q", refKey, number, ids, texts, want)
	}
	for _, text := range []string{orderSame, orderRule} {
		if got, want := lineOffsets(rendered, text), lineOffsets(written, text); len(want) != 2 || !slices.Equal(got, want) {
			t.Errorf("the render of %s@v%d holds %q as a line of its own at the bytes %v, want it twice, at the bytes %v the text written holds it at", refKey, number, text, got, want)
		}
	}
}

// lineOffsets is each byte offset at which markdown holds text as a line of its own.
func lineOffsets(markdown, text string) []int {
	var offsets []int
	for from := 0; from <= len(markdown); {
		at := strings.Index(markdown[from:], text)
		if at < 0 {
			break
		}
		at += from
		if end := at + len(text); (at == 0 || markdown[at-1] == '\n') && (end == len(markdown) || markdown[end] == '\n') {
			offsets = append(offsets, at)
		}
		from = at + 1
	}
	return offsets
}

// requireRoomLayoutOrder fails unless the issue room room is rendered in the order R1 gives an
// issue room: its own fragment first (roomLayout.fragments, fragmentName), then its documents in
// the order the room lays them out (readRoomLayout, roomLayoutSQL): the Verification document, the
// plan, the spec.
func requireRoomLayoutOrder(t *testing.T, database *store.Store, room issueRoom) {
	t.Helper()
	layout, err := readRoomLayout(context.Background(), database.Pool, room.tree)
	if err != nil {
		t.Fatalf("read the layout of the room of %s: %v", room.issue, err)
	}
	want := []string{fragmentName, room.verification, room.plan, room.spec}
	documents := []string{room.tree, room.verification, room.plan, room.spec}
	if got := layout.fragments(); !slices.Equal(got, want) || !slices.Equal(layout.documents(room.tree), documents) {
		t.Errorf("the room of %s lays out the fragments %v of the documents %v, want its own fragment %s first and then the Verification document, the plan and the spec: %v of %v",
			room.issue, got, layout.documents(room.tree), fragmentName, want, documents)
	}
}

// A version of a document renders in the text order its author wrote (R15), each member once, at
// its place in the text, wherever its parent stands (R1). The spec of CORE-1 is written through the
// real version path, version by version, each holding the version_renders row the pass that
// states it recorded, and each renders its stored bytes, character for character:
//   - version 1, 165 bytes: a criterion, a paragraph, and a requirement whose parent attribute
//     names the criterion, which the tree holds under the criterion, before the paragraph; the
//     text of each once, at its place; and the census of the rendered versions reads no difference
//     at that version;
//   - version 2, a second criterion and four requirements more, under a block of the issue's
//     Verification document, under an ask of the issue, inside a callout under the first criterion,
//     and under the second criterion: each once, at its place;
//   - version 3, which drops the second criterion, stated gone, and keeps the requirement under
//     it: that requirement once and no text of the criterion, and version 2 renders as it did;
//   - version 4, two paragraphs of one text and two rules, which it stores as written: four
//     members of their own at the top level, each at its own place;
//   - version 5, which moves the boxed requirement out of the callout and the first of those
//     paragraphs into it, their text parents the document's node and the callout: version 4
//     renders as it did.
func renderStepTextOrder(t *testing.T, rig *renderRig, service *Service) {
	ctx := context.Background()
	database := rig.database
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice') on conflict (key) do nothing;
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U')`); err != nil {
		t.Fatalf("seed project CORE: %v", err)
	}
	// The spec and the Verification document are query nodes before their first versions, as a
	// converted issue's are, so each version the real path writes of them is a query version,
	// which takes the row the pass that states it records. Their rows, written after, name no node.
	writeQueryNode(t, database, "CORE", "CORE-1", "spec", graphstore.QuerySpec)
	writeQueryNode(t, database, "CORE", "CORE-1", model.ArtifactSlugVerification, graphstore.QueryVerification)
	treeDocument(t, database, service, "CORE-1", "verification-md", false, model.ArtifactRoleVerification, orderProof)
	var ask string
	if err := database.Pool.QueryRow(ctx, `
		insert into asks (issue_key, author, question, options)
		values ('CORE-1', '{"kind":"session","id":"asker"}', 'Which list comes first?', '[{"label":"urgent"}]') returning id::text`).Scan(&ask); err != nil {
		t.Fatalf("open an ask of CORE-1: %v", err)
	}

	first := joinRenderings(orderK1, orderParagraph, orderR1)
	if len(first) != 165 {
		t.Fatalf("version 1 of the spec is %d bytes, want the 165 the case is written for", len(first))
	}
	spec, written := treeDocument(t, database, service, "CORE-1", "spec", true, "", first)
	refKey := refKeyOf(t, database, spec)
	address := func(id string) string { return refKey + "#" + id }
	version := func(markdown string) int {
		t.Helper()
		if _, err := joinedReplaceText(service, spec, markdown, alice); err != nil {
			t.Fatalf("write the spec's next text: %v", err)
		}
		result, _ := writeVersionThroughTheRealPath(t, service, spec, "The next version")
		settle(t, database, spec)
		return result.Version.Number
	}
	stated := func(number int) string {
		t.Helper()
		requireStatedRow(t, database, "CORE-1", graphstore.QuerySpec, spec, number)
		return storedVersionMarkdown(t, database, spec, number)
	}

	one := written.Version.Number
	if stored := stated(one); stored != first {
		t.Fatalf("version %d of the spec stores %q, want the %q written", one, stored, first)
	}
	if parent := currentPartOf(t, database, address("r1")); parent.ToID != address("k1") {
		t.Fatalf("the requirement of version 1 is part of %s, want the criterion %s, before the paragraph in the tree", parent.ToID, address("k1"))
	}
	requireWalkedBefore(t, database, "CORE-1", refKey, address("r1"), orderParagraph)
	rendered := rig.requireRenderedAsStored(t, spec, refKey, one)
	requireOnceInPlace(t, refKey, one, rendered, first, orderK1, orderParagraph, orderR1)
	renders := rig.readRenderCensus(t)
	for _, difference := range renders.Reported {
		if strings.Contains(difference.At, refKey+"@v"+strconv.Itoa(one)) {
			t.Errorf("the census reads a difference at %s: %s", difference.At, difference.Cause)
		}
	}

	second := joinRenderings(orderK1, orderParagraph, orderR1, orderK2, orderR2, orderR3(ask), orderBox, orderR5)
	two := version(second)
	stored := stated(two)
	for id, parent := range map[string]string{
		"r2": "CORE-1/verification-md#c1", "r3": ask, "r4": address("k1"), "r5": address("k2"),
	} {
		if held := currentPartOf(t, database, address(id)); held.ToID != parent {
			t.Errorf("version 2's %s is part of %s/%s, want %s", id, held.ToKind, held.ToID, parent)
		}
	}
	renderedTwo := rig.requireRenderedAsStored(t, spec, refKey, two)
	requireOnceInPlace(t, refKey, two, renderedTwo, stored, orderR2, orderR3(ask), orderR4, orderR5)

	third := joinRenderings(orderK1, orderParagraph, orderR1, orderR2, orderR3(ask), orderBox, orderR5)
	three := version(third)
	stored = stated(three)
	if node, found, err := graphstore.ReadNode(ctx, database.Pool, refs.BlockNodeKind, address("k2")); err != nil || !found || node.State != graphstore.StateGone {
		t.Errorf("after version 3 the second criterion's node reads %+v (found %t, %v), want it gone", node, found, err)
	}
	// Version 3 leaves the fourth requirement as it was: its parent is still the second criterion,
	// a block whose state is gone.
	if held := currentPartOf(t, database, address("r5")); held.ToID != address("k2") {
		t.Errorf("after version 3 the fourth requirement %s is part of %s/%s, want %s, the criterion version 3 drops, a parent whose state is gone", address("r5"), held.ToKind, held.ToID, address("k2"))
	}
	rendered = rig.requireRenderedAsStored(t, spec, refKey, three)
	requireOnceInPlace(t, refKey, three, rendered, stored, orderR5)
	if strings.Contains(rendered, orderK2) {
		t.Errorf("the render of %s@v%d holds the text of %s, a block whose state is gone at that version", refKey, three, address("k2"))
	}
	if again := rig.requireRenderedAsStored(t, spec, refKey, two); again != renderedTwo {
		t.Errorf("version %d renders %q after the second criterion went gone, want the %q it rendered before", two, again, renderedTwo)
	}

	fourth := joinRenderings(orderK1, orderParagraph, orderR1, orderR2, orderR3(ask), orderBox, orderR5, orderSame, orderRule, orderSame, orderRule)
	four := version(fourth)
	// Version 4 stores the text written: beside what version 3 holds, two top-level paragraphs that
	// each read orderSame and two orderRule rules, each after one of the two paragraphs.
	if stored := stated(four); stored != fourth {
		t.Errorf("version %d of %s stores %q, which differs from the %q written from byte %d, want the text written: two top-level paragraphs reading %q and two %q rules, each after one of them, beside what version 3 holds",
			four, refKey, stored, fourth, firstDifference(stored, fourth), orderSame, orderRule)
	}
	renderedFour := rig.requireRenderedAsStored(t, spec, refKey, four)
	requireSameWordsInPlace(t, database, refKey, four, renderedFour, fourth, rig.now(t))

	fifth := joinRenderings(orderK1, orderParagraph, orderR1, orderR2, orderR3(ask),
		":::callout{#box kind=\"note\" title=\"\"}\nThe box holds:\n\n"+orderSame+"\n:::", orderR4, orderR5, orderRule, orderSame, orderRule)
	five := version(fifth)
	stated(five)
	rig.requireRenderedAsStored(t, spec, refKey, five)
	if held, err := graphstore.CurrentOut(ctx, database.Pool, refs.BlockNodeKind, address("r4"), []string{refs.TupleTextParent}); err != nil ||
		len(held) != 1 || held[0].ToKind != graphstore.KindArtifact || held[0].ToID != refKey {
		t.Errorf("after version 5 the boxed requirement's text parents are %+v (%v), want the document's node", held, err)
	}
	members, err := refs.TreeMembers(ctx, database.Pool, refKey, refs.TreeCut{At: rig.now(t), Dated: true})
	if err != nil {
		t.Fatalf("read the members of the spec: %v", err)
	}
	facts, err := refs.TreeFactsOf(ctx, database.Pool, members, refs.TreeCut{At: rig.now(t), Dated: true})
	if err != nil {
		t.Fatalf("read the members of the spec: %v", err)
	}
	boxed := 0
	for _, member := range members {
		if facts[member].Values[graphstore.AttributeText] != orderSame {
			continue
		}
		for _, relation := range facts[member].Relations {
			if relation.Kind == refs.TupleTextParent && relation.To.ID == address("box") {
				boxed++
			}
		}
	}
	if boxed != 1 {
		t.Errorf("after version 5 %d paragraphs reading %q name the callout as their text parent, want the one moved into it", boxed, orderSame)
	}
	if again := rig.requireRenderedAsStored(t, spec, refKey, four); again != renderedFour {
		t.Errorf("version %d renders %q after version 5, want the %q it rendered before", four, again, renderedFour)
	}
}

// A fragment of an issue room renders its own bytes (R1). The room renders its own fragment first,
// then the Verification document, the plan and the spec: through the room of DOC-3 and its
// settlement a peer writes a Verification document ending with a `-` list, a plan opening with a
// `-` list, which the room's joined rendering writes with the other marker, and a spec opening
// with a rule and holding a second one later, whose first the joined rendering writes `---` and
// the spec's own rendering `***`. The settlement writes a version of each from its own fragment's
// rendering, each holding the version_renders row its room pass recorded, and each renders its
// stored bytes; the text value of the plan's and the spec's first block is its slice of its own
// document's stored bytes. The Verification document's blocks read alike in both renderings.
func renderStepFragments(t *testing.T, rig *renderRig, service *Service, serverURL string) {
	ctx := context.Background()
	database := rig.database
	room := createIssueRoom(t, database, 3)
	writeRoomQueryNodes(t, database, room)
	documents := []struct {
		id, query, text string
	}{
		// Each document holds a node its own query takes - the Verification document a check before
		// the list it ends with, the plan a plan task after the list it opens with, the spec a
		// requirement between its two rules - so the digest each room pass records is a real
		// record's (requireRecordOfNodes), and each keeps the edge the case turns on.
		{room.verification, graphstore.QueryVerification, "A proof of the list.\n\n" +
			":::check{#cf surface=\"api\" run=\"go test ./x\"}\nThe fragment's own check.\n:::\n\n- the first proof\n- the second proof\n"},
		{room.plan, graphstore.QueryPlan, "- the first step\n- the second step\n\n:::plan_task{#tf}\nThe fragment's own task.\n:::\n\nThe plan's closing words.\n"},
		{room.spec, graphstore.QuerySpec, "***\n\nThe spec's words.\n\n" + renderAtVersionRequirement("rf", "The fragment's own requirement.") + "\n***\n\nThe spec's last words.\n"},
	}
	peer := connectPeer(t, serverURL, room.spec, "alice")
	// The peer writes over the plan's fragment only once its copy holds the room's stored seed,
	// else the seed arrives after the write and stands beside it.
	if err := peer.WaitForText(fragmentMarkdown(room.plan), planSeed, roomWait(t)); err != nil {
		t.Fatalf("a peer's copy of DOC-3's room: %v", err)
	}
	stored := storedUpdateCount(t, database, room.tree)
	for _, document := range documents {
		tree, err := pmdoc.Parse(document.text)
		if err != nil {
			t.Fatalf("parse %q: %v", document.text, err)
		}
		want, err := pmdoc.Render(tree)
		if err != nil {
			t.Fatalf("render %q: %v", document.text, err)
		}
		fragment := peer.Doc.GetXmlFragment(document.id)
		var updated error
		if _, err := peer.Send(func(txn *crdt.Transaction) { updated = pmdoc.Update(txn, fragment, tree) }); err != nil || updated != nil {
			t.Fatalf("write %q into the fragment of %s: %v, %v", document.text, document.id, err, updated)
		}
		if err := peer.WaitForText(fragmentMarkdown(document.id), want, roomWait(t)); err != nil {
			t.Fatalf("a peer's copy of DOC-3's room: %v", err)
		}
	}
	settleLandedWrite(t, ctx, database, service, room, stored)
	// The case's premise, read: the room's joined rendering writes the plan's list with `*` and the
	// spec's opening rule `---`, where the versions, each its own fragment's rendering, store `-` and
	// `***`, and the Verification document alike in both.
	requireJoinedRenderingOfFragments(t, service, database, room)
	for _, document := range documents {
		var refKey string
		var number int
		if err := database.Pool.QueryRow(ctx, `
			select a.ref_key, (select max(v.number) from artifact_versions v where v.artifact_id = a.id)
			from artifacts a where a.id = $1`, document.id).Scan(&refKey, &number); err != nil {
			t.Fatalf("read the newest version of %s: %v", document.id, err)
		}
		// The settlement writes version 2 of each document, after the empty version 1
		// createIssueRoom writes, and the case renders version 2.
		if number != 2 {
			t.Errorf("the settlement of the room of %s left %s at version %d, want version 2, written after the empty version 1 createIssueRoom writes", room.issue, refKey, number)
		}
		if first := storedVersionMarkdown(t, database, document.id, 1); first != "" {
			t.Errorf("version 1 of %s stores %q, want the empty version createIssueRoom writes", refKey, first)
		}
		requireStatedRow(t, database, room.issue, document.query, document.id, number)
		requireRecordOfNodes(t, database, room.issue, document.query, document.id, refKey, number)
		rig.requireRenderedAsStored(t, document.id, refKey, number)
		if document.id == room.verification {
			continue
		}
		var rendered time.Time
		if err := database.Pool.QueryRow(ctx, `select at from version_renders where artifact_id = $1 and number = $2`, document.id, number).Scan(&rendered); err != nil {
			t.Fatalf("read the row of %s@v%d: %v", refKey, number, err)
		}
		cut := refs.TreeCut{At: rendered, Dated: true}
		members, err := refs.TreeMembers(ctx, database.Pool, refKey, cut)
		if err != nil {
			t.Fatalf("read the members of %s: %v", refKey, err)
		}
		facts, err := refs.TreeFactsOf(ctx, database.Pool, members, cut)
		if err != nil {
			t.Fatalf("read the members of %s: %v", refKey, err)
		}
		var firstBlock refs.Target
		var firstRank string
		for _, member := range members {
			for _, relation := range facts[member].Relations {
				if relation.Kind != refs.TupleTextParent || relation.To.Kind != graphstore.KindArtifact || relation.To.ID != refKey {
					continue
				}
				if held := facts[member].Values[refs.AttributeTextRank]; firstBlock.ID == "" || held < firstRank {
					firstBlock, firstRank = member, held
				}
			}
		}
		text := facts[firstBlock].Values[graphstore.AttributeText]
		versioned := storedVersionMarkdown(t, database, document.id, number)
		if text == "" || !strings.HasPrefix(versioned, text) {
			t.Errorf("the text value of %s is %q, want its slice of %s@v%d, %q", firstBlock.ID, text, refKey, number, versioned[:min(len(text), len(versioned))])
		}
	}
}

func renderStepNoBytes(t *testing.T, rig *renderRig) {
	var file string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		with file as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ($1, 'DOC', 'diagram-bin', 'diagram.bin', 'file', false, '{"kind":"user","id":"alice"}')
			returning id
		), version as (
			insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
			select id, 1, '\x0001'::bytea, 'application/octet-stream', 2, $2, '[{"kind":"user","id":"alice"}]' from file
		)
		select id::text from file`, rig.room.issue, reviewTextHash("\x00\x01")).Scan(&file); err != nil {
		t.Fatalf("write a file: %v", err)
	}
	if got := rig.renderVersion(t, file, 1); got.Source != NoBytes || got.Markdown != "" {
		t.Errorf("a version whose markdown is null renders %q from %q, want no bytes", got.Markdown, got.Source)
	}
	// An empty markdown is a document: the spec's first version holds one.
	if got := rig.renderVersion(t, rig.room.spec, 1); got.Source != StoredBytes || got.Markdown != "" {
		t.Errorf("the spec's empty first version renders %q from %q, want its stored empty markdown", got.Markdown, got.Source)
	}
}

func renderStepTextColumns(t *testing.T, rig *renderRig) {
	rows, err := rig.database.Pool.Query(context.Background(), `
		select column_name || ' ' || data_type || ' ' || is_nullable
		from information_schema.columns
		where table_schema = 'public' and table_name = 'document_block_texts'
		order by ordinal_position`)
	if err != nil {
		t.Fatalf("read document_block_texts' columns: %v", err)
	}
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read document_block_texts' columns: %v", err)
	}
	want := []string{"artifact_id uuid NO", "block_id text NO", "version integer NO", "text text YES"}
	if !slices.Equal(columns, want) {
		t.Errorf("document_block_texts holds the columns %v, want %v as 0121_block_graph.up.sql creates them", columns, want)
	}
}

// TestTheDecisionsQueryTakesItsNodes: over a walk holding an answered ask's node with a reading
// under it, the block that shows that ask in the spec, an ask nobody has answered with a reading
// under its block, a decision with a reading under it, a requirement, and a request for a
// document's approval with a reading under its node, the decisions query takes each question's own
// node, the decision, the reading under the decision and the reading under the answered question's
// node, and nothing else: neither block of an ask, nor the reading in the ask nobody has answered,
// which is no reading yet, nor the approval request, an ask of the issue's conversation whose row
// holds another kind (the walk's read of the conversation answers each ask's, refs.ExcerptedNode's
// AskKind), nor the reading under it. Its record is built by that rule, as every query's is
// (queryDefinitions; R14 gives the decisions query definition_version 1, and each of its versions
// holds its record's digest, R15).
func TestTheDecisionsQueryTakesItsNodes(t *testing.T) {
	t.Parallel()
	issue := refs.Target{Kind: graphstore.KindIssue, ID: "CORE-1"}
	ask := refs.Target{Kind: graphstore.KindAsk, ID: "5d1f6a3e-0c4b-4f7e-9b1a-2c3d4e5f6a7b"}
	open := refs.Target{Kind: graphstore.KindAsk, ID: "6e2a7b4f-1d5c-4a8f-8c2b-3d4e5f6a7b8c"}
	approval := refs.Target{Kind: graphstore.KindAsk, ID: "7f3b8c5a-2e6d-4b9a-9d3c-4e5f6a7b8c9d"}
	openBlock := refs.Target{Kind: refs.BlockNodeKind, ID: "CORE-1/tree#a2"}
	decision := refs.Target{Kind: refs.BlockNodeKind, ID: "CORE-1/tree#d1"}
	nodes := []TreeNode{
		{Kind: issue.Kind, ID: issue.ID, Type: graphstore.SupertagIssue},
		{Kind: ask.Kind, ID: ask.ID, Parent: issue, Type: graphstore.SupertagAsk},
		{Kind: refs.BlockNodeKind, ID: "CORE-1/tree#a1", Parent: issue, Type: graphstore.SupertagAsk},
		{Kind: decision.Kind, ID: decision.ID, Parent: issue, Type: refs.DecisionSupertag},
		{Kind: refs.BlockNodeKind, ID: "CORE-1/tree#g1", Parent: decision, Type: refs.ReadingSupertag},
		{Kind: refs.BlockNodeKind, ID: "CORE-1/tree#g2", Parent: ask, Type: refs.ReadingSupertag},
		{Kind: refs.BlockNodeKind, ID: "CORE-1/tree#r1", Parent: issue, Type: "requirement"},
		{Kind: open.Kind, ID: open.ID, Parent: issue, Type: graphstore.SupertagAsk},
		{Kind: openBlock.Kind, ID: openBlock.ID, Parent: issue, Type: graphstore.SupertagAsk},
		{Kind: refs.BlockNodeKind, ID: "CORE-1/tree#g3", Parent: openBlock, Type: refs.ReadingSupertag},
		{Kind: approval.Kind, ID: approval.ID, Parent: issue, Type: graphstore.SupertagAsk},
		{Kind: refs.BlockNodeKind, ID: "CORE-1/tree#g4", Parent: approval, Type: refs.ReadingSupertag},
	}
	conversation := map[refs.Target]refs.ExcerptedNode{
		ask:      {AskKind: questionAsk},
		open:     {AskKind: questionAsk},
		approval: {AskKind: "approval"},
	}
	tree := IssueTree{Issue: issue.ID, Nodes: nodes, Memo: -1, Conversation: conversation, index: map[refs.Target]int{}}
	for index, node := range nodes {
		tree.index[node.target()] = index
	}
	taken, defined := tree.Takes(graphstore.QueryDecisions)
	var addresses []string
	for _, index := range taken {
		addresses = append(addresses, nodes[index].Address())
	}
	want := []string{nodes[1].Address(), nodes[3].Address(), nodes[4].Address(), nodes[5].Address(), nodes[7].Address()}
	if !defined || !slices.Equal(addresses, want) {
		t.Errorf("the decisions query takes %v (defined %t), want %v: each question's own node, the decision, the reading under it and the reading under the answered question",
			addresses, defined, want)
	}
	if _, built := queryDefinitions[graphstore.QueryDecisions]; !built {
		t.Errorf("no definition builds the record of the decisions query, want its versions to hold their record's digest")
	}
}

// TestAVersionWrittenBeforeTheCutoverKeepsItsStoredBytes holds R15's boundary for a document no
// query record covers: "every version written before [the cutover] keeps the bytes it holds". The
// document is notes.md of KEEP-1, an issue that has not converted, whose version 1 a build before
// the cutover wrote, as that release stores one: its artifacts and artifact_versions rows by SQL,
// with no version_renders row, which the version insert's trigger (document_block_versions_owe)
// leaves owing its block index. The reconciliation, as this head's boot runs it, then states that
// version. The version takes no version_renders row, and RenderVersion answers its stored bytes
// from the source stored: only a version this build's writer wrote renders from the tree.
func TestAVersionWrittenBeforeTheCutoverKeepsItsStoredBytes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	service, _ := newTestServiceInstance(t, database)
	const notes = "# Notes\n\nThe words a build before the cutover wrote.\n"
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('KEEP', 'Kept bytes', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('KEEP-1', 'KEEP', 1, 'An issue that has not converted', '{"kind":"user","id":"alice"}', 'U')`); err != nil {
		t.Fatalf("seed the issue KEEP-1: %v", err)
	}
	var id string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('KEEP-1', 'KEEP', 'notes-md', 'notes.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text`).Scan(&id); err != nil {
		t.Fatalf("create notes.md of KEEP-1: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, $2, '[{"kind":"user","id":"alice"}]')`, id, notes); err != nil {
		t.Fatalf("write version 1 of notes.md as a build before the cutover writes it: %v", err)
	}

	drainOwed(t, database, service)
	var stated *int
	if err := database.Pool.QueryRow(ctx, `
		select stated_version from document_block_versions where artifact_id = $1`, id).Scan(&stated); err != nil {
		t.Fatalf("read what the reconciliation stated of notes.md: %v", err)
	}
	if stated == nil || *stated != 1 {
		t.Fatalf("the reconciliation stated version %v of notes.md, want version 1: the case reads a version a pass of this build stated", stated)
	}
	var rows int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from version_renders where artifact_id = $1 and number = 1`, id).Scan(&rows); err != nil {
		t.Fatalf("count the version_renders rows of notes.md@v1: %v", err)
	}
	if rows != 0 {
		t.Errorf("version 1 of notes.md, written before the cutover, holds %d version_renders rows after the pass that stated it, want none (R15)", rows)
	}
	rendering, err := RenderVersion(ctx, database.Pool, renderWho, id, 1)
	if err != nil {
		t.Fatalf("render version 1 of notes.md: %v", err)
	}
	if rendering.Source != StoredBytes || rendering.Markdown != notes {
		t.Errorf("version 1 of notes.md renders %q from %s, want its stored bytes %q from %s", rendering.Markdown, rendering.Source, notes, StoredBytes)
	}
}
