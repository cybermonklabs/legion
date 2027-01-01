package main

import (
	"context"
	"encoding/json"
	"log"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
	_ "github.com/cybermonklabs/legion/packages/envoy/agentloop/protocols"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func serveStubModel(t *testing.T, opts stubModelOptions) string {
	t.Helper()
	opts.listen, opts.lg = "127.0.0.1:0", log.New(&logtest.Buffer{}, "", 0)
	stub, err := newStubModel(opts)
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- stub.serve() }()
	t.Cleanup(func() {
		if err := stub.close(); err != nil {
			t.Errorf("close the stub: %v", err)
		}
		if err := <-served; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	return "http://" + stub.addr()
}

func askStubModel(ctx context.Context, url, key string) (agentloop.Result, error) {
	return agentloop.Run(ctx, agentloop.Request{
		Model: agentloop.Model{
			Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages, BaseURL: url, Token: func(context.Context) (string, error) { return key, nil }},
			ID:       "example-model",
		},
		Input:  []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: "Is this question answered already?"}}}},
		Bounds: agentloop.Bounds{Time: time.Minute, Calls: 1, OutputTokens: 3000},
	})
}

var settledReply = regexp.MustCompile(`\{[^{}]*"answered"[^{}]*\}`)

func TestAskComparisonModelGivesEachVerdictAfterItsOwnTime(t *testing.T) {
	t.Parallel()
	opts, err := stubModelArgs([]string{"-key-file", credentialFileAt(t, "model-key", "stub-key\n"),
		"-verdicts", credentialFileAt(t, "verdicts", "2500000 yes\n\n1000000 no\n")})
	if err != nil {
		t.Fatal(err)
	}
	c := clocktest.New(time.Unix(0, 0))
	opts.clock = c
	url := serveStubModel(t, opts)

	for at, want := range []struct {
		delay    time.Duration
		answered bool
		by       []int
	}{{2500 * time.Millisecond, true, []int{1}}, {time.Second, false, nil}, {2500 * time.Millisecond, true, []int{1}}} {
		type outcome struct {
			result agentloop.Result
			err    error
		}
		done := make(chan outcome, 1)
		go func() {
			result, err := askStubModel(testwait.Context(t), url, "stub-key")
			done <- outcome{result, err}
		}()
		due := c.AwaitArmed(t, "the verdict's time", 1)[0]
		if delay := due.Sub(c.Now()); delay != want.delay {
			t.Errorf("verdict %d comes after %v, want %v", at+1, delay, want.delay)
		}
		c.Advance(due.Sub(c.Now()))
		got := testwait.Receive(t, "the verdict", done)
		if got.err != nil || got.result.Fault != "" {
			t.Fatalf("call %d: %v, fault %q: %s", at+1, got.err, got.result.Fault, got.result.Detail)
		}
		replies := settledReply.FindAllString(got.result.Text, -1)
		if len(replies) == 0 {
			t.Fatalf("call %d replied %q, which holds no verdict", at+1, got.result.Text)
		}
		var verdict struct {
			Answered bool  `json:"answered"`
			By       []int `json:"by"`
		}
		if err := json.Unmarshal([]byte(replies[len(replies)-1]), &verdict); err != nil {
			t.Fatalf("call %d: %v", at+1, err)
		}
		if verdict.Answered != want.answered || len(verdict.By) != len(want.by) {
			t.Errorf("call %d says %+v, want answered %t by %v", at+1, verdict, want.answered, want.by)
		}
	}

	tally, err := readStubModelTally(t.Context(), newAPI(url, "", 1).client, url)
	if err != nil {
		t.Fatal(err)
	}
	if tally.Calls != 3 || tally.Named != 2 {
		t.Errorf("the stub counts %+v, want 3 calls of which 2 named a question", tally)
	}
}

func TestAskComparisonModelRefusesAWrongKeyAndABadFile(t *testing.T) {
	t.Parallel()
	url := serveStubModel(t, stubModelOptions{key: "stub-key", verdicts: []stubModelVerdict{{after: 0, named: true}}})
	result, err := askStubModel(testwait.Context(t), url, "another-key")
	if err == nil && result.Fault == "" {
		t.Errorf("a call with another key was answered: %q", result.Text)
	}

	keyFile := credentialFileAt(t, "model-key", "stub-key\n")
	for content, want := range map[string]string{
		"1000 yes\n2000 maybe\n": `line 2: "2000 maybe"`,
		"soon yes\n":             `line 1: "soon yes"`,
		"-1 no\n":                `line 1: "-1 no"`,
		"\n":                     "holds no verdict",
	} {
		_, err := stubModelArgs([]string{"-key-file", keyFile, "-verdicts", credentialFileAt(t, "verdicts", content)})
		if err == nil || !strings.Contains(err.Error(), "-verdicts") || !strings.Contains(err.Error(), want) {
			t.Errorf("-verdicts of %q: error %v, want %q", content, err, want)
		}
	}
	for _, args := range [][]string{{"-key-file", keyFile}, {"-verdicts", credentialFileAt(t, "verdicts", "1 no\n")}} {
		if _, err := stubModelArgs(args); err == nil || !strings.Contains(err.Error(), "is required") {
			t.Errorf("args %q: error %v, want a refusal naming what is required", args, err)
		}
	}
}
