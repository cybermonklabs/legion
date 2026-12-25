package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const statementsHookPattern = "/api/v1/statements/_test/read"

type statementsHookInput struct {
	Method string   `json:"method" required:"true"`
	Path   string   `json:"path" required:"true"`
	Frames []string `json:"frames"`
}

type statementsHookAnswer struct {
	Method     string   `json:"method"`
	Path       string   `json:"path"`
	Status     int      `json:"status"`
	ErrorCode  string   `json:"error_code,omitempty"`
	Statements []string `json:"statements"`
	Relations  []string `json:"relations"`
	Reasons    []string `json:"reasons"`
}

type statementsReplayRouter struct{ handler http.Handler }

func (s *server) keepReplayRouter(router http.Handler) {
	s.replayRouter.Store(&statementsReplayRouter{handler: router})
}

type replayFollowUpsKey struct{}

// replayFollowUp counts work a request starts on ctx and does not wait for, until the caller calls
// the function it answers. The statements replay that ctx belongs to waits for that work before it
// ends its recording. Work no replay started is counted nowhere.
func replayFollowUp(ctx context.Context) (returned func()) {
	followUps, _ := ctx.Value(replayFollowUpsKey{}).(*duty.Work)
	if followUps == nil {
		return func() {}
	}
	followUps.Begin(1)
	return followUps.Done
}

type statementsReplay struct {
	recorder  *store.StatementRecorder
	followUps *duty.Work
}

func (replay statementsReplay) context(ctx context.Context) context.Context {
	return store.RecordStatements(context.WithValue(ctx, replayFollowUpsKey{}, replay.followUps), replay.recorder)
}

