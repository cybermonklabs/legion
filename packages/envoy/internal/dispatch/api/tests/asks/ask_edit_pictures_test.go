//go:build testhooks

package asks_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// dryRunEdit checks an edit of the session's ask as PATCH /api/v2/asks/{id} would, with dry_run=true.
func (rig pictureRig) dryRunEdit(t *testing.T, askID string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.SessionRequest(t, rig.handler, http.MethodPatch, "/api/v2/asks/"+askID+"?dry_run=true", body)
}

func requireQuestion(t *testing.T, what string, rig pictureRig, askID, want string) {
	t.Helper()
	if got := storedQuestion(t, rig.database, askID); got != want {
		t.Fatalf("%s: the ask stores %q, want %q", what, got, want)
	}
}

// An edit that names no pictures keeps the paragraph of pictures the ask was created with, after
// the new wording.
func TestAnAskEditThatNamesNoPicturesKeepsThem(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "Pictures kept")
	ridge := rig.upload(t, "ridge.png")
	askID := rig.ask(t, "Which ridge?", ridge)
	created := storedQuestion(t, rig.database, askID)
	paragraph, found := strings.CutPrefix(created, "Which ridge?\n\n")
	if !found || !strings.Contains(paragraph, "("+ridge.Ref+")") {
		t.Fatalf("the new ask stores %q, want its question and then a paragraph that shows %s", created, ridge.Ref)
	}

	apitest.RequireTaken(t, "reword the ask", rig.edit(t, askID, map[string]any{"question": "Which ridge now?"}), http.StatusOK)
	requireQuestion(t, "after a reword that names no pictures", rig, askID, "Which ridge now?\n\n"+paragraph)
}

// Pictures named by an edit replace the ask's pictures, after the new wording or, with no
// question, after the current wording.
func TestAnAskEditReplacesItsPicturesWithAndWithoutAQuestion(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "Pictures replaced")
	ridge, cliff := rig.upload(t, "ridge.png"), rig.upload(t, "cliff.png")
	replaced := rig.paragraphOf(t, cliff)
	for _, row := range []struct {
		name string
		edit map[string]any
		want string
	}{
		{"with a question", map[string]any{"question": "Which ridge now?", "pictures": []picture{cliff}}, "Which ridge now?\n\n" + replaced},
		{"without a question", map[string]any{"pictures": []picture{cliff}}, "Which ridge?\n\n" + replaced},
	} {
		t.Run(row.name, func(t *testing.T) {
			askID := rig.ask(t, "Which ridge?", ridge)
			apitest.RequireTaken(t, "replace the pictures", rig.edit(t, askID, row.edit), http.StatusOK)
			requireQuestion(t, "after the replacement", rig, askID, row.want)
		})
	}
}

// An empty list of pictures removes them, and a later edit of the reference alone does not bring
// them back.
func TestAClearedAsksPicturesStayClearedThroughAReferenceEdit(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "Pictures cleared")
	ridge := rig.upload(t, "ridge.png")
	askID := rig.ask(t, "Which ridge?", ridge)

	apitest.RequireTaken(t, "clear the pictures", rig.edit(t, askID, map[string]any{"pictures": []picture{}}), http.StatusOK)
	requireQuestion(t, "after the clear", rig, askID, "Which ridge?")

	target := "dispatch://" + rig.otherIssue(t, "The referenced issue")
	apitest.RequireTaken(t, "attach a reference", rig.edit(t, askID, map[string]any{"ref": target}), http.StatusOK)
	requireQuestion(t, "after the reference edit", rig, askID, "Which ridge?\n\nRef: "+target)
}

// A supplied picture that the new wording already shows is not shown again; the others follow the
// wording.
func TestAPictureTheWordingShowsIsShownOnce(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A picture shown once")
	ridge, cliff := rig.upload(t, "ridge.png"), rig.upload(t, "cliff.png")
	following := rig.paragraphOf(t, cliff)
	askID := rig.ask(t, "Which ridge?")
	wording := "Which ridge? This one: ![ridge.png](" + ridge.Ref + ")"

	apitest.RequireTaken(t, "reword with both pictures", rig.edit(t, askID, map[string]any{
		"question": wording, "pictures": []picture{ridge, cliff},
	}), http.StatusOK)
	requireQuestion(t, "after the reword", rig, askID, wording+"\n\n"+following)
	if shown := strings.Count(storedQuestion(t, rig.database, askID), ridge.Ref); shown != 1 {
		t.Fatalf("the ask shows %s %d times, want once", ridge.Ref, shown)
	}
}

