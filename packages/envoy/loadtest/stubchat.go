package main

// loadgen stub-chat: the chat completions endpoint Dispatch's answerer calls (DISPATCH_ANSWERER,
// cmd/dispatch/answerer.go), stood in for a copy of production. Production's answerer calls a
// model deployment of Azure AI Foundry, which the copy may not call; with the stand-in, each
// question of the going routes (internal/dispatch/api/going_routes.go) runs the answerer's whole
// loop, its model calls, its reads and its pacing, rather than ending at once on a refused call.
//
// The server's client is the contract (agentloop's openai-chat provider, which package going
// drives): the stand-in serves POST <base>/chat/completions over https with a certificate it
// generates, refuses a call whose bearer token is not its own, and answers in the Chat Completions
// shape, streamed as the call asks: a turn of tool calls, or the answer, which is going's Final
// object for a call that carries a response_format and its answer alone as prose for one that does
// not. Every answer says the same sentence and draws no block, which the answerer's checks pass
// (going/answer_check.go): it says nothing Dispatch holds or lacks, writes no number and names no
// chart. Each answer reports its token counts, which the answerer settles the pacer's charge to.
//
// The answer times come from a sample of production's runs on one named day (-sample): the line
// the answerer logs as a run ends, "going: the short answer's steps" (going/answer_steps.go), which
// gives each model call its start, its end and the tokens it spent, and each read the run made
// between them. A question draws one of the sample's runs by its text, so every call of one run
// answers from the same sampled run: call n waits that run's model call n, spends its tokens, and
// calls the reads that call was followed by; a call after which production's run asked the model
// again answers what the answerer's check refuses, so the copy's run asks again too; the last call
// answers. So the copy's run makes the sampled run's model calls and reads. The answer streams
// whole at the call's end: the steps line holds no call's time to its first byte. With no sample,
// each call answers at once with the answer after -latency, the fallback, and the stand-in says so.
//
// The stand-in also serves the model gateway that Rewrite and Define call (the model group
// DISPATCH_REWRITE_DEFINE_MODEL_*, cmd/dispatch/writing_settings.go), whose client is agentloop's
// Anthropic Messages provider, which package reviewer drives: POST <base>/v1/messages, with the same
// token as its x-api-key, answered whole or streamed as the call asks. A Define's call is answered
// with a meaning of each word its user message lists; a Rewrite's, its refine's too, with the text
// it rewrites as it stands, which keeps every rule of what a rewrite keeps (reviewer.Preserve), so
// the server writes it as it writes any rewrite. Each call's answer time is drawn, with a fixed
// seed, from a sample of production's runs on one named day (-gateway-sample): the line each run of
// Rewrite or Define logs as it ends, "dispatch: model aid run" (internal/dispatch/modelrun), by the
// call's kind. A Rewrite's first call and a Define take a run's first_text_ms and whole_ms of their
// own aid, and a streamed call sends its first text at the one and ends at the other. A refine
// takes refined_ms less whole_ms: refined_ms counts past the first rewrite's write and the writer
// session's answer, so the refine's own call took that time at most. A run's times count from its
// start to the write of its words, so they hold Dispatch's own reads and writes beside the model
// call, and the copy's calls take no less than production's. A failed run stored no words and
// holds no time. With no sample each call answers after -gateway-latency, the fallback, and the
// stand-in says so.

import (
	"bytes"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// stubChatRoute is the route agentloop's openai-chat provider appends to the endpoint.
	stubChatRoute = "/chat/completions"
	// stubChatStepsMessage is the answerer's line of a run's steps (answerSteps.log), and
	// stubChatModelStep the name it gives a model call.
	stubChatStepsMessage = "going: the short answer's steps"
	stubChatModelStep    = "model"
	// stubChatAnswer is every answer's text. Its full-answer sentence passes the check of words
	// that ask about the blocks between issues (going's linksClaim), which an answer that writes
	// none of it would be asked again for, so no question makes the copy ask once more than
	// production did.
	stubChatAnswer = "The load test's stand-in model answered this question in place of production's model; this needs the full answer."
	// stubChatAskedAgain is the answer of a call after which production's run asked the model
	// again: it says Dispatch lacks what a block between issues decides, which the answerer's
	// check refuses on any call (going's uncoveredDenial, deniedLinks), so the run asks again as
	// production's did.
	stubChatAskedAgain = "Dispatch holds no blocked issues."
	// stubChatBlockNone is the block kind of an answer that draws none (going.BlockNone).
	stubChatBlockNone = "none"
	// stubChatRequestLimit bounds a request body: a call carries the rules, the tools and the
	// reads' answers, well under it.
	stubChatRequestLimit = 16 << 20
	// stubChatChunk is how many runes one frame of a streamed answer carries.
	stubChatChunk = 64
	// stubChatLatencyDefault is the fallback answer time of a call, for a stand-in given no
	// sample. It is chosen: one second, a short model call.
	stubChatLatencyDefault = time.Second
	// stubGatewayRoute is the route agentloop's Anthropic Messages provider appends to a model
	// group's endpoint (DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT).
	stubGatewayRoute = "/v1/messages"
	// stubGatewayRunMessage is the line a run of a person's model aid logs as it ends
	// (modelrun.Log).
	stubGatewayRunMessage = "dispatch: model aid run"
	// stubGatewayMeaning is every definition's meaning.
	stubGatewayMeaning = "The load test's stand-in model defined these words in place of production's model."
	// stubGatewayLatencyDefault is the fallback answer time of a call of Rewrite or Define, for a
	// stand-in given no gateway sample. It is chosen: five seconds, about one reply of a few
	// hundred words from a model that does not think first.
	stubGatewayLatencyDefault = 5 * time.Second
)

