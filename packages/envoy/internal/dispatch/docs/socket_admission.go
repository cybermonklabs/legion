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
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/webcaps"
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
	stored, err := s.persistence.historyHead(context.Background(), room)
	if err != nil || stored.head != int64(loaded.Version) || stored.generation != loaded.Generation {
		return guardedLoadResult{}, admissionRendering{}, false
	}
	return loaded, rendered, true
}

const (
	admissionBound    = 20 * time.Second
	boundWithLoadWait = loadWait + admissionBound
)

const documentSchemaCloseCode = contracts.DocumentSchemaCloseCode

const documentNewerContentCloseCode = contracts.DocumentNewerContentCloseCode

func (s *Service) refuseOutsideSchema(w http.ResponseWriter, r *http.Request, room string, cause error) {
	s.log().Warn("dispatch: refuse a document socket outside Proof schema; a replacement from markdown repairs it", "room", room, "error", LoggedError(cause))
	s.closeRefusedSocket(w, r, documentSchemaCloseCode, contracts.DocumentSchemaCloseReason)
}

func (s *Service) refuseNewerContent(w http.ResponseWriter, r *http.Request, room string, cause error) {
	s.log().Warn("dispatch: refuse a document socket holding an element this build cannot read; the provider reconnects", "room", room, "error", LoggedError(cause))
	s.closeRefusedSocket(w, r, documentNewerContentCloseCode, contracts.DocumentNewerContentCloseReason)
}

const refusedCloseTimeout = time.Second

