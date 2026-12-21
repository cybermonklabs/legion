package main

// loadgen stub-chat: the Anthropic Messages service Dispatch's two model groups call, stood in for
// a copy of production: the command bar's (DISPATCH_COMMAND_BAR_MODEL_*), whose card answers each
// question of the going routes (internal/dispatch/api/going_routes.go), and Rewrite and Define's
// (DISPATCH_REWRITE_DEFINE_MODEL_*), both read by cmd/dispatch/writing_settings.go. Production's
// groups call the operator's model gateway, which the copy may not call; with the stand-in, each
// question runs the card's whole run, its model calls and its pacing, rather than ending at once on
// a refused call, and each Rewrite and Define its model call.
//
// The stand-in answers what the server's own client sends (agentloop's Anthropic Messages
// provider, which packages going and reviewer drive): it serves POST <base>/v1/messages over https
// with a certificate it generates, refuses a call whose x-api-key is not its own token, and answers in
// the Messages shape, whole or streamed as the call asks. Both groups send the same route, so the
// command bar's group names the base stubChatBase on the stand-in and Rewrite and Define's names
// none, which is how the stand-in tells their calls apart and counts them apart.
//
// The card's call is answered with going's Final object where it carries a schema
// (output_config.format), and with its answer alone as prose where it does not. Every answer says
// the same sentence and draws no block, which the card's check passes (going/answer_check.go): it
// says nothing Dispatch holds or lacks, writes no number and no block word, and names no chart.
// Each answer reports its token counts, which the card settles the pacer's charge to.
//
// The card's answer times come from a sample of production's runs on one named day (-sample): the
// line the answerer logs as a run ends, "going: the short answer's steps" (going/answer_steps.go),
// which gives each model call its start, its end and the tokens it spent. A question draws one of
// the sample's runs by its text, so every call of one run answers from the same sampled run: call n
// waits that run's model call n and spends its tokens; a call after which production's run asked
// the model again answers what the card's check refuses, so the copy's run asks again too; every
// other call answers. The card is offered no tool, so a sampled run of a build whose answerer
// offered reads makes none in the copy: the call before such a read answers. The answer streams
// whole at the call's end: the steps line holds no call's time to its first byte. With no sample,
// each call answers after -latency, the fallback, and the stand-in says so.
//
// A Define's call is answered with a meaning of each word its user message lists; a Rewrite's, its
// refine's too, with the text it rewrites as it stands, which keeps every rule of what a rewrite
// keeps (reviewer.Preserve), so the server writes it as it writes any rewrite. Each call's answer
// time is drawn, with a fixed seed, from a sample of production's runs on one named day
// (-gateway-sample): the line each run of Rewrite or Define logs as it ends, "dispatch: model aid
// run" (internal/dispatch/modelrun), by the call's kind. A Rewrite's first call and a Define take a
// run's first_text_ms and whole_ms of their own aid, and a streamed call sends its first text at
// the one and ends at the other. A refine takes refined_ms less whole_ms: refined_ms counts past
// the first rewrite's write and the writer session's answer, so the refine's own call took that
// time at most. A run's times count from its start to the write of its words, so they hold
// Dispatch's own reads and writes beside the model call, and the copy's calls take no less than
// production's. A failed run stored no words and holds no time. With no sample each call answers
// after -gateway-latency, the fallback, and the stand-in says so.

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// stubChatBase is the base the command bar's group names on the stand-in
	// (DISPATCH_COMMAND_BAR_MODEL_ENDPOINT); stubChatRoute is where its calls arrive, and
	// stubGatewayRoute where Rewrite and Define's arrive, their endpoint the stand-in's root.
	// Each is the route agentloop's Anthropic Messages provider appends to a group's endpoint.
	stubChatBase     = "/command-bar"
	stubChatRoute    = stubChatBase + stubGatewayRoute
	stubGatewayRoute = "/v1/messages"
	// stubChatStepsMessage is the answerer's line of a run's steps (answerSteps.log), and
	// stubChatModelStep the name it gives a model call; every other step is the run's own search,
	// a wait of its pacer, or a read an answerer that offered tools made (going/answer_steps.go's
	// step names).
	stubChatStepsMessage = "going: the short answer's steps"
	stubChatModelStep    = "model"
	// stubChatAnswer is every answer's text.
	stubChatAnswer = "The load test's stand-in model answered this question in place of production's model."
	// stubChatAskedAgain is the answer of a call after which production's run asked the model
	// again: it says Dispatch lacks what a block between issues decides, which the card's check
	// refuses on any call (going's uncoveredDenial, noLinkRead), so the run asks again as
	// production's did.
	stubChatAskedAgain = "Dispatch holds no blocked issues."
	// stubChatBlockNone is the block kind of an answer that draws none (going.BlockNone).
	stubChatBlockNone = "none"
	// stubChatRequestLimit bounds a request body: a call carries the card's rules and the question
	// with its items, or a text to rewrite, well under it.
	stubChatRequestLimit = 16 << 20
	// stubChatChunk is how many runes one frame of a streamed answer carries.
	stubChatChunk = 64
	// stubChatLatencyDefault is the fallback answer time of a call, for a stand-in given no
	// sample. It is chosen: one second, a short model call.
	stubChatLatencyDefault = time.Second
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