// The calls of Rewrite and Define, each of which draws its answer time from its own kind of the
// sample's runs: a Rewrite's first call and a Define, named as their runs name their aid, and a
// Rewrite's refine, its call made again with the writer session's answer.
const (
	stubGatewayRewrite = "rewrite"
	stubGatewayDefine  = "define"
	stubGatewayRefine  = "refine"
)

var stubChatDefaultHosts = []string{"localhost", "127.0.0.1", "::1"}

// stubChatCall is one model call of a sampled run: how long it took, the tokens it spent, the
// reads the run called after it, by tool name, in order, and whether the run asked the model again
// after its answer.
type stubChatCall struct {
	took       time.Duration
	spent      int
	tools      []string
	askedAgain bool
}

// stubChatRuns are a sample's runs, each its model calls that left a reply, in order.
type stubChatRuns [][]stubChatCall

// stubChatSteps reads one run's steps as the answerer logs them: steps parted by "; ", each its
// name and its start and end in milliseconds ("model 0-2100 drew 5400 spent 5100", "search_dispatch
// 2100-2160"), a model call that left no reply marked "no reply", and the call that asks again
// after the check refused a reply marked "asked again". It keeps the model calls that spent
// tokens, each with the reads that followed it before the next model call, and marks the call
// whose answer the run asked again after.
func stubChatSteps(steps string) ([]stubChatCall, error) {
	var calls []stubChatCall
	following := false
	for _, step := range strings.Split(steps, "; ") {
		fields := strings.Fields(step)
		if len(fields) < 2 {
			return nil, fmt.Errorf("step %q is no name and time", step)
		}
		from, to, ok := strings.Cut(fields[1], "-")
		start, startErr := strconv.Atoi(from)
		end, endErr := strconv.Atoi(to)
		if !ok || startErr != nil || endErr != nil || end < start {
			return nil, fmt.Errorf("step %q has no start-end in milliseconds", step)
		}
		if fields[0] != stubChatModelStep {
			if following {
				calls[len(calls)-1].tools = append(calls[len(calls)-1].tools, fields[0])
			}
			continue
		}
		following = false
		if strings.Contains(step, " asked again") && len(calls) > 0 {
			calls[len(calls)-1].askedAgain = true
		}
		for i := 2; i+1 < len(fields); i++ {
			if fields[i] != "spent" {
				continue
			}
			spent, err := strconv.Atoi(fields[i+1])
			if err != nil || spent < 0 {
				return nil, fmt.Errorf("step %q spent no whole number of tokens", step)
			}
			calls = append(calls, stubChatCall{took: time.Duration(end-start) * time.Millisecond, spent: spent})
			following = true
		}
	}
	return calls, nil
}

// stubChatSample reads the answerer's runs from sample: every line must be the answerer's line
// of a run's steps, as its text handler wrote it, of the sample's day. A run whose model calls
// left no reply adds no run; the sample must hold one call with a reply at least.
func stubChatSample(sample stubSample) (stubChatRuns, stubAnswerTime, error) {
	var runs stubChatRuns
	var took []time.Duration
	for i, raw := range sample.Lines {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, stubAnswerTime{}, fmt.Errorf("line %d is no text line of the answerer's log: %w", i+1, err)
		}
		fields, err := parseLineFields(text)
		if err != nil {
			return nil, stubAnswerTime{}, fmt.Errorf("line %d: %w", i+1, err)
		}
		values := map[string]string{}
		for _, field := range fields {
			values[field.Key] = field.Value
		}
		if values["msg"] != stubChatStepsMessage {
			return nil, stubAnswerTime{}, fmt.Errorf("line %d says %q, which is not the answerer's line of a run's steps", i+1, values["msg"])
		}
		at, _ := time.Parse(time.RFC3339Nano, values["time"])
		if err := sample.onDay(i, at); err != nil {
			return nil, stubAnswerTime{}, err
		}
		calls, err := stubChatSteps(values["steps"])
		if err != nil {
			return nil, stubAnswerTime{}, fmt.Errorf("line %d: %w", i+1, err)
		}
		if len(calls) == 0 {
			continue
		}
		runs = append(runs, calls)
		for _, call := range calls {
			took = append(took, call.took)
		}
	}
	if len(runs) == 0 {
		return nil, stubAnswerTime{}, errors.New("no line holds a model call that left a reply")
	}
	return runs, stubSampleAnswerTime(sample, took), nil
}

// stubGatewayTime is one call's answer time: when its first text is sent and when it ends.
type stubGatewayTime struct {
	first, whole time.Duration
}

