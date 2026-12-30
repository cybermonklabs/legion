package main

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

// stubGatewayRoute is the path of Anthropic's Messages API. The Anthropic provider that agentloop
// uses posts each call to it, under the base URL of an endpoint of the kind AnthropicMessages.
const stubGatewayRoute = "/v1/messages"

const (
	stubChatBase              = "/command-bar"
	stubChatRoute             = stubChatBase + stubGatewayRoute
	stubChatStepsMessage      = "going: the short answer's steps"
	stubChatModelStep         = "model"
	stubChatAnswer            = "The load test's stand-in model answered this question in place of production's model."
	stubChatAskedAgain        = "Dispatch holds no blocked issues."
	stubChatBlockNone         = "none"
	stubChatRequestLimit      = 16 << 20
	stubChatChunk             = 64
	stubChatLatencyDefault    = time.Second
	stubGatewayRunMessage     = "dispatch: model aid run"
	stubGatewayMeaning        = "The load test's stand-in model defined these words in place of production's model."
	stubGatewayLatencyDefault = 5 * time.Second
)

const (
	stubGatewayRewrite = "rewrite"
	stubGatewayDefine  = "define"
	stubGatewayRefine  = "refine"
)

type stubChatCall struct {
	took       time.Duration
	spent      int
	askedAgain bool
}

type stubChatRuns [][]stubChatCall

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
	if len(calls) > 0 {
		calls[len(calls)-1].took += unanswered
	}
	return calls, nil
}

var (
	stubChatSampleFields    = []string{"time", "msg", "steps"}
	stubGatewaySampleFields = []string{"time", "msg", "aid", "first_text_ms", "whole_ms", "refined_ms"}
)

func stubChatSample(sample stubSample) (stubChatRuns, standIn, error) {
	var runs stubChatRuns
	var took []time.Duration
	for i := range sample.Lines {
		fields, err := sample.textLine(i, "the answerer's log", stubChatSampleFields)
		if err != nil {
			return nil, standIn{}, err
		}
		values := lineValues(fields)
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

type stubMessagesTime struct {
	first, whole time.Duration
}

func stubGatewaySample(sample stubSample) (*stubDraws[stubMessagesTime], standIn, error) {
	times := newStubDraws[stubMessagesTime]()
	var wholes []time.Duration
	add := func(call string, at stubMessagesTime) {
		times.add(call, at)
		wholes = append(wholes, at.whole)
	}
	for i := range sample.Lines {
		fields, err := sample.textLine(i, "Dispatch's log", stubGatewaySampleFields)
		if err != nil {
			return nil, standIn{}, err
		}
		values := lineValues(fields)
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

type stubChat struct {
	token          string
	latency        time.Duration
	runs           stubChatRuns
	gatewayLatency time.Duration
	gatewayTimes   *stubDraws[stubMessagesTime]
	lg             *log.Logger
}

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

func stubMessagesAnswer(w http.ResponseWriter, r *http.Request, req stubMessagesRequest, text string, usage stubMessagesUsage, at stubMessagesTime, logged func()) {
	if req.Stream {
		stubMessagesStream(w, r, req.Model, text, usage, at, logged)
		return
	}
	if !standInWait(r, at.whole) {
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

func stubBetween(s, open, close string) (string, bool) {
	_, after, ok := strings.Cut(s, open)
	if !ok {
		return "", false
	}
	inside, _, ok := strings.Cut(after, close)
	return inside, ok
}

func stubMessagesStream(w http.ResponseWriter, r *http.Request, model, text string, usage stubMessagesUsage, at stubMessagesTime, logged func()) {
	standInStream(w)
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
	if !standInWait(r, at.first) {
		return
	}
	runes := []rune(text)
	first := min(stubChatChunk, len(runes))
	event("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
	delta(string(runes[:first]))
	_ = control.Flush()
	if !standInWait(r, at.whole-at.first) {
		return
	}
	logged()
	standInAnswer(w)
	for start := first; start < len(runes); start += stubChatChunk {
		delta(string(runes[start:min(start+stubChatChunk, len(runes))]))
	}
	event("content_block_stop", map[string]any{"index": 0})
	event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": usage})
	event("message_stop", map[string]any{})
	_ = control.Flush()
}

func stubMessagesRefuse(w http.ResponseWriter, status int, kind, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]any{"type": kind, "message": message}})
}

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

func (req stubMessagesRequest) question() string {
	for _, message := range req.Messages {
		if message.Role == "user" {
			first, _, _ := strings.Cut(message.text(), "\n")
			return strings.TrimPrefix(first, "question: ")
		}
	}
	return ""
}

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

type stubChatDescription struct {
	Chat         standIn `json:"chat"`
	ModelGateway standIn `json:"model_gateway"`
}

func (o stubChatOptions) description() stubChatDescription {
	return stubChatDescription{Chat: o.answerTime, ModelGateway: o.gatewayAnswerTime}
}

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
	answer := addStandInAnswerFlags(fs, "", "each line the textPayload of the answerer's \"going: the short answer's steps\" line, whose model calls also give each call's tokens, holding only "+strings.Join(stubChatSampleFields, ", "),
		stubChatLatencyDefault, "the default is chosen, a short model call")
	gateway := addStandInAnswerFlags(fs, "gateway-", "each line the textPayload of Dispatch's \"dispatch: model aid run\" line of aid rewrite or define, holding only "+strings.Join(stubGatewaySampleFields, ", "),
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

func stubChatKeyOf(r *http.Request) string {
	if r.URL.Path == stubGatewayRoute {
		return stubGatewayKey
	}
	return stubChatKey
}

type stubChatServer struct {
	server *http.Server
	ln     net.Listener
}

func newStubChatServer(opts stubChatOptions) (*stubChatServer, error) {
	ln, config, _, err := listenStandInTLS(opts.listen, opts.hosts, opts.certOut, "")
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
	standInServing(opts.lg, "https", stub.ln.Addr(), fmt.Sprintf("the command bar's card at %s, Rewrite and Define at %s; certificate %s; card %s; Rewrite and Define %s",
		stubChatRoute, stubGatewayRoute, opts.certOut, opts.answerTime.says(), opts.gatewayAnswerTime.says()))
	if err := stub.server.ServeTLS(stub.ln, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
