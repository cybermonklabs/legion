package docs

import (
	"context"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// schemaPage is the schema a page presents on its document socket: version is C, the
// schema_version it reads, and creatable is R, the schema_creatable it may create up to, as
// pmdoc.SchemaCreatable counts it. A page that sends no schema_creatable presents a version it
// fetched, which says nothing of what the page itself can represent. It is not valid, and is
// admitted read-only, as is a page that presents no number, a number that does not parse, or a
// schema_creatable below 1, which no manifest has: a live process of a build before the fleet
// columns counts as reading version 0 (schemaFleet), so an R at or below 0 would pass that bound.
type schemaPage struct {
	version, creatable int
	valid              bool
}

func schemaPageOf(query url.Values) schemaPage {
	version, err := strconv.Atoi(query.Get("schema_version"))
	if err != nil || !query.Has("schema_creatable") {
		return schemaPage{}
	}
	creatable, err := strconv.Atoi(query.Get("schema_creatable"))
	if err != nil || creatable < 1 {
		return schemaPage{}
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
	moveArchiveReady         bool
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
// liveSince (pmdoc.LiveDocumentSince) while fleet serves it: every process reads what the page
// creates (R_page <= min V), some process creates what the page creates (R_page <= max R), and
// the page represents what every process creates and what the document holds (C_page >= max(max
// R, D)). A page that cannot represent an element drops it from its copy and writes the result
// back, and a process that cannot read an element the page wrote refuses the document. The second
// bound keeps every writable page's R at or under every other writable page's C, so no writable
// page creates what another drops: after a rollback, a page of the newer build is read-only, and
// the re-check closes its socket once no live process creates what it creates.
// The link around a picture and its title are the one exception, since no R counts them
// (contracts.UncountedImageAttributes): beside a page or a process that creates them, a page that
// does not know them writes in each document that held none when it connected (D). It can take the
// link off a picture that arrives later, and no text with it.
func (f schemaFleet) admits(page schemaPage, liveSince int) bool {
	return page.valid && page.creatable <= min(f.minVersion, f.maxCreatable) && page.version >= max(f.maxCreatable, liveSince)
}

// schemaAdmissionKey is the room a document socket joined and the token its page presented, which
// is the schema_version it sends once the socket opens. It is what ygo's token hook is told about
// a socket (Service.authorizeSchemaVersion), and never identifies one: two sockets of one room can
// present one token.
type schemaAdmissionKey struct {
	room, token string
}

// schemaAdmission is one document socket's admission: what its page presented, the liveSince
// it was admitted against, whether it was admitted writable, whether the fleet alone held it
// read-only (held), and the cancel of the socket's own context, which ygo serves it on. revoked is
// set once a re-check has closed the socket (revokeUnless). It travels on the socket's own context
// (connectionState), which is how the answer to that socket's token finds it and no other's.
// liveSince stays what the document held when the page connected. So a page that does not know the
// link around a picture writes on where the first one arrives after that, until it connects again:
// closing it would take the cursor from whoever types there, and the page can lose the link alone.
type schemaAdmission struct {
	key              schemaAdmissionKey
	page             schemaPage
	liveSince        int
	writable         bool
	held             bool
	revoked          bool
	editor           bool
	canWrite         SocketWriteCheck
	earlierPage      bool
	deletes          int64
	moveChallenge    string
	moveRecords      *moveRecordQueue
	moveHistoryReply atomic.Bool
	// cancel ends the socket's own context. Cancelling it with errSchemaRevoked makes ygo send
	// the peer that cause's close frame and close the connection (sjawhar/ygo
	// provider/websocket/server.go, ServeHTTP's context watcher).
	cancel context.CancelCauseFunc
	// end is the connection's end decision state. ServeHTTP passes it to the connection's
	// writer/reader filter, and revokeUnless leaves out a socket that has ended by it. Cancelling the
	// socket's own context ends the connection, and socketEnd observes that at each decision.
	end      *socketEnd
	joining  atomic.Bool
	instance atomic.Pointer[roomInstance]
}

type schemaAdmissions struct {
	mu      sync.Mutex
	sockets map[*schemaAdmission]struct{}
}

func (a *schemaAdmissions) admit(admission *schemaAdmission) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sockets == nil {
		a.sockets = make(map[*schemaAdmission]struct{})
	}
	a.sockets[admission] = struct{}{}
}

func (a *schemaAdmissions) decide(admission *schemaAdmission, key schemaAdmissionKey, page schemaPage, writable, held bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	admission.key, admission.page, admission.writable, admission.held = key, page, writable, held
}

func (a *schemaAdmissions) remove(admission *schemaAdmission) {
	a.mu.Lock()
	delete(a.sockets, admission)
	a.mu.Unlock()
	if admission.end != nil {
		admission.end.finish()
	}
	if instance := admission.instance.Load(); instance != nil {
		instance.unbindSocket(admission)
	}
}

func (a *schemaAdmissions) closing(room string, instance *roomInstance, unjoined bool) []*socketEnd {
	a.mu.Lock()
	defer a.mu.Unlock()
	var ends []*socketEnd
	for admission := range a.sockets {
		if admission.key.room != room || admission.end == nil {
			continue
		}
		if joined := admission.instance.Load(); joined == instance || (joined == nil && unjoined && admission.joining.Load()) {
			ends = append(ends, admission.end)
		}
	}
	return ends
}

func (a *schemaAdmissions) writable(admission *schemaAdmission, room, token string) bool {
	if admission == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return admission.permitsWrite(schemaAdmissionKey{room: room, token: token})
}

func (a *schemaAdmission) permitsWrite(key schemaAdmissionKey) bool {
	return a.writable && !a.revoked && a.key == key
}

func (a *schemaAdmissions) authenticate(admission *schemaAdmission, key schemaAdmissionKey, moves *moveRecordQueue, moveReady bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	writable := admission.permitsWrite(key)
	admission.moveRecords = moves
	if moves != nil {
		enabled := writable && moveReady
		if moves.enabled.Swap(enabled) && !enabled {
			admission.revoked = true
			admission.cancel(errSchemaRevoked)
			writable = false
		}
	}
	admission.editor = writable
	return writable
}

func (a *schemaAdmissions) answered(admission *schemaAdmission, writable bool) {
	if admission == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	admission.editor = writable
}

func (a *schemaAdmissions) editors() int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	var editors int64
	for admission := range a.sockets {
		if admission.editor && !admission.end.refusesMessage() {
			editors++
		}
	}
	return editors
}

// revokeUnless closes each socket unless fleet still gives its page the answer that the socket got:
// a writable one whose page fleet no longer admits, one that the fleet alone held read-only and
// whose page it now admits, or an authenticated writer whose move repair answer has changed.
// It cancels the socket's own context with errSchemaRevoked, on which ygo sends the peer that
// close frame and closes the connection. The cancel ends the socket's connection to every
// frame but the remaining payload of a frame already admitted and the close. The socket also
// refuses new messages once the cancel returns (socketEnd), however late ygo's watcher runs.
// The admission stays here, marked revoked, until its own ServeHTTP removes it, so its token is
// answered read-only from then on and a later pass leaves it as it is: its connection is closing.
// It returns the sockets it closed, without one that has ended in another way by then, such as at
// its issue's close.
func (a *schemaAdmissions) revokeUnless(fleet schemaFleet) []*schemaAdmission {
	a.mu.Lock()
	defer a.mu.Unlock()
	var closed []*schemaAdmission
	for admission := range a.sockets {
		if admission.revoked {
			continue
		}
		schemaChanged := (admission.writable || admission.held) &&
			fleet.admits(admission.page, admission.liveSince) != admission.writable
		moves := admission.moveRecords
		moveChanged := admission.editor && moves != nil && moves.enabled.Load() != fleet.moveArchiveReady
		if (schemaChanged || moveChanged) && !admission.end.refusesMessage() {
			admission.revoked = true
			if moves != nil {
				moves.enabled.Store(false)
			}
			closed = append(closed, admission)
		}
	}
	for _, admission := range closed {
		admission.cancel(errSchemaRevoked)
	}
	return closed
}

// RunSchemaAdmission checks, every live window of the registry (processes.LiveWindow), each
// document socket this process serves against the live fleet again, until ctx ends
// (recheckSchemaAdmissions). It closes each writable one the fleet no longer admits, and each one
// the fleet alone held read-only and now admits, so its page connects again and can write.
// A change in archive support also closes writers that asked for move repair, so they renegotiate.
// A roll that follows the manifest's rule never changes a schema decision. A process that
// creates what an open page cannot represent, or that cannot read what it creates, ends that
// page's edits within a window, and its end gives them back within one (schemaFleet.admits).
// A socket that is read-only for another reason stays open. Each pass is counted
// (schemaRecheckCounts), which a test reads through the test hooks (SchemaRechecks) where it would
// otherwise wait out a window it cannot see end.
func (s *Service) RunSchemaAdmission(ctx context.Context) {
	ticker := clock.NewTicker(s.clock, processes.LiveWindow, false)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C():
			ticker.Took()
			if err := s.recheckSchemaAdmissions(ctx); err != nil && ctx.Err() == nil {
				s.log().Warn("dispatch: re-check the document sockets' schema admission", "error", err)
			}
			ticker.Next()
		}
	}
}

