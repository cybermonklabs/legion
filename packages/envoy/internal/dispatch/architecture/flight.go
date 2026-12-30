package architecture

import (
	"cmp"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	owner, name, token, importErr, err := i.resolve(ctx, &source)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	if importErr != nil {
		githubreads.NoteFailure(ctx, importErr)
		return i.failed(ctx, parent, source, importErr, flight, nil)
	}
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
	commit, importErr := i.github.RefExpecting(ctx, token, owner, name, source.Branch, i.expectedHead(source))
	if importErr != nil {
		githubreads.NoteFailure(ctx, importErr)
		return i.failed(ctx, parent, source, importErr, flight, retirement)
	}
	current := source.LastError == nil && !source.edgesWithoutKind
	if current && source.LastCommit != nil && *source.LastCommit == commit {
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
	archTreeSHA := ""
	if archEntry != nil {
		archTreeSHA = archEntry.SHA
	}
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
	if current && source.LastTreeSha != nil && *source.LastTreeSha == archTreeSHA {
		return i.touch(ctx, source, commit, mapWrite)
	}
	if source.LastError != nil && source.failedTree != nil && *source.failedTree == archTreeSHA {
		recorded := &contentFailure{kind: source.failedKind, tree: archTreeSHA, err: errors.New(*source.LastError)}
		return i.failed(ctx, parent, source, recorded, flight, mapWrite)
	}
	files := map[string][]byte{}
	if archEntry != nil {
		listing, importErr := i.github.Dir(ctx, token, owner, name, commit, SourceDir, notes.IsNote)
		if importErr != nil {
			githubreads.NoteFailure(ctx, importErr)
			return i.failed(ctx, parent, source, importErr, flight, mapWrite)
		}
		var listed int64
		for _, file := range listing.Files {
			listed += file.Size
		}
		if err := notes.CheckSet(SourceDir, len(listing.Files), listed); err != nil {
			return i.failed(ctx, parent, source, &contentFailure{kind: failedSetSize, tree: archTreeSHA, err: err}, flight, mapWrite)
		}
		held, unread, err := i.storedNotes(ctx, source, listing)
		if err != nil {
			return model.ArchitectureSource{}, err
		}
		files, importErr = i.github.DirFiles(ctx, token, owner, name, unread)
		if importErr != nil {
			if errors.Is(importErr, notes.ErrFileTooLarge) {
				importErr = &contentFailure{kind: failedFileSize, tree: archTreeSHA, err: importErr}
			} else {
				githubreads.NoteFailure(ctx, importErr)
			}
			return i.failed(ctx, parent, source, importErr, flight, mapWrite)
		}
		maps.Copy(files, held)
	}
	parsed, importErr := notes.Parse(files)
	if importErr != nil {
		return i.failed(ctx, parent, source, &contentFailure{kind: failedParse, tree: archTreeSHA, err: importErr}, flight, mapWrite)
	}
	updated, importErr := i.project(ctx, source, commit, archTreeSHA, files, parsed, flight, mapWrite)
	if refusesNotes(importErr) {
		return i.failed(ctx, parent, source, importErr, flight, mapWrite)
	}
	return updated, importErr
}

func (i *Importer) storedNotes(ctx context.Context, source loadedSource, listing githubapp.Dir) (held map[string][]byte, unread githubapp.Dir, err error) {
	var stored map[string]string
	err = i.store.Pool.QueryRow(ctx, `
		select files from architecture_snapshots
		where id = (select snapshot_id from components where project_key = $1 and source_id = $2 limit 1)`,
		source.Project, source.ID).Scan(&stored)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, githubapp.Dir{}, fmt.Errorf("read the stored architecture snapshot: %w", err)
	}
	held, unread = map[string][]byte{}, githubapp.Dir{SHA: listing.SHA}
	for _, file := range listing.Files {
		if note, ok := stored[file.Name]; ok && blobID(note) == file.SHA {
			held[file.Name] = []byte(note)
		} else {
			unread.Files = append(unread.Files, file)
		}
	}
	return held, unread, nil
}

func blobID(content string) string {
	object := sha1.New()
	_, _ = fmt.Fprintf(object, "blob %d\x00", len(content))
	_, _ = io.WriteString(object, content)
	return hex.EncodeToString(object.Sum(nil))
}

// refusesNotes reports whether a projection failed for what the notes say: a component id that
// another source holds, or a value that the database refuses. Any other error of a projection, a
// failed commit or a source that changed meanwhile, says nothing about the notes, so the source's
// row does not record it.
func refusesNotes(err error) bool {
	_, held := errors.AsType[heldComponentsError](err)
	state := store.ReadSQLState(err)
	return held || state.DataException() || state.IntegrityConstraintViolation()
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

const (
	failedParse    = "parse"
	failedFileSize = "file_too_large"
	failedSetSize  = "set_too_large"
)

type contentFailure struct {
	kind string
	tree string
	err  error
}

func (f *contentFailure) Error() string { return f.err.Error() }

func (f *contentFailure) Unwrap() error { return f.err }
