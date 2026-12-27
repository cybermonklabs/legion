package main

import (
	"bufio"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

const crSealDir = "seals"

const (
	crSealKindTick   = "tick"
	crSealKindWarm   = "warm"
	crSealKindRetain = "retain"
	crSealKindCold   = "cold"
	crSealKindExit   = "exit"
	crSealKindFinal  = "final"
)

const (
	crFileKV              = "kv.jsonl"
	crFileNotifications   = "notifications.jsonl"
	crFileHistory         = "github-heads.jsonl"
	crFileCalls           = "github-requests.jsonl"
	crFileArrivals        = "arrivals.jsonl"
	crFileWebhooks        = "webhooks.jsonl"
	crFilePreparation     = "preparation.jsonl"
	crFileColdPreparation = "cold-preparation.jsonl"
	crFileColdArrivals    = "cold-arrivals.jsonl"
	crFileLease           = "lease.jsonl"
	crFileRecord          = "record.jsonl"
)

func crLogFile(process string) string { return "logs/" + process + ".log" }

type crSource struct {
	file  string
	kinds []string
	child bool
	cold  bool
	event bool
	rows  func(ev *crEvidenceSet, c crCut) crKeepLine
}

func crRows[T any](file string, kinds []string, cold bool, into func(*crEvidenceSet) *[]T, keep func(crCut, T) bool) crSource {
	return crSource{file: file, kinds: kinds, cold: cold, rows: func(ev *crEvidenceSet, c crCut) crKeepLine {
		return crKeepInto(into(ev), func(row T) bool { return keep(c, row) })
	}}
}

func crEvents(src crSource) crSource {
	src.event = true
	return src
}

func crLog(process string, kinds []string, cold bool, into func(*crEvidenceSet) *[]crLogLine) crSource {
	file := crLogFile(process)
	return crSource{file: file, kinds: kinds, child: true, cold: cold, rows: func(ev *crEvidenceSet, c crCut) crKeepLine {
		return c.logLines(file, process, into(ev))
	}}
}

var (
	crEveryKind      = []string{crKeyVerify, crKeyRead, crEntryGiveUp}
	crVerifyKinds    = []string{crKeyVerify, crEntryGiveUp}
	crReadKinds      = []string{crKeyRead}
	crDispatchSource = func(ev *crEvidenceSet) *[]crLogLine { return &ev.dispatch }
)

var crSources = []crSource{
	crRows(crFileKV, crEveryKind, false, func(ev *crEvidenceSet) *[]crKVEntry { return &ev.kv }, crCut.kv),
	crRows(crFileNotifications, nil, false, func(ev *crEvidenceSet) *[]crNotification { return &ev.notes }, crCut.note),
	crEvents(crRows(crFileHistory, crReadKinds, false, func(ev *crEvidenceSet) *[]crHeadEvent { return &ev.history }, crCut.head)),
	crEvents(crRows(crFileCalls, crEveryKind, false, func(ev *crEvidenceSet) *[]crGitHubRequest { return &ev.calls }, crCut.call)),
	crRows(crFileArrivals, nil, false, func(ev *crEvidenceSet) *[]crArrival { return &ev.arrivals }, crCut.arrival),
	crEvents(crRows(crFileWebhooks, nil, false, func(ev *crEvidenceSet) *[]crWebhookLine { return &ev.deliveries }, crCut.webhook)),
	crRows(crFilePreparation, nil, false, func(ev *crEvidenceSet) *[]crArrival { return &ev.prepared }, crCut.arrival),
	crRows(crFileColdPreparation, nil, true, func(ev *crEvidenceSet) *[]crArrival { return &ev.coldPrepared }, crCut.arrival),
	crRows(crFileColdArrivals, nil, true, func(ev *crEvidenceSet) *[]crArrival { return &ev.coldArrivals }, crCut.arrival),
	crRows(crFileLease, nil, false, func(ev *crEvidenceSet) *[]crLeaseSample { return &ev.leases }, crCut.lease),
	crEvents(crRows(crFileRecord, crEveryKind, false, func(ev *crEvidenceSet) *[]crRecordRow { return &ev.records }, crRecordKept)),
	crLog("listener", crVerifyKinds, false, func(ev *crEvidenceSet) *[]crLogLine { return &ev.listener }),
	crLog(crDispatchA, crReadKinds, false, crDispatchSource),
	crLog(crDispatchB, crReadKinds, false, crDispatchSource),
	crLog(crDispatchC, crReadKinds, true, crDispatchSource),
}

var crNonSources = []string{
	"run.json", "latency-input.json", crSealDir + "/", crWarmDir + "/", crWarmArchive, crWarmDigest, "runtime/",
	crFileCallTimes,
	crLogFile("initdb"), crLogFile("postgres"), crLogFile("nats"),
	"summary.json", "summary.txt", "requests.json", "listener-events.json", "dispatch-events.json", "reproduction.json", "cold-census.json",
}

type crSealedSource struct {
	File    string    `json:"file"`
	Bytes   int64     `json:"bytes"`
	Lines   int64     `json:"lines"`
	SHA256  string    `json:"sha256"`
	Reached time.Time `json:"reached"`
	Failed  time.Time `json:"failed"`
	Error   string    `json:"error,omitempty"`
	Stalled bool      `json:"stalled,omitempty"`
}

type crBoundaries struct {
	Warm time.Time `json:"warm"`
	Cold time.Time `json:"cold"`
}

type crSeal struct {
	Number     int                  `json:"number"`
	Kind       string               `json:"kind"`
	At         time.Time            `json:"at"`
	Sources    []crSealedSource     `json:"sources"`
	Observers  []crBoundaryObserver `json:"observers"`
	Archive    string               `json:"archive_sha256,omitempty"`
	Boundaries *crBoundaries        `json:"boundaries,omitempty"`
	cutFrom    time.Time
	phase      time.Time
}

func (s *crSeal) source(file string) crSealedSource {
	for _, src := range s.Sources {
		if src.File == file {
			return src
		}
	}
	return crSealedSource{File: file}
}

func (s *crSeal) caughtUp() bool {
	return s.cutFrom.IsZero() && (s.Kind == crSealKindWarm || s.Kind == crSealKindCold || s.Kind == crSealKindExit)
}

func (s *crSeal) describe() string {
	if !s.cutFrom.IsZero() {
		return fmt.Sprintf("seal %d (%s, cut at %s)", s.Number, s.Kind, crTimeText(s.At))
	}
	return fmt.Sprintf("seal %d (%s at %s)", s.Number, s.Kind, crTimeText(s.At))
}

type crRecordRow struct {
	T       time.Time        `json:"t"`
	Record  *crRunRecord     `json:"record,omitempty"`
	Process *crProcessRecord `json:"process,omitempty"`
	Fault   *crFaultRecord   `json:"fault,omitempty"`
	Stream  string           `json:"stream,omitempty"`
	Gap     *crGap           `json:"gap,omitempty"`
	Note    *crFaultRecord   `json:"note,omitempty"`
}

func crRecordKept(c crCut, r crRecordRow) bool {
	return (r.Gap == nil || r.Stream != crKVStream) && c.record(r)
}

func crFoldRecord(rows []crRecordRow, observers []crBoundaryObserver) (crRunRecord, []crBoundaryObserver) {
	var run crRunRecord
	var processes []crProcessRecord
	var faults []crFaultRecord
	observers = slices.Clone(observers)
	for _, r := range rows {
		if r.Record != nil {
			run = *r.Record
		}
		if r.Process != nil {
			if i := slices.IndexFunc(processes, func(p crProcessRecord) bool { return p.Name == r.Process.Name && p.PID == r.Process.PID }); i >= 0 {
				processes[i] = *r.Process
			} else {
				processes = append(processes, *r.Process)
			}
		}
		if r.Fault != nil {
			faults = append(faults, *r.Fault)
		}
		for i := range observers {
			o := &observers[i]
			switch {
			case r.Stream == "" || o.Stream != r.Stream:
			case r.Gap != nil && r.Gap.From <= o.cut():
				if !slices.ContainsFunc(o.Gaps, func(g crGap) bool { return g.From == r.Gap.From && g.To == r.Gap.To }) {
					o.Gaps = append(o.Gaps, *r.Gap)
				}
			case r.Note != nil:
				o.Errors = append(o.Errors, *r.Note)
			}
		}
	}
	run.Processes, run.Errors = processes, faults
	return run, observers
}

func crSealName(number int, kind string) string { return fmt.Sprintf("%04d-%s.json", number, kind) }

type crFileHash struct {
	bytes  int64
	lines  int64
	sha    hash.Hash
	failed time.Time
	err    string
	held   *crSealedSource
}

func newCrFileHash() *crFileHash { return &crFileHash{sha: sha256.New()} }

func (f *crFileHash) seal(path, file string, at time.Time) crSealedSource {
	if f.held == nil && f.err == "" {
		if err := f.extend(path); err != nil {
			f.failed, f.err = at, err.Error()
		}
	}
	return f.sealed(file)
}

func (f *crFileHash) sealed(file string) crSealedSource {
	if f.held != nil {
		s := *f.held
		s.File = file
		return s
	}
	return crSealedSource{File: file, Bytes: f.bytes, Lines: f.lines, SHA256: hex.EncodeToString(f.sha.Sum(nil)), Failed: f.failed, Error: f.err}
}

func (f *crFileHash) resume(path string, earlier crSealedSource, src crSource) {
	kept := earlier.Error != "" && (!earlier.Stalled || src.event)
	if kept || crReadSealedSource(path, earlier, src.rows(&crEvidenceSet{}, crWholeCut), f.add) != "" {
		f.held = &earlier
		return
	}
	if earlier.Stalled {
		if err := f.extend(path); err != nil || f.lines == earlier.Lines {
			f.held = &earlier
		}
	}
}

func (f *crFileHash) add(line []byte) {
	f.sha.Write(line)
	f.bytes += int64(len(line))
	f.lines++
}

func (f *crFileHash) extend(path string) error {
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) && f.bytes == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Size() < f.bytes {
		return fmt.Errorf("%s holds %d bytes, fewer than the %d an earlier seal holds", path, info.Size(), f.bytes)
	}
	r := bufio.NewReaderSize(io.NewSectionReader(file, f.bytes, info.Size()-f.bytes), 64<<10)
	for {
		line, err := crReadLine(r)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		f.add(line)
	}
}

