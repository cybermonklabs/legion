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
type Store interface {
	Records(ctx context.Context, unit Unit) (RecordSet, error)
	Add(ctx context.Context, rec Record) error
	Invalidate(ctx context.Context, unit Unit, answers Answers, cause Cause) ([]RecordID, error)
	Invalidations(ctx context.Context, unit Unit) (Invalidations, error)
}

// RecordSet holds the records of one unit that a store could read, in store order, and the names of
// the records it could not read, damaged or of an unknown format.
type RecordSet struct {
	records    []Record
	unreadable []string
}

// RecordSetOf returns a set in walk order: a decision considers records[0] first.
func RecordSetOf(records ...Record) RecordSet {
	return RecordSet{records: records}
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

// unreadCause stands for an invalidation the store could not read. The record stays withdrawn: a
// cause that cannot be read is no ground to reuse the record it withdrew.
var unreadCause = Cause{Reason: "the invalidation could not be read"}

func holdsAt(rec Record, answers Answers) bool {
	for _, read := range rec.Reads {
		if !read.Answer.Equal(answers.Answer(read.Question)) {
			return false
		}
	}
	return true
}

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
	m.mu.Lock()
	defer m.mu.Unlock()
	held := make([]addedRecord, 0, len(m.records[unit.String()]))
	for _, rec := range m.records[unit.String()] {
		held = append(held, rec)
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
	m.records[name][rec.ID] = addedRecord{record: rec, added: m.now().UTC()}
	return nil
}

func (m *memory) Invalidate(ctx context.Context, unit Unit, answers Answers, cause Cause) ([]RecordID, error) {
	set, err := m.Records(ctx, unit)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	name := unit.String()
	marked := []RecordID{}
	for _, rec := range set.Records() {
		if !holdsAt(rec, answers) {
			continue
		}
		marked = append(marked, rec.ID)
		if m.invalid[name] == nil {
			m.invalid[name] = Invalidations{}
		}
		if _, held := m.invalid[name][rec.ID]; !held {
			m.invalid[name][rec.ID] = cause
		}
	}
	return marked, set.unreadableError()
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

// dirUnitPath returns the directory that holds a unit's records. The directory is named by the
// SHA-256 of the unit's name, so a name of any length and of any byte reaches a path, and a reader
// finds a unit's records by its name alone.
func dirUnitPath(root string, unit Unit) string {
	sum := sha256.Sum256([]byte(unit.String()))
	name := hex.EncodeToString(sum[:])
	return filepath.Join(root, name[:2], name)
}

const (
	invalidDirName = "invalid"
	recordSuffix   = ".json"
	// writingPrefix names a file a write is still filling. A crash leaves one behind, and a
	// reader passes it by rather than counting the unit's records as unreadable.
	writingPrefix = "."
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

func kept(entry os.DirEntry) bool {
	return !entry.IsDir() && !strings.HasPrefix(entry.Name(), writingPrefix)
}

func (d dir) Records(_ context.Context, unit Unit) (RecordSet, error) {
	if err := unit.Valid(); err != nil {
		return RecordSet{}, err
	}
	path := dirUnitPath(d.root, unit)
	entries, err := readDir(path)
	if err != nil {
		return RecordSet{}, err
	}
	set := RecordSet{}
	held := []addedRecord{}
	for _, entry := range entries {
		if !kept(entry) {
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

// Add writes the record under its own identity. A readable file already there holds this same
// record, identity being the record's content, so the moment the store first took it stands.
func (d dir) Add(_ context.Context, rec Record) error {
	if err := rec.Valid(); err != nil {
		return err
	}
	path := d.recordPath(rec.Unit, rec.ID)
	if held, err := os.ReadFile(path); err == nil {
		if _, _, err := DecodeRecord(held); err == nil {
			return nil
		}
	}
	data, err := EncodeRecord(rec, d.now().UTC())
	if err != nil {
		return err
	}
	return writeWhole(path, data)
}

func writeWhole(path string, data []byte) error {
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
	return os.Rename(tmp.Name(), path)
}

func (d dir) Invalidate(ctx context.Context, unit Unit, answers Answers, cause Cause) ([]RecordID, error) {
	set, err := d.Records(ctx, unit)
	if err != nil {
		return nil, err
	}
	marked := []RecordID{}
	for _, rec := range set.Records() {
		if !holdsAt(rec, answers) {
			continue
		}
		marked = append(marked, rec.ID)
		path := d.invalidPath(unit, rec.ID)
		if _, err := os.Stat(path); err == nil {
			continue
		}
		data, err := json.Marshal(storedInvalidation{Version: InvalidationFormat, At: d.now().UTC(), Cause: cause})
		if err != nil {
			return marked, err
		}
		if err := writeWhole(path, data); err != nil {
			return marked, err
		}
	}
	return marked, set.unreadableError()
}

func (d dir) Invalidations(_ context.Context, unit Unit) (Invalidations, error) {
	if err := unit.Valid(); err != nil {
		return nil, err
	}
	path := filepath.Join(dirUnitPath(d.root, unit), invalidDirName)
	entries, err := readDir(path)
	if err != nil {
		return nil, err
	}
	held := Invalidations{}
	for _, entry := range entries {
		if !kept(entry) {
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