func (s *Service) closeRefusedSocket(w http.ResponseWriter, r *http.Request, code int, reason string) {
	var upgrader gws.Upgrader
	connection, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	s.metered.sockets.Add(1)
	defer s.metered.sockets.Add(-1)
	defer connection.Close()
	closeWithin := s.srv.CloseFrameTimeout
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
	s.closeRefusedSocket(w, r, documentSchemaCloseCode, contracts.DocumentSchemaCloseReason)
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

// ServeHTTP admits a document socket for its resolved caller and the newest recorded issue
// state. Admission holds the room's record before reading the issue and rereads after a failed
// room hands that record over, so a wake handled during admission cannot be forgotten.
// The document's schema and delete-count fences also apply before the socket joins its room.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	caller, checkWrite, signIn := s.resolveSocketCaller(r)
	w = withUpgradeWriteBound(w)
	if s.hostname != "" {
		w.Header().Set(ProcessHeader, s.hostname)
		w = WithUpgradeHeader(w, r, ProcessHeader, s.hostname)
	}
	room := socketRoom(r)
	if signIn != nil {
		refuseSignIn(w, r, signIn)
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
	ctx, cancel := context.WithCancelCause(r.Context())
	defer cancel(nil)
	admission := &schemaAdmission{key: schemaAdmissionKey{room: room}, canWrite: checkWrite, cancel: cancel, end: newSocketEnd(ctx, r.Context())}
	s.schemaAdmissions.admit(admission)
	defer s.schemaAdmissions.remove(admission)
	query := r.URL.Query()
	if challenge, err := uuid.Parse(query.Get(documentMoveQuery)); err == nil && challenge.String() == query.Get(documentMoveQuery) {
		admission.moveChallenge = challenge.String()
	}
	earlier := webcaps.DocumentSocketIsEarlierPage(query)
	var earlierDeletes int64
	if earlier {
		var refused bool
		if earlierDeletes, refused = s.refuseEarlierPage(w, r, room); refused {
			return
		}
	}
	defer s.retireSettlementRoom(room)
	connection := &connectionState{caller: caller, admission: admission, held: s.holdForAdmission(room)}
	defer func() {
		s.releaseAdmission(room, connection.held)
		for _, held := range connection.previousHolds {
			s.releaseAdmission(room, held)
		}
	}()
	issue, err := s.readIssue(r.Context(), s.queryFrom(r.Context()), room)
	if err != nil {
		documentNotFound(w)
		return
	}
	connection.issue = issue
	s.issueSeams.beforeSocketRecord(room)
	held := connection.held
	held.mu.Lock()
	held.recordIssueLocked(issue)
	s.unlockState(room, held)
	deletes, refused := s.admitDeleteFence(w, r, query, room, earlier, earlierDeletes)
	if refused {
		return
	}
	if s.refuseRetired(w, r, room) {
		return
	}
	if err := s.awaitRoomRecovery(r.Context(), room); err != nil {
		http.Error(w, ErrServiceUnavailable.Error(), http.StatusServiceUnavailable)
		return
	}
	admission.joining.Store(true)
	if err := s.awaitRoomRetirement(r.Context(), room); err != nil {
		http.Error(w, ErrServiceUnavailable.Error(), http.StatusServiceUnavailable)
		return
	}
	if !s.reserveConnection() {
		s.refuseBusy(w, r, room, unreadCharge)
		return
	}
	httpanswer.DeclareReadBound(w, boundWithLoadWait)
	charge, fits, err := s.reserveRoom(r.Context(), room)
	if !fits {
		s.releaseConnection()
		if err != nil {
			http.Error(w, ErrServiceUnavailable.Error(), http.StatusServiceUnavailable)
			return
		}
		s.refuseBusy(w, r, room, charge)
		return
	}
	httpanswer.DeclareReadBound(w, admissionBound)
	admission.earlierPage, admission.deletes = earlier, deletes
	defer func() {
		s.schemaAdmissions.remove(connection.admission)
		s.hooks.endAnswers(room, connection.admission)
		s.releaseRoom(room)
		if connection.added {
			s.removeConnection(connection.room, connection.id)
		} else {
			s.releaseConnection()
		}
	}()
	s.serviceSeams.runAfterSocketIssueRead(room)
	switches := s.schemaSwitches.Load()
	withdraw, liveSince, err := s.admitDocument(ctx, room)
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
	connection.admission.liveSince = liveSince
	ctx = context.WithValue(ctx, connectionContextKey{}, connection)
	s.serviceSeams.runAfterSocketAdmitted(room)
	defer s.holdDocumentSocket(cancel)()
	if s.schemaSwitches.Load() != switches {
		s.refuseSwitchedAdmission(w, r, room)
		return
	}
	if s.refuseRetired(w, r, room) {
		return
	}
	connection.page = &pageAwareness{relay: s.awarenessRelay, room: room}
	writer := &awarenessLimitWriter{ResponseWriter: w, room: room, logger: s.logger, end: connection.admission.end,
		sockets: &s.metered.sockets, received: &connection.received, page: connection.page, moves: &connection.moveRecords}
	defer func() {
		if writer.hijacked {
			s.metered.sockets.Add(-1)
		}
	}()
	defer connection.page.leave()
	r = r.WithContext(ctx)
	config, admitted := s.authorize(r)
	if !admitted {
		http.Error(w, ErrServiceUnavailable.Error(), http.StatusServiceUnavailable)
		return
	}
	connection.config = config
	s.srv.ServeHTTP(writer, r)
}

func (s *Service) refuseRetired(w http.ResponseWriter, r *http.Request, room string) bool {
	retired, err := documentRetired(r.Context(), s.queryFrom(r.Context()), room)
	if err != nil {
		documentNotFound(w)
		return true
	}
	if retired {
		http.Error(w, "DOCUMENT_RETIRED: the document was retired; it takes no new text, and its versions stay readable", http.StatusConflict)
	}
	return retired
}

func documentNotFound(w http.ResponseWriter) {
	http.Error(w, "document not found", http.StatusNotFound)
}

// RefuseHiddenDocument gives an inaccessible room the same 404 and process header as a
// nonexistent room, without serving the room.
func (s *Service) RefuseHiddenDocument(w http.ResponseWriter) {
	if s.hostname != "" {
		w.Header().Set(ProcessHeader, s.hostname)
	}
	documentNotFound(w)
}

func refuseSignIn(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, identity.ErrSignInUnavailable) {
		identity.WriteError(w, r, refusalform.V1, err)
		return
	}
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

const ProcessHeader = "X-Dispatch-Process"

func (s *Service) ProcessName() string {
	return s.hostname
}

// WithUpgradeHeader is w with the header field name: value written into the 101 of the socket r
// upgrades, and w itself for any other request. An upgrade writes its 101 to the connection it
// takes over, with the header it is handed and not w's header map (ygo hands none), so a field the
// answer names on that map reaches a socket's 101 only through such a writer.
func WithUpgradeHeader(w http.ResponseWriter, r *http.Request, name, value string) http.ResponseWriter {
	if !gws.IsWebSocketUpgrade(r) {
		return w
	}
	return &upgradeHeaderWriter{ResponseWriter: w, line: []byte(name + ": " + value + "\r\n")}
}

type upgradeHeaderWriter struct {
	http.ResponseWriter
	line []byte
}

func (w *upgradeHeaderWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, buffered, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	return UpgradeLineConn(conn, w.line), buffered, nil
}

func (w *upgradeHeaderWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type upgradeHeaderConn struct {
	net.Conn
	line []byte
}

// CloseWrite shuts the connection's write side alone (closeWrite).
func (c *upgradeHeaderConn) CloseWrite() error { return closeWrite(c.Conn) }

func (c *upgradeHeaderConn) Write(p []byte) (int, error) {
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

// UpgradeWriteWait bounds the write of a socket's 101 Switching Protocols: the document socket's,
// through withUpgradeWriteBound, and the live socket's, whose upgrader takes it as its
// HandshakeTimeout. An upgrade writes its 101 once it has taken the connection over, past net/http's
// write deadline, so a page that stops reading holds its handler in that write without one.
const UpgradeWriteWait = 10 * time.Second

func withUpgradeWriteBound(w http.ResponseWriter) http.ResponseWriter {
	return &upgradeWriteBoundWriter{ResponseWriter: w}
}

type upgradeWriteBoundWriter struct {
	http.ResponseWriter
}

func (w *upgradeWriteBoundWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, buffered, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	return &upgradeWriteBoundConn{Conn: conn}, buffered, nil
}

func (w *upgradeWriteBoundWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type upgradeWriteBoundConn struct {
	net.Conn
	upgraded bool
}

// CloseWrite shuts the connection's write side alone (closeWrite).
func (c *upgradeWriteBoundConn) CloseWrite() error { return closeWrite(c.Conn) }

func (c *upgradeWriteBoundConn) Write(p []byte) (int, error) {
	if c.upgraded {
		return c.Conn.Write(p)
	}
	c.upgraded = true
	if err := c.SetWriteDeadline(time.Now().Add(UpgradeWriteWait)); err != nil {
		return 0, err
	}
	written, err := c.Conn.Write(p)
	if cleared := c.SetWriteDeadline(time.Time{}); err == nil {
		err = cleared
	}
	return written, err
}

// UpgradeLineConn is conn with line, one header line ending in "\r\n", added after the status line
// of the websocket upgrade's answer, which is the first write made on it. It is for a writer whose
// Hijack hands the connection to an upgrader that reads no header of the writer's
// (upgradeHeaderWriter here, and the caller header's in internal/dispatch/api).
func UpgradeLineConn(conn net.Conn, line []byte) net.Conn {
	return &upgradeHeaderConn{Conn: conn, line: line}
}

type admittedDocument struct {
	rendered  admissionRendering
	loaded    *guardedLoadResult
	liveSince int
}

func (s *Service) admitDocument(ctx context.Context, room string) (withdraw func(), liveSince int, err error) {
	if err := s.catchUpForPage(ctx, room); err != nil {
		return nil, 0, err
	}
	admitted, err := underOneSchema(ctx, func(ctx context.Context, schema pmdoc.Schema) (admittedDocument, error) {
		return s.admitUnder(ctx, room, schema)
	})
	if err != nil {
		return nil, 0, err
	}
	if admitted.loaded == nil {
		return func() {}, admitted.liveSince, nil
	}
	return s.offerPreload(room, admitted.loaded, admitted.rendered), admitted.liveSince, nil
}

func (s *Service) catchUpForPage(ctx context.Context, room string) error {
	live, stored, err := s.residentRoomAndHead(ctx, room)
	if err != nil || live == nil || s.roomHoldsHead(live, stored) {
		return err
	}
	wait, cancel := s.clock.WithTimeout(ctx, openRoomWait)
	defer cancel()
	rooms, err := s.store.Pool.Rooms()
	var outcome catchUpOutcome
	if err == nil {
		outcome, err = s.catchUpRoomFromPool(wait, wait, rooms, room, live)
	}
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		s.log().Warn("dispatch: a page joins its document before the document took every stored update", "room", room, "error", LoggedError(err))
		s.catchUps.request(room, catchUpAsked)
	case outcome == catchUpReplaced:
		s.catchUps.closeReplaced(wait, room, live, catchUpAsked)
	}
	return nil
}

func (s *Service) admitUnder(ctx context.Context, room string, schema pmdoc.Schema) (admittedDocument, error) {
	verdict, err := s.residentVerdict(ctx, room)
	if err != nil {
		return admittedDocument{}, err
	}
	if verdict == verdictOutsideSchema {
		return admittedDocument{}, ErrDocOutsideSchema
	}
	tree, loaded, err := s.loadTree(ctx, room)
	rendered := admissionRendering{tree: tree}
	if err == nil && tree != nil && verdict != verdictInsideSchema {
		s.serviceSeams.runAdmissionRendered(room)
		var renderErr error
		rendered.rendering, renderErr = layoutRenderingOf(schema, tree)
		if errors.Is(renderErr, ErrDocOutsideSchema) || errors.Is(renderErr, ErrDocNewerContent) {
			err = renderErr
		}
	}
	if moved := schemaMovedFrom(schema); moved != nil {
		return admittedDocument{}, moved
	}
	if err != nil {
		return admittedDocument{}, err
	}
	if loaded != nil && len(loaded.guarded) > 0 {
		rendered = admissionRendering{}
	}
	return admittedDocument{rendered: rendered, loaded: loaded, liveSince: pmdoc.LiveDocumentSince(tree)}, nil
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
	s.serviceSeams.runAfterSocketPreload(room, loaded)
	if resident || lost {
		return func() {}
	}
	return func() {
		if s.preloads.CompareAndDelete(room, preload) {
			preload.release()
		}
	}
}

func admittedConfig(r *http.Request) (websocket.ConnectionConfig, bool) {
	connection, _ := r.Context().Value(connectionContextKey{}).(*connectionState)
	if connection == nil {
		return websocket.ConnectionConfig{}, false
	}
	return connection.config, true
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
	var state *roomState
	for {
		state = s.lockState(room)
		if state.failed != nil {
			s.unlockState(room, state)
			return websocket.ConnectionConfig{}, false
		}
		if state == connection.held {
			break
		}
		state.admitting++
		connection.previousHolds = append(connection.previousHolds, connection.held)
		connection.held = state
		s.unlockState(room, state)
		connection.issue, err = s.readIssue(r.Context(), s.queryFrom(r.Context()), room)
		if err != nil {
			return websocket.ConnectionConfig{}, false
		}
		s.issueSeams.beforeSocketRecord(room)
	}
	state.recordIssueLocked(connection.issue)
	open := !state.closed
	admission := connection.admission
	mayWrite := connection.caller.Actor.Kind == "user" && !connection.caller.ReadOnly && open
	admitted := fleet.admits(page, admission.liveSince)
	writable := mayWrite && admitted
	connection.room = room
	connection.id = s.nextConnection.Add(1)
	connection.added = true
	s.registerConnectionLocked(state, connection.id, connection.caller.Actor, writable, open, admission.cancel)
	s.unlockState(room, state)
	s.schemaAdmissions.decide(admission, key, page, writable, mayWrite && !admitted)
	if s.liveInstance(room).deliveryFailure() != nil {
		return websocket.ConnectionConfig{}, false
	}
	if s.srv.GetDoc(room) != nil {
		s.awarenessRelay.query(room)
	}
	config := websocket.ConnectionConfig{ReadOnly: true, AwarenessWhileReadOnly: sharesPresenceReadOnly(connection)}
	connection.page.admits(config)
	return config, true
}

func sharesPresenceReadOnly(connection *connectionState) bool {
	return connection != nil && connection.caller.Actor.Kind != "user"
}

func (s *Service) authorizeSchemaVersion(ctx context.Context, room, token string) (config websocket.ConnectionConfig, err error) {
	connection, _ := ctx.Value(connectionContextKey{}).(*connectionState)
	admission := socketAdmissionOf(ctx)
	if admission == nil {
		return websocket.ConnectionConfig{ReadOnly: true}, nil
	}
	defer func() { connection.page.admits(config) }()
	s.pauseBeforeToken(ctx, room)
	q := s.queryFrom(ctx)
	deletes, err := readLiveDeletes(ctx, q, room)
	s.pauseAfterTokenRead(ctx, room)
	if cause := admission.countClose(deletes, err); cause != nil && s.safeDeleteHooks.DeleteCountFenceOn() {
		admission.closeFor(cause)
		s.schemaAdmissions.answered(admission, false)
		return websocket.ConnectionConfig{ReadOnly: true}, nil
	}
	var moves *moveRecordQueue
	var moveReady bool
	if admission.moveChallenge != "" {
		moves = &connection.moveRecords
		if s.schemaAdmissions.writable(admission, room, token) {
			moveReady = s.moveArchiveReady(ctx, q)
		}
	}
	writable := s.schemaAdmissions.authenticate(admission, schemaAdmissionKey{room: room, token: token}, moves, moveReady)
	config = websocket.ConnectionConfig{
		ReadOnly:               !writable,
		AwarenessWhileReadOnly: sharesPresenceReadOnly(connection),
	}
	if writable && moveReady {
		config.AuthenticatedStateless = documentMoveCapability + admission.moveChallenge
		if connection.moveRecords.historyRequested.Swap(false) {
			config.AuthenticatedStateless = s.moveHistoryStateless(ctx, room, admission.moveChallenge)
			admission.moveHistoryReply.Store(true)
		}
	}
	return config, nil
}