type crSealer struct {
	mu         sync.Mutex
	dir        string
	next       int
	writers    map[string]*crJSONL
	logs       map[string]*crFileHash
	bound      time.Duration
	now        func() time.Time
	boundaries crBoundaries
}

func newCrSealer(dir string, writers map[string]*crJSONL) (*crSealer, error) {
	seals := filepath.Join(dir, crSealDir)
	if err := os.MkdirAll(seals, 0o700); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(seals)
	if err != nil {
		return nil, err
	}
	s := &crSealer{dir: dir, next: 1, writers: writers, logs: map[string]*crFileHash{}, bound: crCatchUpBound, now: func() time.Time { return time.Now().UTC() }}
	latest := 0
	for _, e := range entries {
		number, _, _ := strings.Cut(e.Name(), "-")
		if n, err := strconv.Atoi(number); err == nil && n >= s.next {
			s.next = n + 1
		}
		var prior crSeal
		if readJSONFile(filepath.Join(seals, e.Name()), &prior) == nil && prior.Boundaries != nil && prior.Number > latest {
			s.boundaries, latest = *prior.Boundaries, prior.Number
		}
	}
	for _, src := range crSources {
		if writers[src.file] == nil {
			s.logs[src.file] = newCrFileHash()
		}
	}
	return s, nil
}

