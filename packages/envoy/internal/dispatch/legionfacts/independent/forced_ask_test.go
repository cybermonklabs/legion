package independent_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts/independent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheTreeReadersCountAForcedOpeningAsAnOrdinaryOne: legionfacts/independent counts an
// ask.opened carrying forced identically to the same opening without forced.
func TestTheTreeReadersCountAForcedOpeningAsAnOrdinaryOne(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	fixture := legiontest.Seed(t, pool, legiontest.Spec{Trees: 1, Now: now})
	scope := independent.Scope{Project: fixture.Project}
	window := independent.Window{To: now}

	var askEvents int
	if err := pool.QueryRow(ctx, `select count(*) from events where type = 'ask.opened'`).Scan(&askEvents); err != nil {
		t.Fatalf("count ask.opened events: %v", err)
	}
	if askEvents == 0 {
		t.Fatal("seeded history has no ask.opened events to test")
	}

	ordinary, err := independent.Read(ctx, pool, scope, window)
	if err != nil {
		t.Fatalf("read ordinary history: %v", err)
	}

	for _, tc := range []struct {
		name   string
		forced model.ForcedAsk
	}{
		{name: "forced past matches", forced: model.ForcedAsk{Past: []model.ForcedMatch{
			{Kind: "ask", Ref: "dispatch://LEGION-1/ask/11111111-1111-1111-1111-111111111111"},
			{Kind: "decision", Ref: "dispatch://LEGION-1/artifact/decisions-md@v1", Heading: "Queue", Occurrence: 0},
		}}},
		{name: "forced not made", forced: model.ForcedAsk{Past: []model.ForcedMatch{}, NotMade: true}},
	} {
		encoded, err := json.Marshal(tc.forced)
		if err != nil {
			t.Fatalf("encode %s: %v", tc.name, err)
		}
		if _, err := pool.Exec(ctx, `
			update events
			   set payload = jsonb_set(payload, '{forced}', $1::jsonb)
			 where type = 'ask.opened'
		`, encoded); err != nil {
			t.Fatalf("stamp %s onto ask.opened events: %v", tc.name, err)
		}
		got, err := independent.Read(ctx, pool, scope, window)
		if err != nil {
			t.Fatalf("read %s history: %v", tc.name, err)
		}
		if !reflect.DeepEqual(got, ordinary) {
			t.Fatalf("%s reading = %+v, want ordinary %+v", tc.name, got, ordinary)
		}
	}
}
