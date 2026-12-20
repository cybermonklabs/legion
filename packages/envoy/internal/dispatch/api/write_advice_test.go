package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type testAdviceAsk struct {
	ID       string `json:"id"`
	Question string `json:"question"`
}

type testWriteAdvice struct {
	IssueStatus             string                `json:"issue_status"`
	SessionWritesSinceHuman int                   `json:"session_writes_since_human"`
	YourOpenAsks            []testAdviceAsk       `json:"your_open_asks"`
	DecisionBlocks          *int                  `json:"decision_blocks"`
	DecisionBlocksAdded     *int                  `json:"decision_blocks_added"`
	SupersededApproval      *supersededApproval   `json:"superseded_approval"`
	MovedApprovalRequest    *movedApprovalRequest `json:"moved_approval_request"`
	LegionManagedStatus     *bool                 `json:"legion_managed_status"`
	UnparsedOpeners         *struct {
		Count    int      `json:"count"`
		Examples []string `json:"examples"`
	} `json:"unparsed_openers"`
}

type testAdviceEnvelope struct {
	Advice *testWriteAdvice `json:"advice"`
}

func createAdviceProject(t *testing.T, handler http.Handler, key string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": key, "name": key + " project",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
}

func createAdviceIssue(t *testing.T, handler http.Handler, project, title string, spec *string) struct {
	Key               string           `json:"key"`
	PrimaryArtifactID string           `json:"primary_artifact_id"`
	Advice            *testWriteAdvice `json:"advice"`
} {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	if spec != nil {
		body["spec"] = *spec
	}
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[struct {
		Key               string           `json:"key"`
		PrimaryArtifactID string           `json:"primary_artifact_id"`
		Advice            *testWriteAdvice `json:"advice"`
	}](t, response)
}

func adviceFromResponse(t *testing.T, responseCode int, responseBody string) *testWriteAdvice {
	t.Helper()
	if responseCode != http.StatusCreated && responseCode != http.StatusOK {
		t.Fatalf("write: status=%d body=%s", responseCode, responseBody)
	}
	var envelope testAdviceEnvelope
	if err := json.Unmarshal([]byte(responseBody), &envelope); err != nil {
		t.Fatalf("decode advice response %q: %v", responseBody, err)
	}
	if envelope.Advice == nil {
		t.Fatalf("response omitted advice: %s", responseBody)
	}
	return envelope.Advice
}

func adviceSessionActor(id string) map[string]any {
	return map[string]any{"kind": "session", "id": id}
}

func TestWriteAdviceCountsDecisionBlocksAtDocumentWriteTime(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createAdviceProject(t, handler, "ADVICE")

	withoutBlocks := "# Proposal\n\nNo decision here.\n"
	without := createAdviceIssue(t, handler, "ADVICE", "No decisions", &withoutBlocks)
	if without.Advice == nil || without.Advice.DecisionBlocks == nil || *without.Advice.DecisionBlocks != 0 {
		t.Fatalf("zero-block issue advice = %#v", without.Advice)
	}

	withBlocks := `# Proposal

:::ask{#first urgency="med" multiple="false" state="open"}
Which path?
:::

:::ask{#second urgency="high" multiple="false" state="answered" answered_by="alice" answered_at="2026-09-12T13:20:00Z" selected="[&#x22;REST&#x22;]" answer="Ship REST first."}
Which transport?

* REST: Existing platform
* gRPC: Adds streaming
:::
`
	with := createAdviceIssue(t, handler, "ADVICE", "Two decisions", &withBlocks)
	if with.Advice == nil || with.Advice.DecisionBlocks == nil || *with.Advice.DecisionBlocks != 2 {
		t.Fatalf("two-block issue advice = %#v", with.Advice)
	}

	withoutSpec := createAdviceIssue(t, handler, "ADVICE", "No spec", nil)
	if withoutSpec.Advice == nil {
		t.Fatal("issue created without a spec omitted advice")
	}
	if withoutSpec.Advice.DecisionBlocks != nil {
		t.Fatalf("decision_blocks of an issue created without a spec = %d, want absent", *withoutSpec.Advice.DecisionBlocks)
	}
	if withoutSpec.Advice.YourOpenAsks == nil {
		t.Fatal("human issue-create your_open_asks decoded as nil, want []")
	}

	projectUpload := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/ADVICE/artifacts", map[string]string{
		"name": "project-spec.md", "content": withBlocks,
	}, "alice")
	if projectUpload.Code != http.StatusCreated {
		t.Fatalf("project upload: status=%d body=%s", projectUpload.Code, projectUpload.Body.String())
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(projectUpload.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode project upload: %v", err)
	}
	var projectAdvice map[string]json.RawMessage
	if err := json.Unmarshal(raw["advice"], &projectAdvice); err != nil {
		t.Fatalf("decode project advice: %v body=%s", err, projectUpload.Body.String())
	}
	if len(projectAdvice) != 1 {
		t.Fatalf("project advice keys = %v, want decision_blocks only", projectAdvice)
	}
	var projectCount int
	if err := json.Unmarshal(projectAdvice["decision_blocks"], &projectCount); err != nil || projectCount != 2 {
		t.Fatalf("project decision_blocks = %d err=%v", projectCount, err)
	}
	issueUpload := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+with.Key+"/artifacts", map[string]string{
		"name": "questions.md", "content": withBlocks,
	}, "alice")
	issueUploadAdvice := adviceFromResponse(t, issueUpload.Code, issueUpload.Body.String())
	if issueUploadAdvice.DecisionBlocks == nil || *issueUploadAdvice.DecisionBlocks != 2 {
		t.Fatalf("issue artifact decision_blocks = %#v, want 2", issueUploadAdvice.DecisionBlocks)
	}
	if issueUploadAdvice.IssueStatus != "triage" {
		t.Fatalf("issue artifact status = %q, want triage", issueUploadAdvice.IssueStatus)
	}
}

func TestWriteAdviceOmitsDecisionBlocksWhenMarkdownCannotBeParsed(t *testing.T) {
	t.Parallel()
	blocks := readDocumentBlocks(":::callout{#broken}\nUnclosed\n")
	if blocks != nil {
		t.Fatalf("invalid markdown document blocks = %#v, want absent", blocks)
	}
	encoded, err := json.Marshal(withAdvice(map[string]bool{"ok": true}, &writeAdvice{
		IssueStatus: "triage", YourOpenAsks: []adviceAsk{}, documentBlocks: blocks,
	}))
	if err != nil {
		t.Fatalf("marshal advice: %v", err)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &envelope); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	var rawAdvice map[string]json.RawMessage
	if err := json.Unmarshal(envelope["advice"], &rawAdvice); err != nil {
		t.Fatalf("decode advice: %v", err)
	}
	for _, field := range []string{"decision_blocks", "unparsed_openers"} {
		if _, exists := rawAdvice[field]; exists {
			t.Fatalf("parse failure emitted %s: %s", field, encoded)
		}
	}
}

