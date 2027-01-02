//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

func TestMeasureADayOfAdmissions(t *testing.T) {
	const minutes, issues, held, reads = 1440, 30, 20, 15
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	var keys []string
	fixture := routedrives.SightFixtureOn(t, rig, func(*routedrives.SightFixture) {
		for index := range issues {
			body := map[string]any{"project": apitest.SightSeen, "title": fmt.Sprintf("Measured issue number %d", index), "force": true}
			if index%3 != 0 {
				body["parent"] = keys[index-index%3]
			}
			keys = append(keys, apitest.CreatedIssue(t, "an issue", rig.AsPerson(t, http.MethodPost, "/api/v1/issues", body)).Key)
		}
	})
	for index, key := range keys {
		if index%3 == 0 {
			document := testserver.CreateIssueDocument(t, rig.Handler, key, fmt.Sprintf("measured-%d.md", index), "What it must do.\n").ID
			apitest.SeedExec(t, rig.Database, "a gate", `insert into design_gates (issue, step, artifact_id, holds) values ($1, 'spec', $2, true)`, key, document)
		}
	}
	reasons := strings.Fields("tree_closed tree_parked label_off ancestry root_awaiting_person awaiting_children design_gate dispatch_blocker children_first task_stopped close_waits at_work unclassified")
	end := time.Now().UTC().Truncate(time.Second)
	start := end.Add(-24 * time.Hour)
	for minute := range minutes {
		var holds []string
		for place := range held {
			index := (minute + place) % issues
			reason, named := reasons[(minute/7+place)%len(reasons)], ""
			switch reason {
			case "label_off", "task_stopped", "close_waits", "at_work", "unclassified":
			default:
				heldBy := []string{keys[index-index%3]}
				if place%5 == 0 {
					heldBy = append(heldBy, fixture.Hidden.Issue)
				}
				named = fmt.Sprintf(`,"heldBy":["%s"]`, strings.Join(heldBy, `","`))
			}
			holds = append(holds, fmt.Sprintf(`{"issue":%q,"reason":%q%s}`, keys[index], reason, named))
		}
		apitest.SeedLegionObservation(t, rig.Database, apitest.SightSeen, legion.AdmissionKey, legion.FieldAdmission,
			`{"cap":4,"held":[`+strings.Join(holds, ",")+`]}`, start.Add(time.Duration(minute)*time.Minute))
	}
	apitest.SeedExec(t, rig.Database, "the tables' statistics", `analyze`)
	query := url.Values{"field": {legion.FieldAdmission}, "from": {start.Format(time.RFC3339)}, "to": {end.Format(time.RFC3339)}}
	path := "/api/v2/projects/" + apitest.SightSeen + "/legion/observations?" + query.Encode()
	var lines []string
	for _, reader := range []string{apitest.SightOutsider, apitest.SightControl} {
		var took []time.Duration
		var total, size int
		for range reads + 1 {
			began := time.Now()
			response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, reader)
			took = append(took, time.Since(began))
			apitest.RequireTaken(t, "read a day", response, http.StatusOK)
			size = response.Body.Len()
			total = apitest.DecodeBody[struct {
				Total int `json:"total"`
			}](t, response).Total
		}
		took = took[1:]
		slices.Sort(took)
		lines = append(lines, fmt.Sprintf("%s: median %s, fastest %s, slowest %s of %d reads; total %d, %d bytes", reader, took[reads/2], took[0], took[reads-1], reads, total, size))
	}
	t.Fatalf("MEASURED %d admissions of %d holds over a day\n%s", minutes, held, strings.Join(lines, "\n"))
}
