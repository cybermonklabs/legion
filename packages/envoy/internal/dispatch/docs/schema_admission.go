package docs

import (
	"cmp"
	"context"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// schemaPage is the schema a page presents on its document socket: version is C, the
// schema_version it reads, and creatable is R, the schema_creatable it may create up to. A page
// that sends no schema_creatable is a page from before the manifest, every element of which has
// since 1, so its R is 1. A page that presents no number, a number that does not parse, or a
// schema_creatable below 1, which no manifest has, is not valid, and is admitted read-only: a
// live process of a build before the fleet columns counts as reading version 0 (schemaFleet), so
// an R at or below 0 would pass that bound.
type schemaPage struct {
	version, creatable int
	valid              bool
}

func schemaPageOf(query url.Values) schemaPage {
	version, err := strconv.Atoi(query.Get("schema_version"))
	if err != nil {
		return schemaPage{}
	}
	creatable := 1
	if query.Has("schema_creatable") {
		if creatable, err = strconv.Atoi(query.Get("schema_creatable")); err != nil || creatable < 1 {
			return schemaPage{}
		}
	}
	return schemaPage{version: version, creatable: creatable, valid: true}
}

// schemaFleet is what the server processes serving the database read and create: the lowest
// schema version and the highest creatable version among this process and every live process.
// A process of a build that predates the fleet columns registers neither number
// (processes.Process.PredatesFleetColumns), and its row's zeros are what it counts as: a process
// that reads version 0. Nothing in the registry says what such a build reads, and it may read
// less than a page creates, so no page is writable while one lives. That build's own server
// answers the same way from the other side: it knows no fleet and holds read-only every page
// whose version is not exactly its own (schemaReadOnly, in the builds that carry it). A build
// that writes no row at all (every release before migration 0135_server_processes) is in no
// fleet and cannot be counted.
type schemaFleet struct {
	minVersion, maxCreatable int
}

func readSchemaFleet(ctx context.Context, db store.Queryer) (schemaFleet, error) {
	fleet := schemaFleet{minVersion: pmdoc.SchemaVersion(), maxCreatable: pmdoc.SchemaCreatable()}
	live, err := processes.Live(ctx, db)
	if err != nil {
		return schemaFleet{}, err
	}
	for _, process := range live {
		fleet.minVersion = min(fleet.minVersion, process.SchemaVersion)
		fleet.maxCreatable = max(fleet.maxCreatable, process.SchemaCreatable)
	}
	return fleet, nil
}

// admits reports whether page may write a document whose elements need schema version
// documentSince (pmdoc.DocumentSince) while fleet serves it: every process reads what the page
// creates (R_page <= min V), some process creates what the page creates (R_page <= max R), and
// the page represents what every process creates and what the document holds (C_page >= max(max
// R, D)). A page that cannot represent an element drops it from its copy and writes the result
// back, and a process that cannot read an element the page wrote refuses the document. The second
// bound keeps every writable page's R at or under every other writable page's C, so no writable
// page creates what another drops: after a rollback, a page of the newer build is read-only, and
// the re-check closes its socket once no live process creates what it creates.
func (f schemaFleet) admits(page schemaPage, documentSince int) bool {
	return page.valid && page.creatable <= min(f.minVersion, f.maxCreatable) && page.version >= max(f.maxCreatable, documentSince)
}

// schemaAdmissionKey is the room a document socket joined and the token its page presented, which
// is the schema_version it sends once the socket opens. It is what ygo's token hook is told about
// a socket (Service.authorizeSchemaVersion), and never identifies one: two sockets of one room can
// present one token.
type schemaAdmissionKey struct {
	room, token string
}

// schemaAdmission is one document socket's admission: what its page presented, the documentSince
// it was admitted against, whether it was admitted writable, the connection id authorize gave it,
// and the cancel of the socket's own context, which ygo serves it on. revoked is set once a
// re-check (revokeUnless) or a raise of the document's read version (revokeBelow) has closed the
// socket. It travels on the socket's own context (connectionState), which is how the answer to
// that socket's token finds it and no other's. key and page are set before it is registered and
// never change; documentSince, writable, connection and revoked are written under the admissions'
// lock.
type schemaAdmission struct {
	key           schemaAdmissionKey
	page          schemaPage
	documentSince int
	writable      bool
	revoked       bool
	connection    uint64
	// cancel ends the socket's own context. Cancelling it with errSchemaRevoked or
	// errStaleAdmission makes ygo send the peer that cause's close frame and close the connection
	// (sjawhar/ygo provider/websocket/server.go, ServeHTTP's context watcher).
	cancel context.CancelCauseFunc
	// end is the connection's end decision state. ServeHTTP passes it to the connection's
	// writer/reader filter; tests read framesWrittenBeforeEnd after the revoke.
	// revokeUnless does not read it: cancelling the socket's own context ends the connection,
	// and socketEnd observes it at each decision.
	end *socketEnd
}

// schemaAdmissions is the admission of every document socket this process serves, from its
// registration in ServeHTTP, before the socket's admission reads the document, until ServeHTTP
// returns, indexed by room too. Its zero value is ready to use. A token's answer never looks in
// here - it reads the admission its own socket's context carries - so this is the set a re-check
// and a raise of a room's read version walk (revokeUnless, revokeBelow), and the lock is what
// orders a revoke against that answer. Its lock is taken after a room's document lock, never
// before: the room's commit note revokes under the document lock.
type schemaAdmissions struct {
	mu      sync.Mutex
	sockets map[*schemaAdmission]struct{}
	rooms   map[string]map[*schemaAdmission]struct{}
}

func (a *schemaAdmissions) admit(admission *schemaAdmission) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sockets == nil {
		a.sockets = make(map[*schemaAdmission]struct{})
		a.rooms = make(map[string]map[*schemaAdmission]struct{})
	}
	a.sockets[admission] = struct{}{}
	room := a.rooms[admission.key.room]
	if room == nil {
		room = make(map[*schemaAdmission]struct{})
		a.rooms[admission.key.room] = room
	}
	room[admission] = struct{}{}
}

