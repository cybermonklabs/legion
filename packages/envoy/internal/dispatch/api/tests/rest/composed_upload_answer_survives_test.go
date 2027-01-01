//go:build testhooks

package rest_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	answerSurvivesQuestion        = "Which transport should we expose?"
	answerSurvivesRemovedQuestion = "When do we roll out?"
)

const answerSurvivesSpec = "Context\n\n" +
	":::ask{#transport urgency=\"med\" multiple=\"false\"}\n" + answerSurvivesQuestion +
	"\n\n- REST: Matches the platform.\n- gRPC: Streams.\n:::\n\n" +
	":::ask{#rollout urgency=\"med\" multiple=\"false\"}\n" + answerSurvivesRemovedQuestion + "\n:::\n"

const answerSurvivesComposedOpener = `:::ask{urgency="med" multiple="false"}`

func TestAnAgentsComposedUploadLeavesTheAnsweredAskAndOpensNoSecondInboxItem(t *testing.T) {
	t.Parallel()
	fixture := seedAnswerSurvives(t)
	before := fixture.answered

	fixture.Upload(t, composedBody(t, before.text))
	state := fixture.await(t, "the settlement of the body the agent composed", nil)

	if want := []string{"transport", "rollout"}; !slices.Equal(state.blocks, want) {
		t.Errorf("the document after the upload holds the ask blocks %v, want the blocks %v the questions were asked on\n%s", state.blocks, want, state)
	}
	if got, want := rowIDs(state.rows), rowIDs(before.rows); !slices.Equal(got, want) {
		t.Errorf("the issue holds the ask rows %v after the upload, want the rows %v it held before it\n%s", got, want, state)
	}
	if answered, held := state.row(fixture.answeredAsk); !held {
		t.Errorf("the ask row %s the person answered is gone after the upload\n%s", fixture.answeredAsk, state)
	} else {
		if answered.State != "answered" {
			t.Errorf("the ask the person answered reads %s after the upload, want it still answered\n%s", askRowLine(answered), state)
		}
		if answered.Question != answerSurvivesQuestion {
			t.Errorf("the ask the person answered reads %s after the upload, want it on the question the agent composed again, %q\n%s", askRowLine(answered), answerSurvivesQuestion, state)
		}
		if answered.BlockID == nil || *answered.BlockID != "transport" {
			t.Errorf("the ask the person answered reads %s after the upload, want it on the block transport the document holds\n%s", askRowLine(answered), state)
		}
		if answered.Answer == nil || answered.Answer.User != "alice" || !slices.Equal(answered.Answer.Selected, []string{"REST"}) {
			t.Errorf("the ask the person answered reads %s after the upload, want alice's answer selecting REST\n%s", askRowLine(answered), state)
		}
	}
	if got, want := rowIDs(state.inbox), rowIDs(before.inbox); !slices.Equal(got, want) {
		t.Errorf("alice's Inbox holds the asks %v after the upload, want the %v it held before it, the upload opening no question of its own\n%s", got, want, state)
	}
	if state.text != before.text {
		t.Errorf("the document after the upload and its settlement reads\n%s\nwant it as it read before the upload, each ask block under its id\n%s", state.text, before.text)
	}
	if !state.holdsAlicesAnswer("transport") || !reflect.DeepEqual(state.asks, before.asks) {
		t.Errorf("the text read after the upload answers the asks %s, want the person's answer still answered for the block transport, as before the upload: %s\n%s",
			textAskLines(state.asks), textAskLines(before.asks), state)
	}
	requireTheAnswerOnTheNode(t, fixture.database, "after the agent's composed upload", fixture.answeredAsk, "ask.answered")
}

func TestAnUploadThatDropsAnAskBlockStillRetractsItsAsk(t *testing.T) {
	t.Parallel()
	fixture := seedAnswerSurvives(t)

	fixture.Upload(t, composedBody(t, withoutAskBlock(t, fixture.answered.text, "rollout")))
	state := fixture.await(t, "the settlement of the body the agent composed", nil)

	if slices.Contains(state.blocks, "rollout") {
		t.Errorf("the document after the upload still holds the ask block rollout the body removed\n%s", state)
	}
	if slices.Contains(rowIDs(state.inbox), fixture.removedAsk) {
		t.Errorf("alice's Inbox still shows the ask %s of the question the body removed\n%s", fixture.removedAsk, state)
	}
	removed, held := state.row(fixture.removedAsk)
	if !held {
		t.Fatalf("the ask row %s of the question the body removed is gone, want it kept as the record of that question\n%s", fixture.removedAsk, state)
	}
	if removed.State != "resolved" || removed.Resolution == nil || removed.Resolution.Kind != "retracted" {
		t.Fatalf("the ask of the question the body removed reads %s, want it retracted\n%s", askRowLine(removed), state)
	}
	if !removed.Resolution.Actor.SameAs(docs.SettlementActor) {
		t.Errorf("the ask of the question the body removed reads %s, want its retraction credited to the settlement itself, %s %q\n%s",
			askRowLine(removed), docs.SettlementActor.Kind, docs.SettlementActor.ID, state)
	}
	if !strings.HasPrefix(removed.Resolution.Reason, asks.SettlementRetractionReason) {
		t.Errorf("the ask of the question the body removed reads %s, want a reason naming the version the block left in, which begins %q\n%s",
			askRowLine(removed), asks.SettlementRetractionReason, state)
	}
}