// recheckSchemaAdmissions is one pass of RunSchemaAdmission. A socket it closes gets
// contracts.DocumentAdmissionRevokedCloseCode, on which the provider reconnects, and the
// reconnect's admission decides again: read-only, unless a process that admits the page serves it.
// A pass that cannot read the live processes closes nothing and is not counted; a pass that read
// them is counted once it has closed each socket whose page the fleet judges otherwise by now.
func (s *Service) recheckSchemaAdmissions(ctx context.Context) error {
	fleet, err := readSchemaFleet(ctx, s.store.Pool)
	if err != nil {
		return err
	}
	fleet.moveArchiveReady = s.moveArchiveReady(ctx, s.store.Pool)
	revoked := s.schemaAdmissions.revokeUnless(fleet)
	for _, admission := range revoked {
		s.log().Info("dispatch: close a document socket whose page the live server processes answer otherwise by now; the provider reconnects",
			"room", admission.key.room, "now_writable", fleet.admits(admission.page, admission.liveSince), "schema_version", admission.page.version, "schema_creatable", admission.page.creatable,
			"fleet_min_schema_version", fleet.minVersion, "fleet_max_schema_creatable", fleet.maxCreatable, "move_archive_ready", fleet.moveArchiveReady)
	}
	s.schemaRechecks.closed.Add(int64(len(revoked)))
	s.schemaRechecks.passes.Add(1)
	return nil
}

func (s *Service) moveArchiveReady(ctx context.Context, q store.Queryer) bool {
	earlier, err := processes.EarlierMoveArchive(ctx, q)
	if err != nil {
		s.log().Warn("dispatch: read the fleet's document move archive support", "error", err)
		return false
	}
	return !earlier
}

// schemaRecheckCounts is what RunSchemaAdmission's passes did since the service started: the
// passes that read the live fleet and closed what it judges otherwise by now, and the sockets they
// closed. A pass adds its closed sockets before it adds itself, so a reader that reads passes
// first, then closed, reads every socket the passes it counted closed.
type schemaRecheckCounts struct {
	passes, closed atomic.Int64
}

var errSchemaRevoked error = schemaRevoked{}

// schemaRevoked is that cause's type: an error whose CloseCode ygo sends.
type schemaRevoked struct{}

func (schemaRevoked) Error() string {
	return "the live server processes judge this document socket's page otherwise than when it connected"
}

// CloseCode is the close frame ygo sends the peer: the Dispatch code on which the provider
// reconnects, and the reconnect is admitted again.
func (schemaRevoked) CloseCode() (int, string) {
	return contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason
}
