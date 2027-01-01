//go:build testhooks

package going_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAutoReviewWaitsForAStopOfWorkBeneathTheIssue: a move of an issue to the backlog, the icebox
// or triage, and a removal of its legion label, stop each open descendant (stopCauseOf), so the row
// waits where an agent session claims a child, and where a child's status says work is under way
// whoever claims it: the Legion daemon works an issue with no claim and hears the stop itself. Where
// the person can read the child the reason is agent_session; where they cannot, it is unsure, which
// names no issue and no session. The claim and the status are read again inside the write: a claim
// taken, or work started, after the plan puts the row back and nothing is written. A park of an
// issue whose child nobody claims and nobody started passes and is written.
func TestAutoReviewWaitsForAStopOfWorkBeneathTheIssue(t *testing.T) {
	t.Parallel()
	park := map[string]any{"status": "backlog"}
	for _, tc := range []struct {
		name     string
		body     map[string]any
		labelled bool
		private  bool
		claim    string
		status   string
		want     string
	}{
		{"a park, a session claims the child", park, false, false, "before", "", going.ReviewAgentSessionForTest},
		{"a move to the icebox, a session claims the child", map[string]any{"status": "icebox"}, false, false, "before", "", going.ReviewAgentSessionForTest},
		{"a move to triage, a session claims the child", map[string]any{"status": "triage"}, false, false, "before", "", going.ReviewAgentSessionForTest},
		{"a removal of the legion label, a session claims the child", map[string]any{"labels": []string{}}, true, false, "before", "", going.ReviewAgentSessionForTest},
		{"a park, a session claims a child the person cannot read", park, false, true, "before", "", going.ReviewUnsureForTest},
		{"a removal of the legion label, a session claims a child the person cannot read", map[string]any{"labels": []string{}}, true, true, "before", "", going.ReviewUnsureForTest},
		{"a park, a session claims the child after the plan", park, false, false, "after", "", going.ReviewAgentSessionForTest},
		{"a park, a session claims a child the person cannot read after the plan", park, false, true, "after", "", going.ReviewUnsureForTest},
		{"a park, the child is in progress and nobody claims it", park, false, false, "before", "in_progress", going.ReviewAgentSessionForTest},
		{"a removal of the legion label, the child is in review and nobody claims it", map[string]any{"labels": []string{}}, true, false, "before", "needs_review", going.ReviewAgentSessionForTest},
		{"a park, a child the person cannot read is in testing and nobody claims it", park, false, true, "before", "testing", going.ReviewUnsureForTest},
		{"a park, the child goes into its retro after the plan and nobody claims it", park, false, false, "after", "retro", going.ReviewAgentSessionForTest},
		{"a park, nobody claims the child", park, false, false, "", "", going.ReviewAskedForTest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, _ := testserver.NewAutoReviewWitness(t, map[string]string{"row_0": "yes"})
			w.SaveMode(t, w.Alice, goingrun.ModeAutoReview)
			parent := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Overhaul the ferry")
			child := autoReviewOtherIssue(t, w, tc.private)
			apitest.SeedExec(t, w.Db, "give the child its parent", `update issues set parent_key = $1 where key = $2`, parent, child)
			apitest.SeedExec(t, w.Db, "the parent is in progress", `update issues set status = 'in_progress' where key = $1`, parent)
			if tc.labelled {
				apitest.SeedExec(t, w.Db, "hand the parent to Legion", `update issues set labels = array['legion'] where key = $1`, parent)
			}
			claim := func() {
				if tc.status != "" {
					apitest.SeedExec(t, w.Db, "work on the child is under way with no claim", `update issues set status = $2 where key = $1`, child, tc.status)
					return
				}
				apitest.SeedExec(t, w.Db, "a session claims the child", `update issues set claimed_by = '{"kind":"session","id":"s-child"}'::jsonb,
					claimed_at = now() where key = $1`, child)
			}
			if tc.claim == "before" {
				claim()
			}
			state := func() string {
				var status, labels string
				if err := w.Db.Pool.QueryRow(t.Context(), `select status, array_to_string(labels, ',') from issues where key = $1`, parent).Scan(&status, &labels); err != nil {
					t.Fatal(err)
				}
				return status + "|" + labels
			}
			before := state()
			r := w.ProposeReviewed(t, "park "+parent, apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+parent, tc.body))
			switch {
			case tc.claim == "after":
				if got := r.Released(); !slices.Equal(got, []int{0}) {
					t.Fatalf("the plan answer releases %v, want the passed row", got)
				}
				claim()
				apitest.RequireAgentCode(t, r.Write(t, 0), apicode.AgentRowWaits.FrameName())
			case tc.want == going.ReviewAskedForTest:
				if got := r.Released(); !slices.Equal(got, []int{0}) {
					t.Fatalf("the plan answer releases %v, want the passed row", got)
				}
				if err := r.Write(t, 0); err != nil {
					t.Fatalf("the park was not written: %v", err)
				}
			default:
				if got := r.Released(); len(got) != 0 {
					t.Fatalf("the plan answer releases %v, want none", got)
				}
			}
			if review := apitest.ReviewOf(t, w.ReadPlan(t, r.Path).Rows[0]); review.Reason != tc.want {
				t.Fatalf("the row's review is %+v, want %s", review, tc.want)
			}
			if after := state(); tc.want != going.ReviewAskedForTest && after != before {
				t.Fatalf("the parent is %q after a row that waits, want %q as before", after, before)
			}
		})
	}
}

