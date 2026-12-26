package lockstep

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// PlanTrace observes one real writer's connection. The batch recorder keeps the
// opening arrays; the query hook also detects graph row locks before the open.
// Begin starts an observation after fixture writes have finished.
type PlanTrace struct {
	explaintest.BatchRecorder
	mu     sync.Mutex
	opened bool
	early  []string
}

func (p *PlanTrace) Begin() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.BatchRecorder.Reset()
	p.opened = false
	p.early = nil
}

// The regexp distinguishes writes and row locks from unlocked planning reads.
// Its alternatives are not executable SQL literals for the source writer census.
var graphRowLock = regexp.MustCompile(`(?is)\b(?:insert\s+into|update)\s+(?:public\s*\.\s*)?graph_(?:nodes|tuples)\b|\bgraph_(?:nodes|node_heads|document_gates)\b.*\bfor\s+(?:(?:no\s+key|key)\s+)?(?:update|share)\b`)

func (p *PlanTrace) observe(sql string) {
	if strings.Contains(sql, "public.graph_tx_open(") {
		p.opened = true
	}
	if !p.opened && graphRowLock.MatchString(sql) {
		p.early = append(p.early, strings.Join(strings.Fields(sql), " "))
	}
}

func (p *PlanTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	p.mu.Lock()
	p.observe(data.SQL)
	p.mu.Unlock()
	return ctx
}

func (p *PlanTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, query := range data.Batch.QueuedQueries {
		p.observe(query.SQL)
	}
	return p.BatchRecorder.TraceBatchStart(ctx, conn, data)
}

// RequireTransactionPlan compares an executed writer's first plan with the
// committed identity, held heads, node rows and tuple from-ends. extra names
// declarations required even when they write no row, such as a run's interaction.
func RequireTransactionPlan(t testing.TB, database *store.Store, trace *PlanTrace, site string, extra ...store.GraphNode) {
	t.Helper()
	if err := transactionPlanError(database, trace, extra...); err != nil {
		t.Fatalf("%s: %v", site, err)
	}
}

func transactionPlanError(database *store.Store, trace *PlanTrace, extra ...store.GraphNode) error {
	trace.mu.Lock()
	early := slices.Clone(trace.early)
	statements := trace.Statements()
	trace.mu.Unlock()
	if len(early) != 0 {
		return fmt.Errorf("graph row lock before the transaction plan: %s", early[0])
	}
	var declared []store.GraphNode
	opens := 0
	for _, statement := range statements {
		switch {
		case strings.Contains(statement.SQL, "public.graph_tx_open("):
			opens++
			if len(statement.Args) != 5 {
				return fmt.Errorf("open has %d arguments, want five", len(statement.Args))
			}
			kinds, kindsOK := statement.Args[3].([]string)
			ids, idsOK := statement.Args[4].([]string)
			if !kindsOK || !idsOK || len(kinds) != len(ids) {
				return fmt.Errorf("open does not carry paired node arrays: %T, %T", statement.Args[3], statement.Args[4])
			}
			documents, documentsOK := statement.Args[1].([]string)
			modes, modesOK := statement.Args[2].([]string)
			if !documentsOK || !modesOK || len(documents) != len(modes) {
				return fmt.Errorf("open does not carry paired document arrays: %v, %v", statement.Args[1], statement.Args[2])
			}
			for index, document := range documents {
				if index > 0 && documents[index-1] >= document {
					return fmt.Errorf("open's documents are not sorted and deduplicated: %v", documents)
				}
				if modes[index] != "shared" && modes[index] != "exclusive" {
					return fmt.Errorf("document %s has invalid gate mode %q", document, modes[index])
				}
			}
			for index, kind := range kinds {
				if index > 0 && (kinds[index-1] > kind || kinds[index-1] == kind && ids[index-1] >= ids[index]) {
					return fmt.Errorf("open's heads are not sorted and deduplicated: %v, %v", kinds, ids)
				}
				declared = append(declared, store.GraphNode{Kind: kind, ID: ids[index]})
			}
		case strings.Contains(statement.SQL, "public.graph_tx_lock_nodes("):
			if len(statement.Args) != 2 {
				return fmt.Errorf("later batch has no paired node arrays: %v", statement.Args)
			}
			kinds, kindsOK := statement.Args[0].([]string)
			ids, idsOK := statement.Args[1].([]string)
			if !kindsOK || !idsOK || len(kinds) != 0 || len(ids) != 0 {
				return fmt.Errorf("later batch adds node heads instead of declaring the complete plan first: %v", statement.Args)
			}
		}
	}
	if opens != 1 || len(declared) == 0 {
		return fmt.Errorf("writer used %d store opens declaring %d nodes; want one nonempty transaction plan", opens, len(declared))
	}
	for _, node := range extra {
		if !slices.Contains(declared, node) {
			return fmt.Errorf("first plan omits required node %s/%s", node.Kind, node.ID)
		}
	}
	ctx := context.Background()
	var identity, xid string
	var protocol int
	var discovery string
	if err := database.Pool.QueryRow(ctx, `
		select t.id::text, t.xid::text, t.protocol, t.discovery
		from graph_transactions t
		join graph_node_heads h on h.locked_xid = t.xid
		where h.kind = $1 and h.id = $2
	`, declared[0].Kind, declared[0].ID).Scan(&identity, &xid, &protocol, &discovery); err != nil {
		return fmt.Errorf("read the store identity of the declared heads: %w", err)
	}
	if identity == "" || protocol != 0 || discovery != "scan" {
		return fmt.Errorf("identity=%q protocol=%d discovery=%q; want an ordinary protocol-0 store transaction", identity, protocol, discovery)
	}
	rows, err := database.Pool.Query(ctx, `
		select kind, id from graph_node_heads where locked_xid = $1::text::xid8
		union
		select kind, id from graph_nodes where xmin::text::bigint = ($1::text::numeric % 4294967296)::bigint
		union
		select from_kind, from_id from graph_tuples where xmin::text::bigint = ($1::text::numeric % 4294967296)::bigint
	`, xid)
	if err != nil {
		return fmt.Errorf("read the transaction's held and written node set: %w", err)
	}
	written, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.GraphNode, error) {
		var node store.GraphNode
		err := row.Scan(&node.Kind, &node.ID)
		return node, err
	})
	if err != nil {
		return err
	}
	for _, node := range written {
		if !slices.Contains(declared, node) {
			return fmt.Errorf("transaction %s writes or locks undeclared node %s/%s", identity, node.Kind, node.ID)
		}
	}
	if len(written) != len(declared) {
		return fmt.Errorf("transaction %s holds or writes %d nodes, but its first plan declares %d", identity, len(written), len(declared))
	}
	var positions int
	if err := database.Pool.QueryRow(ctx, `select count(*) from graph_commit_positions where transaction_id = $1::uuid`, identity).Scan(&positions); err != nil {
		return err
	}
	if positions != 0 {
		return fmt.Errorf("protocol-0 transaction %s published %d positions", identity, positions)
	}
	return nil
}
