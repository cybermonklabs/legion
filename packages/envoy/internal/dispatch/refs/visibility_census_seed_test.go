package refs_test

import (
	"context"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func init() { refs.SeedStoreThroughItsWriters = seedStoreThroughItsWriters }

func seedStoreThroughItsWriters(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('CENSUS', 'Census project', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank, route)
		 values ('CENSUS-1', 'CENSUS', 1, 'Census issue', '{"kind":"user","id":"alice"}', 'U', 'role:census-role')`,
		`insert into comments (issue_key, author, body)
		 values ('CENSUS-1', '{"kind":"user","id":"alice"}', 'A person''s remark.')`,
		`insert into comments (issue_key, author, body)
		 values ('CENSUS-1', '{"kind":"session","id":"census-session"}', 'A session''s remark.')`,
		`insert into comments (id, issue_key, author, body, moved)
		 values ('ce050000-1e45-4000-8000-000000000006', 'CENSUS-1', '{"kind":"user","id":"alice"}', 'A person''s old message.', true)`,
		`insert into refs (from_kind, from_id, to_kind, to_id)
		 select 'comment', c.id::text, old.kind, old.id
		   from comments c, (values ('message', 'ce050000-1e45-4000-8000-000000000006'), ('message_block', 'message/ce050000-1e45-4000-8000-000000000006#b1')) old (kind, id)
		  where c.body = 'A person''s remark.'`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the rows that address people, agents and an old message: %v", err)
		}
	}
	if _, err := graphcensus.Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("state the store from those rows through its backfill: %v", err)
	}
	seedReasoning(t, ctx, database)
	seedRun(t, ctx, database)
	seedConversation(t, ctx, database)
}

func seedConversation(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	const (
		requirement = "ce050000-1e45-4000-8000-000000000006"
		check       = "ce050000-1e45-4000-8000-000000000007"
		alice       = `{"kind":"user","id":"alice"}`
	)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, node := range []struct{ kind, id string }{{graphstore.KindRequirement, requirement}, {graphstore.KindCheck, check}} {
			if _, err := tx.Exec(ctx, `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
				values ($1, $2, $1, 'project', 'proposed', '{}'::jsonb, now(), $3::jsonb, 0, 'CENSUS')`, node.kind, node.id, alice); err != nil {
				return err
			}
			for _, tuple := range [][3]string{
				{graphstore.TupleOfIssue, graphstore.KindIssue, "CENSUS-1"},
				{graphstore.AttributeText, graphstore.KindValue, "The census " + node.kind + "."},
			} {
				if _, err := tx.Exec(ctx, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
					values ($1, $2, $3, $4, $5, now(), $6::jsonb, 0, true)`, node.kind, node.id, tuple[0], tuple[1], tuple[2], alice); err != nil {
					return err
				}
			}
		}
		_, err := tx.Exec(ctx, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, $3, $4, $5, now(), $6::jsonb, 0, true)`, graphstore.KindCheck, check, graphstore.TupleServes, graphstore.KindRequirement, requirement, alice)
		return err
	}); err != nil {
		t.Fatalf("store a requirement and a check of a conversation tree: %v", err)
	}
}

func seedRun(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		var id string
		if err := tx.QueryRow(ctx, `
			insert into going_requests (author, project, words, ends_at)
			values ('{"kind":"user","id":"alice"}', 'CENSUS', 'What did the census ask?', now() + interval '30 seconds')
			returning id::text
		`).Scan(&id); err != nil {
			return err
		}
		written, err := graphstore.WriteRun(ctx, tx, id)
		if err == nil && !written.Held {
			err = fmt.Errorf("the record holds no run %s", id)
		}
		return err
	}); err != nil {
		t.Fatalf("record a run of the command bar with its node: %v", err)
	}
}

func seedReasoning(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	const (
		lens       = "ce050000-1e45-4000-8000-000000000001"
		risk       = "ce050000-1e45-4000-8000-000000000002"
		constraint = "ce050000-1e45-4000-8000-000000000003"
		resultLens = "ce050000-1e45-4000-8000-000000000004"
		result     = "ce050000-1e45-4000-8000-000000000005"
		issue      = "CENSUS-1"
	)
	finding := graphstore.KindLens + "/" + lens + "#census-finding"
	at := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	alice := model.Actor{Kind: "user", ID: "alice"}
	node := func(kind, id string) graphstore.Node {
		return graphstore.Node{
			Type: graphseedtest.Type(kind, kind), ID: id, Visibility: graphstore.VisibilityProject, State: graphstore.StateLive,
			Project: "CENSUS", MadeAt: at, MadeBy: alice, SourceEvent: graphstore.NoEvent,
		}
	}
	tuple := func(fromKind, fromID, kind, toKind, toID string) graphstore.Tuple {
		return graphseedtest.Named(kind, graphstore.Tuple{
			FromKind: fromKind, FromID: fromID, ToKind: toKind, ToID: toID,
			At: at, Who: alice, SourceEvent: graphstore.NoEvent, Asserted: true,
		})
	}
	nodes := []graphstore.Node{
		node(graphstore.KindConstraint, constraint),
		node(graphstore.KindLens, lens),
		node(graphstore.KindLens, resultLens),
		node(graphstore.KindRisk, risk),
		node(refs.BlockNodeKind, finding),
	}
	nodes[0].Attributes = graphstore.ConstraintAttributes{Standard: "The census standard."}
	nodes[3].Attributes = graphstore.RiskAttributes{Heading: "The census risk."}
	tuples := []graphstore.Tuple{
		tuple(graphstore.KindLens, lens, graphstore.TuplePartOf, graphstore.KindIssue, issue),
		tuple(graphstore.KindLens, lens, graphstore.TupleHasKind, graphstore.KindLensKind, graphstore.LensKindPreMortem),
		tuple(refs.BlockNodeKind, finding, graphstore.TuplePartOf, graphstore.KindLens, lens),
		tuple(refs.BlockNodeKind, finding, graphstore.AttributeText, graphstore.KindValue, "The census finding."),
		tuple(graphstore.KindRisk, risk, graphstore.TuplePartOf, graphstore.KindLens, lens),
		tuple(graphstore.KindConstraint, constraint, graphstore.TuplePartOf, graphstore.KindIssue, issue),
		tuple(graphstore.KindLens, resultLens, graphstore.TuplePartOf, refs.ResultNodeKind, result),
		tuple(graphstore.KindLens, resultLens, graphstore.TupleHasKind, graphstore.KindLensKind, "botec"),
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, nodes, tuples)
	}); err != nil {
		t.Fatalf("write a lens, its finding, its risk and a constraint through the store's writer: %v", err)
	}
}