// A block ask's pictures are its document's: each edit route and the edit's dry run refuse
// pictures, and uploads alone, before anything is stored.
func TestABlockAskRefusesPictures(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: 20 * time.Millisecond})
	issue, askID := apitest.SeedBlockAsk(t, handler, "A block ask's pictures", "decision", apitest.TransportAsk, "Which transport?")
	apitest.AwaitNoSettlementOwed(t, database)
	rig := pictureRig{handler: handler, database: database, key: issue.Key}
	ridge := rig.upload(t, "ridge.png")
	before := testserver.ReadBlockAsk(t, handler, askID).Question
	countArtifacts := func() int64 {
		return apitest.CountRows(t, database, `select count(*) from artifacts where issue_key = $1`, issue.Key)
	}
	artifacts := countArtifacts()

	actor := apitest.SessionActor()
	for _, row := range []struct {
		name   string
		method string
		path   string
		body   map[string]any
	}{
		{"PATCH /api/v1/asks/{id}", http.MethodPatch, "/api/v1/asks/" + askID, map[string]any{"pictures": []picture{ridge}, "actor": actor}},
		{"PATCH /api/v2/asks/{id}", http.MethodPatch, "/api/v2/asks/" + askID, map[string]any{"pictures": []picture{ridge}, "actor": actor}},
		{"the edit's dry run with pictures", http.MethodPatch, "/api/v2/asks/" + askID + "?dry_run=true", map[string]any{"pictures": []picture{ridge}, "actor": actor}},
		{"the edit's dry run with uploads alone", http.MethodPatch, "/api/v2/asks/" + askID + "?dry_run=true", map[string]any{"uploads": []any{plannedUpload("cliff.png")}, "actor": actor}},
	} {
		t.Run(row.name, func(t *testing.T) {
			refused := apitest.SessionRequest(t, handler, row.method, row.path, row.body)
			if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != apicode.AskBlockText.Name() {
				t.Fatalf("status=%d body=%s, want 400 %s", refused.Code, refused.Body.String(), apicode.AskBlockText.Name())
			}
		})
	}
	apitest.AwaitNoSettlementOwed(t, database)
	if after := testserver.ReadBlockAsk(t, handler, askID).Question; after != before {
		t.Errorf("the refused edits left the question %q, want %q", after, before)
	}
	if after := countArtifacts(); after != artifacts {
		t.Errorf("the issue holds %d artifacts after the refusals, want the %d it held", after, artifacts)
	}
}

// The edit's dry run gives a planned upload the slug past a retired document's, as the upload then
// does, and the edit naming that upload stores its address.
func TestAnEditDryRunPlansTheSlugARetiredDocumentLeavesTaken(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A retired slug before an edit's picture")
	retired := rig.retireDocument(t, "Ridge PNG")
	askID := rig.ask(t, "Which ridge?")

	requireNoContent(t, "the edit's dry run of an upload whose slug a retired document holds", rig.dryRunEdit(t, askID, map[string]any{
		"question": "Which ridge now?", "uploads": []any{plannedUpload("ridge.png")}, "actor": apitest.SessionActor(),
	}))
	uploaded := apitest.UploadImage(t, rig.handler, rig.key, "ridge.png", "ridge.png")
	if uploaded.Artifact.Slug != retired.Slug+"-2" || uploaded.Version.Number != 1 {
		t.Fatalf("the upload of ridge.png got %s@v%d, want %s-2@v1, past the retired document's slug",
			uploaded.Artifact.Slug, uploaded.Version.Number, retired.Slug)
	}
	ridge := picture{Name: "ridge.png", Ref: pictureAddress(rig.key, uploaded)}
	apitest.RequireTaken(t, "edit with the uploaded picture", rig.edit(t, askID, map[string]any{
		"question": "Which ridge now?", "pictures": []picture{ridge},
	}), http.StatusOK)
	requireQuestion(t, "after the edit", rig, askID, "Which ridge now?\n\n"+rig.paragraphOf(t, ridge))
}

