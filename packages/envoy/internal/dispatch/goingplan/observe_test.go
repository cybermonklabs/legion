package goingplan

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// The v2 PATCH returns model.Issue at top level, plus needs_change on a
// blocker delta. It does not return the prototype's previous snapshot.
type e3NeedsChange struct {
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
}

type e3PatchAnswer struct {
	model.Issue
	NeedsChange *e3NeedsChange `json:"needs_change,omitempty"`
}

func TestE3ObserveFieldResponses(t *testing.T) {
	t.Parallel()
	reads := e3ReadFixtures()
	before := reads[e3ReadKey{"issue", e3IssueSlug}].(model.Issue)
	fieldsLeft := before
	fieldsLeft.Title, fieldsLeft.Status, fieldsLeft.Priority = "Stored title", "testing", new(1)
	fieldsLeft.ResolvedPriority, fieldsLeft.PriorityFrom = new(1), nil
	fieldsLeft.Labels = []string{"kept", "urgent", "concurrent"}
	fieldsLeft.Advances = []model.IssueAdvance{{ID: "delivery"}, {ID: "inherited", Inherited: true}}
	fieldsLeft.AdvancesRevision = 93
	moveLeft := before
	moveLeft.Parent = new("DSP-8")
	rankLeft := before
	rankLeft.Rank = "j"
	withLinks := before
	withLinks.ExternalLinks = []model.ExternalLink{
		{URL: "https://example.test/held", Kind: "pull_request"}, {URL: "https://example.test/new"},
	}
	blocked := before
	blocked.BlockedBy = []string{"DSP-5", "DSP-8"}
	claim := &model.IssueClaim{Actor: model.Actor{Kind: "user", ID: "owner@example.test"}}
	claimed := before
	claimed.Claim = claim

	for _, tc := range []struct {
		name, tool, arguments string
		current               model.Issue
		answer                any
		fields                []string
		before, after         string
	}{
		{"field values as read and returned", "dispatch_issue_update",
			`{"issue":"acme/worker#42","title":"Proposed title","status":"testing","priority":1,"labels_add":["urgent"],"advances":["delivery"],"advances_revision":81}`,
			before, e3PatchAnswer{Issue: fieldsLeft}, []string{"advances", "labels", "priority", "status", "title"},
			`{"advances":{"ids":["cleanup"],"revision":81},"labels":["kept"],"priority":null,"resolved_priority":2,"priority_from":"DSP-4","status":"todo","title":"Original title"}`,
			`{"advances":{"ids":["delivery"],"revision":93},"labels":["kept","urgent","concurrent"],"priority":1,"resolved_priority":1,"priority_from":null,"status":"testing","title":"Stored title"}`},
		{"move observes the parent only", "dispatch_issue_update", `{"issue":"acme/worker#42","parent":"DSP-8"}`,
			before, e3PatchAnswer{Issue: moveLeft}, []string{"parent"}, `{"parent":"DSP-4"}`, `{"parent":"DSP-8"}`},
		{"rank comes from the issue snapshots", "dispatch_issue_update", `{"issue":"acme/worker#42","before":"DSP-8"}`,
			before, e3PatchAnswer{Issue: rankLeft}, []string{"rank"}, `{"rank":"h"}`, `{"rank":"j"}`},
		{"external links keep their kind", "dispatch_issue_update", `{"issue":"acme/worker#42","external_links":["https://example.test/new"]}`,
			before, e3PatchAnswer{Issue: withLinks}, []string{"external_links"},
			`{"external_links":[{"url":"https://example.test/held","kind":"pull_request"}]}`,
			`{"external_links":[{"url":"https://example.test/held","kind":"pull_request"},{"url":"https://example.test/new"}]}`},
		{"add leaves unrelated blockers", "dispatch_issue_blocker_add", `{"issue":"acme/worker#42","blocked_by":["DSP-8"]}`,
			before, e3PatchAnswer{Issue: blocked, NeedsChange: &e3NeedsChange{Added: []string{"DSP-8"}, Removed: []string{}}},
			[]string{"blocked_by"}, `{"blocked_by":["DSP-5"]}`, `{"blocked_by":["DSP-5","DSP-8"]}`},
		{"remove leaves unrelated blockers", "dispatch_issue_blocker_remove", `{"issue":"acme/worker#42","blocked_by":["DSP-8"]}`,
			blocked, e3PatchAnswer{Issue: before, NeedsChange: &e3NeedsChange{Added: []string{}, Removed: []string{"DSP-8"}}},
			[]string{"blocked_by"}, `{"blocked_by":["DSP-5","DSP-8"]}`, `{"blocked_by":["DSP-5"]}`},
		{"claim takes the actual holder", "dispatch_claim", `{"issue":"acme/worker#42"}`,
			before, claimed, []string{"claim"}, `null`, `{"kind":"user","id":"owner@example.test"}`},
		{"release takes the actual absence", "dispatch_claim", `{"issue":"acme/worker#42","release":true}`,
			claimed, before, []string{"claim"}, `{"kind":"user","id":"owner@example.test"}`, `null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			found := e3ReadFixtures()
			found[e3ReadKey{"issue", e3IssueSlug}] = tc.current
			found[e3ReadKey{"issue", "DSP-17"}] = tc.current
			lookups := newE3Lookups(t, found)
			row := e3Row(tc.tool, tc.arguments)
			shown, err := Observe(e3Context(t), lookups, row, nil)
			if err != nil {
				t.Fatal(err)
			}
			checkE3ObservedItem(t, shown, "DSP-17", "DSP-17", tc.fields)
			checkE3JSON(t, "before", shown.Before, tc.before)
			if tc.current.Claim != nil && (shown.Claim == nil || shown.Claim.Kind != "user" || shown.Claim.ID != "owner@example.test") {
				t.Fatalf("claim compared for plan approval = %+v; want the holder from the read", shown.Claim)
			}
			row.Observation = shown
			// An after observation comes from the route answer, not a later
			// read that could see another writer's values.
			landed, err := Observe(e3Context(t), newE3Lookups(t, nil), row, &Response{http.StatusOK, e3JSON(t, tc.answer)})
			if err != nil {
				t.Fatal(err)
			}
			checkE3ObservedItem(t, landed, "DSP-17", "DSP-17", tc.fields)
			checkE3JSON(t, "after", landed.After, tc.after)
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

func TestE3ObserveFollowerResponses(t *testing.T) {
	t.Parallel()
	type followersRead struct {
		Followers []model.AskFollower `json:"followers"`
	}
	for _, tc := range []struct {
		tool, before, after string
		following           bool
	}{
		{"dispatch_follow", `{"following":false}`, `{"following":true}`, false},
		{"dispatch_unfollow", `{"following":true}`, `{"following":false}`, true},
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
			shown, err := Observe(e3Context(t), lookups, row, nil)
			if err != nil {
				t.Fatal(err)
			}
			checkE3ObservedItem(t, shown, e3AskID, "DSP-17", []string{"following"})
			checkE3JSON(t, "before", shown.Before, tc.before)
			row.Observation = shown
			answer := Response{Status: http.StatusNoContent}
			if !tc.following {
				answer = Response{http.StatusOK, e3JSON(t, model.AskFollower{SessionID: e3Session})}
			}
			landed, err := Observe(e3Context(t), newE3Lookups(t, nil), row, &answer)
			if err != nil {
				t.Fatal(err)
			}
			checkE3JSON(t, "after", landed.After, tc.after)
		})
	}
}

func TestE3ObservePlainCreateUsesReturnedKey(t *testing.T) {
	t.Parallel()
	row := e3Row("dispatch_issue", `{"project":"DSP","title":"New parent"}`)
	lookups := newE3Lookups(t, e3ReadFixtures())
	shown, err := Observe(e3Context(t), lookups, row, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkE3ObservedItem(t, shown, "DSP", "", []string{"issue"})
	checkE3JSON(t, "before", shown.Before, `null`)
	checkE3JSON(t, "after (proposed)", shown.After, `{"title":"New parent","assignee":"owner@example.test"}`)
	row.Observation = shown
	answer := Response{http.StatusCreated, e3JSON(t, model.Issue{Key: "DSP-106", Project: "DSP", Number: 106, Title: "New parent", Status: "triage", Assignee: new("owner@example.test")})}
	landed, err := Observe(e3Context(t), newE3Lookups(t, nil), row, &answer)
	if err != nil {
		t.Fatal(err)
	}
	checkE3ObservedItem(t, landed, "DSP-106", "DSP-106", []string{"issue"})
	checkE3JSON(t, "after (returned)", landed.After, `{"key":"DSP-106","title":"New parent","status":"triage","assignee":"owner@example.test"}`)
}

func TestE3ObserveRejectsUnsuccessfulCreate(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusOK, http.StatusConflict} {
		row := e3Row("dispatch_issue", `{"project":"DSP","title":"New parent"}`)
		lookups := newE3Lookups(t, e3ReadFixtures())
		shown, err := Observe(e3Context(t), lookups, row, nil)
		if err != nil {
			t.Fatal(err)
		}
		row.Observation = shown
		answer := Response{status, e3JSON(t, model.Issue{Key: "DSP-106", Project: "DSP"})}
		landed, err := Observe(e3Context(t), newE3Lookups(t, nil), row, &answer)
		if err == nil || landed.Issue != "" {
			t.Fatalf("status %d made a dependency resolvable: %+v, %v", status, landed, err)
		}
	}
}

func TestObserveKeepsMissingAndNullResponseFields(t *testing.T) {
	t.Parallel()
	row := e3Row("dispatch_issue_update", `{"issue":"DSP-17","priority":1,"labels":[],"parent":null,"components":{"mode":"inherit"},"external_links":[],"advances":[],"after":"DSP-7","title":"New title"}`)
	row.Observation = Observation{Item: "DSP-17", Issue: "DSP-17"}
	const want = `{"advances":{"ids":[],"revision":0},"components":null,"external_links":null,"labels":null,"parent":null,"priority":null,"priority_from":null,"rank":"","resolved_priority":null,"title":""}`
	for _, body := range []string{
		`{"key":"DSP-17"}`,
		`{"key":"DSP-17","advances":null,"components":null,"external_links":null,"labels":null,"parent":null,"priority":null,"priority_from":null,"rank":null,"resolved_priority":null,"title":null,"ignored":{"new":true}}`,
	} {
		shown, err := Observe(t.Context(), Lookups{}, row, &Response{Status: http.StatusOK, Body: []byte(body)})
		if err != nil {
			t.Fatal(err)
		}
		if string(shown.After) != want {
			t.Errorf("response %s gave %s, want %s", body, shown.After, want)
		}
	}
}

func TestObserveRefusesWrongResponseFieldTypes(t *testing.T) {
	t.Parallel()
	row := e3Row("dispatch_issue_update", `{"issue":"DSP-17","title":"New title"}`)
	row.Observation = Observation{Item: "DSP-17", Issue: "DSP-17"}
	for _, member := range []string{
		`"title":1`, `"priority":"one"`, `"labels":{}`, `"parent":false`,
		`"external_links":[1]`, `"advances":{}`, `"advances_revision":"one"`,
	} {
		body := `{"key":"DSP-17",` + member + `}`
		shown, err := Observe(t.Context(), Lookups{}, row, &Response{Status: http.StatusOK, Body: []byte(body)})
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
