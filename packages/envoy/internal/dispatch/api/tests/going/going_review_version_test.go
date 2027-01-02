//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

const (
	reviewedNotes = "# Notes\n\nThe ferry leaves at nine.\n"
	movedNotes    = "# Notes\n\nThe ferry leaves at ten.\n"
)

type reviewedDocument struct {
	w     testserver.CommandWitness
	issue string
	id    string
}

func newReviewedDocument(t *testing.T, w testserver.CommandWitness, ask bool) reviewedDocument {
	t.Helper()
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry schedule")
	d := reviewedDocument{w: w, issue: issue, id: apitest.UploadDocument(t, w.Alice, "/api/v1/issues/"+issue, "notes.md", reviewedNotes).Artifact.ID}
	if ask {
		apitest.RequestApproval(t, w.Handler, d.id)
	}
	return d
}

func (d reviewedDocument) move(t *testing.T) {
	t.Helper()
	apitest.UploadDocument(t, d.w.Alice, "/api/v1/issues/"+d.issue, "notes.md", movedNotes)
}

func (d reviewedDocument) change(t *testing.T) agentwire.PlanChange {
	t.Helper()
	return apitest.CommandCall(t, http.MethodPost, "/api/v2/artifacts/"+d.id+"/reviews", map[string]any{"state": "approved"})
}

func (d reviewedDocument) reviews(t *testing.T) []int {
	t.Helper()
	var versions []int
	for _, review := range d.w.Reviews(t, d.id) {
		versions = append(versions, review.Version)
	}
	return versions
}

func shownReviewVersion(row goingplan.Row) (int, bool) {
	for _, value := range row.Values {
		var version int
		if value.In == "body" && value.Name == "version" && !value.Editable && json.Unmarshal(value.Value, &version) == nil {
			return version, true
		}
	}
	return 0, false
}

func requireShowsReviewVersion(t *testing.T, stage string, row goingplan.Row, want int) {
	t.Helper()
	if version, shown := shownReviewVersion(row); !shown || version != want || !strings.Contains(row.Says, "version "+strconv.Itoa(want)) {
		t.Fatalf("%s: the review row says %q with values %+v, want it to show version %d, which the person cannot change", stage, row.Says, row.Values, want)
	}
}

// TestAReviewRowShowsTheVersionItRecords: a plan reviews a document that no request names, one
// that an open approval request names, and one whose open request names an older version than its
// latest, as a version written straight into its table leaves it. The row shows the version the
// review records, and the person cannot change it; the approved row records that version.
func TestAReviewRowShowsTheVersionItRecords(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ask, older bool
	}{"no_request": {}, "an_open_request": {ask: true}, "a_request_on_an_older_version": {ask: true, older: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			d := newReviewedDocument(t, w, tc.ask)
			if tc.older {
				apitest.SeedExec(t, w.Db, "write version 2 as an older build would", `insert into artifact_versions (artifact_id, number, markdown, authors)
					select artifact_id, 2, markdown, authors from artifact_versions where artifact_id = $1 and number = 1`, d.id)
			}
			path, client := w.Propose(t, "Approve the notes", d.change(t))
			plan := w.ReadPlan(t, path)
			requireShowsReviewVersion(t, "the plan", plan.Rows[0], 1)
			apitest.RequireCommandStatus(t, "approve the review", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
			if got := d.reviews(t); !slices.Equal(got, []int{1}) {
				t.Fatalf("the document holds reviews of versions %v, want the one of version 1 that its row showed", got)
			}
		})
	}
}