func (s *crSealer) boundary(kind string, observers []*crStreamObserver, mark func(at time.Time), archive string) (crSeal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, release := s.stamp()
	defer release()
	seal := s.begin(kind, at, archive)
	deadline := at.Add(s.bound)
	marked := make(chan struct{})
	go func() {
		if mark != nil {
			mark(at)
		}
		close(marked)
	}()
	seal.Observers = crObserve(at, deadline, observers, seal.caughtUp())
	var late error
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-marked:
	case <-timer.C:
		select {
		case <-marked:
		default:
			late = fmt.Errorf("the %s seal's record write did not end within %s of its moment", kind, s.bound)
		}
	}
	seal.Sources = s.sources(at, deadline, seal.Observers)
	written, err := s.write(seal)
	return written, errors.Join(err, late)
}

func (s *crSealer) begin(kind string, at time.Time, archive string) crSeal {
	switch kind {
	case crSealKindWarm:
		s.boundaries.Warm = at
	case crSealKindCold:
		s.boundaries.Cold = at
	}
	boundaries := s.boundaries
	return crSeal{Kind: kind, At: at, Archive: archive, Boundaries: &boundaries}
}

func (s *crSealer) stamp() (time.Time, func()) {
	releases := make([]func(), 0, len(s.writers))
	for _, w := range s.writers {
		releases = append(releases, w.hold())
	}
	return s.now(), func() {
		for _, release := range releases {
			release()
		}
	}
}

