//go:build testhooks

package rest_test

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/ciphercontrol"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// This test runs the broker's own judge against a Dispatch that serves, so it reaches the broker
// itself and not its fake.
func TestTheJudgeReadsPublicDispatchWithAccessAccountsListed(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	const publicTitle, publicSpec = "Public judge fixture", "# Public fixture\n\nThe model may read this."
	public := f.rig.Issue(t, apitest.BrokerTestProject, publicTitle, map[string]any{"spec": publicSpec, "assignee": apitest.BrokerTestPerson})
	private := f.rig.Issue(t, apitest.PrivateTestProject, "Private judge fixture", map[string]any{"spec": "# Hidden fixture\n\nThe model must never see this.", "assignee": apitest.BrokerTestPerson})
	publicAsk := f.answeredAsk(t, public, "Public question?")
	privateAsk := f.answeredAsk(t, private, "Private question?")
	f.rig.MakePrivate(t)
	dispatch := ciphertest.JudgeDispatch{BaseURL: f.url, HTTP: f.judge}

	for _, path := range judgeFixturePaths(private, privateAsk) {
		apitest.RequireTaken(t, "owner reads "+path, f.rig.AsPerson(t, http.MethodGet, path, nil), http.StatusOK)
	}
	issue, err := dispatch.Issue(t.Context(), public)
	if err != nil || issue.Key != public || issue.Title != publicTitle || !issue.HasSpec || strings.TrimSpace(issue.Spec) != publicSpec {
		t.Fatalf("public issue = %+v, %v; want its key, title and spec", issue, err)
	}
	ask, err := dispatch.Ask(t.Context(), publicAsk)
	if err != nil || ask.ID != publicAsk || ask.IssueKey != public || ask.State != "answered" || ask.Question != "Public question?" {
		t.Fatalf("public ask = %+v, %v; want the issue's answered question", ask, err)
	}
	if assignee, err := dispatch.Assignee(t.Context(), public); assignee != apitest.BrokerTestPerson || err != nil {
		t.Fatalf("public assignee = %q, %v; want %q", assignee, err, apitest.BrokerTestPerson)
	}
	for _, path := range judgeFixturePaths(private, privateAsk) {
		f.expectStatus(t, f.judge, http.MethodGet, path, http.StatusNotFound)
	}
	if assignee, err := dispatch.Assignee(t.Context(), private); assignee != "" || !errors.Is(err, ciphertest.ErrJudgeNoIssue) {
		t.Fatalf("private assignee = %q, %v; want no issue", assignee, err)
	}
	if ask, err := dispatch.Ask(t.Context(), privateAsk); ask.ID != "" || !errors.Is(err, ciphertest.ErrJudgeNoAsk) {
		t.Fatalf("private ask = %+v, %v; want no ask", ask, err)
	}
	broker := ciphertest.NewContractBroker(t, ciphertest.ContractConfig{
		Approver: apitest.ContractApprover, DispatchAccount: "system:serviceaccount:example-ns:example-dispatch",
		DaemonAccount: apitest.ContractDaemonAccount, TokenAudience: "agent-secrets", Lease: apitest.PastTheRun,
	})
	assertPrivateAssigneeFallsBack(t, broker, &dispatch, private)
	assertJudgeUsesPublicContentOnly(t, broker, f, dispatch, public, private, privateAsk)
}

func assertPrivateAssigneeFallsBack(t *testing.T, broker *ciphertest.ContractBroker, dispatch *ciphertest.JudgeDispatch, issue string) {
	t.Helper()
	logged := broker.ReadAssigneesFrom(dispatch)
	project, _, _ := strings.Cut(issue, "-")
	enrollment, key := broker.NewPodEnrollment(t, "legion-"+strings.ToLower(project+"-"+issue)+"-planner")
	recordID := requestSharedKey(t, broker, enrollment, key)
	approver := ciphercontrol.NewApprover(broker.URL, func() (string, error) { return broker.DispatchToken, nil }, http.DefaultClient)
	for _, reader := range []string{apitest.ContractApprover, apitest.ContractOther} {
		answer, err := approver.Pending(t.Context(), reader, ciphercontrol.Page{})
		if err != nil {
			t.Fatal(err)
		}
		list, err := answer.Read()
		if err != nil {
			t.Fatal(err)
		}
		if len(list.Pending) != 1 || list.Pending[0].RecordID != recordID {
			t.Errorf("the shared request is not listed for %s after an unreadable assignee", reader)
		}
	}
	if log := logged(); strings.Count(log, ciphertest.AssigneeUnreadMessage) != 1 || !strings.Contains(log, "issue="+issue) {
		t.Errorf("routing logged %d assignee failures; want one naming the missing issue %s", strings.Count(log, ciphertest.AssigneeUnreadMessage), issue)
	}
}

