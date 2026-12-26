package conversationnodes

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func TestConversationWritesLockTheIssueBeforeTheCompleteGraphPlan(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	const issue, project = "AUTH-1", "AUTH"
	actor := model.Actor{Kind: "user", ID: "alice", Credential: &model.Credential{Scopes: []string{model.ScopePerson, model.ScopeApprove}}}
	first, second := uuid.NewString(), uuid.NewString()
	seedConversationLockAsks(t, database, issue, project, actor, first, second)

	trace := new(lockstep.PlanTrace)
	traced := storetest.SingleConnection(t, storetest.TracedStore(t, database, trace))
	write := func(site string, operation Operation, source string) WrittenNode {
		t.Helper()
		trace.Begin()
		tx, err := traced.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		written, err := Apply(ctx, tx, actor, issue, []Operation{operation})
		if err != nil {
			t.Fatalf("%s: %v", site, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if len(written.Nodes) != 1 {
			t.Fatalf("%s wrote %d nodes, want one", site, len(written.Nodes))
		}
		node := written.Nodes[0]
		key := keyOf(node.Address)
		lockstep.RequireTransactionPlan(t, database, trace, site,
			store.GraphNode{Kind: key.Kind, ID: key.ID}, store.GraphNode{Kind: graphstore.KindAsk, ID: source})
		ownerLock, graphOpen := -1, -1
		for index, statement := range trace.Statements() {
			if statement.SQL == store.OwnerLockStatement && len(statement.Args) == 2 {
				keys, ok := statement.Args[1].([]string)
				if ok && slices.Equal(keys, []string{store.IssueOwner(issue).LockKey()}) {
					ownerLock = index
				}
			}
			if strings.Contains(statement.SQL, "public.graph_tx_open(") {
				graphOpen = index
			}
		}
		if ownerLock < 0 || graphOpen < 0 || ownerLock >= graphOpen {
			t.Fatalf("%s: expected issue owner lock before graph open, found %d and %d", site, ownerLock, graphOpen)
		}
		return node
	}

	words := "Keep ten rows visible"
	created := write("create", Operation{Op: "create", Kind: graphstore.KindRequirement, Under: "dispatch://ask/" + first, Text: &words}, first)
	moved := write("update", Operation{Op: "move", Node: created.Address, Under: "dispatch://ask/" + second, Revision: &created.Revision}, second)
	if moved.Address != created.Address || moved.Revision == "" || moved.Revision == created.Revision {
		t.Fatalf("move lost the node identity or kept the revision: create %+v, move %+v", created, moved)
	}
}

//nolint:paralleltest // The role-default lock test's surrounding statements run under a short wall-clock bound.
func TestSelectedAnswerLockWaitsPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	const issue, project = "WAIT-1", "WAIT"
	ask := uuid.NewString()
	actor := model.Actor{Kind: "user", ID: "alice"}
	seedConversationLockAsks(t, database, issue, project, actor, ask)

	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{{
		Name: "a selected answer waits for its editor",
		Hold: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update asks set answer=answer where id=$1`, ask)
			return err
		},
		Wait: func(ctx context.Context, tx pgx.Tx) error {
			return lockSelectedAnswers(ctx, tx, model.Viewer{All: true}, issue, project, []prepared{{
				Operation: Operation{Selection: &Selection{Quote: "Ten rows"}},
				node:      graphstore.NodeKey{Kind: graphstore.KindRequirement},
				parent:    graphstore.NodeKey{Kind: graphstore.KindAsk, ID: ask},
			}})
		},
	}})
}

func seedConversationLockAsks(t *testing.T, database *store.Store, issue, project string, actor model.Actor, ids ...string) {
	t.Helper()
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, 'Authoring fixture', 'alice')`, project); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, 1, 'Keep the authoring plan', '{"kind":"user","id":"alice"}', 'n')`, issue, project); err != nil {
		t.Fatal(err)
	}
	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Rollback(ctx)
	for _, id := range ids {
		if _, err := seed.Exec(ctx, `insert into asks(id, issue_key, author, question, state, answer)
			values ($1, $2, '{"kind":"session","id":"source-agent"}', 'What stays visible?', 'answered',
			jsonb_build_object('user','alice','text','Ten rows stay visible','at',clock_timestamp()))`, id, issue); err != nil {
			t.Fatal(err)
		}
		if err := graphstore.Write(ctx, seed, []graphstore.Node{{
			Kind: graphstore.KindAsk, ID: id, Supertag: graphstore.KindAsk, Visibility: graphstore.VisibilityProject,
			State: graphstore.StateLive, Project: project, MadeAt: time.Now().UTC(), MadeBy: actor.Recorded(),
		}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}
