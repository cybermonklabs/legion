package session

import (
	"context"
	"log/slog"
	"runtime"
	"strconv"
	"sync"
	"unique"
	"weak"

	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
)

const knownRecord = "known-session record"

type knownRow struct {
	SessionID    string
	Title        string
	Capabilities []string
	Topics       []string
	LastSeen     int64
	principal    unique.Handle[knownRowPrincipal]
	extra        *knownRowExtra
}

type knownRowPrincipal struct {
	name     string
	recorded bool
}

type knownRowExtra struct {
	scope *KnownScope
	// shared is the entry that sharedExtras holds weakly. A row whose extra is its own keeps it here,
	// since the scope alone does not keep the entry from the garbage collector.
	shared                 *knownRowExtra
	layout                 kvchunk.Layout
	keyThumbprint          string
	keyPrincipal           string
	keyPrincipalThumbprint string
	proofHash              string
	pendingMove            *pendingRegistrationMove
	expiry                 *KnownExpiry
	returned               *KnownReturn
}

func newKnownRow(record KnownSession, layout kvchunk.Layout) knownRow {
	row := knownRow{
		SessionID: record.SessionID, Title: record.Title, Capabilities: record.Capabilities, Topics: record.Topics,
		LastSeen: record.LastSeen,
	}
	if record.Principal != "" || record.PrincipalRecorded {
		row.principal = unique.Make(knownRowPrincipal{name: record.Principal, recorded: record.PrincipalRecorded})
	}
	switch {
	case layout.Chunked() || record.KeyThumbprint != "" || record.KeyPrincipal != "" || record.KeyPrincipalThumbprint != "" || record.ProofHash != "" || record.PendingMove != nil || record.Expiry != nil || record.Returned != nil:
		extra := knownRowExtra{layout: layout, keyThumbprint: record.KeyThumbprint, keyPrincipal: record.KeyPrincipal,
			keyPrincipalThumbprint: record.KeyPrincipalThumbprint, proofHash: record.ProofHash, pendingMove: record.PendingMove, expiry: record.Expiry, returned: record.Returned}
		if record.Scope != nil {
			extra.shared = sharedScopeExtra(record.Scope)
			extra.scope = extra.shared.scope
		}
		row.extra = &extra
	case record.Scope != nil:
		row.extra = sharedScopeExtra(record.Scope)
	}
	return row
}

func (r knownRow) session() KnownSession {
	record := KnownSession{
		SessionID: r.SessionID, Title: r.Title, Capabilities: r.Capabilities, Topics: r.Topics,
		LastSeen: r.LastSeen,
	}
	if r.principal != (unique.Handle[knownRowPrincipal]{}) {
		principal := r.principal.Value()
		record.Principal, record.PrincipalRecorded = principal.name, principal.recorded
	}
	if r.extra != nil {
		record.Scope = r.extra.scope
		record.KeyThumbprint, record.KeyPrincipal, record.KeyPrincipalThumbprint = r.extra.keyThumbprint, r.extra.keyPrincipal, r.extra.keyPrincipalThumbprint
		record.ProofHash, record.Expiry = r.extra.proofHash, r.extra.expiry
		record.PendingMove, record.Returned = r.extra.pendingMove, r.extra.returned
	}
	return record
}

func (r knownRow) stored() kvchunk.Layout {
	if r.extra == nil {
		return kvchunk.Layout{}
	}
	return r.extra.layout
}

type knownScopeKey struct {
	principal, projects, refused string
	listed                       bool
	credential                   scopeCredential
}

func scopeKey(scope *KnownScope) knownScopeKey {
	return knownScopeKey{principal: scope.principal, projects: quotedNames(scope.projects), refused: quotedNames(scope.refused), listed: scope.projects != nil, credential: scope.credential}
}

func quotedNames(names []string) string {
	var quoted []byte
	for _, name := range names {
		quoted = strconv.AppendQuote(quoted, name)
	}
	return string(quoted)
}