// stubGatewayTimes are a gateway sample's answer times by kind of call, which a call draws from.
type stubGatewayTimes struct {
	byCall map[string][]stubGatewayTime
	all    []stubGatewayTime

	mu    sync.Mutex
	draws *rand.Rand
}

// stubGatewaySample reads the answer times of Rewrite and Define from sample: every line must be
// the line a run of either logs as it ends, as the server's text handler wrote it, of the sample's
// day, with whole milliseconds, its first text no later than its whole answer and a refine after
// it. A run that stored no words (whole_ms 0) holds no answer time; the sample must hold one run
// that did at least.
func stubGatewaySample(sample stubSample) (*stubGatewayTimes, stubAnswerTime, error) {
	times := &stubGatewayTimes{byCall: map[string][]stubGatewayTime{}, draws: rand.New(rand.NewPCG(stubSampleDraws, stubSampleDraws))}
	var wholes []time.Duration
	add := func(call string, at stubGatewayTime) {
		times.byCall[call] = append(times.byCall[call], at)
		times.all = append(times.all, at)
		wholes = append(wholes, at.whole)
	}
	for i, raw := range sample.Lines {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, stubAnswerTime{}, fmt.Errorf("line %d is no text line of Dispatch's log: %w", i+1, err)
		}
		fields, err := parseLineFields(text)
		if err != nil {
			return nil, stubAnswerTime{}, fmt.Errorf("line %d: %w", i+1, err)
		}
		values := map[string]string{}
		for _, field := range fields {
			values[field.Key] = field.Value
		}
		if values["msg"] != stubGatewayRunMessage {
			return nil, stubAnswerTime{}, fmt.Errorf("line %d says %q, which is not the line a run of Rewrite or Define logs as it ends", i+1, values["msg"])
		}
		at, _ := time.Parse(time.RFC3339Nano, values["time"])
		if err := sample.onDay(i, at); err != nil {
			return nil, stubAnswerTime{}, err
		}
		aid := values["aid"]
		if aid != stubGatewayRewrite && aid != stubGatewayDefine {
			return nil, stubAnswerTime{}, fmt.Errorf("line %d is a run of aid %q, which calls no model through the gateway: the stand-in serves the runs of aid rewrite and define", i+1, aid)
		}
		took := map[string]time.Duration{}
		for _, key := range []string{"first_text_ms", "whole_ms", "refined_ms"} {
			ms, err := strconv.ParseInt(values[key], 10, 64)
			if err != nil || ms < 0 {
				return nil, stubAnswerTime{}, fmt.Errorf("line %d: %s=%q is no whole number of milliseconds", i+1, key, values[key])
			}
			took[key] = time.Duration(ms) * time.Millisecond
		}
		first, whole, refined := took["first_text_ms"], took["whole_ms"], took["refined_ms"]
		switch {
		case whole == 0:
			continue
		case first > whole:
			return nil, stubAnswerTime{}, fmt.Errorf("line %d: its first text (first_text_ms) comes after its whole answer (whole_ms)", i+1)
		case refined > 0 && refined <= whole:
			return nil, stubAnswerTime{}, fmt.Errorf("line %d: its refine (refined_ms) is not stored after its whole answer (whole_ms)", i+1)
		}
		add(aid, stubGatewayTime{first: first, whole: whole})
		if refined > 0 {
			add(stubGatewayRefine, stubGatewayTime{first: refined - whole, whole: refined - whole})
		}
	}
	if len(times.all) == 0 {
		return nil, stubAnswerTime{}, errors.New("no line holds a run that stored its words (whole_ms above 0)")
	}
	return times, stubSampleAnswerTime(sample, wholes), nil
}

// draw is the answer time of one call of its kind: one of its kind's times, or of every time where
// the sample holds none of its kind.
func (t *stubGatewayTimes) draw(call string) stubGatewayTime {
	from := t.byCall[call]
	if len(from) == 0 {
		from = t.all
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return from[t.draws.IntN(len(from))]
}

// The Chat Completions shapes the stand-in reads and writes, declared here because the load test
// does not import the provider.
type stubChatRequest struct {
	Model          string            `json:"model"`
	Stream         bool              `json:"stream"`
	Messages       []stubChatMessage `json:"messages"`
	Tools          []stubChatTool    `json:"tools"`
	ResponseFormat json.RawMessage   `json:"response_format"`
}

type stubChatMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type stubChatTool struct {
	Function struct {
		Name       string          `json:"name"`
		Parameters json.RawMessage `json:"parameters"`
	} `json:"function"`
}

type stubChatToolCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
}

type stubChatUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// stubChatFinal is going's Final object (finalSchema), its fields in the schema's order so the
// answer streams first, as a model held to the schema writes it.
type stubChatFinal struct {
	Answer string        `json:"answer"`
	Block  stubChatBlock `json:"block"`
}

type stubChatBlock struct {
	Kind  string `json:"kind"`
	Title string `json:"title"`
	Spec  string `json:"spec"`
}

