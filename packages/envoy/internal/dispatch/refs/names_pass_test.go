package refs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	namesAnchoredComment     = "acce5500-0000-4000-8000-000000000801"
	namesAnchoredAsk         = "acce5500-0000-4000-8000-000000000802"
	namesKeptReply           = "acce5500-0000-4000-8000-000000000803"
	namesWithheldReply       = "acce5500-0000-4000-8000-000000000804"
	namesMixedDocument       = "acce5500-0000-4000-8000-000000000810"
	namesPinnedDocument      = "acce5500-0000-4000-8000-000000000811"
	namesReservedDocument    = "acce5500-0000-4000-8000-000000000812"
	namesWanderedDocument    = "acce5500-0000-4000-8000-000000000813"
	namesPrivateDocumentLens = "acce5500-0000-4000-8000-000000000820"
	namesMixedLens           = "acce5500-0000-4000-8000-000000000821"
	namesReservedLens        = "acce5500-0000-4000-8000-000000000822"
	namesFindingLens         = "acce5500-0000-4000-8000-000000000823"
	namesPinnedLens          = "acce5500-0000-4000-8000-000000000824"
	namesKeptBlockLens       = "acce5500-0000-4000-8000-000000000825"
	namesWithheldBlockLens   = "acce5500-0000-4000-8000-000000000826"
	namesPrivatePairLens     = "acce5500-0000-4000-8000-000000000830"
	namesPrivatePairOther    = "acce5500-0000-4000-8000-000000000831"
	namesReservedPairLens    = "acce5500-0000-4000-8000-000000000832"
	namesReservedPairOther   = "acce5500-0000-4000-8000-000000000833"
	namesRiskPairRisk        = "acce5500-0000-4000-8000-000000000834"
	namesRiskPairOther       = "acce5500-0000-4000-8000-000000000835"

	namesWanderedBlock = "PUB-1/wandered#b1"
	namesReservedBlock = "PUB-1/kept#b1"
	namesPinnedBlock   = "PUB-1/pinned#b1"
)

var namesFinding = graphstore.FindingID(namesReservedLens, "f1")

