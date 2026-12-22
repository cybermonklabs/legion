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

// admissionRendering is what a document socket's admission check made of the state it read: the
// tree it read from that state, and the rendering it made of that tree (layoutRendering: the
// markdown, its block offsets and its pmdoc.Layout). The two travel together from the check to the
// room's load, which takes them in place of reading and rendering the room again
// (onLoadDocument), so they are one value at every hop between (preloadedDocument, roomLoad,
// takePreload, offerPreload). A room's load renders the room itself unless it has both: a check
// that read no tree, and one whose render failed for a reason other than the schema, each leave
// one of them nil.
type admissionRendering struct {
	tree      *pmdoc.Node
	rendering *layoutRendering
}

// preloadedDocument is the durable state a document socket's admission check decoded, kept for the
// load ygo makes of the room next (servicePersistenceAdapter.LoadDoc), so a cold connection reads
// and decodes the history once, and what that check made of that state (admissionRendering), which
// the room's load takes in place of reading and rendering the room again (onLoadDocument) and
// keeps as the room's first rendering (keepRendering), so a cold connection renders the document
// once too. The map holds the first socket's offer of a room
// (offerPreload): a socket whose offer loses keeps no reference to its own, and an entry ends at
// the room's load whether or not that load took it - the load takes it (takePreload) or, for one
// offered while it ran, sweeps it (onLoadDocument), and an offer made once the room is loaded here
// is not stored at all - so no entry outlasts the room's load by the socket's whole lifetime.
type preloadedDocument struct {
	loaded   guardedLoadResult
	rendered admissionRendering
}

// release empties the preload and returns what it held, so a socket whose withdraw closure still
// points at it keeps neither the loaded history nor its admission rendering alive.
func (p *preloadedDocument) release() (guardedLoadResult, admissionRendering) {
	loaded, rendered := p.loaded, p.rendered
	p.loaded, p.rendered = guardedLoadResult{}, admissionRendering{}
	return loaded, rendered
}

// takePreload is the update a socket's admission check loaded for room, with what that check read
// and rendered of it (admissionRendering, whose rendering is nil for an empty history), while the
// durable head is still the one it loaded: every write that changes a document's stored state
// raises its head (an append, a rebuild), and compaction keeps both the head and the state. The
// head is read from the store, one query. A stale or absent preload is no answer, and the caller
// loads the room itself. Either way the entry gives up the state it held, and no preload outlives
// this load of the room: one offered while the load runs is swept where the load records itself
// (onLoadDocument), and one offered after is not stored (offerPreload).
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

// documentSchemaCloseCode closes a document websocket whose room is outside the Proof schema
// (DOCUMENT_SCHEMA_CLOSE_CODE in packages/contracts), which the dashboard reads as the document's
// repair state rather than as a dropped connection to retry: it drops its copy of the document and
// reads the document again before it reconnects. It also closes a browser that hands back the
// history a rebuild of its document replaced (refuseRetiredClients), which needs exactly that: a
// fresh copy of the rebuilt document.
const documentSchemaCloseCode = contracts.DocumentSchemaCloseCode

// documentNewerContentCloseCode closes a document websocket whose room holds an element this
// build does not know (DOCUMENT_NEWER_CONTENT_CLOSE_CODE in packages/contracts). A newer build
// wrote it while two builds serve one database, and a browser editor would drop it and write the
// result back. In the pinned @hocuspocus/provider 2.15, onClose
// (packages/proof-editor/node_modules/@hocuspocus/provider/src/HocuspocusProviderWebsocket.ts:483-545)
// stops reconnecting only on 4401 and 1009, which set shouldConnect to false, and on 4403, where
// it returns before it reconnects unless the provider is quiet. A socket closed before any message
// rejects its connection attempt, which the provider retries with its backoff (:265-288). So it
// reconnects on this code, and a later attempt can reach a build that reads the document.
const documentNewerContentCloseCode = contracts.DocumentNewerContentCloseCode

