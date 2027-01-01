package goingplan

import (
	"context"
	"testing"
)

func TestAShownRankNamesNoHiddenNeighbour(t *testing.T) {
	t.Parallel()
	shown := Observation{Fields: []string{"rank"}, Before: []byte(`{"rank":"h"}`), After: []byte(`{"rank":{"after":"DSP-7","before":"VAULT-1"}}`)}
	for range 2 {
		if err := shown.FilterRelationships(t.Context(), func(context.Context, []string) (map[string]bool, error) {
			return map[string]bool{"DSP-7": true}, nil
		}); err != nil {
			t.Fatal(err)
		}
		if string(shown.Before) != `{"rank":"h"}` || string(shown.After) != `{"rank":{"after":"DSP-7","before":null}}` {
			t.Fatalf("a move between a seen issue and a hidden one shows %s, then %s", shown.Before, shown.After)
		}
	}
}
