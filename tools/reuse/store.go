package reuse

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const invalidationRescans = 4

type stepHook func(string)

func (h stepHook) at(name string) {
	if h != nil {
		h(name)
	}
}

const (
	stepScan     = "scan"
	stepListed   = "listed"
	stepRead     = "read"
	stepAnswered = "answered"
	stepWithdraw = "withdraw"
	stepReturn   = "return"
)

func (s RecordSet) unreadableError() error {
	if len(s.unreadable) == 0 {
		return nil
	}
	return fmt.Errorf("could not read %d record(s): %s", len(s.unreadable), strings.Join(s.unreadable, ", "))
}

func withUnreadable(err, unreadable error) error {
	if err == nil {
		return unreadable
	}
	if unreadable == nil {
		return err
	}
	return errors.Join(err, unreadable)
}

// InvalidationFormat is the version of the stored form of an invalidation.
const InvalidationFormat = 1

type storedInvalidation struct {
	Version int       `json:"version"`
	At      time.Time `json:"at"`
	Cause   Cause     `json:"cause"`
}

var unreadCause = Cause{Reason: "the invalidation could not be read"}

type addedRecord struct {
	record Record
	added  time.Time
}

func newestFirst(a, b addedRecord) int {
	if order := b.added.Compare(a.added); order != 0 {
		return order
	}
	return strings.Compare(string(a.record.ID), string(b.record.ID))
}

func sortRecords(records []addedRecord) []Record {
	slices.SortFunc(records, newestFirst)
	sorted := make([]Record, len(records))
	for i, rec := range records {
		sorted[i] = rec.record
	}
	return sorted
}

type memory struct {
	now     func() time.Time
	step    stepHook
	mu      sync.Mutex
	records map[string]map[RecordID]addedRecord
	invalid map[string]Invalidations
}

// Memory returns a store that holds its records for the life of the process.
func Memory() Store {
	return newMemory(time.Now)
}

func newMemory(now func() time.Time) *memory {
	return &memory{
		now:     now,
		records: map[string]map[RecordID]addedRecord{},
		invalid: map[string]Invalidations{},
	}
}

func (m *memory) Records(_ context.Context, unit Unit) (RecordSet, error) {
	if err := unit.Valid(); err != nil {
		return RecordSet{}, err
	}
	unit = unit.clone()
	held := m.held(unit.String())
	m.step.at(stepListed)
	slices.SortFunc(held, newestFirst)
	records := make([]Record, len(held))
	for i, rec := range held {
		m.step.at(stepRead)
		records[i] = rec.record.clone()
	}
	return RecordSet{records: records}, nil
}

func (m *memory) held(name string) []addedRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	held := make([]addedRecord, 0, len(m.records[name]))
	for _, rec := range m.records[name] {
		held = append(held, rec)
	}
	return held
}

func (m *memory) Add(_ context.Context, rec Record) error {
	if err := rec.Valid(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	name := rec.Unit.String()
	if m.records[name] == nil {
		m.records[name] = map[RecordID]addedRecord{}
	}
	if _, held := m.records[name][rec.ID]; held {
		return nil
	}
	m.records[name][rec.ID] = addedRecord{record: rec.clone(), added: m.now().UTC()}
	return nil
}

func (m *memory) Invalidate(ctx context.Context, unit Unit, answers Answers, cause Cause) ([]RecordID, error) {
	defer m.step.at(stepReturn)
	if err := unit.Valid(); err != nil {
		return nil, err
	}
	if err := cause.Valid(); err != nil {
		return nil, err
	}
	unit = unit.clone()
	name := unit.String()
	snap := snapshotOf(Request{Answers: answers})
	marked := []RecordID{}
	seen := map[RecordID]bool{}
	var unreadable error
	for pass := 0; pass <= invalidationRescans; pass++ {
		if err := ctx.Err(); err != nil {
			return marked, err
		}
		m.step.at(stepScan)
		set, err := m.Records(ctx, unit)
		if err != nil {
			return marked, err
		}
		holding, fresh := holdingRecords(ctx, set, snap, seen, m.step)
		if err := ctx.Err(); err != nil {
			return marked, err
		}
		if !fresh {
			return marked, set.unreadableError()
		}
		for _, rec := range holding {
			m.step.at(stepWithdraw)
			if err := ctx.Err(); err != nil {
				return marked, err
			}
			if err := m.withdraw(ctx, name, rec.ID, cause); err != nil {
				return marked, err
			}
			marked = append(marked, rec.ID)
		}
		unreadable = set.unreadableError()
	}
	return marked, errors.Join(ctx.Err(), unreadable)
}

func (m *memory) withdraw(ctx context.Context, name string, id RecordID, cause Cause) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.invalid[name] == nil {
		m.invalid[name] = Invalidations{}
	}
	if _, held := m.invalid[name][id]; !held {
		m.invalid[name][id] = cause
	}
	return nil
}