// TestAutoReviewWaitsForAPriorityThatAClaimedChildTakes: a priority set on an issue changes the
// priority of each issue beneath it that takes its priority from it, and the write stores an
// issue.updated on each. So in Auto-review the row waits where an agent session claims such a
// child: agent_session where the person can read the child, unsure where they cannot. The claim is
// read again inside the write: a claim taken after the plan puts the row back and no priority is
// written. Where nobody claims the child, the priority passes and is written.
func TestAutoReviewWaitsForAPriorityThatAClaimedChildTakes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		private bool
		claim   string
		want    string
	}{
		{"a session claims the child", false, "before", going.ReviewAgentSessionForTest},
		{"a session claims a child the person cannot read", true, "before", going.ReviewUnsureForTest},
		{"a session claims the child after the plan", false, "after", going.ReviewAgentSessionForTest},
		{"nobody claims the child", false, "", going.ReviewAskedForTest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, _ := testserver.NewAutoReviewWitness(t, map[string]string{"row_0": "yes"})
			w.SaveMode(t, w.Alice, goingrun.ModeAutoReview)
			parent := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Overhaul the ferry")
			child := autoReviewOtherIssue(t, w, tc.private)
			apitest.SeedExec(t, w.Db, "the parent has no priority", `update issues set priority = null where key = $1`, parent)
			apitest.SeedExec(t, w.Db, "the child takes its parent's priority", `update issues set parent_key = $1, priority = null where key = $2`, parent, child)
			claim := func() {
				apitest.SeedExec(t, w.Db, "a session claims the child", `update issues set claimed_by = '{"kind":"session","id":"s-child"}'::jsonb,
					claimed_at = now() where key = $1`, child)
			}
			if tc.claim == "before" {
				claim()
			}
			priority := func() string {
				var set string
				if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(priority::text, '') from issues where key = $1`, parent).Scan(&set); err != nil {
					t.Fatal(err)
				}
				return set
			}
			r := w.ProposeReviewed(t, "set the priority of "+parent, apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+parent, map[string]any{"priority": 1}))
			switch {
			case tc.claim == "after":
				if got := r.Released(); !slices.Equal(got, []int{0}) {
					t.Fatalf("the plan answer releases %v, want the passed row", got)
				}
				claim()
				apitest.RequireAgentCode(t, r.Write(t, 0), apicode.AgentRowWaits.FrameName())
			case tc.want == going.ReviewAskedForTest:
				if got := r.Released(); !slices.Equal(got, []int{0}) {
					t.Fatalf("the plan answer releases %v, want the passed row", got)
				}
				if err := r.Write(t, 0); err != nil {
					t.Fatalf("the priority was not written: %v", err)
				}
			default:
				if got := r.Released(); len(got) != 0 {
					t.Fatalf("the plan answer releases %v, want none", got)
				}
			}
			if review := apitest.ReviewOf(t, w.ReadPlan(t, r.Path).Rows[0]); review.Reason != tc.want {
				t.Fatalf("the row's review is %+v, want %s", review, tc.want)
			}
			want := ""
			if tc.want == going.ReviewAskedForTest {
				want = "1"
			}
			if got := priority(); got != want {
				t.Fatalf("the parent's priority is %q after the row, want %q", got, want)
			}
		})
	}
}

// TestGoingRowEventsListAPriorityEventOnlyWhereTheWriteStoresOne: a priority set on an issue, or a
// move of it, stores an issue.updated on each issue beneath it that takes its priority from it, where
// the write moves what the issue passes down; none on an issue with its own priority or beneath such
// an issue, and none where nothing moves. goingRowEvents lists, before the change, the same issues
// beneath the issue as the write then stores such an event on, and the cases where the child takes
// the issue's priority list and store one on the child.
func TestGoingRowEventsListAPriorityEventOnlyWhereTheWriteStoresOne(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name                   string
		parent                 bool
		own, child, above      any
		childEvent, grandEvent bool
	}{
		{name: "a priority, the child has its own", child: 2},
		{name: "a move under another issue, the issue has its own priority", parent: true, own: 2, above: 1},
		{name: "a priority, the child takes the issue's", childEvent: true, grandEvent: true},
		{name: "a move under an issue with a priority, the issue has none of its own", parent: true, above: 1, childEvent: true, grandEvent: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Overhaul the ferry")
			child, grandchild, above := w.FileIssue(t, "Order the pistons"), w.FileIssue(t, "Check the piston rings"), w.FileIssue(t, "Refit the fleet")
			apitest.SeedExec(t, w.Db, "give the issue its child and grandchild, and the issues their priorities", `update issues set
				parent_key = case key when $2 then $1 when $3 then $2 else parent_key end,
				priority = case key when $1 then $5::int when $2 then $6::int when $4 then $7::int end
				where key in ($1, $2, $3, $4)`, issue, child, grandchild, above, c.own, c.child, c.above)
			body := map[string]any{"priority": 1}
			if c.parent {
				body = map[string]any{"parent": above}
			}
			r := w.ProposeReviewed(t, "change "+issue, apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+issue, body))
			events, err := going.GoingRowEventsForTest(t.Context(), going.Of(w.Server.Server), w.Db.Pool, w.ReadPlan(t, r.Path).Rows[0], apitest.CommandWitnessAlice)
			if err != nil {
				t.Fatalf("list the events of the row: %v", err)
			}
			var listed []string
			for _, event := range events {
				if event.Type == "issue.updated" && event.IssueKey != nil && *event.IssueKey != issue {
					listed = append(listed, *event.IssueKey)
				}
			}
			var since int64
			if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&since); err != nil {
				t.Fatal(err)
			}
			apitest.RequireCommandStatus(t, "change the issue", apitest.DispatchRequest(t, w.Alice, http.MethodPatch, "/api/v2/issues/"+issue, body, ""), http.StatusOK)
			var stored []string
			if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(array_agg(issue_key order by issue_key), '{}') from events
				where id > $1 and type = 'issue.updated' and issue_key <> $2`, since, issue).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			var want []string
			if c.childEvent {
				want = append(want, child)
			}
			if c.grandEvent {
				want = append(want, grandchild)
			}
			slices.Sort(listed)
			if !slices.Equal(stored, want) {
				t.Fatalf("the write stored issue.updated on %v beneath %s, want %v", stored, issue, want)
			}
			if !slices.Equal(listed, stored) {
				t.Errorf("goingRowEvents listed issue.updated on %v beneath %s, and the write stored one on %v", listed, issue, stored)
			}
		})
	}
}