// refuseOutsideSchema completes the upgrade only to close it with documentSchemaCloseCode before
// anything of the document is sent: a browser reads a close code, never the status of a refused
// upgrade. The refusal is logged to the service's logger (s.log).
func (s *Service) refuseOutsideSchema(w http.ResponseWriter, r *http.Request, room string, cause error) {
	s.log().Warn("dispatch: refuse a document socket outside Proof schema; a replacement from markdown repairs it", "room", room, "error", LoggedError(cause))
	closeRefusedSocket(w, r, documentSchemaCloseCode, contracts.DocumentSchemaCloseReason, s.srv.CloseFrameTimeout)
}

// refuseNewerContent completes the upgrade only to close it with documentNewerContentCloseCode
// before anything of the document is sent, and logs the refusal to the service's logger (s.log).
func (s *Service) refuseNewerContent(w http.ResponseWriter, r *http.Request, room string, cause error) {
	s.log().Warn("dispatch: refuse a document socket holding an element this build cannot read; the provider reconnects", "room", room, "error", LoggedError(cause))
	closeRefusedSocket(w, r, documentNewerContentCloseCode, contracts.DocumentNewerContentCloseReason, s.srv.CloseFrameTimeout)
}

// refusedCloseTimeout is how long a refused socket's close, and the read of the client's close in
// reply, may take where the service's close-frame span is ygo's default (Deps.CloseFrameDeadline
// left zero, as production leaves it).
const refusedCloseTimeout = time.Second

// closeRefusedSocket completes the upgrade only to close it with code and reason. The zero
// upgrader keeps the same-origin rule ygo's own upgrade applies with no AllowedOrigins
// configured. closeWithin, the service's srv.CloseFrameTimeout, bounds the close frame's write
// and the read of the client's close in reply, read as ygo reads that field for its own close:
// zero or less, production's, is refusedCloseTimeout, and any other span ends both that long
// after the upgrade, so a test that hands its give-up gets its close however slow the machine.
func closeRefusedSocket(w http.ResponseWriter, r *http.Request, code int, reason string, closeWithin time.Duration) {
	var upgrader gws.Upgrader
	connection, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return // the upgrader has answered the request
	}
	defer connection.Close()
	if closeWithin <= 0 {
		closeWithin = refusedCloseTimeout
	}
	deadline := time.Now().Add(closeWithin)
	if err := connection.WriteControl(gws.CloseMessage, gws.FormatCloseMessage(code, reason), deadline); err != nil {
		return
	}
	// The client's close in reply completes the handshake; whatever it sent before that is
	// discarded unread.
	_ = connection.SetReadDeadline(deadline)
	for {
		if _, _, err := connection.NextReader(); err != nil {
			return
		}
	}
}

// schemaSwitchClose is what a document socket's context is cancelled with when the schema this
// process serves moves under it (CloseDocumentSockets). ygo's ServeHTTP reads CloseCode off the
// cancel cause and sends that close frame before it closes the socket, so the browser reads the
// code it already reads for a room outside the schema: read the document's text again and
// connect again, where admission decides afresh.
type schemaSwitchClose struct{ reason string }

func (c schemaSwitchClose) Error() string { return c.reason }

func (c schemaSwitchClose) CloseCode() (int, string) {
	return documentSchemaCloseCode, contracts.DocumentSchemaCloseReason
}

// holdDocumentSocket records a live document socket, so the schema switch can close it, and
// returns what the socket's end runs to forget it. The key is the record's own address, so two
// sockets of one room are two records.
func (s *Service) holdDocumentSocket(close context.CancelCauseFunc) (release func()) {
	held := &close
	s.documentSockets.Store(held, close)
	return func() { s.documentSockets.Delete(held) }
}

