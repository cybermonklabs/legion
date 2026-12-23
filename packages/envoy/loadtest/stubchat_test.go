package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	_ "github.com/sjawhar/envoy/agentloop/protocols"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/logtest"
)

const stubChatTestToken = "stub-chat-test-token"

// stubChatAsk asks the server's own answerer one question whose search answers one issue, and
// returns the run's outcome, what its model calls used, the searches it made and its steps line,
// logged by slog's text handler as Dispatch's server logs. The answerer is the command bar's card
// as cmd/dispatch builds it from an anthropic group whose endpoint is the stand-in's command-bar
// base at server (modelGroup.agentloopModel, pace): Anthropic Messages with key, no thinking, the
// copy's deployment, paced at the copy's ceiling and at that deployment's quota.
func stubChatAsk(t *testing.T, server, key, words string) (*going.Outcome, agentloop.Usage, []string, string) {
	t.Helper()
	var logged bytes.Buffer
	defer logtest.Swap(t, slog.NewTextHandler(&logged, nil))()
	endpoint, err := url.Parse(server + stubChatBase)
	if err != nil {
		t.Fatal(err)
	}
	pacer := modelpace.New(modelpace.Config{Quotas: map[string]int{"grok-4.7": 1_000_000}}).Join(modelpace.Share{
		Deployment:      modelpace.Deployment{Kind: "anthropic", Host: endpoint.Host, Name: "grok-4.7"},
		TokensPerMinute: 1_000_000,
	})
	answerer, err := going.NewAnswerer(going.AnswererConfig{Model: agentloop.Model{
		Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages, BaseURL: endpoint.String(),
			Token: func(context.Context) (string, error) { return key, nil }},
		ID: "grok-4.7", Effort: "off",
	}, Pace: pacer})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var searches []string
	var outcome *going.Outcome
	var usage agentloop.Usage
	hit := going.Hit{Kind: "issue", ID: "DEMO-12", Title: "The route", Href: "/issues/DEMO-12"}
	err = answerer.Run(context.Background(), going.Request{
		Words: words,
		Search: func(_ context.Context, q string) ([]going.Hit, error) {
			mu.Lock()
			defer mu.Unlock()
			searches = append(searches, q)
			return []going.Hit{hit}, nil
		},
		Bodies: func(context.Context, []going.Hit) (map[string]going.Body, error) {
			return map[string]going.Body{hit.Key(): {Passage: "The route answers one question from what Dispatch holds."}}, nil
		},
		OnOutcome: func(o going.Outcome) error { outcome = &o; return nil },
		OnUsage:   func(u agentloop.Usage) { usage = u },
	}, func(going.Event) error { return nil })
	if err != nil {
		t.Fatalf("the answerer's run: %v", err)
	}
	var steps string
	for _, line := range strings.Split(logged.String(), "\n") {
		if strings.Contains(line, stubChatStepsMessage) {
			steps = line
		}
	}
	return outcome, usage, searches, steps
}

// stubChatCounting serves stub on a test server that counts the calls it is sent.
func stubChatCounting(t *testing.T, stub *stubChat) (*httptest.Server, func() int) {
	t.Helper()
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		stub.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server, func() int {
		mu.Lock()
		defer mu.Unlock()
		return calls
	}
}

