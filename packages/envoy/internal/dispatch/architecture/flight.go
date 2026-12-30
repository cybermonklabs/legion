package architecture

import (
	"cmp"
	"context"
	"errors"
	"sync"
	"time"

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
	startedAt  time.Time
	headAt     time.Time
	source     model.ArchitectureSource
	eventID    int64
	err        error
	background *backgroundRead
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
	calls      int
	ended      *syncFlight
	background *backgroundRead
}

type backgroundRead struct {
	done   chan struct{}
	headAt time.Time
	result *syncFlight
}

func (e *endedFlights) beginBackground(key string) *backgroundRead {
	e.enter(key)
	read := &backgroundRead{done: make(chan struct{})}
	e.mu.Lock()
	e.byKey[key].background = read
	e.mu.Unlock()
	return read
}

func (e *endedFlights) backgroundFor(key string, calledAt time.Time) *backgroundRead {
	e.mu.Lock()
	defer e.mu.Unlock()
	entry := e.byKey[key]
	if entry == nil || entry.background == nil {
		return nil
	}
	read := entry.background
	if !read.headAt.IsZero() && read.headAt.Before(calledAt) {
		return nil
	}
	return read
}

func (e *endedFlights) startHead(flight *syncFlight) {
	if flight.background == nil {
		flight.headAt = time.Now()
		return
	}
	e.mu.Lock()
	flight.headAt = time.Now()
	flight.background.headAt = flight.headAt
	e.mu.Unlock()
}

func (e *endedFlights) endBackground(key string, read *backgroundRead, result *syncFlight) {
	e.mu.Lock()
	entry := e.byKey[key]
	if entry.background == read {
		entry.background = nil
	}
	entry.record(result)
	read.result = result
	close(read.done)
	e.mu.Unlock()
	e.leave(key)
}

func (entry *keyFlights) record(flight *syncFlight) {
	if flight != nil && (entry.ended == nil || entry.ended.servedAt().Before(flight.servedAt())) {
		entry.ended = flight
	}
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
		entry.record(flight)
	}
}

func (i *Importer) flight(ctx context.Context, project, repo string, claim *readClaim, background *backgroundRead) (*syncFlight, error) {
	flight := &syncFlight{startedAt: time.Now(), background: background}
	if !i.running.Begin(1) {
		i.endClaim(claim)
		return flight, i.owner.Err()
	}
	defer i.running.Done()
	detached := context.WithoutCancel(ctx)
	marked, err := poolguard.ForConcurrentRead(detached)
	if err != nil {
		i.endRead(claim, err)
		return flight, err
	}
	base, abandon := context.WithCancel(marked)
	defer abandon()
	stop := context.AfterFunc(i.owner, abandon)
	defer stop()
	syncCtx, cancel := cmp.Or[clock.Clock](i.Clock, clock.Real()).WithTimeout(base, syncTimeout)
	defer cancel()
	var mark *personMark
	if claim == nil {
		defer i.Wake()
		if mark, claim, err = i.claimForPerson(syncCtx, project, repo); err != nil {
			return flight, err
		}
	}
	for {
		source, err := i.readClaimedSource(syncCtx, base, project, repo, flight, claim)
		flight.source = source
		if mark == nil || !takenFrom(err) {
			return flight, err
		}
		var covered *model.ArchitectureSource
		if claim, covered, err = i.awaitAnswer(syncCtx, mark); err != nil {
			return flight, err
		}
		if covered != nil {
			flight.source = *covered
			return flight, nil
		}
	}
}

// storedNothing says a read ended with nothing stored because it no longer held the source when
// it began or when it stored, or because the source moved: its claim is given back with no failure.
func storedNothing(err error) bool {
	return takenFrom(err) || errors.Is(err, errSourceMoved)
}

// takenFrom says a read stored nothing because another read or a save in Settings took the source
// from it, or its claim was too old to begin: a person's sync then waits for the answer that covers
// its mark (awaitAnswer).
func takenFrom(err error) bool {
	return errors.Is(err, errFenced) || errors.Is(err, errClaimLapsed)
}

// readClaimedSource reads the source a claim holds and ends the claim (endRead). It asks GitHub
// nothing unless readWindow finds the claim live. Every request it makes ends by the read's moment
// readWindow answers, and every write of the read, a failure's included, by the claim's end.
func (i *Importer) readClaimedSource(ctx, base context.Context, project, repo string, flight *syncFlight, claim *readClaim) (model.ArchitectureSource, error) {
	clk := cmp.Or[clock.Clock](i.Clock, clock.Real())
	readBy, leaseEnd, err := i.readWindow(ctx, clk, claim)
	if err != nil {
		i.endRead(claim, err)
		return model.ArchitectureSource{}, err
	}
	readCtx, cancel := clk.WithDeadline(ctx, readBy)
	defer cancel()
	leaseCtx, cancelLease := clk.WithDeadline(base, leaseEnd)
	defer cancelLease()
	try, held := githubreads.Hold(readCtx)
	source, err := i.syncOnce(try, leaseCtx, project, repo, flight, claim)
	if held.Reached() {
		held.Keep()
	} else {
		held.Drop()
	}
	i.endRead(claim, err)
	return source, err
}

