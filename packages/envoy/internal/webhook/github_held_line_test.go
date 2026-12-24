package webhook

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
)

// A CI delivery that names no pull request writes the webhook line its held write makes it, from
// what each record of its commit decided (heldDecision), whatever the order of the records: new
// where any record took it as new, otherwise change where any took it as a transition, and
// otherwise redelivery where each record held it already. So it is stored, a check run's with the
// observation new or change, where a record took it as new or changed; a duplicate, a check run's
// with the observation redelivery, where each record of the commit held it already, though none
// changed; ignored where the commit has no record or its one record was past its bounds, since the
// delivery goes on past that refusal; and refused where the write failed, a check run's with the
// observation of the records written before the failure. The Log is the process's and the
// package's other tests write lines beside this one, so each delivery carries a hook id of its own
// and the test reads only those lines.
func TestAHeldCIDeliveryWritesTheLineItsRecordsMakeIt(t *testing.T) {
	t.Parallel()
	lines := eventlinetest.Install(t, eventline.Listener, "held-line", time.Hour)
	record := func(number string, decision cistore.Decision, changed bool) cistore.HeldRecord {
		return cistore.HeldRecord{
			CIHead:   contracts.CIHead{Owner: "example-org", Repo: "example-repo", Number: number, SHA: heldSHA},
			Decision: decision, Changed: changed,
		}
	}
	newTo := []cistore.HeldRecord{record("7", cistore.DecisionNew, true)}
	changed := []cistore.HeldRecord{record("7", cistore.DecisionTransition, true)}
	redelivered := []cistore.HeldRecord{record("7", cistore.DecisionRepeat, false)}
	tooLarge := fmt.Errorf("record example-org/example-repo#7: %w", bus.ErrTooLarge)
	run := heldRunBody("unit", "15368", "feature/x", []any{})
	suite := map[string]any{
		"action": "completed",
		"check_suite": map[string]any{
			"id": float64(900), "status": "completed", "conclusion": "success", "head_sha": heldSHA, "head_branch": "feature/x",
			"app": map[string]any{"id": float64(15368)}, "updated_at": "2026-12-17T03:01:00Z", "pull_requests": []any{},
		},
		"repository": heldRepository(),
	}
	for i, row := range []struct {
		name        string
		event       string
		body        map[string]any
		records     []cistore.HeldRecord
		err         error
		status      int
		result      string
		observation string
	}{
		{"a run new to a record", "check_run", run, newTo, nil, http.StatusOK, "stored", "new"},
		{"a run that changed a record", "check_run", run, changed, nil, http.StatusOK, "stored", "change"},
		{"a suite that changed a record", "check_suite", suite, changed, nil, http.StatusOK, "stored", ""},
		{"a run's redelivery, which changed no record", "check_run", run, redelivered, nil, http.StatusOK, "duplicate", "redelivery"},
		{"a suite's redelivery, which changed no record", "check_suite", suite, redelivered, nil, http.StatusOK, "duplicate", ""},
		{
			"a run a record held already and another took as new", "check_run", run,
			[]cistore.HeldRecord{record("7", cistore.DecisionRepeat, false), record("8", cistore.DecisionTransition, true), record("9", cistore.DecisionNew, true)},
			nil, http.StatusOK, "stored", "new",
		},
		{
			"a run a record held already and another changed", "check_run", run,
			[]cistore.HeldRecord{record("7", cistore.DecisionRepeat, false), record("8", cistore.DecisionTransition, true)},
			nil, http.StatusOK, "stored", "change",
		},
		{
			"a run one record took as new and another held already", "check_run", run,
			[]cistore.HeldRecord{record("7", cistore.DecisionNew, true), record("8", cistore.DecisionRepeat, false)},
			nil, http.StatusOK, "stored", "new",
		},
		{
			"a run that changed one record and another held already", "check_run", run,
			[]cistore.HeldRecord{record("7", cistore.DecisionTransition, true), record("8", cistore.DecisionRepeat, false)},
			nil, http.StatusOK, "stored", "change",
		},
		{"a run whose commit has no record", "check_run", run, nil, nil, http.StatusOK, "ignored", ""},
		{"a run its one record refused past its bounds", "check_run", run, nil, tooLarge, http.StatusOK, "ignored", ""},
		{"a run that changed a record beside one past its bounds", "check_run", run, changed, tooLarge, http.StatusOK, "stored", "change"},
		{"a run whose held write failed after a record it changed", "check_run", run, changed, errors.New("store unavailable"), http.StatusServiceUnavailable, "refused", "change"},
	} {
		t.Run(row.name, func(t *testing.T) {
			hook := fmt.Sprintf("%d", 9000+i)
			recorder := &mockRecorder{heldRecords: row.records, heldErr: row.err}
			handler := GitHubHandler("s", "@legion", "77", &mockPublisher{}, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			raw, err := json.Marshal(row.body)
			if err != nil {
				t.Fatalf("encode the delivery: %v", err)
			}
			req := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(string(raw)))
			req.Header.Set("X-GitHub-Delivery", "d-"+hook)
			req.Header.Set("X-GitHub-Event", row.event)
			req.Header.Set("X-GitHub-Hook-ID", hook)
			req.Header.Set("X-Hub-Signature-256", githubSign("s", raw))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if response.Code != row.status || len(recorder.heldCalls) != 1 {
				t.Fatalf("status=%d held calls=%d, want %d and one held call", response.Code, len(recorder.heldCalls), row.status)
			}
			var got []map[string]any
			for _, entry := range lines.Entries(t) {
				if entry["event"] == "envoy.webhook" && entry["hook"] == hook {
					got = append(got, entry)
				}
			}
			if len(got) != 1 {
				t.Fatalf("the delivery wrote %d webhook lines, want one: %v", len(got), got)
			}
			observation, _ := got[0]["observation"].(string)
			if got[0]["webhook_event"] != row.event || got[0]["result"] != row.result || observation != row.observation {
				t.Fatalf("the webhook line is %v, want event %s, result %s and observation %q", got[0], row.event, row.result, row.observation)
			}
		})
	}
}