func crObserve(at, deadline time.Time, observers []*crStreamObserver, catchUp bool) []crBoundaryObserver {
	observed := make([]crBoundaryObserver, len(observers))
	var wg sync.WaitGroup
	for i, o := range observers {
		wg.Go(func() { observed[i] = o.snapshot(at, deadline, catchUp) })
	}
	wg.Wait()
	return observed
}

func (s *crSealer) sources(at, deadline time.Time, observers []crBoundaryObserver) []crSealedSource {
	out := make([]crSealedSource, 0, len(crSources))
	for _, src := range crSources {
		w := s.writers[src.file]
		if w == nil {
			out = append(out, s.logs[src.file].seal(filepath.Join(s.dir, src.file), src.file, at))
			continue
		}
		state := w.sealed(at, deadline, s.now)
		out = append(out, state.source(src.file))
		for i := range observers {
			if observers[i].writer == w {
				observers[i].take(state, at)
			}
		}
	}
	return out
}

func (s *crSealer) write(seal crSeal) (crSeal, error) {
	seal.Number = s.next
	if err := crWriteSeal(s.dir, seal); err != nil {
		return seal, err
	}
	s.next++
	return seal, nil
}

const crNoTarget = "no target: the wrapper's final seal has no live observer to read one"

func crSealFinal(dir string, at time.Time) (crSeal, error) {
	sealer, err := newCrSealer(dir, nil)
	if err != nil {
		return crSeal{}, err
	}
	seals, _ := crReadSeals(dir)
	if len(seals) > 0 {
		earlier := &seals[len(seals)-1]
		for _, src := range crSources {
			sealer.logs[src.file].resume(filepath.Join(dir, src.file), earlier.source(src.file), src)
		}
	}
	var boundaries *crBoundaries
	for i := len(seals) - 1; i >= 0; i-- {
		if seals[i].Boundaries != nil {
			state := *seals[i].Boundaries
			boundaries = &state
			break
		}
	}
	seal := crSeal{Kind: crSealKindFinal, At: at, Boundaries: boundaries, Observers: []crBoundaryObserver{
		{Stream: crKVStream, Filter: crKVSubjectPrefix + ">", Error: crNoTarget},
		{Stream: bus.Stream, Filter: crSettlementSubjects(), Error: crNoTarget},
	}}
	seal.Sources = sealer.sources(at, at.Add(crCatchUpBound), seal.Observers)
	seal.Observers[0].WrittenSeq = crLastWritten(dir, seal.source(crFileKV), at, func(e crKVEntry) (uint64, time.Time) { return e.Rev, e.T })
	seal.Observers[1].WrittenSeq = crLastWritten(dir, seal.source(crFileNotifications), at, func(n crNotification) (uint64, time.Time) { return n.Seq, n.T })
	return sealer.write(seal)
}

func crLastWritten[T any](dir string, sealed crSealedSource, at time.Time, seq func(T) (uint64, time.Time)) uint64 {
	var last uint64
	crReadSealedSource(filepath.Join(dir, sealed.File), sealed, func(line []byte) (bool, error) {
		var row T
		if err := json.Unmarshal(line, &row); err != nil {
			return false, err
		}
		if n, t := seq(row); !t.After(at) {
			last = max(last, n)
		}
		return false, nil
	}, nil)
	return last
}

