package prioritystore

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestAPriorityRoundTripsThroughCreateReadAndAPartialUpdate(t *testing.T) {
	ctx := context.Background()
	pool := storetest.Open(t).Pool
	at := time.Now()
	const id = "typed-priority"
	want := Attributes{Title: "first", Description: "description", Owner: "owner@example.com", Rank: "U"}
	writeOnce(t, pool, func(tx pgx.Tx) error { return Create(ctx, tx, id, want, alice, at) })
	check := func() {
		t.Helper()
		if got, held, err := Read(ctx, pool, id); err != nil || !held || got.Attributes != want {
			t.Fatalf("read priority: attributes %+v, held %t, err %v; want %+v", got.Attributes, held, err, want)
		}
	}
	check()
	want.Title = ""
	writeOnce(t, pool, func(tx pgx.Tx) error {
		return SetAttributes(ctx, tx, id, AttributesPatch{Title: &want.Title}, bob, at.Add(time.Minute))
	})
	check()
	history, err := History(ctx, pool, KindPriority, id, AttributeTitle)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 || history[0].ToID != "first" || history[1].ToID != "" {
		t.Errorf("title history: %+v, want the initial value followed by one empty value", history)
	}
	log := wholeLog(t, pool)
	order := []string{AttributeVisibility, AttributeState, AttributeDescription, AttributeOwner, AttributeRank, AttributeTitle, AttributeTitle}
	if len(log) != len(order) {
		t.Fatalf("priority log holds %d tuples, want %d", len(log), len(order))
	}
	for i, kind := range order {
		if log[i].kind != kind {
			t.Errorf("tuple %d is %q, want %q", i, log[i].kind, kind)
		}
	}
}

func TestAPriorityReadRefusesAnAttributeInAnotherCase(t *testing.T) {
	requirePriorityAttributeRefusal(t, `{"Title":"x"}`, "Title")
}

func TestAPriorityReadRefusesANullField(t *testing.T) {
	requirePriorityAttributeRefusal(t, `{"title":null}`, "title")
}

func requirePriorityAttributeRefusal(t *testing.T, attributes, key string) {
	t.Helper()
	ctx := context.Background()
	pool := storetest.Open(t).Pool
	const id = "attribute-decode"
	if _, err := pool.Exec(ctx, `
		insert into priority_nodes (`+nodeColumns+`)
		values ('priority', $1, 'priority', 'project', 'live', $2::jsonb, now(), '{"kind":"system","id":"test"}', 0)
	`, id, attributes); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Read(ctx, pool, id); err == nil || !strings.Contains(err.Error(), key) {
		t.Fatalf("read priority attributes %s: %v, want an error naming %q", attributes, err, key)
	}
}