// TestStubChatAnswersTheServersOwnAnswerer: the command bar's card, as cmd/dispatch builds it,
// asks the stand-in with no sample and takes its answer as a structured reply, the stand-in's
// sentence with no block, in one model call; the line the answerer logs of the run is a line a
// sample holds, which the stand-in reads back as one model call that spent what the run spent;
// and a call with another key is refused.
//
//nolint:paralleltest // it swaps slog's default logger for its buffer (stubChatAsk, logtest.Swap).
func TestStubChatAnswersTheServersOwnAnswerer(t *testing.T) {
	server, calls := stubChatCounting(t, &stubChat{token: stubChatTestToken, latency: 30 * time.Millisecond, lg: log.New(io.Discard, "", 0)})
	started := time.Now()
	outcome, usage, searches, steps := stubChatAsk(t, server.URL, stubChatTestToken, "What is the route for?")
	if outcome == nil || outcome.StructuredOutput != going.StructuredOutputAccepted || outcome.Final == nil ||
		outcome.Final.Answer != stubChatAnswer || outcome.Final.Block.Kind != going.BlockNone {
		t.Fatalf("the answerer's outcome is %+v, want the stand-in's sentence accepted as a structured reply with no block", outcome)
	}
	if elapsed := time.Since(started); elapsed < 30*time.Millisecond {
		t.Errorf("the run took %s, less than the stand-in's answer time of 30ms", elapsed)
	}
	if calls() != 1 || len(searches) != 1 {
		t.Errorf("the run made %d model calls and searched %v, want one call and its own seeding search alone", calls(), searches)
	}
	if !usage.Metered || going.SpentTokens(usage) == 0 {
		t.Errorf("the run's usage is %+v, want the stand-in's counts", usage)
	}
	if stubChatBlockNone != going.BlockNone {
		t.Errorf("the stand-in's block kind %q is not going's %q", stubChatBlockNone, going.BlockNone)
	}
	if steps == "" {
		t.Fatal("the answerer logged no line of its steps")
	}
	if _, _, err := stubChatSample(stubSample{Day: time.Now().UTC().Format(time.DateOnly), Source: "the test's answerer", Lines: mustRaw(t, steps)}); err == nil ||
		!strings.Contains(err.Error(), "which the stand-in does not read") {
		t.Errorf("the stand-in took the answerer's line as logged, or refused it otherwise: %v", err)
	}
	kept := keepSampleLine(t, steps, stubChatSampleFields)
	runs, answerTime, err := stubChatSample(stubSample{Day: time.Now().UTC().Format(time.DateOnly), Source: "the test's answerer", Lines: mustRaw(t, kept)})
	if err != nil {
		t.Fatalf("the stand-in does not read the answerer's own line, holding only the fields it reads, %q: %v", kept, err)
	}
	if len(runs) != 1 || len(runs[0]) != 1 || runs[0][0].spent != going.SpentTokens(usage) || answerTime.Answers != 1 {
		t.Errorf("the answerer's line read as %+v (%+v), want one run of one call that spent %d", runs, answerTime, going.SpentTokens(usage))
	}

	outcome, _, _, _ = stubChatAsk(t, server.URL, "another-key", "What is the route for?")
	if outcome != nil && outcome.StructuredOutput == going.StructuredOutputAccepted {
		t.Errorf("a call with another key was answered: %+v", outcome)
	}
}

// TestStubChatPlaysASampledRun: given a sample whose run made two model calls with a read between
// them, as an answerer that offered tools made, the card, which is offered no tool, makes the first
// call alone: it waits that call's time, spends its tokens, takes the stand-in's answer and
// searches only its own seeding search; the sample's answer time counts both calls.
//
//nolint:paralleltest // it swaps slog's default logger for its buffer (stubChatAsk, logtest.Swap).
func TestStubChatPlaysASampledRun(t *testing.T) {
	line := `time=2026-12-01T10:00:00.123Z msg="going: the short answer's steps" steps="model 0-80 drew 900 spent 1200; ` +
		`search_dispatch 80-90; model 90-150 drew 1500 spent 1700"`
	opts, err := stubChatArgs([]string{"-describe", "-sample", writeStubSample(t, "2026-12-01", "Cloud Logging, Dispatch's container, read by a test", line)})
	if err != nil {
		t.Fatal(err)
	}
	if opts.answerTime.Answers != 2 || opts.answerTime.P50Seconds != 0.06 || opts.answerTime.P95Seconds != 0.08 {
		t.Errorf("the sample's answer time is %+v, want 2 answers, p50 0.06 and p95 0.08", opts.answerTime)
	}
	server, calls := stubChatCounting(t, &stubChat{token: stubChatTestToken, runs: opts.runs, lg: log.New(io.Discard, "", 0)})
	started := time.Now()
	outcome, usage, searches, steps := stubChatAsk(t, server.URL, stubChatTestToken, "What is the route for in DEMO?")
	if outcome == nil || outcome.StructuredOutput != going.StructuredOutputAccepted || outcome.Final == nil || outcome.Final.Answer != stubChatAnswer {
		t.Fatalf("the answerer's outcome is %+v, want the stand-in's sentence accepted", outcome)
	}
	if calls() != 1 || len(searches) != 1 || searches[0] != "What is the route for in DEMO?" {
		t.Errorf("the run made %d model calls and searched %q, want one call and its own search of the question's words", calls(), searches)
	}
	if spent := going.SpentTokens(usage); spent != 1200 {
		t.Errorf("the run spent %d tokens, want the sample's first call's 1200", spent)
	}
	if elapsed := time.Since(started); elapsed < 80*time.Millisecond {
		t.Errorf("the run took %s, less than the sample's first call of 80ms", elapsed)
	}
	if !strings.Contains(steps, "calls=1") {
		t.Errorf("the answerer's line of the run is %q, want one model call", steps)
	}
}

