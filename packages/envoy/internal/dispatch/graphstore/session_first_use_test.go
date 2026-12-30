package graphstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const firstUseProject = "SECRET"

var deliveryWriter = model.Actor{Kind: "system", ID: "dispatch-outbox"}

func TestASessionsFirstUseReachesTheGraphRowsThatNameIt(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	fixture := newLockOrderFixture(t)
	database := fixture.database
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, visibility) values ($1, 'Secret', 'alice', 'private')
	`, firstUseProject); err != nil {
		t.Fatalf("create the private project: %v", err)
	}
	const commented = int64(9400200)
	comment, _ := CommentFacts(nil, fixture.comment, model.Actor{Kind: "user", ID: "alice"}, peopleLockAt, commented, "", "", lockOrderProj, nil)
	writeNode(t, ctx, database, comment)

	for index, order := range []struct {
		name                            string
		useFirst, overlaps, withoutNode bool
	}{
		{name: "the delivery is open when the first use starts", overlaps: true},
		{name: "the first use is open when the delivery starts", useFirst: true, overlaps: true},
		{name: "the delivery commits before the first use"},
		{name: "the delivery commits without a session node before the first use", withoutNode: true},
		{name: "the first use commits before the delivery", useFirst: true},
	} {
		t.Run(order.name, func(t *testing.T) {
			session := fmt.Sprintf("first-use-%d", index)
			event := commented + 1 + int64(index)
			first := namedWrite{what: "the delivery", write: func(ctx context.Context, tx pgx.Tx) error {
				var nodes []Node
				if !order.withoutNode {
					nodes = []Node{SessionNode(session, deliveryWriter, peopleLockAt, event)}
				}
				return Write(ctx, tx, nodes, []Tuple{deliveryTo(comment, session, event)})
			}}
			second := namedWrite{what: "the first use", write: func(ctx context.Context, tx pgx.Tx) error {
				return recordBrokerUse(ctx, tx, session)
			}}
			if order.useFirst {
				first, second = second, first
			}
			if order.overlaps {
				commitWhileOpen(t, ctx, database, first, second)
			} else {
				runPeopleWrite(t, ctx, database, first.what, first.write)
				runPeopleWrite(t, ctx, database, second.what, second.write)
			}

			want := protectionKeys{
				Session: firstUseProject, Home: firstUseProject, HomeOwner: "null",
				Source: lockOrderProj, SourceOwner: "null",
				Targets: "{" + firstUseProject + "}", TargetOwnerRequired: "false",
			}
			if order.withoutNode {
				want.Home = "no node"
			}
			if got := readProtection(t, ctx, database, session); got != want {
				t.Errorf("after both commits the session's rows hold %+v, want %+v", got, want)
			}
		})
	}

	t.Run("deliveries that name two unused sessions in opposite orders both commit", func(t *testing.T) {
		sessions := [2]string{"unused-left", "unused-right"}
		// These deliveries write no session node: two transactions that insert the same two nodes
		// in opposite orders deadlock on graph_nodes' primary key, whatever a first use locks.
		name := func(tx pgx.Tx, delivery, session int) error {
			return Write(ctx, tx, nil, []Tuple{deliveryTo(comment, sessions[session], commented+100+int64(delivery))})
		}
		var open [2]pgx.Tx
		for delivery := range open {
			open[delivery], _ = beginHolder(t, ctx, database)
			if err := name(open[delivery], delivery, delivery); err != nil {
				t.Fatalf("delivery %d names its first session: %v", delivery, err)
			}
		}
		var done [2]chan error
		for delivery, tx := range open {
			done[delivery] = make(chan error, 1)
			go func(answer chan<- error) {
				err := name(tx, delivery, 1-delivery)
				if err == nil {
					err = tx.Commit(ctx)
				}
				answer <- err
			}(done[delivery])
		}
		var answers [2]error
		for delivery := range done {
			answers[delivery] = testwait.Receive(t, fmt.Sprintf("delivery %d to name its second session and commit", delivery), done[delivery])
		}
		if err := errors.Join(answers[:]...); err != nil {
			t.Fatalf("each delivery held its first session when it named the other's: %v%s", err, deadlockNote(err))
		}

		rows, err := database.Pool.Query(ctx, `
			select to_id || ' from ' || coalesce(project_key, 'null') || ' owned by ' || coalesce(owner, 'null')
			from graph_tuples where kind = $1 and to_id = any($2) order by to_id, source_event
		`, TupleDeliveredTo, sessions[:])
		if err != nil {
			t.Fatalf("read the deliveries' sources: %v", err)
		}
		sources, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the deliveries' sources: %v", err)
		}
		if want := []string{
			"unused-left from GRAPH owned by null", "unused-left from GRAPH owned by null",
			"unused-right from GRAPH owned by null", "unused-right from GRAPH owned by null",
		}; !slices.Equal(sources, want) {
			t.Errorf("the deliveries hold the sources %q, want %q", sources, want)
		}
	})
	storetest.RequireNoMarkedCause(t, database, "every delivery the first-use test committed")
}

type namedWrite struct {
	what  string
	write func(context.Context, pgx.Tx) error
}

func deliveryTo(comment Node, session string, event int64) Tuple {
	return Tuple{
		FromKind: comment.Kind, FromID: comment.ID, Kind: TupleDeliveredTo, ToKind: KindSession, ToID: session,
		At: peopleLockAt, Who: deliveryWriter, SourceEvent: event, Asserted: true,
	}
}

func recordBrokerUse(ctx context.Context, tx pgx.Tx, session string) error {
	settled, err := store.RecordSessionUse(ctx, tx, store.SessionUse{
		Session: session, Project: firstUseProject, Projects: []string{firstUseProject}, Broker: true,
	})
	if err == nil && !settled {
		return fmt.Errorf("the first use of %s placed it in no project", session)
	}
	return err
}

func commitWhileOpen(t *testing.T, ctx context.Context, database *store.Store, first, second namedWrite) {
	t.Helper()
	open, _ := beginHolder(t, ctx, database)
	if err := first.write(ctx, open); err != nil {
		t.Fatalf("%s: %v", first.what, err)
	}
	_, pid, done := startPeopleWrite(t, ctx, database, second.write)
	answer, answered := storetest.WaitForQueuedBehind(t, open, pid, done)
	if answer != nil {
		t.Fatalf("%s while %s is open: %v%s", second.what, first.what, answer, deadlockNote(answer))
	}
	if err := open.Commit(ctx); err != nil {
		t.Fatalf("commit %s: %v%s", first.what, err, deadlockNote(err))
	}
	if !answered {
		requireCommitted(t, done, second.what)
	}
}

type protectionKeys struct {
	Session, Home, HomeOwner, Source, SourceOwner, Targets, TargetOwnerRequired string
}

func readProtection(t *testing.T, ctx context.Context, database *store.Store, session string) protectionKeys {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select coalesce(used.project_key, 'null'),
		       case when node.id is null then 'no node' else coalesce(node.subject_project, 'null') end,
		       coalesce(node.owner, 'null'),
		       coalesce(delivery.project_key, 'null'), coalesce(delivery.owner, 'null'),
		       coalesce(delivery.target_project_keys::text, 'null'), coalesce(delivery.target_owner_required::text, 'null')
		from agent_sessions used
		join graph_tuples delivery on delivery.kind = $2 and delivery.to_kind = $3 and delivery.to_id = used.id
		left join graph_nodes node on node.kind = $3 and node.id = used.id
		where used.id = $1
	`, session, TupleDeliveredTo, KindSession)
	if err != nil {
		t.Fatalf("read the rows that name %s: %v", session, err)
	}
	keys, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[protectionKeys])
	if err != nil {
		t.Fatalf("read the rows that name %s: %v", session, err)
	}
	return keys
}