// The edit's dry run is observed as a route of its own, as the create's is: its access line says
// dry_run, so its time and its 5xx answers count under its route with ?dry_run=true.
//
//nolint:paralleltest // it swaps the default logger (CaptureLog, logtest.SetDefault).
func TestAnEditDryRunIsObservedAsADryRun(t *testing.T) {
	rig := newPictureRig(t, "A dry run observed")
	askID := rig.ask(t, "Which ridge?")
	logged := apitest.CaptureLog(t)
	for _, row := range []struct {
		name, method, route string
		send                func() *httptest.ResponseRecorder
		check               func(response *httptest.ResponseRecorder)
	}{
		{
			"the create's dry run", http.MethodPost, "/api/v2/issues/{key}/asks",
			func() *httptest.ResponseRecorder { return rig.dryRun(t, map[string]any{"question": "Which cliff?"}) },
			func(response *httptest.ResponseRecorder) {
				apitest.RequireAskCompared(t, "the create's dry run", response)
			},
		},
		{
			"the edit's dry run", http.MethodPatch, "/api/v2/asks/{id}",
			func() *httptest.ResponseRecorder {
				return rig.dryRunEdit(t, askID, map[string]any{"question": "Which ridge now?", "actor": apitest.SessionActor()})
			},
			func(response *httptest.ResponseRecorder) { requireNoContent(t, "the edit's dry run", response) },
		},
	} {
		before := len(apitest.AccessLines(t, logged))
		row.check(row.send())
		apitest.Carries(t, apitest.RequestLineSince(t, logged, before, row.method, row.route), "dry_run=true")
	}
}

// The edit's dry run refuses another session's ask, a resolved ask and an ask on a closed issue
// with the answer PATCH /api/v2/asks/{id} gives the same edit, with uploads or without.
func TestAnEditDryRunRefusesAsThePatchDoes(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "Edits refused alike")
	resolved := rig.ask(t, "Which ridge, before it was settled?")
	apitest.RequireTaken(t, "retract the ask", apitest.SessionRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+resolved+"/resolve", map[string]any{
		"kind": "retracted", "reason": "Not needed.", "actor": apitest.SessionActor(),
	}), http.StatusOK)
	closing := rig.otherIssue(t, "An issue closed under its ask")
	onClosed := rig.askOn(t, closing, map[string]any{"question": "Which ridge, before the close?"})
	apitest.RequireTaken(t, "close the issue", apitest.DispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+closing, map[string]string{
		"status": "done",
	}, "alice"), http.StatusOK)

	for _, row := range []struct {
		name  string
		askID string
		actor map[string]any
	}{
		{"another session's ask", rig.ask(t, "Which ridge, asks one session?"), map[string]any{"kind": "session", "id": "session-other"}},
		{"a resolved ask", resolved, apitest.SessionActor()},
		{"an ask on a closed issue", onClosed, apitest.SessionActor()},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := storedQuestion(t, rig.database, row.askID)
			edit := func() map[string]any {
				return map[string]any{"question": "Which ridge, asked again?", "actor": row.actor}
			}
			patched := apitest.SessionRequest(t, rig.handler, http.MethodPatch, "/api/v2/asks/"+row.askID, edit())
			withUploads := edit()
			withUploads["uploads"] = []any{plannedUpload("ridge.png")}
			for name, body := range map[string]map[string]any{"without uploads": edit(), "with uploads": withUploads} {
				refusedAlike(t, "the edit's dry run "+name, rig.dryRunEdit(t, row.askID, body), patched)
			}
			requireQuestion(t, "after the refusals", rig, row.askID, before)
		})
	}
}

// The edit's dry run takes a null urgency, as PATCH /api/v2/asks/{id} does, and the edit with that
// null keeps the ask's urgency: this is why the closed-set test lists null for both members. An
// urgency outside the set is refused by both alike.
func TestAnEditDryRunTakesANullUrgencyAsThePatchDoes(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A null urgency")
	askID := rig.askOn(t, rig.key, map[string]any{"question": "Which ridge?", "urgency": "high"})
	edit := func(urgency any) map[string]any {
		return map[string]any{"question": "Which ridge now?", "urgency": urgency, "actor": apitest.SessionActor()}
	}
	patch := func(urgency any) *httptest.ResponseRecorder {
		return apitest.SessionRequest(t, rig.handler, http.MethodPatch, "/api/v2/asks/"+askID, edit(urgency))
	}

	requireNoContent(t, "the edit's dry run with a null urgency", rig.dryRunEdit(t, askID, edit(nil)))
	apitest.RequireTaken(t, "the edit with a null urgency", patch(nil), http.StatusOK)
	var urgency string
	if err := rig.database.Pool.QueryRow(t.Context(), `select urgency from asks where id = $1`, askID).Scan(&urgency); err != nil || urgency != "high" {
		t.Fatalf("after the edit with a null urgency the ask's urgency is %q (%v), want high kept", urgency, err)
	}
	requireQuestion(t, "after the edit with a null urgency", rig, askID, "Which ridge now?")
	refusedAlike(t, "the edit's dry run with an urgency outside the set", rig.dryRunEdit(t, askID, edit("whenever")), patch("whenever"))
}