// stubChatCall is one model call of a sampled run: how long it took, the tokens it spent, and
// whether the run asked the model again after its answer.
type stubChatCall struct {
	took       time.Duration
	spent      int
	askedAgain bool
}

// stubChatRuns are a sample's runs, each its model calls that left a reply, in order.
type stubChatRuns [][]stubChatCall

// stubChatSteps reads one run's steps as the answerer logs them: steps parted by "; ", each its
// name and its start and end in milliseconds ("model 0-2100 drew 5400 spent 5100", "search
// 2100-2160"), a model call that left no reply marked "no reply", and the call that asks again
// after the check refused a reply marked "asked again". It keeps the model calls that spent
// tokens, and marks the call whose answer the run asked again after. A model call that left no
// reply adds its time to the next call that left one, as production's run waited it before that
// reply.
func stubChatSteps(steps string) ([]stubChatCall, error) {
	var calls []stubChatCall
	var unanswered time.Duration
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
			continue
		}
		if strings.Contains(step, " asked again") && len(calls) > 0 {
			calls[len(calls)-1].askedAgain = true
		}
		took := time.Duration(end-start) * time.Millisecond
		if strings.HasSuffix(step, " no reply") {
			unanswered += took
			continue
		}
		for i := 2; i+1 < len(fields); i++ {
			if fields[i] != "spent" {
				continue
			}
			spent, err := strconv.Atoi(fields[i+1])
			if err != nil || spent < 0 {
				return nil, fmt.Errorf("step %q spent no whole number of tokens", step)
			}
			calls = append(calls, stubChatCall{took: unanswered + took, spent: spent})
			unanswered = 0
		}
	}
	return calls, nil
}

// stubChatSample reads the answerer's runs from sample: every line must be the answerer's line
// of a run's steps, as its text handler wrote it, of the sample's day. A run whose model calls
// left no reply adds no run; the sample must hold one call with a reply at least.
func stubChatSample(sample stubSample) (stubChatRuns, standIn, error) {
	var runs stubChatRuns
	var took []time.Duration
	for i, raw := range sample.Lines {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, standIn{}, fmt.Errorf("line %d is no text line of the answerer's log: %w", i+1, err)
		}
		fields, err := parseLineFields(text)
		if err != nil {
			return nil, standIn{}, fmt.Errorf("line %d: %w", i+1, err)
		}
		values := map[string]string{}
		for _, field := range fields {
			values[field.Key] = field.Value
		}
		if values["msg"] != stubChatStepsMessage {
			return nil, standIn{}, fmt.Errorf("line %d says %q, which is not the answerer's line of a run's steps", i+1, values["msg"])
		}
		at, _ := time.Parse(time.RFC3339Nano, values["time"])
		if err := sample.onDay(i, at); err != nil {
			return nil, standIn{}, err
		}
		calls, err := stubChatSteps(values["steps"])
		if err != nil {
			return nil, standIn{}, fmt.Errorf("line %d: %w", i+1, err)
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
		return nil, standIn{}, errors.New("no line holds a model call that left a reply")
	}
	answerTime, err := standInSampled(sample, took)
	return runs, answerTime, err
}

// stubMessagesTime is one call's answer time: when its first text is sent and when it ends.
type stubMessagesTime struct {
	first, whole time.Duration
}