// refuseSwitchedAdmission closes a socket whose admission a schema switch overtook: the switch
// came after its admission read the document against the installed schema and before the socket
// was held where the switch closes it (ServeHTTP), so the switch's own close missed it. It is the
// close the switch gives the sockets it holds, so the browser reads it the one way it reads that
// code: it admits the document again, against the schema installed now. The close is logged to
// the service's logger (s.log).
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
		// holdDocumentSocket is the one writer of this map and stores a
		// context.CancelCauseFunc every time, so the value is one.
		value.(context.CancelCauseFunc)(schemaSwitchClose{reason: reason})
		closed++
		return true
	})
	s.log().Info("dispatch: closed the document sockets of a schema this process no longer serves",
		"sockets", closed, "reason", reason)
	return closed
}

// socketRoom is the document a socket request names: its route's room, else its path's last
// segment.
func socketRoom(r *http.Request) string {
	if room := r.PathValue("room"); room != "" {
		return room
	}
	return path.Base(r.URL.Path)
}

// SocketCaller is the caller of a document socket as the api package decided it before the request
// reached the document service: who the connection is. The api package resolves the request's
// credential - a person's sign-in, or an access token the secrets broker issued under DPoP, whose
// proof is spent once it is read and so cannot be read a second time here - judges the room's
// project for that credential (api.seenDocumentSocket), and hands the answer on the request's
// context (WithSocketCaller); the document service takes it as it is (requestCaller).
//
// Only a person's caller (kind "user", PersonCaller) may write through its connection, and only
// where the document service's own conditions let it (authorize). Every other caller, the session
// a broker-issued token names among them, and the zero value, is read-only for the connection's
// whole life, its token message included: a program writes a document through the edits API
// (POST /api/v1/artifacts/{id}/edits), the one write path that holds every document rule.
type SocketCaller struct {
	// Actor is who the connection is: the room registers the connection as it. A person's sign-in
	// is the person (kind "user", Proven); a broker-issued token is the session it names, with the
	// owner, Proven and Act an API write with the same token records.
	Actor model.Actor
}

type socketCallerContextKey struct{}

// WithSocketCaller is ctx carrying caller, the caller the api package decided for the document
// socket a request opens, for ServeHTTP to take in place of resolving one itself.
func WithSocketCaller(ctx context.Context, caller SocketCaller) context.Context {
	return context.WithValue(ctx, socketCallerContextKey{}, caller)
}

// PersonCaller is the caller a person's sign-in is: the person (kind "user"), Proven, since the
// credential proved the login, who may write wherever the document service's own conditions let
// the socket write (authorize). It is the caller the api package hands for a socket a sign-in
// opens, and the one requestCaller takes from the identity service when none is handed.
func PersonCaller(login string) SocketCaller {
	return SocketCaller{Actor: model.Actor{Kind: "user", ID: login, Proven: true}}
}

