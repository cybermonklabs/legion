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
	"github.com/sjawhar/envoy/internal/dispatch/identity"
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

// CloseDocumentSockets closes every document socket this process holds, with the close code the
// browser reads as "the schema moved" (documentSchemaCloseCode), and answers how many it closed.
// The server runs it after an install that moved the schema it serves: a socket was admitted on
// the schema version its browser presented, against the schema this process served as it
// connected, and the fleet's re-check (RunSchemaAdmission) closes only a writable socket the live
// processes no longer admit, a live window later, so a socket kept open across a switch would be
// writing against types this process no longer holds. The browser reads the close, reads the
// document's text again and connects again presenting the schema it was built with, and that
// connection's admission (schemaFleet.admits) decides against the schema this process now serves.
//
// It counts the switch (schemaSwitches) before it closes anything, so a socket whose admission
// ran before the switch and which is held only after this has passed it sees the count move and
// is closed by its own ServeHTTP instead (refuseSwitchedAdmission). It runs on the installer's
// own goroutine and closes each socket by cancelling the socket's context, the one a re-check
// cancels too, which is the one way a close reaches a peer with a code of its own; the socket's
// own goroutine tears it down and forgets it.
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

// ServeHTTP serves the Hocuspocus-framed document websocket endpoint. Its caller is the one the
// request's context names, else the person its sign-in cookie names (resolveSocketCaller). A
// caller that does not resolve is refused 401, except a person whose lapsed confirmation the
// sign-in issuer could not renew (identity.ErrSignInUnavailable), who is still signed in and is
// refused 503 SIGNIN_UNAVAILABLE as every other route refuses them (identity.WriteError). A
// socket's admission resolves the caller and reads the document's issue once each, here, and hands
// both to ygo's authorization of the same request (authorize) on the connection's state; a warm
// room's schema verdict is the one its commit note recorded (residentVerdict), so admitting a
// socket to a warm room walks no rooms and renders nothing, and a cold one renders its document
// once (admitDocument).
//
// An earlier page's socket (webcaps.DocumentSocketIsEarlierPage) is refused 409 before its upgrade
// for a document deleted at least once, marked or restored, before the document's issue is read
// (refuseEarlierPage), so it is answered 409 and not the 404 a marked document answers. A socket is
// held to the document's count of deletes once the document is found live, before it takes any
// place (admitDeleteFence): a page with the capability that sends a count (the query's
// delete_count) below the document's, or none at a count above 0, is closed with
// documentDeletedCloseCode, and a malformed count is refused 400; a resident room instance that is
// behind the document's count, or that holds an update the store never will, is closed, and the
// socket with it, so that it connects again to a room loaded from the store. The socket's token
// step reads the count again (authorizeSchemaVersion).
//
// Before it loads anything the socket takes its places under the caps, a connection's
// (reserveConnection) and its room's (reserveRoom), and a socket that cannot take either is
// refused 503 before the upgrade. Each place is taken in the same step that checks the cap, so
// sockets that open at once never pass it, and each is a count, so the check walks no rooms. The
// socket holds both until it ends. The connection's place is the connection's count once
// authorize registers it, and removeConnection, which forgets the connection as the socket closes,
// ends it; a socket that ends unregistered - its admission or its authorization refused, its room's
// load failed or panicked - gives it back. The room's place the socket gives back however it ends,
// and a room ygo loaded keeps a place of its own until it unloads (releaseUnloadedRoom).
//
// A schema switch closes every socket this process holds (CloseDocumentSockets), and one that
// comes after a socket's admission read its document and before the socket is held is caught as
// the socket is held: the admission reads the count of switches first and again once the socket
// is held, and a count that moved closes it the same way (refuseSwitchedAdmission).
//
// A retired document takes no socket (refuseRetired), which the admission reads twice: first,
// before it reserves anything, so a browser that keeps coming back to a retired document costs a
// read and no load of the document; and again once the room is reserved and the socket held, the
// last step before ygo loads or joins the room, so a retirement that commits while the socket
// reserves its room and loads the document refuses it too.
//
// The room's name has to be the document's id as Dispatch writes it, lower case and hyphenated,
// and a name uuid.Parse takes in any other spelling - upper case, braced, a dash-free run of hex,
// urn:uuid:<id> - is refused below rather than rewritten. That is what makes one document one
// room, and therefore one lock: a durable write takes its lock on the room's own name
// (lockDocumentRoom) while the stream it appends to is keyed by the document's uuid
// (doc_updates.artifact_id), so two rooms of one id would be two editor states writing one
// stream, neither browser seeing the other's typing and the stored markdown ending as text that
// matched neither. Rewriting the name instead would admit a browser that cannot use what it was
// given: its client routes every frame by the name it asked for, so a connection answered under
// another name syncs nothing while holding a room's place. The rule holds for this endpoint
// alone - another transport, or another handler that reaches a room name by a path of its own,
// opens a room under whatever name it passes, and no code here can stop that.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	caller, checkWrite, signIn := s.resolveSocketCaller(r)
	if s.hostname != "" {
		w.Header().Set(ProcessHeader, s.hostname)
		w = &processHeaderWriter{ResponseWriter: w, line: []byte(ProcessHeader + ": " + s.hostname + "\r\n")}
	}
	room := socketRoom(r)
	if signIn != nil {
		refuseSignIn(w, signIn)
		return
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
	// The socket's admission lives on a context of its own: the answer to the Hocuspocus
	// token this socket sends is that admission and no other's (authorizeSchemaVersion), since two
	// sockets of one room can present one token, and cancelling that context with errSchemaRevoked
	// is how a re-check closes the socket (RunSchemaAdmission). That cancel, a schema switch's
	// (CloseDocumentSockets), or the request's own end (the API ends a socket whose credential has
	// ended) ends the socket on its connection before it returns: nothing more of the room goes
	// out but an admitted frame's remaining payload and any close frame; no message the page
	// completes comes in (socket_end.go).
	ctx, cancel := context.WithCancelCause(r.Context())
	defer cancel(nil)
	admission := &schemaAdmission{key: schemaAdmissionKey{room: room}, canWrite: checkWrite, cancel: cancel, end: newSocketEnd(ctx, r.Context())}
	// The socket is among the room's admissions before its first read of the document's delete
	// mark (refuseEarlierPage, readIssue), so a delete's close, which reads them once the mark has
	// committed (awaitClosedSockets), waits for every socket that can still join the room's
	// instance: one whose read came before the mark joins it, and is closed with its own code as it
	// joins (bindSocketLocked), and the close waits for that frame before the room's eviction ends
	// its connection. One whose read saw the mark is refused here, and its end releases the wait.
	// Its token, page and writable state are decided once ygo authorizes it (authorize).
	s.schemaAdmissions.admit(admission)
	defer s.schemaAdmissions.remove(admission)
	// An earlier page is refused for a document deleted at least once whatever its mark reads now,
	// so the refusal comes before the issue's read, which answers a marked document as not found:
	// the page keeps its editor on a 409 and stays offline, as it does on a 404.
	query := r.URL.Query()
	earlier := webcaps.DocumentSocketIsEarlierPage(query)
	var earlierDeletes int64
	if earlier {
		var refused bool
		if earlierDeletes, refused = s.refuseEarlierPage(w, r, room); refused {
			return
		}
	}
	issue, err := s.readIssue(r.Context(), s.queryFrom(r.Context()), room)
	if err != nil {
		documentNotFound(w)
		return
	}
	// A page that read the document at a lower count of deletes than the document's is closed with
	// documentDeletedCloseCode, and a room instance that is behind the document's count or holds an
	// update the store never will is closed and kept from the socket (admitDeleteFence), before
	// anything else is taken for it.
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
	// From here the socket reserves a room and joins the room's instance, so a close of the room
	// waits for it (closing). Before it the socket holds no room and joins none, and a close that
	// waited for it would wait out its whole bound (closeFrameWait) for a socket that cannot
	// reach the instance.
	admission.joining.Store(true)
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
	connection := &connectionState{caller: caller, issue: issue, admission: admission}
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

func refuseSignIn(w http.ResponseWriter, err error) {
	if errors.Is(err, identity.ErrSignInUnavailable) {
		identity.WriteError(w, err)
		return
	}
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

// ProcessHeader names, on every answer to a document socket's request and on its upgrade above
// all, the host name of the process serving it - the pod's name in production - so a check that
// opens sockets through a load balancer can record which process each one reached (plan D10).
const ProcessHeader = "X-Dispatch-Process"

// ProcessName is the host name ServeHTTP writes in ProcessHeader on its answers, "" when it writes
// none: the host would not say, or its name holds bytes a header cannot carry (New). The api
// package writes the same name on the answers it gives a document socket's request before the
// request reaches ServeHTTP, so one rule decides a name that cannot be used.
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

// Unwrap gives http.ResponseController the writer underneath.
func (w *processHeaderWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type processHeaderConn struct {
	net.Conn
	line []byte
}

// CloseWrite shuts the connection's write side alone (closeWrite).
func (c *processHeaderConn) CloseWrite() error { return closeWrite(c.Conn) }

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
	state.recordIssueLocked(connection.issue)
	open := connection.issue.open && !state.closed
	admission := connection.admission
	writable := connection.caller.Actor.Kind == "user" && !connection.caller.ReadOnly && open && fleet.admits(page, admission.documentSince)
	connection.room = room
	connection.id = s.nextConnection.Add(1)
	connection.added = true
	s.registerConnectionLocked(state, connection.id, connection.caller.Actor, writable)
	s.unlockState(room, state)
	s.schemaAdmissions.decide(admission, key, page, writable)
	// A failure that precedes this check refuses the upgrade. A later one finds the registered
	// admission and closes the socket as it joins.
	if s.liveInstance(room).deliveryFailure() != nil {
		return websocket.ConnectionConfig{}, false
	}
	// A reader joining a room already resident here asks the other processes for their readers'
	// awareness, so their cursors reach it at once; a room this join has yet to load asks once its
	// load finishes (awarenessRelay.RoomActivated), and the connection registered above is what
	// lets the answers in (holdsRoomForReaders).
	if s.srv.GetDoc(room) != nil {
		s.awarenessRelay.query(room)
	}
	return websocket.ConnectionConfig{ReadOnly: true, AwarenessWhileReadOnly: sharesPresenceReadOnly(connection)}, true
}

func sharesPresenceReadOnly(connection *connectionState) bool {
	return connection != nil && connection.caller.Actor.Kind != "user"
}

func (s *Service) authorizeSchemaVersion(ctx context.Context, room, token string) (websocket.ConnectionConfig, error) {
	connection, _ := ctx.Value(connectionContextKey{}).(*connectionState)
	admission := socketAdmissionOf(ctx)
	if admission == nil {
		return websocket.ConnectionConfig{ReadOnly: true}, nil
	}
	s.socketPause(ctx, room, SocketPauseBeforeToken)
	deletes, err := readLiveDeletes(ctx, s.queryFrom(ctx), room)
	s.socketPause(ctx, room, SocketPauseAfterTokenRead)
	if cause := admission.countClose(deletes, err); cause != nil && s.safeDeleteHooks.DeleteCountFenceOn() {
		admission.closeFor(cause)
		return websocket.ConnectionConfig{ReadOnly: true}, nil
	}
	return websocket.ConnectionConfig{
		ReadOnly:               !s.schemaAdmissions.writable(admission, room, token),
		AwarenessWhileReadOnly: sharesPresenceReadOnly(connection),
	}, nil
}
