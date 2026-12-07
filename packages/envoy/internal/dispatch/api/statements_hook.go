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
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The statements test hook answers what one GET request of the caller's reads in the database: it
// serves that request again, alone, through the router that served the original, and reads the
// relations of the SQL the request sent (the tables every page reads, the migration lock check's
// cmd/dispatch-migration-locks/every_page_tables.json).
// A browser sees no SQL, so the browser suite's test of the tables every page reads takes each of
// the shell's every-page requests and asks this hook for its relations.
//
// The replay is the request as the server serves it: GET /api/... through every layer of its
// route, GET /auth/whoami through the routes package's own handler, and GET /ws/live through the
// live socket's chain with the page's subscribe frames sent on a real socket. It runs on a context
// of its own that ends with the hook's request and carries a statement recorder
// (store.RecordStatements) and the replay's follow-ups (replayFollowUpsKey), and none of the hook
// request's values: in particular no caller the hook's own layers resolved (resolvedCallerKey), so
// the replay authenticates as the original did and its authentication's reads are recorded.
// Work the request hands on past its answer (goDetached, goReadWorker) keeps both, so the hook
// waits for it before it ends the recording; work on the server's lifetime carries neither, and is
// neither recorded nor waited for. Nothing outlives the hook's call: the recorder, the follow-ups
// and, for a socket, the listener the replay is served on are the call's own.

// statementsHookPattern is the hook's /api/v1 path; testHookV2Pattern names its /api/v2 one.
const statementsHookPattern = "/api/v1/statements/_test/read"

// statementsHookInput is the hook's body: the request to replay, by its method, which is GET, and
// its path with its query. Frames are the subscribe frames a page sent on GET /ws/live, each a
// frame's JSON text as the page sent it, in its order.
type statementsHookInput struct {
	Method string   `json:"method" required:"true"`
	Path   string   `json:"path" required:"true"`
	Frames []string `json:"frames"`
}

// statementsHookAnswer is the hook's answer: the request it replayed, by its method and path; the
// status the replay answered (101 for a socket the upgrade opened) and, where the replay answered a
// refusal, its code (a JSON error body's, or the error frame a subscription was answered); every
// statement the request sent, in the order it sent them, as their text with no argument values;
// and the relations they read, write or lock, with the views, functions, triggers and foreign
// keys they reach (pgmigrate.RelationResolver). A statement the reader could not resolve reads as
// every existing table, and Reasons says why.
type statementsHookAnswer struct {
	Method     string   `json:"method"`
	Path       string   `json:"path"`
	Status     int      `json:"status"`
	ErrorCode  string   `json:"error_code,omitempty"`
	Statements []string `json:"statements"`
	Relations  []string `json:"relations"`
	Reasons    []string `json:"reasons"`
}

// statementsReplayRouter is the router a replay is served through (serverRouteState.replayRouter).
type statementsReplayRouter struct{ handler http.Handler }

// keepReplayRouter is Background.ReplayThrough: it keeps router for every later replay.
func (s *server) keepReplayRouter(router http.Handler) {
	s.replayRouter.Store(&statementsReplayRouter{handler: router})
}

// replayFollowUpsKey carries the follow-ups of the statements replay a context belongs to: the
// count of work the replayed request started that runs on past it (goCounted).
type replayFollowUpsKey struct{}

// replayFollowUpsOf is the follow-ups of the replay ctx belongs to, and nil for a context no replay
// derives.
func replayFollowUpsOf(ctx context.Context) *backgroundWork {
	followUps, _ := ctx.Value(replayFollowUpsKey{}).(*backgroundWork)
	return followUps
}

// statementsReplay is one call's replay: what it records and the work it waits for.
type statementsReplay struct {
	recorder  *store.StatementRecorder
	followUps *backgroundWork
}

// context is ctx carrying the replay's recorder and follow-ups.
func (replay statementsReplay) context(ctx context.Context) context.Context {
	return store.RecordStatements(context.WithValue(ctx, replayFollowUpsKey{}, replay.followUps), replay.recorder)
}

// readRequestStatements is POST /api/v1/statements/_test/read and POST
// /api/v2/_test/statements/read (statementsHookInput, statementsHookAnswer). Test-only: mounted
// only under Deps.TestHooksEnabled. No Idempotency-Key keeps or replays its answer
// (routeDecl.NoRequestKey): each call replays again.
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

	replay := statementsReplay{recorder: &store.StatementRecorder{}, followUps: &backgroundWork{}}
	base, end := replayBase(r.Context(), s.lifetime)
	defer end()
	answer := statementsHookAnswer{Method: input.Method, Path: input.Path}
	var err error
	if socket {
		answer.Status, answer.ErrorCode, err = s.replayLiveSocket(base, replay, r, input.Path, frames)
	} else {
		answer.Status, answer.ErrorCode = replayRequest(replay.context(base), router.handler, r, input.Path)
	}
	// Whatever the replay handed on runs to its end before the recording does, a failed replay's
	// included, so nothing it started is left recording or running past this call.
	replay.followUps.wait()
	answer.Statements = replay.recorder.Seal()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// The catalog reads run on the hook's own context, which carries no recorder: they are the
	// hook's, not the replayed request's.
	answer.Relations, answer.Reasons, err = statementRelations(r.Context(), s.deps.Store.Pool, answer.Statements)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// statementsReplayTarget judges the request input names: a GET of a path on this server with its