// ServeHTTP serves the Hocuspocus-framed document websocket endpoint. Its caller is the one the
// api package decided and handed on the request (SocketCaller), and with none handed the person
// the identity service resolves (requestCaller). A request the identity service resolves to nobody
// is refused 401, except a person whose lapsed confirmation the sign-in issuer could not renew
// (identity.ErrSignInUnavailable), who is still signed in and is refused 503 SIGNIN_UNAVAILABLE as
// every other route refuses them (identity.WriteError). A socket's admission takes the caller and
// reads the document's issue once each, here, and hands both to ygo's authorization of the same
// request (authorize) on the connection's state; a warm room's schema verdict is the one its
// commit note recorded (residentVerdict), so admitting a socket to a warm room walks no rooms and
// renders nothing, and a cold one renders its document once (admitDocument).
//
// A socket is held to the document's count of deletes once the document is found live, before it
// takes any place (admitDeleteFence): a page that sends a count (the query's delete_count) below
// the document's is closed with documentDeletedCloseCode, a malformed one is refused 400, and a
// page that sends none is admitted as before; a resident room instance that is behind the
// document's count, or that holds an update the store never will, is closed, and the socket with
// it, so that it connects again to a room loaded from the store.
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
	id, err := uuid.Parse(room)
	if err != nil {
		documentNotFound(w)
		return
	}
	if id.String() != room {
		http.Error(w, "document not found: a document's address is its id as Dispatch writes it, lower case with dashes, here "+id.String(), http.StatusNotFound)
		return
	}
	// A document an earlier build's delete marked reads as one whose row has gone (issueOpen), so
	// no room of it opens here: its browser is answered not found.
	issue, err := s.readIssue(r.Context(), s.queryFrom(r.Context()), room)
	if err != nil {
		documentNotFound(w)
		return
	}
	// A document an earlier build's delete marked was answered not found just above. A browser's
	// WebSocket does not expose the status of a refused upgrade, so the page sees a socket that
	// failed to open and its provider reconnects; the page learns of the delete from its read of
	// the document's text (410 ARTIFACT_DELETED) or from the event. A page that read the document
	// at a lower count of deletes than the document's is closed with documentDeletedCloseCode, and
	// a room instance that is behind the document's count or holds an update the store never will
	// is closed and kept from the socket (admitDeleteFence), before anything else is taken for it.
	if s.admitDeleteFence(w, r, room) {
		return
	}
	// A retired document takes no new text (RetireDocument), so no socket opens on it: its
	// retirement closed every room of it, and a browser that comes back is refused here, before
	// anything reserves a room for it.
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
	// Last of all, once the socket has let go of everything it held on the room's record: the
	// settlement its browser's departure ran (settleLastPeer) may have loaded a room of its own,
	// which is retired if nothing has taken it up (retireSettlementRoom).
	defer s.retireSettlementRoom(room)
	// The socket's admission lives on a context of its own: the answer to the Hocuspocus
	// token this socket sends is that admission and no other's (authorizeSchemaVersion), since two
	// sockets of one room can present one token, and cancelling that context with errSchemaRevoked
	// or errStaleAdmission is how a re-check or a raise of the room's read version closes the
	// socket (RunSchemaAdmission, revokeBelow). That cancel, a schema switch's
	// (CloseDocumentSockets), or the request's own end (the API ends a socket whose credential has
	// ended) ends the socket on its connection before it returns: nothing more of the room goes
	// out but an admitted frame's remaining payload and any close frame; no message the page
	// completes comes in (socket_end.go).
	ctx, cancel := context.WithCancelCause(r.Context())
	defer cancel(nil)
	connection := &connectionState{caller: caller, issue: issue, admission: &schemaAdmission{cancel: cancel, end: newSocketEnd(ctx, r.Context())}}
	// The admission is registered with what its page presents before the admission below reads the
	// document, so a commit that raises the room's read version after that read revokes it
	// (revokeBelow).
	query := r.URL.Query()
	connection.admission.key = schemaAdmissionKey{room: room, token: query.Get("schema_version")}
	connection.admission.page = schemaPageOf(query)
	s.schemaAdmissions.admit(connection.admission)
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
	withdraw, documentSince, err := s.admitDocument(ctx, room, connection.admission.page.version)
	if err == nil {
		defer withdraw()
	}
	if s.refuseStaleAdmission(w, r, ctx) {
		return
	}
	var below belowReadVersion
	if errors.As(err, &below) {
		s.refuseBelowReadVersion(w, r, room, caller.Actor, below)
		return
	}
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
	s.schemaAdmissions.read(connection.admission, documentSince)
	ctx = context.WithValue(ctx, connectionContextKey{}, connection)
	if s.afterSocketAdmitted != nil {
		s.afterSocketAdmitted(room)
	}
	// The schema switch ends every socket this process holds on a schema it no longer serves
	// through the same context a re-check closes it by, with a cause of its own
	// (CloseDocumentSockets). ygo closes the peer when this context ends, with the close code
	// the cause names.
	defer s.holdDocumentSocket(cancel)()
	// A switch counted since the admission read the document was decided against a schema this
	// process may no longer serve, and its close ran before this socket was held, or ran while
	// it was being held: either way this socket is closed here, before ygo sends any of it.
	if s.schemaSwitches.Load() != switches {
		s.refuseSwitchedAdmission(w, r, room)
		return
	}
	// The retirement is read again here, once the room is reserved and the socket held, as the last
	// step before ygo loads or joins the room: a retirement that committed after the read above,
	// while this socket took its places and loaded the document, refuses it as that read would
	// have. One that commits after this read closes the room once ygo has handed it out
	// (documentRemoved, which closes a room GetDoc answers, so not one ygo is still loading). A
	// room whose retirement it missed takes no version of the retired document: settlement writes
	// none (settlement.commitVersion), and the room's text is kept in its stored updates.
	if s.refuseRetired(w, r, room) {
		return
	}
	// A raise of the room's read version since the admission read the document revoked this
	// socket: it is closed with that cause's code here, and one revoked from here to ygo's
	// authorization is served by ygo, which closes it with the same code (authorize).
	if s.refuseStaleAdmission(w, r, ctx) {
		return
	}
	// The awareness clients the socket's peer may announce are bounded before ygo reads its
	// frames (awareness_limit.go), and the socket's end is kept on the same connection, in both
	// directions (socket_end.go).
	s.srv.ServeHTTP(&awarenessLimitWriter{ResponseWriter: w, room: room, logger: s.logger, end: connection.admission.end}, r.WithContext(ctx))
}

