//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type partsProvider struct {
	guard  sync.Mutex
	flying int
	most   int
	sent   int
}

func (p *partsProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Questions map[string]json.RawMessage `json:"questions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	p.guard.Lock()
	p.flying++
	p.sent++
	p.most = max(p.most, p.flying)
	p.guard.Unlock()
	defer func() {
		p.guard.Lock()
		p.flying--
		p.guard.Unlock()
	}()
	select {
	case <-time.After(50 * time.Millisecond):
	case <-r.Context().Done():
		return
	}
	answers := map[string]agentloop.Decision{}
	for id := range body.Questions {
		answers[id] = agentloop.Decision{Type: "choice", Choice: "none", Confidence: 0.9, Probabilities: map[string]float64{"none": 0.9}}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"model": "jev-test", "answers": answers, "usage": map[string]int{"input_tokens": 10, "output_tokens": 1}})
}

func (p *partsProvider) taken() (sent, most int) {
	p.guard.Lock()
	defer p.guard.Unlock()
	sent, most = p.sent, p.most
	p.sent, p.most = 0, 0
	return sent, most
}

func TestADecisionPastMaxPartsIsRefusedUnaskedAndOneWithinHoldsAtMostPartsAtOnceCallSlots(t *testing.T) {
	t.Parallel()
	mux, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	id := apitest.StartCommandBarRun(t, mux, "alice")
	provider := &partsProvider{}
	model := httptest.NewServer(provider)
	testcleanup.Add(t, model.Close)
	api.ServerDepsForTest(served).Decider = core.NewDeciderForTest(core.DeciderFieldsForTest{Timeout: 10 * time.Second, Model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: model.URL,
		Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
	}}})
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	ctx := t.Context()
	lease, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "parts-test"})
	if err != nil || lease.Run == nil || lease.Run.ID != id {
		t.Fatalf("claim = %+v, %v", lease.Run, err)
	}
	options := map[string]string{"none": "None of these."}
	for n := range 3000 {
		options[fmt.Sprintf("session-%04d", n)] = strings.Repeat("ferry ", 12)
	}
	criteria, err := json.Marshal(options)
	if err != nil {
		t.Fatal(err)
	}
	decide := func(state int) (agentwire.CallAnswer, error) {
		return client.Call(ctx, agentwire.CallRequest{Run: id, LeaseToken: lease.Run.LeaseToken, Kind: agentwire.KindDecision,
			Decision: &agentwire.DecisionRequest{State: json.RawMessage(`"` + strings.Repeat("a", state-2) + `"`),
				Questions: map[string]agentloop.Question{"session": {Type: "choice", Instructions: "Which session?", Criteria: criteria}},
				Long:      map[string]agentwire.LongChoice{"session": {None: "none"}}}})
	}

	answer, err := decide(20_000)
	if err != nil || answer.Decision == nil || answer.Decision.Answers["session"].Choice != "none" {
		t.Fatalf("a decision of 28 parts = %+v, %v; want its answer", answer.Decision, err)
	}
	if sent, most := provider.taken(); sent != 14 || most != agentloop.PartsAtOnce {
		t.Errorf("a decision of 28 parts sent %d requests to the model, %d at once, each in one of the %d call slots; want 14, %d (PartsAtOnce) at once",
			sent, most, going.GoingCallSlotsForTest, agentloop.PartsAtOnce)
	}

	_, err = decide(29_000)
	sent, most := provider.taken()
	var refused *agentwire.Error
	if !errors.As(err, &refused) || refused.Code != apicode.AgentDecisionTooLarge.FrameName() || sent != 0 {
		t.Errorf("a decision of 300 parts answered %v after %d requests to the model, %d at once, of the %d call slots; want %s and no request",
			err, sent, most, going.GoingCallSlotsForTest, apicode.AgentDecisionTooLarge.FrameName())
	}
}