type answerSurvivesFixture struct {
	handler     http.Handler
	database    *store.Store
	documents   *clocktest.Fake
	issueKey    string
	artifactID  string
	answeredAsk string
	removedAsk  string
	answered    answerSurvivesState
}

func seedAnswerSurvives(t *testing.T) answerSurvivesFixture {
	t.Helper()
	documents := clocktest.New(time.Now())
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentClock: documents})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A body the agent composed", answerSurvivesSpec)
	// The spec's settlement indexes both blocks as asks, which then show in alice's Inbox, each open
	// and asking its block's question.
	indexed := apitest.AwaitSettledOn(t, "alice's Inbox to list the asks of the spec's blocks transport and rollout (the block ids it lists)", func() (apitest.BlockAsks, bool) {
		listed := apitest.InboxBlockAsks(t, handler)
		_, transport := listed["transport"]
		_, rollout := listed["rollout"]
		return listed, transport && rollout
	}, documents)
	indexed.RequireOpen(t, issue.PrimaryArtifactID, "transport", answerSurvivesQuestion)
	indexed.RequireOpen(t, issue.PrimaryArtifactID, "rollout", answerSurvivesRemovedQuestion)
	fixture := answerSurvivesFixture{
		handler:     handler,
		database:    database,
		documents:   documents,
		issueKey:    issue.Key,
		artifactID:  issue.PrimaryArtifactID,
		answeredAsk: apitest.BlockAskID(t, handler, issue.Key, "transport"),
		removedAsk:  apitest.BlockAskID(t, handler, issue.Key, "rollout"),
	}
	answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+fixture.answeredAsk+"/answer", map[string]any{
		"selected": []string{"REST"},
	}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer the ask as the person: status=%d body=%s", answered.Code, answered.Body.String())
	}
	fixture.answered = fixture.await(t, "the person's answer held for the block she answered", func(state answerSurvivesState) bool {
		return state.holdsAlicesAnswer("transport")
	})
	seeded := []string{fixture.answeredAsk, fixture.removedAsk}
	slices.Sort(seeded)
	if got := rowIDs(fixture.answered.rows); !slices.Equal(got, seeded) {
		t.Fatalf("the issue holds the ask rows %v before the upload, want the two %v its spec asked\n%s", got, seeded, fixture.answered)
	}
	if got := rowIDs(fixture.answered.inbox); !slices.Equal(got, []string{fixture.removedAsk}) {
		t.Fatalf("alice's Inbox holds the asks %v before the upload, want the open ask %s alone\n%s", got, fixture.removedAsk, fixture.answered)
	}
	return fixture
}

func (f answerSurvivesFixture) Upload(t *testing.T, content string) {
	t.Helper()
	uploaded := apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issueKey+"/artifacts", map[string]any{
		"actor":        apitest.SessionActor(),
		"name":         "spec.md",
		"content":      content,
		"precondition": apitest.UploadBase(t, f.handler, f.artifactID),
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the body the agent composed: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
}

func (f answerSurvivesFixture) await(t *testing.T, what string, holds func(answerSurvivesState) bool) answerSurvivesState {
	t.Helper()
	type reading struct {
		Owed  bool
		State answerSurvivesState
	}
	got := apitest.AwaitSettledOn(t, "the server to show "+what+", with no settlement owed (owed, then the state)", func() (reading, bool) {
		owed := apitest.DocumentOwesSettlement(t, f.database, f.artifactID)
		state := f.measure(t)
		return reading{Owed: owed, State: state}, !owed && (holds == nil || holds(state))
	}, f.documents)
	return got.State
}

func (f answerSurvivesFixture) measure(t *testing.T) answerSurvivesState {
	t.Helper()
	asks := apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v1/issues/"+f.issueKey+"/asks?state=all", nil, "alice")
	if asks.Code != http.StatusOK {
		t.Fatalf("list the issue's asks: status=%d body=%s", asks.Code, asks.Body.String())
	}
	inbox := apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
	if inbox.Code != http.StatusOK {
		t.Fatalf("read alice's Inbox: status=%d body=%s", inbox.Code, inbox.Body.String())
	}
	owed := apitest.DocumentOwesSettlement(t, f.database, f.artifactID)
	read := apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v1/artifacts/"+f.artifactID+"/text", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the document's text: status=%d body=%s", read.Code, read.Body.String())
	}
	text := apitest.DecodeBody[struct {
		Markdown string          `json:"markdown"`
		Asks     []model.TextAsk `json:"asks"`
	}](t, read)
	state := answerSurvivesState{
		rows:  apitest.DecodeBody[[]model.Ask](t, asks),
		inbox: apitest.DecodeBody[[]model.Ask](t, inbox),
		text:  text.Markdown,
		asks:  text.Asks,
		owed:  owed,
	}
	tree, err := pmdoc.ParseRendering(state.text)
	if err != nil {
		t.Fatalf("read the document's markdown back: %v\n%s", err, state.text)
	}
	pmdoc.WalkAskBlocks(tree, func(id string) { state.blocks = append(state.blocks, id) })
	return state
}