// An advised response is the payload's own fields with "advice" after them, each value byte for
// byte as it encodes alone, with no comma after a payload that has no field; a payload that is no
// JSON object is refused.
func TestAnAdvisedResponseWritesTheAdviceAfterThePayloadsOwnFields(t *testing.T) {
	t.Parallel()
	advice := map[string]int{"decision_blocks": 2}
	for _, row := range []struct {
		name    string
		payload any
		want    string
	}{
		{"fields", map[string]any{"key": "ACME-1", "ok": true}, `{"key":"ACME-1","ok":true,"advice":{"decision_blocks":2}}`},
		{"no field", struct{}{}, `{"advice":{"decision_blocks":2}}`},
	} {
		encoded, err := json.Marshal(withRawAdvice(row.payload, advice))
		if err != nil || string(encoded) != row.want {
			t.Errorf("%s: %s, %v; want %s", row.name, encoded, err, row.want)
		}
	}
	for _, payload := range []any{[]int{1}, "text", nil} {
		if encoded, err := json.Marshal(withRawAdvice(payload, advice)); err == nil {
			t.Errorf("payload %#v: %s, want a refusal", payload, encoded)
		}
	}
}

// A code block before an ask - a spec that shows a snippet, then asks about it - neither hides the
// ask from the count nor adds the opening quoted in the code to the openings stored as text.
func TestReadDocumentBlocksReadsPastCode(t *testing.T) {
	t.Parallel()
	blocks := readDocumentBlocks("Context\n\n```md\n:::ask{urgency=\"med\"}\n```\n\n:::ask{urgency=\"med\"}\nShip it?\n:::\n\nThen write :::callout{kind=\"note\"} as text.\n")
	if blocks == nil || blocks.DecisionBlocks != 1 || blocks.UnparsedOpeners == nil || blocks.UnparsedOpeners.Count != 1 {
		t.Fatalf("blocks = %#v (unparsed %#v), want one ask block and the one opening after it", blocks, blocks.UnparsedOpeners)
	}
}

// An opening longer than the stretch an example quotes - a long name, or a long run of colons - is
// quoted whole rather than taking the write's response down after the write committed.
func TestReadDocumentBlocksQuotesLongOpenings(t *testing.T) {
	t.Parallel()
	name := strings.Repeat("n", 90)
	colons := strings.Repeat(":", 90)
	blocks := readDocumentBlocks("Write :::" + name + "{a=\"b\"} and " + colons + "ask{} as text.\n")
	if blocks == nil || blocks.UnparsedOpeners == nil || blocks.UnparsedOpeners.Count != 2 ||
		!strings.Contains(blocks.UnparsedOpeners.Examples[0], ":::"+name+"{") || !strings.Contains(blocks.UnparsedOpeners.Examples[1], colons+"ask{") {
		t.Fatalf("blocks = %#v, want both long openings quoted whole", blocks)
	}
}

// A typed block opening a document stores as text - inside a line, where the parser cannot make
// it a block - is reported beside the decision-block count, so a writer who meant a block hears
// that it is text rather than only that the document holds no decisions (LEGION-416). A mention
// in code is not an opening, and a document whose openings all became blocks reports none.
func TestWriteAdviceReportsTypedBlockOpeningsStoredAsText(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createAdviceProject(t, handler, "OPENERS")

	asText := "Intro 27::::ask{urgency=\"med\"} Ship it? 33:::: 57::::ask{urgency=\"low\"} Later?\n\nThe syntax is `:::ask{urgency=\"med\"}`.\n"
	created := createAdviceIssue(t, handler, "OPENERS", "Openings as text", &asText)
	if created.Advice == nil || created.Advice.DecisionBlocks == nil || *created.Advice.DecisionBlocks != 0 {
		t.Fatalf("advice = %#v, want decision_blocks 0", created.Advice)
	}
	openers := created.Advice.UnparsedOpeners
	if openers == nil || openers.Count != 2 || len(openers.Examples) != 2 ||
		!strings.Contains(openers.Examples[0], `::::ask{urgency="med"}`) || !strings.Contains(openers.Examples[1], `::::ask{urgency="low"}`) {
		t.Fatalf("unparsed_openers = %#v, want the two openings inside the line and not the one in code", openers)
	}

	asBlock := "Context\n\n:::ask{urgency=\"med\"}\nShip it?\n:::\n\nThe syntax is `:::ask{urgency=\"med\"}`.\n"
	parsed := createAdviceIssue(t, handler, "OPENERS", "Opening as a block", &asBlock)
	if parsed.Advice == nil || parsed.Advice.DecisionBlocks == nil || *parsed.Advice.DecisionBlocks != 1 || parsed.Advice.UnparsedOpeners != nil {
		t.Fatalf("advice = %#v, want one ask block and no unparsed_openers", parsed.Advice)
	}

	projectUpload := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/OPENERS/artifacts", map[string]string{
		"name": "notes.md", "content": asText,
	}, "alice")
	if projectAdvice := adviceFromResponse(t, projectUpload.Code, projectUpload.Body.String()); projectAdvice.UnparsedOpeners == nil || projectAdvice.UnparsedOpeners.Count != 2 {
		t.Fatalf("project document advice = %#v, want two unparsed openers", projectAdvice)
	}
}

func TestWriteAdviceCountsSessionWritesSinceLastHumanEvent(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{clock: clocktest.Held(), settle: pastTheRun})
	createAdviceProject(t, handler, "COUNT")
	spec := "# Count\n"
	issue := createAdviceIssue(t, handler, "COUNT", "Count writes", &spec)
	actor := adviceSessionActor("session-counter")
	path := "/api/v1/issues/" + issue.Key + "/messages"

	for want := 1; want <= 3; want++ {
		response := sessionRequest(t, handler, http.MethodPost, path, map[string]any{
			"body": "session message", "actor": actor,
		})
		advice := adviceFromResponse(t, response.Code, response.Body.String())
		if advice.SessionWritesSinceHuman != want {
			t.Fatalf("message %d count = %d, want %d", want, advice.SessionWritesSinceHuman, want)
		}
	}

	humanComment := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{
		"body": "human response",
	}, "alice")
	if advice := adviceFromResponse(t, humanComment.Code, humanComment.Body.String()); advice.SessionWritesSinceHuman != 0 {
		t.Fatalf("human comment count = %d, want 0", advice.SessionWritesSinceHuman)
	}
	afterComment := sessionRequest(t, handler, http.MethodPost, path, map[string]any{"body": "after comment", "actor": actor})
	if advice := adviceFromResponse(t, afterComment.Code, afterComment.Body.String()); advice.SessionWritesSinceHuman != 1 {
		t.Fatalf("count after human comment = %d, want 1", advice.SessionWritesSinceHuman)
	}

	patch := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice")
	if advice := adviceFromResponse(t, patch.Code, patch.Body.String()); advice.SessionWritesSinceHuman != 0 {
		t.Fatalf("human patch count = %d, want 0", advice.SessionWritesSinceHuman)
	}
	afterPatch := sessionRequest(t, handler, http.MethodPost, path, map[string]any{"body": "after patch", "actor": actor})
	if advice := adviceFromResponse(t, afterPatch.Code, afterPatch.Body.String()); advice.SessionWritesSinceHuman != 1 {
		t.Fatalf("count after human patch = %d, want 1", advice.SessionWritesSinceHuman)
	}

	reset := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{"body": "reset before ask"}, "alice")
	if reset.Code != http.StatusCreated {
		t.Fatalf("reset comment: status=%d body=%s", reset.Code, reset.Body.String())
	}
	ask := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Does an ask count?", "actor": actor,
	})
	if advice := adviceFromResponse(t, ask.Code, ask.Body.String()); advice.SessionWritesSinceHuman != 1 {
		t.Fatalf("ask.opened count = %d, want 1", advice.SessionWritesSinceHuman)
	}

	reset = dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{"body": "reset before system"}, "alice")
	if reset.Code != http.StatusCreated {
		t.Fatalf("second reset comment: status=%d body=%s", reset.Code, reset.Body.String())
	}
	beforeSystem := sessionRequest(t, handler, http.MethodPost, path, map[string]any{"body": "before system", "actor": actor})
	if advice := adviceFromResponse(t, beforeSystem.Code, beforeSystem.Body.String()); advice.SessionWritesSinceHuman != 1 {
		t.Fatalf("count before system event = %d, want 1", advice.SessionWritesSinceHuman)
	}
	appendAdviceSystemEvent(t, database, issue.Key)
	afterSystem := sessionRequest(t, handler, http.MethodPost, path, map[string]any{"body": "after system", "actor": actor})
	if advice := adviceFromResponse(t, afterSystem.Code, afterSystem.Body.String()); advice.SessionWritesSinceHuman != 2 {
		t.Fatalf("system event changed count: got %d, want 2", advice.SessionWritesSinceHuman)
	}
}