// endRead ends a read's claim once the read ended with err. A read that stored its end gave the
// claim back with it. A read that stored nothing because another read or a save in Settings took the
// source, its claim was too old to begin, its source moved or is gone, or the process stopped gives
// the claim back now, with no failure and no retry time. A read that a failure of the database ended
// (an error the source's row does not record: see resolve and refusesNotes) writes nothing more, its
// give-back included: the source keeps its mark and the claim stays until its lease ends, and the
// first claim after that reads the source again, with no person's sync. A give-back would let a
// reader of this process claim the source again at once, so a failure that repeats would ask GitHub
// again with no bound.
func (i *Importer) endRead(claim *readClaim, err error) {
	if err != nil && !storedNothing(err) && !errors.Is(err, ErrNoSource) && i.owner.Err() == nil {
		return
	}
	i.endClaim(claim)
}

func (i *Importer) syncOnce(ctx, parent context.Context, project, repo string, flight *syncFlight, claim *readClaim) (model.ArchitectureSource, error) {
	source, err := i.loadSourceByRepo(ctx, project, repo)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	if source.ID != claim.id {
		return source.ArchitectureSource, errSourceMoved
	}
	owner, name, token, importErr, err := i.resolve(ctx, &source, claim)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	if importErr != nil {
		githubreads.NoteFailure(ctx, importErr)
		return i.failed(ctx, parent, source, importErr, flight, nil, claim)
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
	i.ended.startHead(flight)
	commit, importErr := i.github.Ref(ctx, token, owner, name, source.Branch)
	if importErr != nil {
		githubreads.NoteFailure(ctx, importErr)
		return i.failed(ctx, parent, source, importErr, flight, retirement, claim)
	}
	current := source.LastError == nil && !source.edgesWithoutKind
	if current && source.LastCommit != nil && *source.LastCommit == commit {
		switch {
		case !authority:
			return i.touch(ctx, source, commit, retirement, claim)
		case headMap != nil && headMap.commit == commit:
			write := headMap.write(mapRepo, commit)
			write.readSeq = readSeq
			return i.touch(ctx, source, commit, write, claim)
		case i.refusedAtCommit(mapRepo, commit):
			return i.touch(ctx, source, commit, nil, claim)
		}
	}
	dispatchListing, importErr := i.github.Dir(ctx, token, owner, name, commit, dispatchDir, isDispatchEntry)
	if importErr != nil {
		githubreads.NoteFailure(ctx, importErr)
		return i.failed(ctx, parent, source, importErr, flight, retirement, claim)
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
				return i.failed(ctx, parent, source, importErr, flight, nil, claim)
			}
		}
	}
	if mapWrite != nil {
		mapWrite.readSeq = readSeq
	}
	if current && source.LastTreeSha != nil && *source.LastTreeSha == archTreeSHA {
		return i.touch(ctx, source, commit, mapWrite, claim)
	}
	if source.LastError != nil && source.failedTree != nil && *source.failedTree == archTreeSHA {
		recorded := &contentFailure{kind: source.failedKind, tree: archTreeSHA, err: errors.New(*source.LastError)}
		return i.failed(ctx, parent, source, recorded, flight, mapWrite, claim)
	}
	files := map[string][]byte{}
	if archEntry != nil {
		listing, importErr := i.github.Dir(ctx, token, owner, name, commit, SourceDir, notes.IsNote)
		if importErr != nil {
			githubreads.NoteFailure(ctx, importErr)
			return i.failed(ctx, parent, source, importErr, flight, mapWrite, claim)
		}
		files, importErr = i.github.DirFiles(ctx, token, owner, name, listing)
		if importErr != nil {
			switch {
			case errors.Is(importErr, notes.ErrFileTooLarge):
				importErr = &contentFailure{kind: failedFileSize, tree: archTreeSHA, err: importErr}
			case errors.Is(importErr, notes.ErrSetTooLarge):
				importErr = &contentFailure{kind: failedSetSize, tree: archTreeSHA, err: importErr}
			default:
				githubreads.NoteFailure(ctx, importErr)
			}
			return i.failed(ctx, parent, source, importErr, flight, mapWrite, claim)
		}
	}
	parsed, importErr := notes.Parse(files)
	if importErr != nil {
		return i.failed(ctx, parent, source, &contentFailure{kind: failedParse, tree: archTreeSHA, err: importErr}, flight, mapWrite, claim)
	}
	updated, importErr := i.project(ctx, source, commit, archTreeSHA, files, parsed, flight, mapWrite, claim)
	if refusesNotes(importErr) {
		return i.failed(ctx, parent, source, importErr, flight, mapWrite, claim)
	}
	return updated, importErr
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

func (i *Importer) failed(ctx, parent context.Context, source loadedSource, importErr error, flight *syncFlight, mapWrite *ciChecksMapWrite, claim *readClaim) (model.ArchitectureSource, error) {
	recordCtx := ctx
	if ctx.Err() != nil {
		recordCtx = parent
	}
	updated, err := i.recordFailure(recordCtx, source, importErr, flight, mapWrite, claim)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	return updated, importErr
}

const (
	failedParse     = "parse"
	failedFileSize  = "file_too_large"
	failedSetSize   = "set_too_large"
	failedAuthority = "authority"
)

func isAuthorityFailure(err error) bool {
	return errors.Is(err, githubapp.ErrNoInstallation) || errors.Is(err, githubapp.ErrInstallationSuspended) ||
		errors.Is(err, githubapp.ErrNoContentsRead) || errors.Is(err, githubapp.ErrRepositoryUnreadable)
}

type contentFailure struct {
	kind string
	tree string
	err  error
}

func (f *contentFailure) Error() string { return f.err.Error() }

func (f *contentFailure) Unwrap() error { return f.err }