// stubGatewaySample reads the answer times of Rewrite and Define from sample: every line must be
// the line a run of either logs as it ends, as the server's text handler wrote it, of the sample's
// day, with whole milliseconds, its first text no later than its whole answer and a refine after
// it. A run that stored no words (whole_ms 0) holds no answer time; the sample must hold one run
// that did at least.
func stubGatewaySample(sample stubSample) (*stubDraws[stubMessagesTime], standIn, error) {
	times := newStubDraws[stubMessagesTime]()
	var wholes []time.Duration
	add := func(call string, at stubMessagesTime) {
		times.add(call, at)
		wholes = append(wholes, at.whole)
	}
	for i, raw := range sample.Lines {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, standIn{}, fmt.Errorf("line %d is no text line of Dispatch's log: %w", i+1, err)
		}
		fields, err := parseLineFields(text)
		if err != nil {
			return nil, standIn{}, fmt.Errorf("line %d: %w", i+1, err)
		}
		values := map[string]string{}
		for _, field := range fields {
			values[field.Key] = field.Value
		}
		if values["msg"] != stubGatewayRunMessage {
			return nil, standIn{}, fmt.Errorf("line %d says %q, which is not the line a run of Rewrite or Define logs as it ends", i+1, values["msg"])
		}
		at, _ := time.Parse(time.RFC3339Nano, values["time"])
		if err := sample.onDay(i, at); err != nil {
			return nil, standIn{}, err
		}
		aid := values["aid"]
		if aid != stubGatewayRewrite && aid != stubGatewayDefine {
			return nil, standIn{}, fmt.Errorf("line %d is a run of aid %q, which calls no model through the gateway: the stand-in serves the runs of aid rewrite and define", i+1, aid)
		}
		took := map[string]time.Duration{}
		for _, key := range []string{"first_text_ms", "whole_ms", "refined_ms"} {
			ms, err := strconv.ParseInt(values[key], 10, 64)
			if err != nil || ms < 0 {
				return nil, standIn{}, fmt.Errorf("line %d: %s=%q is no whole number of milliseconds", i+1, key, values[key])
			}
			took[key] = time.Duration(ms) * time.Millisecond
		}
		first, whole, refined := took["first_text_ms"], took["whole_ms"], took["refined_ms"]
		switch {
		case whole == 0:
			continue
		case first > whole:
			return nil, standIn{}, fmt.Errorf("line %d: its first text (first_text_ms) comes after its whole answer (whole_ms)", i+1)
		case refined > 0 && refined <= whole:
			return nil, standIn{}, fmt.Errorf("line %d: its refine (refined_ms) is not stored after its whole answer (whole_ms)", i+1)
		}
		add(aid, stubMessagesTime{first: first, whole: whole})
		if refined > 0 {
			add(stubGatewayRefine, stubMessagesTime{first: refined - whole, whole: refined - whole})
		}
	}
	if len(times.all) == 0 {
		return nil, standIn{}, errors.New("no line holds a run that stored its words (whole_ms above 0)")
	}
	answerTime, err := standInSampled(sample, wholes)
	return times, answerTime, err
}

// The Messages shapes the stand-in reads and writes, and the reply objects of the card (going's
// finalSchema) and of Rewrite and Define (reviewer's textSchema and defineSchema), their fields in
// the schemas' order, declared here because the load test does not import the provider.
type stubMessagesRequest struct {
	Model        string            `json:"model"`
	Stream       bool              `json:"stream"`
	Messages     []stubChatMessage `json:"messages"`
	OutputConfig struct {
		Format json.RawMessage `json:"format"`
	} `json:"output_config"`
}

type stubChatMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type stubMessagesUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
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

// stubChat answers the calls that carry token: the card's by runs, or after latency where no
// sample was given, and Rewrite and Define's by gatewayTimes, or after gatewayLatency where no
// gateway sample was given.
type stubChat struct {
	token          string
	latency        time.Duration
	runs           stubChatRuns
	gatewayLatency time.Duration
	gatewayTimes   *stubDraws[stubMessagesTime]
	lg             *log.Logger
}

// stubChatTurn is what one call of the card is answered with after its wait.
type stubChatTurn struct {
	wait  time.Duration
	text  string
	usage stubMessagesUsage
}