// requestSharedKey asks the broker for SHARED_KEY as enrollment, and requires it to wait on a person.
func requestSharedKey(t *testing.T, broker *ciphertest.ContractBroker, enrollment string, key *ecdsa.PrivateKey) (recordID string) {
	t.Helper()
	target := broker.URL + "/v1/requests"
	signed, err := ciphertest.SignRequest(key, broker.URL,
		[]ciphertest.AuthorizationDetail{{Type: "agent_secret", Identifier: "SHARED_KEY", Actions: []string{"inject"}}},
		"Check this shared credential", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	proof, err := ciphertest.SignProof(key, enrollment, http.MethodPost, target, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	body := strings.NewReader(apitest.AsJSON(t, map[string]any{"request": signed, "session_id": nil}))
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target, body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Proof", proof)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/requests = %d: %s (%v)", response.StatusCode, answer, err)
	}
	var created struct {
		State    string  `json:"state"`
		RecordID *string `json:"record_id"`
	}
	if err := json.Unmarshal(answer, &created); err != nil {
		t.Fatalf("decode create-request response: %v (body: %s)", err, answer)
	}
	if created.State != "pending" || created.RecordID == nil {
		t.Fatalf("request state = %q, record = %v; want a pending human decision", created.State, created.RecordID)
	}
	return *created.RecordID
}

func assertJudgeUsesPublicContentOnly(t *testing.T, broker *ciphertest.ContractBroker, f judgeDispatchFixture, dispatch ciphertest.JudgeDispatch, public, private, privateAsk string) {
	t.Helper()
	broker.ReadProjectsFrom(f.url, ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE",
		apitest.AccountTokenFile(t, f.issuer.MintMethod(t, apitest.ServiceTokenAudience))))
	enrollment, _ := broker.NewSessionEnrollment(t, apitest.BrokerTestPerson)
	modelCalls := make(chan []byte, 4)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		modelCalls <- body
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer model.Close()
	runner := broker.NewJudgeRunner(t, ciphertest.JudgeRun{
		Dispatch: dispatch, ModelURL: model.URL, EnrollmentID: enrollment, Secret: "SHARED_KEY", Approver: apitest.ContractApprover,
	})
	runner.Consider("Read the decision on " + private)
	row := testwait.Receive(t, "private request handed to a person", runner.Handoffs)
	if row["asked"] != false || !strings.Contains(apitest.AsJSON(t, row), "belongs to a private project") || len(runner.Reads) != 0 || len(modelCalls) != 0 {
		t.Fatalf("private request: row=%v, content reads=%d, model calls=%d; want project handoff before any content read", row, len(runner.Reads), len(modelCalls))
	}

	runner.Consider("Read dispatch://" + public + "/ask/" + privateAsk)
	row = testwait.Receive(t, "public request completed after the model call", runner.Handoffs)
	if row["asked"] != true || len(runner.Reads) != 3 || len(modelCalls) == 0 {
		t.Fatalf("public reason: row=%v, content reads=%d, model calls=%d; want model input after exactly three content reads", row, len(runner.Reads), len(modelCalls))
	}
	body := <-modelCalls
	var last ciphertest.JudgeRead
	for range 3 {
		last = <-runner.Reads
	}
	if last.Path != "/api/v1/asks/"+privateAsk || last.Status != http.StatusNotFound {
		t.Fatalf("cited private ask read = %+v; want the actual private UUID and 404", last)
	}
	var call struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &call); err != nil {
		t.Fatal(err)
	}
	for _, message := range call.Messages {
		if message.Role != "user" {
			continue
		}
		var text string
		if json.Unmarshal(message.Content, &text) != nil {
			var parts []struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal(message.Content, &parts); err != nil || len(parts) != 1 {
				t.Fatalf("cannot read the model's user message: %v", err)
			}
			text = parts[0].Text
		}
		var data ciphertest.JudgeData
		if err := json.Unmarshal([]byte(text), &data); err != nil {
			t.Fatal(err)
		}
		if data.Issue == nil || data.Issue.Key != public || !data.Issue.Found ||
			data.Ask == nil || data.Ask.ID != privateAsk || data.Ask.State != "not found" ||
			data.Ask.Question != "" || data.Ask.Text != "" || data.Ask.AnsweredBy != "" ||
			data.Ask.IssueKey != "" || len(data.Ask.Options) != 0 || len(data.Ask.Selected) != 0 {
			t.Fatalf("the model did not receive the public issue and only the private ask's ID and missing state: %s", text)
		}
		return
	}
	t.Fatal("the model received no user message")
}
