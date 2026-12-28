package graphstore

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const (
	planBatchNodes = 500
	planBatchRoles = 200
)

func TestTheNodeWritesAppendProbesEachNodeOfItsBatchOnce(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	for _, table := range []string{"graph_nodes", "graph_tuples"} {
		if _, err := pool.Exec(ctx, `alter table `+table+` set (autovacuum_enabled = false)`); err != nil {
			t.Fatalf("turn autovacuum off on %s: %v", table, err)
		}
	}
	analyzeNearEmpty(t, ctx, pool)
	keys := explaintest.NewIndexKeys(pool)

	at := time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)
	who := model.Actor{Kind: "user", ID: "alice"}
	const document, cause = "PLAN-1/spec", int64(9700001)
	nodes := make([]Node, planBatchNodes)
	memberships := make([]Tuple, planBatchNodes)
	for index := range nodes {
		id := fmt.Sprintf("%s#b%05d", document, index)
		nodes[index] = Node{
			Kind: "block", ID: id, Supertag: "block",
			Visibility: VisibilityProject, State: StateLive,
			MadeAt: at, MadeBy: who, SourceEvent: NoEvent, Restates: true,
		}
		memberships[index] = Tuple{
			FromKind: "block", FromID: id, Kind: "in_document", ToKind: "artifact", ToID: document,
			At: at, Who: who, SourceEvent: NoEvent, Asserted: true,
		}
	}
	held := PlanUncaused(nodes, memberships)
	inHand := make([]Node, len(nodes))
	inHandTuples := make([]Tuple, len(memberships))
	for index := range nodes {
		inHand[index], inHandTuples[index] = nodes[index], memberships[index]
		inHand[index].SourceEvent, inHandTuples[index].SourceEvent = cause, cause
	}

	for _, writer := range []struct {
		name     string
		write    func(*store.WriteBatch) error
		controls []appendControl
	}{
		{
			name: "a write held for its cause, as the block index writes a version",
			write: func(b *store.WriteBatch) error {
				QueueNodes(b, held)
				QueueCaused(b, held, cause)
				return nil
			},
			controls: []appendControl{markedBefore},
		},
		{
			name: "a write with its cause in hand, as the backfill and the seed write",
			write: func(b *store.WriteBatch) error {
				QueueWrite(b, inHand, inHandTuples)
				return nil
			},
			controls: []appendControl{markedBefore, settledBefore},
		},
	} {
		t.Run(writer.name, func(t *testing.T) {
			queued := slices.DeleteFunc(queuedBy(t, writer.write), boundsTheAppend)
			if len(queued) != 4 {
				t.Fatalf("the writer queued %d statements besides the append's bound, want the supertag check, the node write's two and the append", len(queued))
			}
			nodeWrite, appended := queued[:3], queued[3]
			for _, mode := range explaintest.PlanCacheModes {
				plan := explaintest.ExplainAfter(t, ctx, pool, nodeWrite, appended, mode, "json")
				forbidden, _ := explaintest.UnprobedReads(t, keys, plan, storeKeys)
				if len(forbidden) != 0 {
					t.Errorf("the append under %s reads its batch or store outside the index probes: %v", mode, forbidden)
				}
				var reads float64
				for _, node := range explaintest.Nodes(t, plan) {
					if node.Relation == "graph_nodes" && node.Alias != "graph_nodes" {
						reads += node.Loops
					}
				}
				if reads != float64(len(nodes)) {
					t.Errorf("the append under %s read the previous cause %.0f times for %d nodes, want one read per node excluding the update target",
						mode, reads, len(nodes))
				}
			}
			mark := explaintest.Parameter(t, appended.SQL, appendMark)
			sentinel := explaintest.Parameter(t, appended.SQL, appendSentinel)
			for _, control := range writer.controls {
				part := control(mark, sentinel)
				explaintest.RequireTheCheckFails(t, ctx, pool, keys, storeKeys, "the append with "+part.Name+" as it stood",
					[]string{"force_custom_plan"}, nodeWrite,
					explaintest.Statement{SQL: explaintest.Spliced(t, appended.SQL, part), Args: appended.Args})
			}
		})
	}
}

