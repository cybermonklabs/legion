package docs

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path"
	"slices"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type admissionRendering struct {
	tree      *pmdoc.Node
	rendering *layoutRendering
}

type preloadedDocument struct {
	loaded   guardedLoadResult
	rendered admissionRendering
}

func (p *preloadedDocument) release() (guardedLoadResult, admissionRendering) {
	loaded, rendered := p.loaded, p.rendered
	p.loaded, p.rendered = guardedLoadResult{}, admissionRendering{}
	return loaded, rendered
}

func (s *Service) takePreload(room string) (guardedLoadResult, admissionRendering, bool) {
	value, ok := s.preloads.LoadAndDelete(room)
	if !ok {
		return guardedLoadResult{}, admissionRendering{}, false
	}
	loaded, rendered := value.(*preloadedDocument).release()
	head, err := s.persistence.Head(context.Background(), room)
	if err != nil || head != loaded.Version {
		return guardedLoadResult{}, admissionRendering{}, false
	}
	return loaded, rendered, true
}

const documentSchemaCloseCode = contracts.DocumentSchemaCloseCode

const documentNewerContentCloseCode = contracts.DocumentNewerContentCloseCode

func (s *Service) refuseOutsideSchema(w http.ResponseWriter, r *http.Request, room string, cause error) {
	s.log().Warn("dispatch: refuse a document socket outside Proof schema; a replacement from markdown repairs it", "room", room, "error", LoggedError(cause))
	closeRefusedSocket(w, r, documentSchemaCloseCode, contracts.DocumentSchemaCloseReason, s.srv.CloseFrameTimeout)
}

func (s *Service) refuseNewerContent(w http.ResponseWriter, r *http.Request, room string, cause error) {
	s.log().Warn("dispatch: refuse a document socket holding an element this build cannot read; the provider reconnects", "room", room, "error", LoggedError(cause))
	closeRefusedSocket(w, r, documentNewerContentCloseCode, contracts.DocumentNewerContentCloseReason, s.srv.CloseFrameTimeout)
}

const refusedCloseTimeout = time.Second

func closeRefusedSocket(w http.ResponseWriter, r *http.Request, code int, reason string, closeWithin time.Duration) {
	var upgrader gws.Upgrader
	connection, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer connection.Close()
	if closeWithin <= 0 {
		closeWithin = refusedCloseTimeout
	}
	deadline := time.Now().Add(closeWithin)
	if err := connection.WriteControl(gws.CloseMessage, gws.FormatCloseMessage(code, reason), deadline); err != nil {
		return
	}
	_ = connection.SetReadDeadline(deadline)
	for {
		if _, _, err := connection.NextReader(); err != nil {
			return
		}
	}
}

type schemaSwitchClose struct{ reason string }

func (c schemaSwitchClose) Error() string { return c.reason }

func (c schemaSwitchClose) CloseCode() (int, string) {
	return documentSchemaCloseCode, contracts.DocumentSchemaCloseReason
}

func (s *Service) holdDocumentSocket(close context.CancelCauseFunc) (release func()) {
	held := &close
	s.documentSockets.Store(held, close)
	return func() { s.documentSockets.Delete(held) }
}

func (s *Service) refuseSwitchedAdmission(w http.ResponseWriter, r *http.Request, room string) {
	s.log().Info("dispatch: close a document socket whose admission a schema switch overtook; the provider reconnects", "room", room)
	closeRefusedSocket(w, r, documentSchemaCloseCode, contracts.DocumentSchemaCloseReason, s.srv.CloseFrameTimeout)
}

func (s *Service) CloseDocumentSockets() int {
	s.schemaSwitches.Add(1)
	reason := fmt.Sprintf("the installed block schema is version %d", pmdoc.SchemaVersion())
	closed := 0
	s.documentSockets.Range(func(_, value any) bool {
		value.(context.CancelCauseFunc)(schemaSwitchClose{reason: reason})
		closed++
		return true
	})
	s.log().Info("dispatch: closed the document sockets of a schema this process no longer serves",
		"sockets", closed, "reason", reason)
	return closed
}

