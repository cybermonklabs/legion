package issuetree

import (
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type rewrittenStatements struct {
	store.Queryer
	rewrite func(sql string) string
}

func (q rewrittenStatements) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return q.Queryer.Query(ctx, q.rewrite(sql), args...)
}

func (q rewrittenStatements) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return q.Queryer.QueryRow(ctx, q.rewrite(sql), args...)
}

func (q rewrittenStatements) WithOwnerReads(ctx context.Context, rule ownerrule.Rule, read func(store.Queryer) error) error {
	return store.AsOwnerIn(ctx, q.Queryer, rule, read)
}

var (
	fencedIDs     = regexp.MustCompile(` offset 0\) (wanted|post|initial|child|placement_parent|p|k)\b`)
	staleDocument = regexp.MustCompile(`from artifacts stale_row\s+where stale_row\.ref_key = split_part\(stale_foot\.id, '#', 1\)`)
)

const (
	indexedPost     = "c0000000-0000-4000-8000-000000000001"
	indexedReply    = "c0000000-0000-4000-8000-0000000000a1"
	indexedAnswer   = "c0000000-0000-4000-8000-0000000000a2"
	indexedAsk      = "c0000000-0000-4000-8000-0000000000a3"
	indexedAskReply = "c0000000-0000-4000-8000-0000000000a4"
)