// refuseStaleAdmission closes a socket whose admission a raise of the document's read version
// revoked (revokeBelow) before ygo serves it, with that cause's code, DOC_ADMISSION_REVOKED, on
// which the provider reconnects, and answers whether it closed it. ygo's authorization would
// answer such a socket 401 before the upgrade, since its read of the live server processes runs on
// the socket's ended context, and a browser reads no status of a refused upgrade.
func (s *Service) refuseStaleAdmission(w http.ResponseWriter, r *http.Request, ctx context.Context) bool {
	if !errors.Is(context.Cause(ctx), errStaleAdmission) {
		return false
	}
	closeRefusedSocket(w, r, contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason, s.srv.CloseFrameTimeout)
	return true
}

// belowReadVersion is admitDocument's refusal of a page whose schema version is below the
// document's read version: content, the highest since among the content shapes the tree it read
// holds, or floor, the document's stored read floor, whichever is higher.
type belowReadVersion struct {
	page, content, floor int
}

func (b belowReadVersion) Error() string {
	return fmt.Sprintf("a page reading schema version %d is below the document's read version: its content shapes are read from %d and its stored read floor is %d", b.page, b.content, b.floor)
}

// refuseBelowReadVersion completes the upgrade only to close it with documentNewerContentCloseCode,
// as refuseNewerContent does, before anything of the document is sent, and logs the refusal once,
// apart from refuseNewerContent's line, so a run records which of the two refused the page. The
// connection has no id before authorize, so the line names none.
func (s *Service) refuseBelowReadVersion(w http.ResponseWriter, r *http.Request, room string, actor model.Actor, below belowReadVersion) {
	s.log().Info("dispatch: refuse a page below the document's read version",
		"room", room, "actor", actor, "schema_version", below.page, "content_since", below.content, "read_floor", below.floor)
	closeRefusedSocket(w, r, documentNewerContentCloseCode, contracts.DocumentNewerContentCloseReason, s.srv.CloseFrameTimeout)
}

// refuseRetired refuses a socket to room 409 DOCUMENT_RETIRED while the document is retired
// (RetireDocument, documentRetired), before the upgrade, and answers whether it refused it. A read
// that fails refuses it 404, as a document the admission cannot read is.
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

// RefuseHiddenDocument answers a document socket's request for a document whose project the
// socket's caller does not read as ServeHTTP answers a room no document has: 404 with the same body
// and the same process header (ProcessHeader), so the two cannot be told apart. The API calls it
// once its check of the document's project refuses the caller (seenDocumentSocket), before the
// service reads anything of the room.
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