// Each session hears its own consecutive-write count, not the issue's: the client renders the
// number as "You've sent N messages on KEY with no human response", so a second session's writes
// must not inflate the first session's count, and a human event resets both.
func TestWriteAdviceCountsOnlyTheCallingSessionsOwnWrites(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{clock: clocktest.Held(), settle: pastTheRun})
	createAdviceProject(t, handler, "OWN")
	spec := "# Own writes\n"
	issue := createAdviceIssue(t, handler, "OWN", "Own writes", &spec)
	path := "/api/v1/issues/" + issue.Key + "/messages"
	first := adviceSessionActor("session-first")
	second := adviceSessionActor("session-second")

	post := func(actor any, body string) int {
		t.Helper()
		response := sessionRequest(t, handler, http.MethodPost, path, map[string]any{
			"body": body, "actor": actor,
		})
		return adviceFromResponse(t, response.Code, response.Body.String()).SessionWritesSinceHuman
	}

	if got := post(first, "first one"); got != 1 {
		t.Fatalf("first session's first message count = %d, want 1", got)
	}
	if got := post(second, "second one"); got != 1 {
		t.Fatalf("second session's first message count = %d, want 1", got)
	}
	if got := post(second, "second two"); got != 2 {
		t.Fatalf("second session's second message count = %d, want 2", got)
	}
	if got := post(first, "first two"); got != 2 {
		t.Fatalf("first session's second message count = %d, want 2", got)
	}

	human := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{
		"body": "human response",
	}, "alice")
	if human.Code != http.StatusCreated {
		t.Fatalf("human comment: status=%d body=%s", human.Code, human.Body.String())
	}
	if got := post(first, "first after human"); got != 1 {
		t.Fatalf("first session's count after human event = %d, want 1", got)
	}
	if got := post(second, "second after human"); got != 1 {
		t.Fatalf("second session's count after human event = %d, want 1", got)
	}
}

func appendAdviceSystemEvent(t *testing.T, database *store.Store, issueKey string) {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin system event: %v", err)
	}
	defer tx.Rollback(context.Background())
	broker := events.NewBroker()
	if _, err := broker.Append(context.Background(), tx, issueOwner(issueKey).event(
		"system.test", model.Actor{Kind: "system", ID: "test-system"}, map[string]bool{"ok": true},
	)); err != nil {
		t.Fatalf("append system event: %v", err)
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit system event: %v", err)
	}
}