// text is a message's content as one string: the string itself, or its text parts joined.
func (m stubChatMessage) text() string {
	var whole string
	if json.Unmarshal(m.Content, &whole) == nil {
		return whole
	}
	var parts []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(m.Content, &parts)
	var out strings.Builder
	for _, part := range parts {
		out.WriteString(part.Text)
	}
	return out.String()
}

// stubChat answers the calls that carry token: the answerer's by runs, or after latency where no
// sample was given, and Rewrite and Define's by gatewayTimes, or after gatewayLatency where no
// gateway sample was given.
type stubChat struct {
	token          string
	latency        time.Duration
	runs           stubChatRuns
	gatewayLatency time.Duration
	gatewayTimes   *stubGatewayTimes
	lg             *log.Logger
}

// stubChatTurn is what one call is answered with after its wait: tool calls, or the answer.
type stubChatTurn struct {
	wait      time.Duration
	content   string
	toolCalls []stubChatToolCall
	usage     stubChatUsage
}

func (s *stubChat) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, stubGatewayRoute):
		s.serveGateway(w, r)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, stubChatRoute):
		s.serveChat(w, r)
	default:
		stubChatRefuse(w, http.StatusNotFound, "the stand-in serves POST <base>"+stubChatRoute+" and POST <base>"+stubGatewayRoute)
	}
}

// carries reports whether r presents the stand-in's token: as its x-api-key, the header agentloop
// sends a key in on Anthropic Messages, else as its bearer.
func (s *stubChat) carries(r *http.Request) bool {
	key := r.Header.Get("X-Api-Key")
	if bearer, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); found && key == "" {
		key = bearer
	}
	return key != "" && subtle.ConstantTimeCompare([]byte(key), []byte(s.token)) == 1
}

// stubWait waits d, and reports false where r ends first.
func stubWait(r *http.Request, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-r.Context().Done():
		return false
	}
}

// serveChat answers a call of the answerer on the chat completions route.
func (s *stubChat) serveChat(w http.ResponseWriter, r *http.Request) {
	if !s.carries(r) {
		stubChatRefuse(w, http.StatusUnauthorized, "the call carries no bearer token the stand-in was given")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, stubChatRequestLimit+1))
	if err != nil || len(raw) > stubChatRequestLimit {
		stubChatRefuse(w, http.StatusBadRequest, "the request body could not be read whole")
		return
	}
	var req stubChatRequest
	if err := json.Unmarshal(raw, &req); err != nil || len(req.Messages) == 0 {
		stubChatRefuse(w, http.StatusBadRequest, "the request is no chat completions request with messages")
		return
	}
	turn := s.turn(req, raw)
	if !stubWait(r, turn.wait) {
		return
	}
	s.lg.Printf("%s %s: %d tool calls, %d tokens, after %s", r.Method, r.URL.Path, len(turn.toolCalls), turn.usage.TotalTokens, turn.wait)
	if req.Stream {
		stubChatStream(w, req.Model, turn)
		return
	}
	message := map[string]any{"role": "assistant", "content": turn.content}
	finish := "stop"
	if len(turn.toolCalls) > 0 {
		message["tool_calls"], finish = turn.toolCalls, "tool_calls"
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": "chatcmpl-stub", "object": "chat.completion", "created": time.Now().Unix(), "model": req.Model,
		"choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": finish}},
		"usage":   turn.usage,
	})
}

// The Messages shapes the stand-in reads and writes, and the reply objects of Rewrite and Define
// (reviewer's textSchema and defineSchema), their fields in the schemas' order, declared here
// because the load test does not import the provider.
type stubGatewayRequest struct {
	Model    string            `json:"model"`
	Stream   bool              `json:"stream"`
	Messages []stubChatMessage `json:"messages"`
}

type stubGatewayUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

type stubGatewayAsk struct {
	Body     string              `json:"body"`
	Options  []stubGatewayOption `json:"options"`
	Multiple bool                `json:"multiple"`
}

type stubGatewayOption struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

type stubGatewayIssue struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

type stubGatewayText struct {
	Body string `json:"body"`
}

type stubGatewayDefinitions struct {
	Definitions []stubGatewayDefinition `json:"definitions"`
}

type stubGatewayDefinition struct {
	Words   string   `json:"words"`
	Meaning string   `json:"meaning"`
	Links   []string `json:"links"`
}