type answerSurvivesState struct {
	rows   []model.Ask
	blocks []string
	text   string
	asks   []model.TextAsk
	owed   bool
	inbox  []model.Ask
}

func (state answerSurvivesState) String() string {
	return fmt.Sprintf("the issue's ask rows: %s\nthe document's ask blocks: %v\nits asks member: %s\nit owes a settlement: %t\nalice's Inbox: %s\nthe document:\n%s",
		askRowLines(state.rows), state.blocks, textAskLines(state.asks), state.owed, askRowLines(state.inbox), state.text)
}

func (state answerSurvivesState) holdsAlicesAnswer(blockID string) bool {
	for _, entry := range state.asks {
		if entry.BlockID == blockID {
			return entry.State == "answered" && entry.AnsweredBy == "alice" &&
				entry.Selected != nil && slices.Equal(*entry.Selected, []string{"REST"})
		}
	}
	return false
}

func (state answerSurvivesState) row(id string) (model.Ask, bool) {
	for _, ask := range state.rows {
		if ask.ID == id {
			return ask, true
		}
	}
	return model.Ask{}, false
}

func composedBody(t *testing.T, markdown string) string {
	t.Helper()
	lines := strings.Split(markdown, "\n")
	composed := 0
	for index, line := range lines {
		if !strings.HasPrefix(line, ":::ask{#") {
			continue
		}
		lines[index] = answerSurvivesComposedOpener
		composed++
	}
	if composed == 0 {
		t.Fatalf("the document holds no ask block for the agent to compose again:\n%s", markdown)
	}
	return strings.Join(lines, "\n")
}

func withoutAskBlock(t *testing.T, markdown, blockID string) string {
	t.Helper()
	lines := strings.Split(markdown, "\n")
	opener := ":::ask{#" + blockID
	start := slices.IndexFunc(lines, func(line string) bool {
		return strings.HasPrefix(line, opener+" ") || line == opener+"}"
	})
	if start < 0 {
		t.Fatalf("the document holds no ask block %q to remove:\n%s", blockID, markdown)
	}
	end := start
	for end < len(lines) && lines[end] != ":::" {
		end++
	}
	if end == len(lines) {
		t.Fatalf("the ask block %q is never closed:\n%s", blockID, markdown)
	}
	end++
	if end < len(lines) && lines[end] == "" {
		end++
	}
	return strings.Join(slices.Concat(lines[:start], lines[end:]), "\n")
}

func rowIDs(asks []model.Ask) []string {
	ids := make([]string, len(asks))
	for index, ask := range asks {
		ids[index] = ask.ID
	}
	slices.Sort(ids)
	return ids
}

func textAskLines(asks []model.TextAsk) string {
	encoded, err := json.Marshal(asks)
	if err != nil {
		return fmt.Sprintf("%v (unencodable: %v)", asks, err)
	}
	return string(encoded)
}

func askRowLines(asks []model.Ask) string {
	if len(asks) == 0 {
		return "none"
	}
	lines := make([]string, len(asks))
	for index, ask := range asks {
		lines[index] = askRowLine(ask)
	}
	return strings.Join(lines, "; ")
}

func askRowLine(ask model.Ask) string {
	block := "no block"
	if ask.BlockID != nil {
		block = *ask.BlockID
	}
	held := "carrying no answer"
	if ask.Answer != nil {
		held = fmt.Sprintf("carrying %s's answer selecting %v", ask.Answer.User, ask.Answer.Selected)
	}
	if ask.Resolution != nil {
		held = fmt.Sprintf("%s by %s %q, %q", ask.Resolution.Kind, ask.Resolution.Actor.Kind, ask.Resolution.Actor.ID, ask.Resolution.Reason)
	}
	return fmt.Sprintf("row %s on block %s asking %q, %s, %s", ask.ID, block, ask.Question, ask.State, held)
}