func TestWriteAdviceListsOnlyCallersOpenAsksAndExcludesCreatedAsk(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createAdviceProject(t, handler, "ASKS")
	spec := "# Asks\n"
	issue := createAdviceIssue(t, handler, "ASKS", "Open asks", &spec)
	actorA := adviceSessionActor("session-a")
	actorB := adviceSessionActor("session-b")

	created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which option?", "actor": actorA,
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", created.Code, created.Body.String())
	}
	var askResponse struct {
		ID     string           `json:"id"`
		Advice *testWriteAdvice `json:"advice"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &askResponse); err != nil {
		t.Fatalf("decode created ask: %v", err)
	}
	if askResponse.Advice == nil || len(askResponse.Advice.YourOpenAsks) != 0 || askResponse.Advice.YourOpenAsks == nil {
		t.Fatalf("created ask advice = %#v, want non-nil empty your_open_asks", askResponse.Advice)
	}

	messagePath := "/api/v1/issues/" + issue.Key + "/messages"
	messageA := sessionRequest(t, handler, http.MethodPost, messagePath, map[string]any{"body": "from A", "actor": actorA})
	adviceA := adviceFromResponse(t, messageA.Code, messageA.Body.String())
	if len(adviceA.YourOpenAsks) != 1 || adviceA.YourOpenAsks[0].ID != askResponse.ID || adviceA.YourOpenAsks[0].Question != "Which option?" {
		t.Fatalf("session A open asks = %#v", adviceA.YourOpenAsks)
	}

	messageB := sessionRequest(t, handler, http.MethodPost, messagePath, map[string]any{"body": "from B", "actor": actorB})
	adviceB := adviceFromResponse(t, messageB.Code, messageB.Body.String())
	if len(adviceB.YourOpenAsks) != 0 || adviceB.YourOpenAsks == nil {
		t.Fatalf("session B open asks = %#v, want []", adviceB.YourOpenAsks)
	}

	resolved := sessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askResponse.ID+"/resolve", map[string]any{
		"kind": "resolved", "reason": "Decided elsewhere", "actor": actorA,
	})
	if resolved.Code != http.StatusOK {
		t.Fatalf("resolve ask: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	afterResolve := sessionRequest(t, handler, http.MethodPost, messagePath, map[string]any{"body": "after resolve", "actor": actorA})
	adviceAfterResolve := adviceFromResponse(t, afterResolve.Code, afterResolve.Body.String())
	if len(adviceAfterResolve.YourOpenAsks) != 0 || adviceAfterResolve.YourOpenAsks == nil {
		t.Fatalf("resolved ask remains in advice: %#v", adviceAfterResolve.YourOpenAsks)
	}
}

func TestWriteAdviceLimitsOpenAsksToTwoOldest(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{clock: clocktest.Held(), settle: pastTheRun})
	createAdviceProject(t, handler, "LIMIT")
	spec := "# Limited advice\n"
	issue := createAdviceIssue(t, handler, "LIMIT", "Limit open asks", &spec)
	actor := adviceSessionActor("session-limit")
	ids := make([]string, 0, 3)
	for _, question := range []string{"First?", "Second?", "Third?"} {
		response := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": question, "actor": actor,
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", question, response.Code, response.Body.String())
		}
		var created struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
			t.Fatalf("decode %q: %v", question, err)
		}
		ids = append(ids, created.ID)
	}

	message := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "show blockers", "actor": actor,
	})
	advice := adviceFromResponse(t, message.Code, message.Body.String())
	if len(advice.YourOpenAsks) != 2 ||
		advice.YourOpenAsks[0].ID != ids[0] ||
		advice.YourOpenAsks[1].ID != ids[1] {
		t.Fatalf("open asks = %#v, want the two oldest ids %q, %q", advice.YourOpenAsks, ids[0], ids[1])
	}
}

func TestWriteAdviceReportsIssueStatusAtWriteTime(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createAdviceProject(t, handler, "STATUS")
	spec := "# Status\n"
	issue := createAdviceIssue(t, handler, "STATUS", "Status advice", &spec)
	actor := adviceSessionActor("session-status")
	path := "/api/v1/issues/" + issue.Key + "/messages"

	triage := sessionRequest(t, handler, http.MethodPost, path, map[string]any{"body": "triage write", "actor": actor})
	if advice := adviceFromResponse(t, triage.Code, triage.Body.String()); advice.IssueStatus != "triage" {
		t.Fatalf("triage message status = %q", advice.IssueStatus)
	}
	patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "in_progress"}, "alice")
	if advice := adviceFromResponse(t, patched.Code, patched.Body.String()); advice.IssueStatus != "in_progress" {
		t.Fatalf("patch status = %q", advice.IssueStatus)
	}
	edited := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":   []map[string]string{{"op": "replace", "find": "Status", "with": "Progress"}},
		"actor": actor,
	})
	editAdvice := adviceFromResponse(t, edited.Code, edited.Body.String())
	if editAdvice.IssueStatus != "in_progress" || editAdvice.DecisionBlocks != nil {
		t.Fatalf("edit advice = %#v, want in-progress status without decision_blocks", editAdvice)
	}
	inProgress := sessionRequest(t, handler, http.MethodPost, path, map[string]any{"body": "in-progress write", "actor": actor})
	if advice := adviceFromResponse(t, inProgress.Code, inProgress.Body.String()); advice.IssueStatus != "in_progress" {
		t.Fatalf("post-patch message status = %q", advice.IssueStatus)
	}
}

// decisionBlockInsert is a row of testdata/decision-block-inserts.json: markdown an edit inserts,
// and the ids of the ask blocks the server adds for it, in document order.
type decisionBlockInsert struct {
	Name     string   `json:"name"`
	Markdown string   `json:"markdown"`
	Asks     []string `json:"asks"`
}

func readDecisionBlockInserts(t *testing.T) []decisionBlockInsert {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "decision-block-inserts.json"))
	if err != nil {
		t.Fatalf("read the decision-block table: %v", err)
	}
	var rows []decisionBlockInsert
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("decode the decision-block table: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("the decision-block table holds no row")
	}
	return rows
}

// rawAdviceFields reads a write response's advice as raw JSON, so a test can tell a field that
// was omitted from one that came back false, which a decode into testWriteAdvice cannot.
func rawAdviceFields(t *testing.T, what, responseBody string) map[string]json.RawMessage {
	t.Helper()
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal([]byte(responseBody), &envelope); err != nil {
		t.Fatalf("decode %s: %v body=%s", what, err, responseBody)
	}
	var rawAdvice map[string]json.RawMessage
	if err := json.Unmarshal(envelope["advice"], &rawAdvice); err != nil {
		t.Fatalf("decode %s advice: %v body=%s", what, err, responseBody)
	}
	return rawAdvice
}

// A Legion child issue sits in triage until its daemon releases it, so a write there has to say
// who owns the status: the client prints no triage line on such an issue rather than telling the
// session to do the one thing the daemon undoes. The answer is the claim routes' own helper, so
// it reads the label in whatever case it was typed and the issue's parents' labels too, and it is
// resolved only where it decides that line - a session's write on an issue still in triage.
func TestWriteAdviceAnswersWhoOwnsTheIssuesStatus(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	actor := adviceSessionActor("session-owner")

	parent := labelledIssueKey(t, handler, "OWNED", "Split the billing worker", []string{"legion"}, "")
	child := labelledIssueKey(t, handler, "OWNED", "Draft an invoice renderer", nil, parent)
	for _, want := range []struct {
		name    string
		key     string
		managed bool
	}{
		{"the legion label", labelledIssueKey(t, handler, "OWNED", "Rotate the certificates", []string{"legion"}, ""), true},
		{"the label as Legion", labelledIssueKey(t, handler, "OWNED", "Back up the volume", []string{"Legion"}, ""), true},
		{"a child under a labelled parent", child, true},
		// Two links below the label: the answer is the recursive walk's, not a parent lookup's.
		{"a grandchild under a labelled root", labelledIssueKey(t, handler, "OWNED", "Number the invoices", nil, child), true},
		// A third case: the match is on lower(label), not on the two spellings above.
		{"the label as LEGION", labelledIssueKey(t, handler, "OWNED", "Drain the queue", []string{"LEGION"}, ""), true},
		{"no such label on it or above it", labelledIssueKey(t, handler, "OWNED", "Tidy the checklist", []string{"infra"}, ""), false},
	} {
		t.Run(want.name, func(t *testing.T) {
			written := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+want.key+"/messages", map[string]any{
				"body": "session write", "actor": actor,
			})
			advice := adviceFromResponse(t, written.Code, written.Body.String())
			if advice.LegionManagedStatus == nil || *advice.LegionManagedStatus != want.managed {
				t.Fatalf("advice legion_managed_status = %#v, want %v", advice.LegionManagedStatus, want.managed)
			}
		})
	}

	// A human's write is answered before the savepoint and runs no advice query, so it must omit
	// the field rather than claim Legion does not own the status.
	human := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+parent+"/messages", map[string]any{
		"body": "human write",
	}, "alice")
	if human.Code != http.StatusCreated {
		t.Fatalf("human message: status=%d body=%s", human.Code, human.Body.String())
	}
	if _, asked := rawAdviceFields(t, "a human write", human.Body.String())["legion_managed_status"]; asked {
		t.Fatalf("human write advice carried legion_managed_status: %s", human.Body.String())
	}
}

// The walk runs where its answer is used and nowhere else: an issue past triage prints no triage
// line whatever the answer would be, so an ordinary write on an ordinary issue gains no query.
func TestWriteAdviceLeavesWhoOwnsTheStatusUnaskedPastTriage(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	key := labelledIssueKey(t, handler, "PAST", "Already under way", []string{"legion"}, "")
	moved := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{
		"status": "in_progress",
	}, "alice")
	if moved.Code != http.StatusOK {
		t.Fatalf("move the issue out of triage: status=%d body=%s", moved.Code, moved.Body.String())
	}

	written := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/messages", map[string]any{
		"body": "session write", "actor": adviceSessionActor("session-past-triage"),
	})
	if advice := adviceFromResponse(t, written.Code, written.Body.String()); advice.IssueStatus != "in_progress" {
		t.Fatalf("advice issue_status = %q, want in_progress", advice.IssueStatus)
	}
	if _, asked := rawAdviceFields(t, "a write past triage", written.Body.String())["legion_managed_status"]; asked {
		t.Fatalf("a write past triage asked who owns the status: %s", written.Body.String())
	}
}

// The walk is the last advice query and the only one whose failure the advice survives: every
// issue is created in triage, so it runs for every session-authored `dispatch issue`, and
// dropping the whole advice for it would drop the two queries already answered - and, on a
// creation, every suggestion that creation would have offered, since issue_create.go computes
// and persists them only once the advice survives, after it. A failed walk costs its own field
// alone.
func TestWriteAdviceKeepsItsFieldsWhenTheLegionWalkFails(t *testing.T) {
	t.Parallel()
	handler, _ := newFailingAdviceHandler(t, "legion_managed_status", 0)
	createAdviceProject(t, handler, "WALK")
	spec := "# Walk failure\n"
	issue := createAdviceIssue(t, handler, "WALK", "Failed label walk", &spec)
	actor := adviceSessionActor("session-walk")

	asked := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which transport?", "actor": actor,
	})
	if asked.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	askID := decodeBody[struct {
		ID string `json:"id"`
	}](t, asked).ID

	written := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "the walk is not the advice", "actor": actor,
	})
	advice := adviceFromResponse(t, written.Code, written.Body.String())
	if advice.IssueStatus != "triage" {
		t.Fatalf("advice issue_status = %q, want triage: %s", advice.IssueStatus, written.Body.String())
	}
	if advice.SessionWritesSinceHuman != 2 {
		t.Fatalf("advice session_writes_since_human = %d, want 2: %s", advice.SessionWritesSinceHuman, written.Body.String())
	}
	if len(advice.YourOpenAsks) != 1 || advice.YourOpenAsks[0].ID != askID {
		t.Fatalf("advice your_open_asks = %#v, want the open ask %q", advice.YourOpenAsks, askID)
	}
	if _, answered := rawAdviceFields(t, "a write whose walk failed", written.Body.String())["legion_managed_status"]; answered {
		t.Fatalf("a failed walk must omit legion_managed_status rather than answer it: %s", written.Body.String())
	}
}

// A cancel of the advice's bound that Postgres raises late, on the statement after the one the
// bound cut, can land on the end of one of the two reads the advice nests on a savepoint of its
// own: the declined asks and the walk for who owns the status. It costs that read its own line and
// nothing else (readOnSavepoint): the write commits, the rest of the advice is answered, the read
// after the declined asks among it, and the one line logged names the read and the bound's
// cancel. The cancel is left pending right after the read's own statement (lateCancel), so the
// statement Postgres cancels is the read's end.
func TestALateCancelOnANestedAdviceReadsEndCostsThatReadAlone(t *testing.T) {
	t.Parallel()
	const question = "Which transport should the billing exporter use?"
	const note = "I have no view on this one; pick what the team can run."
	for _, read := range []string{"declined_asks", "legion_managed_status"} {
		t.Run(read, func(t *testing.T) {
			t.Parallel()
			logs, logger := serverLog()
			late := &lateCancel{t: t}
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
				clock: clocktest.Held(), settle: pastTheRun, logger: logger, tracer: late,
			})
			late.database = database
			createAdviceProject(t, handler, "LATE")
			spec := "# Late cancel\n"
			issue := createAdviceIssue(t, handler, "LATE", "A late cancel", &spec)
			declinedID := openAskAs(t, handler, issue.Key, "session-late", question)
			declineTheAsk(t, handler, declinedID, note)
			// An open ask of the same session, so your_open_asks has something to lose. It is the
			// first write since the person's decline, which is the human event the count runs from.
			blocker := openAskAs(t, handler, issue.Key, "session-late", "Which region holds the replica?")

			served.adviceQueryHook = func(_ context.Context, tx pgx.Tx, query string) error {
				if query == read {
					late.next.Store(tx.Conn())
				}
				return nil
			}
			const asked = "Which store should the exporter write to?"
			written := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
				"question": asked, "actor": adviceSessionActor("session-late"),
			})
			if !late.planted.Load() {
				t.Fatalf("no cancel was left pending at the end of the %s read: status=%d body=%s", read, written.Code, written.Body.String())
			}
			if written.Code != http.StatusCreated {
				t.Fatalf("the ask whose %s read met the cancel at its end: status=%d body=%s", read, written.Code, written.Body.String())
			}
			var stored int
			if err := database.Pool.QueryRow(testwait.Context(t), `select count(*) from asks where issue_key = $1 and question = $2`, issue.Key, asked).Scan(&stored); err != nil {
				t.Fatalf("count the asks stored with the written question: %v", err)
			}
			if stored != 1 {
				t.Fatalf("asks stored with the written question = %d, want 1", stored)
			}
			omitted := logs.Lines(`msg="dispatch: write advice omitted"`)
			advice := adviceFromResponse(t, written.Code, written.Body.String())
			if advice.IssueStatus != "triage" || advice.SessionWritesSinceHuman != 2 || len(advice.YourOpenAsks) != 1 || advice.YourOpenAsks[0].ID != blocker {
				t.Fatalf("advice = %#v, want the issue in triage, two writes since the decline and the open ask %q; the server logged:\n%s",
					advice, blocker, omitted)
			}
			if strings.Count(omitted, "\n") != 1 || !strings.Contains(omitted, "query="+read+" ") ||
				!strings.Contains(omitted, "canceling statement due to statement timeout") {
				t.Fatalf("the server logged these omitted advice lines, want one naming the %s read and the bound's cancel:\n%s", read, omitted)
			}
			if read == "declined_asks" {
				if items, carried := declinedAsksOf(t, "the ask whose declined-asks read met the cancel", written.Body.String()); carried {
					t.Fatalf("a read that met the cancel still emitted declined_asks %#v: %s", items, written.Body.String())
				}
				if advice.LegionManagedStatus == nil || *advice.LegionManagedStatus {
					t.Fatalf("legion_managed_status = %#v, want the walk after the cancelled read answered false", advice.LegionManagedStatus)
				}
				return
			}
			requireNamesTheDeclinedAsk(t, "the ask whose walk met the cancel", written.Body.String(),
				adviceDeclinedAsk{ID: declinedID, Question: question, Note: note})
			if _, answered := rawAdviceFields(t, "the ask whose walk met the cancel", written.Body.String())["legion_managed_status"]; answered {
				t.Fatalf("a walk that met the cancel must omit legion_managed_status rather than answer it: %s", written.Body.String())
			}
		})
	}
}

// lateCancel leaves a cancel of a read's statement_timeout pending on the read's connection, as
// Postgres leaves one when the bound fires after a statement's last check for interrupts: it then
// raises the cancel when the connection's next statement arrives, before it runs any of it. It acts
// once, at the end of the next statement of the connection a test stores in next, and planted says
// the cancel is pending.
//
// It times no statement against the bound. On the read's savepoint it fetches one row of a cursor,
// a row more than the socket between the backend and pgx holds (lateCancelFetch), and reads none of
// it until the backend waits to write it and the bound in force there has passed on the database's
// clock. The fetch passes its last check for interrupts before it builds the row (lpad checks none),
// Postgres acts on no cancel while a backend waits to write to its client
// (ProcessClientWriteInterrupt acts on a termination alone), and a fetch of one row ends at that
// row, so the fetch answers and the bound's cancel waits for the next statement. A fetch the bound
// cut before it built its row fails, and leaves planted false.
type lateCancel struct {
	t        *testing.T
	database *store.Store
	next     atomic.Pointer[pgx.Conn]
	planted  atomic.Bool
}

// lateCancelFetch builds its row with lpad, which checks for no interrupt however long it runs. The
// size comes through a subquery the planner may not pull up (offset 0), so the planner cannot
// build the row while it plans the declare, under a timer of the declare's own.
const lateCancelFetch = "declare late_cancel cursor for select lpad('', size, 'x') from (select 33554432 as size offset 0) fence; " +
	"fetch 1 from late_cancel"

func (*lateCancel) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (l *lateCancel) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if data.Err != nil || !l.next.CompareAndSwap(conn, nil) {
		return
	}
	t := l.t
	backend := conn.PgConn()
	setting, err := backend.Exec(ctx, `select setting from pg_settings where name = 'statement_timeout'`).ReadAll()
	if err != nil {
		t.Errorf("read the statement_timeout the read ran under: %v", err)
		return
	}
	bound, err := strconv.Atoi(string(setting[0].Rows[0][0]))
	if err != nil || bound == 0 {
		t.Errorf("the read ran under statement_timeout %q ms, want a bound: %v", setting[0].Rows[0][0], err)
		return
	}
	fetch := backend.Exec(ctx, lateCancelFetch)
	testwait.Until(t, "the planted fetch's backend to wait to write its row", func() (string, bool) {
		var event string
		if err := l.database.Pool.QueryRow(testwait.Context(t), `select coalesce(wait_event, '') from pg_stat_activity
			where pid = $1 and datname = current_database()`, backend.PID()).Scan(&event); err != nil {
			t.Fatalf("read the planted fetch's wait event: %v", err)
		}
		return event, event == "ClientWrite"
	})
	waitPastOnTheDatabasesClock(t, l.database, time.Duration(bound)*time.Millisecond)
	if err := fetch.Close(); err != nil {
		t.Errorf("the planted fetch failed, so no cancel is pending: %v", err)
		return
	}
	l.planted.Store(true)
}

// An edit's advice counts the ask blocks the edit added, as the server's parser reads the document
// it wrote: an opener is a block inside a blockquote or a list item, or behind more than three
// colons, and quoted in code it is text - in a fence at the top level, in a fence in a list item,
// or in indented code. A block the edit moved or reworded was already there. The inserts are the
// shared table's rows (decisionBlockInsert), and each one's ask blocks are the ids it names.
func TestDocumentEditAdviceCountsTheAskBlocksTheEditAdded(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createAdviceProject(t, handler, "ADDED")
	const spec = "# Spec\n\nPick a transport.\n\n:::ask{#decision urgency=\"high\"}\nWhich transport?\n:::\n\nContext ends with no drift.\n"
	insert := func(markdown string) func(t *testing.T, artifactID string) []map[string]any {
		return func(*testing.T, string) []map[string]any {
			return []map[string]any{{"op": "insert", "markdown": markdown, "after": "end"}}
		}
	}
	type addedCase struct {
		name  string
		ops   func(t *testing.T, artifactID string) []map[string]any
		added int
		// asks is the ids of the ask blocks the edit adds, or nil where the case cannot name them
		// before the edit (a retyped paragraph keeps the id the server gave it).
		asks []string
	}
	var cases []addedCase
	for _, row := range readDecisionBlockInserts(t) {
		cases = append(cases, addedCase{name: row.Name, ops: insert(row.Markdown), added: len(row.Asks), asks: row.Asks})
	}
	for _, test := range append(cases, []addedCase{
		{name: "a retype into an ask block", ops: func(t *testing.T, artifactID string) []map[string]any {
			blocks := decodeBody[[]model.ArtifactBlock](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/blocks", nil, "alice"))
			for _, block := range blocks {
				if block.Type == "paragraph" {
					return []map[string]any{{"op": "retype", "block": block.ID, "type": "ask", "attributes": map[string]any{"urgency": "high"}}}
				}
			}
			t.Fatalf("blocks = %#v, want a paragraph", blocks)
			return nil
		}, added: 1},
		{name: "a move of an ask block", ops: func(*testing.T, string) []map[string]any {
			return []map[string]any{{"op": "move", "block": "decision", "after": "no drift."}}
		}, added: 0},
		{name: "a reworded ask block", ops: func(*testing.T, string) []map[string]any {
			return []map[string]any{{"op": "replace", "find": "Which transport?", "with": "Which wire transport?"}}
		}, added: 0},
	}...) {
		// Unguarded and under a document precondition, which applies the batch on its own path.
		for _, guarded := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, guarded=%t", test.name, guarded), func(t *testing.T) {
				specText := spec
				issue := createAdviceIssue(t, handler, "ADDED", test.name, &specText)
				body := map[string]any{"ops": test.ops(t, issue.PrimaryArtifactID)}
				if guarded {
					document := decodeBody[documentPreconditionRead](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", nil, "alice"))
					body["precondition"] = map[string]string{"document": document.Token}
				}
				edited := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", body, "alice")
				advice := adviceFromResponse(t, edited.Code, edited.Body.String())
				if advice.DecisionBlocksAdded == nil || *advice.DecisionBlocksAdded != test.added {
					t.Fatalf("decision_blocks_added = %v, want %d: %s", advice.DecisionBlocksAdded, test.added, edited.Body.String())
				}
				if advice.DecisionBlocks != nil || advice.IssueStatus != "triage" {
					t.Fatalf("edit advice = %#v, want the issue's status and no decision_blocks", advice)
				}
				if test.asks == nil {
					return
				}
				// The spec's own ask block stands first, and the insert lands at its end.
				want := append([]string{"decision"}, test.asks...)
				var asks []string
				for _, block := range decodeBody[[]model.ArtifactBlock](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice")) {
					if block.Type == "ask" {
						asks = append(asks, block.ID)
					}
				}
				if !slices.Equal(asks, want) {
					t.Fatalf("ask blocks after the edit = %q, want %q", asks, want)
				}
			})
		}
	}

	// A project document has no issue state to report, so its edit's advice is the count and the
	// added block's check alone.
	upload := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/ADDED/artifacts", map[string]string{
		"name": "project-notes.md", "content": "# Notes\n\nBody.\n",
	}, "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("project upload: status=%d body=%s", upload.Code, upload.Body.String())
	}
	document := decodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, upload)
	edited := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.Artifact.ID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "insert", "markdown": "> :::ask{#window}\n> Which deployment window?\n> :::", "after": "end"}},
	}, "alice")
	if edited.Code != http.StatusOK {
		t.Fatalf("project document edit: status=%d body=%s", edited.Code, edited.Body.String())
	}
	var raw struct {
		Advice map[string]json.RawMessage `json:"advice"`
	}
	if err := json.Unmarshal(edited.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode project document edit: %v", err)
	}
	checks, _ := decisionBlockChecksOf(t, edited)
	if len(raw.Advice) != 2 || string(raw.Advice["decision_blocks_added"]) != "1" || len(checks) != 1 || checks[0].BlockID != "window" {
		t.Fatalf("project document edit advice = %v, want the count and the block's check alone", raw.Advice)
	}
}

func TestWriteAdviceOnIdempotentExternalIssueCreate(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createAdviceProject(t, handler, "EXTERNAL")
	first := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"external": "owner/repo#777", "project": "EXTERNAL",
	}, "alice")
	if first.Code != http.StatusCreated {
		t.Fatalf("first external create: status=%d body=%s", first.Code, first.Body.String())
	}
	ignoredSpec := ":::ask{#ignored urgency=\"med\" multiple=\"false\" state=\"open\"}\nIgnored?\n:::\n"
	second := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"external": "owner/repo#777",
		"project":  "EXTERNAL",
		"spec":     ignoredSpec,
	}, "alice")
	advice := adviceFromResponse(t, second.Code, second.Body.String())
	if second.Code != http.StatusOK || advice.IssueStatus != "triage" || advice.YourOpenAsks == nil {
		t.Fatalf("idempotent external advice = %#v status=%d body=%s", advice, second.Code, second.Body.String())
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(second.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode idempotent external response: %v", err)
	}
	var rawAdvice map[string]json.RawMessage
	if err := json.Unmarshal(envelope["advice"], &rawAdvice); err != nil {
		t.Fatalf("decode idempotent external advice: %v", err)
	}
	if _, exists := rawAdvice["decision_blocks"]; exists {
		t.Fatalf("ignored spec produced decision_blocks: %s", second.Body.String())
	}
}

// A session's write reports its 5,001 writes as the cap, contracts.SessionWritesSinceHumanMax,
// even with a long issue history. The count's savepoint must carry the 500 ms statement_timeout.
// Separately, the count's plan must read events through its two indexes alone, and no more of
// their rows than the cap's writes and the person's last event
// (requireAdviceCountThroughItsIndexes), not the issue's events or the whole log. Read the setting
// before disabling it for the count and its EXPLAIN, so the result depends on the work done, not
// on how fast Postgres ran. The write's wall-clock time depends on the machine, so it is a service
// level that only TestWriteAdviceOnALongIssueHistoryAnswersUnderTwoSeconds holds, in benchtime's
// timing lane.
func TestWriteAdviceStaysBoundedOnLongIssueHistory(t *testing.T) {
	t.Parallel()
	probe := &adviceCountProbe{}
	handler, database, served, issueKey := adviceOnALongIssueHistory(t, probe)

	// sessionRequest returns after the handler and both hooks have returned.
	var setting string
	var plan []byte
	served.adviceQueryHook = func(ctx context.Context, tx pgx.Tx, query string) error {
		switch query {
		case "session_writes_since_human":
			if err := tx.QueryRow(ctx, `show statement_timeout`).Scan(&setting); err != nil {
				return fmt.Errorf("read the count's statement_timeout: %w", err)
			}
			if _, err := tx.Exec(ctx, `set local statement_timeout = 0`); err != nil {
				return fmt.Errorf("lift statement_timeout for the count: %w", err)
			}
			probe.next.Store(tx.Conn())
		case "your_open_asks":
			// Explain the exact SQL and parameters the preceding count sent, on its savepoint.
			statement := probe.count.Load()
			if statement == nil {
				return errors.New("the session-write count sent no statement")
			}
			if err := tx.QueryRow(ctx, `explain (analyze, timing off, format json) `+statement.SQL, statement.Args...).Scan(&plan); err != nil {
				return fmt.Errorf("explain the session-write count: %w", err)
			}
			if _, err := tx.Exec(ctx, `select set_config('statement_timeout', $1, true)`, adviceStatementTimeout); err != nil {
				return fmt.Errorf("restore statement_timeout for the remaining advice: %w", err)
			}
		}
		return nil
	}

	response := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/messages", map[string]any{
		"body": "bounded advice", "actor": adviceSessionActor(adviceHistoryWriter),
	})
	if setting == "" {
		t.Fatal("the advice answered without running its count of the session's writes")
	}
	if setting != adviceStatementTimeout {
		t.Fatalf("the advice counted the session's writes under statement_timeout %q, want the %s writeAdvice sets", setting, adviceStatementTimeout)
	}
	advice := adviceFromResponse(t, response.Code, response.Body.String())
	if advice.SessionWritesSinceHuman != contracts.SessionWritesSinceHumanMax {
		t.Fatalf("session write count = %d after %d writes, want the cap, %d", advice.SessionWritesSinceHuman, adviceHistoryEvents+1, contracts.SessionWritesSinceHumanMax)
	}
	if len(plan) == 0 {
		t.Fatal("the advice answered without checking its session-write count's plan")
	}
	requireAdviceCountThroughItsIndexes(t, explaintest.NewIndexKeys(database.Pool), explaintest.OnePlan(t, plan), "the count a session's write sends")
}

// TestWriteAdviceOnALongIssueHistoryAnswersUnderTwoSeconds is the service level of the row above,
// in benchtime's timing lane (benchtime.Timing): the session's write on the issue of 5,000 events
// answers, advice and all, in under two seconds on the machine's clock. The count keeps the
// 500 ms statement_timeout writeAdvice sets, so a count past it costs the write its advice and
// fails here; the time includes the hook's read of that setting. The reading is a shared runner's
// load as much as the advice's own work, so only this twin holds it; the count's plan is the row
// above's, which every run checks.
func TestWriteAdviceOnALongIssueHistoryAnswersUnderTwoSeconds(t *testing.T) {
	// Not parallel: it holds the write's time on the machine's clock to two seconds, which the
	// load of the package's parallel tests could push past.
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	handler, _, served, issueKey := adviceOnALongIssueHistory(t, nil)
	// sessionRequest returns after the handler and its hook have returned.
	var setting string
	served.adviceQueryHook = func(ctx context.Context, tx pgx.Tx, query string) error {
		if query != "session_writes_since_human" {
			return nil
		}
		if err := tx.QueryRow(ctx, `show statement_timeout`).Scan(&setting); err != nil {
			return fmt.Errorf("read the count's statement_timeout: %w", err)
		}
		return nil
	}

	written := time.Now()
	response := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/messages", map[string]any{
		"body": "bounded advice", "actor": adviceSessionActor(adviceHistoryWriter),
	})
	took := time.Since(written)
	t.Logf("the session's write on the issue of %d events answered in %v", adviceHistoryEvents, took.Round(time.Millisecond))
	if setting == "" {
		t.Fatal("the advice answered without running its count of the session's writes")
	}
	if setting != adviceStatementTimeout {
		t.Fatalf("the advice counted the session's writes under statement_timeout %q, want the %s writeAdvice sets", setting, adviceStatementTimeout)
	}
	advice := adviceFromResponse(t, response.Code, response.Body.String())
	if advice.SessionWritesSinceHuman != contracts.SessionWritesSinceHumanMax {
		t.Fatalf("session write count = %d after %d writes, want the cap, %d", advice.SessionWritesSinceHuman, adviceHistoryEvents+1, contracts.SessionWritesSinceHumanMax)
	}
	if took >= 2*time.Second {
		t.Errorf("the session's write on the issue of %d events answered in %v, want under 2s", adviceHistoryEvents, took.Round(time.Millisecond))
	}
}

// The scene of the two rows above: the session that writes, the events it has written on the
// issue, and the statement_timeout writeAdvice sets on the savepoint its count runs on.
const (
	adviceHistoryWriter    = "session-performance"
	adviceHistoryEvents    = 5000
	adviceStatementTimeout = "500ms"
)

// adviceOnALongIssueHistory is the scene of the two rows above: a server whose pool tracer traces
// (none where tracer is nil), and an issue on which adviceHistoryWriter has written
// adviceHistoryEvents events, beside another issue with twice as many by another session, with
// the events table analyzed. It answers the handler, the database, the server and the issue's key.
func adviceOnALongIssueHistory(t *testing.T, tracer pgx.QueryTracer) (http.Handler, *store.Store, *server, string) {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		clock: clocktest.Held(), settle: pastTheRun, tracer: tracer,
	})
	createAdviceProject(t, handler, "PERF")
	// An older history by a different session distinguishes a log scan from either an
	// issue/actor index lookup or a backwards scan that stops at our issue's human event.
	other := createAdviceIssue(t, handler, "PERF", "Unrelated history", nil)
	seedAdviceHistory(t, database, other.Key, "session-unrelated", 2*adviceHistoryEvents)
	issue := createAdviceIssue(t, handler, "PERF", "Long event history", nil)
	seedAdviceHistory(t, database, issue.Key, adviceHistoryWriter, adviceHistoryEvents)
	if _, err := database.Pool.Exec(testwait.Context(t), `analyze events`); err != nil {
		t.Fatalf("analyze events: %v", err)
	}
	return handler, database, served, issue.Key
}

// adviceCountProbe records the first statement the count hook's connection sends after the
// hook returns. Other connections, including background workers, cannot supply the statement.
type adviceCountProbe struct {
	next  atomic.Pointer[pgx.Conn]
	count atomic.Pointer[pgx.TraceQueryStartData]
}

func (p *adviceCountProbe) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if p.next.CompareAndSwap(conn, nil) {
		p.count.Store(&data)
	}
	return ctx
}

func (*adviceCountProbe) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func seedAdviceHistory(t *testing.T, database *store.Store, issueKey, actor string, count int) {
	t.Helper()
	ctx := testwait.Context(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin event seed: %v", err)
	}
	defer tx.Rollback(context.Background())
	// As in a real write, advance the sequence and insert the events under the owner's lock.
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issueKey)); err != nil {
		t.Fatalf("lock issue for event seed: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		with advanced as (
			update issues set last_seq = last_seq + $2 where key = $1 returning last_seq
		)
		insert into events (issue_key, seq, type, actor, payload, notify, published_at)
		select $1, last_seq - $2 + ordinal, 'message.created',
		       jsonb_build_object('kind', 'session', 'id', $3::text), '{}'::jsonb, false, now()
		from advanced cross join generate_series(1, $2::int) ordinal
	`, issueKey, count, actor); err != nil {
		t.Fatalf("seed events for %s: %v", issueKey, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit event seed: %v", err)
	}
}

