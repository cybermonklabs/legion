//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/testwait"
)

func waitsForMilestones(refs ...string) map[string]any {
	return map[string]any{"milestones": append([]string{}, refs...), "issues": []string{}}
}

type readCrossIssueWait struct {
	Ref           string     `json:"ref"`
	IssueKey      string     `json:"issue_key"`
	IssueTitle    string     `json:"issue_title"`
	IssueClosedAt *time.Time `json:"issue_closed_at"`
	ID            string     `json:"id"`
	Name          *string    `json:"name"`
	Missing       bool       `json:"missing"`
	DoneAt        *time.Time `json:"done_at"`
	Status        *string    `json:"status"`
	ExpectedAt    *time.Time `json:"expected_at"`
	DueDate       *string    `json:"due_date"`
}

type readCrossIssueMilestone struct {
	ID         string     `json:"id"`
	ExpectedAt *time.Time `json:"expected_at"`
	WaitsUntil *time.Time `json:"waits_until"`
	WaitsFor   struct {
		Milestones        []string             `json:"milestones"`
		MilestoneDetails  []readCrossIssueWait `json:"milestone_details"`
		OmittedMilestones int                  `json:"omitted_milestones"`
	} `json:"waits_for"`
}

func crossIssueMilestone(t *testing.T, response *httptest.ResponseRecorder, id string) readCrossIssueMilestone {
	t.Helper()
	apitest.WantStatus(t, "read the milestone", response, http.StatusOK)
	answer := apitest.DecodeBody[struct {
		Milestones []readCrossIssueMilestone `json:"milestones"`
	}](t, response)
	for _, row := range answer.Milestones {
		if row.ID == id {
			return row
		}
	}
	t.Fatalf("milestone %s missing in %s", id, response.Body)
	return readCrossIssueMilestone{}
}

func TestMilestoneCrossIssueWaitReadsTheTarget(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	parent, target := tour.Issue(t), tour.Issue(t)
	parentPath, targetPath := "/api/v2/issues/"+parent.Key, "/api/v2/issues/"+target.Key
	patch := func(path string, changes map[string]any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, path, map[string]any{"milestones": changes}, "alice")
	}
	read := func() readCrossIssueMilestone {
		return crossIssueMilestone(t, apitest.DispatchRequest(t, tour.Handler, http.MethodGet, parentPath+milestoneInclude, nil, "alice"), "publish")
	}
	const earlier, ownerTime, later = "2030-04-05T10:00:00Z", "2030-04-06T10:00:00Z", "2030-04-07T10:00:00Z"
	const due = "2030-04-09"
	ref := target.Key + "/review"
	milestoneChange(t, patch(targetPath, map[string]any{"review": map[string]any{
		"name": "Review the evaluation", "status": "under_way", "expected_at": later, "due_date": due,
	}}), "review")
	written := crossIssueMilestone(t, patch(parentPath, map[string]any{
		"publish":  map[string]any{"name": "Publish", "expected_at": ownerTime, "waits_for": waitsForMilestones(ref, "assemble")},
		"assemble": map[string]any{"name": "Assemble the report", "expected_at": earlier},
	}), "publish")
	assertTimes := func(row readCrossIssueMilestone, wait string) {
		t.Helper()
		if row.ExpectedAt == nil || row.ExpectedAt.Format(time.RFC3339) != ownerTime ||
			row.WaitsUntil == nil || row.WaitsUntil.Format(time.RFC3339) != wait {
			t.Fatalf("expected_at and waits_until = %v, %v, want %s, %s", row.ExpectedAt, row.WaitsUntil, ownerTime, wait)
		}
	}
	assertTimes(written, later)
	row := read()
	assertTimes(row, later)
	if !slices.Equal(row.WaitsFor.Milestones, []string{ref, "assemble"}) || len(row.WaitsFor.MilestoneDetails) != 2 {
		t.Fatalf("waits are missing or reordered: %+v", row.WaitsFor)
	}
	detail := row.WaitsFor.MilestoneDetails[0]
	if detail.Ref != ref || detail.IssueKey != target.Key || detail.IssueTitle != "A toured issue" || detail.ID != "review" ||
		detail.Name == nil || *detail.Name != "Review the evaluation" || detail.Missing || detail.DoneAt != nil ||
		detail.Status == nil || *detail.Status != "under_way" || detail.ExpectedAt == nil || detail.ExpectedAt.Format(time.RFC3339) != later ||
		detail.DueDate == nil || *detail.DueDate != due {
		t.Fatalf("wrong external wait details: %+v", detail)
	}
	milestoneChange(t, patch(targetPath, map[string]any{"review": map[string]any{"name": "Approve the evaluation", "done": true}}), "review")
	row = read()
	assertTimes(row, earlier)
	detail = row.WaitsFor.MilestoneDetails[0]
	if detail.Name == nil || *detail.Name != "Approve the evaluation" || detail.DoneAt == nil {
		t.Fatalf("the rename and completion did not reach the wait: %+v", detail)
	}
	milestoneChange(t, patch(targetPath, map[string]any{"review": map[string]any{"done": false}}), "review")
	assertTimes(read(), later)
	apitest.WantStatus(t, "close the prerequisite issue", apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, targetPath, map[string]any{"status": "done"}, "alice"), http.StatusOK)
	row = read()
	assertTimes(row, earlier)
	if detail = row.WaitsFor.MilestoneDetails[0]; detail.IssueClosedAt == nil {
		t.Fatalf("the wait lost the issue's close: %+v", detail)
	}
	apitest.WantStatus(t, "reopen the prerequisite issue", apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, targetPath, map[string]any{"status": "in_progress"}, "alice"), http.StatusOK)
	apitest.WantStatus(t, "remove the prerequisite milestone", patch(targetPath, map[string]any{"review": nil}), http.StatusOK)
	row = read()
	assertTimes(row, earlier)
	if detail = row.WaitsFor.MilestoneDetails[0]; detail.Ref != ref || !detail.Missing || detail.Name != nil || detail.ExpectedAt != nil {
		t.Fatalf("the missing reference was dropped or kept stale fields: %+v", detail)
	}
}

