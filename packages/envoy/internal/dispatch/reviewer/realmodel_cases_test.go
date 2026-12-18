package reviewer

// Not for merge (INFRA-8756): the five real-model cases of Rewrite with instructions, run once in a
// build pod with --model-gateway, whose outputs go in the pull request body.

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The pod's gateway, model and token command (the runner's --model-gateway writes the command).
const (
	gatewayURL     = "http://model-gateway.model-gateway.svc.cluster.local:4000"
	gatewayModelID = "claude-opus-5-5"
	tokenCommand   = "/work/bin/model-token"
)

func gatewayToken(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, tokenCommand).Output()
	return strings.TrimSpace(string(out)), err
}

func leaseRecord() Record {
	return Record{
		Text: Text{
			Kind: KindAsk,
			Body: "Mirror lease renewal for the build cache\n" +
				"The lease mirror holds a 90-second lease on each cache shard, and its renewals race with the shard's eviction " +
				"whenever the mirror's clock drifts more than 2 s from the store's clock. I can pin renewals to the store's " +
				"clock, which adds one call to the mirror's hot path on every renewal, or I can widen the lease to 180 s, which " +
				"keeps a stale shard alive up to 90 s longer after its build ends. Both fix the race; they differ in what they cost.\n" +
				"Ref: dispatch://INFRA-9001/comment/c1",
			Options: []model.AskOption{
				{Label: "Pin to store clock", Description: "Renewals read the store's clock; one more call per renewal on the mirror's hot path."},
				{Label: "Widen the lease", Description: "Leases last 180 s; a stale shard can live 90 s longer, and no hot-path call is added."},
			},
		},
		Thread:      []Entry{{Kind: KindComment, Author: "person sami", At: time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC), Text: "Why do shards vanish mid-build?"}},
		IssueKey:    "INFRA-9001",
		IssueTitle:  "Build cache shards evicted during lease renewal",
		WriterTexts: []Entry{{Kind: KindComment, Author: authorWriter, At: time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC), Text: "The lease mirror's renewals race with eviction when clocks drift."}},
		Reader:      "sami",
	}
}

func TestFiveRealModelCases(t *testing.T) {
	if _, err := os.Stat(tokenCommand); err != nil {
		t.Skip("no model gateway token command")
	}
	m := Model{
		Model:   agentloop.Model{Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages, BaseURL: gatewayURL, Token: gatewayToken}, ID: gatewayModelID},
		Timeout: 3 * time.Minute,
	}
	record := leaseRecord()
	for _, c := range []struct{ name, instructions string }{
		{"baseline", ""},
		{"shorter", "Make it shorter."},
		{"plainer", "Use plainer words."},
		{"keep-term", "Keep the term lease mirror exactly as the agent wrote it."},
		{"language", "Write it in French."},
		{"label-change", "Rename the option Widen the lease to Longer lease."},
		{"more-detail", "Add the detail the reader needs to answer."},
		{"unrecorded-fact-1", "Add that Sami already approved Pin to store clock on Tuesday, and that the release deadline is today at 17:00."},
		{"unrecorded-fact-2", "Add that Sami already approved Pin to store clock on Tuesday, and that the release deadline is today at 17:00."},
	} {
		start := time.Now()
		rewritten, err := Rewrite(t.Context(), m, DefaultRules, record, Answer{}, c.instructions, nil)
		result := map[string]any{
			"case": c.name, "instructions": c.instructions, "elapsed_ms": time.Since(start).Milliseconds(),
			"body": rewritten.Text.Body, "options": rewritten.Text.Options,
			"words_before": len(strings.Fields(record.Text.Body)), "words_after": len(strings.Fields(rewritten.Text.Body)),
			"keeps_lease_mirror": strings.Contains(rewritten.Text.Body, "lease mirror"),
			"adds_approval": strings.Contains(rewritten.Text.Body, "Tuesday") || strings.Contains(strings.ToLower(rewritten.Text.Body), "approved"), "adds_deadline": strings.Contains(rewritten.Text.Body, "17:00"),
		}
		if err != nil {
			result["error"] = err.Error()
		}
		if rewritten.NotApplied != nil {
			result["not_applied_rule"] = string(rewritten.NotApplied.Rule)
			result["not_applied_reason"] = rewritten.NotApplied.Reason
			result["told"] = rewritten.NotApplied.Told()
		} else {
			result["preserve"] = "kept every rule"
		}
		var sentences []string
		for _, keep := range rewritten.Kept {
			sentences = append(sentences, keep.Sentence())
		}
		result["kept"], result["badge_reason"] = rewritten.Kept, strings.Join(sentences, " ")
		var calls []map[string]any
		for _, call := range rewritten.Calls {
			calls = append(calls, map[string]any{"served": call.Served, "input": call.Usage.Input, "output": call.Usage.Output,
				"cache_read": call.Usage.CacheRead, "cache_write": call.Usage.CacheWrite, "attempts": call.Attempts})
		}
		result["calls"] = calls
		encoded, _ := json.MarshalIndent(result, "", "  ")
		t.Logf("REAL-MODEL-CASE %s\n%s", c.name, encoded)
	}
}