// TestAReviewWhoseDocumentMovesBeforeItsApprovalWaitsWithTheNewVersion: a new version of the
// document arrives after the plan showed its review. The approval of the plan as it was shown
// writes nothing and releases nothing: the row shows the new version and waits, and its approval
// records that version.
func TestAReviewWhoseDocumentMovesBeforeItsApprovalWaitsWithTheNewVersion(t *testing.T) {
	t.Parallel()
	for name, ask := range map[string]bool{"no_request": false, "an_open_request": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			d := newReviewedDocument(t, w, ask)
			path, client := w.Propose(t, "Approve the notes", d.change(t))
			shown := w.ReadPlan(t, path)
			requireShowsReviewVersion(t, "the plan", shown.Rows[0], 1)
			d.move(t)
			tick := apitest.CommandTick{Row: 0, Tick: true}
			if res := w.Review(t, path, shown, tick); res.Code != http.StatusOK && res.Code != http.StatusConflict {
				t.Fatalf("the approval of the plan as it was shown answered %d %s", res.Code, res.Body)
			}
			fresh := w.ReadPlan(t, path)
			if fresh.State != "waiting" || fresh.Rows[0].State != "waiting" || fresh.Version == shown.Version {
				t.Fatalf("after the new version the plan is %s with its row %s, want a new plan whose row waits", fresh.State, fresh.Rows[0].State)
			}
			requireShowsReviewVersion(t, "the plan after the new version", fresh.Rows[0], 2)
			if got := d.reviews(t); len(got) != 0 {
				t.Fatalf("the document holds reviews of versions %v before the person approved the new version, want none", got)
			}
			apitest.RequireCommandStatus(t, "approve the review of the new version", w.Review(t, path, fresh, tick), http.StatusOK)
			apitest.ApplyCommandRows(t, client, fresh.Run, []int{0})
			if got := d.reviews(t); !slices.Equal(got, []int{2}) {
				t.Fatalf("the document holds reviews of versions %v, want the one of version 2 that the person approved", got)
			}
		})
	}
}

