package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const (
	stubModelRoute      = "/v1/messages"
	stubModelTallyRoute = "/verdicts"
	stubModelKeyHeader  = "X-Api-Key"
)

type stubModelVerdict struct {
	after time.Duration
	named bool
}

func (v stubModelVerdict) reply() string {
	if v.named {
		return "The first earlier question settles this one.\n" + `{"answered": true, "by": [1], "partly": [], "why": "it asks the same"}`
	}
	return "No earlier question settles this one.\n" + `{"answered": false, "by": [], "partly": [], "why": "each asks something else"}`
}

type stubModelTally struct {
	Calls int64 `json:"calls"`
	Named int64 `json:"named"`
}

type stubModelOptions struct {
	listen, key string
	verdicts    []stubModelVerdict
	clock       clock.Clock
	lg          *log.Logger
}

type stubModel struct {
	opts   stubModelOptions
	calls  atomic.Int64
	named  atomic.Int64
	server *http.Server
	ln     net.Listener
}

func newStubModel(opts stubModelOptions) (*stubModel, error) {
	ln, err := net.Listen("tcp", opts.listen)
	if err != nil {
		return nil, err
	}
	opts.clock = cmp.Or[clock.Clock](opts.clock, clock.Real())
	stub := &stubModel{opts: opts, ln: ln}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+stubModelRoute, stub.answer)
	mux.HandleFunc("GET "+stubModelTallyRoute, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(stubModelTally{Calls: stub.calls.Load(), Named: stub.named.Load()})
	})
	stub.server = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	return stub, nil
}

func (s *stubModel) addr() string { return s.ln.Addr().String() }

func (s *stubModel) serve() error {
	if err := s.server.Serve(s.ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *stubModel) close() error { return s.server.Close() }

func (s *stubModel) refuse(w http.ResponseWriter, status int, kind, message string) {
	s.opts.lg.Printf("HTTP %d %s", status, message)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]any{"type": kind, "message": message}})
}

func (s *stubModel) answer(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(stubModelKeyHeader) != s.opts.key {
		s.refuse(w, http.StatusUnauthorized, "authentication_error", "the key is not the stub's")
		return
	}
	payload, err := io.ReadAll(r.Body)
	var request struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	if err == nil {
		err = json.Unmarshal(payload, &request)
	}
	if err != nil || !request.Stream {
		s.refuse(w, http.StatusBadRequest, "invalid_request_error", "the stub answers a JSON request that asks for a stream")
		return
	}
	n := s.calls.Add(1)
	verdict := s.opts.verdicts[(n-1)%int64(len(s.opts.verdicts))]
	if verdict.named {
		s.named.Add(1)
	}
	text := verdict.reply()
	usage := map[string]any{"input_tokens": max(len(payload)/4, 1), "output_tokens": max(len(text)/4, 1)}
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(event string, fields map[string]any) {
		fields["type"] = event
		data, _ := json.Marshal(fields)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
		_ = http.NewResponseController(w).Flush()
	}
	send("message_start", map[string]any{"message": map[string]any{
		"id": fmt.Sprintf("msg_stub_%d", n), "type": "message", "role": "assistant", "model": request.Model, "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": usage["input_tokens"], "output_tokens": 0},
	}})
	if err := s.opts.clock.Sleep(r.Context(), verdict.after); err != nil {
		s.opts.lg.Printf("call %d: named %t, its caller gave up before %s", n, verdict.named, verdict.after)
		return
	}
	send("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
	send("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "text_delta", "text": text}})
	send("content_block_stop", map[string]any{"index": 0})
	send("message_delta", map[string]any{"delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": usage})
	send("message_stop", map[string]any{})
	s.opts.lg.Printf("call %d: named %t after %s", n, verdict.named, verdict.after)
}

func readStubModelTally(ctx context.Context, client *http.Client, base string) (stubModelTally, error) {
	var tally stubModelTally
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+stubModelTallyRoute, nil)
	if err != nil {
		return tally, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return tally, fmt.Errorf("read the stand-in model's count of verdicts: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return tally, fmt.Errorf("read the stand-in model's count of verdicts: HTTP %d", resp.StatusCode)
	}
	return tally, json.NewDecoder(resp.Body).Decode(&tally)
}

func stubModelArgs(args []string) (stubModelOptions, error) {
	fs := flag.NewFlagSet("stub-model", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:8444", "address to serve http on")
	keyFile := fs.String("key-file", "", "file holding the X-Api-Key header every call must carry (required)")
	verdicts := fs.String("verdicts", "", "file of verdicts, one a line: the microseconds it takes and yes or no, for whether it names the first earlier question; the calls take them in order, and begin again after the last (required)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen stub-model -key-file <path> -verdicts <file> [-listen 127.0.0.1:8444]")
		_, _ = fmt.Fprintln(fs.Output(), "Serves Anthropic's messages route over http, for the model that compares a new question with")
		_, _ = fmt.Fprintln(fs.Output(), "the answered ones: point DISPATCH_ASK_COMPARE_MODEL_ENDPOINT at it. GET /verdicts counts the")
		_, _ = fmt.Fprintln(fs.Output(), "calls, and those whose verdict named a question.")
		fs.PrintDefaults()
	}
	if err := parseArgs(fs, args); err != nil {
		return stubModelOptions{}, err
	}
	opts := stubModelOptions{listen: *listen}
	switch {
	case fs.NArg() > 0:
		return opts, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *keyFile == "":
		return opts, errors.New("-key-file is required: the key Dispatch is configured with (DISPATCH_ASK_COMPARE_MODEL_KEY_FILE)")
	case *verdicts == "":
		return opts, errors.New("-verdicts is required")
	}
	if err := readCredentials(credentialFile{"-key", "-key-file", *keyFile, &opts.key}); err != nil {
		return opts, err
	}
	var err error
	opts.verdicts, err = readStubModelVerdicts(*verdicts)
	return opts, err
}

func readStubModelVerdicts(path string) ([]stubModelVerdict, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("-verdicts %s: %w", path, err)
	}
	defer func() { _ = file.Close() }()
	var verdicts []stubModelVerdict
	lines := bufio.NewScanner(file)
	for number := 1; lines.Scan(); number++ {
		line := strings.TrimSpace(lines.Text())
		if line == "" {
			continue
		}
		micros, says, _ := strings.Cut(line, " ")
		us, err := strconv.ParseInt(micros, 10, 64)
		if err != nil || us < 0 || us > math.MaxInt64/int64(time.Microsecond) || (says != "yes" && says != "no") {
			return nil, fmt.Errorf("-verdicts %s line %d: %q is not a whole number of microseconds, a space, and yes or no", path, number, line)
		}
		verdicts = append(verdicts, stubModelVerdict{after: time.Duration(us) * time.Microsecond, named: says == "yes"})
	}
	if err := lines.Err(); err != nil {
		return nil, fmt.Errorf("-verdicts %s: %w", path, err)
	}
	if len(verdicts) == 0 {
		return nil, fmt.Errorf("-verdicts %s holds no verdict", path)
	}
	return verdicts, nil
}

func runStubModel(args []string) error {
	opts, err := stubModelArgs(args)
	if err != nil {
		return err
	}
	opts.lg = log.New(os.Stderr, "loadgen stub-model: ", log.LstdFlags)
	stub, err := newStubModel(opts)
	if err != nil {
		return err
	}
	named := 0
	for _, verdict := range opts.verdicts {
		if verdict.named {
			named++
		}
	}
	opts.lg.Printf("serving http://%s%s: %d verdicts, of which %d name a question", stub.addr(), stubModelRoute, len(opts.verdicts), named)
	return stub.serve()
}
