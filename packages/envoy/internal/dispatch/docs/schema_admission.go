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
	"github.com/sjawhar/envoy/internal/dispatch/creationhold"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
// it was admitted against, whether it was admitted writable, the projects its person sees
// (viewer), the admission's word on creation (creationWord) as that viewer was shown the creation
// hold, and the cancel of the socket's own context, which ygo serves it on. revoked is set once a
// re-check has closed the socket (revokeWhere). It travels on the socket's own context
// (connectionState), which is how the answer to that socket's token finds it and no other's.
type schemaAdmission struct {
	key           schemaAdmissionKey
	page          schemaPage
	documentSince int
	writable      bool
	revoked       bool
	viewer        model.Viewer
	word          string
	// cancel ends the socket's own context. Cancelling it with errSchemaRevoked makes ygo send
	// the peer that cause's close frame and close the connection (sjawhar/ygo
	// provider/websocket/server.go, ServeHTTP's context watcher).
	cancel context.CancelCauseFunc
	// end is the connection's end decision state. ServeHTTP passes it to the connection's
	// writer/reader filter; tests read framesWrittenBeforeEnd after the revoke.
	// revokeWhere does not read it: cancelling the socket's own context ends the connection,
	// and socketEnd observes it at each decision.
	end *socketEnd
}

// schemaAdmissions is the admission of every document socket this process serves, from authorize
// until ServeHTTP returns. Its zero value is ready to use. A token's answer never looks in here -
// it reads the admission its own socket's context carries - so this is the set a re-check walks
// (revokeUnless), and the lock is what orders a re-check's revoke against that answer.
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

func (a *schemaAdmissions) remove(admission *schemaAdmission) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.sockets, admission)
}

func (a *schemaAdmissions) writable(admission *schemaAdmission, room, token string) bool {
	if admission == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return admission.writable && !admission.revoked && admission.key == schemaAdmissionKey{room: room, token: token}
}

// revokeUnless closes every writable socket that fleet no longer admits (revokeWhere).
func (a *schemaAdmissions) revokeUnless(fleet schemaFleet) []*schemaAdmission {
	return a.revokeWhere(func(admission *schemaAdmission) bool {
		return admission.writable && !fleet.admits(admission.page, admission.documentSince)
	})
}

// revokeChangedWords closes every socket, writable or read-only, whose admission's word on
// creation is not the word hold gives its viewer now (revokeWhere): its page decides whether to
// create a document's first widened content by that word, and reads the new one when it is
// admitted again.
func (a *schemaAdmissions) revokeChangedWords(hold creationhold.Hold) []*schemaAdmission {
	return a.revokeWhere(func(admission *schemaAdmission) bool {
		return admission.word != creationWord(hold.For(admission.viewer))
	})
}

// revokeWhere closes every socket not yet revoked that closes holds for: it cancels the socket's
// own context with errSchemaRevoked, on which ygo sends the peer that close frame and closes the
// connection. The cancel ends the socket's connection to every frame but the remaining payload of
// a frame already admitted and the close, and to every message the page completes, before it
// returns (socketEnd), so no room update ygo writes once this has returned reaches a revoked
// socket, and no edit its page completes after it reaches the room, however late ygo's context
// watcher runs.
// The admission stays here, marked revoked, until its own ServeHTTP removes it, so its token is
// answered read-only from then on and a later pass leaves it as it is: its connection is closing.
// It returns the sockets it closed.
func (a *schemaAdmissions) revokeWhere(closes func(*schemaAdmission) bool) []*schemaAdmission {
	a.mu.Lock()
	defer a.mu.Unlock()
	var revoked []*schemaAdmission
	for admission := range a.sockets {
		if !admission.revoked && closes(admission) {
			admission.revoked = true
			revoked = append(revoked, admission)
		}
	}
	for _, admission := range revoked {
		admission.cancel(errSchemaRevoked)
	}
	return revoked
}

