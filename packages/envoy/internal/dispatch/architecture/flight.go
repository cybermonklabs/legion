// flight.go holds the shared sync the callers of one architecture source join: what a flight
// hands every caller that joined it, the newest ended flight of each source while a call of it
// runs, the flight itself — the contexts it runs on and its errSuperseded retry chain — and each
// attempt the flight makes (syncOnce), with the record of its failure on the source row (failed).
// The Importer type, Sync and Close stay in importer.go: they are the type's own surface, beside
// the row locks and projection writes an attempt calls.

package architecture

import (
	"cmp"
	"context"
	"errors"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/poolguard"
)

// syncFlight is one shared sync of one source: what the flight hands every
// caller that joined it, with the flight's error. Every write to it happens
// in the flight's goroutine before the result is sent, and before the flight
// records itself as its source's newest ended flight (endedFlights), and every
// read after that receive or that record's read, so the channel and the
// record's mutex order them: the flight itself needs no mutex, and -race is
// quiet.
type syncFlight struct {
	// startedAt is when the flight began, its very first act, so that even a
	// flight which does nothing answers a time no earlier than its callers'
	// and so ends their loop.
	startedAt time.Time
	// headAt is when the flight issued its branch-head lookup — the moment the
	// lookup went out, never the moment it answered, because the head may have
	// moved in between. A retry round stamps it again.
	headAt time.Time
	source model.ArchitectureSource
	// eventID is assigned only after the accepted attempt commits and publishes its event.
	// Shared waiters observe this identity, never the starter's response collector.
	eventID int64
	// err is the error the flight ended with, which every caller it answers
	// takes beside its source.
	err error
}

func (f *syncFlight) servedAt() time.Time {
	if f.headAt.IsZero() {
		return f.startedAt
	}
	return f.headAt
}

func syncKey(project, repo string) string { return project + "\x00" + repo }

// endedFlights holds, for each source a call of Sync is running for, the
// newest flight of that source to have ended, its error with it, by the key
// Sync shares flights on. One flight of a key runs at a time (singleflight),
// and each records itself here before singleflight drops its key and sends its
// answer, so while a call runs, the newest flight of its source is either the
// one in flight or the one recorded here: a caller that looks for one finds
// it, however late it looks.
//
// A key's entry lives only while a call of that key runs: the first call to
// enter makes it, and the last to leave drops it, with what it recorded. So
// the record never holds more entries than there are calls running, whatever
// error a flight ended with and whatever key a caller names, a key that names
// no source among them. No call of Sync loses by the drop: a flight is fresh
// only for a call made before its head lookup, and Sync's call holds its key's
// entry open from before it stamps its call until it returns (syncAfter). A
// push worker's moment is its newest push, which came before it entered the
// key, so a flight that ended in that window may be recorded nowhere: that
// costs the worker one more set of GitHub calls, and never leaves a push
// uncovered. A flight that ends once every call of its key has left is
// recorded nowhere. Its zero value is ready.
type endedFlights struct {
	mu    sync.Mutex
	byKey map[string]*keyFlights
}

type keyFlights struct {
	calls int
	ended *syncFlight
}

func (e *endedFlights) enter(key string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.byKey == nil {
		e.byKey = map[string]*keyFlights{}
	}
	entry := e.byKey[key]
	if entry == nil {
		entry = &keyFlights{}
		e.byKey[key] = entry
	}
	entry.calls++
}

func (e *endedFlights) leave(key string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	entry := e.byKey[key]
	entry.calls--
	if entry.calls == 0 {
		delete(e.byKey, key)
	}
}

func (e *endedFlights) fresh(key string, calledAt time.Time) *syncFlight {
	e.mu.Lock()
	defer e.mu.Unlock()
	entry := e.byKey[key]
	if entry == nil || entry.ended == nil || entry.ended.servedAt().Before(calledAt) {
		return nil
	}
	return entry.ended
}

func (e *endedFlights) record(key string, flight *syncFlight) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if entry := e.byKey[key]; entry != nil {
		entry.ended = flight
	}
}