func TestTheClaimArmsProbeEachClaimOfTheirBatchOnce(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	analyzeNearEmpty(t, ctx, pool)
	keys := explaintest.NewIndexKeys(pool)

	at := time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)
	who := model.Actor{Kind: "system", ID: "dispatch-outbox"}
	const before, cause = int64(9800001), int64(9800002)
	logged := make([]Tuple, 0, planBatchRoles)
	claims := make([]Claim, 0, 2*planBatchRoles)
	for index := range planBatchRoles {
		role := fmt.Sprintf("plan-role-%04d", index)
		logged = append(logged, Tuple{
			FromKind: KindRole, FromID: role, Kind: TupleHeldBy, ToKind: KindSession, ToID: "plan-session-before",
			At: at, Who: who, SourceEvent: before, Asserted: true,
		})
		claims = append(claims,
			Claim{
				FromKind: KindPage, FromID: RolePageID(role), Kind: TuplePartOf, ToKind: KindRole, ToID: role,
				At: at, Who: who, SourceEvent: cause,
			},
			Claim{
				FromKind: KindRole, FromID: role, Kind: TupleHeldBy, ToKind: KindSession, ToID: "plan-session-now",
				At: at, Who: who, SourceEvent: cause,
			})
	}
	prior := queuedBy(t, func(b *store.WriteBatch) error {
		QueueWrite(b, nil, logged)
		return nil
	})
	const first = 1
	arms, params, err := WriteArms(first, nil, nil, claims)
	if err != nil {
		t.Fatalf("build the claim arms: %v", err)
	}
	claimArms := explaintest.Statement{SQL: "with " + arms + "\nselect 1", Args: params}
	explaintest.RequireEachRowProbedOnce(t, ctx, pool, keys, storeKeys, "the claim arms", prior, claimArms)
	explaintest.RequireTheCheckFails(t, ctx, pool, keys, storeKeys, "the claim arms as they stood",
		explaintest.PlanCacheModes, prior, explaintest.Statement{SQL: "with " + claimArmsBefore(first) + "\nselect 1", Args: params})
}

func TestSmallCausedAppendsReuseTheirPlan(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select 'person', 'plan-seed-' || i, 'person', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0
		from generate_series(1, 2500) i
	`); err != nil {
		t.Fatalf("seed graph nodes: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze graph_nodes`); err != nil {
		t.Fatalf("analyze graph nodes: %v", err)
	}
	at := time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)
	who := model.Actor{Kind: "user", ID: "alice"}
	const executions = 12
	runInOneTransaction(t, database, "reuse the plan for a two-node append", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local plan_cache_mode = auto`); err != nil {
			return err
		}
		for i := range executions {
			nodes := make([]Node, 2)
			for index := range nodes {
				nodes[index] = PersonNode(fmt.Sprintf("plan-reuse-%d-%d", i, index), who, at, NoEvent)
			}
			write := PlanUncaused(nodes, nil)
			if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
				QueueNodes(batch, write)
				QueueCaused(batch, write, 9700001+int64(i))
				return nil
			}); err != nil {
				return err
			}
		}
		var generic, custom int64
		if err := tx.QueryRow(ctx, `
			select coalesce(sum(generic_plans), 0)::bigint, coalesce(sum(custom_plans), 0)::bigint
			from pg_prepared_statements
			where statement ~ '^[[:space:]]*with written as' and strpos(statement, 'insert into graph_tuples') > 0
		`).Scan(&generic, &custom); err != nil {
			return err
		}
		if generic+custom != executions || generic <= custom {
			return fmt.Errorf("the append used %d generic and %d custom plans across %d writes, want most writes to reuse the generic plan", generic, custom, executions)
		}
		t.Logf("the append used %d generic and %d custom plans", generic, custom)
		return nil
	})
}

func analyzeNearEmpty(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze graph_nodes, graph_tuples`); err != nil {
		t.Fatalf("analyze the store's tables: %v", err)
	}
}