func (s *stubChat) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == stubChatRoute:
		s.serveChat(w, r)
	case r.Method == http.MethodPost && r.URL.Path == stubGatewayRoute:
		s.serveGateway(w, r)
	default:
		stubMessagesRefuse(w, http.StatusNotFound, "not_found_error", "the stand-in serves POST "+stubChatRoute+" and POST "+stubGatewayRoute)
	}
}

// read is the Messages request r carries, or false where the stand-in refused it: a call without
// the stand-in's token as its x-api-key, the header agentloop sends a key in on Anthropic
// Messages, a body it could not read whole, or one that is no Messages request.
func (s *stubChat) read(w http.ResponseWriter, r *http.Request) (stubMessagesRequest, []byte, bool) {
	key := r.Header.Get("X-Api-Key")
	if key == "" || subtle.ConstantTimeCompare([]byte(key), []byte(s.token)) != 1 {
		stubMessagesRefuse(w, http.StatusUnauthorized, "authentication_error", "the call carries no key the stand-in was given")
		return stubMessagesRequest{}, nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, stubChatRequestLimit+1))
	if err != nil || len(raw) > stubChatRequestLimit {
		stubMessagesRefuse(w, http.StatusBadRequest, "invalid_request_error", "the request body could not be read whole")
		return stubMessagesRequest{}, nil, false
	}
	var req stubMessagesRequest
	if err := json.Unmarshal(raw, &req); err != nil || len(req.Messages) == 0 {
		stubMessagesRefuse(w, http.StatusBadRequest, "invalid_request_error", "the request is no Messages request with messages")
		return stubMessagesRequest{}, nil, false
	}
	return req, raw, true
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

// serveChat answers a call of the command bar's card with its turn, all of its text at the end of
// the turn's wait.
func (s *stubChat) serveChat(w http.ResponseWriter, r *http.Request) {
	req, raw, ok := s.read(w, r)
	if !ok {
		return
	}
	turn := s.turn(req, raw)
	stubMessagesAnswer(w, r, req, turn.text, turn.usage, stubMessagesTime{first: turn.wait, whole: turn.wait}, func() {
		s.lg.Printf("%s %s: %d input and %d output tokens, after %s", r.Method, r.URL.Path, turn.usage.InputTokens, turn.usage.OutputTokens, turn.wait)
	})
}

