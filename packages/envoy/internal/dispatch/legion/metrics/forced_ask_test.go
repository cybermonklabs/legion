package metrics

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheTreeReadersCountAForcedOpeningAsAnOrdinaryOne: legion/metrics ReadProject counts an
// ask.opened carrying forced identically to the same opening without forced (same AskTurns and
// same computed issue facts).
func TestTheTreeReadersCountAForcedOpeningAsAnOrdinaryOne(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := corpus(t)
	now := after(24)

	ordinaryPop, err := ReadProject(ctx, database.Pool, "INFRA", now)
	if err != nil {
		t.Fatalf("read ordinary population: %v", err)
	}
	if len(ordinaryPop.Issues["INFRA-2"].AskTurns) != 1 {
		t.Fatalf("ordinary AskTurns = %+v, want 1", ordinaryPop.Issues["INFRA-2"].AskTurns)
	}
	ordinaryFacts := map[string]IssueFacts{}
	for key, closed := range ProjectFactsClosed(ordinaryPop, nil) {
		ordinaryFacts[key] = closed.FactsAt(ordinaryPop.To)
	}

	for _, tc := range []struct {
		name   string
		forced model.ForcedAsk
	}{
		{name: "forced past matches", forced: model.ForcedAsk{Past: []model.ForcedMatch{
			{Kind: "ask", Ref: "dispatch://INFRA-1/ask/11111111-1111-1111-1111-111111111111"},
			{Kind: "decision", Ref: "dispatch://INFRA-1/artifact/decisions-md@v1", Heading: "Queue", Occurrence: 0},
		}}},
		{name: "forced not made", forced: model.ForcedAsk{Past: []model.ForcedMatch{}, NotMade: true}},
	} {
		encoded, err := json.Marshal(tc.forced)
		if err != nil {
			t.Fatalf("encode %s: %v", tc.name, err)
		}
		if _, err := database.Pool.Exec(ctx, `
			update events
			   set payload = jsonb_set(payload, '{forced}', $1::jsonb)
			 where type = 'ask.opened'
		`, encoded); err != nil {
			t.Fatalf("stamp %s onto ask.opened events: %v", tc.name, err)
		}
		forcedPop, err := ReadProject(ctx, database.Pool, "INFRA", now)
		if err != nil {
			t.Fatalf("read %s population: %v", tc.name, err)
		}
		if !reflect.DeepEqual(forcedPop.Issues["INFRA-2"].AskTurns, ordinaryPop.Issues["INFRA-2"].AskTurns) {
			t.Fatalf("%s AskTurns = %+v, want ordinary %+v", tc.name, forcedPop.Issues["INFRA-2"].AskTurns, ordinaryPop.Issues["INFRA-2"].AskTurns)
		}
		forcedFacts := map[string]IssueFacts{}
		for key, closed := range ProjectFactsClosed(forcedPop, nil) {
			forcedFacts[key] = closed.FactsAt(forcedPop.To)
		}
		if !reflect.DeepEqual(forcedFacts, ordinaryFacts) {
			t.Fatalf("%s facts = %+v, want ordinary %+v", tc.name, forcedFacts, ordinaryFacts)
		}
	}
}