// processHeaderWriter puts its line, ProcessHeader's, on a websocket upgrade made through it. The
// upgrader (gorilla/websocket, which ygo's ServeHTTP and refuseOutsideSchema both use) takes the
// connection and writes its 101 answer on it in one write, reading no header of the writer's, and
// ygo passes it none of its own; so the connection this Hijack hands out adds the line to that
// first write, right after its status line. Every other answer carries the header the ordinary
// way (ServeHTTP sets it).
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

// processHeaderConn is a hijacked connection whose first write, the upgrade's answer, gains line
// after its status line. line is cleared by that write, which the upgrade makes before it hands
// the connection to any other goroutine, so every later write passes straight through.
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
	// What was written, counted in p's bytes.
	switch {
	case written <= status:
	case written < status+len(line):
		written = status
	default:
		written -= len(line)
	}
	return written, err
}

// admitDocument decides whether a socket whose page reads schema version page may join room's
// document, and reports the document's own schema since (pmdoc.DocumentSince), which is what the
// page's admission is judged against (schemaFleet.admits). A browser editor normalizes a tree it
// cannot represent and writes the result back, so no connection - a first one, or a provider's
// reconnect - joins a room outside the Proof schema until it is replaced from markdown, nor one
// holding an element this build does not know, which a newer build wrote. An ask holding blocks off
// its content rule is inside the schema: the editor keeps such an ask rather than normalizing it
// away, and settlement marks it `invalid`. The server decides it for every client at once, by the
// same document and rendering `/text` answers with (readDocument), so a socket is refused exactly
// when that read is ErrDocOutsideSchema or ErrDocNewerContent.
//
// Nor does a page join below the document's read version (belowReadVersion): the highest since
// among the content shapes the tree holds (pmdoc.ContentSince), or the document's stored read floor
// (ReadFloor, one primary-key read, also for a resident room), whichever is higher. An editor
// that cannot build a shape deletes it, and a page that held one, even read-only, could carry it in
// a later sync to a process whose room lags; the floor, which only rises, also refuses a page that
// another process refused for that shape on a process whose room has not received it, resident or
// loaded from the store, and one whose document has held the shape and lost it since. A floor that
// cannot be read refuses the socket with an error that is neither, which ServeHTTP answers 503.
// Below any other newer element the page is admitted, read-only (schemaFleet.admits).
//
// A resident room's commit note has classified every commit, under the document's lock, as that
// read renders it, and recorded the verdict (residentVerdict) and the room's required version
// (roomRendering.requiredVersion), which are taken as they stand: a room it found inside the schema
// renders nothing here, one it found outside is refused without a read, and the document's since is
// at least that required version. Only a room with no verdict - not resident, or one whose note
// failed - is rendered here. The tree is read either way, since the document's since is read off it
// and no rendering records it; for a resident room that read holds the room's own document and
// makes no query of the stored history (heldTree). A cold socket offers the state it read, and what
// it rendered of it, to the room's load (offerPreload), and withdraw is what the socket's end runs
// to take that offer back.
func (s *Service) admitDocument(ctx context.Context, room string, page int) (withdraw func(), documentSince int, err error) {
	verdict, resident, err := s.residentVerdict(ctx, room)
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
	if resident != nil {
		documentSince = max(documentSince, resident.requiredVersion())
	}
	content := pmdoc.ContentSince(tree)
	floor, err := s.persistence.ReadFloor(ctx, room)
	if err != nil {
		return nil, 0, err
	}
	if page < max(content, floor) {
		return nil, 0, belowReadVersion{page: page, content: content, floor: floor}
	}
	if loaded == nil {
		return func() {}, documentSince, nil
	}
	if len(loaded.guarded) > 0 {
		// The admission's tree may include a judged scratch landing. The room must render its
		// kept state itself, before OnRoomReady commits and measures the persisted landing.
		rendered = admissionRendering{}
	}
	return s.offerPreload(room, loaded, rendered), documentSince, nil
}