func runCIRequestedSeal(args []string) error {
	fs := flag.NewFlagSet("ci-requested-seal", flag.ExitOnError)
	dir := fs.String("out", "", "evidence directory of a ci-requested run whose loadgen exited without a seal at that exit (required)")
	var at time.Time
	fs.Func("at", "loadgen's exit as the caller saw it, in RFC 3339 (required)", func(s string) (err error) {
		at, err = time.Parse(time.RFC3339Nano, s)
		return err
	})
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if *dir == "" || at.IsZero() || fs.NArg() != 0 {
		return errors.New("usage: loadgen ci-requested-seal -out <evidence-directory> -at <RFC 3339 time>")
	}
	s, err := crSealFinal(*dir, at.UTC())
	if err != nil {
		return err
	}
	fmt.Println(filepath.Join(*dir, crSealDir, crSealName(s.Number, s.Kind)))
	return nil
}

func crWriteSeal(dir string, s crSeal) error {
	path := filepath.Join(dir, crSealDir, crSealName(s.Number, s.Kind))
	switch _, err := os.Lstat(path); {
	case err == nil:
		return fmt.Errorf("%s exists: a seal is never rewritten", path)
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(b, '\n'), 0o600)
}

func crReadSeals(dir string) ([]crSeal, []string) {
	entries, err := os.ReadDir(filepath.Join(dir, crSealDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, []string{"the seals cannot be listed: " + err.Error()}
	}
	var seals []crSeal
	var problems []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || strings.HasPrefix(name, ".") {
			continue
		}
		var s crSeal
		if err := readJSONFile(filepath.Join(dir, crSealDir, name), &s); err != nil || crSealName(s.Number, s.Kind) != name {
			problems = append(problems, fmt.Sprintf("%s/%s is no readable seal of its own name (%v), so it decides nothing", crSealDir, name, err))
			continue
		}
		seals = append(seals, s)
	}
	slices.SortFunc(seals, func(a, b crSeal) int { return cmp.Compare(a.Number, b.Number) })
	return seals, problems
}

type crSourceFault struct {
	file   string
	kinds  []string
	from   time.Time
	reason string
}

func (f crSourceFault) describe() string { return "source " + f.file + " " + f.reason }

type crKVPrefix struct {
	last          uint64
	stored        time.Time
	holes         []crGap
	written       uint64
	writtenStored time.Time
}

func (p *crKVPrefix) add(e crKVEntry) bool {
	if p.last != 0 && e.Rev > p.last+1 {
		p.holes = append(p.holes, crGap{From: p.last + 1, To: e.Rev - 1, After: p.stored})
	}
	if e.Rev == p.written {
		p.writtenStored = e.T
	}
	p.last, p.stored = e.Rev, e.T
	return true
}

type crKVProof struct {
	through time.Time
	targets []*crSeal
}

func crKVTarget(s *crSeal, phase time.Time) (uint64, int64, bool) {
	captured := s.At
	if !s.cutFrom.IsZero() {
		captured = s.cutFrom
	}
	if phase.IsZero() || captured.Before(phase) || s.Kind == crSealKindFinal || s.source(crFileKV).Error != "" {
		return 0, 0, false
	}
	var target crBoundaryObserver
	found := false
	for _, o := range s.Observers {
		if o.Stream != crKVStream {
			continue
		}
		if found {
			return 0, 0, false
		}
		target, found = o, true
	}
	return target.TargetSeq, target.TargetStreamCreated, found && target.Error == "" && target.TargetStreamCreated > 0 && target.Filter == crKVSubjectPrefix+">"
}

func crKVRecordIdentity(dir string, s *crSeal, allowStallAfter time.Time) int64 {
	src := s.source(crFileRecord)
	if src.Error != "" && (allowStallAfter.IsZero() || !src.Stalled || !src.Failed.After(allowStallAfter)) {
		return 0
	}
	var identity int64
	conflict := false
	problem := crReadSealedSource(filepath.Join(dir, crFileRecord), src, func(line []byte) (bool, error) {
		var row crRecordRow
		if err := json.Unmarshal(line, &row); err != nil {
			return false, err
		}
		if row.Record != nil {
			next := row.Record.KVIdentity
			if next < 0 || identity > 0 && next != identity {
				conflict = true
			}
			identity = next
		}
		return false, nil
	}, nil)
	if problem != "" || conflict {
		return 0
	}
	return identity
}

