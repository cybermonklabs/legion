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
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

const crSealDir = "seals"

const crWriterStall = 5 * time.Second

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
	rows  func(ev *crEvidenceSet, c crCut) crKeepLine
}

func crRows[T any](file string, kinds []string, cold bool, into func(*crEvidenceSet) *[]T, keep func(crCut, T) bool) crSource {
	return crSource{file: file, kinds: kinds, cold: cold, rows: func(ev *crEvidenceSet, c crCut) crKeepLine {
		return crKeepInto(into(ev), func(row T) bool { return keep(c, row) })
	}}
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
	crRows(crFileHistory, crReadKinds, false, func(ev *crEvidenceSet) *[]crHeadEvent { return &ev.history }, crCut.head),
	crRows(crFileCalls, crEveryKind, false, func(ev *crEvidenceSet) *[]crGitHubRequest { return &ev.calls }, crCut.call),
	crRows(crFileArrivals, nil, false, func(ev *crEvidenceSet) *[]crArrival { return &ev.arrivals }, crCut.arrival),
	crRows(crFileWebhooks, nil, false, func(ev *crEvidenceSet) *[]crWebhookLine { return &ev.deliveries }, crCut.webhook),
	crRows(crFilePreparation, nil, false, func(ev *crEvidenceSet) *[]crArrival { return &ev.prepared }, crCut.arrival),
	crRows(crFileColdPreparation, nil, true, func(ev *crEvidenceSet) *[]crArrival { return &ev.coldPrepared }, crCut.arrival),
	crRows(crFileColdArrivals, nil, true, func(ev *crEvidenceSet) *[]crArrival { return &ev.coldArrivals }, crCut.arrival),
	crRows(crFileLease, nil, false, func(ev *crEvidenceSet) *[]crLeaseSample { return &ev.leases }, crCut.lease),
	crRows(crFileRecord, crEveryKind, false, func(ev *crEvidenceSet) *[]crRecordRow { return &ev.records }, crCut.record),
	crLog("listener", crVerifyKinds, false, func(ev *crEvidenceSet) *[]crLogLine { return &ev.listener }),
	crLog(crDispatchA, crReadKinds, false, crDispatchSource),
	crLog(crDispatchB, crReadKinds, false, crDispatchSource),
	crLog(crDispatchC, crReadKinds, true, crDispatchSource),
}

var crNonSources = []string{
	"run.json", "latency-input.json", crSealDir + "/", crWarmDir + "/", crWarmArchive, crWarmDigest, "runtime/",
	crLogFile("initdb"), crLogFile("postgres"), crLogFile("nats"),
	"summary.json", "summary.txt", "requests.json", "listener-events.json", "dispatch-events.json", "reproduction.json", "cold-census.json",
}

type crSealedSource struct {
	File   string    `json:"file"`
	Bytes  int64     `json:"bytes"`
	Lines  int64     `json:"lines"`
	SHA256 string    `json:"sha256"`
	Failed time.Time `json:"failed"`
	Error  string    `json:"error,omitempty"`
}

type crSeal struct {
	Number    int                  `json:"number"`
	Kind      string               `json:"kind"`
	At        time.Time            `json:"at"`
	Sources   []crSealedSource     `json:"sources"`
	Observers []crBoundaryObserver `json:"observers"`
	Archive   string               `json:"archive_sha256,omitempty"`
	cutAtW    bool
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
	return !s.cutAtW && (s.Kind == crSealKindWarm || s.Kind == crSealKindCold || s.Kind == crSealKindExit)
}