// serveGateway answers a call of Rewrite or Define, its first text at the drawn first time and the
// rest and its end at the drawn whole time. Its usage is the request's and the reply's runes over
// four, the pacer's own estimate.
func (s *stubChat) serveGateway(w http.ResponseWriter, r *http.Request) {
	req, raw, ok := s.read(w, r)
	if !ok {
		return
	}
	call, reply, err := stubGatewayReply(req.Messages[0].text())
	if err != nil {
		stubMessagesRefuse(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	encoded, _ := json.Marshal(reply)
	text := string(encoded)
	at := stubMessagesTime{first: s.gatewayLatency, whole: s.gatewayLatency}
	if s.gatewayTimes != nil {
		at = s.gatewayTimes.draw(call)
	}
	usage := stubMessagesUsage{InputTokens: max(utf8.RuneCount(raw)/4, 1), OutputTokens: max(utf8.RuneCountInString(text)/4, 1)}
	stubMessagesAnswer(w, r, req, text, usage, at, func() {
		s.lg.Printf("%s %s: a %s call, %d input and %d output tokens, its first text after %s and its end after %s",
			r.Method, r.URL.Path, call, usage.InputTokens, usage.OutputTokens, at.first, at.whole)
	})
}

// stubMessagesAnswer answers a Messages call with text and usage: streamed where req asks
// (stubMessagesStream), else whole at at.whole. logged runs before the answer's end is written.
func stubMessagesAnswer(w http.ResponseWriter, r *http.Request, req stubMessagesRequest, text string, usage stubMessagesUsage, at stubMessagesTime, logged func()) {
	if req.Stream {
		stubMessagesStream(w, r, req.Model, text, usage, at, logged)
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

// stubMessagesStream writes text as a streamed Messages reply, as Anthropic's API streams one: the
// message's start at once, a frame of its text at at.first, then at at.whole the rest of it and its
// end, with usage. logged runs before the end is written.
func stubMessagesStream(w http.ResponseWriter, r *http.Request, model, text string, usage stubMessagesUsage, at stubMessagesTime, logged func()) {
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
		"stop_reason": nil, "stop_sequence": nil, "usage": stubMessagesUsage{InputTokens: usage.InputTokens},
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

// stubMessagesRefuse answers a Messages call the stand-in will not serve with Anthropic's error
// object of kind.
func stubMessagesRefuse(w http.ResponseWriter, status int, kind, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]any{"type": kind, "message": message}})
}

// turn is the answer to req: the call's place in its run is how many replies the conversation
// already holds, and its run the sample's run its question draws.
func (s *stubChat) turn(req stubMessagesRequest, raw []byte) stubChatTurn {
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
	answer := stubChatAnswer
	if !last && call.askedAgain {
		answer = stubChatAskedAgain
	}
	turn := stubChatTurn{wait: call.took, text: answer}
	if format := bytes.TrimSpace(req.OutputConfig.Format); len(format) > 0 && !bytes.Equal(format, []byte("null")) {
		final, _ := json.Marshal(stubChatFinal{Answer: answer, Block: stubChatBlock{Kind: stubChatBlockNone}})
		turn.text = string(final)
	}
	output := max(utf8.RuneCountInString(turn.text)/4, 1)
	if s.runs == nil {
		turn.usage = stubMessagesUsage{InputTokens: utf8.RuneCount(raw) / 4, OutputTokens: output}
		return turn
	}
	output = min(output, call.spent)
	turn.usage = stubMessagesUsage{InputTokens: call.spent - output, OutputTokens: output}
	return turn
}

// question is the words the conversation asks: the first line of its first user message, which
// the card writes "question: <words>" (answerRun.ask), with that prefix cut.
func (req stubMessagesRequest) question() string {
	for _, message := range req.Messages {
		if message.Role == "user" {
			first, _, _ := strings.Cut(message.text(), "\n")
			return strings.TrimPrefix(first, "question: ")
		}
	}
	return ""
}

// stubChatOptions is what `loadgen stub-chat` was given.
type stubChatOptions struct {
	listen, certOut, token string
	hosts                  []string
	latency                time.Duration
	runs                   stubChatRuns
	answerTime             standIn
	gatewayLatency         time.Duration
	gatewayTimes           *stubDraws[stubMessagesTime]
	gatewayAnswerTime      standIn
	describe               bool
	lg                     *log.Logger
}

// stubChatDescription is what -describe prints: each route's answer time, under the key
// stand-ins.json names its stand-in by.
type stubChatDescription struct {
	Chat         standIn `json:"chat"`
	ModelGateway standIn `json:"model_gateway"`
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
	tokenFile := fs.String("token-file", "", "file holding the key every call must carry as its x-api-key: the one DISPATCH_COMMAND_BAR_MODEL_KEY_FILE and DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE hold (required, but with -describe)")
	tokenGiven.register(fs, "token", "-token-file")
	certOut := fs.String("cert-out", "", "where the certificate is written as PEM, which Dispatch trusts (default $LOADTEST_ROOT/stub-chat.pem)")
	var hosts standInHosts
	fs.Var(&hosts, "host", "a name or IP the certificate covers; repeatable (default localhost, 127.0.0.1, ::1)")
	answer := addStandInAnswerFlags(fs, "", "each line the textPayload of the answerer's \"going: the short answer's steps\" line, whose model calls also give each call's tokens",
		stubChatLatencyDefault, "the default is chosen, a short model call")
	gateway := addStandInAnswerFlags(fs, "gateway-", "each line the textPayload of Dispatch's \"dispatch: model aid run\" line of aid rewrite or define",
		stubGatewayLatencyDefault, "the default is chosen, about one reply of a few hundred words from a model that does not think first")
	describe := fs.Bool("describe", false, "print each route's answer time, under the key stand-ins.json names it by, and exit")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen stub-chat -token-file <path> [-listen <addr>] [-cert-out <pem>] [-host <name or ip>]... [-sample <file> | [-no-record <why>] [-latency <duration>]] [-gateway-sample <file> | [-gateway-no-record <why>] [-gateway-latency <duration>]] [-describe]")
		_, _ = fmt.Fprintln(fs.Output(), "Serves over https, with a certificate it generates, the Anthropic Messages calls of Dispatch's two")
		_, _ = fmt.Fprintln(fs.Output(), "model groups: the command bar's card's at "+stubChatRoute+", each call after the time of a run of")
		_, _ = fmt.Fprintln(fs.Output(), "-sample, or after -latency with none, and Rewrite and Define's at "+stubGatewayRoute+", each call after a")
		_, _ = fmt.Fprintln(fs.Output(), "time drawn from -gateway-sample, or after -gateway-latency with none: point")
		_, _ = fmt.Fprintln(fs.Output(), "DISPATCH_COMMAND_BAR_MODEL_ENDPOINT at https://<host>:<port>"+stubChatBase+" and")
		_, _ = fmt.Fprintln(fs.Output(), "DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT at https://<host>:<port>, both groups' key files at")
		_, _ = fmt.Fprintln(fs.Output(), "-token-file's, and their trusted roots at -cert-out.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return stubChatOptions{}, err
	}
	if err := readCredentials(credentialFile{"-token", "-token-file", *tokenFile, &token}); err != nil {
		return stubChatOptions{}, err
	}
	switch {
	case fs.NArg() > 0:
		return stubChatOptions{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case token == "" && !*describe:
		return stubChatOptions{}, errors.New("-token-file is required: the key Dispatch's DISPATCH_COMMAND_BAR_MODEL_KEY_FILE and DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE hold")
	case *listen == "":
		return stubChatOptions{}, errors.New("-listen is required")
	}
	if *certOut == "" {
		*certOut = filepath.Join(loadtestRoot(), "stub-chat.pem")
	}
	opts := stubChatOptions{listen: *listen, certOut: *certOut, token: token, hosts: hosts, latency: *answer.latency, gatewayLatency: *gateway.latency, describe: *describe}
	var err error
	opts.answerTime, err = answer.resolve(fs, "no sample of production's answerer runs was given (-sample), so each model call of the command bar's card answers after the stated -latency",
		func(sample stubSample) (standIn, error) {
			var in standIn
			var err error
			opts.runs, in, err = stubChatSample(sample)
			return in, err
		})
	if err != nil {
		return stubChatOptions{}, err
	}
	opts.gatewayAnswerTime, err = gateway.resolve(fs, "no sample of production's runs of Rewrite and Define was given (-gateway-sample), so each Messages call answers after the stated -gateway-latency",
		func(sample stubSample) (standIn, error) {
			var in standIn
			var err error
			opts.gatewayTimes, in, err = stubGatewaySample(sample)
			return in, err
		})
	if err != nil {
		return stubChatOptions{}, err
	}
	return opts, nil
}

// The keys stand-ins.json names stub-chat's two stand-ins by: the command bar's model, and the
// model gateway Rewrite and Define call.
const (
	stubChatKey    = "chat"
	stubGatewayKey = "model_gateway"
)

// stubChatKeyOf is the stand-in a request of stub-chat's is served by.
func stubChatKeyOf(r *http.Request) string {
	if r.URL.Path == stubGatewayRoute {
		return stubGatewayKey
	}
	return stubChatKey
}

// stubChatServer is the stand-in's https server and its listener.
type stubChatServer struct {
	server *http.Server
	ln     net.Listener
}

// newStubChatServer takes the port and then writes the certificate to opts.certOut
// (listenStandInTLS), so a certificate on disk means a stand-in that serves.
func newStubChatServer(opts stubChatOptions) (*stubChatServer, error) {
	ln, config, _, err := listenStandInTLS(opts.listen, opts.hosts, opts.certOut)
	if err != nil {
		return nil, err
	}
	chat := &stubChat{token: opts.token, latency: opts.latency, runs: opts.runs, gatewayLatency: opts.gatewayLatency, gatewayTimes: opts.gatewayTimes, lg: opts.lg}
	return &stubChatServer{ln: ln, server: &http.Server{
		Handler:           countStandIn(chat, opts.lg, stubChatKeyOf, stubChatKey, stubGatewayKey),
		TLSConfig:         config,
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
	opts.lg.Printf("serving https://%s: the command bar's card at %s, Rewrite and Define at %s; certificate %s; card %s; Rewrite and Define %s",
		stub.ln.Addr(), stubChatRoute, stubGatewayRoute, opts.certOut, opts.answerTime.says(), opts.gatewayAnswerTime.says())
	if err := stub.server.ServeTLS(stub.ln, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
