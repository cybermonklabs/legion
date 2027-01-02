package graphcensus

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

type agreeingStore struct {
	document              preStoreDocument
	outer, inner, comment string
	mention               string
}

const (
	agreeingSession = "census-agreeing-session"
	agreeingRole    = "census-agreeing-role"
)

var censusWriter = model.Actor{Kind: "system", ID: "dispatch-census-test"}

func seedAgreeingStore(t *testing.T, database *store.Store) agreeingStore {
	t.Helper()
	ctx := context.Background()
	document := seedPreStoreDocument(t, database, "outer", "inner")
	seeded := agreeingStore{
		document: document,
		outer:    document.refKey + "#outer",
		inner:    document.refKey + "#inner",
	}
	seeded.mention = "block_ref " + seeded.inner + " mentions -> issue CORE-1"
	if _, err := database.Pool.Exec(ctx, `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		values ($1::uuid, 'inner', $2, 'issue', 'CORE-1', 'mentions', 1)
	`, document.artifactID, seeded.inner); err != nil {
		t.Fatalf("write the inner block's reference to CORE-1: %v", err)
	}
	facts.LetRowsDiffer(t, database.Pool)
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (artifact_id, author, body, anchor)
		values ($1::uuid, '{"kind":"user","id":"alice"}', 'A remark on the spec.', jsonb_build_object('artifact_id', $1::text))
		returning id::text
	`, document.artifactID).Scan(&seeded.comment); err != nil {
		t.Fatalf("write the comment on the document: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body)
		values ('CORE-1', jsonb_build_object('kind', 'session', 'id', $1::text), 'A session''s remark on the issue.')
	`, agreeingSession); err != nil {
		t.Fatalf("write the session's comment on the issue: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set route = 'role:' || $1 where key = 'CORE-1'`, agreeingRole); err != nil {
		t.Fatalf("route the issue to role %s: %v", agreeingRole, err)
	}
	writeBlockNodes(t, database, document)
	writeCommentNodes(t, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the parents' write: %v", err)
	}
	defer tx.Rollback(ctx)
	now := time.Now().UTC()
	parent := func(address, toKind, toID string) graphstore.Tuple {
		return graphstore.Tuple{
			FromKind: refs.BlockNodeKind, FromID: address, Kind: graphstore.LinkPartOf,
			ToKind: toKind, ToID: toID, At: now, Who: censusWriter, SourceEvent: graphstore.NoEvent, Asserted: true,
		}
	}
	mention := graphstore.Tuple{
		FromKind: refs.BlockNodeKind, FromID: seeded.inner, Kind: graphstore.LinkMentions,
		ToKind: graphstore.KindIssue, ToID: "CORE-1", Who: censusWriter, SourceEvent: graphstore.NoEvent, Asserted: true,
	}
	if err := tx.QueryRow(ctx, `
		update block_refs set node_kind = $2, node_address = from_node where artifact_id = $1::uuid returning created_at
	`, document.artifactID, refs.BlockNodeKind).Scan(&mention.At); err != nil {
		t.Fatalf("name the node of the inner block's reference to CORE-1: %v", err)
	}
	page := graphstore.RolePageID(agreeingRole)
	if err := graphstore.Write(ctx, tx, []graphstore.Node{
		graphstore.IssueNode("CORE-1", "CORE", censusWriter, now),
		graphstore.ArtifactNode(document.refKey, "CORE", "", censusWriter, now),
		graphstore.RoleNode(agreeingRole, censusWriter, now, graphstore.NoEvent),
		graphstore.PageNode(page, censusWriter, now, graphstore.NoEvent),
	}, []graphstore.Tuple{
		mention,
		{
			FromKind: graphstore.KindPage, FromID: page, Kind: graphstore.LinkPartOf,
			ToKind: graphstore.KindRole, ToID: agreeingRole, At: now, Who: censusWriter, SourceEvent: graphstore.NoEvent, Asserted: true,
		},
		parent(seeded.outer, "artifact", document.refKey),
		parent(seeded.inner, refs.BlockNodeKind, seeded.outer),
	}); err != nil {
		t.Fatalf("write the nodes of the issue, the document, the role and its page, the reference and the blocks' parents: %v", err)
	}
	if tag, err := tx.Exec(ctx, `
		update document_blocks set parent_block_id = 'outer' where artifact_id = $1::uuid and block_id = 'inner'
	`, document.artifactID); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("project the inner block's parent: %d rows, %v", tag.RowsAffected(), err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the parents' write: %v", err)
	}
	requireTheCensusAgrees(t, "the census of the seeded store", storeCensusOf(t, database))
	return seeded
}

