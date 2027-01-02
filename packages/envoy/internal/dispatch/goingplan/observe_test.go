package goingplan

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestE3ObserveFieldReads(t *testing.T) {
	t.Parallel()
	reads := e3ReadFixtures()
	before := reads[e3ReadKey{"issue", e3IssueSlug}].(model.Issue)
	blocked := before
	blocked.BlockedBy = []string{"DSP-5", "DSP-8"}
	claim := &model.IssueClaim{Actor: model.Actor{Kind: "user", ID: "owner@example.test"}}
	claimed := before
	claimed.Claim = claim

	for _, tc := range []struct {
		name, tool, arguments string
		current               model.Issue
		fields                []string
		before                string
	}{
		{"field values as read", "dispatch_issue_update",
			`{"issue":"acme/worker#42","title":"Proposed title","status":"testing","priority":1,"labels_add":["urgent"],"advances":["delivery"],"advances_revision":81}`,
			before, []string{"advances", "labels", "priority", "status", "title"},
			`{"advances":{"ids":["cleanup"],"revision":81},"labels":["kept"],"priority":null,"resolved_priority":2,"priority_from":"DSP-4","status":"todo","title":"Original title"}`},
		{"move observes the parent only", "dispatch_issue_update", `{"issue":"acme/worker#42","parent":"DSP-8"}`,
			before, []string{"parent"}, `{"parent":"DSP-4"}`},
		{"rank comes from the issue snapshot", "dispatch_issue_update", `{"issue":"acme/worker#42","before":"DSP-8"}`,
			before, []string{"rank"}, `{"rank":"h"}`},
		{"external links keep their kind", "dispatch_issue_update", `{"issue":"acme/worker#42","external_links":["https://example.test/new"]}`,
			before, []string{"external_links"},
			`{"external_links":[{"url":"https://example.test/held","kind":"pull_request"}]}`},
		{"add reads the blockers", "dispatch_issue_blocker_add", `{"issue":"acme/worker#42","blocked_by":["DSP-8"]}`,
			before, []string{"blocked_by"}, `{"blocked_by":["DSP-5"]}`},
		{"remove reads the blockers", "dispatch_issue_blocker_remove", `{"issue":"acme/worker#42","blocked_by":["DSP-8"]}`,
			blocked, []string{"blocked_by"}, `{"blocked_by":["DSP-5","DSP-8"]}`},
		{"claim reads no holder", "dispatch_claim", `{"issue":"acme/worker#42"}`,
			before, []string{"claim"}, `null`},
		{"release reads the holder", "dispatch_claim", `{"issue":"acme/worker#42","release":true}`,
			claimed, []string{"claim"}, `{"kind":"user","id":"owner@example.test"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			found := e3ReadFixtures()
			found[e3ReadKey{"issue", e3IssueSlug}] = tc.current
			found[e3ReadKey{"issue", "DSP-17"}] = tc.current
			lookups := newE3Lookups(t, found)
			row := e3Row(tc.tool, tc.arguments)
			shown, err := Observe(e3Context(t), lookups, row)
			if err != nil {
				t.Fatal(err)
			}
			checkE3ObservedItem(t, shown, "DSP-17", "DSP-17", tc.fields)
			checkE3JSON(t, "before", shown.Before, tc.before)
			if tc.current.Claim != nil && (shown.Claim == nil || shown.Claim.Kind != "user" || shown.Claim.ID != "owner@example.test") {
				t.Fatalf("claim compared for plan approval = %+v; want the holder from the read", shown.Claim)
			}
		})
	}
}

func checkE3ObservedItem(t *testing.T, got Observation, item, issue string, fields []string) {
	t.Helper()
	gotFields := slices.Clone(got.Fields)
	slices.Sort(gotFields)
	if got.Item != item || got.Issue != issue || !slices.Equal(gotFields, fields) {
		t.Fatalf("observation identifies %s/%s %v; want %s/%s %v", got.Item, got.Issue, got.Fields, item, issue, fields)
	}
}

func TestE3ObserveFollowerReads(t *testing.T) {
	t.Parallel()
	type followersRead struct {
		Followers []model.AskFollower `json:"followers"`
	}
	for _, tc := range []struct {
		tool, before string
		following    bool
	}{
		{"dispatch_follow", `{"following":false}`, false},
		{"dispatch_unfollow", `{"following":true}`, true},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()
			found := e3ReadFixtures()
			followers := []model.AskFollower{{SessionID: "1fded2be-c9f2-451d-8e5c-c4a1ffcf89bf"}}
			if tc.following {
				followers = append(followers, model.AskFollower{SessionID: e3Session})
			}
			found[e3ReadKey{"ask_followers", e3AskID}] = followersRead{Followers: followers}
			row := e3Row(tc.tool, `{"ask":"ab12cd34"}`)
			lookups := newE3Lookups(t, found)
			shown, err := Observe(e3Context(t), lookups, row)
			if err != nil {
				t.Fatal(err)
			}
			checkE3ObservedItem(t, shown, e3AskID, "DSP-17", []string{"following"})
			checkE3JSON(t, "before", shown.Before, tc.before)
		})
	}
}

func TestE3ObservePlainCreate(t *testing.T) {
	t.Parallel()
	row := e3Row("dispatch_issue", `{"project":"DSP","title":"New parent"}`)
	lookups := newE3Lookups(t, e3ReadFixtures())
	shown, err := Observe(e3Context(t), lookups, row)
	if err != nil {
		t.Fatal(err)
	}
	checkE3ObservedItem(t, shown, "DSP", "", []string{"issue"})
	checkE3JSON(t, "before", shown.Before, `null`)
	checkE3JSON(t, "after (proposed)", shown.After, `{"title":"New parent","assignee":"owner@example.test"}`)
}

func TestObserveKeepsMissingAndNullResponseFields(t *testing.T) {
	t.Parallel()
	row := e3Row("dispatch_issue_update", `{"issue":"DSP-17","priority":1,"labels":[],"parent":null,"components":{"mode":"inherit"},"external_links":[],"advances":[],"after":"DSP-7","title":"New title"}`)
	const want = `{"advances":{"ids":[],"revision":0},"components":null,"external_links":null,"labels":null,"parent":null,"priority":null,"priority_from":null,"rank":"","resolved_priority":null,"title":""}`
	for _, body := range []string{
		`{"key":"DSP-17"}`,
		`{"key":"DSP-17","advances":null,"components":null,"external_links":null,"labels":null,"parent":null,"priority":null,"priority_from":null,"rank":null,"resolved_priority":null,"title":null,"ignored":{"new":true}}`,
	} {
		found := e3ReadFixtures()
		found[e3ReadKey{"issue", "DSP-17"}] = json.RawMessage(body)
		shown, err := Observe(e3Context(t), newE3Lookups(t, found), row)
		if err != nil {
			t.Fatal(err)
		}
		if string(shown.Before) != want {
			t.Errorf("response %s gave %s, want %s", body, shown.Before, want)
		}
	}
}

func TestObserveRefusesWrongResponseFieldTypes(t *testing.T) {
	t.Parallel()
	row := e3Row("dispatch_issue_update", `{"issue":"DSP-17","title":"New title"}`)
	for _, member := range []string{
		`"title":1`, `"priority":"one"`, `"labels":{}`, `"parent":false`,
		`"external_links":[1]`, `"advances":{}`, `"advances_revision":"one"`,
	} {
		body := `{"key":"DSP-17",` + member + `}`
		found := e3ReadFixtures()
		found[e3ReadKey{"issue", "DSP-17"}] = json.RawMessage(body)
		shown, err := Observe(e3Context(t), newE3Lookups(t, found), row)
		if err == nil || len(shown.After) != 0 {
			t.Errorf("response %s gave %+v and %v, want a refusal and no after value", body, shown, err)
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

func TestAShownNeedsNamesNoHiddenIssue(t *testing.T) {
	t.Parallel()
	shown := Observation{Fields: []string{"needs"}, Before: []byte(`{"needs":["DSP-7","VAULT-1"]}`), After: []byte(`{"needs":["DSP-7","DSP-8","VAULT-1"]}`)}
	if err := shown.FilterRelationships(t.Context(), func(context.Context, []string) (map[string]bool, error) {
		return map[string]bool{"DSP-7": true, "DSP-8": true}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if string(shown.Before) != `{"needs":["DSP-7"]}` || string(shown.After) != `{"needs":["DSP-7","DSP-8"]}` {
		t.Fatalf("a change of needs beside a hidden issue shows %s, then %s", shown.Before, shown.After)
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
