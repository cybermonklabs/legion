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

// Store keeps the records of each unit and the list of the records an invalidation withdrew.
//
// A store adds a record under its own identity and replaces no other record, so two runs that
// write a record of one unit at the same time both land. It keeps the invalidation list apart from
// the records, by record identity, so a reader that starts afresh sees it.
//
// A store copies every value a caller hands it — the unit, the records and the cause — before its
// first call back into the caller, and answers each operation from those copies alone, without
// exception. It asks each question when it first needs the answer and remembers it, so an Answers
// that edits those values, or the records a lookup returned, changes nothing the operation has
// read, and no question is asked twice.
//
// Invalidate withdraws every record that holds at the given answers and existed when it started,
// and any later one it happens to see while re-reading; a record added after it began may survive,
// and the caller invalidates again to withdraw that one. It stops at a cancelled context, returning
// what it had withdrawn, and re-reads a bounded number of times, so a writer that keeps adding
// records cannot hold it for ever.
type Store interface {
	Records(ctx context.Context, unit Unit) (RecordSet, error)
	Add(ctx context.Context, rec Record) error
	Invalidate(ctx context.Context, unit Unit, answers Answers, cause Cause) ([]RecordID, error)
	Invalidations(ctx context.Context, unit Unit) (Invalidations, error)
}

const invalidationRescans = 4

// RecordSet holds the records of one unit that a store could read, in store order, and the names of
// the records it could not read, damaged or of an unknown format.
type RecordSet struct {
	records    []Record
	unreadable []string
}

// RecordSetOf returns a set in walk order: a decision considers records[0] first. It takes its
// own copy of the records it is given.
func RecordSetOf(records ...Record) RecordSet {
	return RecordSet{records: clonedRecords(records)}
}

// Records returns the readable records in walk order, newest first.
func (s RecordSet) Records() []Record { return s.records }

// Unreadable returns the names of the unit's records that the store could not read. A unit with any
// such record runs: the store cannot tell what the run behind that record read.
func (s RecordSet) Unreadable() []string { return s.unreadable }

func (s RecordSet) unreadableError() error {
	if len(s.unreadable) == 0 {
		return nil
	}
	return fmt.Errorf("could not read %d record(s): %s", len(s.unreadable), strings.Join(s.unreadable, ", "))
}

// Cause says which run found a record wrong, at which commit, and why.
type Cause struct {
	Run    string `json:"run"`
	Commit string `json:"commit"`
	Reason string `json:"reason"`
}

// Valid reports what refuses a cause: a run, a commit or a reason that is not valid UTF-8, which
// the stored form of an invalidation cannot carry back unchanged.
func (c Cause) Valid() error {
	for what, text := range map[string]string{
		"cause run":    c.Run,
		"cause commit": c.Commit,
		"cause reason": c.Reason,
	} {
		if err := storable(what, text); err != nil {
			return err
		}
	}
	return nil
}

// Invalidations holds the cause of each record an invalidation withdrew.
type Invalidations map[RecordID]Cause

// NoInvalidations returns an empty list, which withdraws no record.
func NoInvalidations() Invalidations { return nil }

// Has reports whether a record was withdrawn.
func (i Invalidations) Has(id RecordID) bool {
	_, ok := i[id]
	return ok
}