// RunSchemaAdmission checks, every live window of the registry (schemaRecheckPeriod), each
// writable document socket this process serves against the live fleet again, and each socket's
// word on creation against the creation hold, and closes each one the fleet no longer admits or
// whose word changed, until ctx ends (recheckSchemaAdmissions). A roll that follows the manifest's
// rule never changes a decision, so editors do not flip; a process that creates what an open page
// cannot represent, or that cannot read what it creates, ends that page's edits within a window,
// and a page learns of a change of the creation hold within a window. Each pass is counted
// (schemaRecheckCounts), which a test reads through the test hooks (SchemaRechecks) where it would
// otherwise wait out a window it cannot see end; a test can hold the passes (HoldSchemaRecheck),
// and each tick a held process skips is counted too.
func (s *Service) RunSchemaAdmission(ctx context.Context) {
	ticker := time.NewTicker(s.schemaRecheckPeriod())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if s.schemaRechecks.held.Load() {
				s.schemaRechecks.skipped.Add(1)
				continue
			}
			if err := s.recheckSchemaAdmissions(ctx); err != nil && ctx.Err() == nil {
				s.log().Warn("dispatch: re-check the document sockets' schema admission", "error", LoggedError(err))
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
// reconnect's admission decides again: read-only, unless a process that admits the page serves it,
// with the word the creation hold gives then. A pass that cannot read the live processes or the
// creation hold closes nothing and is not counted; a pass that read both is counted once it has
// closed what the fleet no longer admits and each socket whose word changed.
func (s *Service) recheckSchemaAdmissions(ctx context.Context) error {
	fleet, err := readSchemaFleet(ctx, s.store.Pool)
	if err != nil {
		return err
	}
	hold, err := s.readCreationHold(ctx, s.store.Pool)
	if err != nil {
		return err
	}
	revoked := s.schemaAdmissions.revokeUnless(fleet)
	for _, admission := range revoked {
		s.log().Info("dispatch: close a writable document socket the live server processes no longer admit; the provider reconnects",
			"room", admission.key.room, "schema_version", admission.page.version, "schema_creatable", admission.page.creatable,
			"fleet_min_schema_version", fleet.minVersion, "fleet_max_schema_creatable", fleet.maxCreatable)
	}
	changed := s.schemaAdmissions.revokeChangedWords(hold)
	for _, admission := range changed {
		s.log().Info("dispatch: close a document socket whose word on creation no longer holds; the provider reconnects",
			"room", admission.key.room, "creation_held", hold.Held())
	}
	s.schemaRechecks.closed.Add(int64(len(revoked) + len(changed)))
	s.schemaRechecks.passes.Add(1)
	return nil
}

// schemaRecheckCounts is what RunSchemaAdmission's passes did since the service started: the
// passes that read the live fleet and the creation hold and closed each socket the fleet no longer
// admits or whose word on creation changed, and the sockets they closed; while held
// (HoldSchemaRecheck), the process runs no pass, and skipped counts each tick it let go by. A pass
// adds its closed sockets before it adds itself, so a reader that reads passes first, then closed,
// reads every socket the passes it counted closed.
type schemaRecheckCounts struct {
	passes, closed, skipped atomic.Int64
	held                    atomic.Bool
}

// errSchemaRevoked is the cause a re-check cancels a revoked socket's own context with. ygo
// reads CloseCode off the cause and sends the peer that close frame before it closes the
// connection; what that send waits for and what a peer too slow to take it reads instead are in
// docs/site/src/content/docs/dispatch/server/processes.md, "Two builds at once".
var errSchemaRevoked error = schemaRevoked{}

// schemaRevoked is that cause's type: an error whose CloseCode ygo sends.
type schemaRevoked struct{}

func (schemaRevoked) Error() string {
	return "the live server processes no longer admit this document socket's page, or its word on creation no longer holds"
}

// CloseCode is the close frame ygo sends the peer: the Dispatch code on which the provider
// reconnects, and the reconnect is admitted again.
func (schemaRevoked) CloseCode() (int, string) {
	return contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason
}