// offerPreload offers loaded, the durable state a cold socket's admission read for room, and
// rendered, the tree it read from that state with what it rendered of that tree (whose rendering is
// nil when the render failed for a reason other than the schema, which the room's load then renders
// again), to the room's load (takePreload). A preload is of use only until its room is loaded on
// this process, so an offer to a room loaded here, or one whose earlier load's unload has not
// arrived yet (roomLoadedHere), is dropped on the spot, holds nothing and leaves the socket's end
// nothing to withdraw. The offer is decided under the room's state record (lockState), where the
// load that overtakes an offer stored before it counted itself sweeps that offer (onLoadDocument),
// so an offer and a load that race leave no preload behind. Of the offers to a room not yet loaded
// the first stands (LoadOrStore): every offer is of a state the load checks against the head before
// it takes it, and a socket whose offer lost keeps no reference to it, so its whole history is
// released at once rather than when the socket ends, which can be hours later. It returns what the
// socket's end runs: withdraw its own offer if no load took or swept it. A withdraw whose preload
// has gone finds the entry no longer its own (CompareAndDelete) and withdraws nothing.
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

// authorize is ygo's authorization of a document socket ServeHTTP admitted. The socket joins its
// room read-only whatever its page may do (schemaFleet.admits): what it sends before the answer to
// its token, which is its admission (authorizeSchemaVersion), is not applied to the room, and a
// page that never sends a token stays read-only. It registers the connection as the caller
// ServeHTTP took (requestCaller) - a person, or the session a broker-issued token names - and
// takes the issue read ServeHTTP made, so it resolves and reads neither again. The
// connection is counted already: ServeHTTP took its place under the connection cap
// (reserveConnection) before it loaded anything, so registering it counts nothing more, and no cap
// refuses it here, where a refusal would reach the browser as ygo's 401, which says it is not
// signed in. The issue is closed for the socket when that read says so or the room's state records
// it closed:
// ServeHTTP's hold on the state (holdForAdmission) is where a close made while the socket loaded
// its document is recorded (setRoomIssueOpen), so such a socket is admitted read-only, as one
// opened after the close is. A caller that is no person (SocketCaller: the session a broker-issued
// token names), a closed issue, or a page the live fleet does not admit, admits the socket
// read-only; a request no admission read the issue for is refused, as is a socket to a failed
// room.
//
// It decides the admission ServeHTTP registered on the socket's context (schemaAdmissions.decide),
// so a re-check can close the socket again; the answer to the socket's token is that same
// admission (authorizeSchemaVersion), so a token message never makes writable the socket of a
// caller that is no person. A socket a raise of the document's read version revoked since
// ServeHTTP's last look (revokeBelow) cannot read the live processes on its ended context; it is
// not refused for that, which ygo would answer 401, but authorized read-only, and ygo then closes
// it with its cause's code, DOC_ADMISSION_REVOKED.
func (s *Service) authorize(r *http.Request) (websocket.ConnectionConfig, bool) {
	connection, _ := r.Context().Value(connectionContextKey{}).(*connectionState)
	if connection == nil {
		return websocket.ConnectionConfig{}, false
	}
	room := socketRoom(r)
	fleet, err := readSchemaFleet(r.Context(), s.queryFrom(r.Context()))
	if err != nil && !errors.Is(context.Cause(r.Context()), errStaleAdmission) {
		s.log().Warn("dispatch: refuse a document socket: read the live server processes", "room", room, "error", err)
		return websocket.ConnectionConfig{}, false
	}
	state := s.lockState(room)
	if state.failed != nil {
		s.unlockState(room, state)
		return websocket.ConnectionConfig{}, false
	}
	state.recordIssueLocked(connection.issue)
	open := connection.issue.open && !state.closed
	admission := connection.admission
	writable := connection.caller.Actor.Kind == "user" && err == nil && open && fleet.admits(admission.page, admission.documentSince)
	connection.room = room
	connection.id = s.nextConnection.Add(1)
	connection.added = true
	s.registerConnectionLocked(state, connection.id, connection.caller.Actor, writable)
	s.unlockState(room, state)
	s.schemaAdmissions.decide(admission, writable, connection.id)
	// A reader joining a room already resident here asks the other processes for their readers'
	// awareness, so their cursors reach it at once; a room this join has yet to load asks once its
	// load finishes (awarenessRelay.RoomActivated), and the connection registered above is what
	// lets the answers in (holdsRoomForReaders).
	if s.srv.GetDoc(room) != nil {
		s.awarenessRelay.query(room)
	}
	return websocket.ConnectionConfig{ReadOnly: true, AwarenessWhileReadOnly: sharesPresenceReadOnly(connection)}, true
}

