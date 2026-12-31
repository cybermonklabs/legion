//go:build testhooks

package access_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

const (
	sightHiddenRepo = "acme/planted110repo"
	sightCICheck    = `:::check{#proven negative_control="A build whose server does not build." ci_check="` + apitest.CiCheckRun + `"}` + "\nThe server builds at the head.\n:::\n"
)

func (p sightPlanter) verified(what, key string) {
	p.t.Helper()
	uploaded, wrote := p.wrote("the check that CI proves on "+what, p.as("alice", http.MethodPost, "/api/v1/issues/"+key+"/artifacts",
		map[string]any{"name": "verification.md", "content": sightCICheck}), http.StatusCreated)
	if wrote {
		testserver.AwaitSettled(p.t, p.tour.Database, uploaded.Artifact.ID)
	}
}

func (p sightPlanter) plantCI() (proven apitest.ProjectFixture) {
	p.t.Helper()
	proven = p.f.Seen
	visible := p.issue("the visible issue whose check CI proves", nil, map[string]any{"project": apitest.SightSeen, "title": "A visible issue that CI proves", "repo": "acme/widgets"})
	hidden := p.inHidden("planted110issue", "the hidden issue below it, whose pull request CI has run on", map[string]any{"parent": visible.Key, "repo": sightHiddenRepo})
	if visible.Key == "" || hidden.Key == "" {
		return proven
	}
	proven.Issue = visible.Key
	p.verified("the visible issue", visible.Key)
	p.verified("the hidden issue", hidden.Key)
	head, elsewhere := apitest.CiRecordSHA(110), apitest.CiRecordSHA(111)
	p.t.Run("the CI record of a hidden issue", func(t *testing.T) {
		rig := apitest.NewCIRecordRig(t)
		rig.Attach(p.tour.Database.Pool)
		apitest.WriteHead(t, p.tour.Database, sightHiddenRepo, 4110, head, "open", hidden.Key)
		apitest.WriteHead(t, p.tour.Database, "acme/widgets", 4111, elsewhere, "open", hidden.Key)
		run := apitest.CompletedRun(4110, apitest.CiCheckRun, "success")
		run["html_url"] = "https://github.com/" + sightHiddenRepo + "/runs/4110"
		apitest.DeliverCIRuns(t, rig, sightHiddenRepo, head, []map[string]any{run})
		apitest.DeliverCIRuns(t, rig, "acme/widgets", elsewhere, []map[string]any{apitest.CompletedRun(4111, apitest.CiCheckRun, "success")})
	})
	p.f.Plant("planted110repo", "the repository of a hidden issue's pull request, which the CI record names", "pull_request_heads and the CI record of "+hidden.Key)
	p.f.Plant(head, "the head commit of that pull request", hidden.Key)
	p.f.Plant(elsewhere, "the head commit of its pull request in a visible repository", hidden.Key)
	for _, project := range []string{apitest.SightHidden, apitest.SightSeen} {
		for _, sha := range []string{head, elsewhere, apitest.HeadCommit} {
			p.call("GET /api/v1/projects/{key}/results", "/api/v1/projects/"+project+"/results", url.Values{"commit": {sha}})
		}
	}
	return proven
}

func (p sightPlanter) plantBoard() {
	p.t.Helper()
	planted := p.f.PlantedIDs["issue"]
	if len(planted) == 0 {
		p.t.Errorf("seed the boards: HIDDEN holds no planted issue")
		return
	}
	p.t.Run("the boards' cards", func(t *testing.T) {
		now := time.Now().UTC()
		for _, card := range [][2]string{{apitest.SightHidden, planted[0]}, {apitest.SightSeen, planted[0]}, {apitest.SightSeen, p.f.Seen.Issue}} {
			apitest.SeedLegionObservation(t, p.tour.Database, card[0], card[1], legion.FieldPhase, `"implementing"`, now)
		}
		for _, project := range []string{apitest.SightHidden, apitest.SightSeen} {
			apitest.SeedLegionRead(t, p.tour.Database, project, now, "")
		}
	})
	p.f.Plant(testserver.SightHiddenStage, "the stage that the event store holds for HIDDEN's issues", "the event store")
}

func (p sightPlanter) callHandoff(issue, id string) {
	if id == "" {
		return
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		p.call("GET "+version+"/handoffs/{id}", version+"/handoffs/"+id, nil)
		p.call("GET "+version+"/issues/{key}/handoffs/bodies", version+"/issues/"+issue+"/handoffs/bodies", url.Values{"ids": {id}})
	}
}

func walkSightTelemetry(t *testing.T, f *testserver.SightFixture, tour *testserver.RouteTour) {
	t.Helper()
	for _, reader := range []struct {
		who  string
		read func(path string) *httptest.ResponseRecorder
	}{
		{"member", func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, apitest.SightControl)
		}},
		{"outsider", func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, apitest.SightOutsider)
		}},
		{"restricted", func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, apitest.SightRestricted)
		}},
		{sightAgentReader, func(path string) *httptest.ResponseRecorder {
			return f.ServeAgent(t, f.SeenAgent, http.MethodGet, path, nil, "")
		}},
	} {
		for _, project := range []string{apitest.SightSeen, apitest.SightHidden} {
			path := "/api/v2/projects/" + project + "/legion/board"
			tour.EventStore.Take()
			response := reader.read(path)
			var board struct {
				Telemetry struct {
					State string  `json:"state"`
					Note  *string `json:"note"`
				} `json:"telemetry"`
			}
			_ = json.Unmarshal(response.Body.Bytes(), &board)
			note := "no note"
			if board.Telemetry.Note != nil {
				note = *board.Telemetry.Note
			}
			statements := tour.EventStore.Take()
			named := 0
			for _, statement := range statements {
				if strings.Contains(statement, apitest.SightHidden) {
					named++
				}
			}
			fmt.Printf("TELEMETRY %s GET %s | %d | state %q, %s | %d statements to the event store, %d name HIDDEN\n", reader.who, path, response.Code, board.Telemetry.State, note, len(statements), named)
			if named > 0 && reader.who != "member" {
				fmt.Printf("FIND %s GET /api/v2/projects/{key}/legion/board | %s | (a statement to the event store) | HIDDEN\n", reader.who, path)
				t.Errorf("the board of %s as %s asks the event store about HIDDEN: %q", project, reader.who, statements)
			}
		}
	}
}