func seedIndexedTree(t *testing.T, database *store.Store) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		seedRankedConversation(t, t.Context(), tx)
		s := conversationSeeder{t: t, ctx: t.Context(), tx: tx}
		s.exec("an ask", `insert into asks (id, issue_key, author, question, created_at) values ($1::uuid, $2, $3::jsonb, 'Which format?', '2026-12-01T10:00:00Z')`,
			indexedAsk, conversationScaleIssue, conversationScaleAgent)
		s.exec("the replies", `insert into comments (id, issue_key, author, body, created_at, reply_to, answers, ask_id) values
			($3::uuid, $1, $2::jsonb, 'A reply to the post.', '2026-12-01T10:01:00Z', $7::uuid, null, null),
			($4::uuid, $1, $2::jsonb, 'An answer to the reply.', '2026-12-01T10:02:00Z', $7::uuid, $3::uuid, null),
			($5::uuid, $1, $2::jsonb, 'A reply to the ask.', '2026-12-01T10:30:00Z', null, null, $6::uuid)`,
			conversationScaleIssue, conversationScalePerson, indexedReply, indexedAnswer, indexedAskReply, indexedAsk, indexedPost)
		tuple := func(kind, id, name, toKind, toID string) {
			s.exec("a tuple of "+kind+" "+id, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				values ($1, $2, $3, $4, $5, statement_timestamp(), $6::jsonb, 0, true)`, kind, id, name, toKind, toID, conversationScalePerson)
		}
		tuple(graphstore.KindAsk, indexedAsk, graphstore.TupleAnsweredAt, graphstore.KindValue, "2026-12-01T10:15:00Z")
		tuple(graphstore.KindAsk, indexedAsk, graphstore.TuplePartOf, graphstore.KindIssue, conversationScaleIssue)
		for mark, head := range map[string]Position{"mark-post": {Kind: graphstore.KindComment, ID: indexedPost}, "mark-answer": {Kind: graphstore.KindAsk, ID: indexedAsk}} {
			s.exec("the mark "+mark, `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
				values ($1, $2, $1, 'project', 'settled', '{}'::jsonb, '2026-12-01T11:00:00Z', $3::jsonb, 0, 'CONV')`, graphstore.KindSupersession, mark, conversationScalePerson)
			if head.Kind == graphstore.KindAsk {
				tuple(graphstore.KindSupersession, mark, graphstore.AttributeOf, graphstore.KindValue, graphstore.OfAnswer)
			}
			tuple(graphstore.KindSupersession, mark, graphstore.TupleOfIssue, graphstore.KindIssue, conversationScaleIssue)
			tuple(graphstore.KindSupersession, mark, graphstore.TuplePartOf, head.Kind, head.ID)
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the tree: %v", err)
	}
}

// TestTheTreeKeepsItsIndexesInTheRoleOfRequests reads branches, children, the conversation and the supersessions of one
// issue as the tables' owner and as store.RequestRole. Both get the same answers, and the request's statements find their
// posts by the same indexes. An id in capital letters names no post of the tree. The one comparison that the tree takes from refs, of a
// stale node's document, is judged with its value computed first. The control takes the fence off every computed id: the
// answers stay, and each of the six statements reads posts without their index.
// How the functions of the policies read their own tables needs rows that this test doesn't give; the catalogue of
// storetest/request_calls.go proves that.
func TestTheTreeKeepsItsIndexesInTheRoleOfRequests(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIndexedTree(t, database)
	capitals := strings.ToUpper(indexedPost)
	under := []Position{{Kind: "issue", ID: conversationScaleIssue}, {Kind: "comment", ID: indexedPost}, {Kind: "comment", ID: indexedReply},
		{Kind: "ask", ID: indexedAsk}, {Kind: "requirement", ID: "ffffffff-0000-4000-8000-000000000001"}, {Kind: "comment", ID: capitals}}
	type answers struct {
		Branches map[string]Position
		Children []Children
		Page     ConversationPage
		Marks    []conversationSupersession
	}
	read := func(ctx context.Context, q store.Queryer) answers {
		t.Helper()
		source := NewStoreSource(q, conversationScaleIssue, model.Actor{Kind: "user", ID: "alice"}, model.Viewer{Person: "alice", Open: true, Sees: []string{"CONV"}})
		got := answers{Branches: map[string]Position{}}
		var err error
		for _, at := range under[1:] {
			if got.Branches[at.ID], err = source.ResolveBranch(ctx, at.ID); err != nil {
				t.Fatalf("resolve %s %s: %v", at.Kind, at.ID, err)
			}
		}
		source.placed[branchOwner{"comment", capitals}] = true
		if got.Children, err = source.Children(ctx, under, MaxChildren); err != nil {
			t.Fatalf("read the children: %v", err)
		}
		if got.Page, err = source.Conversation(ctx, nil, ConversationLimit, keepConversationText); err != nil {
			t.Fatalf("read the conversation: %v", err)
		}
		if got.Marks, err = source.supersessions(ctx); err != nil {
			t.Fatalf("read the supersessions: %v", err)
		}
		return got
	}
	want := read(t.Context(), database.Pool)
	childrenOf := func(index int) (ids []string) {
		for _, child := range want.Children[index].Rows {
			ids = append(ids, child.Node.ID)
		}
		return ids
	}
	for index, child := range map[int]string{1: indexedReply, 2: indexedAnswer, 3: indexedAskReply} {
		if !slices.Contains(childrenOf(index), child) {
			t.Errorf("under %s %s stand %v, want %s among them", under[index].Kind, under[index].ID, childrenOf(index), child)
		}
		if want.Branches[under[index].ID] != under[index] {
			t.Errorf("%s resolves to %+v, want %+v", under[index].ID, want.Branches[under[index].ID], under[index])
		}
	}
	if got := want.Branches[capitals]; got != (Position{}) || want.Children[5].Total != 0 || len(want.Children[5].Rows) != 0 {
		t.Errorf("%s resolves to %+v with the children %+v, want no post of the tree", capitals, got, want.Children[5])
	}
	members := map[string]bool{}
	for _, mark := range want.Marks {
		maps.Copy(members, mark.members)
	}
	for _, member := range []string{"comment/" + indexedAnswer, "comment/" + indexedAskReply} {
		if !members[member] {
			t.Errorf("the marks take %v, want %s among them", slices.Sorted(maps.Keys(members)), member)
		}
	}
	if !slices.ContainsFunc(want.Page.Nodes, func(node displaymodel.IssueTreeNode) bool { return node.ID == indexedAskReply }) {
		t.Errorf("the conversation lacks the reply to the ask: %+v", want.Page.Nodes)
	}

	server, loses := storetest.ServerLosesLeakyIndexConditions(t, database.Pool)
	pool := storetest.Request(t, database).Pool
	viewer := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true, Sees: []string{"CONV"}})
	lost := func(name string, rewrite func(string) string) []storetest.IndexFault {
		t.Helper()
		ctx, sent := storetest.WithOwnRequestStatements(viewer)
		got := read(ctx, rewrittenStatements{pool, func(sql string) string {
			return rewrite(staleDocument.ReplaceAllString(sql,
				`from (select split_part(stale_foot.id, '#', 1) as ref_key offset 0) stale_document join artifacts stale_row on stale_row.ref_key = stale_document.ref_key`))
		}})
		if !reflect.DeepEqual(got, want) {
			gotten, _ := json.Marshal(got)
			wanted, _ := json.Marshal(want)
			t.Errorf("%s, a request reads\n%s\nwant what the owner reads\n%s", name, gotten, wanted)
		}
		if !loses {
			return nil
		}
		return sent.LostIndexes(t)
	}
	fenced := lost("with each id computed first", func(sql string) string { return sql })
	bare := lost("with each id computed inside its comparison", func(sql string) string { return fencedIDs.ReplaceAllString(sql, `) $1`) })
	if !loses {
		t.Logf("the index check is not applicable here: PostgreSQL %s keeps the index conditions that the control loses on PostgreSQL 18.7 and later", server)
		return
	}
	for _, fault := range fenced {
		if fault.Function != "" && fault.Refused != nil {
			continue
		}
		t.Errorf("the tree loses an index as %s (PostgreSQL %s): %s", store.RequestRole, server, fault)
	}
	losing := map[string]bool{}
	for _, fault := range bare {
		sender, _, _ := strings.Cut(fault.Place, " (")
		if fault.Refused == nil && !fault.Check && !fault.Closed && (fault.Table == "comments" || fault.Table == "asks") {
			losing[sender[strings.LastIndexByte(sender, '.')+1:]] = true
		}
	}
	for _, sender := range []string{"ResolveBranch", "counts", "Children", "Conversation", "conversationNodes", "supersessions"} {
		if !losing[sender] {
			t.Errorf("control: with each id computed inside its comparison, the statement of %s loses no index of the posts; those of %v do", sender, slices.Sorted(maps.Keys(losing)))
		}
	}
}
