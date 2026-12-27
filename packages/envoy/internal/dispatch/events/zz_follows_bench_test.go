package events

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	old "github.com/sjawhar/envoy/internal/dispatch/recipients/zzold"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func zzMedian(v []float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	return (s[(len(s)-1)/2] + s[len(s)/2]) / 2
}

func TestZZFollowsBench(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	spec := seedLargeSpec(t, database, "PP-1")
	deepest := seedWideThread(t, database, "PP-1", spec)
	var root string
	if err := database.Pool.QueryRow(ctx, `insert into comments (issue_key, author, body) values ('PP-2', '{"kind":"user","id":"alice"}', 'Root.') returning id::text`).Scan(&root); err != nil {
		t.Fatal(err)
	}
	for n := range 3 {
		if _, err := database.Pool.Exec(ctx, `insert into comments (issue_key, author, body, reply_to) values ('PP-2', jsonb_build_object('kind','session','id','small-'||$2::int), 'Reply.', $1::uuid)`, root, n); err != nil {
			t.Fatal(err)
		}
	}
	id := "00000000-0000-4000-8000-0000000073e2"
	if _, err := database.Pool.Exec(ctx, `insert into comments (id, issue_key, author, body, reply_to) values ($1::uuid, 'PP-2', '{"kind":"user","id":"alice"}', 'The reply.', $2::uuid)`, id, root); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into comment_mentions (comment_id, target, delivery) values ($1::uuid, 'session:small-0', 'steer')`, id); err != nil {
		t.Fatal(err)
	}
	settleStatistics(t, database)
	person := model.Actor{Kind: "user", ID: "alice"}
	mention := []map[string]any{{"target": "session:small-0", "delivery": "steer"}}
	for _, v := range []struct {
		name  string
		event model.Event
	}{
		{"reply, thread of 3 writers", model.Event{IssueKey: new("PP-2"), Type: "comment.created", Actor: person, Payload: map[string]any{"id": id, "body": "x", "reply_to": root}}},
		{"reply that mentions, thread of 3", model.Event{IssueKey: new("PP-2"), Type: "comment.created", Actor: person, Payload: map[string]any{"id": id, "body": "x", "reply_to": root, "mentions": mention}}},
		{"edit of a reply, thread of 3", model.Event{IssueKey: new("PP-2"), Type: "comment.edited", Actor: person, Payload: map[string]any{"id": id, "body": "x", "reply_to": root}}},
		{"reply, thread of 320 replies", model.Event{IssueKey: new("PP-1"), Type: "comment.created", Actor: person, Payload: map[string]any{"id": id, "body": "x", "reply_to": deepest}}},
	} {
		before, built := writeOfEvent(t, v.event)
		raw, err := json.Marshal(v.event.Payload)
		if err != nil {
			t.Fatal(err)
		}
		payload, err := old.DecodePayload(raw)
		if err != nil {
			t.Fatal(err)
		}
		var args []any
		sql, ok, err := old.Statement(old.Event{Type: v.event.Type, Notify: true, ActorKind: person.Kind, ActorID: person.ID, IssueKey: v.event.IssueKey, Payload: payload},
			old.Rules{MentionSession: model.MentionSessionSQL, MentionAbandoned: model.MentionAbandonedSQL, PersonWords: model.PersonWordsSQL, RoleRoutePattern: model.RoleRoutePattern, SessionRoutePattern: model.SessionRoutePattern},
			store.LatestEventID, func(value any) string { args = append(args, value); return "$" + strconv.Itoa(len(args)) })
		if err != nil || !ok {
			t.Fatalf("the old form: %t %v", ok, err)
		}
		forms := []explaintest.Statement{{SQL: sql, Args: args}, built}
		if forms[0].SQL == forms[1].SQL {
			t.Fatalf("%s: both forms are one text", v.name)
		}
		conn, err := database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		run := func(form int) float64 {
			tx, err := conn.Conn().Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range before {
				if _, err := tx.Exec(ctx, s.SQL, s.Args...); err != nil {
					t.Fatal(err)
				}
			}
			at := time.Now()
			if _, err := tx.Exec(ctx, forms[form].SQL, forms[form].Args...); err != nil {
				t.Fatalf("form %d: %v\n%s", form, err, forms[form].SQL)
			}
			took := float64(time.Since(at).Nanoseconds()) / 1e6
			_ = tx.Rollback(ctx)
			return took
		}
		first := [2]float64{run(0), run(1)}
		for range 12 {
			run(0)
			run(1)
		}
		var a, b, diff []float64
		for round := range 600 {
			var x, y float64
			if round%2 == 0 {
				x, y = run(0), run(1)
			} else {
				y, x = run(1), run(0)
			}
			a, b, diff = append(a, x), append(b, y), append(diff, y-x)
		}
		conn.Release()
		var boot []float64
		rng := rand.New(rand.NewSource(1))
		for range 1000 {
			pick := make([]float64, len(diff))
			for i := range pick {
				pick[i] = diff[rng.Intn(len(diff))]
			}
			boot = append(boot, zzMedian(pick))
		}
		sort.Float64s(boot)
		planned := func(s explaintest.Statement, mode string) (plan, exec float64) {
			var ps, es []float64
			for range 15 {
				var out struct {
					P float64 `json:"Planning Time"`
					E float64 `json:"Execution Time"`
				}
				if err := json.Unmarshal(explainAfterTheEvent(t, database, func(pgx.Tx) {}, before, s, mode), &out); err != nil {
					t.Fatal(err)
				}
				ps, es = append(ps, out.P), append(es, out.E)
			}
			return zzMedian(ps), zzMedian(es)
		}
		op, oe := planned(forms[0], "force_custom_plan")
		np, ne := planned(forms[1], "force_custom_plan")
		fmt.Printf("FOLLOWS %-34s | median %.3f -> %.3f ms | paired median %+.3f ms [%+.3f, %+.3f] of 600 | first use %.2f -> %.2f | plan %.3f -> %.3f, run %.3f -> %.3f\n",
			v.name, zzMedian(a), zzMedian(b), zzMedian(diff), boot[24], boot[974], first[0], first[1], op, np, oe, ne)
	}
	_ = recipients.MaxDepth
}
