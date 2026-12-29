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

func (f schemaFleet) admits(page schemaPage, documentSince int) bool {
	return page.valid && page.creatable <= min(f.minVersion, f.maxCreatable) && page.version >= max(f.maxCreatable, documentSince)
}

type schemaAdmissionKey struct {
	room, token string
}

type schemaAdmission struct {
	key           schemaAdmissionKey
	page          schemaPage
	documentSince int
	writable      bool
	revoked       bool
	editor        bool
	canWrite      SocketWriteCheck
	earlierPage   bool
	deletes       int64
	// cancel ends the socket's own context. Cancelling it with errSchemaRevoked makes ygo send
	// the peer that cause's close frame and close the connection (sjawhar/ygo
	// provider/websocket/server.go, ServeHTTP's context watcher).
	cancel context.CancelCauseFunc
	// end is the connection's end decision state. ServeHTTP passes it to the connection's
	// writer/reader filter; tests read framesWrittenBeforeEnd after the revoke.
	// revokeUnless does not read it: cancelling the socket's own context ends the connection,
	// and socketEnd observes it at each decision.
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

func (a *schemaAdmissions) decide(admission *schemaAdmission, key schemaAdmissionKey, page schemaPage, writable bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	admission.key, admission.page, admission.writable = key, page, writable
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
	return admission.writable && !admission.revoked && admission.key == schemaAdmissionKey{room: room, token: token}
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

// RunSchemaAdmission checks, every live window of the registry (processes.LiveWindow), each
// writable document socket this process serves against the live fleet again, and closes each one
// the fleet no longer admits, until ctx ends (recheckSchemaAdmissions). A roll that follows the
// manifest's rule never changes a decision, so editors do not flip; a process that creates what an
// open page cannot represent, or that cannot read what it creates, ends that page's edits within
// a window. Each pass is counted (schemaRecheckCounts), which a test reads through the test hooks
// (SchemaRechecks) where it would otherwise wait out a window it cannot see end.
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

type schemaRecheckCounts struct {
	passes, closed atomic.Int64
}

var errSchemaRevoked error = schemaRevoked{}

type schemaRevoked struct{}

func (schemaRevoked) Error() string {
	return "the live server processes no longer admit this document socket's page"
}

// CloseCode is the close frame ygo sends the peer: the Dispatch code on which the provider
// reconnects, and the reconnect is admitted again.
func (schemaRevoked) CloseCode() (int, string) {
	return contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason
}