func (a *schemaAdmissions) remove(admission *schemaAdmission) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.sockets, admission)
	if room := a.rooms[admission.key.room]; room != nil {
		delete(room, admission)
		if len(room) == 0 {
			delete(a.rooms, admission.key.room)
		}
	}
}

// read records the documentSince admission's socket was admitted against.
func (a *schemaAdmissions) read(admission *schemaAdmission, documentSince int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	admission.documentSince = documentSince
}

// decide records whether admission's socket is writable and its connection id.
func (a *schemaAdmissions) decide(admission *schemaAdmission, writable bool, connection uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	admission.writable, admission.connection = writable, connection
}

func (a *schemaAdmissions) writable(admission *schemaAdmission, room, token string) bool {
	if admission == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return admission.writable && !admission.revoked && admission.key == schemaAdmissionKey{room: room, token: token}
}

// revokeUnless closes every writable socket that fleet no longer admits: it cancels the socket's
// own context with errSchemaRevoked, on which ygo sends the peer that close frame and closes
// the connection. The cancel ends the socket's connection to every frame but the remaining
// payload of a frame already admitted and the close, and to every message the page completes,
// before it returns (socketEnd), so no room update ygo writes once this has returned reaches a
// revoked socket, and no edit its page completes after it reaches the room, however late ygo's
// context watcher runs.
// The admission stays here, marked revoked, until its own ServeHTTP removes it, so its token is
// answered read-only from then on and a later pass leaves it as it is: its connection is closing.
// It returns the sockets it closed.
func (a *schemaAdmissions) revokeUnless(fleet schemaFleet) []*schemaAdmission {
	a.mu.Lock()
	defer a.mu.Unlock()
	var revoked []*schemaAdmission
	for admission := range a.sockets {
		if admission.writable && !admission.revoked && !fleet.admits(admission.page, admission.documentSince) {
			admission.revoked = true
			revoked = append(revoked, admission)
		}
	}
	for _, admission := range revoked {
		admission.cancel(errSchemaRevoked)
	}
	return revoked
}

// revokeBelow closes every socket of room not yet revoked whose page is below the room's read
// version: a writable one whose page reads below required, the room's required version, and one
// of any kind, a socket whose authorization has not decided it among them, whose page reads below
// contentSince, the highest since among the content shapes the room holds, since a page that holds
// a shape it cannot read, even read-only, can carry it to a process whose room lags. A page
// admitted read-only below any other newer element stays open. It cancels each socket's own
// context with errStaleAdmission, which ends the socket as revokeUnless's cancel does, and answers
// a copy of each admission it revoked, as it stood. It takes only the admissions' own lock and calls
// nothing of the document, and cancelling a standard context runs nothing on the caller's
// goroutine, so the room's commit note calls it under the document's write lock, before ygo fans
// the commit out.
func (a *schemaAdmissions) revokeBelow(room string, required, contentSince int) []schemaAdmission {
	a.mu.Lock()
	defer a.mu.Unlock()
	var revoked []*schemaAdmission
	for admission := range a.rooms[room] {
		if !admission.revoked && (admission.writable && admission.page.version < required || admission.page.version < contentSince) {
			admission.revoked = true
			revoked = append(revoked, admission)
		}
	}
	closed := make([]schemaAdmission, 0, len(revoked))
	for _, admission := range revoked {
		admission.cancel(errStaleAdmission)
		closed = append(closed, *admission)
	}
	return closed
}