func (s *server) readRequestStatements(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input statementsHookInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	socket, refusal := statementsReplayTarget(input)
	var frames []liveReplayFrame
	if refusal == "" && socket {
		frames, refusal = liveReplayFrames(input.Frames)
	}
	if refusal != "" {
		writeError(w, r, apicode.InvalidBody, refusal)
		return
	}
	router := s.replayRouter.Load()
	if router == nil || s.deps.Store == nil {
		writeError(w, r, apicode.InternalError,
			"this server replays nothing: only a server routes.New built over a store replays a request")
		return
	}

	replay := statementsReplay{recorder: &store.StatementRecorder{}, followUps: &duty.Work{}}
	base, end := replayBase(r.Context(), s.lifetime)
	defer end()
	answer := statementsHookAnswer{Method: input.Method, Path: input.Path}
	var err error
	if socket {
		answer.Status, answer.ErrorCode, err = s.replayLiveSocket(base, replay, router.handler, r, input.Path, frames)
	} else {
		answer.Status, answer.ErrorCode = replayRequest(replay.context(base), router.handler, r, input.Path)
	}
	replay.followUps.Wait()
	answer.Statements = replay.recorder.Seal()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer.Relations, answer.Reasons, err = statementRelations(r.Context(), s.deps.Store.Pool, answer.Statements)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

func statementsReplayTarget(input statementsHookInput) (socket bool, refusal string) {
	if input.Method != http.MethodGet {
		return false, "method must be GET: the hook replays reads alone"
	}
	target := input.Path
	parsed, err := url.Parse(target)
	if err != nil || !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") ||
		strings.ContainsAny(target, `\#`) || strings.IndexFunc(target, unicode.IsControl) >= 0 ||
		parsed.Scheme != "" || parsed.Host != "" || parsed.User != nil || parsed.Opaque != "" {
		return false, "path must be a path on this server with its query, such as /api/v1/inbox: never a URL, a //host or a fragment"
	}
	cleaned := path.Clean(parsed.Path)
	if cleaned == statementsHookPattern || cleaned == testHookV2Pattern(statementsHookPattern) {
		return false, "the hook does not replay itself"
	}
	socket = cleaned == liveSocketPattern
	switch {
	case !socket && strings.HasPrefix(cleaned, "/ws/"):
		return false, "the hook replays GET " + liveSocketPattern + " and no other socket"
	case !socket && len(input.Frames) > 0:
		return false, "frames are sent on GET " + liveSocketPattern + " alone"
	}
	return socket, ""
}

func replayBase(hook, lifetime context.Context) (ctx context.Context, end func()) {
	ctx, cancel := context.WithCancel(lifetime)
	stop := context.AfterFunc(hook, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

var replayedHeaders = []string{
	"Cookie", "Authorization", identity.UserHeader, identity.IAPAssertionHeader, "Origin",
	"X-Forwarded-For", displayTreesHeader, contracts.DispatchWebBuildHeader,
}

func replayedHeader(hook http.Header) http.Header {
	header := http.Header{}
	for _, name := range replayedHeaders {
		if values := hook.Values(name); len(values) > 0 {
			header[http.CanonicalHeaderKey(name)] = slices.Clone(values)
		}
	}
	return header
}

func replayRequest(ctx context.Context, router http.Handler, hook *http.Request, target string) (int, string) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, http.NoBody)
	if err != nil {
		return http.StatusBadRequest, apicode.InvalidBody.V1Name()
	}
	request.Header = replayedHeader(hook.Header)
	request.Host = hook.Host
	request.RemoteAddr = hook.RemoteAddr
	request.RequestURI = target
	request.TLS = hook.TLS
	answer := &replayedAnswer{header: http.Header{}}
	router.ServeHTTP(answer, request)
	return answer.status(), answer.errorCode()
}

const replayedAnswerBodyBytes = 64 << 10

type replayedAnswer struct {
	header http.Header
	code   int
	body   []byte
}

func (a *replayedAnswer) Header() http.Header { return a.header }

func (a *replayedAnswer) WriteHeader(code int) {
	if a.code == 0 && (code >= http.StatusOK || code == http.StatusSwitchingProtocols) {
		a.code = code
	}
}

func (a *replayedAnswer) Write(data []byte) (int, error) {
	if a.code == 0 {
		a.code = http.StatusOK
	}
	if a.code >= http.StatusBadRequest && len(a.body) < replayedAnswerBodyBytes {
		a.body = append(a.body, data[:min(len(data), replayedAnswerBodyBytes-len(a.body))]...)
	}
	return len(data), nil
}

// Flush answers the layers that flush as they write (compressAnswers, the access-log line).
func (a *replayedAnswer) Flush() {}

func (a *replayedAnswer) status() int {
	if a.code == 0 {
		return http.StatusOK
	}
	return a.code
}

func (a *replayedAnswer) errorCode() string {
	if a.status() < http.StatusBadRequest {
		return ""
	}
	return bodyRefusalCode(a.body)
}

func bodyRefusalCode(body []byte) string {
	var refusal struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(body, &refusal) != nil {
		return ""
	}
	return refusal.Code
}

type liveReplayFrame struct {
	text string
	sub  string
}

func liveReplayFrames(frames []string) ([]liveReplayFrame, string) {
	read := make([]liveReplayFrame, 0, len(frames))
	for index, text := range frames {
		var frame struct {
			Type string `json:"type"`
			Sub  string `json:"sub"`
			View struct {
				Kind string `json:"kind"`
			} `json:"view"`
		}
		if err := json.Unmarshal([]byte(text), &frame); err != nil || frame.Type != "subscribe" || frame.Sub == "" {
			return nil, fmt.Sprintf("frames[%d] must be a subscribe frame's JSON text naming its sub", index)
		}
		if slices.ContainsFunc(read, func(earlier liveReplayFrame) bool { return earlier.sub == frame.Sub }) {
			return nil, fmt.Sprintf("frames[%d] names the sub %q a frame before it names", index, frame.Sub)
		}
		if frame.View.Kind != liveEventsView {
			return nil, fmt.Sprintf("frames[%d] subscribes to a %q view, which the hook cannot replay completely. The hook supports only events subscriptions", index, frame.View.Kind)
		}
		read = append(read, liveReplayFrame{text: text, sub: frame.Sub})
	}
	return read, ""
}

const liveReplayWait = 30 * time.Second

func (s *server) replayLiveSocket(base context.Context, replay statementsReplay, router http.Handler, hook *http.Request, target string, frames []liveReplayFrame) (status int, code string, err error) {
	listener, err := (&net.ListenConfig{}).Listen(base, "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, "", fmt.Errorf("listen for the live socket's replay: %w", err)
	}
	serving := &replaySocketServing{}
	listening := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !serving.enter() {
				http.Error(w, "this listener serves one replay", http.StatusServiceUnavailable)
				return
			}
			defer serving.leave()
			r.RemoteAddr, r.TLS = hook.RemoteAddr, hook.TLS
			router.ServeHTTP(w, r.WithContext(replay.context(r.Context())))
		}),
		BaseContext:       func(net.Listener) context.Context { return base },
		ReadHeaderTimeout: liveReplayWait,
	}
	served := make(chan error, 1)
	go func() { served <- listening.Serve(listener) }()
	defer func() {
		_ = listening.Close()
		serving.close()
		<-served
	}()

	header := replayedHeader(hook.Header)
	header.Set("Host", hook.Host)
	dialer := gws.Dialer{HandshakeTimeout: liveReplayWait}
	conn, response, err := dialer.DialContext(base, "ws://"+listener.Addr().String()+target, header)
	if err != nil {
		if response == nil {
			return 0, "", fmt.Errorf("open the live socket's replay: %w", err)
		}
		var body []byte
		if response.Body != nil {
			body, _ = io.ReadAll(io.LimitReader(response.Body, replayedAnswerBodyBytes))
		}
		return response.StatusCode, bodyRefusalCode(body), nil
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(base, func() { _ = conn.Close() })
	defer stop()
	status = response.StatusCode
	code, err = awaitFirstAnswers(conn, frames)
	_ = conn.WriteControl(gws.CloseMessage, gws.FormatCloseMessage(gws.CloseNormalClosure, ""), time.Now().Add(time.Second))
	return status, code, err
}

