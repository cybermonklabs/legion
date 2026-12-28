package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("run-reports", runReportTourSteps) }

const runReportSubmissionPattern = "/issues/{key}/runs/{run}/reports"

func runReportTourSteps() []tourStep {
	const run = "/issues/{key}/runs/{run}"
	const launches = run + "/launches/{number}"
	const submission = runReportSubmissionPattern
	var steps []tourStep
	for _, operation := range []struct {
		method, pattern string
		bound, reported bool
	}{
		{http.MethodPut, launches, false, false},
		{http.MethodDelete, launches, true, false},
		{http.MethodPut, submission, true, false},
		{http.MethodGet, run + "/report", true, true},
		{http.MethodGet, run + "/reports/{receipt}", true, true},
		{http.MethodPut, run + "/report-returns/{receipt}", true, true},
		{http.MethodPut, run + "/report-applications/{receipt}", true, true},
	} {
		steps = append(steps, tourStep{
			Method: operation.method, Pattern: operation.pattern, Status: http.StatusOK,
			Missing: []tourMissing{{Param: "run", Value: uuid.NewString(), Code: apicode.RunReportMissing}},
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				project := legionProjectOf(issue.Key)
				runID := uuid.NewString()
				tour.writeStep(t, issue, runID, implementerStart(daemonSessionOf(project)))
				daemon := outageByItsDaemon(t, tour, project, nil).As
				caller := newBrokerCaller(t)
				token := "run-report-tour-" + issue.Key
				answer := liveNamedToken(caller.jkt)
				answer.Projects, answer.Session = []string{project}, token
				tour.brokerSays(token, answer)
				worker := tourCaller{Token: token, Broker: caller}
				binding := report.Binding{Session: answer.Session, Start: 1, BindingID: uuid.NewString()}
				names := map[string]string{"key": issue.Key, "run": runID, "number": "1"}
				bind := tourRequest{Path: names, As: daemon, Body: binding, Query: url.Values{"report_write_route": {"reports"}}}
				if operation.bound {
					wantStatus(t, "bind the toured run", tour.send(t, tour.requireMounted(t, http.MethodPut, launches), bind, ""), http.StatusOK)
				}
				facts := report.Facts{Summary: "report for the route tour", Commit: "0123456789abcdef0123456789abcdef01234567", Body: "{}"}
				submit := tourRequest{Path: names, As: worker, Key: uuid.NewString(),
					Body: report.Submission{Launch: 1, BindingID: binding.BindingID, Facts: facts}}
				if operation.reported {
					accepted := wantStatus(t, "record a report for the tour", tour.send(t, tour.requireMounted(t, http.MethodPut, submission), submit, ""), http.StatusOK)
					names["receipt"] = decodeBody[report.Receipt](t, accepted).ID
				}
				switch {
				case operation.method == http.MethodPut && operation.pattern == launches:
					return bind
				case operation.method == http.MethodPut && operation.pattern == submission:
					return submit
				case operation.method == http.MethodGet:
					return tourRequest{Path: names, As: worker}
				case operation.pattern == run+"/report-returns/{receipt}":
					return tourRequest{Path: names, As: daemon, Body: runReportReturnInput{Reason: "The supplied head is no longer current"}}
				default:
					return tourRequest{Path: names, As: daemon}
				}
			},
		})
	}
	return steps
}