// serveGateway answers a call of Rewrite or Define on the Messages route: whole, or streamed with
// the message's start at once, its first text at the drawn first time and the rest and its end at
// the drawn whole time, as Anthropic's API streams one. Its usage is the request's and the reply's
// runes over four, the pacer's own estimate.
func (s *stubChat) serveGateway(w http.ResponseWriter, r *http.Request) {
	if !s.carries(r) {
		stubGatewayRefuse(w, http.StatusUnauthorized, "authentication_error", "the call carries no key the stand-in was given")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, stubChatRequestLimit+1))
	if err != nil || len(raw) > stubChatRequestLimit {
		stubGatewayRefuse(w, http.StatusBadRequest, "invalid_request_error", "the request body could not be read whole")
		return
	}
	var req stubGatewayRequest
	if err := json.Unmarshal(raw, &req); err != nil || len(req.Messages) == 0 {
		stubGatewayRefuse(w, http.StatusBadRequest, "invalid_request_error", "the request is no Messages request with messages")
		return
	}
	call, reply, err := stubGatewayReply(req.Messages[0].text())
	if err != nil {
		stubGatewayRefuse(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	encoded, _ := json.Marshal(reply)
	text := string(encoded)
	at := stubGatewayTime{first: s.gatewayLatency, whole: s.gatewayLatency}
	if s.gatewayTimes != nil {
		at = s.gatewayTimes.draw(call)
	}
	usage := stubGatewayUsage{InputTokens: max(utf8.RuneCount(raw)/4, 1), OutputTokens: max(utf8.RuneCountInString(text)/4, 1)}
	logged := func() {
		s.lg.Printf("%s %s: a %s call, %d input and %d output tokens, its first text after %s and its end after %s",
			r.Method, r.URL.Path, call, usage.InputTokens, usage.OutputTokens, at.first, at.whole)
	}
	if req.Stream {
		stubGatewayStream(w, r, req.Model, text, usage, at, logged)
		return
	}
	if !stubWait(r, at.whole) {
		return
	}
	logged()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": "msg_stub", "type": "message", "role": "assistant", "model": req.Model,
		"content":     []any{map[string]any{"type": "text", "text": text}},
		"stop_reason": "end_turn", "stop_sequence": nil, "usage": usage,
	})
}

// stubGatewayReply is the reply to a call of Rewrite or Define whose user message is input
// (reviewer's Record.input), and the kind of call it is. A message that lists words to define is a
// Define's, answered with a definition of each, the stand-in's meaning and no link. Any other is a
// rewrite's, a refine's where it holds the writer session's answer, answered with the text it
// rewrites as it stands, in its kind's shape: an ask's or a decision block's question, options and
// choice, an issue's title and spec, any other kind's body. The words are copied as the message
// embeds them (each tag of the message escaped), which the server reads back (reviewer's
// unembedded); so the message's tags in the text cannot end a part early.
func stubGatewayReply(input string) (string, any, error) {
	if words, ok := stubBetween(input, "\n<words>\n", "</words>\n"); ok {
		reply := stubGatewayDefinitions{Definitions: []stubGatewayDefinition{}}
		for _, line := range strings.Split(strings.TrimSuffix(words, "\n"), "\n") {
			word := strings.TrimPrefix(line, "- ")
			reply.Definitions = append(reply.Definitions, stubGatewayDefinition{Words: word, Meaning: stubGatewayMeaning, Links: []string{}})
		}
		return stubGatewayDefine, reply, nil
	}
	call := stubGatewayRewrite
	if strings.Contains(input, "\n<writer_answer>\n") {
		call = stubGatewayRefine
	}
	refused := errors.New("the user message opens with no <text kind=...> part, the text a rewrite writes again")
	rest, ok := strings.CutPrefix(input, "<text kind=")
	if !ok {
		return "", nil, refused
	}
	quoted, err := strconv.QuotedPrefix(rest)
	if err != nil {
		return "", nil, refused
	}
	kind, _ := strconv.Unquote(quoted)
	header, body, ok := strings.Cut(rest[len(quoted):], ">\n")
	if !ok {
		return "", nil, refused
	}
	switch kind {
	case "ask", "decision_block":
		question, okQuestion := stubBetween(body, "<question>\n", "\n</question>\n")
		listed, okOptions := stubBetween(body, "<options>\n", "</options>\n")
		var options []stubGatewayOption
		if !okQuestion || !okOptions || json.Unmarshal([]byte(listed), &options) != nil {
			return "", nil, fmt.Errorf("the %s's text holds no question and options", kind)
		}
		return call, stubGatewayAsk{Body: question, Options: options, Multiple: strings.Contains(header, `choice="multiple"`)}, nil
	case "issue":
		title, okTitle := stubBetween(body, "<title>\n", "\n</title>\n")
		spec, okSpec := stubBetween(body, "<spec>\n", "\n</spec>\n")
		if !okTitle || !okSpec {
			return "", nil, errors.New("the issue's text holds no title and spec")
		}
		return call, stubGatewayIssue{Title: title, Body: spec}, nil
	default:
		text, _, ok := strings.Cut(body, "\n</text>\n")
		if !ok {
			return "", nil, fmt.Errorf("the %s's text is not closed", kind)
		}
		return call, stubGatewayText{Body: text}, nil
	}
}

// stubBetween is what s holds between the first open and the first close after it.
func stubBetween(s, open, close string) (string, bool) {
	_, after, ok := strings.Cut(s, open)
	if !ok {
		return "", false
	}
	inside, _, ok := strings.Cut(after, close)
	return inside, ok
}