func TestMilestoneCrossIssueWaitRefusesVisibleCircleAndHidesPrivatePath(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	visibleProject, privateProject := tour.Project(t), tour.Project(t)
	a, b := tour.IssueIn(t, visibleProject), tour.IssueIn(t, visibleProject)
	secret := tour.IssueIn(t, privateProject)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, privateProject)
	const reader = apitest.SightRestricted
	testserver.SeedMember(t, tour.Database, *api.ServerDepsForTest(tour.Served), reader, "restricted", visibleProject)
	patch := func(key, who string, fields map[string]any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v2/issues/"+key, milestonePatch("work", fields), who)
	}
	read := func(key, who string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2/issues/"+key+milestoneInclude, nil, who)
	}
	aRef, bRef, secretRef := a.Key+"/work", b.Key+"/work", secret.Key+"/work"
	milestoneChange(t, patch(b.Key, "alice", map[string]any{"name": "Follow up"}), "work")
	milestoneChange(t, patch(secret.Key, "alice", map[string]any{"name": "Private target", "expected_at": "2039-12-10T01:00:00Z", "waits_for": waitsForMilestones(bRef)}), "work")
	milestoneChange(t, patch(a.Key, "alice", map[string]any{"name": "Start", "waits_for": waitsForMilestones(secretRef)}), "work")
	refused := patch(b.Key, "alice", map[string]any{"waits_for": waitsForMilestones(aRef)})
	apitest.RequireRefused(t, refused, http.StatusConflict, "ISSUE_CYCLE")
	for _, ref := range []string{aRef, bRef, secretRef} {
		if !strings.Contains(refused.Body.String(), ref) {
			t.Fatalf("cycle refusal did not name %s: %s", ref, refused.Body)
		}
	}
	if row := crossIssueMilestone(t, read(b.Key, "alice"), "work"); len(row.WaitsFor.Milestones) != 0 {
		t.Fatalf("the refused wait was written: %+v", row.WaitsFor)
	}
	privateRead := read(a.Key, reader)
	row := crossIssueMilestone(t, privateRead, "work")
	if row.WaitsFor.OmittedMilestones != 1 || len(row.WaitsFor.Milestones) != 0 || len(row.WaitsFor.MilestoneDetails) != 0 ||
		row.WaitsUntil != nil || strings.Contains(privateRead.Body.String(), secret.Key) || strings.Contains(privateRead.Body.String(), "2039-12-10") {
		t.Fatalf("private wait leaked through the reference or estimate: %s", privateRead.Body)
	}
	milestoneChange(t, patch(b.Key, reader, map[string]any{"waits_for": waitsForMilestones(aRef)}), "work")
	milestoneChange(t, patch(a.Key, reader, map[string]any{"waits_for": waitsForMilestones()}), "work")
	if row = crossIssueMilestone(t, read(a.Key, "alice"), "work"); !slices.Equal(row.WaitsFor.Milestones, []string{secretRef}) {
		t.Fatalf("replacing visible waits dropped a private one: %+v", row.WaitsFor)
	}
}