// query, never a URL, a scheme-relative //host, a fragment or this hook itself at either of its
// paths; GET /ws/live is a socket the frames are sent on, and no other path takes frames. It
// answers whether the target is the live socket, or the refusal's message.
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

// replayBase is the context a replay is served on: ended by the hook's own request and by the
// server's lifetime, and carrying none of the hook request's values. end releases it.
func replayBase(hook, lifetime context.Context) (ctx context.Context, end func()) {
	ctx, cancel := context.WithCancel(lifetime)
	stop := context.AfterFunc(hook, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

// replayedHeaders are the headers of the hook's own request a replay carries: the caller's
// credentials (a session cookie, a bearer, the trusted identity header, an IAP assertion), the
// Origin a page sends, the forwarded address a trusted proxy adds, and the two headers the page
// adds to every request it makes, which decide what a read answers (Dispatch-Trees) and what its
// log line names (the page's build). None of them reaches the hook's answer.
var replayedHeaders = []string{
	"Cookie", "Authorization", identity.UserHeader, identity.IAPAssertionHeader, "Origin",
	"X-Forwarded-For", displayTreesHeader, contracts.DispatchWebBuildHeader,
}

// replayedHeader is the headers of hook a replay carries (replayedHeaders).
func replayedHeader(hook http.Header) http.Header {
	header := http.Header{}
	for _, name := range replayedHeaders {
		if values := hook.Values(name); len(values) > 0 {
			header[http.CanonicalHeaderKey(name)] = slices.Clone(values)
		}
	}
	return header
}

// replayRequest serves GET target through router on ctx, as the hook's caller sent the hook its
// own request (replayedHeader, its Host, its remote address and its TLS state), and answers the
// status it answered and, for a refusal, its error code.
func replayRequest(ctx context.Context, router http.Handler, hook *http.Request, target string) (int, string) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, http.NoBody)
	if err != nil {
		// statementsReplayTarget parsed target already.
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

// replayedAnswerBodyBytes is how much of a refusal's body a replay keeps, to read its code from.
const replayedAnswerBodyBytes = 64 << 10

// replayedAnswer is the ResponseWriter a replayed request is answered into: its status, and the
// start of a refusal's body. A body that is no refusal is read by nothing, and dropped as it is
// written.
type replayedAnswer struct {
	header http.Header
	code   int
	body   []byte
}

func (a *replayedAnswer) Header() http.Header { return a.header }

func (a *replayedAnswer) WriteHeader(code int) {
	// An informational status is no answer, and net/http lets a handler write several.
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

// status is the answer's status: 200 for one that wrote none, as net/http answers it.
func (a *replayedAnswer) status() int {
	if a.code == 0 {
		return http.StatusOK
	}
	return a.code
}

// errorCode is the code of a refusal's JSON body, and "" for any other answer.
func (a *replayedAnswer) errorCode() string {
	if a.status() < http.StatusBadRequest {
		return ""
	}
	return bodyRefusalCode(a.body)
}

// bodyRefusalCode is the code a JSON error body names, and "" for a body that names none.
func bodyRefusalCode(body []byte) string {
	var refusal struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(body, &refusal) != nil {
		return ""
	}
	return refusal.Code
}

// liveReplayFrame is one subscribe frame a socket replay sends: its text as the page sent it, its
// sub, and the type of the frame that answers that subscription's first read (answeredBy).
type liveReplayFrame struct {
	text       string
	sub        string
	answeredBy string
}

// liveReplayFrames reads each frame of frames as a subscribe frame whose first answer has a frame
// that ends it: events_start for the events view, which is written once the subscription has read
// what it replays (feedEvents), and snapshot for a delivery view. An agent view's replay has no
// such frame, so the hook refuses it, as it refuses any other frame and a sub named twice.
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
		answeredBy := ""
		switch _, delivery := deliveryLiveKinds[frame.View.Kind]; {
		case frame.View.Kind == liveEventsView:
			answeredBy = "events_start"
		case delivery:
			answeredBy = "snapshot"
		default:
			return nil, fmt.Sprintf("frames[%d] subscribes to a %q view, which no frame marks the first answer of: the hook replays the events view and the delivery views", index, frame.View.Kind)
		}
		read = append(read, liveReplayFrame{text: text, sub: frame.Sub, answeredBy: answeredBy})
	}
	return read, ""
}

// liveReplayWait bounds a socket replay's wait for its upgrade and for each subscription's first
// answer. An events subscription's first answer waits for the event log's safe horizon, which has
// no deadline of its own (docs/testing/a-test-that-waits-for-the-event-feeds-first-frame.md).
const liveReplayWait = 30 * time.Second

// replayLiveSocket opens GET target as a live socket on a loopback listener of its own, served by
// the live socket's own chain (liveSocketHandler(serveLiveSocket)) with the replay's recorder and
// follow-ups put on the request the listener receives: a Go context does not cross a connection,
// so the receiving side is where they go. The dial carries the hook's own credentials, its Origin
// and its Host (replayedHeader), so the upgrade admits the caller and holds the page's origin as
// it holds the page's. It sends each of frames, waits for each subscription's first answer, then
// closes the socket, waits for the socket's handler to return, and closes the listener.
//
// It answers the upgrade's status (101 once it opened) and the code of a refusal: the upgrade's
// JSON error body's, or the error frame a subscription was answered, which ends the wait. A socket
// that failed in any other way (no answer to the dial, a subscription ended before its first
// answer, no answer within liveReplayWait) is the error.
func (s *server) replayLiveSocket(base context.Context, replay statementsReplay, hook *http.Request, target string, frames []liveReplayFrame) (status int, code string, err error) {
	listener, err := (&net.ListenConfig{}).Listen(base, "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, "", fmt.Errorf("listen for the live socket's replay: %w", err)
	}
	serving := &replaySocketServing{}
	chain := s.liveSocketHandler(s.serveLiveSocket)
	listening := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !serving.enter() {
				http.Error(w, "this listener serves one replay", http.StatusServiceUnavailable)
				return
			}
			defer serving.leave()
			chain.ServeHTTP(w, r.WithContext(replay.context(r.Context())))
		}),
		BaseContext:       func(net.Listener) context.Context { return base },
		ReadHeaderTimeout: liveReplayWait,
	}
	served := make(chan error, 1)
	go func() { served <- listening.Serve(listener) }()
	defer func() {
		// The listener closes and refuses every request after the replay's, the socket's handler
		// returns, and Serve with it, before the hook answers.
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
		// gorilla keeps the start of a refused upgrade's body for the caller to read.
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
	// A close frame first, so the socket's read loop ends on a close rather than on a reset.
	_ = conn.WriteControl(gws.CloseMessage, gws.FormatCloseMessage(gws.CloseNormalClosure, ""), time.Now().Add(time.Second))
	return status, code, err
}

