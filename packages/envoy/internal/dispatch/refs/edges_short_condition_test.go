package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

var (
	wholeEnds = edgeTests{end: VisibleEnd, kind: VisibleKind}
	// unaskedEnds is the control: a read that asks nothing of an end.
	unaskedEnds = edgeTests{
		end:  func(NodeKinds, string, string, bool, string) string { return "true" },
		kind: func(string, string, string) string { return "true" },
	}
)

// listedLinks adds to w links into blocks and links out of OPEN, and answers a query for each end of each link that w holds.
func (w *linkedCountWorld) listedLinks() []Query {
	w.t.Helper()
	both := []string{storedCountOpen, storedCountHidden}
	artifact, refKey := w.document(storedCountOpen)
	documentBlock := refKey + "#b1"
	w.exec("write "+documentBlock, `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1::uuid, 'b1', $2, 'paragraph', 's', 'e', 1, now())`, artifact, documentBlock)
	queries := []Query{{Direction: "in", Kind: graphstore.KindArtifact, ID: refKey}}
	blocks := map[string]string{BlockNodeKind: documentBlock}
	for _, kind := range itemKinds {
		id := w.item(kind, storedCountOpen)
		blocks[kind.BlockKind()] = w.block(kind, id)
		queries = append(queries, Query{Direction: "in", Kind: string(kind), ID: id})
	}
	reserved := w.item(ItemComment, storedCountOpen)
	w.reserve(graphstore.KindComment, reserved)
	type target struct{ kind, id string }
	targets := []target{{graphstore.KindComment, reserved}}
	for _, kind := range []string{graphstore.KindIssue, graphstore.KindArtifact, graphstore.KindComment, graphstore.KindMessage} {
		targets = append(targets, target{kind, w.targetOf(kind, storedCountHidden)})
	}
	targets = append(targets, target{graphstore.KindMessage, w.undeliveredMessage()})
	link := func(project string, to target) {
		source, _ := w.document(project)
		w.reference(graphstore.KindArtifact, source, to.kind, to.id)
		for _, named := range []bool{false, true} {
			w.documentBlockLink(project, to.kind, to.id, named)
		}
		for _, kind := range itemKinds {
			w.reference(string(kind), w.item(kind, project), to.kind, to.id)
			w.blockLink(kind, w.item(kind, project), to.kind, to.id)
		}
	}
	for _, to := range targets {
		link(storedCountOpen, to)
	}
	for kind, id := range blocks {
		for _, project := range both {
			link(project, target{kind, id})
		}
		w.reference(graphstore.KindMessage, w.undeliveredMessage(), kind, id)
		w.blockLink(ItemMessage, w.undeliveredMessage(), kind, id)
		author := w.item(ItemComment, storedCountOpen)
		w.reserve(graphstore.KindComment, author)
		w.reference(graphstore.KindComment, author, kind, id)
	}

	for _, c := range w.cases {
		queries = append(queries, Query{Direction: "in", Kind: c.targetKind, ID: c.target})
	}
	for _, query := range slices.Clone(queries) {
		if query.Kind == graphstore.KindArtifact {
			query.WholeDocuments = true
			queries = append(queries, query)
		}
	}
	rows, err := w.database.Pool.Query(w.t.Context(), `
		select from_kind, from_id from refs
		union select 'artifact', artifact_id::text from block_refs union select 'block', from_node from block_refs
		union select 'ask', ask_id::text from ask_block_refs union select 'ask_block', from_node from ask_block_refs
		union select 'comment', comment_id::text from comment_block_refs union select 'comment_block', from_node from comment_block_refs
		union select 'message', message_id::text from message_block_refs union select 'message_block', from_node from message_block_refs
		union select 'message', id::text from messages where in_reply_to is not null
		union select 'issue', key from issues where parent_key is not null
		union select 'issue', issue_key from issue_links
		union select 'ask', ask_id::text from ask_followers
		order by 1, 2`)
	if err != nil {
		w.t.Fatal(err)
	}
	sources, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Query, error) {
		query := Query{Direction: "out"}
		err := row.Scan(&query.Kind, &query.ID)
		return query, err
	})
	if err != nil {
		w.t.Fatalf("list the sources of the links: %v", err)
	}
	return append(queries, sources...)
}

func listedRows(t *testing.T, ctx context.Context, q BatchQueryer, who model.Actor, query Query, tests edgeTests) []string {
	t.Helper()
	rows, err := readEdgeRowsBy(ctx, q, who, query, tests)
	if err != nil {
		t.Fatalf("read the edges %s of the %s %s for %s: %v", query.Direction, query.Kind, query.ID, who.ID, err)
	}
	lines := make([]string, len(rows))
	for index, row := range rows {
		block := ""
		if row.atBlock != nil {
			block = *row.atBlock
		}
		lines[index] = fmt.Sprintf("%s %s %s at %q, %s", row.kind, row.otherKind, row.otherID, block, row.createdAt.Format(time.RFC3339Nano))
	}
	return lines
}

