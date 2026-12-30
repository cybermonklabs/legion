package main

import (
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

const issueFields = `select concat_ws(' ', i.title, i.status, i.rank, i.parent_key, i.priority,
	(select string_agg(x.url, ',' order by x.url) from issue_external_links x where x.issue_key = i.key)) from issues i where i.key = $1`

func dayOfChanges(t *testing.T) targetCopy {
	t.Helper()
	c := writeTargetCopy(t)
	for _, change := range []struct {
		key  string
		body map[string]any
	}{
		{"ED-1", map[string]any{"status": "in_progress"}},
		{"ED-1", map[string]any{"external_links": []map[string]any{{"url": "https://example.com/one"}, {"url": "https://example.com/two"}}}},
		{"ED-2", map[string]any{"parent": "ED-1"}},
		{"ED-2", map[string]any{"title": "Size the pool again"}},
		{"ED-2", map[string]any{"priority": 2}},
		{"ED-3", map[string]any{"rank": map[string]any{"before": "ED-1"}}},
		{"ED-3", map[string]any{"labels_add": []string{"drain"}}},
		{"ED-3", map[string]any{"labels_add": []string{}}},
	} {
		editTestOK(t, c.handler, http.MethodPatch, "/api/v1/issues/"+change.key, "alice", change.body)
	}
	return c
}

// Each kind of the day's issue changes is sent, lands and changes its issue, however often it is
// drawn, and none closes one. A kind that the replay has no body for is named as not sent.
func TestTheReplaySendsEachKindOfTheDaysIssueChanges(t *testing.T) {
	t.Parallel()
	c := dayOfChanges(t)
	mr, d := c.weighed(t, accesslog.KindSharedToken, mixIssueChangeRoute)
	fields := map[string]string{"status": mixKindStatus, "external_links": mixKindLinks, "title": mixKindTitle, "rank": mixKindRank, "parent": mixKindParent,
		"priority": mixKindPriority, "labels_add": mixKindNoChange}
	r := rand.New(rand.NewPCG(9, 2))
	seen, changed := map[string]int{}, map[string]int{}
	for i := range 90 {
		req, ok := d.draw(r)
		if !ok {
			t.Fatalf("draw %d of %s named no issue", i+1, mixIssueChangeRoute)
		}
		key := pathID("/api/v1/issues/{key}", req.path)
		before := c.value(t, issueFields, key)
		if status := c.send(t, mr, req); status != http.StatusOK {
			t.Fatalf("PATCH %s %v was answered %d, want 200", req.path, req.body, status)
		}
		body, untitled := req.body.(mixUntitledChange)
		if !untitled {
			body = mixUntitledChange(req.body.(map[string]any))
		}
		for field, kind := range fields {
			if _, named := body[field]; named {
				seen[kind]++
			}
		}
		if after := c.value(t, issueFields, key); after != before {
			changed[key]++
		} else if body["rank"] == nil && body["labels_add"] == nil {
			t.Errorf("PATCH %s %v left the issue %q, want a change", req.path, body, after)
		}
		if untitled == (req.eventType() == evIssueUpdated) {
			t.Errorf("PATCH %s %v is looked for among %q events, want issue.updated for a title alone", req.path, body, req.eventType())
		}
	}
	for _, kind := range fields {
		if seen[kind] < 2 {
			t.Errorf("90 draws sent %d changes of the %s, want at least 2 of each kind: %v", seen[kind], kind, seen)
		}
	}
	if len(changed) != 3 {
		t.Errorf("the changes moved the issues %v, want each of the three", changed)
	}
	if closed := c.value(t, `select count(*)::text from issues where closed_at is not null`); closed != "0" {
		t.Errorf("the changes closed %s issues, want none", closed)
	}
	kinds := d.s.pools.weights.record()[mixIssueChangeRoute]
	if i := slices.IndexFunc(kinds, func(kind mixWriteKind) bool { return kind.Kind == "labels" }); i < 0 || kinds[i].NotSentBecause != mixNoSuchChange {
		t.Errorf("the record holds %+v, want the labels' change not sent because %s", kinds, mixNoSuchChange)
	}
	if got := d.s.pools.weights.changes; got == nil || got.DayChanges != 8 || got.Labels != 1 || got.BlockedBy != 0 {
		t.Errorf("the day's changes are counted as %+v, want 8, 1 of them of labels and none of blockers", got)
	}
}

// Each difference stands in the record however small its share is, with numbers of the run's own plan.
func TestTheRecordNamesEachDifferenceFromTheDay(t *testing.T) {
	t.Parallel()
	change := targetRoute(mixIssueChangeRoute, accesslog.KindSharedToken, landing)
	change.RequestsPerDay, change.DBMs = mixDay.Seconds(), &mixDBMs{Lines: 10, TotalMs: 440}
	change.Keys = []mixKeySpread{{Hole: "key", Top: []mixKeyWeight{{Key: "ED-1", Weight: 0.5}, {Key: "ED-2", Weight: 0.3}}, Distinct: 5, RestWeight: 0.2}}
	proxied := itemReadRoute("GET /api/github/rest/", mixPersonKind)
	proxied.RequestsPerDay, proxied.DBMs = mixDay.Seconds()/100, &mixDBMs{Lines: 10, TotalMs: 44}
	rec := copyRecord{Multiple: 2, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}}}
	s, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7},
		mixDocument{Schema: mixSchema, Routes: []mixRoute{change, proxied}}, "", rec, "", dryMixPools(1))
	if err != nil {
		t.Fatal(err)
	}
	day := &mixChangeDifferences{}
	day.count([]string{"status"}, 996)
	day.count([]string{"labels"}, 1)
	day.count([]string{"blocked_by"}, 2)
	day.count([]string{"status", "title", "repo"}, 1)
	s.pools.weights = &mixWriteWeights{changes: day, commentTexts: 12}
	got := s.differences().markdown()
	for _, want := range []string{
		"names 2 issues, which take 80% of the changes", "two changes of a named issue meet 612 times an hour", "another write of its issue, nor a burst of changes by one agent",
		"0.1% of the day's changes held labels and 0.2% `blocked_by`", "are 3600 an hour at a mean of 44 ms of database time, 158 s in an hour", "after its answer is not in it",
		"0.1% of the day's changes held more than one", "one of 12 comments of the day",
		"`GET /api/github/rest/`: the server refuses it", "The day had 864, 0.99% of its requests and 0.099% of its database time",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the record does not say %q:\n%s", want, got)
		}
	}
}