func socketRoom(r *http.Request) string {
	if room := r.PathValue("room"); room != "" {
		return room
	}
	return path.Base(r.URL.Path)
}

type SocketCaller struct {
	Actor model.Actor
}

type socketCallerContextKey struct{}

func WithSocketCaller(ctx context.Context, caller SocketCaller) context.Context {
	return context.WithValue(ctx, socketCallerContextKey{}, caller)
}

func PersonCaller(login string) SocketCaller {
	return SocketCaller{Actor: model.Actor{Kind: "user", ID: login, Proven: true}}
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	caller, signIn := s.requestCaller(r)
	if s.hostname != "" {
		w.Header().Set(ProcessHeader, s.hostname)
		w = &processHeaderWriter{ResponseWriter: w, line: []byte(ProcessHeader + ": " + s.hostname + "\r\n")}
	}
	room := socketRoom(r)
	if signIn != nil {
		refuseSignIn(w, signIn)
		return
	}
	if _, carried := model.SocketReader(r.Context()); !carried {
		r = r.WithContext(model.WithSocketReader(r.Context(), caller.Actor))
	}
	id, err := uuid.Parse(room)
	if err != nil {
		documentNotFound(w)
		return
	}
	if id.String() != room {
		http.Error(w, "document not found: a document's address is its id as Dispatch writes it, lower case with dashes, here "+id.String(), http.StatusNotFound)
		return
	}
	issue, err := s.readIssue(r.Context(), s.queryFrom(r.Context()), room)
	if err != nil {
		documentNotFound(w)
		return
	}
	if s.admitDeleteFence(w, r, room) {
		return
	}
	if s.refuseRetired(w, r, room) {
		return
	}
	if err := s.awaitRoomRecovery(r.Context(), room); err != nil {
		http.Error(w, ErrServiceUnavailable.Error(), http.StatusServiceUnavailable)
		return
	}
	if !s.reserveConnection() {
		http.Error(w, ErrServiceUnavailable.Error(), http.StatusServiceUnavailable)
		return
	}
	if !s.reserveRoom(room) {
		s.releaseConnection()
		http.Error(w, ErrServiceUnavailable.Error(), http.StatusServiceUnavailable)
		return
	}
	defer s.retireSettlementRoom(room)
	ctx, cancel := context.WithCancelCause(r.Context())
	defer cancel(nil)
	connection := &connectionState{caller: caller, issue: issue, admission: &schemaAdmission{cancel: cancel, end: newSocketEnd(ctx, r.Context())}}
	defer func() {
		s.schemaAdmissions.remove(connection.admission)
		s.releaseRoom(room)
		if connection.added {
			s.removeConnection(connection.room, connection.id)
		} else {
			s.releaseConnection()
		}
	}()
	held := s.holdForAdmission(room, issue)
	defer s.releaseAdmission(room, held)
	if s.afterSocketIssueRead != nil {
		s.afterSocketIssueRead(room)
	}
	switches := s.schemaSwitches.Load()
	withdraw, documentSince, err := s.admitDocument(ctx, room)
	if errors.Is(err, ErrDocNewerContent) {
		s.refuseNewerContent(w, r, room, err)
		return
	}
	if errors.Is(err, ErrDocOutsideSchema) {
		s.refuseOutsideSchema(w, r, room, err)
		return
	}
	if err != nil {
		http.Error(w, ErrServiceUnavailable.Error(), http.StatusServiceUnavailable)
		return
	}
	defer withdraw()
	connection.admission.documentSince = documentSince
	ctx = context.WithValue(ctx, connectionContextKey{}, connection)
	if s.afterSocketAdmitted != nil {
		s.afterSocketAdmitted(room)
	}
	defer s.holdDocumentSocket(cancel)()
	if s.schemaSwitches.Load() != switches {
		s.refuseSwitchedAdmission(w, r, room)
		return
	}
	if s.refuseRetired(w, r, room) {
		return
	}
	s.srv.ServeHTTP(&awarenessLimitWriter{ResponseWriter: w, room: room, logger: s.logger, end: connection.admission.end}, r.WithContext(ctx))
}