// authoredAsk opens the session's ask as the current CLI does, with its authored wording and its
// pictures apart, and answers its id.
func (rig pictureRig) authoredAsk(t *testing.T, wording string, pictures ...picture) string {
	t.Helper()
	return rig.askOn(t, rig.key, map[string]any{"question": wording, "authored_question": wording, "pictures": pictures})
}

// A picture that the new ask's wording shows is attached all the same: the ask stores the wording
// as written, and a reword that no longer shows the picture ends with it.
func TestAnAttachedPictureTheWordingShowsStaysAttachedThroughAReword(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A picture the wording shows")
	ridge := rig.upload(t, "ridge.png")
	paragraph := rig.paragraphOf(t, ridge)
	wording := "Which ridge? This one: " + paragraph
	askID := rig.authoredAsk(t, wording, ridge)
	requireQuestion(t, "the new ask", rig, askID, wording)
	if row := attachedRecordOf(t, rig.database, askID); !row.found || len(row.pictures) != 1 || row.pictures[0] != paragraph || row.picturesAt != nil {
		t.Fatalf("the new ask recorded %+v, want the picture %q attached and none added", row, paragraph)
	}

	apitest.RequireTaken(t, "reword the ask", rig.edit(t, askID, map[string]any{"question": "Which ridge now?"}), http.StatusOK)
	requireQuestion(t, "after the reword", rig, askID, "Which ridge now?\n\n"+paragraph)
}

// A new ask whose wording ends with a paragraph of pictures the author typed, and which attaches
// another picture: an edit that clears the pictures takes away the attached one alone, and a later
// reword does not take the typed ones for attached ones.
func TestClearingPicturesKeepsAPictureParagraphTheAuthorTyped(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A typed picture paragraph")
	ridge, cliff := rig.upload(t, "ridge.png"), rig.upload(t, "cliff.png")
	attached := rig.paragraphOf(t, ridge)
	wording := "Which ridge?\n\n" + rig.paragraphOf(t, cliff)
	askID := rig.authoredAsk(t, wording, ridge)
	requireQuestion(t, "the new ask", rig, askID, wording+"\n\n"+attached)

	apitest.RequireTaken(t, "clear the pictures", rig.edit(t, askID, map[string]any{"pictures": []picture{}}), http.StatusOK)
	requireQuestion(t, "after the clear", rig, askID, wording)
	if row := attachedRecordOf(t, rig.database, askID); !row.found || len(row.pictures) != 0 || row.picturesAt != nil {
		t.Fatalf("the clear recorded %+v, want no pictures", row)
	}

	apitest.RequireTaken(t, "reword the ask", rig.edit(t, askID, map[string]any{"question": "Which ridge now?"}), http.StatusOK)
	requireQuestion(t, "after the reword", rig, askID, "Which ridge now?")
}

// A block ask's references are its document's: each edit route and the edit's dry run refuse a
// reference, and the question stays.
func TestABlockAskRefusesAReference(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: 20 * time.Millisecond})
	issue, askID := apitest.SeedBlockAsk(t, handler, "A block ask's reference", "decision", apitest.TransportAsk, "Which transport?")
	apitest.AwaitNoSettlementOwed(t, database)
	before := testserver.ReadBlockAsk(t, handler, askID).Question
	target := "dispatch://" + issue.Key + "/spec"
	for _, path := range []string{"/api/v1/asks/" + askID, "/api/v2/asks/" + askID, "/api/v2/asks/" + askID + "?dry_run=true"} {
		method := http.MethodPatch
		refused := apitest.SessionRequest(t, handler, method, path, map[string]any{"ref": target, "actor": apitest.SessionActor()})
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != apicode.AskBlockText.Name() {
			t.Errorf("%s %s: status=%d body=%s, want 400 %s", method, path, refused.Code, refused.Body.String(), apicode.AskBlockText.Name())
		}
	}
	apitest.AwaitNoSettlementOwed(t, database)
	if after := testserver.ReadBlockAsk(t, handler, askID).Question; after != before {
		t.Errorf("the question is %q after the refusals, want %q", after, before)
	}
}