var storeKeys = map[string]string{"graph_nodes": "graph_nodes_pkey", "graph_tuples": explaintest.AnyIndex}

func queuedBy(t *testing.T, write func(*store.WriteBatch) error) []explaintest.Statement {
	t.Helper()
	return explaintest.BatchedBy(t, func(tx pgx.Tx) error { return store.RunWrite(context.Background(), tx, write) })
}

type appendControl func(mark, sentinel string) explaintest.Part

var (
	appendMark = regexp.MustCompile(strings.Replace(regexp.QuoteMeta(markedBy("held", "PARAMETER")),
		"PARAMETER", `(\$[0-9]+)`, 1))
	appendSentinel = regexp.MustCompile(`(\$[0-9]+)::boolean and held\.source_event = `)
)

func markedBefore(mark, _ string) explaintest.Part {
	return explaintest.Part{Name: "the read of the marks", Opens: "marked as (", Closes: "based as (", Text: `marked as (
			select written.*, ` + markAttributes("held") + ` & ~written.skip as attributes
			from written join graph_nodes held on held.kind = written.kind and held.id = written.id
			where ` + markedBy("held", mark) + `
		),
		`}
}

func settledBefore(mark, sentinel string) explaintest.Part {
	return explaintest.Part{Name: "the move", Opens: "settled as (", Closes: "insert into graph_tuples", Text: `settled as (
			update graph_nodes set source_event = ` + causeOf("written.cause") + `
			from written
			where graph_nodes.kind = written.kind and graph_nodes.id = written.id
			  and (` + markedBy("graph_nodes", mark) + `
			       or ` + sentinel + `::boolean and graph_nodes.source_event = ` + strconv.FormatInt(NoEvent, 10) + `
			          and written.cause <> ` + strconv.FormatInt(NoEvent, 10) + `)
		)
		`}
}

func claimArmsBefore(first int) string {
	return `graph_claims as (
	select claim.from_kind, claim.from_id, claim.kind, claim.to_kind, claim.to_id, claim.at, claim.who,
	       ` + causeOf("claim.source_event") + ` as source_event, claim.position
	from unnest(` + claimArrays(first) + `)
		with ordinality as claim(from_kind, from_id, kind, to_kind, to_id, at, who, source_event, position)
),
graph_claims_held as (
	select claim.position, held.to_kind, held.to_id
	from graph_claims claim
	join lateral (
		` + CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.asserted`,
		`t.from_kind = claim.from_kind and t.from_id = claim.from_id
			and t.kind = claim.kind and t.to_kind <> '`+KindValue+`'`) + `
	) held on held.asserted
),
graph_claims_stated (` + tupleWriteColumns + `, position, step) as (
	select claim.from_kind, claim.from_id, claim.kind, held.to_kind, held.to_id, claim.at, claim.who,
	       claim.source_event, null::bigint, false, claim.position, 0
	from graph_claims claim
	join graph_claims_held held on held.position = claim.position
	where (held.to_kind, held.to_id) <> (claim.to_kind, claim.to_id)
	union all
	select claim.from_kind, claim.from_id, claim.kind, claim.to_kind, claim.to_id, claim.at, claim.who,
	       claim.source_event, null::bigint, true, claim.position, 1
	from graph_claims claim
	where claim.to_id <> '' and not exists (
		select 1 from graph_claims_held held
		where held.position = claim.position
			and held.to_kind = claim.to_kind and held.to_id = claim.to_id
	)
),
graph_claims_written as (
	insert into graph_tuples (` + tupleWriteColumns + `)
	select ` + tupleWriteColumns + ` from graph_claims_stated stated
	where not exists (
		select 1 from graph_claims_stated restated
		join graph_tuples once
			on once.from_kind = restated.from_kind and once.from_id = restated.from_id
			and once.kind = restated.kind and once.to_kind = restated.to_kind and once.to_id = restated.to_id
			and once.source_event = restated.source_event and once.asserted = restated.asserted
			and once.to_kind <> '` + KindValue + `' and once.source_event <> 0
		where restated.position = stated.position
	)
	order by position, step` + relationRepeatKey + `
)`
}