// Cause returns why a record was withdrawn, and whether it was.
func (i Invalidations) Cause(id RecordID) (Cause, bool) {
	cause, ok := i[id]
	return cause, ok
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

func sortRecords(records []addedRecord) []Record {
	slices.SortFunc(records, func(a, b addedRecord) int {
		if order := b.added.Compare(a.added); order != 0 {
			return order
		}
		return strings.Compare(string(a.record.ID), string(b.record.ID))
	})
	sorted := make([]Record, len(records))
	for i, rec := range records {
		sorted[i] = rec.record
	}
	return sorted
}

type memory struct {
	now     func() time.Time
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
	m.mu.Lock()
	defer m.mu.Unlock()
	held := make([]addedRecord, 0, len(m.records[unit.String()]))
	for _, rec := range m.records[unit.String()] {
		held = append(held, addedRecord{record: rec.record.clone(), added: rec.added})
	}
	return RecordSet{records: sortRecords(held)}, nil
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
	if err := unit.Valid(); err != nil {
		return nil, err
	}
	if err := cause.Valid(); err != nil {
		return nil, err
	}
	unit = unit.clone()
	name := unit.String()
	answers = &askedOnce{from: answers}
	marked := []RecordID{}
	seen := map[RecordID]bool{}
	var unreadable error
	for pass := 0; pass <= invalidationRescans; pass++ {
		if err := ctx.Err(); err != nil {
			return marked, err
		}
		set, err := m.Records(ctx, unit)
		if err != nil {
			return marked, err
		}
		holding, fresh := holdingRecords(ctx, set, answers, seen)
		if err := ctx.Err(); err != nil {
			return marked, err
		}
		if !fresh {
			return marked, set.unreadableError()
		}
		m.mu.Lock()
		if m.invalid[name] == nil {
			m.invalid[name] = Invalidations{}
		}
		for _, rec := range holding {
			if _, held := m.invalid[name][rec.ID]; !held {
				m.invalid[name][rec.ID] = cause
			}
			marked = append(marked, rec.ID)
		}
		m.mu.Unlock()
		unreadable = set.unreadableError()
	}
	return marked, errors.Join(ctx.Err(), unreadable)
}

func holdingRecords(ctx context.Context, set RecordSet, answers Answers, seen map[RecordID]bool) ([]Record, bool) {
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
		if _, _, differs := firstDifference(rec, answers); differs {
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

type dir struct {
	root string
	now  func() time.Time
}

// Dir returns a store that keeps each unit's records in a directory of its own under root, one
// file per record, written whole or not at all.
func Dir(root string) Store {
	return dir{root: root, now: time.Now}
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
	return filepath.Join(dirUnitPath(d.root, unit), string(id)+recordSuffix)
}

func (d dir) invalidPath(unit Unit, id RecordID) string {
	return filepath.Join(dirUnitPath(d.root, unit), invalidDirName, string(id)+recordSuffix)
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
	path := dirUnitPath(d.root, unit)
	entries, err := readDir(path)
	if err != nil {
		return RecordSet{}, err
	}
	set := RecordSet{}
	held := []addedRecord{}
	for _, entry := range entries {
		if skipped(entry) {
			continue
		}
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

// Add writes the record under its own identity. Where the file there already holds this record, the
// moment the store first took it stands; a file that holds anything else is replaced.
func (d dir) Add(_ context.Context, rec Record) error {
	if err := rec.Valid(); err != nil {
		return err
	}
	path := d.recordPath(rec.Unit, rec.ID)
	if held, err := os.ReadFile(path); err == nil {
		if existing, _, err := DecodeRecord(held); err == nil && existing.ID == rec.ID {
			return nil
		}
	}
	data, err := EncodeRecord(rec, d.now().UTC())
	if err != nil {
		return err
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
	if err := unit.Valid(); err != nil {
		return nil, err
	}
	if err := cause.Valid(); err != nil {
		return nil, err
	}
	unit = unit.clone()
	answers = &askedOnce{from: answers}
	marked := []RecordID{}
	seen := map[RecordID]bool{}
	var unreadable error
	for pass := 0; pass <= invalidationRescans; pass++ {
		if err := ctx.Err(); err != nil {
			return marked, err
		}
		set, err := d.Records(ctx, unit)
		if err != nil {
			return marked, err
		}
		holding, fresh := holdingRecords(ctx, set, answers, seen)
		if err := ctx.Err(); err != nil {
			return marked, err
		}
		if !fresh {
			return marked, set.unreadableError()
		}
		for _, rec := range holding {
			if err := ctx.Err(); err != nil {
				return marked, err
			}
			if err := d.publish(unit, rec.ID, cause); err != nil {
				return marked, err
			}
			marked = append(marked, rec.ID)
		}
		unreadable = set.unreadableError()
	}
	return marked, errors.Join(ctx.Err(), unreadable)
}

func (d dir) publish(unit Unit, id RecordID, cause Cause) error {
	path := d.invalidPath(unit, id)
	if published(path) {
		return nil
	}
	data, err := json.Marshal(storedInvalidation{Version: InvalidationFormat, At: d.now().UTC(), Cause: cause})
	if err != nil {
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
	path := filepath.Join(dirUnitPath(d.root, unit), invalidDirName)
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