// TestAReviewWhoseDocumentMovesAfterItsLastCheckRecordsNothingAndWaitsWithTheNewVersion: the new
// version arrives after the write checked the document and before the route records the review.
// The route refuses 409 REVIEW_VERSION_MOVED and records nothing, and the row shows the new version
// and waits. Approved again, it records that version under a key of its own.
func TestAReviewWhoseDocumentMovesAfterItsLastCheckRecordsNothingAndWaitsWithTheNewVersion(t *testing.T) {
	t.Parallel()
	for name, ask := range map[string]bool{"no_request": false, "an_open_request": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			d := newReviewedDocument(t, w, ask)
			path, client := w.Propose(t, "Approve the notes", d.change(t))
			tick := apitest.CommandTick{Row: 0, Tick: true}
			apitest.RequireCommandStatus(t, "approve the review", w.Review(t, path, w.ReadPlan(t, path), tick), http.StatusOK)
			id := apitest.RunIDOf(path)
			run, step := apitest.ClaimCommandRows(t, client, id, []int{0})
			var moved atomic.Bool
			observe := func(_ context.Context, item string) {
				if item == "/api/v2/artifacts/"+d.id+"/reviews" && moved.CompareAndSwap(false, true) {
					d.move(t)
				}
			}
			w.Server.Hooks.SetAfterGoingObserve(observe)
			row := run.Rows[0]
			_, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
				Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
			if !moved.Load() {
				t.Fatal("the write never reached the point after its last check")
			}
			apitest.RequireAgentCode(t, err, apicode.AgentRowWaits.FrameName())
			if got := d.reviews(t); len(got) != 0 {
				t.Fatalf("the document holds reviews of versions %v after the version moved under the write, want none", got)
			}
			var status int
			var answer string
			if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(status, 0), coalesce(convert_from(response, 'UTF8'), '') from request_keys
				where idempotency_key like 'going.' || $1 || '.%'`, id).Scan(&status, &answer); err != nil ||
				status != http.StatusConflict || !strings.Contains(answer, apicode.ReviewVersionMoved.Name()) {
				t.Fatalf("the route answered %d %s (%v), want its 409 %s", status, answer, err, apicode.ReviewVersionMoved.Name())
			}
			fresh := w.ReadPlan(t, path)
			if fresh.State != "waiting" || fresh.Rows[0].State != "waiting" {
				t.Fatalf("after the refused write the plan is %s with its row %s, want both waiting", fresh.State, fresh.Rows[0].State)
			}
			requireShowsReviewVersion(t, "the plan after the refused write", fresh.Rows[0], 2)
			w.Server.Hooks.SetAfterGoingObserve(nil)
			apitest.RequireCommandStatus(t, "approve the review of the new version", w.Review(t, path, fresh, tick), http.StatusOK)
			again := testserver.CommandCallRun{W: w, Id: id, Path: path, Client: client}
			again.Run, again.Step = apitest.ClaimCommandRows(t, client, id, []int{0})
			if answer := again.CarryOut(t, again.Step); answer.Status != http.StatusCreated {
				t.Fatalf("the review approved again answered %d %s, want it recorded", answer.Status, answer.Body)
			}
			if got := d.reviews(t); !slices.Equal(got, []int{2}) {
				t.Fatalf("the document holds reviews of versions %v, want the one of version 2 that the person approved", got)
			}
		})
	}
}

// TestAReviewSentAgainAfterALostLandingSendsTheSameCallAndRecordsOneReview: the review is recorded
// and its landing is lost, as a crash between the two would leave it. Sent again, the row sends
// the same body under the same key, so the route answers the review it recorded and the document
// holds one review.
func TestAReviewSentAgainAfterALostLandingSendsTheSameCallAndRecordsOneReview(t *testing.T) {
	t.Parallel()
	for name, ask := range map[string]bool{"no_request": false, "an_open_request": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			d := newReviewedDocument(t, w, ask)
			path, client := w.Propose(t, "Approve the notes", d.change(t))
			plan := w.ReadPlan(t, path)
			requireShowsReviewVersion(t, "the plan", plan.Rows[0], 1)
			apitest.RequireCommandStatus(t, "approve the review", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			id := apitest.RunIDOf(path)
			c := testserver.CommandCallRun{W: w, Issue: d.issue, Id: id, Path: path, Client: client}
			c.Run, c.Step = apitest.ClaimCommandRows(t, client, id, []int{0})
			if answer := c.CarryOut(t, c.Step); answer.Status != http.StatusCreated {
				t.Fatalf("the approved review answered %d %s", answer.Status, answer.Body)
			}
			c.LoseLanding(t, "approved")
			if answer := c.CarryOut(t, c.Step+1); answer.Status != http.StatusCreated {
				t.Fatalf("the review sent again after its landing was lost answered %d %s, want the route's answer of the first", answer.Status, answer.Body)
			}
			if got := d.reviews(t); !slices.Equal(got, []int{1}) {
				t.Fatalf("the document holds reviews of versions %v, want the one review of version 1", got)
			}
			if keys := apitest.CountRows(t, w.Db, `select count(*) from request_keys where idempotency_key like 'going.' || $1 || '.%'`, id); keys != 1 {
				t.Fatalf("the two sends used %d request keys, want the one key of the first", keys)
			}
		})
	}
}

// TestAReviewAfterAnEditOfItsDocumentInTheSamePlanWaitsWithTheEditsVersion: a plan edits a document
// and then reviews it. The edit writes a new version at once, so the review row, carried out right
// after the edit, shows the edit's version and waits for the person rather than record the text
// without the edit.
func TestAReviewAfterAnEditOfItsDocumentInTheSamePlanWaitsWithTheEditsVersion(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(t *testing.T, f testserver.CommandDocumentFixture) agentwire.PlanChange{
		"a_block_edit": func(t *testing.T, f testserver.CommandDocumentFixture) agentwire.PlanChange { return f.EditChange(t) },
		"an_edit_by_ops": func(t *testing.T, f testserver.CommandDocumentFixture) agentwire.PlanChange {
			return apitest.CommandCall(t, http.MethodPost, "/api/v2/artifacts/"+f.Artifact+"/edits", map[string]any{
				"ops": []map[string]string{apitest.ReplaceOp("North gate opens at eight.", "North gate opens at nine.")}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			f := testserver.SeedCommandDocument(t, w)
			review := apitest.CommandCall(t, http.MethodPost, "/api/v2/artifacts/"+f.Artifact+"/reviews", map[string]any{"state": "approved"})
			path, client := w.Propose(t, "Edit the spec and approve it", edit(t, f), review)
			plan := w.ReadPlan(t, path)
			ticks := []apitest.CommandTick{{Row: 0, Tick: true}, {Row: 1, Tick: true}}
			apitest.RequireCommandStatus(t, "approve the edit and the review", w.Review(t, path, plan, ticks...), http.StatusOK)
			run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0, 1})
			call := func(at, key int) (agentwire.CallAnswer, error) {
				row := run.Rows[at]
				return client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: key,
					Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
			}
			if answer, err := call(0, 1); err != nil || answer.Status != http.StatusOK {
				t.Fatalf("the edit answered %d %s (%v), want it written", answer.Status, answer.Body, err)
			}
			latest := f.Document(t).Version
			_, err := call(1, 2)
			got := w.Reviews(t, f.Artifact)
			fresh := w.ReadPlan(t, path)
			version, shown := shownReviewVersion(fresh.Rows[1])
			t.Logf("right after the edit the latest version is %d; the review row then answered %v, is %s showing version %d (%t), and the document holds reviews %+v",
				latest, err, fresh.Rows[1].State, version, shown, got)
			if latest != 2 {
				t.Fatalf("right after the edit answered the document's latest version is %d, want the edit's version 2 at once", latest)
			}
			requireShowsReviewVersion(t, "the plan", plan.Rows[1], 1)
			apitest.RequireAgentCode(t, err, apicode.AgentRowWaits.FrameName())
			if len(got) != 0 {
				t.Fatalf("the review carried out after the edit recorded %+v, want nothing before the person approves the edit's version", got)
			}
			if fresh.Rows[1].State != "waiting" {
				t.Fatalf("the review row is %s after the edit, want it waiting", fresh.Rows[1].State)
			}
			requireShowsReviewVersion(t, "the plan after the edit", fresh.Rows[1], 2)
		})
	}
}

// TestAutoReviewLeavesAReviewRowToItsPersonWhateverItsVersionDoes: in Auto-review the bar never
// writes a review on its own judgment, since a review is the person's own act: the row waits for
// the person and is not released. After the person approves it and a new version arrives, the
// write records nothing, and the row shows the new version and waits for the person again, still
// judged as a row that always waits, never passed by Auto-review.
func TestAutoReviewLeavesAReviewRowToItsPersonWhateverItsVersionDoes(t *testing.T) {
	t.Parallel()
	w, judge := testserver.NewAutoReviewWitness(t, map[string]string{"row_0": "yes"})
	w.SaveMode(t, w.Alice, goingrun.ModeAutoReview)
	d := newReviewedDocument(t, w, false)
	r := w.ProposeReviewed(t, "approve the notes", d.change(t))
	if got := r.Released(); len(got) != 0 {
		t.Fatalf("Auto-review released rows %v, want the review left to the person", got)
	}
	if asked := judge.Questions(); slices.Contains(asked, "row_0") {
		t.Fatalf("the judgment was asked about the review row (%v), want it never asked about a person's own act", asked)
	}
	plan := w.ReadPlan(t, r.Path)
	if review := apitest.ReviewOf(t, plan.Rows[0]); review.Outcome != goingplan.ReviewWaits || review.Reason != apiMoveGoing.ReviewAlwaysWaitsForTest {
		t.Fatalf("Auto-review judged the review row %+v, want it waiting for the person always", review)
	}
	requireShowsReviewVersion(t, "the plan", plan.Rows[0], 1)
	apitest.RequireCommandStatus(t, "the person approves the review", w.Review(t, r.Path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, r.Client, r.Request.Run, []int{0})
	d.move(t)
	row := run.Rows[0]
	_, err := r.Client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	apitest.RequireAgentCode(t, err, apicode.AgentRowWaits.FrameName())
	if got := d.reviews(t); len(got) != 0 {
		t.Fatalf("the document holds reviews of versions %v after the version moved, want none", got)
	}
	fresh := w.ReadPlan(t, r.Path)
	if fresh.Rows[0].State != "waiting" || fresh.Rows[0].Review == nil || fresh.Rows[0].Review.Outcome == goingplan.ReviewPassed {
		t.Fatalf("after the version moved the review row is %s judged %+v, want it waiting for the person", fresh.Rows[0].State, fresh.Rows[0].Review)
	}
	requireShowsReviewVersion(t, "the plan after the version moved", fresh.Rows[0], 2)
}

// TestAnApprovalRequestAnsweredByAPlanApprovesOnlyTheVersionItsQuestionShowed: a plan answers an
// open approval request with Approve, and its row quotes the request's question, which names
// version 1. A new version then renews the request. The approved answer records no review and
// leaves the request open, so the person approves no version but the one the row showed them.
func TestAnApprovalRequestAnsweredByAPlanApprovesOnlyTheVersionItsQuestionShowed(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	d := newReviewedDocument(t, w, false)
	ask := apitest.RequestApproval(t, w.Handler, d.id)
	path, client := w.Propose(t, "Approve the notes", apitest.CommandCall(t, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state",
		map[string]any{"state": "answered", "selected": []string{"Approve"}, "expected_edited_at": nil}))
	plan := w.ReadPlan(t, path)
	if !strings.Contains(plan.Rows[0].Says, "version 1") {
		t.Fatalf("the answer row says %q, want the question that names version 1", plan.Rows[0].Says)
	}
	apitest.RequireCommandStatus(t, "approve the answer", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	d.move(t)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	fresh := w.ReadPlan(t, path)
	t.Logf("after the new version the answer answered %d %s (%v); the row is %s and says %q", answer.Status, answer.Body, err, fresh.Rows[0].State, fresh.Rows[0].Says)
	if got := d.reviews(t); len(got) != 0 {
		t.Fatalf("the document holds reviews of versions %v after the answer of the request that named version 1, want none", got)
	}
	if read := w.ReadAsk(t, ask.ID); read.State != "open" {
		t.Fatalf("the request is %s after the answer of its older question, want it open", read.State)
	}
}

type twoDocuments struct {
	w            testserver.CommandWitness
	issue        string
	spec         string
	verification string
}

func newTwoDocuments(t *testing.T, w testserver.CommandWitness) twoDocuments {
	t.Helper()
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry schedule")
	created := apitest.CreateIssueRequest(t, w.Alice, map[string]any{
		"project": apitest.CommandWitnessProject, "title": "Ferry rules", "spec": "# Spec\n\nThe ferry leaves at nine.\n"})
	apitest.RequireCommandStatus(t, "create the issue of the spec", created, http.StatusCreated)
	issue := apitest.DecodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created)
	d := twoDocuments{w: w, issue: issue.Key, spec: issue.PrimaryArtifactID,
		verification: apitest.UploadDocument(t, w.Alice, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n").Artifact.ID}
	apitest.RequestApprovalWithVerification(t, w.Handler, d.spec)
	return d
}

func (d twoDocuments) moveVerification(t *testing.T) {
	t.Helper()
	apitest.UploadDocument(t, d.w.Alice, "/api/v1/issues/"+d.issue, "verification.md", "# Verification\n\nTwo.\n")
	handed := apitest.SessionRequest(t, d.w.Handler, http.MethodPost, "/api/v2/artifacts/"+d.spec+"/approval-requests",
		map[string]any{"actor": apitest.SessionActor(), "summary": "Adds the second check."})
	apitest.RequireCommandStatus(t, "hand the request of both back", handed, http.StatusCreated)
}

func (d twoDocuments) reviews(t *testing.T) map[string][]int {
	t.Helper()
	held := map[string][]int{}
	for name, id := range map[string]string{"spec.md": d.spec, "verification.md": d.verification} {
		for _, review := range d.w.Reviews(t, id) {
			held[name] = append(held[name], review.Version)
		}
	}
	return held
}

func requireNamesEachDocument(t *testing.T, stage string, row goingplan.Row, want map[string]int) {
	t.Helper()
	for _, value := range row.Values {
		var documents []struct {
			Name    string `json:"name"`
			Version int    `json:"version"`
		}
		if value.In != "body" || value.Name != "documents" || value.Editable || json.Unmarshal(value.Value, &documents) != nil {
			continue
		}
		named := map[string]int{}
		for _, document := range documents {
			named[document.Name] = document.Version
		}
		if maps.Equal(named, want) && value.Shown == fmt.Sprintf("spec.md version %d, verification.md version %d", want["spec.md"], want["verification.md"]) &&
			strings.Contains(row.Says, value.Shown) {
			return
		}
	}
	t.Fatalf("%s: the review row says %q with values %+v, want it to name each document of the request at its version %v, which the person cannot change",
		stage, row.Says, row.Values, want)
}

// TestAReviewOfARequestOfTwoDocumentsShowsSendsAndWaitsOnTheVersionOfEach: an open request names
// the spec and its Verification document, and its approval records a review of each. The review
// row names both documents with their versions. A new version of the Verification document, handed
// back to the person, arrives after the person approved the row, or after the write checked the
// documents and before the route records the reviews: the write records nothing, the row names the
// new version and waits, and approved again it records each document at the version its row named.
func TestAReviewOfARequestOfTwoDocumentsShowsSendsAndWaitsOnTheVersionOfEach(t *testing.T) {
	t.Parallel()
	for name, afterCheck := range map[string]bool{"after_the_approval": false, "after_its_last_check": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			d := newTwoDocuments(t, w)
			path, client := w.Propose(t, "Approve the spec", apitest.CommandCall(t, http.MethodPost, "/api/v2/artifacts/"+d.spec+"/reviews", map[string]any{"state": "approved"}))
			plan := w.ReadPlan(t, path)
			tick := apitest.CommandTick{Row: 0, Tick: true}
			apitest.RequireCommandStatus(t, "approve the review", w.Review(t, path, plan, tick), http.StatusOK)
			id := apitest.RunIDOf(path)
			run, step := apitest.ClaimCommandRows(t, client, id, []int{0})
			var moved atomic.Bool
			if afterCheck {
				w.Server.Hooks.SetAfterGoingObserve(func(_ context.Context, item string) {
					if item == "/api/v2/artifacts/"+d.spec+"/reviews" && moved.CompareAndSwap(false, true) {
						d.moveVerification(t)
					}
				})
			} else {
				d.moveVerification(t)
				moved.Store(true)
			}
			row := run.Rows[0]
			answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
				Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
			w.Server.Hooks.SetAfterGoingObserve(nil)
			if !moved.Load() {
				t.Fatal("the write never reached the point after its last check")
			}
			if got := d.reviews(t); len(got) != 0 {
				t.Fatalf("after verification.md moved to version 2 the approved row answered %d %s (%v) and the documents hold reviews %v; want none, since the row said %q",
					answer.Status, answer.Body, err, got, plan.Rows[0].Says)
			}
			apitest.RequireAgentCode(t, err, apicode.AgentRowWaits.FrameName())
			if afterCheck {
				var status int
				var refusal string
				if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(status, 0), coalesce(convert_from(response, 'UTF8'), '') from request_keys
					where idempotency_key like 'going.' || $1 || '.%'`, id).Scan(&status, &refusal); err != nil ||
					status != http.StatusConflict || !strings.Contains(refusal, apicode.ReviewVersionMoved.Name()) {
					t.Fatalf("the route answered %d %s (%v), want its 409 %s", status, refusal, err, apicode.ReviewVersionMoved.Name())
				}
			}
			requireNamesEachDocument(t, "the plan", plan.Rows[0], map[string]int{"spec.md": 1, "verification.md": 1})
			fresh := w.ReadPlan(t, path)
			if fresh.State != "waiting" || fresh.Rows[0].State != "waiting" {
				t.Fatalf("after the new version the plan is %s with its row %s, want both waiting", fresh.State, fresh.Rows[0].State)
			}
			requireNamesEachDocument(t, "the plan after the new version", fresh.Rows[0], map[string]int{"spec.md": 1, "verification.md": 2})
			apitest.RequireCommandStatus(t, "approve the review of the new version", w.Review(t, path, fresh, tick), http.StatusOK)
			again := testserver.CommandCallRun{W: w, Id: id, Path: path, Client: client}
			again.Run, again.Step = apitest.ClaimCommandRows(t, client, id, []int{0})
			if answer := again.CarryOut(t, again.Step); answer.Status != http.StatusCreated {
				t.Fatalf("the review approved again answered %d %s, want it recorded", answer.Status, answer.Body)
			}
			if got, want := d.reviews(t), map[string][]int{"spec.md": {1}, "verification.md": {2}}; !maps.EqualFunc(got, want, slices.Equal) {
				t.Fatalf("the documents hold reviews %v, want %v, the versions the person approved", got, want)
			}
		})
	}
}