// seedNamesPass writes, beside seedNodeAccess's PUB and PRIV, a readable node that names each
// kind of node bob may not read: as its parent, as its issue key, or through the part_of ties its
// standing issue is reached by. The lenses, the finding and the risks are bare graph rows that
// record no document id, so none of them is stale after the wandered document moves.
func seedNamesPass(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	seedNodeAccess(t, ctx, pool)
	const alice = `'{"kind":"user","id":"alice"}'`
	node := func(kind, id, visibility string) string {
		return `('` + kind + `', '` + id + `', '` + kind + `', '` + visibility + `', 'live', now(), ` + alice + `, 0, 'PUB', null)`
	}
	partOf := func(fromKind, fromID, toKind, toID string) string {
		return `('` + fromKind + `', '` + fromID + `', 'part_of', '` + toKind + `', '` + toID + `', now(), ` + alice + `, 0, true)`
	}
	seedInOneTransaction(t, ctx, pool, "names pass fixture", []struct{ what, statement string }{
		{"create the issues", `insert into issues (key, project_key, number, title, created_by, rank, parent_key) values
			('PUB-3', 'PUB', 3, 'An issue of PUB under PRIV-1', ` + alice + `, 'U', 'PRIV-1'),
			('PUB-4', 'PUB', 4, 'An issue of PUB reserved for alice', ` + alice + `, 'U', null),
			('PUB-5', 'PUB', 5, 'An issue of PUB under the reserved one', ` + alice + `, 'U', 'PUB-4'),
			('PUB-6', 'PUB', 6, 'The issue the wandered document moves to', ` + alice + `, 'U', null)`},
		{"create the documents", `insert into artifacts (id, issue_key, project_key, session_id, slug, name, kind, created_by) values
			('` + namesMixedDocument + `', 'PRIV-1', 'PUB', null, 'mixed', 'mixed', 'doc', ` + alice + `),
			('` + namesPinnedDocument + `', 'PUB-1', 'PUB', null, 'pinned', 'pinned', 'doc', ` + alice + `),
			('` + namesReservedDocument + `', 'PUB-1', 'PUB', null, 'kept', 'kept', 'doc', ` + alice + `),
			('` + namesWanderedDocument + `', 'PUB-1', 'PUB', null, 'wandered', 'wandered', 'doc', ` + alice + `)`},
		{"version the documents", `insert into artifact_versions (artifact_id, number, authors)
			select id, 1, '[{"kind":"user","id":"alice"}]' from artifacts
			where id in ('` + namesPinnedDocument + `', '` + namesReservedDocument + `', '` + namesWanderedDocument + `')`},
		{"index the documents' blocks", `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select id, 'b1', ref_key || '#b1', 'paragraph', 'sha', 'Block of ' || slug, 1, now() from artifacts
			where id in ('` + namesPinnedDocument + `', '` + namesReservedDocument + `', '` + namesWanderedDocument + `')`},
		{"move the wandered document to PUB-6", `update artifacts set issue_key = 'PUB-6' where id = '` + namesWanderedDocument + `'`},
		{"retire the pinned document", `insert into artifact_retirements (artifact_id) values ('` + namesPinnedDocument + `')`},
		{"anchor a comment of PUB to the document of PRIV", `insert into comments (id, issue_key, author, body, anchor) values
			('` + namesAnchoredComment + `', 'PUB-1', ` + alice + `, 'A comment anchored to PRIV', '{"artifact_id": "` + accessPrivateDocument + `", "version": 1}')`},
		{"anchor an ask of PUB to the document of PRIV", `insert into asks (id, issue_key, author, question, anchor) values
			('` + namesAnchoredAsk + `', 'PUB-1', ` + alice + `, 'An ask anchored to PRIV', '{"artifact_id": "` + accessPrivateDocument + `", "version": 1}')`},
		{"reply to a block of a comment of PUB and to one of PRIV", `insert into comments (id, issue_key, author, body, reply_to, replies_to_block) values
			('` + namesKeptReply + `', 'PUB-1', ` + alice + `, 'A reply to the comment of PUB', '` + accessPublicComment + `', 'comment/` + accessPublicComment + `#b1'),
			('` + namesWithheldReply + `', 'PUB-1', ` + alice + `, 'A reply to the comment of PRIV', '` + accessPrivateComment + `', 'comment/` + accessPrivateComment + `#b1')`},
		{"store the lenses, the finding and the risks", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key, parties) values
			` + strings.Join([]string{
			node(graphstore.KindLens, namesPrivateDocumentLens, "project"),
			node(graphstore.KindLens, namesMixedLens, "project"),
			node(graphstore.KindLens, namesReservedLens, "author"),
			node(BlockNodeKind, namesFinding, "project"),
			node(graphstore.KindLens, namesFindingLens, "project"),
			node(graphstore.KindLens, namesPinnedLens, "project"),
			node(graphstore.KindLens, namesKeptBlockLens, "project"),
			node(graphstore.KindLens, namesWithheldBlockLens, "project"),
			node(graphstore.KindLens, namesPrivatePairLens, "project"),
			node(graphstore.KindLens, namesPrivatePairOther, "project"),
			node(graphstore.KindLens, namesReservedPairLens, "project"),
			node(graphstore.KindLens, namesReservedPairOther, "project"),
			node(graphstore.KindRisk, namesRiskPairRisk, "project"),
			node(graphstore.KindRisk, namesRiskPairOther, "project"),
		}, ",\n\t\t\t")},
		{"place them", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
			` + strings.Join([]string{
			partOf(graphstore.KindLens, namesPrivateDocumentLens, graphstore.KindArtifact, "PRIV-1/secret"),
			partOf(graphstore.KindLens, namesMixedLens, graphstore.KindArtifact, "PRIV-1/mixed"),
			partOf(graphstore.KindLens, namesReservedLens, graphstore.KindArtifact, "PUB-1/open"),
			partOf(BlockNodeKind, namesFinding, graphstore.KindLens, namesReservedLens),
			partOf(graphstore.KindLens, namesFindingLens, BlockNodeKind, namesFinding),
			partOf(graphstore.KindLens, namesPinnedLens, BlockNodeKind, namesPinnedBlock),
			partOf(graphstore.KindLens, namesKeptBlockLens, BlockNodeKind, "PUB-1/open#b1"),
			partOf(graphstore.KindLens, namesWithheldBlockLens, BlockNodeKind, "PRIV-1/secret#b1"),
			partOf(graphstore.KindLens, namesPrivatePairLens, BlockNodeKind, namesWanderedBlock),
			partOf(graphstore.KindLens, namesPrivatePairOther, BlockNodeKind, "PRIV-1/secret#b1"),
			partOf(graphstore.KindLens, namesReservedPairLens, BlockNodeKind, namesWanderedBlock),
			partOf(graphstore.KindLens, namesReservedPairOther, BlockNodeKind, namesReservedBlock),
			partOf(graphstore.KindRisk, namesRiskPairRisk, BlockNodeKind, namesWanderedBlock),
			partOf(graphstore.KindRisk, namesRiskPairOther, BlockNodeKind, "PRIV-1/secret#b1"),
		}, ",\n\t\t\t")},
	})
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reservations: %v", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	reserveForAuthor(t, tx, graphstore.KindIssue, "PUB-4")
	reserveForAuthor(t, tx, graphstore.KindArtifact, "PUB-1/pinned")
	reserveForAuthor(t, tx, graphstore.KindArtifact, "PUB-1/kept")
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the reservations: %v", err)
	}
}