func (s *Service) refuseRetired(w http.ResponseWriter, r *http.Request, room string) bool {
	retired, err := documentRetired(r.Context(), s.queryFrom(r.Context()), room)
	if err != nil {
		documentNotFound(w)
		return true
	}
	if retired {
		http.Error(w, documentRetiredCode+": the document was retired; it takes no new text, and its versions stay readable", http.StatusConflict)
	}
	return retired
}

// documentRetiredCode is the code of the socket's refusal of a retired document (refuseRetired),
// which BlockReadiness answers as that refusal.
const documentRetiredCode = "DOCUMENT_RETIRED"

func documentNotFound(w http.ResponseWriter) {
	http.Error(w, "document not found", http.StatusNotFound)
}

func (s *Service) RefuseHiddenDocument(w http.ResponseWriter) {
	if s.hostname != "" {
		w.Header().Set(ProcessHeader, s.hostname)
	}
	documentNotFound(w)
}

func refuseSignIn(w http.ResponseWriter, err error) {
	if errors.Is(err, identity.ErrSignInUnavailable) {
		identity.WriteError(w, err)
		return
	}
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

const ProcessHeader = "X-Dispatch-Process"

func (s *Service) ProcessName() string {
	return s.hostname
}

type processHeaderWriter struct {
	http.ResponseWriter
	line []byte
}

func (w *processHeaderWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	conn, buffered, err := hijacker.Hijack()
	if err != nil {
		return nil, nil, err
	}
	return &processHeaderConn{Conn: conn, line: w.line}, buffered, nil
}

func (w *processHeaderWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type processHeaderConn struct {
	net.Conn
	line []byte
}

func (c *processHeaderConn) Write(p []byte) (int, error) {
	line := c.line
	if line == nil {
		return c.Conn.Write(p)
	}
	c.line = nil
	status := bytes.Index(p, []byte("\r\n"))
	if status < 0 || !bytes.HasPrefix(p, []byte("HTTP/1.1 101 ")) {
		return c.Conn.Write(p)
	}
	status += len("\r\n")
	answer := slices.Concat(p[:status], line, p[status:])
	written, err := c.Conn.Write(answer)
	switch {
	case written <= status:
	case written < status+len(line):
		written = status
	default:
		written -= len(line)
	}
	return written, err
}

func (s *Service) admitDocument(ctx context.Context, room string) (withdraw func(), documentSince int, err error) {
	verdict, err := s.residentVerdict(ctx, room)
	if err != nil {
		return nil, 0, err
	}
	if verdict == verdictOutsideSchema {
		return nil, 0, ErrDocOutsideSchema
	}
	tree, loaded, err := s.loadTree(ctx, room)
	rendered := admissionRendering{tree: tree}
	if err == nil && tree != nil && verdict != verdictInsideSchema {
		if s.admissionRendered != nil {
			s.admissionRendered(room)
		}
		var renderErr error
		rendered.rendering, renderErr = layoutRenderingOf(tree)
		if errors.Is(renderErr, ErrDocOutsideSchema) || errors.Is(renderErr, ErrDocNewerContent) {
			err = renderErr
		}
	}
	if err != nil {
		return nil, 0, err
	}
	documentSince = pmdoc.DocumentSince(tree)
	if loaded == nil {
		return func() {}, documentSince, nil
	}
	if len(loaded.guarded) > 0 {
		rendered = admissionRendering{}
	}
	return s.offerPreload(room, loaded, rendered), documentSince, nil
}

func (s *Service) offerPreload(room string, loaded *guardedLoadResult, rendered admissionRendering) (withdraw func()) {
	preload := &preloadedDocument{loaded: *loaded, rendered: rendered}
	state := s.lockState(room)
	resident := s.roomLoadedHere(room)
	var lost bool
	if !resident {
		_, lost = s.preloads.LoadOrStore(room, preload)
	}
	s.unlockState(room, state)
	if s.afterSocketPreload != nil {
		s.afterSocketPreload(room, &loaded.LoadResult)
	}
	if resident || lost {
		return func() {}
	}
	return func() {
		if s.preloads.CompareAndDelete(room, preload) {
			preload.release()
		}
	}
}

func (s *Service) authorize(r *http.Request) (websocket.ConnectionConfig, bool) {
	connection, _ := r.Context().Value(connectionContextKey{}).(*connectionState)
	if connection == nil {
		return websocket.ConnectionConfig{}, false
	}
	room := socketRoom(r)
	fleet, err := readSchemaFleet(r.Context(), s.queryFrom(r.Context()))
	if err != nil {
		s.log().Warn("dispatch: refuse a document socket: read the live server processes", "room", room, "error", err)
		return websocket.ConnectionConfig{}, false
	}
	query := r.URL.Query()
	key := schemaAdmissionKey{room: room, token: query.Get("schema_version")}
	page := schemaPageOf(query)
	state := s.lockState(room)
	if state.failed != nil {
		s.unlockState(room, state)
		return websocket.ConnectionConfig{}, false
	}
	open := state.issueOpenLocked(connection.issue)
	state.recordIssueLocked(connection.issue)
	admission := connection.admission
	admission.key = key
	admission.page = page
	admission.writable = admitsWriting(connection.caller, open, fleet, admission.page, admission.documentSince)
	connection.room = room
	connection.id = s.nextConnection.Add(1)
	connection.added = true
	s.registerConnectionLocked(state, connection.id, connection.caller.Actor, admission.writable)
	s.unlockState(room, state)
	s.schemaAdmissions.admit(admission)
	if s.srv.GetDoc(room) != nil {
		s.awarenessRelay.query(room)
	}
	return websocket.ConnectionConfig{ReadOnly: true, AwarenessWhileReadOnly: sharesPresenceReadOnly(connection)}, true
}

func sharesPresenceReadOnly(connection *connectionState) bool {
	return connection != nil && connection.caller.Actor.Kind != "user"
}

// admitsWriting is the rule of whether caller's page may write a document: a person's caller (kind
// "user", PersonCaller), with the document's issue open (issueOpenLocked) and the live fleet
// admitting the page beside the document's own since (schemaFleet.admits). Every other caller, a
// broker-issued token's session among them, is read-only. authorize decides each socket by it, and
// BlockReadiness answers it for the caller that asks before any socket opens.
func admitsWriting(caller SocketCaller, issueOpen bool, fleet schemaFleet, page schemaPage, documentSince int) bool {
	return caller.Actor.Kind == "user" && issueOpen && fleet.admits(page, documentSince)
}

// issueOpenLocked is whether the issue of a socket admitted on read is open: read's answer, unless
// state records a close later than read began, which recordIssueLocked keeps over read. It records
// nothing. Its caller holds state.mu.
func (state *roomState) issueOpenLocked(read issueRead) bool {
	return read.open && (!read.at.Before(state.closedRead) || !state.closed)
}

func (s *Service) authorizeSchemaVersion(ctx context.Context, room, token string) (websocket.ConnectionConfig, error) {
	var admission *schemaAdmission
	connection, _ := ctx.Value(connectionContextKey{}).(*connectionState)
	if connection != nil {
		admission = connection.admission
	}
	return websocket.ConnectionConfig{
		ReadOnly:               !s.schemaAdmissions.writable(admission, room, token),
		AwarenessWhileReadOnly: sharesPresenceReadOnly(connection),
	}, nil
}

func (s *Service) requestCaller(r *http.Request) (SocketCaller, error) {
	if caller, handed := r.Context().Value(socketCallerContextKey{}).(SocketCaller); handed {
		return caller, nil
	}
	if s.identity == nil {
		return SocketCaller{}, errors.New("document identity required")
	}
	login, err := s.identity.Login(r)
	if err != nil {
		return SocketCaller{}, err
	}
	accesslog.Note(r.Context(), accesslog.KindUser, login)
	return PersonCaller(login), nil
}