// TestStubChatMakesTheSampledRunsCalls: given a sampled run whose answerer asked the model again
// after its first call, the card makes two model calls and asks again once, as production's run
// did, rather than ending at the stand-in's first answer, and spends both calls' tokens.
//
//nolint:paralleltest // it swaps slog's default logger for its buffer (stubChatAsk, logtest.Swap).
func TestStubChatMakesTheSampledRunsCalls(t *testing.T) {
	line := `time=2026-12-01T10:00:00.123Z msg="going: the short answer's steps" steps="model 0-30 drew 900 spent 1000; ` +
		`model 30-60 drew 900 spent 1100 asked again"`
	opts, err := stubChatArgs([]string{"-describe", "-sample", writeStubSample(t, "2026-12-01", "a test", line)})
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.runs) != 1 || len(opts.runs[0]) != 2 || !opts.runs[0][0].askedAgain || opts.runs[0][1].askedAgain {
		t.Fatalf("the sample read as %+v, want one run of two calls, the first asked again after", opts.runs)
	}
	server, calls := stubChatCounting(t, &stubChat{token: stubChatTestToken, runs: opts.runs, lg: log.New(io.Discard, "", 0)})
	outcome, usage, searches, steps := stubChatAsk(t, server.URL, stubChatTestToken, "What is the route for in DEMO?")
	if calls() != 2 {
		t.Errorf("the run made %d model calls, the sampled run's 2: %s", calls(), steps)
	}
	if !strings.Contains(steps, "asked again") || !strings.Contains(steps, "calls=2") {
		t.Errorf("the answerer's line of the run is %q, want two calls, the second asked again", steps)
	}
	if len(searches) != 1 {
		t.Errorf("the run searched %q, want its own seeding search alone", searches)
	}
	if outcome == nil || outcome.Final == nil || outcome.Final.Answer != stubChatAnswer || going.SpentTokens(usage) != 2100 {
		t.Errorf("the run's outcome is %+v after %d tokens, want the stand-in's answer after 1000 + 1100 tokens", outcome, going.SpentTokens(usage))
	}
}

// TestStubChatMakesNoCallOfGoingsOwnSteps: a sampled run whose steps hold the answerer's own
// search, a wait of its pacer, a read its model asked for and a model call that left no reply makes
// none of them a call of the card's: the card makes the two calls that left a reply, the second,
// which asks again, waiting the no-reply call's time too, so the run takes the sampled calls'
// whole time; a no-reply call after a run's last reply adds its time to that last call.
//
//nolint:paralleltest // it swaps slog's default logger for its buffer (stubChatAsk, logtest.Swap).
func TestStubChatMakesNoCallOfGoingsOwnSteps(t *testing.T) {
	trailing, err := stubChatSteps("model 0-30 drew 900 spent 1000; model 30-80 drew 900 no reply")
	if err != nil || len(trailing) != 1 || trailing[0].took != 80*time.Millisecond {
		t.Errorf("a run whose last call left no reply read as %+v (%v), want one call taking its own 30ms and the no-reply call's 50ms", trailing, err)
	}
	line := `time=2026-12-01T10:00:00.123Z msg="going: the short answer's steps" steps="search 0-0; model 0-30 drew 900 spent 1000; pacer 30-45; ` +
		`search_dispatch 45-50; model 50-90 drew 900 asked again no reply; model 90-120 drew 900 spent 1100"`
	opts, err := stubChatArgs([]string{"-describe", "-sample", writeStubSample(t, "2026-12-01", "a test", line)})
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.runs) != 1 || len(opts.runs[0]) != 2 || !opts.runs[0][0].askedAgain || opts.runs[0][1].took != 70*time.Millisecond {
		t.Fatalf("the sample read as %+v, want two calls with a reply, the first asked again after, the second taking the no-reply call's 40ms and its own 30ms", opts.runs)
	}
	server, calls := stubChatCounting(t, &stubChat{token: stubChatTestToken, runs: opts.runs, lg: log.New(io.Discard, "", 0)})
	started := time.Now()
	outcome, _, searches, steps := stubChatAsk(t, server.URL, stubChatTestToken, "What is the route for in DEMO?")
	if outcome == nil || outcome.Final == nil || outcome.Final.Answer != stubChatAnswer {
		t.Fatalf("the run's outcome is %+v, want the stand-in's answer", outcome)
	}
	if calls() != 2 || len(searches) != 1 || !strings.Contains(steps, "calls=2") {
		t.Errorf("the run made %d model calls and searched %q in %s, want two calls and its own search alone", calls(), searches, steps)
	}
	if elapsed := time.Since(started); elapsed < 100*time.Millisecond {
		t.Errorf("the run took %s, less than the sampled calls' 30ms, 40ms and 30ms", elapsed)
	}
}