// TestAutoReviewWaitsForACloseThatTakesMoreThanItsStatus: a close of an issue also withdraws each of
// its open asks and releases its claim, and its Undo restores neither. So in Auto-review a close of
// an issue with an open ask, or with a claim of the person or of another person, waits with
// always_waits, also where the judgment says yes; a close of an issue with neither passes and is
// written. Inside the write it is checked again: an ask opened, or a claim taken, after the plan puts
// the row back, and the issue stays open.
func TestAutoReviewWaitsForACloseThatTakesMoreThanItsStatus(t *testing.T) {
	t.Parallel()
	openAsk := func(t *testing.T, w testserver.CommandWitness, issue string) {
		res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues/"+issue+"/asks",
			map[string]any{"question": "Which paint?", "options": []map[string]string{{"label": "Blue"}, {"label": "Green"}}}, "")
		apitest.RequireCommandStatus(t, "open an ask", res, http.StatusCreated)
	}
	claimBy := func(login string) func(t *testing.T, w testserver.CommandWitness, issue string) {
		return func(t *testing.T, w testserver.CommandWitness, issue string) {
			apitest.SeedExec(t, w.Db, "a person claims the issue", `update issues set claimed_by = jsonb_build_object('kind', 'user', 'id', $2::text),
				claimed_at = now() where key = $1`, issue, login)
		}
	}
	for _, tc := range []struct {
		name   string
		before func(t *testing.T, w testserver.CommandWitness, issue string)
		after  func(t *testing.T, w testserver.CommandWitness, issue string)
		want   string
	}{
		{"an issue with an open ask", openAsk, nil, going.ReviewAlwaysWaitsForTest},
		{"an issue the person claims", claimBy(apitest.CommandWitnessAlice), nil, going.ReviewAlwaysWaitsForTest},
		{"an issue another person claims", claimBy(apitest.CommandWitnessBob), nil, going.ReviewAlwaysWaitsForTest},
		{"an issue with an ask opened after the plan", nil, openAsk, going.ReviewAlwaysWaitsForTest},
		{"an issue the person claimed after the plan", nil, claimBy(apitest.CommandWitnessAlice), ""},
		{"an issue with no ask and no claim", nil, nil, going.ReviewAskedForTest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, _ := testserver.NewAutoReviewWitness(t, map[string]string{"row_0": "yes"})
			w.SaveMode(t, w.Alice, goingrun.ModeAutoReview)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Deliver the winch")
			if tc.before != nil {
				tc.before(t, w, issue)
			}
			r := w.ProposeReviewed(t, "close "+issue, apitest.GoingClose(t, issue))
			switch {
			case tc.after != nil:
				if got := r.Released(); !slices.Equal(got, []int{0}) {
					t.Fatalf("the plan answer releases %v, want the passed row", got)
				}
				tc.after(t, w, issue)
				apitest.RequireAgentCode(t, r.Write(t, 0), apicode.AgentRowWaits.FrameName())
			case tc.want == going.ReviewAskedForTest:
				if got := r.Released(); !slices.Equal(got, []int{0}) {
					t.Fatalf("the plan answer releases %v, want the passed row", got)
				}
				if err := r.Write(t, 0); err != nil || !testserver.AutoReviewClosed(t, w, issue) {
					t.Fatalf("the close was not written (%v)", err)
				}
			default:
				if got := r.Released(); len(got) != 0 {
					t.Fatalf("the plan answer releases %v, want none", got)
				}
			}
			plan := w.ReadPlan(t, r.Path)
			if review := apitest.ReviewOf(t, plan.Rows[0]); tc.want != "" && review.Reason != tc.want {
				t.Fatalf("the row's review is %+v, want %s", review, tc.want)
			}
			if tc.want != going.ReviewAskedForTest && (plan.Rows[0].State != "waiting" || plan.State != "waiting") {
				t.Fatalf("a close that waits leaves the row %s in a plan %s, want both waiting", plan.Rows[0].State, plan.State)
			}
			if tc.want != going.ReviewAskedForTest && testserver.AutoReviewClosed(t, w, issue) {
				t.Fatalf("a close that waits was written")
			}
		})
	}
}

