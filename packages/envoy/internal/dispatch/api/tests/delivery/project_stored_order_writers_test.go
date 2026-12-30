//go:build testhooks

package delivery_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func limitedToQueue(ctx context.Context, route string, rules ...store.OwnerRule) context.Context {
	return store.WithOwnerRules(store.WithViewer(ctx, store.Viewer{Person: apitest.AccessRestricted, Sees: []string{"QUEUE"}}), route, rules)
}

func (r storedOrderRig) storeStatus(ctx context.Context, pool *store.Pool, actor model.Actor, key, status string, meanwhile ...func()) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		project, _, _ := strings.Cut(key, "-")
		orders, err := core.LockRankOrdersForTest(ctx, tx, project, []string{key})
		if err != nil {
			return err
		}
		for _, act := range meanwhile {
			act()
		}
		if _, err := tx.Exec(ctx, `update issues set status = $2 where key = $1`, key, status); err != nil {
			return err
		}
		return store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
			return core.ServerQueueMovedRankOrdersForTest(r.served.Server, ctx, tx, batch, actor, orders, func(model.Event) {})
		})
	})
}

func storedOrderIsOneForEveryWriter(t *testing.T) {
	t.Parallel()
	type write func(t *testing.T, r storedOrderRig, key string)
	patches := func(login string) write {
		return func(t *testing.T, r storedOrderRig, key string) {
			r.patch(t, login, key, map[string]any{"status": "backlog"})
		}
	}
	system := func(t *testing.T, r storedOrderRig, key string) {
		if err := r.storeStatus(t.Context(), r.Database.Pool, model.Actor{Kind: "system", ID: "dispatch"}, key, "backlog"); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		name, private, beside string
		write                 write
	}{
		{"a full member", "QUEUE", "OPEN", patches(apitest.AccessOwner)},
		{"a full member's state write", "QUEUE", "OPEN", func(t *testing.T, r storedOrderRig, key string) {
			r.setState(t, key, map[string]any{"state": "backlog"})
		}},
		{"a limited member's request", "QUEUE", "OPEN", patches(apitest.AccessRestricted)},
		{"a limited member under row security", "QUEUE", "OPEN", func(t *testing.T, r storedOrderRig, key string) {
			ctx := limitedToQueue(t.Context(), "PATCH /api/v1/issues/{key}", store.OwnerReadsProjectOrderInputs, store.OwnerRecordsProjectOrder)
			if err := r.storeStatus(ctx, storetest.Request(t, r.Database).Pool,
				model.Actor{Kind: "user", ID: apitest.AccessRestricted}, key, "backlog"); err != nil {
				t.Fatal(err)
			}
		}},
		{"Dispatch itself", "QUEUE", "OPEN", system},
		{"a member of both projects, beside a hidden one", "HIDE", "HIDE", patches(apitest.AccessOwner)},
		{"a person who cannot see the hidden project", "HIDE", "HIDE", patches(apitest.AccessFull)},
		{"Dispatch itself, beside a hidden project", "HIDE", "HIDE", system},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			r := newStoredOrderRig(t)
			q := r.issues(t, "QUEUE", "m", "n", "o")
			lifting := r.issues(t, test.beside, "a")[0]
			r.patch(t, apitest.AccessOwner, lifting, map[string]any{"needs_add": []string{q[2]}})
			r.requireStoredOrder(t, "the lift", "QUEUE", 1, q[2], q[0], q[1])
			r.turnPrivate(t, test.private)
			count, first, last := 1, q[2], q[0]
			if test.private != "QUEUE" {
				count, first, last = 2, q[0], q[2]
				r.requireStoredOrder(t, "the switch of the lifting project", "QUEUE", count, q...)
			}
			testserver.SeedMember(t, r.Database, r.Deps, apitest.AccessRestricted, string(model.MemberRestricted), "QUEUE")

			before := r.order(t, "QUEUE", apitest.AccessOwner).Revision
			test.write(t, r, q[1])
			r.requireStoredOrder(t, "the write of "+test.name, "QUEUE", count+1, first, last)
			if after := r.order(t, "QUEUE", apitest.AccessOwner).Revision; after != before+1 {
				t.Errorf("%s moved QUEUE's revision from %d to %d, want one more", test.name, before, after)
			}
		})
	}
}

func storedOrderIsStoredOnceByAStateWriteOfTwoProjects(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n", "o")
	open := r.issues(t, "OPEN", "b", "c")
	r.patch(t, apitest.AccessOwner, q[1], map[string]any{"parent": open[0]})
	r.turnPrivate(t, "QUEUE")
	r.patch(t, apitest.AccessOwner, open[0], map[string]any{"needs_add": []string{q[2]}})
	r.requireStoredOrder(t, "the public lift", "QUEUE", 1, q[2], q[0], q[1])
	announced := len(apitest.RankOrderPublications(t, r.Database, "OPEN"))

	before := r.order(t, "QUEUE", apitest.AccessOwner).Revision
	r.setState(t, open[0], map[string]any{"state": "done", "include_children": true})
	r.requireStoredOrder(t, "the close of an issue with its child", "QUEUE", 2, q[0], q[2])
	r.requireStoredOrder(t, "the close of an issue with its child", "OPEN", announced+1, open[1])
	if after := r.order(t, "QUEUE", apitest.AccessOwner).Revision; after != before+1 {
		t.Errorf("one state write moved QUEUE's revision from %d to %d, want one more", before, after)
	}
}