func TestTheListAnswersTheRowsThatTheWholePredicateAnswers(t *testing.T) {
	t.Parallel()
	w := newLinkedCountWorld(t)
	queries := w.listedLinks()
	var outsiders []int
	for _, state := range []struct {
		name  string
		enter []string
		role  string
	}{
		{"while a project is private", nil, store.RequestRole},
		{"while every project is public and row security is on", []string{`update projects set visibility = 'public'`}, store.RequestRole},
		{"while no policy judges a row", []string{
			`update people set member_kind = 'full'`, `update row_security_switch set turned_on_at = null, seen_at = null`,
		}, store.OpenRole},
	} {
		for _, statement := range state.enter {
			w.exec(state.name, statement)
		}
		seen := map[string]int{}
		for _, person := range []string{storedCountAuthor, storedCountOutsider, linkedCountRestricted} {
			who, viewer := w.viewer(person)
			// The list's access rule (sourceReadable) leaves out a hidden end by itself, so these reads go without it.
			who.Viewer = model.ServerViewer
			ctx := store.WithViewer(t.Context(), viewer)
			if err := pgx.BeginFunc(ctx, w.request.Pool, func(tx pgx.Tx) error {
				// One plan for each text: the whole predicate takes longer to plan than all its reads here take to run.
				if _, err := tx.Exec(ctx, `set local plan_cache_mode = force_generic_plan`); err != nil {
					return err
				}
				var role string
				if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil {
					return err
				}
				if role != state.role {
					t.Errorf("%s, %s reads as %s, want %s", state.name, person, role, state.role)
				}
				reserved := map[string]int{}
				for _, query := range queries {
					short, whole := listedRows(t, ctx, tx, who, query, edgeTestsAt(ctx)), listedRows(t, ctx, tx, who, query, wholeEnds)
					seen[person] += len(whole)
					if !slices.Equal(short, whole) {
						t.Errorf("%s, the edges %s of the %s %s (whole documents %t) differ for %s:\n  the list:\n    %s\n  with the whole predicate:\n    %s", state.name,
							query.Direction, query.Kind, query.ID, query.WholeDocuments, person, strings.Join(short, "\n    "), strings.Join(whole, "\n    "))
					}
					if !slices.Equal(listedRows(t, ctx, tx, who, query, unaskedEnds), whole) {
						reserved[query.Direction]++
					}
				}
				for _, direction := range []string{"in", "out"} {
					if differ := reserved[direction] > 0; differ != (person != storedCountAuthor) {
						t.Errorf("control, %s: with nothing asked of an end, %d of the lists %s differ for %s", state.name, reserved[direction], direction, person)
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("%s, %s: %v", state.name, person, err)
			}
		}
		t.Logf("%s: %d lists, rows %v", state.name, len(queries), seen)
		if seen[linkedCountRestricted] == 0 {
			t.Errorf("%s, the lists give a limited member no row, so the comparison decides nothing: %v", state.name, seen)
		}
		outsiders = append(outsiders, seen[storedCountOutsider])
	}
	if private, public := outsiders[0], outsiders[1]; private == 0 || private >= public {
		t.Errorf("an outsider reads %d rows while a project is private and %d once it is public, so no row was hidden", private, public)
	}
}

func TestOnlyTheListAtACutAsksForTheEndsOwnRow(t *testing.T) {
	t.Parallel()
	const item = "00000000-0000-4000-8000-000000000001"
	past := asof.WithCut(t.Context(), asof.CutAt(time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC)))
	for _, kind := range []string{graphstore.KindIssue, graphstore.KindArtifact, graphstore.KindAsk, graphstore.KindComment, graphstore.KindMessage} {
		for _, direction := range []string{"in", "out"} {
			query := Query{Direction: direction, Kind: kind, ID: item}
			sent := func(read func(pgx.Tx) error) string {
				for _, statement := range explaintest.BatchedBy(t, read) {
					if strings.Contains(statement.SQL, EdgesTag) {
						return statement.SQL
					}
				}
				t.Fatalf("the edges %s of a %s are read by no statement", direction, kind)
				return ""
			}
			list := func(ctx context.Context) string {
				return sent(func(tx pgx.Tx) error {
					_, err := readEdgeRows(ctx, tx, model.ServerReader, query)
					return err
				})
			}
			whole := sent(func(tx pgx.Tx) error {
				_, err := readEdgeRowsBy(t.Context(), tx, model.ServerReader, query, wholeEnds)
				return err
			})
			if list(past) != whole {
				t.Errorf("at a cut, the edges %s of a %s are not held to the whole predicate", direction, kind)
			}
			if now := list(t.Context()); len(now) >= len(whole) {
				t.Errorf("the edges %s of a %s are read by %d characters, want fewer than the %d of the whole predicate", direction, kind, len(now), len(whole))
			}
		}
	}
}