// sharesPresenceReadOnly is whether connection, read-only, still shares its presence and cursors
// (awareness) with the room's other connections, as it already sees theirs: only when its caller is
// no person, the session a broker-issued token names, whose connection is read-only for its whole
// life. ygo drops a read-only peer's awareness unless its ConnectionConfig keeps it
// (AwarenessWhileReadOnly), and awareness carries no document content, so sharing it opens no write
// path: the peer's document updates are still dropped. A person's browser read-only for a closed
// issue or a page the fleet does not admit keeps ygo's rule, as before. ygo takes the config of the
// token answer in place of authorize's, so both set it (authorizeSchemaVersion).
func sharesPresenceReadOnly(connection *connectionState) bool {
	return connection != nil && connection.caller.Actor.Kind != "user"
}

// authorizeSchemaVersion is ygo's OnTokenAuthContext: the answer to the Hocuspocus token a
// socket's provider sends once it opens, which the provider takes as the socket's scope and ygo as
// its read-only state (sjawhar/ygo provider/websocket/peer.go, handleAuth). ctx is the request
// context ServeHTTP served that socket on, so the answer is the admission that socket carries and
// no other's: the page's token is its schema_version alone - a server that predates the fleet
// columns compares the whole token with its own version - so two sockets of one room can send one
// token, and neither the key nor the order they arrive in tells them apart. The socket joined its
// room read-only (authorize), and this answer is what makes it writable: only when this socket was
// admitted writable, no re-check has revoked it, and the room and token are the ones it was
// admitted with (schemaAdmissions.writable); read-only in every other case. It never refuses: a
// refusal closes the socket with 4401, after which the provider never reconnects.
//
// The answer is the admission alone, for a page that carried a count of the document's deletes
// and for one that carried none, as the release before that count answers it: it reads no row and
// takes no lock, so a writer holding the document's lock delays no page's answer, and it closes no
// socket. A server that writes no delete mark and serves no restore keeps every document's count
// where the admission read it. A room that has come to hold an update the store never will since
// the admission looked - one the gate refused, or one ygo logged unobserved - takes nothing more
// of the socket all the same: the gate refuses every run of that instance (gateAppend,
// errRoomDroppedRefusal), and the next admission refuses it (admitDeleteFence). A document removed
// since is a room over nothing, whose append fails and which the removal closes (documentRemoved).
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

// requestCaller is who a document connection is (SocketCaller). The api package decides
// that for every request it serves - a person's sign-in cookie, or an access token the secrets
// broker issued under DPoP - and hands the answer on the request's context (WithSocketCaller); a
// handed caller is taken as it is, with no identity lookup and no access-log note, since the api
// package already noted the caller it decided, and a DPoP proof cannot be read twice. With no
// caller handed, as on a server that serves the document service with no api package in front of
// it, the identity service decides: the person it resolves, Proven as the API's cookie caller is,
// since the credential proved the login, and noted on the access log as a person. A person may
// write wherever the document service's own conditions let the socket write, and no other caller
// writes at all (authorize).
//
// The api package refuses the deployment's shared agent token, and the identity service reads
// no bearer.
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