func (p *crKVProof) gapCap(dir string, s *crSeal, identity int64) (uint64, bool) {
	if s.phase.IsZero() || identity <= 0 || len(p.targets) == 0 || crKVRecordIdentity(dir, s, s.phase) != identity {
		return 0, false
	}
	var limit uint64
	found := false
	for _, target := range p.targets {
		seq, created, ok := crKVTarget(target, s.phase)
		if !ok || created != identity || found && seq >= limit {
			continue
		}
		if target.source(crFileRecord).Error != "" || target.Number != s.Number && crKVRecordIdentity(dir, target, time.Time{}) != identity {
			continue
		}
		limit, found = seq, true
	}
	return limit, found
}

func crProvenKV(s *crSeal, earlier []crSeal, rows *[]crKVEntry) (func(line []byte), *crKVProof) {
	held := s.source(crFileKV)
	var pending []*crSeal
	for i := range earlier {
		e := &earlier[i]
		coverage := e.Number < s.Number && !e.At.After(s.At)
		_, _, target := crKVTarget(e, s.phase)
		if e.Number != s.Number && e.source(crFileKV).Bytes <= held.Bytes && (coverage || target) {
			pending = append(pending, e)
		}
	}
	if _, _, ok := crKVTarget(s, s.phase); ok {
		pending = append(pending, s)
	}
	slices.SortStableFunc(pending, func(a, b *crSeal) int { return cmp.Compare(a.source(crFileKV).Bytes, b.source(crFileKV).Bytes) })
	sha := sha256.New()
	var size, lines int64
	proof := &crKVProof{}
	prove := func() {
		for len(pending) > 0 && pending[0].source(crFileKV).Bytes <= size {
			e := pending[0]
			pending = pending[1:]
			src := e.source(crFileKV)
			o, ok := crKVAt(e.Observers)
			if !ok || src.Bytes != size || src.Lines != lines || int64(len(*rows)) != lines || src.SHA256 != hex.EncodeToString(sha.Sum(nil)) {
				continue
			}
			if _, _, ok := crKVTarget(e, s.phase); ok {
				proof.targets = append(proof.targets, e)
			}
			if e.Number >= s.Number || e.At.After(s.At) {
				continue
			}
			o.prefix = &crKVPrefix{written: o.WrittenSeq}
			for i := len(*rows) - 1; i >= 0; i-- {
				if (*rows)[i].Rev == o.WrittenSeq {
					o.prefix.writtenStored = (*rows)[i].T
					break
				}
			}
			if n := len(*rows); n > 0 {
				o.prefix.last, o.prefix.stored = (*rows)[n-1].Rev, (*rows)[n-1].T
			}
			if t := o.tailFrom(e.At); t.After(proof.through) {
				proof.through = t
			}
		}
	}
	prove()
	return func(line []byte) {
		sha.Write(line)
		size += int64(len(line))
		lines++
		prove()
	}, proof
}

