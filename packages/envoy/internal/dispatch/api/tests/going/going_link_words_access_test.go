//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A reply is stored in one form for words that a hidden item holds and for words it does not, so
// the form tells its reader nothing of the item.
func TestAReplysLinkSaysNothingOfAnItemItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Rotate the harbour keys", nil)
	visible := rig.Issue(t, apitest.BrokerTestProject, "Parent of the change", nil)
	created := func(path string, body map[string]any) string {
		response := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+hidden+path, body)
		if response.Code != http.StatusCreated {
			t.Fatalf("POST %s on the hidden issue: %d %s", path, response.Code, response.Body)
		}
		return apitest.DecodeBody[struct{ ID string }](t, response).ID
	}
	created("/artifacts", map[string]any{"name": "tide tables.md", "content": "The tides."})
	apitest.SeedExec(t, rig.Database, "the document's new name, which its address does not hold", `
		update artifacts set name = 'Moorings by depth.md' where ref_key = $1`, hidden+"/tide-tables-md")
	status := testserver.StoreLegacyStatusComment(t, rig, visible, "Dispatch reopened "+visible+" because "+hidden+" waits.")
	links := []struct{ kind, ref, words string }{
		{"issue", hidden, "harbour keys"},
		{"document", hidden + "/artifact/tide-tables-md", "Moorings by depth"},
		{"ask", hidden + "/ask/" + created("/asks", map[string]any{"question": "Which lighthouse first?"}), "Which lighthouse"},
		{"comment", hidden + "/comment/" + created("/comments", map[string]any{"body": "The ferry is late."}), "ferry is late"},
		{"message", hidden + "/message/" + created("/messages", map[string]any{"body": "Bring the spare anchor."}), "spare anchor"},
		{"status comment", visible + "/comment/" + status, hidden + " waits"},
		{"status comment by a message's address", visible + "/message/" + status, hidden + " waits"},
	}
	rig.MakePrivate(t)

	stored := func(t *testing.T, login, words, ref string) string {
		t.Helper()
		run := uuid.NewString()
		caller := core.GoingBarCallerForTest(model.Actor{Kind: "user", ID: login, Credential: core.PersonCredentialForTest, Proven: true}, true, run)
		viewer, err := api.ServerViewerOfForTest(rig.Served, t.Context(), core.GoingVisibilityActorForTest((*core.ResolvedCallerActorForTest(&caller))))
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(map[string]string{"text": "See [" + words + "](dispatch://" + ref + ")."})
		if err != nil {
			t.Fatal(err)
		}
		frames := []goingrun.Frame{{Name: core.GoingReplyFrameForTest, Data: data}}
		if err := core.GoingKeepLinkWordsForTest(t.Context(), rig.Database.Pool, run, (*core.ResolvedCallerActorForTest(&caller)), viewer, frames); err != nil {
			t.Fatal(err)
		}
		var reply struct{ Text string }
		if err := json.Unmarshal(frames[0].Data, &reply); err != nil {
			t.Fatal(err)
		}
		return reply.Text
	}
	const others = "words of no item"
	for _, link := range links {
		t.Run(link.kind, func(t *testing.T) {
			held, other := stored(t, apitest.BrokerTestPerson, link.words, link.ref), stored(t, apitest.BrokerTestPerson, others, link.ref)
			if want := "See [" + link.words + "](dispatch://" + link.ref + ")."; held != want || strings.HasPrefix(other, "See [") {
				t.Errorf("for a reader who sees the item, its own words are stored as %q, want %q, and others as %q", held, want, other)
			}
			held, other = stored(t, "bob", link.words, link.ref), stored(t, "bob", others, link.ref)
			if want := strings.Replace(other, others, link.words, 1); held != want || !strings.HasPrefix(held, "See "+link.words+" ([") {
				t.Errorf("for a reader who does not, the item's words are stored as %q, want %q", held, want)
			}
		})
	}
}

func TestAStepStoresItsReplyAsThePersonWhoAskedReadsTheLink(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	private := rig.Issue(t, apitest.PrivateTestProject, "Rotate the harbour keys", nil)
	rig.MakePrivate(t)
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(rig.Served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	for login, want := range map[string]string{
		apitest.BrokerTestPerson: "See [harbour keys](dispatch://" + private + ").",
		apitest.UnlistedPerson:   "See harbour keys ([" + private + "](dispatch://" + private + ")).",
	} {
		run := apitest.StartCommandBarRun(t, rig.Handler, login)
		claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "links-of-" + login})
		if err != nil || claim.Run == nil || claim.Run.ID != run {
			t.Fatalf("claim %s's run: %+v, %v", login, claim.Run, err)
		}
		reply, err := json.Marshal(map[string]string{"text": "See [harbour keys](dispatch://" + private + ")."})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Step(t.Context(), agentwire.StepRequest{
			Run: run, LeaseToken: claim.Run.LeaseToken, Step: 1, Kind: agentwire.StepModel, Body: json.RawMessage(`{}`),
			Frames: []agentwire.Frame{{Name: core.GoingReplyFrameForTest, Data: reply}},
		}); err != nil {
			t.Fatalf("store the reply of %s's run: %v", login, err)
		}
		var stored string
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select data->>'text' from going_run_events where run_id = $1 and name = $2`, run, core.GoingReplyFrameForTest).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if stored != want {
			t.Errorf("the reply of %s's run is stored as %q, want %q", login, stored, want)
		}
	}
}
