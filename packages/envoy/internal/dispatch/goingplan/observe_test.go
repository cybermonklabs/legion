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

func TestWithholdAdvancesEmptiesEachPriorityOfAShownChange(t *testing.T) {
	t.Parallel()
	const withheld = `{"advances":{"ids":[],"revision":0},"title":"Old"}`
	for _, test := range []struct {
		name                                 string
		fields                               []string
		before, after, wantBefore, wantAfter string
	}{
		{"a change that waits", []string{"advances", "title"},
			`{"advances":{"ids":["held"],"revision":7},"title":"Old"}`, `{"advances":{"ids":["asked"]},"title":"New"}`,
			withheld, `{"advances":{"ids":[],"revision":0},"title":"New"}`},
		{"a revision beside no priority", []string{"advances", "title"},
			`{"advances":{"ids":[],"revision":3},"title":"Old"}`, `{"advances":{"ids":[],"revision":4},"title":"Old"}`,
			withheld, withheld},
		{"a new issue", []string{"issue"}, `null`, `{"advances":["asked"],"title":"New"}`, `null`, `{"advances":[],"title":"New"}`},
		{"an empty value stays as it is stored", []string{"advances", "title"},
			`{"title": "Old", "advances": {"ids": [], "revision": 0}}`, `{"title": "New", "advances": {"revision": 0, "ids": []}}`,
			`{"title": "Old", "advances": {"ids": [], "revision": 0}}`, `{"title": "New", "advances": {"revision": 0, "ids": []}}`},
		{"a change of other fields", []string{"title"}, `{"title": "Old"}`, `{"title": "New"}`, `{"title": "Old"}`, `{"title": "New"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			shown := Observation{Fields: test.fields, Before: []byte(test.before), After: []byte(test.after)}
			if err := shown.WithholdAdvances(); err != nil {
				t.Fatal(err)
			}
			if string(shown.Before) != test.wantBefore || string(shown.After) != test.wantAfter {
				t.Errorf("the values are %s and %s, want %s and %s", shown.Before, shown.After, test.wantBefore, test.wantAfter)
			}
		})
	}
}