// stubGatewayStream writes text as a streamed Messages reply: the message's start at once, a
// frame of its text at at.first, then at at.whole the rest of it and its end, with usage. logged
// runs before the end is written.
func stubGatewayStream(w http.ResponseWriter, r *http.Request, model, text string, usage stubGatewayUsage, at stubGatewayTime, logged func()) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	control := http.NewResponseController(w)
	event := func(name string, body map[string]any) {
		body["type"] = name
		data, _ := json.Marshal(body)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data)
	}
	delta := func(part string) {
		event("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "text_delta", "text": part}})
	}
	event("message_start", map[string]any{"message": map[string]any{
		"id": "msg_stub", "type": "message", "role": "assistant", "model": model, "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": stubGatewayUsage{InputTokens: usage.InputTokens},
	}})
	_ = control.Flush()
	if !stubWait(r, at.first) {
		return
	}
	runes := []rune(text)
	first := min(stubChatChunk, len(runes))
	event("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
	delta(string(runes[:first]))
	_ = control.Flush()
	if !stubWait(r, at.whole-at.first) {
		return
	}
	logged()
	for start := first; start < len(runes); start += stubChatChunk {
		delta(string(runes[start:min(start+stubChatChunk, len(runes))]))
	}
	event("content_block_stop", map[string]any{"index": 0})
	event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": usage})
	event("message_stop", map[string]any{})
	_ = control.Flush()
}

// stubGatewayRefuse answers a Messages call the stand-in will not serve with Anthropic's error
// object of kind.
func stubGatewayRefuse(w http.ResponseWriter, status int, kind, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]any{"type": kind, "message": message}})
}

// turn is the answer to req: the call's place in its run is how many replies the conversation
// already holds, and its run the sample's run its question draws.
func (s *stubChat) turn(req stubChatRequest, raw []byte) stubChatTurn {
	call := stubChatCall{took: s.latency}
	last := true
	if len(s.runs) > 0 {
		replies := 0
		for _, message := range req.Messages {
			if message.Role == "assistant" {
				replies++
			}
		}
		hash := fnv.New64a()
		_, _ = hash.Write([]byte(req.question()))
		run := s.runs[hash.Sum64()%uint64(len(s.runs))]
		n := min(replies, len(run)-1)
		call, last = run[n], n == len(run)-1
	}
	turn := stubChatTurn{wait: call.took}
	if !last && len(call.tools) > 0 && len(req.Tools) > 0 {
		turn.toolCalls = stubChatToolCalls(req, call.tools)
	} else {
		answer := stubChatAnswer
		if !last && call.askedAgain {
			answer = stubChatAskedAgain
		}
		turn.content = answer
		if len(req.ResponseFormat) > 0 && !bytes.Equal(bytes.TrimSpace(req.ResponseFormat), []byte("null")) {
			final, _ := json.Marshal(stubChatFinal{Answer: answer, Block: stubChatBlock{Kind: stubChatBlockNone}})
			turn.content = string(final)
		}
	}
	written := len(turn.content)
	for _, toolCall := range turn.toolCalls {
		written += len(toolCall.Function.Name) + len(toolCall.Function.Arguments)
	}
	completion := max(written/4, 1)
	if s.runs == nil {
		prompt := utf8.RuneCount(raw) / 4
		turn.usage = stubChatUsage{PromptTokens: prompt, CompletionTokens: completion, TotalTokens: prompt + completion}
		return turn
	}
	completion = min(completion, call.spent)
	turn.usage = stubChatUsage{PromptTokens: call.spent - completion, CompletionTokens: completion, TotalTokens: call.spent}
	return turn
}

// question is the words the conversation asks: the first line of its first user message, which
// the answerer writes "question: <words>" (answerRun.ask), with that prefix cut.
func (req stubChatRequest) question() string {
	for _, message := range req.Messages {
		if message.Role == "user" {
			first, _, _ := strings.Cut(message.text(), "\n")
			return strings.TrimPrefix(first, "question: ")
		}
	}
	return ""
}

// stubChatToolCalls are the calls of tools, each the tool of that name the request offers, or its
// first tool, the search, where it offers none of that name, with the arguments its schema
// requires: a string the question's first eight words, an enum its first value, a number its
// minimum or 1.
func stubChatToolCalls(req stubChatRequest, names []string) []stubChatToolCall {
	words := strings.Fields(req.question())
	question := strings.Join(words[:min(len(words), 8)], " ")
	calls := make([]stubChatToolCall, 0, len(names))
	for i, name := range names {
		tool := req.Tools[0]
		for _, offered := range req.Tools {
			if offered.Function.Name == name {
				tool = offered
			}
		}
		var schema struct {
			Required   []string `json:"required"`
			Properties map[string]struct {
				Type    string `json:"type"`
				Enum    []any  `json:"enum"`
				Minimum *int   `json:"minimum"`
			} `json:"properties"`
		}
		_ = json.Unmarshal(tool.Function.Parameters, &schema)
		arguments := map[string]any{}
		for _, field := range schema.Required {
			property := schema.Properties[field]
			switch {
			case len(property.Enum) > 0:
				arguments[field] = property.Enum[0]
			case property.Type == "integer" || property.Type == "number":
				arguments[field] = 1
				if property.Minimum != nil {
					arguments[field] = *property.Minimum
				}
			default:
				arguments[field] = question
			}
		}
		encoded, _ := json.Marshal(arguments)
		call := stubChatToolCall{Index: i, ID: fmt.Sprintf("call_stub_%d", i), Type: "function"}
		call.Function.Name, call.Function.Arguments = tool.Function.Name, string(encoded)
		calls = append(calls, call)
	}
	return calls
}

