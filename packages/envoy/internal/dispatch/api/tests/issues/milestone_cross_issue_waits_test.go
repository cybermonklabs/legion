//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
		"publish":  map[string]any{"name": "Publish", "expected_at": ownerTime, "waits_for": waitsForMilestones("assemble", ref)},
		"assemble": map[string]any{"name": "Assemble the report", "expected_at": earlier},
	}), "publish")
	assertTimes := func(step string, row readCrossIssueMilestone, wait string) {
		t.Helper()
		if row.ExpectedAt == nil || row.ExpectedAt.Format(time.RFC3339) != ownerTime ||
			row.WaitsUntil == nil || row.WaitsUntil.Format(time.RFC3339) != wait {
			t.Fatalf("%s: expected_at and waits_until = %v, %v, want %s, %s", step, row.ExpectedAt, row.WaitsUntil, ownerTime, wait)
		}
	}
	assertTimes("write with two open waits", written, later)
	row := read()
	assertTimes("read with two open waits", row, later)
	if !slices.Equal(row.WaitsFor.Milestones, []string{"assemble", ref}) || len(row.WaitsFor.MilestoneDetails) != 2 {
		t.Fatalf("waits are missing or reordered: %+v", row.WaitsFor)
	}
	var legacyWaits []string
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select to_id::jsonb->'milestones' from workflow_tuples where from_kind = 'milestone'
		  and from_id = $1 and kind = 'waits_for' order by seq desc limit 1`, parent.Key+"/publish").Scan(&legacyWaits); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(legacyWaits, []string{"assemble"}) {
		t.Fatalf("an earlier server can read a qualified reference in the local wait fact: %v", legacyWaits)
	}
	detail := row.WaitsFor.MilestoneDetails[1]
	if detail.Ref != ref || detail.IssueKey != target.Key || detail.IssueTitle != "A toured issue" || detail.ID != "review" ||
		detail.Name == nil || *detail.Name != "Review the evaluation" || detail.Missing || detail.DoneAt != nil ||
		detail.Status == nil || *detail.Status != "under_way" || detail.ExpectedAt == nil || detail.ExpectedAt.Format(time.RFC3339) != later ||
		detail.DueDate == nil || *detail.DueDate != due {
		t.Fatalf("wrong external wait details: %+v", detail)
	}
	milestoneChange(t, patch(targetPath, map[string]any{"review": map[string]any{"name": "Approve the evaluation", "done": true}}), "review")
	row = read()
	assertTimes("read after the target milestone completed", row, earlier)
	detail = row.WaitsFor.MilestoneDetails[1]
	if detail.Name == nil || *detail.Name != "Approve the evaluation" || detail.DoneAt == nil {
		t.Fatalf("the rename and completion did not reach the wait: %+v", detail)
	}
	milestoneChange(t, patch(targetPath, map[string]any{"review": map[string]any{"done": false}}), "review")
	assertTimes("read after the target milestone reopened", read(), later)
	apitest.WantStatus(t, "close the prerequisite issue", apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, targetPath, map[string]any{"status": "done"}, "alice"), http.StatusOK)
	row = read()
	assertTimes("read after the target issue closed", row, earlier)
	if detail = row.WaitsFor.MilestoneDetails[1]; detail.IssueClosedAt == nil {
		t.Fatalf("the wait lost the issue's close: %+v", detail)
	}
	apitest.WantStatus(t, "reopen the prerequisite issue", apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, targetPath, map[string]any{"status": "in_progress"}, "alice"), http.StatusOK)
	assertTimes("read after the target issue reopened", read(), later)
	apitest.WantStatus(t, "remove the prerequisite milestone", patch(targetPath, map[string]any{"review": nil}), http.StatusOK)
	row = read()
	assertTimes("read after the target milestone was removed", row, earlier)
	if detail = row.WaitsFor.MilestoneDetails[1]; detail.Ref != ref || !detail.Missing || detail.Name != nil || detail.ExpectedAt != nil {
		t.Fatalf("the missing reference was dropped or kept stale fields: %+v", detail)
	}
}

type milestoneTargetReadCount struct {
	queries atomic.Int32
}

func (count *milestoneTargetReadCount) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "member.from_id = named.ref") {
		count.queries.Add(1)
	}
	return ctx
}

func (*milestoneTargetReadCount) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestMilestoneCrossIssueWaitReadsChangedChainsOneLayerAtATime(t *testing.T) {
	t.Parallel()
	const milestones, depth = 30, 3
	count := &milestoneTargetReadCount{}
	tour := testserver.NewRouteTourTracing(t, count)
	owner := tour.Issue(t)
	writeLayer := func(issue, target string) *httptest.ResponseRecorder {
		rows := make(map[string]map[string]any, milestones)
		for i := range milestones {
			id := fmt.Sprintf("m%02d", i)
			row := map[string]any{"name": "Milestone " + id}
			if target != "" {
				row["waits_for"] = waitsForMilestones(target + "/" + id)
			}
			rows[id] = row
		}
		response := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"milestones": rows}, "alice")
		apitest.WantStatus(t, "write 30 milestones on "+issue, response, http.StatusOK)
		return response
	}
	var target string
	for range depth {
		layer := tour.Issue(t).Key
		writeLayer(layer, target)
		target = layer
	}

	count.queries.Store(0)
	response := writeLayer(owner.Key, target)
	row := crossIssueMilestone(t, response, "m00")
	if !slices.Equal(row.WaitsFor.Milestones, []string{target + "/m00"}) {
		t.Fatalf("the first milestone lost its wait: %+v", row.WaitsFor)
	}
	if got := count.queries.Load(); got != depth {
		t.Fatalf("writing %d milestone waits through %d layers read targets in %d statements, want %d", milestones, depth, got, depth)
	}
	t.Logf("%d independent milestone waits read %d layers in %d target statements", milestones, depth, count.queries.Load())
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
	if refused.Code == http.StatusOK {
		t.Fatalf("the visible cycle was accepted: %s", refused.Body)
	}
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
	retained := patch(b.Key, "alice", map[string]any{"waits_for": waitsForMilestones(aRef)})
	if retained.Code == http.StatusOK {
		t.Fatalf("the existing visible cycle was accepted: %s", retained.Body)
	}
	apitest.RequireRefused(t, retained, http.StatusConflict, "ISSUE_CYCLE")
	if !strings.Contains(retained.Body.String(), secretRef) {
		t.Fatalf("resubmitting the wait did not name the now visible cycle: %s", retained.Body)
	}
	milestoneChange(t, patch(tour.IssueIn(t, visibleProject).Key, "alice",
		map[string]any{"name": "An independent wait", "waits_for": waitsForMilestones(aRef)}), "work")
	milestoneChange(t, patch(a.Key, reader, map[string]any{"waits_for": waitsForMilestones()}), "work")
	if row = crossIssueMilestone(t, read(a.Key, "alice"), "work"); !slices.Equal(row.WaitsFor.Milestones, []string{secretRef}) {
		t.Fatalf("replacing visible waits dropped a private one: %+v", row.WaitsFor)
	}
}

func TestMilestoneCrossIssueWaitDoesNotReplayANowHiddenCycle(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	source, first := tour.Issue(t), tour.Issue(t)
	project := tour.Project(t)
	hidden := tour.IssueIn(t, project)
	sourceRef, firstRef, hiddenRef := source.Key+"/work", first.Key+"/work", hidden.Key+"/work"
	makeMilestone := func(key string, waits ...string) {
		t.Helper()
		milestoneChange(t, apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v2/issues/"+key,
			milestonePatch("work", map[string]any{"name": "Prepare the release", "waits_for": waitsForMilestones(waits...)}),
			"alice"), "work")
	}
	makeMilestone(source.Key)
	makeMilestone(hidden.Key, sourceRef)
	makeMilestone(first.Key, hiddenRef)
	send := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, tour.Handler, http.MethodPatch, "/api/v2/issues/"+source.Key,
			milestonePatch("work", map[string]any{"waits_for": waitsForMilestones(firstRef)}), "bob", "wait-for-review")
	}
	refused := send()
	apitest.RequireRefused(t, refused, http.StatusConflict, "ISSUE_CYCLE")
	if !strings.Contains(refused.Body.String(), hiddenRef) {
		t.Fatalf("the visible cycle did not name its intermediate milestone: %s", refused.Body)
	}

	testserver.MakeDependencyNoticeProjectPrivate(t, tour, project)
	answer := send()
	if strings.Contains(answer.Body.String(), hidden.Key) {
		t.Fatalf("retry exposed the now-hidden circle: %s", answer.Body)
	}
	written := crossIssueMilestone(t, answer, "work")
	if apitest.Replayed(answer) || !slices.Equal(written.WaitsFor.Milestones, []string{firstRef}) {
		t.Fatalf("the retry should check and store the currently visible wait: %s", answer.Body)
	}
}

type milestoneTargetGate struct {
	*statementGate
	ref string
}

func (g *milestoneTargetGate) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !g.armed.Load() || !strings.Contains(data.SQL, g.fragment) || len(data.Args) < 3 {
		return ctx
	}
	refs, _ := data.Args[2].([]string)
	if !slices.Contains(refs, g.ref) {
		return ctx
	}
	return g.statementGate.TraceQueryStart(ctx, conn, data)
}

func TestMilestoneCrossIssueWaitDoesNotMixVisibilityWhenNamingACircle(t *testing.T) {
	t.Parallel()
	gate := &milestoneTargetGate{statementGate: newStatementGate("member.from_id = ")}
	tour := testserver.NewRouteTourTracing(t, gate)
	source, first := tour.Issue(t), tour.Issue(t)
	beforeProject, afterProject := tour.Project(t), tour.Project(t)
	before, after := tour.IssueIn(t, beforeProject), tour.IssueIn(t, afterProject)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, afterProject)
	patch := func(issue, who string, fields map[string]any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v2/issues/"+issue, milestonePatch("work", fields), who)
	}
	sourceRef, firstRef, beforeRef, afterRef := source.Key+"/work", first.Key+"/work", before.Key+"/work", after.Key+"/work"
	milestoneChange(t, patch(source.Key, "alice", map[string]any{"name": "Publish"}), "work")
	milestoneChange(t, patch(after.Key, "alice", map[string]any{"name": "Review", "waits_for": waitsForMilestones(sourceRef)}), "work")
	milestoneChange(t, patch(before.Key, "alice", map[string]any{"name": "Prototype", "waits_for": waitsForMilestones(afterRef)}), "work")
	milestoneChange(t, patch(first.Key, "alice", map[string]any{"name": "Start", "waits_for": waitsForMilestones(beforeRef)}), "work")

	gate.ref = afterRef
	release := sync.OnceFunc(func() { close(gate.release) })
	defer release()
	gate.armed.Store(true)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- patch(source.Key, "bob", map[string]any{"waits_for": waitsForMilestones(firstRef)}) }()
	testwait.Receive(t, "the traversal to reach the currently hidden issue", gate.started)
	apitest.SeedExec(t, tour.Database, "switch which project the writer can see in one commit", `
		update projects set visibility = case key when $1 then 'private' else 'public' end
		where key in ($1, $2)`, beforeProject, afterProject)
	release()
	response := testwait.Receive(t, "the cycle check after the access switch", answer)
	row := crossIssueMilestone(t, response, "work")
	if !slices.Equal(row.WaitsFor.Milestones, []string{firstRef}) ||
		strings.Contains(response.Body.String(), before.Key) || strings.Contains(response.Body.String(), after.Key) {
		t.Fatalf("expected the direct wait without any hidden path: %s", response.Body)
	}
}

func TestMilestoneCrossIssueWaitTakeoverVersionsAnAbandonedLegacyKey(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	owner, target := tour.Issue(t), tour.Issue(t)
	ownerPath, targetPath := "/api/v2/issues/"+owner.Key, "/api/v2/issues/"+target.Key
	ref := target.Key + "/review"
	milestoneChange(t, apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, targetPath,
		milestonePatch("review", map[string]any{"name": "Review"}), "alice"), "review")
	milestoneChange(t, apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, ownerPath,
		milestonePatch("publish", map[string]any{"name": "Publish", "waits_for": waitsForMilestones(ref)}), "alice"), "publish")
	for _, name := range []string{"plain", "invocation"} {
		t.Run(name, func(t *testing.T) {
			key := "abandoned-" + name
			send := func() *httptest.ResponseRecorder {
				r := apitest.NewDispatchRequest(t, http.MethodPatch, ownerPath, milestonePatch("publish", map[string]any{"order": 1}), "alice")
				r.Header.Set(contracts.IdempotencyKeyHeader, key)
				if name == "invocation" {
					r.Header.Set(contracts.DispatchInvocationIDHeader, "legacy-invocation")
					r.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
				}
				response := httptest.NewRecorder()
				tour.Handler.ServeHTTP(response, r)
				return response
			}
			apitest.WantStatus(t, "create the keyed reply", send(), http.StatusOK)
			const keyMatch = ` where idempotency_key = $1 or idempotency_key like '%/' || $1`
			apitest.SeedExec(t, tour.Database, "restore the claim an earlier build abandoned", `
				update request_keys set request_digest = split_part(request_digest, ':', 2),
					status = null, headers = null, response = null, recovery = null,
					committed_at = null, leased_at = now() - interval '2 minutes'`+keyMatch, key)
			response := send()
			row := crossIssueMilestone(t, response, "publish")
			if apitest.Replayed(response) || !slices.Equal(row.WaitsFor.Milestones, []string{ref}) {
				t.Fatalf("expected the takeover to write a new reply with the qualified target: %s", response.Body)
			}
			var digest string
			var attempt int
			if err := tour.Database.Pool.QueryRow(t.Context(), `select request_digest, attempt from request_keys`+keyMatch, key).Scan(&digest, &attempt); err != nil {
				t.Fatal(err)
			}
			if attempt != 2 || !strings.HasPrefix(digest, "milestone-waits-v1:") {
				t.Fatalf("attempt %d, digest %q. The earlier build could replay the takeover's reply", attempt, digest)
			}
		})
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
	const visibleTime = "2039-12-09T01:00:00Z"
	const visibleID = "prepare"
	milestoneChange(t, apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, ownerPath, milestonePatch(visibleID,
		map[string]any{"name": "Prepare the release", "expected_at": visibleTime}), "alice"), visibleID)
	milestoneChange(t, apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, targetPath, milestonePatch("review",
		map[string]any{"name": secret, "expected_at": hiddenTime}), "alice"), "review")
	body := milestonePatch("publish", map[string]any{"name": "Publish", "waits_for": waitsForMilestones(target.Key+"/review", visibleID)})
	const key = "write-before-target-becomes-private"
	send := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, tour.Handler, http.MethodPatch, ownerPath, body, "bob", key)
	}
	before := crossIssueMilestone(t, send(), "publish")
	if before.WaitsUntil == nil || before.WaitsUntil.Format(time.RFC3339) != hiddenTime {
		t.Fatalf("expected a visible target before it became private: %+v", before)
	}
	var digest string
	if err := tour.Database.Pool.QueryRow(t.Context(), `select request_digest from request_keys where idempotency_key = $1`, key).Scan(&digest); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(digest, "milestone-waits-v1:") {
		t.Fatal("an earlier server could replay a reply that names a now-private target")
	}
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, targetProject)
	replay := send()
	if !apitest.Replayed(replay) {
		t.Fatalf("expected a saved reply: %s", replay.Body)
	}
	read := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, ownerPath+milestoneInclude, nil, "bob")
	wantVisible := func(row readCrossIssueMilestone) {
		t.Helper()
		got := row.WaitsFor
		if got.OmittedMilestones != 1 || row.WaitsUntil == nil || row.WaitsUntil.Format(time.RFC3339) != visibleTime ||
			!slices.Equal(got.Milestones, []string{visibleID}) || len(got.MilestoneDetails) != 1 ||
			got.MilestoneDetails[0].Ref != visibleID || got.MilestoneDetails[0].Name == nil ||
			*got.MilestoneDetails[0].Name != "Prepare the release" {
			t.Errorf("expected the visible wait and one omission: %+v", row)
		}
	}
	written := apitest.DecodeBody[struct {
		Change map[string]readCrossIssueMilestone `json:"milestones_change"`
	}](t, replay)
	wantVisible(written.Change["publish"])
	for _, response := range []*httptest.ResponseRecorder{read, replay} {
		wantVisible(crossIssueMilestone(t, response, "publish"))
		for _, value := range []string{target.Key, secret, hiddenTime} {
			if strings.Contains(response.Body.String(), value) {
				t.Errorf("hidden target data remained in the response: %s", response.Body)
			}
		}
	}
}

func TestMilestoneCrossIssueWaitReadsTargetFactsUnderTheirOwnVisibility(t *testing.T) {
	t.Parallel()
	gate := newStatementGate("member.from_id = ")
	tour := testserver.NewRouteTourTracing(t, gate)
	owner, targetProject := tour.Issue(t), tour.Project(t)
	target := tour.IssueIn(t, targetProject)
	targetPath := "/api/v2/issues/" + target.Key
	ownerPath := "/api/v2/issues/" + owner.Key
	patch := func(path, id, who string, fields map[string]any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, path, milestonePatch(id, fields), who)
	}
	milestoneChange(t, patch(targetPath, "review", "alice", map[string]any{"name": "Public review"}), "review")
	milestoneChange(t, patch(ownerPath, "publish", "bob",
		map[string]any{"name": "Publish", "waits_for": waitsForMilestones(target.Key + "/review")}), "publish")
	release := sync.OnceFunc(func() { close(gate.release) })
	defer release()
	gate.armed.Store(true)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- patch(ownerPath, "publish", "bob", map[string]any{"name": "Publish the result"}) }()
	testwait.Receive(t, "the target lookup to start", gate.started)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, targetProject)
	const secret = "A name published only after the project went private"
	milestoneChange(t, patch(targetPath, "review", "alice", map[string]any{"name": secret}), "review")
	release()
	response := testwait.Receive(t, "the milestone edit to answer", answer)
	got := crossIssueMilestone(t, response, "publish")
	if got.WaitsFor.OmittedMilestones != 1 || len(got.WaitsFor.MilestoneDetails) != 0 ||
		strings.Contains(response.Body.String(), secret) || strings.Contains(response.Body.String(), target.Key) {
		t.Fatalf("the milestone edit returned a target whose visibility ended before the read: %s", response.Body)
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
	first := make(chan *httptest.ResponseRecorder, 1)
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
	reverse := map[string]any{"waits_for": waitsForMilestones(a.Key + "/work")}
	request := apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v2/issues/"+b.Key, milestonePatch("work", reverse), "alice")
	request = request.WithContext(store.WithTurnWait(request.Context(), 250*time.Millisecond))
	blocked := tour.Serve(request)
	if blocked.Code == http.StatusOK {
		t.Fatalf("the second wait was accepted while the first was held: %s", blocked.Body)
	}
	apitest.RequireRefused(t, blocked, http.StatusTooManyRequests, "EDIT_QUEUE_FULL")
	release()
	apitest.WantStatus(t, "first concurrent wait", testwait.Receive(t, "the first wait", first), http.StatusOK)
	refused := patch(b.Key, reverse)
	apitest.RequireRefused(t, refused, http.StatusConflict, "ISSUE_CYCLE")
}