// flight is the shared sync singleflight runs for one source: one set of
// GitHub calls and one errSuperseded retry chain, however many callers joined
// it. ctx is whichever caller started it, and only its values are kept.
func (i *Importer) flight(ctx context.Context, project, repo string) (*syncFlight, error) {
	flight := &syncFlight{startedAt: time.Now()}
	if !i.running.Begin(1) {
		return flight, i.owner.Err()
	}
	defer i.running.Done()
	// The starter is one of several callers and may leave before the others,
	// so its cancellation is dropped: one hang-up fails nobody else's sync.
	detached := context.WithoutCancel(ctx)
	// A sync opens its own transactions on the shared pool, so it is marked like an API
	// request: a read it makes while one is open must come from that transaction, never from a
	// second connection (poolguard.ErrNestedAcquire). The mark has to be the flight's own, because
	// WithoutCancel keeps the starter's values: sharing an HTTP request's mark would make
	// SyncProject's next Sync a nested acquire, and WithTransactionTracking, a no-op when a
	// mark is already present, would hand that shared one back.
	marked, err := poolguard.ForConcurrentRead(detached)
	if err != nil {
		return flight, err
	}
	base, abandon := context.WithCancel(marked)
	defer abandon()
	// Nothing but the process stopping ends a flight early.
	stop := context.AfterFunc(i.owner, abandon)
	defer stop()
	// The deadline is the flight's own, counted from when it began rather than
	// from when its first caller arrived, on the importer's clock (Importer.Clock).
	syncCtx, cancel := cmp.Or[clock.Clock](i.Clock, clock.Real()).WithTimeout(base, syncTimeout)
	defer cancel()
	// Each try runs in a held scope (githubreads.Hold) of the attempt syncCtx carries when a
	// leased import started the flight, since syncCtx keeps the starter's values: a try another
	// write superseded is asked again, so only the last try that reached GitHub counts. syncOnce
	// notes on try alone: base, its parent, is only where it records a failure on the source's
	// row once try has ended.
	//
	// standing is the scope of the newest try that reached GitHub (githubreads.Held.Reached),
	// unsettled: a later try that reaches GitHub drops it, since only that try's outcome replaces
	// its notes, and the flight's end keeps it. A try that reached nothing holds nothing, and is
	// dropped at once: a retry can end before it asks GitHub anything, at its load on the
	// flight's spent deadline or on a database error, and a flight that ended so with the
	// superseded try's failure dropped would record a GitHub read that failed as one that
	// succeeded.
	var standing *githubreads.Held
	for {
		try, held := githubreads.Hold(syncCtx)
		source, err := i.syncOnce(try, base, project, repo, flight)
		if held.Reached() {
			standing.Drop()
			standing = held
		} else {
			held.Drop()
		}
		if errors.Is(err, errSuperseded) {
			continue
		}
		standing.Keep()
		flight.source = source
		return flight, err
	}
}

