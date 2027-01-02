//go:build testhooks

package inbox_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
)

// TestAMuteTakesTheThreadsThatADismissalTakes sends each write of muted and each dismissal of a thread, alone and in a
// list, as a member of its project, as the member's agent for another project, and as the same person off the list.
func TestAMuteTakesTheThreadsThatADismissalTakes(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	thread := rig.comments(t, "/api/v1/issues/"+rig.issue(t, countsPrivateProject)+"/comments", seenWords[countsPrivateProject], map[string]any{})
	rig.makePrivate(t)
	version := testserver.MuteBodyV2(t, rig.database, seenReader, thread)["items"].([]map[string]any)[0]["version"]
	send := func(rig seenRig, form, id string, fields map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		if form == "one mark" {
			return rig.send(t, http.MethodPatch, "/api/v2/me/marks/thread/"+id, fields)
		}
		return rig.send(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{seenMark("thread", id, fields)}})
	}
	taken := send(rig, "one mark", thread, map[string]any{"muted": true, "version": version})
	apitest.RequireTaken(t, "a mute by a member", taken, http.StatusOK)
	if mark := apitest.DecodeBody[apiinbox.MarkV2](t, taken); !apitest.Muted(mark.Muted) || mark.DismissedAt == nil {
		t.Fatalf("the member's mute answers %s, want the thread muted and dismissed", taken.Body.String())
	}
	require := func(who string, rig seenRig) {
		t.Helper()
		before, missing := rig.storedMarks(t), uuid.NewString()
		for _, fields := range []map[string]any{
			{"muted": true, "version": version}, {"muted": true}, {"muted": false},
			{"muted": false, "read_through": time.Now().UTC().Format(time.RFC3339Nano)},
			{"dismissed": true, "version": version}, {"dismissed": false},
		} {
			for _, form := range []string{"one mark", "a list"} {
				refused, absent := send(rig, form, thread, fields), send(rig, form, missing, fields)
				if absent.Code != http.StatusNotFound {
					t.Errorf("%s, %s with %v: %d %s, want 404", who, form, fields, absent.Code, absent.Body.String())
				}
				for _, difference := range apitest.AnswerDifferences(refused, absent, strings.NewReplacer(missing, thread)) {
					t.Errorf("%s, %s with %v: %s", who, form, fields, difference)
				}
			}
		}
		if after := rig.storedMarks(t); !maps.Equal(after, before) {
			t.Errorf("%s: the reader's rows went from %v to %v", who, before, after)
		}
	}
	require("the member's agent for "+countsPublicProject, rig.agent(t))
	rig.revoke(t)
	require("the person off the list", rig)
}

// TestAListWithARefusedMuteWritesNoMark puts each refused mark between a mute and a pin that could be written. Then the
// list with no refused mark writes both mutes and the pin.
func TestAListWithARefusedMuteWritesNoMark(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	issue, private := rig.issue(t, countsPublicProject), rig.issue(t, countsPrivateProject)
	thread := func(issue string) string {
		return rig.comments(t, "/api/v1/issues/"+issue+"/comments", seenWords[countsPublicProject], map[string]any{})
	}
	first, second, unreached := thread(issue), thread(issue), thread(private)
	rig.makePrivate(t)
	mutes := testserver.MuteBodyV2(t, rig.database, seenReader, first, second, unreached)["items"].([]map[string]any)
	rig.revoke(t)
	send := func(between map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return rig.send(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{
			mutes[0], between, seenMark("issue", issue, map[string]any{"pinned": true})}})
	}
	before := rig.storedMarks(t)
	for _, refused := range []struct {
		name   string
		mark   map[string]any
		status int
		code   string
	}{
		{"a thread that the person does not reach", mutes[2], http.StatusNotFound, "THREAD_NOT_FOUND"},
		{"a mute without a version", seenMark("thread", second, map[string]any{"muted": true}), http.StatusPreconditionRequired, "PRECONDITION_REQUIRED"},
		{"a mute beside dismissed false", seenMark("thread", second, map[string]any{"muted": true, "dismissed": false, "version": mutes[1]["version"]}),
			http.StatusBadRequest, "INVALID_STATE"},
		{"muted on an artifact", seenMark("artifact", uuid.NewString(), map[string]any{"muted": true}), http.StatusBadRequest, "INVALID_INPUT"},
	} {
		response := send(refused.mark)
		if code, _ := testserver.RefusalOf(t, response); response.Code != refused.status || code != refused.code {
			t.Errorf("%s: %d %s, want %d %s", refused.name, response.Code, response.Body.String(), refused.status, refused.code)
		}
		if after := rig.storedMarks(t); !maps.Equal(after, before) {
			t.Errorf("%s: the reader's rows went from %v to %v", refused.name, before, after)
		}
	}
	written := send(mutes[1])
	apitest.RequireTaken(t, "the list with no refused mark", written, http.StatusOK)
	if got := apitest.MarksUpdatedV2(t, written); got != 3 {
		t.Errorf("the list with no refused mark updated %d marks, want 3: %s", got, written.Body.String())
	}
	for _, id := range []string{first, second} {
		if mark := apitest.DecodeBody[apiinbox.MarkV2](t, rig.send(t, http.MethodGet, "/api/v2/me/marks/thread/"+id, nil)); !apitest.Muted(mark.Muted) {
			t.Errorf("the mark on %s is %+v, want it muted", id, mark)
		}
	}
}

// TestTheMarksListShowsAMuteOfTheThreadsThatItNames reads the thread marks by kind and by ids as a member of both
// projects, as their agent for one of them, and after the member lost the other.
func TestTheMarksListShowsAMuteOfTheThreadsThatItNames(t *testing.T) {
	t.Parallel()
	world := newLostProjectWorld(t)
	require := func(who string, rig seenRig, want map[string]bool) {
		t.Helper()
		for _, query := range []url.Values{{"kind": {"thread"}}, {"ids": {strings.Join([]string{world.kept, world.open, world.public, world.shown}, ",")}}} {
			response := rig.send(t, http.MethodGet, "/api/v2/me/marks?"+query.Encode(), nil)
			apitest.RequireTaken(t, who+", the marks under "+query.Encode(), response, http.StatusOK)
			page := apitest.DecodeBody[core.PageForTest[apiinbox.MarkV2ForTest]](t, response)
			got := map[string]bool{}
			for _, mark := range page.Items {
				got[mark.ID] = apitest.Muted(mark.Muted)
			}
			if !maps.Equal(got, want) || page.Total != len(want) {
				t.Errorf("%s, the marks under %s are %v of %d, want %v", who, query.Encode(), got, page.Total, want)
			}
		}
	}
	reached := map[string]bool{world.public: true, world.shown: false}
	require("a member of both projects", world.seenRig, map[string]bool{world.kept: true, world.open: false, world.public: true, world.shown: false})
	require("their agent for "+countsPublicProject, world.agent(t), reached)
	world.loseTheProject(t)
	require("the person off the list", world.seenRig, reached)
}
