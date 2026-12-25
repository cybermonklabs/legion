package outbox

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestEveryDispatchSubjectParsesUnderAContractsRow holds every subject Dispatch writes to a row
// of contracts.SubjectProject whose family contracts.SubjectProjectFamilies declares, so Dispatch
// writes no subject of a family the rows leave out: the owner subjects of every event type
// (contracts.DispatchEventTypes) on an issue with and without its project, a document and a
// project (Envelope, ownerSubjects), a record type's on its issue, the subject of a role route and
// of a session route (addRoute, routeTopic), Dispatch's form of a session's copy with and without a
// project (native.DispatchAgentSubject), the topic of Dispatch's publish for a role through the
// listener's publish route (PublishToRole), and Dispatch's start announcement (startup.Subject).
func TestEveryDispatchSubjectParsesUnderAContractsRow(t *testing.T) {
	t.Parallel()
	const project, session, role = "ACME", "s-subjects", "legion-acme-acme-1-tester"
	built := map[string]string{}
	build := func(what string, subjects ...string) {
		for _, subject := range subjects {
			built[subject] = what
		}
	}
	owners := []struct {
		name  string
		event model.Event
	}{
		{name: "an issue with its project", event: model.Event{IssueKey: new("ACME-7"), Project: project}},
		{name: "an issue without its project", event: model.Event{IssueKey: new("ACME-7")}},
		{name: "a document", event: model.Event{ArtifactID: new("00000000-0000-0000-0000-000000000040"), Project: project}},
		{name: "a project", event: model.Event{Project: project}},
	}
	for _, eventType := range contracts.DispatchEventTypes {
		for _, owner := range owners {
			if slices.Contains(model.RecordEventTypes, eventType) && owner.event.IssueKey == nil {
				continue
			}
			event := owner.event
			event.ID, event.Type, event.CreatedAt = 1, eventType, fixtureTime
			event.Payload = map[string]any{"id": "00000000-0000-0000-0000-000000000030", "issue": "ACME-7"}
			_, subjects, err := Envelope(event, "spec")
			if err != nil {
				t.Fatalf("the envelope of a %s on %s: %v", eventType, owner.name, err)
			}
			build("one of the owner subjects of "+eventType+" on "+owner.name, subjects...)
		}
	}
	routed := &destinations{seen: map[string]struct{}{}}
	for _, route := range []string{"role:" + role, "session:" + session} {
		if err := addRoute(routed, &route); err != nil {
			t.Fatalf("add route %s: %v", route, err)
		}
		build("routeTopic("+route+")", routeTopic(route))
	}
	if len(routed.list) != 2 {
		t.Fatalf("the two routes added %d destinations, want 2", len(routed.list))
	}
	for _, dest := range routed.list {
		build("the destination of route "+dest.id, dest.subject)
	}
	for _, formProject := range []string{project, contracts.NoProject} {
		form, err := native.DispatchAgentSubject(formProject, session)
		if err != nil {
			t.Fatalf("Dispatch's form of %s under %s: %v", session, formProject, err)
		}
		build("Dispatch's form of a session's copy", form)
	}
	build("Dispatch's publish for a role", publishedRoleTopic(t, role))
	build("Dispatch's start announcement", startup.Subject)

	families := contracts.SubjectProjectFamilies()
	for _, subject := range slices.Sorted(maps.Keys(built)) {
		if !slices.ContainsFunc(families, func(family string) bool { return underFamily(subject, family) }) {
			t.Errorf("%s is %s, under no family of contracts.SubjectProjectFamilies()", built[subject], subject)
			continue
		}
		if _, _, ok := contracts.SubjectProject(subject); !ok {
			t.Errorf("%s is %s, which contracts.SubjectProject does not parse", built[subject], subject)
		}
	}
}

func underFamily(subject, family string) bool {
	prefix, wildcard := strings.CutSuffix(family, ">")
	if !wildcard {
		return subject == family
	}
	return len(subject) > len(prefix) && strings.HasPrefix(subject, prefix)
}

// publishedRoleTopic is the topic Dispatch's client names in its publish for role through the
// listener's publish route (dispatchenvoy.Client.PublishToRole), as a stand-in listener that keeps
// the publish reads it.
func publishedRoleTopic(t *testing.T, role string) string {
	t.Helper()
	topics := make(chan string, 1)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var publish listenerwire.PublishRequest
		if r.URL.Path != "/v1/messages/publish" || json.NewDecoder(r.Body).Decode(&publish) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		topics <- publish.Topic
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"event_id":"kept-1","kept":true,"kept_reason":"unclaimed"}`))
	}))
	t.Cleanup(listener.Close)
	identity := filepath.Join(t.TempDir(), "listener-account-token")
	if err := os.WriteFile(identity, []byte("dispatch-test-account-token\n"), 0o600); err != nil {
		t.Fatalf("write the listener account token: %v", err)
	}
	if _, err := dispatchenvoy.New(listener.URL, dispatchenvoy.WithAccountTokenFile(identity)).PublishToRole(context.Background(), dispatchenvoy.RolePublishInput{
		Role: role, Post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: "00000000-0000-0000-0000-000000000030"},
		Message: "m", IdempotencyKey: "k",
	}); err != nil {
		t.Fatalf("publish for role %s: %v", role, err)
	}
	return <-topics
}