func storedOrderMovesForAWriterWhoCannotSeeIt(t *testing.T) {
	t.Parallel()
	unseen := func(ctx context.Context) context.Context {
		return store.WithOwnerRules(store.WithViewer(ctx, store.Viewer{Person: apitest.AccessFull, Sees: []string{"OPEN"}, Open: true}),
			"PATCH /api/v1/issues/{key}", []store.OwnerRule{store.OwnerReadsProjectOrderInputs, store.OwnerRecordsProjectOrder})
	}
	for _, writer := range []struct {
		name  string
		write func(t *testing.T, r storedOrderRig, key string)
	}{
		{"by request", func(t *testing.T, r storedOrderRig, key string) {
			read := r.Send(t, http.MethodGet, "/api/v1/issues/"+key, nil, apitest.AccessFull)
			apitest.RequireTaken(t, "read "+key, read, http.StatusOK)
			response := r.Send(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}, apitest.AccessFull)
			apitest.RequireTaken(t, "close "+key, response, http.StatusOK)
			if written := response.Body.String(); strings.Count(written, "QUEUE") > strings.Count(read.Body.String(), "QUEUE") || strings.Contains(written, "rank_order") {
				t.Errorf("the writer's answer says more of the project that they cannot see than a read of the issue: %s", written)
			}
		}},
		{"under row security", func(t *testing.T, r storedOrderRig, key string) {
			if err := r.storeStatus(unseen(t.Context()), storetest.Request(t, r.Database).Pool, model.Actor{Kind: "user", ID: apitest.AccessFull}, key, "done"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			r := newStoredOrderRig(t)
			q := r.issues(t, "QUEUE", "m", "n", "o")
			open := r.issues(t, "OPEN", "b")
			r.turnPrivate(t, "QUEUE")
			r.patch(t, apitest.AccessOwner, open[0], map[string]any{"needs_add": []string{q[2]}})
			r.requireStoredOrder(t, "the public lift", "QUEUE", 1, q[2], q[0], q[1])
			if hidden := r.Send(t, http.MethodGet, "/api/v2/projects/QUEUE/rank-order", nil, apitest.AccessFull); hidden.Code != http.StatusNotFound {
				t.Fatalf("the writer reads QUEUE's order: %d %s", hidden.Code, hidden.Body.String())
			}

			before, head := r.order(t, "QUEUE", apitest.AccessOwner).Revision, apitest.EventHead(t, r.Database)
			writer.write(t, r, open[0])
			r.requireStoredOrder(t, "the write "+writer.name, "QUEUE", 2, q...)
			if after := r.order(t, "QUEUE", apitest.AccessOwner).Revision; after != before+1 {
				t.Errorf("the write %s moved QUEUE's revision from %d to %d, want one more", writer.name, before, after)
			}
			response := r.Send(t, http.MethodGet, fmt.Sprintf("/api/v1/events/log?after=%d", head), nil, apitest.AccessOwner)
			apitest.RequireTaken(t, "read the events of the write", response, http.StatusOK)
			ordered := 0
			for _, event := range apitest.DecodeBody[[]struct {
				Project string          `json:"project"`
				Payload json.RawMessage `json:"payload"`
			}](t, response) {
				carries := strings.Contains(string(event.Payload), `"rank_order"`) && strings.Contains(string(event.Payload), "QUEUE")
				if carries {
					ordered++
				}
				if carries && event.Project != "QUEUE" {
					t.Errorf("after the write %s, an event of %s holds QUEUE's order: %s", writer.name, event.Project, event.Payload)
				}
			}
			if ordered != 1 {
				t.Errorf("after the write %s, %d events hold QUEUE's order, want one on its own project", writer.name, ordered)
			}
		})
	}
}

func storedOrderRulesGrantOnlyTheirOwnStep(t *testing.T) {
	t.Parallel()
	r := newStoredOrderRig(t)
	q := r.issues(t, "QUEUE", "m", "n")
	r.turnPrivate(t, "QUEUE")
	before := r.order(t, "QUEUE", apitest.AccessOwner)
	head := apitest.EventHead(t, r.Database)
	ctx := limitedToQueue(t.Context(), "PATCH /api/v1/issues/{key}", store.OwnerReadsProjectOrderInputs)
	err := r.storeStatus(ctx, storetest.Request(t, r.Database).Pool,
		model.Actor{Kind: "user", ID: apitest.AccessRestricted}, q[1], "backlog")
	if !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("a reader-only declaration answered %v, want an undeclared writer refusal", err)
	}
	var status string
	if err := r.Database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, q[1]).Scan(&status); err != nil {
		t.Fatal(err)
	}
	after := r.order(t, "QUEUE", apitest.AccessOwner)
	if status != "todo" || after.Revision != before.Revision || !slices.Equal(after.Keys, before.Keys) ||
		apitest.EventHead(t, r.Database) != head {
		t.Errorf("the refused writer left status %s, order %+v and event head %d; want todo, %+v and %d",
			status, after, apitest.EventHead(t, r.Database), before, head)
	}

	for _, other := range []store.OwnerRule{store.OwnerReadsProjectOrderInputs, store.OwnerPlacesIssueRanks, store.OwnerRecordsIssueWrites, store.OwnerManagesProjectAccess} {
		ctx := limitedToQueue(t.Context(), "PATCH /api/v1/issues/{key}", store.OwnerRecordsProjectOrder)
		err := pgx.BeginFunc(ctx, storetest.Request(t, r.Database).Pool, func(tx pgx.Tx) error {
			return store.AsOwner(ctx, tx, other, func(pgx.Tx) error {
				return errors.New("the step ran")
			})
		})
		if !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
			t.Errorf("a declaration that records an order alone lets a request %q: %v, want it undeclared", other, err)
		}
	}
}