func TestMilestoneCrossIssueWaitReplayHidesAFormerlyVisibleTarget(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	owner, targetProject := tour.Issue(t), tour.Project(t)
	target := tour.IssueIn(t, targetProject)
	targetPath := "/api/v2/issues/" + target.Key
	ownerPath := "/api/v2/issues/" + owner.Key
	const secret = "A target that becomes private"
	const hiddenTime = "2039-12-10T01:00:00Z"
	milestoneChange(t, apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, targetPath, milestonePatch("review",
		map[string]any{"name": secret, "expected_at": hiddenTime}), "alice"), "review")
	body := milestonePatch("publish", map[string]any{"name": "Publish", "waits_for": waitsForMilestones(target.Key + "/review")})
	send := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, tour.Handler, http.MethodPatch, ownerPath, body, "bob", "write-before-target-becomes-private")
	}
	before := crossIssueMilestone(t, send(), "publish")
	if before.WaitsUntil == nil || before.WaitsUntil.Format(time.RFC3339) != hiddenTime {
		t.Fatalf("expected a visible target before it became private: %+v", before)
	}
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, targetProject)
	replay := send()
	if !apitest.Replayed(replay) {
		t.Fatalf("expected a saved reply: %s", replay.Body)
	}
	read := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, ownerPath+milestoneInclude, nil, "bob")
	for _, response := range []*httptest.ResponseRecorder{read, replay} {
		row := crossIssueMilestone(t, response, "publish")
		if row.WaitsFor.OmittedMilestones != 1 || row.WaitsUntil != nil ||
			len(row.WaitsFor.Milestones) != 0 || len(row.WaitsFor.MilestoneDetails) != 0 {
			t.Errorf("expected just one omitted wait: %+v", row)
		}
		for _, value := range []string{target.Key, secret, hiddenTime} {
			if strings.Contains(response.Body.String(), value) {
				t.Errorf("hidden target data remained in the response: %s", response.Body)
			}
		}
	}
}

func TestMilestoneCrossIssueWaitConcurrentWritesCannotCloseACircle(t *testing.T) {
	t.Parallel()
	gate := newStatementGate("insert into workflow_tuples")
	tour := testserver.NewRouteTourTracing(t, gate)
	a, b := tour.Issue(t), tour.Issue(t)
	patch := func(key string, fields map[string]any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v2/issues/"+key, milestonePatch("work", fields), "alice")
	}
	for _, key := range []string{a.Key, b.Key} {
		milestoneChange(t, patch(key, map[string]any{"name": "Work"}), "work")
	}
	first, second := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	release := sync.OnceFunc(func() { close(gate.release) })
	defer release()
	gate.armed.Store(true)
	go func() { first <- patch(a.Key, map[string]any{"waits_for": waitsForMilestones(b.Key + "/work")}) }()
	select {
	case <-gate.started:
	case early := <-first:
		t.Fatalf("first write was refused before it could store a wait: %d %s", early.Code, early.Body)
	case <-time.After(10 * time.Second):
		t.Fatal("first write did not reach storage")
	}
	go func() { second <- patch(b.Key, map[string]any{"waits_for": waitsForMilestones(a.Key + "/work")}) }()
	select {
	case early := <-second:
		t.Fatalf("second write answered before the first could commit: %d %s", early.Code, early.Body)
	case <-time.After(500 * time.Millisecond):
	}
	release()
	apitest.WantStatus(t, "first concurrent wait", testwait.Receive(t, "the first wait", first), http.StatusOK)
	refused := testwait.Receive(t, "the second wait", second)
	apitest.RequireRefused(t, refused, http.StatusConflict, "ISSUE_CYCLE")
}