// TestStubChatRefusesASampleItCannotRead: a line that is not the answerer's steps, one of another
// day, steps with no times, and a sample whose model calls left no reply are each refused.
func TestStubChatRefusesASampleItCannotRead(t *testing.T) {
	t.Parallel()
	steps := func(at, s string) string {
		return `time=` + at + ` msg="going: the short answer's steps" steps="` + s + `"`
	}
	for _, tc := range []struct {
		line, want string
	}{
		{`time=2026-12-01T10:00:00Z msg="dispatch: roles"`, `says "dispatch: roles"`},
		{steps("2026-12-02T10:00:00Z", "model 0-10 drew 5 spent 5"), "logged on 2026-12-02"},
		{steps("2026-12-01T10:00:00Z", "model soon drew 5 spent 5"), "no start-end"},
		{steps("2026-12-01T10:00:00Z", "model 0-10 drew 5 no reply"), "no line holds a model call that left a reply"},
		{steps("2026-12-01T10:00:00Z", "model 0-10 drew 5 spent many"), "spent no whole number"},
	} {
		_, err := stubChatArgs([]string{"-describe", "-sample", writeStubSample(t, "2026-12-01", "a test", tc.line)})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("the line %q gave %v, want an error saying %q", tc.line, err, tc.want)
		}
	}
	if _, err := stubChatArgs([]string{"-describe", "-sample", writeStubSample(t, "2026-12-01", "a test", map[string]string{"message": "going: the short answer's steps"})}); err == nil {
		t.Error("a line that is no text line was taken")
	}
}

