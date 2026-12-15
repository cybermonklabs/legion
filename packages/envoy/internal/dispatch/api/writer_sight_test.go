package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheWriterPassAnswersNoWriterItCouldNotHold: an answer naming HIDDEN's session as its writer,
// in a model.Actor, a person's act and a tagged string, is written to sightControl whole, to
// sightOutsider with each blanked, and, where the read of what sightOutsider sees fails, not at
// all: the pass answers the server's error rather than the answer unheld.
func TestTheWriterPassAnswersNoWriterItCouldNotHold(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), nil)
	type answer struct {
		Author   model.Actor  `json:"author"`
		Deleter  *model.Actor `json:"deleter"`
		Person   model.Actor  `json:"person"`
		Scoped   model.Actor  `json:"scoped"`
		Recorder string       `json:"recorder" sight:"session"`
		Listed   []string     `json:"listed" sight:"session"`
	}
	session := model.Actor{Kind: "session", ID: f.hiddenSession}
	hidden := sightHidden
	body := answer{
		Author: session, Deleter: &session,
		Person:   model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{Session: f.hiddenSession}},
		Scoped:   model.Actor{Kind: "user", ID: "alice", Project: &hidden},
		Recorder: f.hiddenSession, Listed: []string{f.hiddenSession, "a-seen-session"},
	}
	write := func(t *testing.T, login string, ctx context.Context) *httptest.ResponseRecorder {
		t.Helper()
		viewer, err := access.Resolve(context.Background(), f.rig.database.Pool, model.BrowserActor(login))
		if err != nil {
			t.Fatalf("resolve %s's viewer: %v", login, err)
		}
		request := httptest.NewRequest(http.MethodGet, "/api/v2/handoffs/x", nil).WithContext(context.WithValue(ctx, viewerKey{}, viewer))
		recorder := httptest.NewRecorder()
		(&writerSightWriter{ResponseWriter: recorder, server: tour.served, request: request}).writeJSON(http.StatusOK, body)
		return recorder
	}
	project := `"project":"` + sightHidden + `"`
	if whole := write(t, sightControl, context.Background()); whole.Code != http.StatusOK || strings.Count(whole.Body.String(), f.hiddenSession) != 5 ||
		!strings.Contains(whole.Body.String(), project) {
		t.Errorf("the answer to %s: %d %s, want it whole, naming HIDDEN's session five times and HIDDEN as a project", sightControl,
			whole.Code, whole.Body.String())
	}
	held := write(t, sightOutsider, context.Background())
	if held.Code != http.StatusOK || strings.Contains(held.Body.String(), f.hiddenSession) || strings.Contains(held.Body.String(), project) {
		t.Errorf("the answer to %s: %d %s, want no writer of HIDDEN's session and no project HIDDEN", sightOutsider, held.Code, held.Body.String())
	}
	for _, kept := range []string{`"deleter":{"kind":"session","id":""}`, `"author":{"kind":"session","id":""}`, `"id":"alice"`,
		`"recorder":""`, `"listed":["a-seen-session"]`} {
		if !strings.Contains(held.Body.String(), kept) {
			t.Errorf("the answer to %s: %s, want it to hold %s", sightOutsider, held.Body.String(), kept)
		}
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if failed := write(t, sightOutsider, ended); failed.Code == http.StatusOK || strings.Contains(failed.Body.String(), f.hiddenSession) {
		t.Errorf("the answer to %s whose sight could not be read: %d %s, want the server's error and no writer",
			sightOutsider, failed.Code, failed.Body.String())
	}
}