// stubChatStream writes turn as a streamed completion: the role, the content in frames, each tool
// call whole, the finish, the usage in a frame of its own, then [DONE].
func stubChatStream(w http.ResponseWriter, model string, turn stubChatTurn) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	control := http.NewResponseController(w)
	frame := func(choices []any, usage *stubChatUsage) {
		body := map[string]any{"id": "chatcmpl-stub", "object": "chat.completion.chunk", "created": time.Now().Unix(), "model": model, "choices": choices}
		if usage != nil {
			body["usage"] = usage
		}
		data, _ := json.Marshal(body)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
		_ = control.Flush()
	}
	delta := func(d map[string]any, finish any) []any {
		return []any{map[string]any{"index": 0, "delta": d, "finish_reason": finish}}
	}
	frame(delta(map[string]any{"role": "assistant"}, nil), nil)
	runes := []rune(turn.content)
	for start := 0; start < len(runes); start += stubChatChunk {
		frame(delta(map[string]any{"content": string(runes[start:min(start+stubChatChunk, len(runes))])}, nil), nil)
	}
	finish := "stop"
	if len(turn.toolCalls) > 0 {
		frame(delta(map[string]any{"tool_calls": turn.toolCalls}, nil), nil)
		finish = "tool_calls"
	}
	frame(delta(map[string]any{}, finish), nil)
	frame([]any{}, &turn.usage)
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	_ = control.Flush()
}

// stubChatRefuse answers a call the stand-in will not serve with the service's error object.
func stubChatRefuse(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": message, "type": "invalid_request_error"}})
}

// stubChatOptions is what `loadgen stub-chat` was given.
type stubChatOptions struct {
	listen, certOut, token string
	hosts                  []string
	latency                time.Duration
	runs                   stubChatRuns
	answerTime             stubAnswerTime
	gatewayLatency         time.Duration
	gatewayTimes           *stubGatewayTimes
	gatewayAnswerTime      stubAnswerTime
	describe               bool
	lg                     *log.Logger
}

// stubChatDescription is what -describe prints: each route's answer time, under the key
// stand-ins.json names its stand-in by.
type stubChatDescription struct {
	Chat         stubAnswerTime `json:"chat"`
	ModelGateway stubAnswerTime `json:"model_gateway"`
}

func (o stubChatOptions) description() stubChatDescription {
	return stubChatDescription{Chat: o.answerTime, ModelGateway: o.gatewayAnswerTime}
}