func holdingRecords(ctx context.Context, set RecordSet, snap snapshot, seen map[RecordID]bool, step stepHook) ([]Record, bool) {
	holding := []Record{}
	fresh := false
	for _, rec := range set.Records() {
		if ctx.Err() != nil {
			return holding, fresh
		}
		if seen[rec.ID] {
			continue
		}
		seen[rec.ID] = true
		fresh = true
		_, _, differs := firstDifference(rec, snap)
		step.at(stepAnswered)
		if differs {
			continue
		}
		holding = append(holding, rec)
	}
	return holding, fresh
}

func (m *memory) Invalidations(_ context.Context, unit Unit) (Invalidations, error) {
	if err := unit.Valid(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	held := Invalidations{}
	for id, cause := range m.invalid[unit.String()] {
		held[id] = cause
	}
	return held, nil
}

type dirRoot string

type dir struct {
	root dirRoot
	now  func() time.Time
	step stepHook
}

// Dir returns a store that keeps each unit's records in a directory of its own under root, one
// file per record, written whole or not at all.
//
// The root must be an absolute path that holds no ".." element, and Dir reads it as given: it
// refuses anything else before it cleans or joins any part of the path, and it reads no working
// directory at all. Both refused forms name a directory that something outside the root decides:
// a relative root names one from the working directory of the moment, and a ".." element names
// one by where the name before it leads, which a symbolic link can move. Cleaning such a path
// is what loses that: "base/child/../records", with child a link to another directory, cleans to
// "base/records", so a store made on it reads and writes a directory that is not the one the
// name reaches.
//
// The caller holds the root to naming one directory for as long as any store on it is in use,
// in every process that uses it. Nothing here can see that a name was repointed between two
// calls: a root moved or relinked while a store on it is in use leaves that store reading one
// directory and writing another, and the records of a unit in the directory it left.
func Dir(root string) (Store, error) {
	store, err := newDir(root, time.Now)
	if err != nil {
		return nil, err
	}
	return store, nil
}

func newDir(root string, now func() time.Time) (dir, error) {
	if !filepath.IsAbs(root) {
		return dir{}, fmt.Errorf("the root %q is not an absolute path, so it names a directory the working directory of the moment decides", root)
	}
	if slices.Contains(strings.Split(root, string(filepath.Separator)), "..") {
		return dir{}, fmt.Errorf(`the root %q holds a ".." element, so it names a directory a symbolic link above that element can move`, root)
	}
	return dir{root: dirRoot(root), now: now}, nil
}

func (r dirRoot) unitPath(unit Unit) string {
	return dirUnitPath(string(r), unit)
}

func dirUnitPath(root string, unit Unit) string {
	sum := sha256.Sum256([]byte(unit.String()))
	name := hex.EncodeToString(sum[:])
	return filepath.Join(root, name[:2], name)
}

const (
	invalidDirName = "invalid"
	recordSuffix   = ".json"
	writingPrefix  = "."
)

func (d dir) recordPath(unit Unit, id RecordID) string {
	return filepath.Join(d.root.unitPath(unit), string(id)+recordSuffix)
}

func (d dir) invalidPath(unit Unit, id RecordID) string {
	return filepath.Join(d.root.unitPath(unit), invalidDirName, string(id)+recordSuffix)
}

func readDir(path string) ([]os.DirEntry, error) {
	entries, err := os.ReadDir(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return entries, err
}

func skipped(entry os.DirEntry) bool {
	if strings.HasPrefix(entry.Name(), writingPrefix) {
		return true
	}
	return entry.IsDir() && entry.Name() == invalidDirName
}

func (d dir) Records(_ context.Context, unit Unit) (RecordSet, error) {
	if err := unit.Valid(); err != nil {
		return RecordSet{}, err
	}
	unit = unit.clone()
	path := d.root.unitPath(unit)
	entries, err := readDir(path)
	if err != nil {
		return RecordSet{}, err
	}
	d.step.at(stepListed)
	set := RecordSet{}
	held := []addedRecord{}
	for _, entry := range entries {
		if skipped(entry) {
			continue
		}
		d.step.at(stepRead)
		rec, added, err := readRecordFile(filepath.Join(path, entry.Name()), unit, entry.Name())
		if err != nil {
			set.unreadable = append(set.unreadable, filepath.Join(path, entry.Name()))
			continue
		}
		held = append(held, addedRecord{record: rec, added: added})
	}
	slices.Sort(set.unreadable)
	set.records = sortRecords(held)
	return set, nil
}

func readRecordFile(path string, unit Unit, name string) (Record, time.Time, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Record{}, time.Time{}, err
	}
	rec, added, err := DecodeRecord(data)
	if err != nil {
		return Record{}, time.Time{}, err
	}
	if name != string(rec.ID)+recordSuffix {
		return Record{}, time.Time{}, fmt.Errorf("record file %s is named for another identity", name)
	}
	if rec.Unit.String() != unit.String() {
		return Record{}, time.Time{}, fmt.Errorf("record file %s holds a record of %s", name, rec.Unit)
	}
	return rec, added, nil
}

func stored(path string, id RecordID) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	rec, _, err := DecodeRecord(data)
	return err == nil && rec.ID == id
}

