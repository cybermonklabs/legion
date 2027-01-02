//go:build testhooks

package mergewindowtest

import (
	"context"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

var _ testWindow = (*delivery.WindowReconcile)(nil)

// RulesetDelivery is the readiness envelope of a change of a ruleset as the readiness App's
// webhook relays it (contracts.GithubReadinessEnvelope): Repo's own ruleset, or, with org, a
// ruleset of Repo's owner, which names no repository. The delivery carries no rules. A test applies
// it with delivery.ApplyWindowEnvelope where it needs the intake's wake itself, as one it holds
// part way.
func (h *Harness) RulesetDelivery(org bool) contracts.Envelope {
	h.t.Helper()
	owner, name, _ := strings.Cut(Repo, "/")
	body := map[string]any{"action": "edited", "repository_ruleset": map[string]any{"id": float64(71), "target": "branch"}}
	if org {
		body["organization"] = map[string]any{"login": owner}
	} else {
		body["repository"] = map[string]any{"full_name": Repo, "name": name, "owner": map[string]any{"login": owner}}
	}
	e, ok := contracts.GithubReadinessEnvelope(contracts.GithubEnvelopeInput{Event: "repository_ruleset",
		Delivery: "ruleset-delivery", EventID: "ruleset-event", TraceID: "ruleset-trace", Body: body})
	if !ok {
		h.t.Fatal("the ruleset delivery made no readiness envelope")
	}
	return e
}

// DeliverRuleset delivers a change of a ruleset as the readiness App's webhook relays it
// (RulesetDelivery) to the intake (delivery.ApplyWindowEnvelope). It fails the test unless the
// delivery wakes the evaluator for Repo (mergewindow.MergeWindowChannel).
func (h *Harness) DeliverRuleset(org bool) {
	h.t.Helper()
	ctx := h.t.Context()
	e := h.RulesetDelivery(org)
	listener, err := h.Store.Pool.Listener(ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = listener.Close(context.WithoutCancel(ctx)) }()
	if _, err := listener.Exec(ctx, "listen "+mergewindow.MergeWindowChannel); err != nil {
		h.t.Fatal(err)
	}
	if err := delivery.ApplyWindowEnvelope(ctx, h.Store.Pool, []string{Repo}, e); err != nil {
		h.t.Fatalf("apply the ruleset delivery on %s: %v", e.Topic, err)
	}
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := listener.WaitForNotification(wait); err != nil {
		h.t.Fatalf("the ruleset delivery on %s woke no decision of %s: %v", e.Topic, Repo, err)
	}
}
