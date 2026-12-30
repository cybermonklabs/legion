package architecture

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
	calls      int
	ended      *syncFlight
	background *backgroundRead
}

type backgroundRead struct {
	done   chan struct{}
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

func (e *endedFlights) backgroundFor(key string) *backgroundRead {
	e.mu.Lock()
	defer e.mu.Unlock()
	entry := e.byKey[key]
	if entry == nil {
		return nil
	}
	return entry.background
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

func (i *Importer) flight(ctx context.Context, project, repo string, claim *readClaim) (*syncFlight, error) {
	flight := &syncFlight{startedAt: time.Now()}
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
	// A read ends by its own read time (readWindow), never by the call's 2 minutes, which a wait for
	// the source's row or for the answer of another read (awaitAnswer) shortens. A read the call's
	// end cut would record a failure GitHub never gave and read the source again 15 minutes later,
	// so the read stores its answer even when the caller has stopped waiting for it.
	for {
		if claim == nil {
			var covered *coveredAnswer
			if claim, covered, err = i.awaitAnswer(syncCtx, mark); err != nil {
				return flight, err
			}
			if covered != nil {
				flight.source = covered.source
				return flight, covered.err
			}
		}
		source, err := i.readClaimedSource(base, project, repo, flight, claim)
		flight.source = source
		if mark == nil || !takenFrom(err) {
			return flight, err
		}
		claim = nil
	}
}

// storedNothing says a read ended with nothing stored because it no longer held the source when
// it began or when it stored, or because the source moved: its claim is given back with no failure.
func storedNothing(err error) bool {
	return takenFrom(err) || errors.Is(err, errSourceMoved)
}

// takenFrom says a read stored nothing because a save in Settings fenced it, or another read took
// its claim once it lapsed or its read time passed: a person's sync then waits for the answer that
// covers its mark (awaitAnswer).
func takenFrom(err error) bool {
	return errors.Is(err, errFenced) || errors.Is(err, errClaimLapsed)
}

// readClaimedSource reads the source a claim holds and ends the claim (endRead). It asks GitHub
// nothing unless readWindow finds the claim live. Every request it makes ends by the read's moment
// readWindow answers, and every write of the read, a failure's included, by the claim's end; base
// ends neither sooner, but for the process's stop.
func (i *Importer) readClaimedSource(base context.Context, project, repo string, flight *syncFlight, claim *readClaim) (model.ArchitectureSource, error) {
	clk := cmp.Or[clock.Clock](i.Clock, clock.Real())
	readBy, leaseEnd, err := i.readWindow(base, clk, claim)
	if err != nil {
		i.endRead(claim, err)
		return model.ArchitectureSource{}, err
	}
	readCtx, cancel := clk.WithDeadline(base, readBy)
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
// again with no bound. A person's sync in this process may take the kept claim (keepClaim): a
// person's syncs are as many as people send.
func (i *Importer) endRead(claim *readClaim, err error) {
	if err != nil && !storedNothing(err) && !errors.Is(err, ErrNoSource) && i.owner.Err() == nil {
		if claim != nil && !claim.stored {
			i.keepClaim(claim)
		}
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
	if importErr := i.probe(ctx, source, claim, token, owner, name); importErr != nil {
		githubreads.NoteFailure(ctx, importErr)
		return i.failed(ctx, parent, source, importErr, flight, retirement, claim)
	}
	if err := i.readMarks(ctx, claim); err != nil {
		return model.ArchitectureSource{}, err
	}
	flight.headAt = time.Now()
	commit, importErr := i.github.Ref(ctx, token, owner, name, source.Branch)
	if importErr != nil {
		githubreads.NoteFailure(ctx, importErr)
		return i.failed(ctx, parent, source, importErr, flight, retirement, claim)
	}
	source.kept = source.kept.at(i.build, commit, claim)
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
	dispatchListing, importErr := i.dir(ctx, source.kept, token, owner, name, commit, dispatchDir, isDispatchEntry)
	if importErr != nil {
		source.kept.Failed = &keptPart{Dir: dispatchDir}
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
			mapWrite, importErr = i.readCIChecksMap(ctx, token, owner, name, mapRepo, commit, mapEntry, source.kept.Blobs)
			if importErr != nil {
				source.kept.Failed = &keptPart{Blob: mapEntry}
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
		listing, importErr := i.dir(ctx, source.kept, token, owner, name, commit, SourceDir, notes.IsNote)
		if importErr != nil {
			source.kept.Failed = &keptPart{Dir: SourceDir}
			githubreads.NoteFailure(ctx, importErr)
			return i.failed(ctx, parent, source, importErr, flight, mapWrite, claim)
		}
		files, importErr = i.github.DirFilesFrom(ctx, token, owner, name, listing, source.kept.Blobs)
		if importErr != nil {
			switch {
			case errors.Is(importErr, notes.ErrFileTooLarge):
				importErr = &contentFailure{kind: failedFileSize, tree: archTreeSHA, err: importErr}
			case errors.Is(importErr, notes.ErrSetTooLarge):
				importErr = &contentFailure{kind: failedSetSize, tree: archTreeSHA, err: importErr}
			default:
				source.kept.failedOnBlob(listing)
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

// readParts holds what reads that GitHub stopped answering had read of a source: the listings of
// its directories at one commit, as one build's keep rules chose their files, and its blobs by SHA.
// A tree at a commit and a blob never change, so the next read, in any process, takes them from
// here and asks GitHub only for the head, the part that failed and the parts not yet read. A read
// GitHub did not answer stores them in read_parts (unansweredColumns), with the part it failed on,
// the marks and saves its claim counted and whether a read of the streak probed already, and each
// answer drops them (answerColumns).
type readParts struct {
	Build  string                   `json:"build"`
	Commit string                   `json:"commit"`
	Trees  map[string]githubapp.Dir `json:"trees,omitempty"`
	Blobs  map[string][]byte        `json:"blobs,omitempty"`
	Failed *keptPart                `json:"failed,omitempty"`
	Marks  int64                    `json:"marks"`
	Saves  int64                    `json:"saves"`
	Probed bool                     `json:"probed,omitempty"`
}

// keptPart is the part a read GitHub stopped answering failed on after its head lookup: the
// listing of Dir at the parts' commit, or Blob.
type keptPart struct {
	Dir  string             `json:"dir,omitempty"`
	Blob *githubapp.DirFile `json:"blob,omitempty"`
}

// keptParts reads the parts read_parts holds. A value this build cannot read holds none, so the
// read asks GitHub for every part, as with no value.
func keptParts(stored *string) *readParts {
	kept := &readParts{}
	if stored != nil && json.Unmarshal([]byte(*stored), kept) != nil {
		return &readParts{}
	}
	return kept
}

// at answers the parts a read of commit by build may take: every blob, and the listings only if
// the same build listed them at the same commit. It records the marks and saves claim counted just
// before its head lookup, the events that lookup answered: a later mark makes the next read start
// from the head lookup (probe). It keeps Probed, so the streak's later reads do not probe again.
func (p *readParts) at(build, commit string, claim *readClaim) *readParts {
	at := &readParts{Build: build, Commit: commit, Trees: map[string]githubapp.Dir{}, Blobs: map[string][]byte{},
		Marks: claim.marks, Saves: claim.saves}
	if p == nil {
		return at
	}
	at.Probed = p.Probed
	maps.Copy(at.Blobs, p.Blobs)
	if p.Build == build && p.Commit == commit {
		maps.Copy(at.Trees, p.Trees)
	}
	return at
}

// failedOnBlob records as the failed part the first file of listing whose blob the parts lack: a
// read takes the blobs in the listing's order, so that is the one GitHub did not answer.
func (p *readParts) failedOnBlob(listing githubapp.Dir) {
	for _, file := range listing.Files {
		if _, held := p.Blobs[file.SHA]; !held {
			p.Failed = &keptPart{Blob: &file}
			return
		}
	}
}

// stored answers the parts as read_parts stores them, or nil when they hold nothing. The parts keep
// only the blobs a listing they hold names, so the notes and CI checks maps of a commit the branch
// left do not pile up across failed reads: they hold at most one commit's two listings and the
// blobs those name.
func (p *readParts) stored() (*string, error) {
	if p == nil {
		return nil, nil
	}
	named := map[string]bool{}
	for _, listing := range p.Trees {
		for _, file := range listing.Files {
			named[file.SHA] = true
		}
	}
	maps.DeleteFunc(p.Blobs, func(sha string, _ []byte) bool { return !named[sha] })
	if len(p.Trees) == 0 && len(p.Blobs) == 0 && p.Failed == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("keep the parts the read got: %w", err)
	}
	stored := string(encoded)
	return &stored, nil
}

// probe asks GitHub for the part the last read failed on before it asks for the head, when that
// read kept its parts, no read of the streak probed yet, and no push, save in Settings, grant or
// person's sync marked the source since. While GitHub still fails that part, the retry costs that
// one request, as the release before's next read costs its head lookup; once the part answers, the
// read looks the head up as any read does, before it stores anything, so a moved head is never
// missed. The part answered is no longer the failed one: if the head lookup fails next, the read
// after starts from it. A part GitHub keeps refusing (a purged blob's 404, a truncated tree) would
// hide every later head from a probe on each retry, so only one read of a streak probes, and each
// later read starts from the head lookup; any new mark does the same.
func (i *Importer) probe(ctx context.Context, source loadedSource, claim *readClaim, token, owner, name string) error {
	kept := source.kept
	if kept == nil || kept.Failed == nil || kept.Probed || kept.Build != i.build || kept.Marks != claim.marks || kept.Saves != claim.saves || source.granted {
		return nil
	}
	kept.Probed = true
	if blob := kept.Failed.Blob; blob != nil {
		if kept.Blobs == nil {
			kept.Blobs = map[string][]byte{}
		}
		if _, err := i.github.DirFilesFrom(ctx, token, owner, name, githubapp.Dir{Files: []githubapp.DirFile{*blob}}, kept.Blobs); err != nil {
			return err
		}
		kept.Failed = nil
		return nil
	}
	keep := notes.IsNote
	if kept.Failed.Dir == dispatchDir {
		keep = isDispatchEntry
	}
	listing, err := i.github.Dir(ctx, token, owner, name, kept.Commit, kept.Failed.Dir, keep)
	if err != nil {
		return err
	}
	if kept.Trees == nil {
		kept.Trees = map[string]githubapp.Dir{}
	}
	kept.Trees[kept.Failed.Dir] = listing
	kept.Failed = nil
	return nil
}

// dir lists dir at commit, from parts when a read of commit by this build listed it already, and
// keeps a listing it asks GitHub for in parts.
func (i *Importer) dir(ctx context.Context, parts *readParts, token, owner, name, commit, dir string, keep func(string, notes.Kind) bool) (githubapp.Dir, error) {
	if listing, held := parts.Trees[dir]; held {
		return listing, nil
	}
	listing, err := i.github.Dir(ctx, token, owner, name, commit, dir, keep)
	if err == nil {
		parts.Trees[dir] = listing
	}
	return listing, err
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