func storeCensusOf(t *testing.T, database *store.Store) *StoreReport {
	t.Helper()
	report, err := StoreCensus(context.Background(), database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("take the store census: %v", err)
	}
	return report
}

var seededKinds = []string{"comment", "block", "block_ref", graphstore.KindPerson, graphstore.KindSession,
	graphstore.KindRole, graphstore.KindPage}

func requireTheCensusAgrees(t *testing.T, what string, report *StoreReport) {
	t.Helper()
	for _, kind := range report.Kinds {
		t.Logf("%s: kind=%s rows=%d nodes=%d row differences=%d node differences=%d",
			what, kind.Kind, kind.Rows, kind.Nodes, kind.RowDifferences, kind.NodeDifferences)
		for _, difference := range append(append([]Difference{}, kind.ReportedRows...), kind.ReportedNodes...) {
			t.Errorf("%s reads a difference of kind %s at %s: %s", what, kind.Kind, difference.At, difference.Cause)
		}
	}
	for _, name := range seededKinds {
		if kind := censusKind(t, report, name); kind.Rows == 0 || kind.Nodes == 0 {
			t.Errorf("%s read %d rows and %d live nodes of kind %s, which the fixture seeded: it compared nothing there",
				what, kind.Rows, kind.Nodes, name)
		}
	}
	if report.Differences() != 0 || report.Refused() {
		t.Fatalf("%s read %d difference(s) and refused=%t, want none and a pass", what, report.Differences(), report.Refused())
	}
}

func censusKind(t *testing.T, report *StoreReport, name string) KindReport {
	t.Helper()
	for _, kind := range report.Kinds {
		if kind.Kind == name {
			return kind
		}
	}
	t.Fatalf("the census reported no kind %s", name)
	return KindReport{}
}

func TestTheStoreCensusRefusesAKindThatCheckedNoRow(t *testing.T) {
	database := storetest.Open(t)
	seedAgreeingStore(t, database)
	report := storeCensusOf(t, database)
	if report.Refused() {
		t.Fatalf("the census of the agreeing store refuses, so taking a kind out of it would prove nothing")
	}
	optional := 0
	for index, held := range report.Kinds {
		emptied := *report
		emptied.Kinds = append([]KindReport{}, report.Kinds...)
		emptied.Kinds[index].Rows, emptied.Kinds[index].Nodes = 0, 0
		var printed strings.Builder
		emptied.Write(&printed)
		if held.MayBeEmpty {
			optional++
			line := "census: store kind=" + held.Kind + " checked no row, so the census proves nothing of it; a deployment may hold none, so it refuses nothing\n"
			if emptied.Refused() || !strings.Contains(printed.String(), line) || !strings.HasSuffix(printed.String(), "census: store ok\n") {
				t.Errorf("a census that checked no %s row, a kind a deployment may hold none of, reads refused=%t, want a pass that prints %q:\n%s",
					held.Kind, emptied.Refused(), line, printed.String())
			}
			continue
		}
		if held.EmptyAgrees {
			side := "node"
			if held.Triples {
				side = "tuple"
			}
			line := "census: store kind=" + held.Kind + " holds no row and no " + side + ": nothing of it is written yet, which is no refusal\n"
			if emptied.Refused() || !strings.Contains(printed.String(), line) || !strings.HasSuffix(printed.String(), "census: store ok\n") {
				t.Errorf("a census whose %s kind holds no row and no node reads refused=%t, want a pass printing %q:\n%s",
					held.Kind, emptied.Refused(), line, printed.String())
			}
			continue
		}
		verdict := "census: store REFUSED (kind(s) " + held.Kind + " checked no row, so the census proves nothing of them)\n"
		if !emptied.Refused() || emptied.Rows() == 0 || !strings.HasSuffix(printed.String(), verdict) {
			t.Errorf("a census that checked no %s row but %d rows of the other kinds reads refused=%t, want a refusal ending %q:\n%s",
				held.Kind, emptied.Rows(), emptied.Refused(), verdict, printed.String())
		}
	}
	if optional != 9 {
		t.Errorf("the census reads %d kinds a deployment may hold none of, want 9: the interaction, its frames, the visibility and state of a run, a lens, a finding, a risk, a constraint and a lens kind, and the visibility and project of a document's blocks", optional)
	}
}
