package session

// A known-session record is stored whole under the session's id while its encoding fits one NATS
// message, and in chunks a manifest under that id names once it does not (internal/kvchunk, which
// states the layout and why no reader gets a torn or mixed record). This file is where the
// known-session store meets that layout: the row it caches with the layout it is stored in, the
// chunks a write may delete, the collection of the chunks no record names, and the purge of the
// markers of the chunks a rewrite replaced.

import (
	"context"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"unique"
	"weak"

	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/store"
)

// knownRecord names the known-session record in the lines internal/kvchunk logs.
const knownRecord = "known-session record"

// knownRow stores a record's fields and optional scope, proof metadata and chunk layout (extra).
// The layout lets the write that replaces it delete the chunks it leaves unnamed.
// The store holds up to a hundred thousand rows,
// nearly all of them stored whole and naming one of a few scopes, so the row holds the scope and
// the layout behind one pointer: nil when there is no extra data, and shared by whole records
// with the same scope and no proof metadata (sharedScopeExtra). TestKnownSessionsMemoryForAHundredThousandRecords
// measured 1,338 bytes a record so, whether or not its records name a scope; 1,348 with the scope a
// pointer field of its own, and 1,360 with its projects and marks fields of the row. Before the
// scope it measured 1,334 bytes a record, 1,356 with the layout held by value, and 1,324 before
// chunks. A row's principal is shared with every other row naming the same one (unique.Make), since
// a few principals register many sessions, and a delivered row's session id shares the bytes of the
// key the copy holds it under (decodeKnownLocked): with both, a record that names a principal
// measured 1,323 bytes, and one held with a principal of its own and a session id of its own 1,379.
//
// session reconstructs the KnownSession (TestAKnownRowKeepsEveryFieldOfItsRecord).
type knownRow struct {
	SessionID         string
	Title             string
	Capabilities      []string
	Topics            []string
	LastSeen          int64
	Principal         string
	PrincipalRecorded bool
	extra             *knownRowExtra
}

// knownRowExtra holds optional registration metadata and the layout of a chunked record.
// It is immutable; rows with only a scope share it.
type knownRowExtra struct {
	scope         *KnownScope
	layout        kvchunk.Layout
	keyThumbprint string
	proofHash     string
}

// newKnownRow is record as stored in layout.
func newKnownRow(record KnownSession, layout kvchunk.Layout) knownRow {
	if record.Principal != "" {
		record.Principal = unique.Make(record.Principal).Value()
	}
	row := knownRow{
		SessionID: record.SessionID, Title: record.Title, Capabilities: record.Capabilities, Topics: record.Topics,
		LastSeen: record.LastSeen, Principal: record.Principal, PrincipalRecorded: record.PrincipalRecorded,
	}
	switch {
	case layout.Chunked() || record.KeyThumbprint != "" || record.ProofHash != "":
		extra := knownRowExtra{layout: layout, keyThumbprint: record.KeyThumbprint, proofHash: record.ProofHash}
		if record.Scope != nil {
			extra.scope = sharedScopeExtra(record.Scope).scope
		}
		row.extra = &extra
	case record.Scope != nil:
		row.extra = sharedScopeExtra(record.Scope)
	}
	return row
}

// session is the record the row holds, its scope the one every row with that scope shares, which
// no reader changes (KnownSession.Scope).
func (r knownRow) session() KnownSession {
	record := KnownSession{
		SessionID: r.SessionID, Title: r.Title, Capabilities: r.Capabilities, Topics: r.Topics,
		LastSeen: r.LastSeen, Principal: r.Principal, PrincipalRecorded: r.PrincipalRecorded,
	}
	if r.extra != nil {
		record.Scope = r.extra.scope
		record.KeyThumbprint, record.ProofHash = r.extra.keyThumbprint, r.extra.proofHash
	}
	return record
}

// stored is the layout the row's record is stored in, the zero layout for one stored whole.
func (r knownRow) stored() kvchunk.Layout {
	if r.extra == nil {
		return kvchunk.Layout{}
	}
	return r.extra.layout
}

// knownScopeKey is a scope as a comparable value: its principal and its projects joined by a NUL,
// which no project key holds.
type knownScopeKey struct {
	principal, projects string
}