// awaitFirstAnswers sends frames on conn and reads what it answers until each subscription's first
// answer has ended (liveReplayFrame.answeredBy), and answers the code of the first error frame that
// refuses one of them, which ends the wait. Every other frame (a heartbeat, an event the replay
// sends after its events_start, a freshness) is read past.
func awaitFirstAnswers(conn *gws.Conn, frames []liveReplayFrame) (string, error) {
	pending := map[string]string{}
	for _, frame := range frames {
		if err := conn.WriteMessage(gws.TextMessage, []byte(frame.text)); err != nil {
			return "", fmt.Errorf("send the subscribe frame of %q on the live socket's replay: %w", frame.sub, err)
		}
		pending[frame.sub] = frame.answeredBy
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
		answeredBy, waiting := pending[frame.Sub]
		switch {
		case frame.Type == "error" && (waiting || frame.Sub == ""):
			return frame.Code, nil
		case !waiting:
		case frame.Type == answeredBy:
			delete(pending, frame.Sub)
		case frame.Type == "ended":
			return "", errors.New("the live socket's replay ended the subscription " + frame.Sub + " before its first answer")
		}
	}
	return "", nil
}

// replaySocketServing is the one request a socket replay's listener serves, and the wait for its
// handler to return. enter admits the first request alone, and none once close has begun; close
// returns once an admitted handler has returned.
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

// statementRelations is every relation statements read, write or lock, with what their views,
// functions, triggers and foreign keys reach, sorted, and each reason the reader fell back to every
// existing table for, sorted (pgmigrate.RelationResolver). Each distinct statement is read once,
// on ctx, through q's catalog. A statement the reader cannot read is the error, naming it: a
// relation list without it would be a part read as the whole.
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

// clipStatement is statement cut, at a character, for an error that names it.
func clipStatement(statement string) string {
	const most = 200
	for at := range statement {
		if at > most {
			return statement[:at] + "…"
		}
	}
	return statement
}