// TestStubChatArgs: the token comes from its file and is required to serve, not to describe; each
// route's fallback says why, and -describe prints both routes' answer times under their
// stand-ins.json keys; a fallback beside its route's sample, a negative fallback, -token and an
// argument are refused.
func TestStubChatArgs(t *testing.T) {
	t.Parallel()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(stubChatTestToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	opts, err := stubChatArgs([]string{"-token-file", tokenFile})
	if err != nil || opts.token != stubChatTestToken || opts.latency != stubChatLatencyDefault || opts.listen != "127.0.0.1:8444" {
		t.Fatalf("-token-file gave %+v and %v", opts, err)
	}
	if opts.answerTime.AnswerTime != "fallback" || opts.answerTime.Latency != "1s" || !strings.Contains(opts.answerTime.Why, "no sample") {
		t.Errorf("no sample gave the answer time %+v", opts.answerTime)
	}
	if opts.gatewayLatency != stubGatewayLatencyDefault || opts.gatewayAnswerTime.AnswerTime != "fallback" || opts.gatewayAnswerTime.Latency != "5s" ||
		!strings.Contains(opts.gatewayAnswerTime.Why, "no sample of production's runs of Rewrite and Define") {
		t.Errorf("no gateway sample gave the answer time %+v", opts.gatewayAnswerTime)
	}
	described, _ := json.Marshal(opts.description())
	if !strings.HasPrefix(string(described), `{"chat":{"answer_time":"fallback","latency":"1s","why":"`) ||
		!strings.Contains(string(described), `,"model_gateway":{"answer_time":"fallback","latency":"5s","why":"`) {
		t.Errorf("-describe of the fallbacks prints %s", described)
	}
	if _, err := stubChatArgs([]string{"-describe"}); err != nil {
		t.Errorf("-describe with no token was refused: %v", err)
	}
	sample := writeStubSample(t, "2026-12-01", "a test", `time=2026-12-01T10:00:00Z msg="going: the short answer's steps" steps="model 0-10 drew 5 spent 5"`)
	gatewaySample := writeStubSample(t, "2026-12-01", "a test", stubGatewayRunLine(t, "2026-12-01T10:00:00Z", "define", 10, 10, 0))
	for _, args := range [][]string{nil, {"-token", "x"}, {"-token-file", tokenFile, "-sample", sample, "-latency", "2s"}, {"-token-file", tokenFile, "extra"}, {"-token-file", tokenFile, "-latency", "-1s"},
		{"-token-file", tokenFile, "-gateway-sample", gatewaySample, "-gateway-latency", "2s"}, {"-token-file", tokenFile, "-gateway-latency", "-1s"}} {
		if _, err := stubChatArgs(args); err == nil {
			t.Errorf("stub-chat %v was taken", args)
		}
	}
}

// TestStubChatServesHTTPSOnItsCertificate: the stand-in writes the certificate it serves on, which
// covers the host it is given, and a client that trusts that certificate alone is answered on the
// card's route, whole, in the Messages shape; a call on another route, such as the Chat Completions
// route of the answerer the card replaced, is refused 404 in Anthropic's error shape; and the
// stand-in counts the card's calls and Rewrite and Define's apart, under their stand-ins.json keys.
func TestStubChatServesHTTPSOnItsCertificate(t *testing.T) {
	t.Parallel()
	certOut := filepath.Join(t.TempDir(), "cert.pem")
	stub, err := newStubChatServer(stubChatOptions{listen: "127.0.0.1:0", certOut: certOut, token: stubChatTestToken, hosts: []string{"127.0.0.1"},
		latency: time.Millisecond, gatewayLatency: time.Millisecond, lg: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = stub.server.ServeTLS(stub.ln, "", "") }()
	t.Cleanup(func() { _ = stub.server.Close() })
	pem, err := os.ReadFile(certOut)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		t.Fatalf("%s holds no certificate", certOut)
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}
	base := "https://" + stub.ln.Addr().String()
	post := func(path, input string) *http.Response {
		body, _ := json.Marshal(map[string]any{"model": "grok-4.7", "max_tokens": 100,
			"messages": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": input}}}}})
		request, _ := http.NewRequest(http.MethodPost, base+path, bytes.NewReader(body))
		request.Header.Set("X-Api-Key", stubChatTestToken)
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("a client trusting the stand-in's certificate alone: %v", err)
		}
		t.Cleanup(func() { _ = response.Body.Close() })
		return response
	}
	response := post(stubChatRoute, "question: What is the route for?")
	var answer struct {
		Type    string `json:"type"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		StopReason string            `json:"stop_reason"`
		Usage      stubMessagesUsage `json:"usage"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil || response.StatusCode != http.StatusOK || answer.Type != "message" ||
		len(answer.Content) != 1 || answer.Content[0].Type != "text" || answer.Content[0].Text != stubChatAnswer || answer.StopReason != "end_turn" ||
		answer.Usage.InputTokens == 0 || answer.Usage.OutputTokens == 0 {
		t.Errorf("the whole answer is HTTP %d %+v (%v), want the stand-in's sentence as prose and its usage", response.StatusCode, answer, err)
	}
	response = post("/models/chat/completions", "question: What is the route for?")
	var refused struct {
		Type  string `json:"type"`
		Error struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	if err := json.NewDecoder(response.Body).Decode(&refused); err != nil || response.StatusCode != http.StatusNotFound || refused.Type != "error" || refused.Error.Type != "not_found_error" {
		t.Errorf("a call on the Chat Completions route was answered HTTP %d %+v (%v), want 404 not_found_error", response.StatusCode, refused, err)
	}
	if response := post(stubGatewayRoute, "<text kind=\"comment\">\nThe store keeps rows.\n</text>\n"); response.StatusCode != http.StatusOK {
		t.Errorf("a rewrite on the gateway's route was answered HTTP %d", response.StatusCode)
	}
	response, err = client.Get(base + standInServedRoute)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var served map[string]standInServed
	if err := json.NewDecoder(response.Body).Decode(&served); err != nil ||
		served[stubChatKey] != (standInServed{Alive: true, Answered: 1, Refused: 1}) || served[stubGatewayKey] != (standInServed{Alive: true, Answered: 1}) {
		t.Errorf("the stand-in served %+v (%v), want the card's one answer and one refusal under %q and Rewrite and Define's one answer under %q", served, err, stubChatKey, stubGatewayKey)
	}
}

// stubGatewayRunLine is the line the server logs as a run of aid ends (modelrun.Log), through
// slog's text handler as Dispatch's server logs, at at, holding the fields the stand-in reads, as a
// sample does: its first text, its whole answer and its refine stored firstMS, wholeMS and refinedMS
// after it began; a run that stored no words failed.
func stubGatewayRunLine(t *testing.T, at, aid string, firstMS, wholeMS, refinedMS int) string {
	t.Helper()
	when, err := time.Parse(time.RFC3339, at)
	if err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey && len(groups) == 0 {
			a.Value = slog.TimeValue(when)
		}
		return a
	}}))
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	outcome := "failed"
	if wholeMS > 0 {
		outcome = map[string]string{"rewrite": "rewritten", "define": "defined"}[aid]
	}
	modelrun.Log(logger, modelrun.Record{Aid: aid, Run: "run-1", Outcome: outcome, Build: "abc123", Started: when.Add(-ms(max(wholeMS, refinedMS))),
		FirstText: ms(firstMS), Whole: ms(wholeMS), Refined: ms(refinedMS), InputTokens: 900, OutputTokens: 120})
	return keepSampleLine(t, strings.TrimSuffix(logged.String(), "\n"), stubGatewaySampleFields)
}