// namesLine is what a node names beside itself: its parent, with the version it names that parent
// at, and its issue key, each "none" where the node names none.
func namesLine(node model.GraphNode) string {
	parent, key := "none", "none"
	if node.Parent != nil {
		parent = node.Parent.Kind + " " + node.Parent.ID
		if node.ParentVersion != nil {
			parent += fmt.Sprintf(" at v%d", *node.ParentVersion)
		}
	}
	if node.IssueKey != nil {
		key = *node.IssueKey
	}
	return "parent " + parent + ", key " + key
}

// TestTheNamesPassWithholdsEachNameTheReaderMayNotRead resolves readable nodes that each name a
// node bob may not read, for bob and for alice, each held (accessOutsider, accessInsider) and with
// a viewer that sees every row. Bob held reads no parent and no key of PRIV: a comment and an ask
// anchored to a document of PRIV answer their own issue as parent, with no version, as they would
// with no such document. A parent, or a node a standing issue is reached through, that is
// reserved for alice is withheld from bob on every read. alice reads every name.
//
// Each pair of lenses or risks of PUB is resolved alone: the first is on a block of a document
// that moved, which a batch of one block id finds by its node id and a batch of two misses, the
// second on a block bob may not read. A tie to that block is no parent bob's read resolves, so
// the moved block is the first one's parent.
func TestTheNamesPassWithholdsEachNameTheReaderMayNotRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedNamesPass(t, ctx, database.Pool)
	pool := database.Pool

	type named struct {
		kind, id          string
		outsider, insider string
		reserved          bool
	}
	cases := []named{
		{kind: graphstore.KindIssue, id: "PUB-3",
			outsider: "parent none, key PUB-3", insider: "parent issue PRIV-1, key PUB-3"},
		{kind: string(ItemComment), id: namesAnchoredComment,
			outsider: "parent issue PUB-1, key PUB-1", insider: "parent artifact " + accessPrivateDocument + " at v1, key PUB-1"},
		{kind: string(ItemAsk), id: namesAnchoredAsk,
			outsider: "parent issue PUB-1, key PUB-1", insider: "parent artifact " + accessPrivateDocument + " at v1, key PUB-1"},
		{kind: graphstore.KindLens, id: namesPrivateDocumentLens,
			outsider: "parent none, key none", insider: "parent artifact " + accessPrivateDocument + ", key PRIV-1"},
		{kind: graphstore.KindLens, id: namesMixedLens,
			outsider: "parent artifact " + namesMixedDocument + ", key none", insider: "parent artifact " + namesMixedDocument + ", key PRIV-1"},
		{kind: graphstore.KindIssue, id: "PUB-5", reserved: true,
			outsider: "parent none, key PUB-5", insider: "parent issue PUB-4, key PUB-5"},
		{kind: graphstore.KindLensBlock, id: namesFinding, reserved: true,
			outsider: "parent none, key none", insider: "parent lens " + namesReservedLens + ", key PUB-1"},
		{kind: graphstore.KindLens, id: namesFindingLens, reserved: true,
			outsider: "parent lens_block " + namesFinding + ", key none", insider: "parent lens_block " + namesFinding + ", key PUB-1"},
		{kind: graphstore.KindLens, id: namesPinnedLens, reserved: true,
			outsider: "parent none, key none", insider: "parent block " + namesPinnedBlock + " at v1, key PUB-1"},
		{kind: string(ItemComment), id: namesKeptReply,
			outsider: "parent block comment/" + accessPublicComment + "#b1, key PUB-1", insider: "parent block comment/" + accessPublicComment + "#b1, key PUB-1"},
		{kind: string(ItemComment), id: namesWithheldReply,
			outsider: "parent issue PUB-1, key PUB-1", insider: "parent block comment/" + accessPrivateComment + "#b1, key PUB-1"},
		{kind: graphstore.KindLens, id: namesKeptBlockLens,
			outsider: "parent block PUB-1/open#b1, key PUB-1", insider: "parent block PUB-1/open#b1, key PUB-1"},
		{kind: graphstore.KindLens, id: namesWithheldBlockLens,
			outsider: "parent none, key none", insider: "parent block PRIV-1/secret#b1, key PRIV-1"},
	}
	var rows []edgeRow
	for _, one := range cases {
		rows = append(rows, edgeRow{otherKind: one.kind, otherID: one.id})
	}
	resolve := func(t *testing.T, who model.Actor, rows []edgeRow) map[[2]string]resolvedNode {
		t.Helper()
		nodes, err := resolveNodes(ctx, pool, who, false, allScopes, rows)
		if err != nil {
			t.Fatalf("resolve the nodes for %s: %v", who.ID, err)
		}
		return nodes
	}
	for _, reader := range statementReaders {
		t.Run(reader.name, func(t *testing.T) {
			nodes := resolve(t, reader.who, rows)
			for _, one := range cases {
				want := one.insider
				if reader.who.ID == accessOutsider.ID && (reader.who.Viewer.AnyPrivate || one.reserved) {
					want = one.outsider
				}
				node, found := nodes[[2]string{one.kind, one.id}]
				if !found {
					t.Errorf("%s does not resolve the %s %s, which every reader may read", reader.name, one.kind, one.id)
					continue
				}
				if got := namesLine(node.GraphNode); got != want {
					t.Errorf("%s reads the %s %s with %s, want %s", reader.name, one.kind, one.id, got, want)
				}
			}
		})
	}

	moved := "parent " + BlockNodeKind + " " + namesWanderedBlock + ", key none"
	for _, pair := range []struct {
		name          string
		kind          string
		first, second string
		readers       []statementReader
	}{
		{"two lenses, the second on a block of PRIV", graphstore.KindLens, namesPrivatePairLens, namesPrivatePairOther,
			statementReaders[:1]},
		{"two lenses, the second on a block of a document reserved for alice", graphstore.KindLens, namesReservedPairLens, namesReservedPairOther,
			statementReaders[:2]},
		{"two risks, the second on a block of PRIV", graphstore.KindRisk, namesRiskPairRisk, namesRiskPairOther,
			statementReaders[:1]},
	} {
		t.Run(pair.name, func(t *testing.T) {
			for _, reader := range pair.readers {
				nodes := resolve(t, reader.who, []edgeRow{{otherKind: pair.kind, otherID: pair.first}, {otherKind: pair.kind, otherID: pair.second}})
				for _, want := range []struct{ id, line string }{{pair.first, moved}, {pair.second, "parent none, key none"}} {
					node, found := nodes[[2]string{pair.kind, want.id}]
					if !found {
						t.Errorf("%s does not resolve the %s %s, which every reader may read", reader.name, pair.kind, want.id)
						continue
					}
					if got := namesLine(node.GraphNode); got != want.line {
						t.Errorf("%s reads the %s %s with %s, want %s", reader.name, pair.kind, want.id, got, want.line)
					}
				}
			}
		})
	}
}
