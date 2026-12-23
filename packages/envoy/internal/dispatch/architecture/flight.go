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

type syncFlight struct {
	startedAt time.Time
	headAt    time.Time
	source    model.ArchitectureSource
	eventID   int64
	err       error
}

func (f *syncFlight) servedAt() time.Time {
	if f.headAt.IsZero() {
		return f.startedAt
	}
	return f.headAt
}

func syncKey(project, repo string) string { return project + "\x00" + repo }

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

func (i *Importer) flight(ctx context.Context, project, repo string) (*syncFlight, error) {
	flight := &syncFlight{startedAt: time.Now()}
	if !i.running.Begin(1) {
		return flight, i.owner.Err()
	}
	defer i.running.Done()
	detached := context.WithoutCancel(ctx)
	marked, err := poolguard.ForConcurrentRead(detached)
	if err != nil {
		return flight, err
	}
	base, abandon := context.WithCancel(marked)
	defer abandon()
	stop := context.AfterFunc(i.owner, abandon)
	defer stop()
	syncCtx, cancel := cmp.Or[clock.Clock](i.Clock, clock.Real()).WithTimeout(base, syncTimeout)
	defer cancel()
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
	if importErr != nil && !errors.Is(importErr, errSourceMoved) && !errors.Is(importErr, ErrNoSource) &&
		!errors.Is(importErr, errSuperseded) {
		return i.failed(ctx, parent, source, importErr, flight, mapWrite)
	}
	return updated, importErr
}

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