// stubGatewayModel is Rewrite and Define's model as cmd/dispatch builds an anthropic group's
// (modelGroup.agentloopModel and share): Anthropic Messages at url with key, no thinking,
// production's deployment, paced at production's tokens-per-minute ceiling.
func stubGatewayModel(url, key string) reviewer.Model {
	pacer := modelpace.New(modelpace.Config{}).Join(modelpace.Share{
		Deployment:      modelpace.Deployment{Kind: "anthropic", Host: "stub-chat", Name: "claude-opus-5-5"},
		TokensPerMinute: 200_000,
	})
	return reviewer.Model{Model: agentloop.Model{
		Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages, BaseURL: url, Token: func(context.Context) (string, error) { return key, nil }},
		ID:       "claude-opus-5-5", Effort: "off",
	}, Pace: pacer, Timeout: 20 * time.Second}
}

// lockedBuffer is a log a test reads while the stand-in's handlers write it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestStubChatServesTheServersRewriteAndDefine: given a sample of the server's own run lines
// (modelrun.Log) of a Rewrite that refined and of a Define, beside a failed run that holds no time,
// the server's Rewrite and Define (package reviewer), calling Anthropic Messages as an anthropic
// model group does, take the stand-in's answers: a rewrite of an ask, an issue and a comment that
// is the text as it stands and so keeps every rule of what a rewrite keeps, a refine, and a
// definition of each word; each call waits the time of its own kind of run (the rewrite's
// whole_ms, the refine's refined_ms past it, the Define's whole_ms); and a call with another key is
// refused 401.
//
//nolint:paralleltest // it sends on http.DefaultTransport (agentloop's model calls under reviewer.Rewrite and reviewer.Define), whose idle connections another test's httptest.Server.Close closes.
func TestStubChatServesTheServersRewriteAndDefine(t *testing.T) {
	day := time.Now().UTC().Format(time.DateOnly)
	at := day + "T10:00:00Z"
	opts, err := stubChatArgs([]string{"-describe", "-gateway-sample", writeStubSample(t, day, "Cloud Logging, Dispatch's container, read by a test",
		stubGatewayRunLine(t, at, "rewrite", 80, 80, 200), stubGatewayRunLine(t, at, "define", 60, 60, 0), stubGatewayRunLine(t, at, "rewrite", 0, 0, 0))})
	if err != nil {
		t.Fatal(err)
	}
	if a := opts.gatewayAnswerTime; a.AnswerTime != "sample" || a.Day != day || a.Answers != 3 || a.P50Seconds != 0.08 || a.P95Seconds != 0.12 {
		t.Errorf("the sample's answer time is %+v, want 3 answers (the rewrite's 80ms, its refine's 120ms, the Define's 60ms), p50 0.08 and p95 0.12", a)
	}
	var logged lockedBuffer
	server := httptest.NewServer(&stubChat{token: stubChatTestToken, gatewayTimes: opts.gatewayTimes, lg: log.New(&logged, "", 0)})
	t.Cleanup(server.Close)
	m := stubGatewayModel(server.URL, stubChatTestToken)
	ctx := context.Background()
	ask := reviewer.Record{Text: reviewer.Text{Kind: reviewer.KindAsk, Multiple: true,
		Body:    "Finding from tester\nThe store drops rows on restart; the <question> tag & <b>bold</b> stay as written.\nRef: dispatch://DEMO-12/comment/c1",
		Options: []model.AskOption{{Label: "Ship", Description: "Release it today, see https://example.com/notes"}, {Label: "Hold"}}},
		IssueKey: "DEMO-12", IssueTitle: "The store"}
	records := []reviewer.Record{ask,
		{Text: reviewer.Text{Kind: reviewer.KindIssue, Title: "The store drops rows", Body: "## Spec\n\nThe store keeps <text> rows.\n\n:::ask{#blk}\nWhich store?\n:::"},
			IssueKey: "DEMO-12", IssueTitle: "The store drops rows"},
		{Text: reviewer.Text{Kind: reviewer.KindComment, Body: "Short comment\nThe store keeps rows."}, IssueKey: "DEMO-12", IssueTitle: "The store"},
	}
	for _, record := range records {
		started := time.Now()
		rewritten, err := reviewer.Rewrite(ctx, m, reviewer.DefaultRules, record, reviewer.Answer{}, nil)
		if err != nil || rewritten.NotApplied != nil || !reflect.DeepEqual(rewritten.Text, record.Text) {
			t.Fatalf("the %s's rewrite is %+v (%v), want its text as it stands, applied", record.Text.Kind, rewritten, err)
		}
		if elapsed := time.Since(started); elapsed < 80*time.Millisecond {
			t.Errorf("the %s's rewrite took %s, less than the sampled rewrite's 80ms", record.Text.Kind, elapsed)
		}
		if call := rewritten.Calls[0]; call.Attempts != 1 || !call.Usage.Metered || call.Served != "claude-opus-5-5" {
			t.Errorf("the %s's rewrite call is %+v, want one try, its usage reported, served as the deployment it named", record.Text.Kind, call)
		}
	}
	started := time.Now()
	refine, err := reviewer.Rewrite(ctx, m, reviewer.DefaultRules, ask, reviewer.Answer{Question: "What does the store drop?", Text: "The store drops the rows written in its last second."}, nil)
	if err != nil || refine.NotApplied != nil || !reflect.DeepEqual(refine.Text, ask.Text) {
		t.Fatalf("the refine is %+v (%v), want the ask's text as it stands, applied", refine, err)
	}
	if elapsed := time.Since(started); elapsed < 120*time.Millisecond {
		t.Errorf("the refine took %s, less than the sampled refine's 200ms - 80ms", elapsed)
	}
	started = time.Now()
	defined, err := reviewer.Define(ctx, m, reviewer.DefaultRules, ask, []string{"store", "rows on <restart>"}, reviewer.Answer{}, nil)
	if err != nil || len(defined.Definitions) != 2 || defined.Definitions[0].Words != "store" || defined.Definitions[1].Words != "rows on <restart>" ||
		defined.Definitions[0].Meaning != stubGatewayMeaning || defined.Definitions[1].Links == nil {
		t.Fatalf("the Define is %+v (%v), want the stand-in's meaning of each word", defined, err)
	}
	if elapsed := time.Since(started); elapsed < 60*time.Millisecond {
		t.Errorf("the Define took %s, less than the sampled Define's 60ms", elapsed)
	}
	drew := func(call, end string) int {
		n := 0
		for _, line := range strings.Split(logged.String(), "\n") {
			if strings.Contains(line, " a "+call+" call,") && strings.HasSuffix(line, "its end after "+end) {
				n++
			}
		}
		return n
	}
	if drew("rewrite", "80ms") != 3 || drew("refine", "120ms") != 1 || drew("define", "60ms") != 1 {
		t.Errorf("the stand-in's calls drew %s, want three rewrites at 80ms, a refine at 120ms and a Define at 60ms", logged.String())
	}

	_, err = reviewer.Rewrite(ctx, stubGatewayModel(server.URL, "another-key"), reviewer.DefaultRules, ask, reviewer.Answer{}, nil)
	var failed *reviewer.ModelError
	if !errors.As(err, &failed) || failed.Status != http.StatusUnauthorized {
		t.Errorf("a call with another key gave %v, want the provider's 401", err)
	}
}