// stubChatArgs is what `loadgen stub-chat` was given, its samples and its token read, before the
// port is taken. It is a function of its own so a test reads what a command line resolves to.
func stubChatArgs(args []string) (stubChatOptions, error) {
	fs := newCommandFlagSet("stub-chat", "", "")
	listen := fs.String("listen", "127.0.0.1:8444", "address to serve https on")
	var token string
	var tokenGiven removedFlag
	tokenFile := fs.String("token-file", "", "file holding the token every call must carry, as its bearer or its x-api-key: the one DISPATCH_CHAT_TOKEN_FILE and DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE hold (required, but with -describe)")
	tokenGiven.register(fs, "token", "-token-file")
	certOut := fs.String("cert-out", "", "where the certificate is written as PEM, which Dispatch trusts (default $LOADTEST_ROOT/stub-chat.pem)")
	var hosts stubEmbedHosts
	fs.Var(&hosts, "host", "a name or IP the certificate covers; repeatable (default localhost, 127.0.0.1, ::1)")
	sampleFile := fs.String("sample", "", "a sample of production's answerer runs on one day, which each call's answer time, tokens and reads come from: JSON {day, source, lines}, each line the textPayload of the answerer's \"going: the short answer's steps\" line")
	latency := fs.Duration("latency", stubChatLatencyDefault, "the fallback: how long each call waits where no -sample is given, answering at once; the default is chosen, a short model call")
	gatewaySampleFile := fs.String("gateway-sample", "", "a sample of production's runs of Rewrite and Define on one day, which each Messages call's answer time is drawn from: JSON {day, source, lines}, each line the textPayload of Dispatch's \"dispatch: model aid run\" line of aid rewrite or define")
	gatewayLatency := fs.Duration("gateway-latency", stubGatewayLatencyDefault, "the fallback: how long each Messages call waits where no -gateway-sample is given; the default is chosen, about one reply of a few hundred words from a model that does not think first")
	describe := fs.Bool("describe", false, "print each route's answer time, under the key stand-ins.json names it by, and exit")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen stub-chat -token-file <path> [-listen <addr>] [-cert-out <pem>] [-host <name or ip>]... [-sample <file> | -latency <duration>] [-gateway-sample <file> | -gateway-latency <duration>] [-describe]")
		_, _ = fmt.Fprintln(fs.Output(), "Serves over https, with a certificate it generates, the chat completions route Dispatch's answerer")
		_, _ = fmt.Fprintln(fs.Output(), "calls, each call after the time and with the reads of a run of -sample, or answered at once after")
		_, _ = fmt.Fprintln(fs.Output(), "-latency with none, and the Messages route Rewrite and Define call, each call after a time drawn from")
		_, _ = fmt.Fprintln(fs.Output(), "-gateway-sample, or after -gateway-latency with none: point DISPATCH_ANSWERER=endpoint's")
		_, _ = fmt.Fprintln(fs.Output(), "DISPATCH_CHAT_ENDPOINT and DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT at it, their token and key files at")
		_, _ = fmt.Fprintln(fs.Output(), "-token-file's, and their trusted roots at -cert-out.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return stubChatOptions{}, err
	}
	if err := readCredentials(credentialFile{"-token", "-token-file", *tokenFile, &token}); err != nil {
		return stubChatOptions{}, err
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	switch {
	case fs.NArg() > 0:
		return stubChatOptions{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case token == "" && !*describe:
		return stubChatOptions{}, errors.New("-token-file is required: the token Dispatch's DISPATCH_CHAT_TOKEN_FILE and DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE hold")
	case *listen == "":
		return stubChatOptions{}, errors.New("-listen is required")
	case *latency < 0:
		return stubChatOptions{}, fmt.Errorf("-latency must be 0 or more, not %s", *latency)
	case *sampleFile != "" && set["latency"]:
		return stubChatOptions{}, errors.New("-latency is the fallback for a stand-in given no -sample, and both were given")
	case *gatewayLatency < 0:
		return stubChatOptions{}, fmt.Errorf("-gateway-latency must be 0 or more, not %s", *gatewayLatency)
	case *gatewaySampleFile != "" && set["gateway-latency"]:
		return stubChatOptions{}, errors.New("-gateway-latency is the fallback for a stand-in given no -gateway-sample, and both were given")
	}
	if *certOut == "" {
		*certOut = filepath.Join(loadtestRoot(), "stub-chat.pem")
	}
	opts := stubChatOptions{listen: *listen, certOut: *certOut, token: token, hosts: hosts, latency: *latency, gatewayLatency: *gatewayLatency, describe: *describe}
	if *sampleFile == "" {
		opts.answerTime = stubFallbackAnswerTime(*latency, "no sample of production's answerer runs was given (-sample), so each model call answers at once, with no read, after the stated -latency")
	} else {
		sample, err := readStubSample(*sampleFile)
		if err != nil {
			return stubChatOptions{}, fmt.Errorf("-sample: %w", err)
		}
		if opts.runs, opts.answerTime, err = stubChatSample(sample); err != nil {
			return stubChatOptions{}, fmt.Errorf("-sample %s: %w", *sampleFile, err)
		}
	}
	if *gatewaySampleFile == "" {
		opts.gatewayAnswerTime = stubFallbackAnswerTime(*gatewayLatency, "no sample of production's runs of Rewrite and Define was given (-gateway-sample), so each Messages call answers after the stated -gateway-latency")
		return opts, nil
	}
	sample, err := readStubSample(*gatewaySampleFile)
	if err != nil {
		return stubChatOptions{}, fmt.Errorf("-gateway-sample: %w", err)
	}
	if opts.gatewayTimes, opts.gatewayAnswerTime, err = stubGatewaySample(sample); err != nil {
		return stubChatOptions{}, fmt.Errorf("-gateway-sample %s: %w", *gatewaySampleFile, err)
	}
	return opts, nil
}

// stubChatServer is the stand-in's https server and its listener.
type stubChatServer struct {
	server *http.Server
	ln     net.Listener
}

// newStubChatServer generates the certificate, writes it to opts.certOut and takes the port.
func newStubChatServer(opts stubChatOptions) (*stubChatServer, error) {
	hosts := opts.hosts
	if len(hosts) == 0 {
		hosts = stubChatDefaultHosts
	}
	certificate, certPEM, err := stubEmbedCertificate(hosts, time.Now())
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(opts.certOut), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(opts.certOut, certPEM, 0o644); err != nil {
		return nil, fmt.Errorf("write %s: %w", opts.certOut, err)
	}
	ln, err := net.Listen("tcp", opts.listen)
	if err != nil {
		return nil, err
	}
	return &stubChatServer{ln: ln, server: &http.Server{
		Handler: &stubChat{token: opts.token, latency: opts.latency, runs: opts.runs, gatewayLatency: opts.gatewayLatency, gatewayTimes: opts.gatewayTimes,
			lg: opts.lg},
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 10 * time.Second,
	}}, nil
}

func runStubChat(args []string) error {
	opts, err := stubChatArgs(args)
	if err != nil {
		return err
	}
	if opts.describe {
		return json.NewEncoder(os.Stdout).Encode(opts.description())
	}
	opts.lg = newLogger("stub-chat")
	stub, err := newStubChatServer(opts)
	if err != nil {
		return err
	}
	opts.lg.Printf("serving https://%s<base>%s, %s; certificate %s; chat %s; Messages %s", stub.ln.Addr(), stubChatRoute, stubGatewayRoute, opts.certOut,
		opts.answerTime.says(), opts.gatewayAnswerTime.says())
	if err := stub.server.ServeTLS(stub.ln, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