type goingReachFixture struct {
	item, parent, child, other string
}

type goingReachChange struct {
	name   string
	method string
	target func(f goingReachFixture) string
	body   func(f goingReachFixture) map[string]any
	seed   func(t *testing.T, w testserver.CommandWitness, f goingReachFixture)
}

func goingReachPatch(name string, body func(f goingReachFixture) map[string]any) goingReachChange {
	return goingReachChange{name: name, method: http.MethodPatch, body: body}
}

func goingReachValue(member string, value any) goingReachChange {
	return goingReachPatch(member+" "+fmt.Sprint(value), func(goingReachFixture) map[string]any { return map[string]any{member: value} })
}

// TestGoingRowEventsListEveryEventTheWriteDeliversToASession: for each operation whose route says
// Auto-review may run it, changes are made for real, as the person, on an issue whose parent and
// open child, and the issue itself, a session claims, a role is routed to and a session subscribed
// to. Each event the write stores that eventDestinations sends to a session, or that is sent on the
// owner subject of one of the three, is one that goingRowEvents listed for the row before the
// change, by its type and its issue; an event of an issue the write made is matched by its type.
// The walk fails when it covers no operation, misses one, or nothing it stores reaches a session.
func TestGoingRowEventsListEveryEventTheWriteDeliversToASession(t *testing.T) {
	t.Parallel()
	key := func(f goingReachFixture) string { return f.item }
	changes := map[string][]goingReachChange{
		"POST /api/v2/issues": {
			{name: "a new issue under the issue", method: http.MethodPost, body: func(f goingReachFixture) map[string]any {
				return map[string]any{"project": apitest.CommandWitnessProject, "title": "Fit a new bow door", "parent": f.item}
			}},
			{name: "a new issue under no issue", method: http.MethodPost, body: func(goingReachFixture) map[string]any {
				return map[string]any{"project": apitest.CommandWitnessProject, "title": "Survey the slipway"}
			}},
		},
		"PUT /api/v2/issues/{key}/claim": {
			{name: "a claim taken from the session", method: http.MethodPut, body: func(goingReachFixture) map[string]any { return map[string]any{"force": true} }},
		},
		"DELETE /api/v2/issues/{key}/claim": {
			{name: "a release of the session's claim", method: http.MethodDelete, body: func(goingReachFixture) map[string]any { return map[string]any{} }},
		},
		"PATCH /api/v2/issues/{key}": {
			goingReachValue("status", "backlog"),
			goingReachValue("status", "icebox"),
			goingReachValue("status", "triage"),
			goingReachValue("status", "in_progress"),
			{name: "status done on the open child", method: http.MethodPatch, target: func(f goingReachFixture) string { return f.child },
				body: func(goingReachFixture) map[string]any { return map[string]any{"status": "done"} }},
			goingReachValue("title", "Replace the main engine"),
			goingReachValue("labels", []string{}),
			goingReachValue("labels_add", []string{"hull"}),
			goingReachValue("priority", 1),
			goingReachValue("assignee", apitest.CommandWitnessBob),
			goingReachValue("route", "role:new-role"),
			goingReachValue("route", ""),
			goingReachPatch("parent to another issue", func(f goingReachFixture) map[string]any { return map[string]any{"parent": f.other} }),
			goingReachValue("parent", nil),
			goingReachValue("components", map[string]any{"mode": "none", "reason": "hull work, not code"}),
			goingReachValue("due_date", "2027-02-01"),
			goingReachValue("external_links", []map[string]any{{"url": "https://example.com/ferry/1"}}),
			goingReachPatch("rank after another issue", func(f goingReachFixture) map[string]any {
				return map[string]any{"rank": map[string]any{"after": f.other}}
			}),
			goingReachPatch("needs another issue", func(f goingReachFixture) map[string]any { return map[string]any{"needs": []string{f.other}} }),
			goingReachPatch("blocked by another issue", func(f goingReachFixture) map[string]any { return map[string]any{"blocked_by": []string{f.other}} }),
			goingReachPatch("needs_add another issue", func(f goingReachFixture) map[string]any { return map[string]any{"needs_add": []string{f.other}} }),
			{name: "needs_remove another issue", method: http.MethodPatch, body: func(f goingReachFixture) map[string]any {
				return map[string]any{"needs_remove": []string{f.other}}
			}, seed: func(t *testing.T, w testserver.CommandWitness, f goingReachFixture) {
				apitest.SeedExec(t, w.Db, "the issue waits on another", `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, f.item, f.other)
			}},
		},
	}
	catalogue, err := api.BuildGoingAPIForTest(servedV2Routes())
	if err != nil {
		t.Fatalf("build the catalogue: %v", err)
	}
	var auto []string
	for _, operation := range catalogue.Operations() {
		if operation.Auto && operation.Writes() {
			auto = append(auto, operation.Method+" "+operation.Pattern)
		}
	}
	if len(auto) == 0 {
		t.Fatalf("the catalogue offers no operation that Auto-review may run")
	}
	for _, name := range auto {
		if len(changes[name]) == 0 {
			t.Errorf("%s says Auto-review may run it, and the walk makes no change of it", name)
		}
	}
	for name := range changes {
		if !slices.Contains(auto, name) {
			t.Errorf("the walk makes changes of %s, which the catalogue does not offer to Auto-review", name)
		}
	}
	var delivered atomic.Int64
	t.Cleanup(func() {
		if !t.Failed() && delivered.Load() == 0 {
			t.Errorf("no change of the walk stored an event that reaches a session")
		}
	})
	for _, name := range auto {
		pattern := strings.SplitN(name, " ", 2)[1]
		for _, change := range changes[name] {
			target := change.target
			if target == nil {
				target = key
			}
			t.Run(name+" "+change.name, func(t *testing.T) {
				t.Parallel()
				delivered.Add(int64(goingReachWalk(t, pattern, target, change)))
			})
		}
	}
}

func goingReachWalk(t *testing.T, pattern string, target func(goingReachFixture) string, change goingReachChange) int {
	t.Helper()
	w := testserver.NewCommandWitness(t)
	f := goingReachFixture{parent: testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Refit the ferry"),
		item: w.FileIssue(t, "Replace the engine"), child: w.FileIssue(t, "Order the pistons"), other: w.FileIssue(t, "Paint the hull")}
	apitest.SeedExec(t, w.Db, "give the issue its parent and its child", `update issues set parent_key = case key when $1 then $2 when $3 then $1 end
		where key in ($1, $3)`, f.item, f.parent, f.child)
	apitest.SeedExec(t, w.Db, "the issues are in progress", `update issues set status = 'in_progress' where key in ($1, $2, $3, $4)`,
		f.parent, f.item, f.child, f.other)
	apitest.SeedExec(t, w.Db, "hand the issue to Legion", `update issues set labels = array['legion'] where key = $1`, f.item)
	watched := []string{f.parent, f.item, f.child}
	for i, key := range watched {
		apitest.SeedExec(t, w.Db, "a session claims the issue and a role is routed to it", `update issues set
			claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text), claimed_at = now(), route = $3 where key = $1`,
			key, fmt.Sprintf("s-reach-%d", i), fmt.Sprintf("role:reach-%d", i))
	}
	if change.seed != nil {
		change.seed(t, w, f)
	}
	path := strings.ReplaceAll(pattern, "{key}", target(f))
	r := w.ProposeReviewed(t, change.name, apitest.CommandCall(t, change.method, path, change.body(f)))
	row := w.ReadPlan(t, r.Path).Rows[0]
	listed, err := going.GoingRowEventsForTest(t.Context(), going.Of(w.Server.Server), w.Db.Pool, row, apitest.CommandWitnessAlice)
	if err != nil {
		t.Fatalf("list the events of the row: %v", err)
	}
	owner := func(issue *string) string {
		if issue == nil {
			return ""
		}
		return *issue
	}
	expected := map[string]bool{}
	for _, event := range listed {
		expected[event.Type+" "+owner(event.IssueKey)] = true
	}
	var existing []string
	var since int64
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0), array(select key from issues) from events`).Scan(&since, &existing); err != nil {
		t.Fatal(err)
	}
	res := apitest.DispatchRequest(t, w.Alice, change.method, path, change.body(f), "")
	if res.Code/100 != 2 {
		t.Fatalf("%s %s answered %d: %s", change.method, path, res.Code, res.Body)
	}
	var ids []int64
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(array_agg(id order by id), '{}') from events where id > $1`, since).Scan(&ids); err != nil || len(ids) == 0 {
		t.Fatalf("the change stored events %v (%v), want some", ids, err)
	}
	reached := 0
	for _, id := range ids {
		var kind string
		var issue *string
		if err := w.Db.Pool.QueryRow(t.Context(), `select type, issue_key from events where id = $1`, id).Scan(&kind, &issue); err != nil {
			t.Fatal(err)
		}
		delivers, owners, err := outbox.WouldDeliverStored(t.Context(), w.Db.Pool, []int64{id})
		if err != nil {
			t.Fatalf("read where event %d goes: %v", id, err)
		}
		heard := len(owners) > 0 && slices.Contains(watched, owner(issue))
		if !delivers && !heard {
			continue
		}
		reached++
		named := owner(issue)
		if issue != nil && !slices.Contains(existing, named) {
			named = ""
		}
		if !expected[kind+" "+named] {
			t.Errorf("%s %s stored %s of %q, which reaches a session (sent to one: %t, heard on %v), and goingRowEvents listed %v",
				change.method, path, kind, named, delivers, owners, slices.Sorted(maps.Keys(expected)))
		}
	}
	return reached
}

type countedReads struct {
	q     store.Queryer
	reads int
}

func (c *countedReads) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.reads++
	return c.q.Query(ctx, sql, args...)
}

func (c *countedReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.reads++
	return c.q.QueryRow(ctx, sql, args...)
}

// TestAutoReviewAsksWhoClaimsTheWorkBeneathInTwoReadsWhateverItsSize: the claims question of
// Auto-review, which issue that a stop or a change reaches an agent session claims and whether the
// person reads it, is one read of the claims and, only where a session claims one, one read of the
// person's sight: the same for a parent with one child as with 200. A row that the write stored reads
// what its events reach in one read more, for 200 events as for one. The control is the answer of
// each question.
func TestAutoReviewAsksWhoClaimsTheWorkBeneathInTwoReadsWhateverItsSize(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	parent := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Overhaul the ferry")
	children := make([]string, 200)
	for i := range children {
		children[i] = w.NewChild(t, fmt.Sprintf("Refit ferry cabin %d", i+1), parent)
	}
	sight, err := going.AutoReviewSightForTest(ctx, w.Db.Pool, apitest.CommandWitnessAlice)
	if err != nil {
		t.Fatal(err)
	}
	last := children[len(children)-1:]
	for _, tc := range []struct {
		name    string
		claimed bool
		changed []string
		reason  string
		reads   int
	}{
		{"one child, unclaimed", false, last, "", 1},
		{"200 children, unclaimed", false, children, "", 1},
		{"one child, claimed", true, last, going.ReviewAgentSessionForTest, 2},
		{"200 children, one claimed", true, children, going.ReviewAgentSessionForTest, 2},
	} {
		if tc.claimed {
			apitest.SeedExec(t, w.Db, "a session claims the last child", `update issues set claimed_by = '{"kind":"session","id":"s-child"}'::jsonb,
				claimed_at = now() where key = $1`, last[0])
		}
		counted := &countedReads{q: w.Db.Pool}
		reason, err := going.AutoReviewStoppedWorkForTest(ctx, counted, sight, nil, tc.changed)
		if err != nil || reason != tc.reason || counted.reads != tc.reads {
			t.Errorf("%s: the claims question answers %q, %v in %d reads; want %q in %d", tc.name, reason, err, counted.reads, tc.reason, tc.reads)
		}
	}
	var ids []int64
	if err := w.Db.Pool.QueryRow(ctx, `select array(select id from events where issue_key = any($1) order by id)`, children).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	if len(ids) < len(children) {
		t.Fatalf("the children have %d events, want at least %d", len(ids), len(children))
	}
	counted := &countedReads{q: w.Db.Pool}
	if _, _, _, err := going.AutoReviewStoredEffectsForTest(ctx, counted, ids); err != nil || counted.reads != 1 {
		t.Errorf("what %d stored events reach is read in %d reads, %v; want 1", len(ids), counted.reads, err)
	}
}