// Add writes the record under its own identity. Where no file is there, or the file there already
// holds this record, the moment the store first took it stands, also where another writer landed
// it while this call was reading the clock: the record is landed with a link, which keeps the
// file already in place.
//
// A file that holds anything else is a damaged file, and it is replaced by a rename, which keeps
// no file. Two calls that repair such a file at the same time can land in either order, so the
// moment the repaired file carries is the moment of whichever repair landed last, not of the
// first: between the read that finds the file still damaged and the rename that replaces it,
// another call can land a repair of its own. The promise above is for a record no file holds and
// for one a file already holds, not for the repair of a damaged file.
func (d dir) Add(_ context.Context, rec Record) error {
	if err := rec.Valid(); err != nil {
		return err
	}
	path := d.recordPath(rec.Unit, rec.ID)
	if stored(path, rec.ID) {
		return nil
	}
	data, err := EncodeRecord(rec, d.now().UTC())
	if err != nil {
		return err
	}
	if err := writeNew(path, data); !errors.Is(err, os.ErrExist) {
		return err
	}
	if stored(path, rec.ID) {
		return nil
	}
	return writeWhole(path, data)
}

func writeWhole(path string, data []byte) error { return writeThen(path, data, os.Rename) }

func writeNew(path string, data []byte) error { return writeThen(path, data, os.Link) }

func writeThen(path string, data []byte, land func(from, to string) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), writingPrefix+"writing-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return land(tmp.Name(), path)
}

func (d dir) Invalidate(ctx context.Context, unit Unit, answers Answers, cause Cause) ([]RecordID, error) {
	defer d.step.at(stepReturn)
	if err := unit.Valid(); err != nil {
		return nil, err
	}
	if err := cause.Valid(); err != nil {
		return nil, err
	}
	unit = unit.clone()
	snap := snapshotOf(Request{Answers: answers})
	marked := []RecordID{}
	seen := map[RecordID]bool{}
	var unreadable error
	for pass := 0; pass <= invalidationRescans; pass++ {
		if err := ctx.Err(); err != nil {
			return marked, withUnreadable(err, unreadable)
		}
		d.step.at(stepScan)
		set, err := d.Records(ctx, unit)
		if err != nil {
			return marked, withUnreadable(err, unreadable)
		}
		unreadable = set.unreadableError()
		holding, fresh := holdingRecords(ctx, set, snap, seen, d.step)
		if err := ctx.Err(); err != nil {
			return marked, withUnreadable(err, unreadable)
		}
		if !fresh {
			return marked, unreadable
		}
		for _, rec := range holding {
			d.step.at(stepWithdraw)
			if err := ctx.Err(); err != nil {
				return marked, withUnreadable(err, unreadable)
			}
			if err := d.publish(ctx, unit, rec.ID, cause); err != nil {
				return marked, withUnreadable(err, unreadable)
			}
			marked = append(marked, rec.ID)
		}
	}
	return marked, withUnreadable(ctx.Err(), unreadable)
}

func (d dir) publish(ctx context.Context, unit Unit, id RecordID, cause Cause) error {
	path := d.invalidPath(unit, id)
	if published(path) {
		return nil
	}
	data, err := json.Marshal(storedInvalidation{Version: InvalidationFormat, At: d.now().UTC(), Cause: cause})
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := writeNew(path, data); err != nil {
		if errors.Is(err, os.ErrExist) && published(path) {
			return nil
		}
		return err
	}
	return nil
}

func published(path string) bool {
	held, err := os.Stat(path)
	return err == nil && held.Mode().IsRegular()
}

func (d dir) Invalidations(_ context.Context, unit Unit) (Invalidations, error) {
	if err := unit.Valid(); err != nil {
		return nil, err
	}
	unit = unit.clone()
	path := filepath.Join(d.root.unitPath(unit), invalidDirName)
	entries, err := readDir(path)
	if err != nil {
		return nil, err
	}
	held := Invalidations{}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), writingPrefix) {
			continue
		}
		id := RecordID(strings.TrimSuffix(entry.Name(), recordSuffix))
		held[id] = readCause(filepath.Join(path, entry.Name()))
	}
	return held, nil
}

func readCause(path string) Cause {
	data, err := os.ReadFile(path)
	if err != nil {
		return unreadCause
	}
	var stored storedInvalidation
	if err := json.Unmarshal(data, &stored); err != nil || stored.Version != InvalidationFormat {
		return unreadCause
	}
	return stored.Cause
}