func awaitFirstAnswers(conn *gws.Conn, frames []liveReplayFrame) (string, error) {
	pending := make(map[string]struct{}, len(frames))
	for _, frame := range frames {
		if err := conn.WriteMessage(gws.TextMessage, []byte(frame.text)); err != nil {
			return "", fmt.Errorf("send the subscribe frame of %q on the live socket's replay: %w", frame.sub, err)
		}
		pending[frame.sub] = struct{}{}
	}
	if err := conn.SetReadDeadline(time.Now().Add(liveReplayWait)); err != nil {
		return "", fmt.Errorf("bound the live socket's replay: %w", err)
	}
	for len(pending) > 0 {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return "", fmt.Errorf("read the first answers of %s on the live socket's replay: %w", strings.Join(slices.Sorted(maps.Keys(pending)), ", "), err)
		}
		var frame struct {
			Type string `json:"type"`
			Sub  string `json:"sub"`
			Code string `json:"code"`
		}
		if json.Unmarshal(data, &frame) != nil {
			continue
		}
		_, waiting := pending[frame.Sub]
		switch {
		case frame.Type == "error" && (waiting || frame.Sub == ""):
			return frame.Code, nil
		case !waiting:
		case frame.Type == "events_start":
			delete(pending, frame.Sub)
		case frame.Type == "ended":
			return "", errors.New("the live socket's replay ended the subscription " + frame.Sub + " before its first answer")
		}
	}
	return "", nil
}

type replaySocketServing struct {
	mu      sync.Mutex
	entered bool
	closed  bool
	serving sync.WaitGroup
}

func (s *replaySocketServing) enter() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entered || s.closed {
		return false
	}
	s.entered = true
	s.serving.Add(1)
	return true
}

func (s *replaySocketServing) leave() { s.serving.Done() }

func (s *replaySocketServing) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.serving.Wait()
}

func statementRelations(ctx context.Context, q pgmigrate.Querier, statements []string) ([]string, []string, error) {
	resolver := pgmigrate.NewRelationResolver(q)
	relations, reasons := []string{}, []string{}
	read := map[string]bool{}
	for _, statement := range statements {
		if read[statement] {
			continue
		}
		read[statement] = true
		reading, err := resolver.RelationsRead(ctx, statement)
		if err != nil {
			return nil, nil, fmt.Errorf("read the relations of the replayed statement %q: %w", clipStatement(statement), err)
		}
		relations = append(relations, reading.Relations...)
		reasons = append(reasons, reading.Reasons...)
	}
	slices.Sort(relations)
	slices.Sort(reasons)
	return slices.Compact(relations), slices.Compact(reasons), nil
}

func clipStatement(statement string) string {
	const most = 200
	for at := range statement {
		if at > most {
			return statement[:at] + "…"
		}
	}
	return statement
}
