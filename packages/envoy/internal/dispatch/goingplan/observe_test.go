package goingplan

import (
	"context"
	"encoding/json"
	"testing"
)

const keptIssuePatch = `{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":`

func observeReadIssue(t *testing.T, read, call string) (Observation, error) {
	t.Helper()
	var reads []string
	lookups := keptLookups(t, &reads)
	lookups.Read = func(_ context.Context, kind, _ string) (json.RawMessage, error) {
		if kind == "project" {
			return json.RawMessage(`{"key":"DEMO"}`), nil
		}
		return json.RawMessage(read), nil
	}
	return Observe(t.Context(), lookups, callRow(t, 0, call))
}

func TestAKeptChangeShowsTheFieldsItChangesAsTheIssueReads(t *testing.T) {
	t.Parallel()
	const read = `{"key":"DEMO-1","title":"Original title","status":"todo","rank":"h","labels":["kept"],"parent":"DEMO-4",
		"blocked_by":["DEMO-5"],"priority_from":"DEMO-4","resolved_priority":2,"advances_revision":81,
		"advances":[{"id":"cleanup"},{"id":"inherited","inherited":true}],
		"external_links":[{"url":"https://example.test/held","kind":"pull_request"}],
		"claim":{"actor":{"kind":"user","id":"owner@example.test"}}}`
	for _, tc := range []struct{ name, call, before string }{
		{"field values", keptIssuePatch + `{"title":"Proposed title","status":"testing","priority":1,"labels_add":["urgent"],"advances":["delivery"]}}`,
			`{"advances":{"ids":["cleanup"],"revision":81},"labels":["kept"],"priority":null,"priority_from":"DEMO-4","resolved_priority":2,"status":"todo","title":"Original title"}`},
		{"a move reads the parent only", keptIssuePatch + `{"parent":"DEMO-8"}}`, `{"parent":"DEMO-4"}`},
		{"a rank reads the issue's rank", keptIssuePatch + `{"rank":{"before":"DEMO-8"}}}`, `{"rank":"h"}`},
		{"external links keep their kind", keptIssuePatch + `{"external_links":["https://example.test/new"]}}`,
			`{"external_links":[{"url":"https://example.test/held","kind":"pull_request"}]}`},
		{"an added blocker reads the blockers", keptIssuePatch + `{"needs_add":["DEMO-8"]}}`, `{"blocked_by":["DEMO-5"]}`},
		{"a claim reads the holder", `{"method":"PUT","path":"/api/v2/issues/DEMO-1/claim","body":{}}`, `{"kind":"user","id":"owner@example.test"}`},
	} {
		shown, err := observeReadIssue(t, read, tc.call)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if shown.Item != "DEMO-1" || shown.Issue != "DEMO-1" || string(shown.Before) != tc.before {
			t.Errorf("%s: the change shows %s/%s before as %s, want DEMO-1 and %s", tc.name, shown.Item, shown.Issue, shown.Before, tc.before)
		}
		if shown.Claim == nil || *shown.Claim != (Holder{Kind: "user", ID: "owner@example.test"}) {
			t.Errorf("%s: the claim compared for plan approval is %+v, want the holder from the read", tc.name, shown.Claim)
		}
	}
}

func TestAKeptChangeShowsMissingAndNullIssueFieldsAsEmpty(t *testing.T) {
	t.Parallel()
	const body = `{"priority":1,"labels":[],"parent":null,"components":{"mode":"inherit"},"external_links":[],"advances":[],"rank":{"after":"DEMO-7"},"title":"New title"}`
	const want = `{"advances":{"ids":[],"revision":0},"components":null,"external_links":null,"labels":null,"parent":null,"priority":null,"priority_from":null,"rank":"","resolved_priority":null,"title":""}`
	for _, read := range []string{
		`{"key":"DEMO-1"}`,
		`{"key":"DEMO-1","advances":null,"components":null,"external_links":null,"labels":null,"parent":null,"priority":null,"priority_from":null,"rank":null,"resolved_priority":null,"title":null,"ignored":{"new":true}}`,
	} {
		shown, err := observeReadIssue(t, read, keptIssuePatch+body+`}`)
		if err != nil {
			t.Fatal(err)
		}
		if string(shown.Before) != want {
			t.Errorf("the read %s gave %s, want %s", read, shown.Before, want)
		}
	}
}

func TestAKeptChangeRefusesAnIssueReadOfWrongFieldTypes(t *testing.T) {
	t.Parallel()
	for _, member := range []string{
		`"title":1`, `"priority":"one"`, `"labels":{}`, `"parent":false`,
		`"external_links":[1]`, `"advances":{}`, `"advances_revision":"one"`,
	} {
		read := `{"key":"DEMO-1",` + member + `}`
		shown, err := observeReadIssue(t, read, keptIssuePatch+`{"title":"New title"}}`)
		if err == nil || len(shown.After) != 0 {
			t.Errorf("the read %s gave %+v and %v, want a refusal and no after value", read, shown, err)
		}
	}
}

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
