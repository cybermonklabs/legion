//go:build testhooks

package delivery_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	textVisibleProject = "TEXTOPEN"
	textHiddenProject  = "TEXTHIDE"
	textAbsentProject  = "TEXTNONE"
)

type textProjectionRig struct {
	testserver.AccessFixture
	served          *api.ServerForTest
	visible, hidden string
}

func newTextProjectionRig(t *testing.T) textProjectionRig {
	t.Helper()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	for email, kind := range map[string]string{apitest.AccessOwner: "full", apitest.AccessFull: "full", apitest.AccessRestricted: "restricted"} {
		testserver.SeedMember(t, database, deps, email, kind, "")
	}
	rig := textProjectionRig{AccessFixture: testserver.AccessFixture{Handler: handler, Database: database, Deps: deps}, served: served}
	rig.visible, rig.hidden = rig.Project(t, textVisibleProject), rig.Project(t, textHiddenProject)
	apitest.WantStatus(t, "list the limited member on the visible project", rig.Send(t, http.MethodPut,
		"/api/v2/projects/"+textVisibleProject+"/access/persons/"+apitest.AccessRestricted, nil, apitest.AccessOwner), http.StatusOK)
	return rig
}

func TestDeliveryBlanksHiddenReferencesBesideTypedIssueTitles(t *testing.T) {
	t.Parallel()
	rig := newTextProjectionRig(t)
	const unlisted, missing = "TEXTAWAY", "no-such-document"
	rig.Project(t, unlisted)
	handbook := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, apitest.WantStatus(t, "write the private project's document", rig.Send(t, http.MethodPost, "/api/v1/projects/"+textHiddenProject+"/artifacts",
		map[string]string{"name": "handbook.md", "content": "# Handbook\n"}, apitest.AccessOwner), http.StatusCreated)).Artifact.Slug
	document := func(project, slug string) string { return "dispatch://" + project + "/artifact/" + slug }
	dashboard := func(project, slug string) string {
		return apitest.TestServerURL + "/projects/" + project + "/documents/" + slug
	}
	citations := []struct {
		name, address           string
		hidesFull, hidesLimited bool
	}{
		{"a private project's document", document(textHiddenProject, handbook), true, true},
		{"a private project's missing document", document(textHiddenProject, missing), true, true},
		{"a private project's component", "dispatch://" + textHiddenProject + "/component/api", true, true},
		{"a dashboard page of a private project's document", dashboard(textHiddenProject, handbook), true, true},
		{"a document of an open project that does not list the limited member", document(unlisted, handbook), false, true},
		{"a dashboard page of that project's document", dashboard(unlisted, handbook), false, true},
		{"a visible project's missing document", document(textVisibleProject, missing), false, false},
		{"a dashboard page of a visible project's missing document", dashboard(textVisibleProject, missing), false, false},
		{"a document of a project that does not exist", document(textAbsentProject, handbook), false, false},
		{"a dashboard page of a project that does not exist", dashboard(textAbsentProject, handbook), false, false},
		{"a lowercase word shaped like a hidden key", strings.ToLower(rig.hidden), false, false},
	}
	text := "Waits on " + rig.hidden + " for now"
	compute := func() core.DeliveryTimelineWithMeasuresForTest {
		answer := core.DeliveryTimelineWithMeasuresForTest{
			DeliveryTimelineResponse: delivery.DeliveryTimelineResponse{
				Runs:          []delivery.DeliveryRunView{{PRs: []delivery.DeliveryShippedPRView{{Title: text}}}},
				IssueTitles:   map[string]string{rig.visible: text},
				SessionGroups: []delivery.SessionGroup{{Name: text}},
				SessionTitles: map[string]string{"session": text},
				Freshness:     delivery.DeliveryFreshnessView{LastError: new(text)},
			},
			Measures: core.DeliveryMeasuresResponseForTest{
				UnownedP0: []delivery.UnownedIssue{{Key: rig.visible, Title: text}},
				Freshness: delivery.DeliveryFreshnessView{LastError: new(text)},
			},
		}
		for _, citation := range citations {
			answer.PRs = append(answer.PRs, delivery.DeliveryPRView{
				Title: "Read " + citation.address + " now.", IssueTitle: new(text), PriorityFrom: new(rig.hidden),
			})
		}
		return answer
	}
	rig.MakePrivate(t, textHiddenProject)
	served, shared := testserver.DirectServer(rig.Deps), compute()
	for _, login := range []string{apitest.AccessFull, apitest.AccessRestricted, apitest.AccessOwner, apitest.AccessFull} {
		viewer, err := rig.served.ViewerAt(t.Context(), model.BrowserActor(login))
		if err != nil {
			t.Fatalf("read what %s sees: %v", login, err)
		}
		ctx := core.WithHeldViewer(t.Context(), viewer)
		shown, err := served.ProjectDeliveryTimeline(ctx, shared)
		if err != nil {
			t.Fatal(err)
		}
		for index, citation := range citations {
			want, pull := shared.PRs[index].Title, shown.PRs[index]
			if login == apitest.AccessFull && citation.hidesFull || login == apitest.AccessRestricted && citation.hidesLimited {
				want = "Read now."
			}
			if pull.Title != want {
				t.Errorf("%s reads a pull request's title that names %s as %q, want %q", login, citation.name, pull.Title, want)
			}
			if pull.IssueTitle == nil || *pull.IssueTitle != text {
				t.Errorf("%s reads the pull request's issue as %v, want its title as typed %q", login, pull.IssueTitle, text)
			}
			if (pull.PriorityFrom != nil) != (login == apitest.AccessOwner) {
				t.Errorf("%s reads the issue the priority comes from as %v, want it for the authorized reader alone", login, pull.PriorityFrom)
			}
		}
		want := "Waits on for now"
		if login == apitest.AccessOwner {
			want = text
		}
		for what, got := range map[string]string{
			"a shipped pull request's title": shown.Runs[0].PRs[0].Title,
			"a session group's name":         shown.SessionGroups[0].Name,
			"a session's title":              shown.SessionTitles["session"],
			"the timeline's reconcile error": *shown.Freshness.LastError,
			"the measures' reconcile error":  *shown.Measures.Freshness.LastError,
		} {
			if got != want {
				t.Errorf("%s reads %s as %q, want %q", login, what, got, want)
			}
		}
		for what, got := range map[string]string{
			"an issue's title": shown.IssueTitles[rig.visible], "an unowned issue's title": shown.Measures.UnownedP0[0].Title,
		} {
			if got != text {
				t.Errorf("%s reads %s as %q, want it as typed %q", login, what, got, text)
			}
		}
		if !reflect.DeepEqual(shared, compute()) {
			t.Fatalf("the projection for %s changed the shared answer: %+v", login, shared)
		}
	}
}