func TestAnIssueChangeIsOfTheKindItsCallerAskedFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		changed []string
		want    string
	}{
		{nil, mixKindNoChange}, {[]string{"status"}, mixKindStatus}, {[]string{"status", "closed_at"}, mixKindCloses},
		{[]string{"priority_from", "parent", "repo"}, mixKindParent}, {[]string{"priority_from"}, ""}, {[]string{"components", "repo"}, "components"},
	} {
		if got := mixChangeKind(tc.changed); got != tc.want {
			t.Errorf("a change of %v is of kind %q, want %q", tc.changed, got, tc.want)
		}
	}
}

// Each kind of the day's answers is sent and lands: an option of a question, a text, an approval
// and a request for changes.
func TestTheReplaySendsEachKindOfTheDaysAnswers(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	writer := map[string]any{"kind": "session", "id": "ses-writer"}
	options := []map[string]string{{"label": "Yes", "description": "Go on"}, {"label": "No", "description": "Stop"}}
	ask := func(question string) {
		t.Helper()
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-2/asks", "", map[string]any{"question": question, "urgency": "low", "options": options, "actor": writer})
	}
	request := func(name string) string {
		t.Helper()
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-2/artifacts", "", map[string]any{"name": name, "content": "# Note\n\nOne lane drains.\n", "actor": writer})
		document := c.document(t, "ED-2", name)
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/artifacts/"+document+"/approval-requests", "", map[string]any{"summary": "Approve the note.", "actor": writer})
		return c.value(t, `select id::text from asks where kind = 'approval' and approval->>'artifact_id' = $1`, document)
	}
	answer := func(id string, body map[string]any) {
		t.Helper()
		body["expected_edited_at"] = nil
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/asks/"+id+"/answer", "alice", body)
	}
	ask("Which text answers this?")
	answer(c.value(t, `select id::text from asks where question = 'Which text answers this?'`), map[string]any{"text": "The slow one."})
	answer(request("approved.md"), map[string]any{"selected": []string{docs.ApprovalOptionApprove}})
	answer(request("changed.md"), map[string]any{"selected": []string{docs.ApprovalOptionRequestChanges}, "text": "Name the lane."})
	for _, name := range []string{"one", "two", "three", "four", "five", "six"} {
		ask("Which lane is " + name + "?")
		request(name + ".md")
	}
	mr, d := c.weighed(t, accesslog.KindUser, mixAnswerRoute)
	r := rand.New(rand.NewPCG(9, 2))
	seen := map[string]int{}
	for i := 0; i < 60 && len(seen) < 4; i++ {
		req, ok := d.draw(r)
		if !ok {
			continue
		}
		if status := c.send(t, mr, req); status != http.StatusOK {
			t.Fatalf("POST %s %v was answered %d, want 200", req.path, req.body, status)
		}
		seen[c.value(t, `select case when k.kind = 'approval' and k.answer->'selected' ? '`+docs.ApprovalOptionApprove+`' then '`+mixKindApproval+`' when k.kind = 'approval' then '`+mixKindChanges+`'
			when k.answer->'selected' ? 'Yes' or k.answer->'selected' ? 'No' then '`+mixKindOption+`' else '`+mixKindText+`' end
			from asks k where k.id = $1::uuid and k.state = 'answered' and k.answer->>'text' like $2 || '%'`, pathID("/api/v1/asks/{id}/answer", req.path), markerTag(d.nonce, req.marker))]++
	}
	if len(seen) != 4 {
		t.Errorf("60 draws sent the answers %v, want an option, a text, an approval and a request for changes", seen)
	}
	if kinds := d.s.pools.weights.of(mixAnswerRoute); slices.ContainsFunc(kinds.sentAs(false), func(kind *mixWeighedKind) bool { return kind.byPerson }) {
		t.Error("a session's answer may decide an approval, which the server takes from a person alone")
	}
}