// revokeBelow closes each socket of room admitted below its read version
// (schemaAdmissions.revokeBelow), and logs each it closed.
func (s *Service) revokeBelow(room string, required, contentSince int) {
	for _, admission := range s.schemaAdmissions.revokeBelow(room, required, contentSince) {
		s.log().Info("dispatch: close a document socket admitted below the document's read version; the provider reconnects",
			"room", room, "connection", admission.connection, "schema_version", admission.page.version,
			"writable", admission.writable, "required", required, "content_since", contentSince)
	}
}

// RunSchemaAdmission checks, every live window of the registry (schemaRecheckPeriod), each
// writable document socket this process serves against the live fleet again, and closes each one
// the fleet no longer admits, until ctx ends (recheckSchemaAdmissions). A roll that follows the
// manifest's rule never changes a decision, so editors do not flip; a process that creates what an
// open page cannot represent, or that cannot read what it creates, ends that page's edits within
// a window. Each pass is counted (schemaRecheckCounts), which a test reads through the test hooks
// (SchemaRechecks) where it would otherwise wait out a window it cannot see end.
func (s *Service) RunSchemaAdmission(ctx context.Context) {
	ticker := time.NewTicker(s.schemaRecheckPeriod())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.recheckSchemaAdmissions(ctx); err != nil && ctx.Err() == nil {
				s.log().Warn("dispatch: re-check the document sockets' schema admission", "error", err)
			}
		}
	}
}

// schemaRecheckPeriod is RunSchemaAdmission's period: the registry's live window
// (processes.LiveWindow), which DISPATCH_TEST_PROCESS_HEARTBEAT shortens, unless a test set the
// service's own (schemaRecheckWindow).
func (s *Service) schemaRecheckPeriod() time.Duration {
	return cmp.Or(s.schemaRecheckWindow, processes.LiveWindow)
}

// recheckSchemaAdmissions is one pass of RunSchemaAdmission. A socket it closes gets
// contracts.DocumentAdmissionRevokedCloseCode, on which the provider reconnects, and the
// reconnect's admission decides again: read-only, unless a process that admits the page serves it.
// A pass that cannot read the live processes closes nothing and is not counted; a pass that read
// them is counted once it has closed what the fleet no longer admits.
func (s *Service) recheckSchemaAdmissions(ctx context.Context) error {
	fleet, err := readSchemaFleet(ctx, s.store.Pool)
	if err != nil {
		return err
	}
	revoked := s.schemaAdmissions.revokeUnless(fleet)
	for _, admission := range revoked {
		s.log().Info("dispatch: close a writable document socket the live server processes no longer admit; the provider reconnects",
			"room", admission.key.room, "schema_version", admission.page.version, "schema_creatable", admission.page.creatable,
			"fleet_min_schema_version", fleet.minVersion, "fleet_max_schema_creatable", fleet.maxCreatable)
	}
	s.schemaRechecks.closed.Add(int64(len(revoked)))
	s.schemaRechecks.passes.Add(1)
	return nil
}

// schemaRecheckCounts is what RunSchemaAdmission's passes did since the service started: the
// passes that read the live fleet and closed what it no longer admits, and the sockets they
// closed. A pass adds its closed sockets before it adds itself, so a reader that reads passes
// first, then closed, reads every socket the passes it counted closed.
type schemaRecheckCounts struct {
	passes, closed atomic.Int64
}

// errSchemaRevoked is the cause a re-check cancels a revoked socket's own context with. ygo
// reads CloseCode off the cause and sends the peer that close frame before it closes the
// connection; what that send waits for and what a peer too slow to take it reads instead are in
// docs/site/src/content/docs/dispatch/server/processes.md, "Two builds at once".
var errSchemaRevoked error = schemaRevoked{}

// schemaRevoked is that cause's type: an error whose CloseCode ygo sends.
type schemaRevoked struct{}

func (schemaRevoked) Error() string {
	return "the live server processes no longer admit this document socket's page"
}

// CloseCode is the close frame ygo sends the peer: the Dispatch code on which the provider
// reconnects, and the reconnect is admitted again.
func (schemaRevoked) CloseCode() (int, string) {
	return contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason
}

// errStaleAdmission is the cause revokeBelow cancels a socket's own context with: the document's
// read version rose above what the socket's page reads. ygo sends its close frame as it sends
// errSchemaRevoked's, and a socket revoked before ygo serves it is refused with the same close
// (refuseStaleAdmission).
var errStaleAdmission error = staleAdmission{}

// staleAdmission is that cause's type: an error whose CloseCode ygo sends.
type staleAdmission struct{}

func (staleAdmission) Error() string {
	return "the document now holds what this document socket's page cannot read: its read version rose above the page's schema version"
}

// CloseCode is the close frame ygo sends the peer: the Dispatch code on which the provider
// reconnects, and the reconnect is admitted against the document as it now stands.
func (staleAdmission) CloseCode() (int, string) {
	return contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason
}