// A session's write whose advice query cannot finish still commits, without its advice. The
// query queues on a lock that is released at cleanup or at the shared wait's give-up.
// The server must log that the savepoint's 500 ms statement_timeout ended the query first.
func TestWriteAdviceFailureDoesNotAbortWrite(t *testing.T) {
	t.Parallel()
	logs, logger := serverLog()
	handler, database := newFailingAdviceHandlerLoggingTo(t, "session_writes_since_human", 0, logger)
	createAdviceProject(t, handler, "FAIL")
	spec := "# Failure isolation\n"
	issue := createAdviceIssue(t, handler, "FAIL", "Advice failure", &spec)

	response := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "must still commit", "actor": adviceSessionActor("session-failure"),
	})
	omitted := logs.Lines(`msg="dispatch: write advice omitted"`)
	if !strings.Contains(omitted, "query=session_writes_since_human") ||
		!strings.Contains(omitted, "canceling statement due to statement timeout") {
		t.Fatalf("the failing advice query was not ended by the advice's statement_timeout; the server logged:\n%s", logs.String())
	}
	if response.Code != http.StatusCreated {
		t.Fatalf("message with failed advice: status=%d body=%s", response.Code, response.Body.String())
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode failure-isolated response: %v", err)
	}
	if _, exists := body["advice"]; exists {
		t.Fatalf("failed advice query still emitted advice: %s", response.Body.String())
	}
	var messages int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from messages where issue_key = $1 and body = 'must still commit'
	`, issue.Key).Scan(&messages); err != nil {
		t.Fatalf("count committed messages: %v", err)
	}
	if messages != 1 {
		t.Fatalf("committed messages = %d, want 1", messages)
	}
}

// Only a session's write runs the issue-advice queries, so only a session's document edit can
// meet one that fails; what it keeps is the document's own block count and the block's check.
func TestDocumentEditAdviceKeepsCountWhenIssueAdviceFails(t *testing.T) {
	t.Parallel()
	handler, _ := newFailingAdviceHandler(t, "session_writes_since_human", 0)
	createAdviceProject(t, handler, "COUNT")
	spec := "# Count-only advice\n"
	issue := createAdviceIssue(t, handler, "COUNT", "Failed issue advice", &spec)

	edited := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":   []map[string]string{{"op": "insert", "markdown": ":::ask{#window}\nWhich deployment window?\n:::", "after": "end"}},
		"actor": adviceSessionActor("session-count-only"),
	})
	advice := adviceFromResponse(t, edited.Code, edited.Body.String())
	if advice.DecisionBlocksAdded == nil || *advice.DecisionBlocksAdded != 1 {
		t.Fatalf("edit advice = %#v, want one added ask block: %s", advice, edited.Body.String())
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(edited.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode count-only edit response: %v", err)
	}
	var rawAdvice map[string]json.RawMessage
	if err := json.Unmarshal(body["advice"], &rawAdvice); err != nil {
		t.Fatalf("decode count-only advice: %v body=%s", err, edited.Body.String())
	}
	checks, _ := decisionBlockChecksOf(t, edited)
	if len(rawAdvice) != 2 || len(checks) != 1 || checks[0].BlockID != "window" || checks[0].Suggestions == nil {
		t.Fatalf("count-only advice fields = %#v, want decision_blocks_added and the block's check alone", rawAdvice)
	}
}

// newFailingAdviceHandler makes the named advice read hit Postgres's statement_timeout.
// The server's own timers stay on a held clock. suggestionTimeout still selects the
// related-item check's allowance, including an allowance already spent on entry.
func newFailingAdviceHandler(t *testing.T, query string, suggestionTimeout time.Duration) (http.Handler, *store.Store) {
	t.Helper()
	return newFailingAdviceHandlerLoggingTo(t, query, suggestionTimeout, nil)
}

// newFailingAdviceHandlerLoggingTo is newFailingAdviceHandler on a server that writes its lines to
// logger (testServerOptions.logger; nil is the default logger).
func newFailingAdviceHandlerLoggingTo(t *testing.T, query string, suggestionTimeout time.Duration, logger *slog.Logger) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		clock: clocktest.Held(), settle: pastTheRun, logger: logger,
	})
	served.suggestionTimeout = suggestionTimeout

	// Advisory keys are local to this test's database. Hold the lock on a different
	// connection from the handler's so only the savepoint's statement_timeout can
	// end the blocked query before the shared wait gives up.
	const lockKey int64 = 0x616476696365 // "advice"
	ctx := testwait.Context(t)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin advice lock transaction: %v", err)
	}
	release := sync.OnceFunc(func() {
		if err := holder.Rollback(context.Background()); err != nil {
			t.Errorf("release advice lock: %v", err)
		}
	})
	testcleanup.Add(t, release)
	if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock($1)", lockKey); err != nil {
		t.Fatalf("hold advice lock: %v", err)
	}
	stopRelease := context.AfterFunc(ctx, release)
	testcleanup.Add(t, func() { stopRelease() })

	var reached atomic.Bool
	testcleanup.Add(t, func() {
		if !reached.Load() {
			t.Errorf("the %s advice read never reached the held lock", query)
		}
	})
	served.adviceQueryHook = func(ctx context.Context, tx pgx.Tx, got string) error {
		if got != query {
			return nil
		}
		_, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1)", lockKey)
		reached.Store(true)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "57014" || pgErr.Message != "canceling statement due to statement timeout" {
			t.Errorf("the %s advice read did not hit statement_timeout at the held lock: %v", query, err)
		}
		return err
	}
	return handler, database
}