// sharedExtras holds, for each scope a row stored whole names, the extra every such row shares,
// weakly: an extra no row holds any longer is collected, and its entry with it
// (sharedScopeExtra's cleanup), so the table holds only the scopes some row names. Rows of every
// store in the process share it, since an extra is never changed.
var sharedExtras sync.Map // knownScopeKey → weak.Pointer[knownRowExtra]

// sharedScopeExtra is the extra every row stored whole with scope shares: its own copy of scope,
// with its principal shared as a row's is (unique.Make).
func sharedScopeExtra(scope *KnownScope) *knownRowExtra {
	key := knownScopeKey{principal: scope.principal, projects: strings.Join(scope.projects, "\x00")}
	if held, ok := sharedExtras.Load(key); ok {
		if extra := held.(weak.Pointer[knownRowExtra]).Value(); extra != nil {
			return extra
		}
	}
	principal := scope.principal
	if principal != "" {
		principal = unique.Make(principal).Value()
	}
	extra := &knownRowExtra{scope: &KnownScope{projects: slices.Clone(scope.projects), principal: principal}}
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

// decodeKnownLocked is the record a put of the bucket leaves in the copy, called under s.mu: a
// record stored whole is decoded as it is, and a manifest is joined from the chunks the watcher
// delivered before it (kvchunk.Chunks.Join). A manifest the copy cannot join is a record this
// build cannot decode, which the copy stores no row for. The record keeps the fields KnownSession
// names, and every other key goes into unknown (store.DecodeKeeping): the copy stores each record
// this answers at once (kvwatch.Copy), under mu as this runs, so the keys kept are that record's.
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
	// The decode allocates the session id afresh, while the copy, its fence and the index already
	// hold the key's own bytes; a record whose id is its key holds those instead.
	if record.SessionID == entry.Key {
		record.SessionID = entry.Key
	}
	return newKnownRow(record, layout), true, nil
}

// ownLayout is layout when no record the copy holds for another session names its generation,
// and the zero layout otherwise. A generation is new for each write, so only a manifest copied under
// another key - which any writer of the bucket can store - shares one, and the chunks it names are
// then not this record's alone: the write that replaces this record leaves them to the sweep's
// collection, which takes only chunks no record names. It reads every record only for a chunked
// layout. Callers hold no lock.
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

// purgeChunkMarkers purges from the bucket each chunk key's marker that the watcher was first
// delivered more than kvchunk.MarkerGrace ago (kvchunk.Markers.Due, kvchunk.PurgeMarkers), and
// reports how many it purged. Every replaced chunk leaves one marker on a key nothing writes
// again, and the bucket keeps a marker for its 30-day MaxAge, so without this pass a session whose
// record is two chunks, rewritten every KnownSessionRefreshAge, leaves 8,640 marker subjects in
// the bucket in 30 days; with it, the chunks of one rewrite and their markers for one grace or two.
// A record's own key is never purged: its marker says the session's record was deleted. The
// markers the watcher delivered decide each purge, not the bucket stream's leader:
// internal/bus/kv_leader_read.go names it among the deletes a copy decides, and why it is safe.
//
// A pass that failed - a NATS user without STREAM.PURGE on the bucket's stream refuses every
// purge - is logged at WARN once until a pass purges again, and keeps every marker it did not
// purge for the next pass, except one delivered before KnownSessionRetention, which the bucket's
// MaxAge has removed. It does nothing while the store's bucket is not open. Each purge waits no
// longer than ctx.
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

// collectChunks deletes every chunk of the bucket that no record of the copy names and that the
// chunk copy took longer ago than kvchunk.Grace (kvchunk.Chunks.Unnamed), and reports how many it
// deleted: the chunks a write that stopped part way left behind, which no write deletes. It judges
// nothing while the store's bucket is not open, nor in a pass kvchunk.CollectionReady skips (a
// cache that does not follow the bucket, or that stays behind the bucket stream's last sequence).
// Each delete waits no longer than ctx, and moves the store's ChunksCollected counter
// (WithKnownSessionCounters) as it is sent.
// The cache, not the bucket stream's leader, decides these deletes, which
// internal/bus/kv_leader_read.go names among the deletes a copy decides, with why each is safe.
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
