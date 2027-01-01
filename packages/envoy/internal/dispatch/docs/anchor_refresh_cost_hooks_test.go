//go:build !race && testhooks

package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const (
	writeCostParagraphs = 6000
	writeCostComments   = writeCostParagraphs / 2
)

type writeWork struct{ statements, rows, nodes atomic.Int64 }

type writeWorkKey struct{}

type writeWorkTracer struct{}

func keepsASlowWriteAlive(statement string) bool {
	return strings.Contains(statement, "idle_in_transaction_session_timeout")
}

func (writeWorkTracer) count(ctx context.Context, statements, rows int64) {
	if work, counted := ctx.Value(writeWorkKey{}).(*writeWork); counted {
		work.statements.Add(statements)
		work.rows.Add(rows)
	}
}

func (tracer writeWorkTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !keepsASlowWriteAlive(data.SQL) {
		tracer.count(ctx, 1, 0)
	}
	return ctx
}

func (tracer writeWorkTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	tracer.count(ctx, 0, data.CommandTag.RowsAffected())
}

func (tracer writeWorkTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	tracer.count(ctx, int64(data.Batch.Len()), 0)
	return ctx
}

func (tracer writeWorkTracer) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	tracer.count(ctx, 0, data.CommandTag.RowsAffected())
}

func (writeWorkTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

//nolint:paralleltest // The count is of the whole process's work.
func TestAWriteBesideThousandsOfAnchoredCommentsReadsEachOnceAndSendsNoStatementForOne(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	service := newTestServiceOn(t, &store.Store{Pool: storetest.Traced(t, database.Pool, writeWorkTracer{}, nil)})
	service.settle = time.Hour
	plain := createDocument(t, service.store, "# First")
	anchored := createDocument(t, service.store, "# First")
	alice := model.Actor{Kind: "user", ID: "alice"}

	var text strings.Builder
	for index := range writeCostParagraphs - 1 {
		fmt.Fprintf(&text, "Paragraph %d of the document.\n\n", index)
	}
	text.WriteString("Last words 0.\n")
	for _, document := range []string{plain, anchored} {
		seedServiceText(t, service, document, text.String())
	}

	ids := make([]string, 0, writeCostComments)
	anchors := make([]string, 0, writeCostComments)
	editLiveTree(t, service, anchored, func(tree *pmdoc.Node) *pmdoc.Node {
		if len(tree.Children) != writeCostParagraphs {
			t.Fatalf("the seeded document holds %d top-level blocks, want its %d paragraphs", len(tree.Children), writeCostParagraphs)
		}
		for index := 0; index < writeCostParagraphs-1; index += 2 {
			paragraph := tree.Children[index]
			run := paragraph.Children[0]
			id := fmt.Sprintf("00000000-0000-4000-8000-%012d", index+1)
			run.Marks = []pmdoc.Mark{{Type: string(MarkComment), Attrs: testRecordMarkAttrs(id, "user:alice")}}
			block := paragraph.ID()
			if block == "" {
				t.Fatalf("the seeded paragraph %q carries no block id", run.Text)
			}
			anchor, err := json.Marshal(model.Anchor{ArtifactID: anchored, MarkID: id, Version: 1, Quote: run.Text, BlockID: &block})
			if err != nil {
				t.Fatalf("encode the anchor of %q: %v", run.Text, err)
			}
			ids = append(ids, id)
			anchors = append(anchors, string(anchor))
		}
		return tree
	})
	if _, err := service.store.Pool.Exec(ctx, `
		insert into comments (id, issue_key, author, body, anchor)
		select seeded.id, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored comment', seeded.anchor::jsonb
		from unnest($1::uuid[], $2::text[]) as seeded(id, anchor)
	`, ids, anchors); err != nil {
		t.Fatalf("insert the anchored comments: %v", err)
	}
	for _, document := range []string{plain, anchored} {
		settleCurrentGeneration(t, service, document)
	}
	placed := func() int {
		t.Helper()
		var count int
		if err := service.store.Pool.QueryRow(ctx, `
			select count(*) from comments
			where anchor->>'artifact_id' = $1 and not coalesce((anchor->>'orphaned')::boolean, false)
				and nullif(anchor->>'block_id', '') is not null
		`, anchored).Scan(&count); err != nil {
			t.Fatalf("count the placed comments: %v", err)
		}
		return count
	}
	if count := placed(); count != writeCostComments {
		t.Fatalf("%d of the %d anchored comments read their mark found on its paragraph before the writes", count, writeCostComments)
	}

	write := func(document string, round int) *writeWork {
		t.Helper()
		work := &writeWork{}
		stop := pmdoc.CountTreeWorkForTest(func(nodes int) { work.nodes.Add(int64(nodes)) })
		defer stop()
		if err := joinedWriteContext(context.WithValue(ctx, writeWorkKey{}, work), service, func(ctx context.Context) error {
			_, err := service.ApplyOps(ctx, document, []model.EditOp{{
				Op: "replace", Find: fmt.Sprintf("Last words %d.", round), With: fmt.Sprintf("Last words %d.", round+1),
			}}, alice, nil)
			return err
		}); err != nil {
			t.Fatalf("change the last paragraph of %s in round %d: %v", document, round, err)
		}
		return work
	}
	var beside, none *writeWork
	for round := range 2 {
		none, beside = write(plain, round), write(anchored, round)
	}
	const nodes = 1 + 2*writeCostParagraphs
	statements := beside.statements.Load() - none.statements.Load()
	rows := beside.rows.Load() - none.rows.Load()
	walks := float64(beside.nodes.Load()-none.nodes.Load()) / nodes
	t.Logf("a write changing one paragraph of %d sends %d statements, which read or change %d rows, and reaches %d nodes; beside %d anchored comments it sends %d more statements, for %d more rows, and reaches the document's %d nodes %.2f times more",
		writeCostParagraphs, none.statements.Load(), none.rows.Load(), none.nodes.Load(), writeCostComments, statements, rows, nodes, walks)
	if none.statements.Load() == 0 || none.nodes.Load() == 0 {
		t.Fatalf("the write sent %d statements and reached %d nodes, want both counted", none.statements.Load(), none.nodes.Load())
	}
	if read := beside.rows.Load(); read < writeCostComments {
		t.Errorf("the statements of the write read %d rows beside %d anchored comments, want each comment counted", read, writeCostComments)
	}
	if statements > 0 {
		t.Errorf("the write sends %d more statements beside %d anchored comments than beside none, want none more", statements, writeCostComments)
	}
	if rows > writeCostComments {
		t.Errorf("the statements of the write read or change %d more rows beside %d anchored comments than beside none, want at most one for each comment", rows, writeCostComments)
	}
	if walks > 4 {
		t.Errorf("the write reaches the document's %d nodes %.2f times more beside %d anchored comments than beside none, want at most 4 times", nodes, walks, writeCostComments)
	}
	if count := placed(); count != writeCostComments {
		t.Errorf("%d of the %d anchored comments read their mark found on its paragraph after the writes, want every one", count, writeCostComments)
	}
}