// syncOnce is one attempt of Sync, from the load of the source row to its write. It stamps the
// flight's head lookup, which is how fresh the answer every caller of the flight reads is.
func (i *Importer) syncOnce(ctx, parent context.Context, project, repo string, flight *syncFlight) (model.ArchitectureSource, error) {
	source, err := i.loadSourceByRepo(ctx, project, repo)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	owner, name, token, importErr := i.resolve(ctx, &source)
	if importErr != nil {
		// Each step of the sync that reads GitHub -- resolve here, then Ref, Dir and DirFiles --
		// gives up this source's read when it fails, which the running import's attempt records
		// (githubreads), whatever failed inside it. The client notes only the answers no caller
		// takes as data; a repository the App is not installed on, a missing Contents permission,
		// a branch GitHub does not have and a 4xx GitHub answers a read with are answers it leaves
		// to its caller, so the sync notes them here. ctx carries the values of the caller that
		// started the flight, so a sync that a route, a command or a push's import
		// (Importer.Pushed's worker) started notes nothing. The content of the files (a note over
		// notes.MaxFileSize, notes.Parse, the projection) is no GitHub read: last_error records
		// it, and the attempt does not.
		githubreads.NoteFailure(ctx, importErr)
		return i.failed(ctx, parent, source, importErr, flight, nil)
	}
	// A repository's map head takes the file of its default branch alone (mapAuthority). A source
	// of another branch, or of a repository whose default branch GitHub did not name, imports its
	// architecture and writes no version. Where no enabled source imports the default branch, no
	// sync can refresh the head, so a source of another branch retires it (retirement) in the
	// transaction that ends its sync, whatever that sync then fails at, as a rename of its own
	// branch makes its head lookup fail; it writes its read into a head that is retired already or
	// absent too, so no older read writes a version after it. A repository whose map counts so
	// needs an enabled source on its default branch, also after that branch is renamed.
	mapRepo := refs.RepoKey(source.Repo)
	defaultBranch, authority := i.mapAuthority(ctx, token, owner, name, mapRepo, source.Branch)
	orphaned := false
	if !authority && defaultBranch != "" {
		imported, err := i.sourceImports(ctx, mapRepo, defaultBranch)
		if err != nil {
			return model.ArchitectureSource{}, err
		}
		orphaned = !imported
	}
	var readSeq int64
	var headMap *ciChecksMapHead
	if authority || orphaned {
		if readSeq, headMap, err = i.ciChecksMapRead(ctx, mapRepo); err != nil {
			return model.ArchitectureSource{}, err
		}
	}
	var retirement *ciChecksMapWrite
	if orphaned {
		retirement = &ciChecksMapWrite{repo: mapRepo, readSeq: readSeq, retiredFor: defaultBranch}
	}
	flight.headAt = time.Now()
	commit, importErr := i.github.Ref(ctx, token, owner, name, source.Branch)
	if importErr != nil {
		githubreads.NoteFailure(ctx, importErr)
		return i.failed(ctx, parent, source, importErr, flight, retirement)
	}
	// A read of the commit the source imported last is as new a read of the branch as any other,
	// so it writes the head row's read order too. Where the row's newest read read this commit, the
	// row names this commit's version, and the read asks GitHub nothing more. Where it read another
	// commit, as after a branch that moved back or a change of the default branch, nothing stored
	// says which version this commit holds, so the read lists .dispatch below as a moved head does
	// and names that version. A repository with no head row lists .dispatch too, so the first sync
	// after the deploy stores a version and a head row. A file this process refused at this very
	// head stores no row, and that one listing was its read.
	if source.LastError == nil && source.LastCommit != nil && *source.LastCommit == commit {
		switch {
		case !authority:
			return i.touch(ctx, source, commit, retirement)
		case headMap != nil && headMap.commit == commit:
			write := headMap.write(mapRepo, commit)
			write.readSeq = readSeq
			return i.touch(ctx, source, commit, write)
		case i.refusedAtCommit(mapRepo, commit):
			return i.touch(ctx, source, commit, nil)
		}
	}
	dispatchListing, importErr := i.github.Dir(ctx, token, owner, name, commit, dispatchDir, isDispatchEntry)
	if importErr != nil {
		githubreads.NoteFailure(ctx, importErr)
		return i.failed(ctx, parent, source, importErr, flight, retirement)
	}
	var archEntry, mapEntry *githubapp.DirFile
	for index := range dispatchListing.Files {
		entry := &dispatchListing.Files[index]
		switch entry.Name {
		case archSubdirName:
			archEntry = entry
		case cichecks.FileName:
			mapEntry = entry
		}
	}
	// The architecture entry of the .dispatch listing is the .dispatch/architecture tree itself,
	// so its id is the subtree id last_tree_sha holds
	// (TestGitHubsDispatchListingNamesTheArchitectureSubtreeAndTheMap).
	archTreeSHA := ""
	if archEntry != nil {
		archTreeSHA = archEntry.SHA
	}
	// The listed file, or no file (the empty blob id): the version the head row names, where it is
	// that one; else the version of its blob id that the table holds, with no GitHub read; else the
	// file itself, read and checked.
	mapBlob := ""
	if mapEntry != nil {
		mapBlob = mapEntry.SHA
	}
	var mapWrite *ciChecksMapWrite
	switch {
	case !authority:
		mapWrite = retirement
	case headMap != nil && headMap.blob == mapBlob:
		mapWrite = headMap.write(mapRepo, commit)
	default:
		mapWrite, err = i.storedCIChecksMap(ctx, mapRepo, commit, mapBlob)
		if err != nil {
			return model.ArchitectureSource{}, err
		}
		if mapWrite == nil {
			mapWrite, importErr = i.readCIChecksMap(ctx, token, owner, name, mapRepo, commit, mapEntry)
			if importErr != nil {
				githubreads.NoteFailure(ctx, importErr)
				return i.failed(ctx, parent, source, importErr, flight, nil)
			}
		}
	}
	if mapWrite != nil {
		mapWrite.readSeq = readSeq
	}
	if source.LastError == nil && source.LastTreeSha != nil && *source.LastTreeSha == archTreeSHA {
		return i.touch(ctx, source, commit, mapWrite)
	}
	files := map[string][]byte{}
	if archEntry != nil {
		listing, importErr := i.github.Dir(ctx, token, owner, name, commit, SourceDir, notes.IsNote)
		if importErr != nil {
			githubreads.NoteFailure(ctx, importErr)
			return i.failed(ctx, parent, source, importErr, flight, mapWrite)
		}
		files, importErr = i.github.DirFiles(ctx, token, owner, name, listing)
		if importErr != nil {
			// The client refuses the source's content at two bounds before any blob read, by the
			// listing: a set over notes.MaxFiles or notes.MaxSetSize is notes.ErrSetTooLarge
			// (notes.CheckSet), and a note over notes.MaxFileSize is notes.ErrFileTooLarge
			// (notes.CheckSize), which a blob's decoded size after the read GitHub answered can be
			// too. Each is the source's content and no failure of GitHub's, so the attempt does
			// not note it, and the source records it (failed), as the results route reads the same
			// two bounds (specresults.Reads.FilesAt).
			if !errors.Is(importErr, notes.ErrFileTooLarge) && !errors.Is(importErr, notes.ErrSetTooLarge) {
				githubreads.NoteFailure(ctx, importErr)
			}
			return i.failed(ctx, parent, source, importErr, flight, mapWrite)
		}
	}
	parsed, importErr := notes.Parse(files)
	if importErr != nil {
		return i.failed(ctx, parent, source, importErr, flight, mapWrite)
	}
	updated, importErr := i.project(ctx, source, commit, archTreeSHA, files, parsed, flight, mapWrite)
	// A projection PostgreSQL refused, or one whose ids another source of the project holds, is
	// recorded like any other import failure. A source that moved or was deleted while the sync
	// ran has nothing to record it on, and one another sync recorded first is retried.
	if importErr != nil && !errors.Is(importErr, errSourceMoved) && !errors.Is(importErr, ErrNoSource) &&
		!errors.Is(importErr, errSuperseded) {
		return i.failed(ctx, parent, source, importErr, flight, mapWrite)
	}
	return updated, importErr
}

// failed records importErr on the source row and hands both back: the Sync
// contract for every import failure. The sync's own deadline is always
// recorded, on parent — the flight's own context, which carries no sync
// deadline of its own and which the process stopping is the only thing to end
// — so that the timeout lands on the row like any other failure while Close
// can still cut a record write short, as it must: cmd/dispatch runs Close
// inside the wait the shutdown takes before the pool closes. Which caller is
// still listening does not come into it: a flight has no single caller, and
// nobody being there was never a reason to lose the fact that GitHub timed
// out.
func (i *Importer) failed(ctx, parent context.Context, source loadedSource, importErr error, flight *syncFlight, mapWrite *ciChecksMapWrite) (model.ArchitectureSource, error) {
	recordCtx := ctx
	if ctx.Err() != nil {
		recordCtx = parent
	}
	updated, err := i.recordFailure(recordCtx, source, importErr, flight, mapWrite)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	return updated, importErr
}