// TestStubChatStreamsAGatewayAnswerAtTheSampledTimes: a streamed Messages call sends its first text
// at the drawn run's first_text_ms and ends at its whole_ms, in Anthropic's events; a call that
// asks for no stream is answered whole at whole_ms; a call with another key as its x-api-key, or
// with any key as its bearer, where agentloop sends none, is refused 401 in Anthropic's error shape.
//
//nolint:paralleltest // it sends on http.DefaultTransport (http.DefaultClient), whose idle connections another test's httptest.Server.Close closes; its 80 ms from the stream's first text to its end is time the load of tests running beside it could use up.
func TestStubChatStreamsAGatewayAnswerAtTheSampledTimes(t *testing.T) {
	opts, err := stubChatArgs([]string{"-describe", "-gateway-sample", writeStubSample(t, "2026-12-01", "a test", stubGatewayRunLine(t, "2026-12-01T10:00:00Z", "define", 40, 150, 0))})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(&stubChat{token: stubChatTestToken, gatewayTimes: opts.gatewayTimes, lg: log.New(io.Discard, "", 0)})
	t.Cleanup(server.Close)
	input := "<text kind=\"comment\">\nThe store keeps rows.\n</text>\n\n<words>\n- store\n</words>\n"
	post := func(stream bool, header, value string) (*http.Response, time.Time) {
		body, _ := json.Marshal(map[string]any{"model": "claude-opus-5-5", "max_tokens": 100, "stream": stream,
			"messages": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": input}}}}})
		request, _ := http.NewRequest(http.MethodPost, server.URL+stubGatewayRoute, bytes.NewReader(body))
		request.Header.Set(header, value)
		started := time.Now()
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = response.Body.Close() })
		return response, started
	}

	response, started := post(true, "X-Api-Key", stubChatTestToken)
	var firstText, stopped time.Duration
	var text strings.Builder
	scanner := bufio.NewScanner(response.Body)
	for scanner.Scan() {
		data, ok := strings.CutPrefix(scanner.Text(), "data: ")
		if !ok {
			continue
		}
		var event struct {
			Type  string `json:"type"`
			Delta struct {
				Text string `json:"text"`
			} `json:"delta"`
		}
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			t.Fatalf("the stream's event %s: %v", data, err)
		}
		switch event.Type {
		case "content_block_delta":
			if firstText == 0 {
				firstText = time.Since(started)
			}
			text.WriteString(event.Delta.Text)
		case "message_stop":
			stopped = time.Since(started)
		}
	}
	if firstText < 40*time.Millisecond || stopped < 150*time.Millisecond || stopped-firstText < 80*time.Millisecond {
		t.Errorf("the stream's first text came after %s and its end after %s, want the run's first text at 40ms and its end at 150ms", firstText, stopped)
	}
	var defined struct {
		Definitions []struct {
			Words   string   `json:"words"`
			Meaning string   `json:"meaning"`
			Links   []string `json:"links"`
		} `json:"definitions"`
	}
	if err := json.Unmarshal([]byte(text.String()), &defined); err != nil || len(defined.Definitions) != 1 || defined.Definitions[0].Words != "store" || defined.Definitions[0].Links == nil {
		t.Errorf("the streamed text %q is no definition of the one word (%v)", text.String(), err)
	}

	response, started = post(false, "X-Api-Key", stubChatTestToken)
	var whole struct {
		Type    string `json:"type"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		Usage struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.NewDecoder(response.Body).Decode(&whole); err != nil || response.StatusCode != http.StatusOK || whole.Type != "message" ||
		len(whole.Content) != 1 || !strings.Contains(whole.Content[0].Text, `"words":"store"`) || whole.Usage.InputTokens == 0 || whole.Usage.OutputTokens == 0 {
		t.Errorf("the whole answer is HTTP %d %+v (%v), want the definition and its usage", response.StatusCode, whole, err)
	}
	if elapsed := time.Since(started); elapsed < 150*time.Millisecond {
		t.Errorf("the whole answer came after %s, before the run's 150ms", elapsed)
	}

	for _, header := range [][2]string{{"X-Api-Key", "another"}, {"Authorization", "Bearer another"}, {"Authorization", "Bearer " + stubChatTestToken}} {
		response, _ := post(false, header[0], header[1])
		var refused struct {
			Type  string `json:"type"`
			Error struct {
				Type string `json:"type"`
			} `json:"error"`
		}
		_ = json.NewDecoder(response.Body).Decode(&refused)
		if response.StatusCode != http.StatusUnauthorized || refused.Type != "error" || refused.Error.Type != "authentication_error" {
			t.Errorf("a call with %s %q was answered HTTP %d %+v, want 401 authentication_error", header[0], header[1], response.StatusCode, refused)
		}
	}
}

// TestStubChatRefusesAGatewaySampleItCannotRead: a line that is not a run's, one of another day, a
// run of the answerer's aid, a time that is no whole number of milliseconds, a first text after
// the whole answer, a refine not after it, a line that is no text line, and a sample whose runs
// stored no words are each refused.
func TestStubChatRefusesAGatewaySampleItCannotRead(t *testing.T) {
	t.Parallel()
	const at = "2026-12-01T10:00:00Z"
	for _, tc := range []struct {
		line any
		want string
	}{
		{`time=2026-12-01T10:00:00Z msg="dispatch: roles"`, `says "dispatch: roles"`},
		{stubGatewayRunLine(t, "2026-12-02T10:00:00Z", "rewrite", 10, 10, 0), "logged on 2026-12-02"},
		{stubGatewayRunLine(t, at, "bar-card", 10, 10, 0), `aid "bar-card"`},
		{strings.Replace(stubGatewayRunLine(t, at, "define", 10, 10, 0), "whole_ms=10", "whole_ms=soon", 1), `whole_ms="soon" is no whole number of milliseconds`},
		{stubGatewayRunLine(t, at, "define", 20, 10, 0), "comes after its whole answer"},
		{stubGatewayRunLine(t, at, "rewrite", 10, 10, 10), "is not stored after its whole answer"},
		{map[string]string{"message": "dispatch: model aid run"}, "no text line"},
		{stubGatewayRunLine(t, at, "rewrite", 0, 0, 0), "no line holds a run that stored its words"},
	} {
		_, err := stubChatArgs([]string{"-describe", "-gateway-sample", writeStubSample(t, "2026-12-01", "a test", tc.line)})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("the line %v gave %v, want an error saying %q", tc.line, err, tc.want)
		}
	}
}