func crReadSealed(dir string, s *crSeal, earlier []crSeal, tee func(src crSource) func(line []byte)) *crEvidenceSet {
	ev := &crEvidenceSet{at: s.At, caughtUp: s.caughtUp()}
	observers := slices.Clone(s.Observers)
	c := crCutOf(s.At, observers)
	var kvProof *crKVProof
	for _, src := range crSources {
		var each func(line []byte)
		if tee != nil {
			each = tee(src)
		}
		sealed := s.source(src.file)
		var prefix *crKVPrefix
		var proven *crKVProof
		var keep crKeepLine
		if src.file == crFileKV {
			kv, _ := crKVAt(observers)
			prefix = &crKVPrefix{written: kv.WrittenSeq}
			keep = crKeepInto(&ev.kv, prefix.add)
			var prove func(line []byte)
			prove, proven = crProvenKV(s, earlier, &ev.kv)
			if copied := each; copied != nil {
				each = func(line []byte) {
					copied(line)
					prove(line)
				}
			} else {
				each = prove
			}
		} else {
			keep = src.rows(ev, c)
		}
		problem := crReadSealedSource(filepath.Join(dir, src.file), sealed, keep, each)
		if problem != "" {
			ev.sources = append(ev.sources, crSourceFault{file: src.file, kinds: src.kinds, reason: problem})
		}
		if sealed.Error != "" {
			ev.sources = append(ev.sources, crSourceFault{file: src.file, kinds: src.kinds, from: sealed.Failed,
				reason: fmt.Sprintf("holds its rows only up to its writer's failure at %s: %s", crTimeText(sealed.Failed), sealed.Error)})
		}
		if prefix == nil {
			continue
		}
		for i := range observers {
			if o := &observers[i]; o.Stream == crKVStream {
				o.prefix, o.Gaps, o.WrittenStored = nil, nil, time.Time{}
				if problem == "" {
					o.prefix, o.Gaps, o.proven = prefix, prefix.holes, proven.through
					kvProof = proven
				}
			}
		}
		c = crCutOf(s.At, observers)
		ev.kv = slices.DeleteFunc(ev.kv, func(e crKVEntry) bool { return !c.kv(e) })
	}
	slices.SortStableFunc(ev.dispatch, func(a, b crLogLine) int { return a.T.Compare(b.T) })
	var gaps []crRecordRow
	for i := range observers {
		for _, g := range observers[i].Gaps {
			if row := (crRecordRow{Stream: observers[i].Stream, Gap: &g}); c.record(row) {
				gaps = append(gaps, row)
			}
		}
		observers[i].Gaps = nil
	}
	ev.run, ev.observers = crFoldRecord(append(gaps, ev.records...), observers)
	if kvProof != nil {
		if limit, ok := kvProof.gapCap(dir, s, ev.run.KVIdentity); ok {
			for i := range ev.observers {
				o := &ev.observers[i]
				if o.Stream == crKVStream {
					o.Gaps = slices.DeleteFunc(o.Gaps, func(g crGap) bool { return g.From > limit })
				}
			}
		}
	}
	return ev
}

func crReadSealedSource(path string, sealed crSealedSource, keep crKeepLine, each func(line []byte)) string {
	if sealed.Bytes == 0 {
		return ""
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Sprintf("is missing, and the seal holds %d bytes of it", sealed.Bytes)
	}
	if err != nil {
		return "cannot be read: " + err.Error()
	}
	defer f.Close()
	r := bufio.NewReaderSize(io.LimitReader(f, sealed.Bytes), 64<<10)
	h := sha256.New()
	var n, lines int64
	var undecodable error
	for {
		line, err := crReadLine(r)
		n += int64(len(line))
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "cannot be read: " + err.Error()
		}
		h.Write(line)
		lines++
		if _, derr := keep(line); derr != nil && undecodable == nil {
			undecodable = derr
		}
		if each != nil {
			each(line)
		}
	}
	if sum := hex.EncodeToString(h.Sum(nil)); n != sealed.Bytes || lines != sealed.Lines || sum != sealed.SHA256 {
		return fmt.Sprintf("changed after the seal: its first %d bytes are not the %d complete lines with sha256 %s the seal holds", sealed.Bytes, sealed.Lines, sealed.SHA256)
	}
	if undecodable != nil {
		return "holds a line inside the seal that does not decode: " + undecodable.Error()
	}
	return ""
}

var crWholeCut = crCut{At: time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC), KV: ^uint64(0), Notes: ^uint64(0)}

func crReadWhole(dir string, run crRunRecord) (*crEvidenceSet, error) {
	ev := &crEvidenceSet{run: run}
	for _, src := range crSources {
		if src.cold || src.file == crFileRecord {
			continue
		}
		path := filepath.Join(dir, src.file)
		if _, err := os.Stat(path); err != nil {
			return nil, err
		}
		sealed := newCrFileHash().seal(path, src.file, time.Now().UTC())
		if sealed.Error != "" {
			return nil, errors.New(sealed.Error)
		}
		if problem := crReadSealedSource(path, sealed, src.rows(ev, crWholeCut), nil); problem != "" {
			return nil, fmt.Errorf("%s %s", path, problem)
		}
	}
	slices.SortStableFunc(ev.dispatch, func(a, b crLogLine) int { return a.T.Compare(b.T) })
	return ev, nil
}
