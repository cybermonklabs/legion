package architecture

import (
	"cmp"
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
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

func refusedAtCommit(err error) bool {
	var refused *store.BeforeCommitError
	return errors.As(err, &refused)
}

func (i *Importer) flight(ctx context.Context, project, repo string, claim *readClaim) (*syncFlight, error) {
	flight := &syncFlight{startedAt: time.Now()}
	if !i.running.Begin(1) {
		i.endClaim(claim)
		return flight, i.owner.Err()
	}
	defer i.running.Done()
	store.AttemptFrom(ctx).RecordDurable("an architecture sync started")
	detached := store.WithoutBeforeWrite(context.WithoutCancel(ctx))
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

// storedNothing reports a lapsed or replaced claim, a moved source, or a commit refused by the
// caller's fence. The read returns its own claim and keeps the owed mark.
func storedNothing(err error) bool {
	return takenFrom(err) || errors.Is(err, errSourceMoved) || refusedAtCommit(err)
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
// source, its claim was too old to begin, the caller's fence refused the commit, its source moved
// or is gone, or the process stopped gives the claim back now, with no failure and no retry time.
// A read that a failure of the database ended
// (an error the source's row does not record: see resolve and refusesNotes) writes nothing more but
// the parts it got (keepReadParts), its give-back included: the source keeps its mark and the claim
// stays until its lease ends, and the first claim after that reads the source again, with no
// person's sync. A give-back would let a reader of this process claim the source again at once, so a
// failure that repeats would ask GitHub again with no bound. A person's sync in this process may
// take the kept claim (keepClaim): a person's syncs are as many as people send.
func (i *Importer) endRead(claim *readClaim, err error) {
	if i.keepsClaim(err) {
		if claim != nil && !claim.stored {
			i.keepClaim(claim)
		}
		return
	}
	i.endClaim(claim)
}

// syncOnce reads the source claim holds. A read that a failure of the database ends with its claim
// kept (keepsClaim) stores the parts it got under that claim first (keepReadParts), so the read
// after the claim ends asks GitHub for none of them again.
func (i *Importer) syncOnce(ctx, parent context.Context, project, repo string, flight *syncFlight, claim *readClaim) (_ model.ArchitectureSource, readErr error) {
	source, err := i.loadSourceByRepo(ctx, project, repo)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	if source.ID != claim.id {
		return source.ArchitectureSource, errSourceMoved
	}
	defer func() {
		if i.keepsClaim(readErr) && !claim.stored {
			i.keepReadParts(parent, source, claim)
		}
	}()
	owner, name, token, importErr, err := i.resolve(ctx, &source, claim)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	if importErr != nil {
		githubreads.NoteFailure(ctx, importErr)
		return i.failed(ctx, parent, source, importErr, flight, nil, claim)
	}
	mapRepo := refs.RepoKey(source.Repo)
	defaultBranch, authority, retryMap := i.mapAuthority(ctx, token, owner, name, mapRepo, source.Branch)
	claim.retryMap = retryMap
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
	if importErr, err = i.probe(ctx, source, claim, token, owner, name, mapRepo); err != nil {
		return model.ArchitectureSource{}, err
	}
	if importErr != nil {
		githubreads.NoteFailure(ctx, loggedFailure(importErr))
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
	source.kept = source.kept.at(commit, claim)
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
	dispatchListing, importErr := i.dir(ctx, source.kept, token, owner, name, commit, dispatchDir, "")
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
			mapWrite, importErr = i.readCIChecksMap(ctx, token, owner, name, mapRepo, commit, mapEntry, source.kept.Maps)
			if importErr != nil {
				source.kept.Failed = &keptPart{Blob: mapEntry, Map: true}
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
		listing, importErr := i.dir(ctx, source.kept, token, owner, name, commit, SourceDir, archTreeSHA)
		if importErr != nil {
			source.kept.Failed = &keptPart{Dir: SourceDir}
			githubreads.NoteFailure(ctx, importErr)
			return i.failed(ctx, parent, source, importErr, flight, mapWrite, claim)
		}
		if err := i.keepSnapshotNotes(ctx, source, listing); err != nil {
			return model.ArchitectureSource{}, err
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
				githubreads.NoteFailure(ctx, loggedFailure(importErr))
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

func (i *Importer) keepSnapshotNotes(ctx context.Context, source loadedSource, listing githubapp.Dir) error {
	var stored map[string]string
	err := i.store.Pool.QueryRow(ctx, `
		select files from architecture_snapshots
		where id = (select snapshot_id from components where project_key = $1 and source_id = $2 limit 1)`,
		source.Project, source.ID).Scan(&stored)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read the stored architecture snapshot: %w", err)
	}
	for _, file := range listing.Files {
		if note, ok := stored[file.Name]; ok && gitBlobID(note) == file.SHA {
			source.kept.Blobs[file.SHA] = []byte(note)
		}
	}
	return nil
}

func gitBlobID(content string) string {
	return fmt.Sprintf("%x", sha1.Sum(fmt.Appendf(nil, "blob %d\x00%s", len(content), content)))
}

// readParts holds what reads that GitHub stopped answering had read of a source: listings of its
// directories and its blobs. A tree and a blob never change, so the next read, in any process and
// of any build, takes them from here and asks GitHub only for the head, the part that failed and
// the parts not yet read. An unanswered read stores them in read_parts with the part it failed on,
// the marks its claim counted and whether a read of the streak probed already. A completed read
// drops them once it has no retry pending.
//
// Listings holds the .dispatch listing at Commit and the notes listing a read took last, at any
// commit: a read takes that one wherever the .dispatch listing names its tree (dir). Blobs holds
// the notes' blobs, and Maps the CI checks map's. The parts stay bounded (stored): the blobs of one
// notes listing, at most notes.MaxFiles of notes.MaxSetSize bytes in all, which DirFilesFrom checks
// before it reads one; one CI checks map blob of at most notes.MaxFileSize bytes; and two listings
// of at most maxKeptEntries entries each.
type readParts struct {
	Commit   string                 `json:"commit"`
	Listings map[string]keptListing `json:"listings,omitempty"`
	Blobs    map[string][]byte      `json:"blobs,omitempty"`
	Maps     map[string][]byte      `json:"maps,omitempty"`
	Failed   *keptPart              `json:"failed,omitempty"`
	Marks    int64                  `json:"marks"`
	Probed   bool                   `json:"probed,omitempty"`
}

// keptListing is a directory listing a read got: every entry, as GitHub answered it, so that a
// read of any build applies its own keep rule to it (filtered). The listing of a directory of more
// than maxKeptEntries entries holds only the entries keptEntry takes, and says so in Rule.
type keptListing struct {
	githubapp.Dir
	Rule string `json:"rule,omitempty"`
}

// maxKeptEntries bounds the entries of a kept listing.
const maxKeptEntries = notes.MaxFiles

// keptRule names the rule keptEntry keeps the entries of a large listing by. A read of any build
// whose keep rule (keepRule) takes only entries keptEntry takes reads such a listing; a build whose
// keep rule takes an entry keptEntry does not must name another rule here, so that its reads list
// the directory again rather than take a listing that may lack the entry
// (TestTheKeptRuleHoldsEveryEntryAReadTakes).
const keptRule = "md-and-dispatch-1"

// keptEntry is the rule keptRule names: of .dispatch, the architecture folder and the CI checks map
// by name, of any kind; of the notes folder, each entry whose name ends in .md, in any case, of any
// kind. It takes every entry keepRule takes, so a read of any build takes a listing kept by it.
func keptEntry(dir string) func(string, notes.Kind) bool {
	if dir == dispatchDir {
		return func(name string, _ notes.Kind) bool { return name == archSubdirName || name == cichecks.FileName }
	}
	return func(name string, _ notes.Kind) bool { return strings.HasSuffix(strings.ToLower(name), ".md") }
}

// filtered answers the entries of the listing that keep takes.
func (l keptListing) filtered(keep func(string, notes.Kind) bool) githubapp.Dir {
	taken := githubapp.Dir{SHA: l.SHA}
	for _, file := range l.Files {
		if keep(file.Name, notes.GitKind(file.Type, file.Mode)) {
			taken.Files = append(taken.Files, file)
		}
	}
	return taken
}

// keptPart is the part a read GitHub stopped answering failed on after its head lookup: the
// listing of Dir at the parts' commit, or Blob, which is the CI checks map's where Map is set.
type keptPart struct {
	Dir  string             `json:"dir,omitempty"`
	Blob *githubapp.DirFile `json:"blob,omitempty"`
	Map  bool               `json:"map,omitempty"`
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

// at answers the parts a read of commit may take: every blob, the .dispatch listing a read got at
// commit, and the notes listing, which the read takes only where the .dispatch listing names its
// tree (dir). A listing kept whole, or by the rule this build knows (keptRule), serves a read of
// any build. It records the marks claim counted just before its head lookup, the events that
// lookup answered: a later mark makes the next read start from the head lookup (probe). It keeps
// Probed, so the streak's later reads do not probe again.
func (p *readParts) at(commit string, claim *readClaim) *readParts {
	at := &readParts{Commit: commit, Listings: map[string]keptListing{}, Blobs: map[string][]byte{}, Maps: map[string][]byte{},
		Marks: claim.marks}
	if p == nil {
		return at
	}
	at.Probed = p.Probed
	maps.Copy(at.Blobs, p.Blobs)
	maps.Copy(at.Maps, p.Maps)
	for dir, listing := range p.Listings {
		if (listing.Rule == "" || listing.Rule == keptRule) && (dir == SourceDir || p.Commit == commit) {
			at.Listings[dir] = listing
		}
	}
	return at
}

// keepListing keeps every entry of dir that GitHub listed, while they are at most maxKeptEntries;
// else the entries keptEntry takes, while those are as few; else none. It answers the entries keep
// takes.
func (p *readParts) keepListing(dir string, listing githubapp.Dir, keep func(string, notes.Kind) bool) githubapp.Dir {
	if p.Listings == nil {
		p.Listings = map[string]keptListing{}
	}
	whole := keptListing{Dir: listing}
	switch large := whole.filtered(keptEntry(dir)); {
	case len(listing.Files) <= maxKeptEntries:
		p.Listings[dir] = whole
	case len(large.Files) <= maxKeptEntries:
		p.Listings[dir] = keptListing{Dir: large, Rule: keptRule}
	default:
		delete(p.Listings, dir)
	}
	return whole.filtered(keep)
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

// stored answers the parts as read_parts stores them, or nil when they hold nothing. A listing the
// parts hold bounds the blobs: the notes listing keeps only the blobs of the notes it names, and the
// .dispatch listing only the blob of the CI checks map it names. With no such listing the blobs stay
// as they are, since a read at the next commit may take them. A read adds blobs only while it holds
// the listing that names them, so a branch that moves leaves one notes set and one map behind.
func (p *readParts) stored() (*string, error) {
	if p == nil {
		return nil, nil
	}
	for dir, blobs := range map[string]map[string][]byte{SourceDir: p.Blobs, dispatchDir: p.Maps} {
		if listing, held := p.Listings[dir]; held {
			keepNamed(blobs, listing.filtered(keepRule(dir)))
		}
	}
	if len(p.Listings) == 0 && len(p.Blobs) == 0 && len(p.Maps) == 0 && p.Failed == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("keep the parts the read got: %w", err)
	}
	stored := string(encoded)
	return &stored, nil
}

// keepNamed drops from blobs each blob that names no file of listing.
func keepNamed(blobs map[string][]byte, listing githubapp.Dir) {
	named := map[string]bool{}
	for _, file := range listing.Files {
		named[file.SHA] = true
	}
	maps.DeleteFunc(blobs, func(sha string, _ []byte) bool { return !named[sha] })
}

// probe asks GitHub for the part the last read failed on before it asks for the head, when that
// read kept its parts, no read of the streak probed yet, and no push, save in Settings, grant or
// person's sync marked the source since. A save counts as a mark: the source of kept parts is owed
// a read, and a save of an owed source adds one to read_marks (the settings trigger). probe counts
// the marks itself, after the requests that resolve the source, so a push in those requests stops
// the probe and the read starts from the head lookup. While GitHub still fails that part, the retry
// costs that one request, as the release before's next read costs its head lookup; once the part
// answers, the read looks the head up as any read does, before it stores anything, so a moved head
// is never missed. The part answered is no longer the failed one: if the head lookup fails next,
// the read after starts from it. A part GitHub keeps refusing (a purged blob's 404, a truncated
// tree) would hide every later head from a probe on each retry, so only one read of a streak
// probes, and each later read starts from the head lookup; any new mark does the same. The probe
// asks for the same part whatever build reads, since the parts hold listings every build reads
// (keptRule). It reads the CI checks map's blob as the read does (readCIChecksMap), so a map it
// refuses is not a failure.
// importErr is GitHub's failure of the part; err ends the read with nothing stored.
func (i *Importer) probe(ctx context.Context, source loadedSource, claim *readClaim, token, owner, name, mapRepo string) (importErr, err error) {
	kept := source.kept
	if kept == nil || kept.Failed == nil || kept.Probed || source.granted {
		return nil, nil
	}
	if err = i.readMarks(ctx, claim); err != nil {
		return nil, err
	}
	if kept.Marks != claim.marks {
		return nil, nil
	}
	kept.Probed = true
	switch blob := kept.Failed.Blob; {
	case blob != nil && kept.Failed.Map:
		if kept.Maps == nil {
			kept.Maps = map[string][]byte{}
		}
		_, importErr = i.readCIChecksMap(ctx, token, owner, name, mapRepo, kept.Commit, blob, kept.Maps)
	case blob != nil:
		if kept.Blobs == nil {
			kept.Blobs = map[string][]byte{}
		}
		_, importErr = i.github.DirFilesFrom(ctx, token, owner, name, githubapp.Dir{Files: []githubapp.DirFile{*blob}}, kept.Blobs)
	default:
		var listing githubapp.Dir
		if listing, importErr = i.github.Dir(ctx, token, owner, name, kept.Commit, kept.Failed.Dir, anyEntry); importErr == nil {
			kept.keepListing(kept.Failed.Dir, listing, keepRule(kept.Failed.Dir))
		}
	}
	if importErr == nil {
		kept.Failed = nil
	}
	return importErr, nil
}

// keepRule is the rule of the files a read takes from dir: the architecture folder and the CI
// checks map of .dispatch, and the notes of the architecture folder.
func keepRule(dir string) func(string, notes.Kind) bool {
	if dir == dispatchDir {
		return isDispatchEntry
	}
	return notes.IsNote
}

// anyEntry keeps every entry of a listing, which readParts keeps whole.
func anyEntry(string, notes.Kind) bool { return true }

// dir lists dir at commit by its keep rule, from the parts when they hold its listing: the
// .dispatch listing a read got at commit, or the notes listing of tree, the tree the .dispatch
// listing names. It keeps a listing it asks GitHub for in the parts.
func (i *Importer) dir(ctx context.Context, parts *readParts, token, owner, name, commit, dir, tree string) (githubapp.Dir, error) {
	if listing, held := parts.Listings[dir]; held && (dir == dispatchDir || listing.SHA == tree) {
		return listing.filtered(keepRule(dir)), nil
	}
	listing, err := i.github.Dir(ctx, token, owner, name, commit, dir, anyEntry)
	if err != nil {
		return githubapp.Dir{}, err
	}
	return parts.keepListing(dir, listing, keepRule(dir)), nil
}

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

func loggedFailure(err error) error {
	if refused, held := errors.AsType[*contentFailure](err); held {
		return errors.New("the component notes of tree " + refused.tree + " are refused: " + refused.kind)
	}
	if refusesNotes(err) {
		cause := "component_of_another_source"
		if refused := store.ReadSQLState(err).PgError(); refused != nil {
			cause = refused.Code
		}
		return errors.New("the component notes are refused: " + cause)
	}
	if file, unread := errors.AsType[*githubapp.FileError](err); unread {
		return file.Unnamed()
	}
	return err
}