func (s *crSeal) describe() string {
	if s.cutAtW {
		return fmt.Sprintf("seal %d (%s, cut at W %s)", s.Number, s.Kind, crTimeText(s.At))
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
				o.Gaps = append(o.Gaps, *r.Gap)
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
}

func newCrFileHash() *crFileHash { return &crFileHash{sha: sha256.New()} }

func (f *crFileHash) seal(path, file string, at time.Time) crSealedSource {
	if f.err == "" {
		if err := f.extend(path, -1); err != nil {
			f.failed, f.err = at, err.Error()
		}
	}
	return f.sealed(file)
}

func (f *crFileHash) sealed(file string) crSealedSource {
	return crSealedSource{File: file, Bytes: f.bytes, Lines: f.lines, SHA256: hex.EncodeToString(f.sha.Sum(nil)), Failed: f.failed, Error: f.err}
}

func (f *crFileHash) resume(path string, earlier crSealedSource, at time.Time) {
	if earlier.Bytes == 0 && earlier.Error == "" {
		return
	}
	err := f.extend(path, earlier.Bytes)
	switch {
	case earlier.Error != "":
		f.failed, f.err = earlier.Failed, earlier.Error
	case err != nil:
		f.failed, f.err = at, err.Error()
	case f.bytes != earlier.Bytes || f.lines != earlier.Lines || hex.EncodeToString(f.sha.Sum(nil)) != earlier.SHA256:
		f.failed, f.err = at, fmt.Sprintf("%s does not hold the %d bytes with sha256 %s an earlier seal holds", path, earlier.Bytes, earlier.SHA256)
	}
}

func (f *crFileHash) extend(path string, limit int64) error {
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) && f.bytes == 0 && limit < 0 {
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
	end := info.Size()
	if limit >= 0 {
		if end < limit {
			return fmt.Errorf("%s holds %d bytes, fewer than the %d an earlier seal holds", path, end, limit)
		}
		end = limit
	}
	if end < f.bytes {
		return fmt.Errorf("%s holds %d bytes, fewer than the %d an earlier seal holds", path, end, f.bytes)
	}
	r := bufio.NewReaderSize(io.NewSectionReader(file, f.bytes, end-f.bytes), 64<<10)
	for {
		line, err := crReadLine(r)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		f.sha.Write(line)
		f.bytes += int64(len(line))
		f.lines++
	}
}

type crSealer struct {
	dir     string
	next    int
	writers map[string]*crJSONL
	logs    map[string]*crFileHash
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
	s := &crSealer{dir: dir, next: 1, writers: writers, logs: map[string]*crFileHash{}}
	for _, e := range entries {
		number, _, _ := strings.Cut(e.Name(), "-")
		if n, err := strconv.Atoi(number); err == nil && n >= s.next {
			s.next = n + 1
		}
	}
	for _, src := range crSources {
		if writers[src.file] == nil {
			s.logs[src.file] = newCrFileHash()
		}
	}
	return s, nil
}

func (s *crSealer) seal(kind string, at time.Time, observers []crBoundaryObserver, archive string) (crSeal, error) {
	return s.write(crSeal{Kind: kind, At: at, Sources: s.sources(at), Observers: observers, Archive: archive})
}

func (s *crSealer) sources(at time.Time) []crSealedSource {
	deadline := at.Add(crCatchUpBound)
	if least := time.Now().Add(crWriterStall); least.After(deadline) {
		deadline = least
	}
	out := make([]crSealedSource, 0, len(crSources))
	for _, src := range crSources {
		if w := s.writers[src.file]; w != nil {
			out = append(out, w.sealed(src.file, deadline))
		} else {
			out = append(out, s.logs[src.file].seal(filepath.Join(s.dir, src.file), src.file, at))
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

func crSealFinal(dir string, at time.Time) (crSeal, error) {
	sealer, err := newCrSealer(dir, nil)
	if err != nil {
		return crSeal{}, err
	}
	if seals, _ := crReadSeals(dir); len(seals) > 0 {
		earlier := &seals[len(seals)-1]
		for _, src := range crSources {
			sealer.logs[src.file].resume(filepath.Join(dir, src.file), earlier.source(src.file), at)
		}
	}
	seal := crSeal{Kind: crSealKindFinal, At: at, Sources: sealer.sources(at)}
	kv := crLastWritten(dir, seal.source(crFileKV), at, func(e crKVEntry) (uint64, time.Time) { return e.Rev, e.T })
	notes := crLastWritten(dir, seal.source(crFileNotifications), at, func(n crNotification) (uint64, time.Time) { return n.Seq, n.T })
	seal.Observers = []crBoundaryObserver{
		{Stream: crKVStream, Filter: crKVSubjectPrefix + ">", TargetSeq: kv, WrittenSeq: kv},
		{Stream: bus.Stream, Filter: crSettlementSubjects(), TargetSeq: notes, WrittenSeq: notes},
	}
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

func crReadSealed(dir string, s *crSeal, tee func(src crSource) func(line []byte)) *crEvidenceSet {
	ev := &crEvidenceSet{at: s.At, caughtUp: s.caughtUp()}
	c := crCutOf(s.At, s.Observers)
	for _, src := range crSources {
		var each func(line []byte)
		if tee != nil {
			each = tee(src)
		}
		sealed := s.source(src.file)
		if problem := crReadSealedSource(filepath.Join(dir, src.file), sealed, src.rows(ev, c), each); problem != "" {
			ev.sources = append(ev.sources, crSourceFault{file: src.file, kinds: src.kinds, reason: problem})
		}
		if sealed.Error != "" {
			ev.sources = append(ev.sources, crSourceFault{file: src.file, kinds: src.kinds, from: sealed.Failed,
				reason: fmt.Sprintf("holds its rows only up to its writer's failure at %s: %s", crTimeText(sealed.Failed), sealed.Error)})
		}
	}
	slices.SortStableFunc(ev.dispatch, func(a, b crLogLine) int { return a.T.Compare(b.T) })
	ev.run, ev.observers = crFoldRecord(ev.records, s.Observers)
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

func crKindFiles(kind string) []string {
	var files []string
	for _, src := range crSources {
		if slices.Contains(src.kinds, kind) {
			files = append(files, src.file)
		}
	}
	return files
}

func crSealHolds(dir string, s *crSeal, files ...string) bool {
	for _, src := range crSources {
		if slices.Contains(files, src.file) && crReadSealedSource(filepath.Join(dir, src.file), s.source(src.file), src.rows(&crEvidenceSet{}, crWholeCut), nil) != "" {
			return false
		}
	}
	return true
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