var sharedExtras sync.Map

func sharedScopeExtra(scope *KnownScope) *knownRowExtra {
	key := scopeKey(scope)
	if held, ok := sharedExtras.Load(key); ok {
		if extra := held.(weak.Pointer[knownRowExtra]).Value(); extra != nil {
			return extra
		}
	}
	principal := scope.principal
	if principal != "" {
		principal = unique.Make(principal).Value()
	}
	extra := &knownRowExtra{scope: NewKnownScope(principal, scope.tokenProjects())}
	extra.scope.credential = scope.credential
	pointer := weak.Make(extra)
	for {
		held, loaded := sharedExtras.LoadOrStore(key, pointer)
		if !loaded {
			break
		}
		if prior := held.(weak.Pointer[knownRowExtra]).Value(); prior != nil {
			return prior
		}
		if sharedExtras.CompareAndSwap(key, held, pointer) {
			break
		}
	}
	runtime.AddCleanup(extra, func(key knownScopeKey) { sharedExtras.CompareAndDelete(key, pointer) }, key)
	return extra
}

func (s *KnownSessions) decodeKnownLocked(entry kvwatch.Entry) (knownRow, bool, error) {
	value, layout, err := s.chunks.Join(entry.Value)
	if err != nil {
		return knownRow{}, false, err
	}
	var record KnownSession
	unknown, err := store.DecodeKeeping(value, &record, knownSessionKeys)
	if err != nil {
		return knownRow{}, false, err
	}
	s.keepUnknown(entry.Key, unknown)
	if record.SessionID == entry.Key {
		record.SessionID = entry.Key
	}
	return newKnownRow(record, layout), true, nil
}

func (s *KnownSessions) ownLayout(sessionID string, layout kvchunk.Layout) kvchunk.Layout {
	if !layout.Chunked() {
		return layout
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for key, row := range s.records.All() {
		if key != sessionID && row.stored().Generation == layout.Generation {
			return kvchunk.Layout{}
		}
	}
	return layout
}

func (s *KnownSessions) purgeChunkMarkers(ctx context.Context) (int, error) {
	watcher := s.watch()
	if watcher == nil {
		return 0, nil
	}
	now := s.now()
	s.mu.RLock()
	due := s.markers.Due(now.Add(-kvchunk.MarkerGrace))
	s.mu.RUnlock()
	kv, _ := watcher.Handle()
	purged, err := kvchunk.PurgeMarkers(ctx, kv, due)
	s.mu.Lock()
	s.markers.Forget(due[:purged])
	if err != nil {
		s.markers.Forget(s.markers.Due(now.Add(-KnownSessionRetention)))
	}
	s.mu.Unlock()
	if err != nil {
		if !s.markerPurgeFailed.Swap(true) {
			s.logger().Warn("the known-session store could not purge the markers of its replaced chunks",
				slog.Int("markers_purged", purged), slog.Int("markers_due", len(due)), slog.String("error", err.Error()))
		}
		return purged, err
	}
	if purged > 0 {
		s.markerPurgeFailed.Store(false)
	}
	return purged, nil
}

func (s *KnownSessions) collectChunks(ctx context.Context) (int, error) {
	watcher := s.watch()
	if watcher == nil {
		return 0, nil
	}
	if ready, err := kvchunk.CollectionReady(ctx, watcher, s.chunkBarrierWait, s.logger()); !ready {
		return 0, err
	}
	cutoff := s.now().Add(-kvchunk.Grace)
	s.mu.RLock()
	named := map[string]bool{}
	for _, row := range s.records.All() {
		if row.stored().Chunked() {
			named[row.stored().Generation] = true
		}
	}
	unnamed := s.chunks.Unnamed(func(generation string) bool { return named[generation] }, cutoff)
	s.mu.RUnlock()
	kv, _ := watcher.Handle()
	return kvchunk.Collect(ctx, kv, unnamed, s.counters.ChunksCollected)
}
