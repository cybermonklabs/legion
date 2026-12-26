// Package reuse decides whether a unit of work can take the result of an earlier run.
//
// A unit of work is a test, a module build, a pipeline stage or an analysis step. A run records
// what the unit read and what it produced; a later run asks the same questions, and reuses a record
// whose answers have not moved. The record, the store, the decision, the audit sample and the
// report are the parts of that cycle; the decision itself is the rule the Lean proof in
// tools/reuse/proof models.
//
// What this package holds itself to: it copies every value a caller hands it — the unit, the
// records, the invalidation list and the trusted writers — before its first call back into the
// caller, and judges one decision or one invalidation from those copies alone, without exception.
// It asks each question when it first needs the answer, not before, and remembers that answer for
// the rest of the operation, so no question is asked twice. An Answers that edits the values it
// was given, or the records a lookup returned, changes nothing the operation has judged.
//
// What a caller holds itself to: a record marked Complete describes a run that has ended, with its
// final result and every read it made. Nothing here can see a producer, so nothing here can check
// that, and the Lean proof of the decision assumes it; a caller whose run is still going writes
// Complete false. Answers to different questions that come from one source are the caller's to
// keep consistent with each other: this package asks each question once, and never asks what one
// answer implies about another.
package reuse

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// UnitKind is the kind of work a unit does.
type UnitKind string

// The kinds of unit a record can be made for.
const (
	UnitTest          UnitKind = "test"
	UnitModuleBuild   UnitKind = "module-build"
	UnitPipelineStage UnitKind = "pipeline-stage"
	UnitAnalysisStep  UnitKind = "analysis-step"
)

// Unit names one unit of work. Name holds the parts of the unit's name, most general first; for a
// test: target, package, test, subtest path.
type Unit struct {
	Kind UnitKind `json:"kind"`
	Name []string `json:"name"`
}

// Question names something a unit read: a declaration, a file, a directory, an environment
// variable, a service, a program.
type Question struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// Answer is what a question answered. Absent says the world has no such thing, which is an answer
// of its own and not a missing one; an absent answer carries no hash, and a record that gives one
// a hash is refused.
type Answer struct {
	Absent bool   `json:"absent,omitempty"`
	Hash   string `json:"hash,omitempty"`
}

// Equal reports whether two answers say the same thing. An absent answer and an empty hash are not
// the same answer, and an absent answer says nothing by its hash.
func (a Answer) Equal(b Answer) bool {
	if a.Absent || b.Absent {
		return a.Absent == b.Absent
	}
	return a.Hash == b.Hash
}

// Read is one question a unit asked and the answer it got.
type Read struct {
	Question Question `json:"question"`
	Answer   Answer   `json:"answer"`
}

// ResultKind says what a unit produced.
type ResultKind string

// The kinds of result a record can hold.
const (
	ResultPass    ResultKind = "pass"
	ResultFailure ResultKind = "failure"
	ResultValue   ResultKind = "value"
)

// Result is what a unit produced: a pass, a failure, or a value such as a module build's output or
// an analysis step's summary.
type Result struct {
	Kind ResultKind `json:"kind"`
	Hash string     `json:"hash,omitempty"`
}

// RecordID is a record's identity, the hex SHA-256 of its content.
type RecordID string

// Record is what one run of one unit read and produced. Complete says the run ended and this
// result is its final one: the core cannot see a producer, so a caller writes a record with
// Complete only after the run it describes has finished, and writes an unfinished run, if at all,
// with Complete false. A record that is not complete is never reused.
type Record struct {
	ID       RecordID `json:"id"`
	Unit     Unit     `json:"unit"`
	Result   Result   `json:"result"`
	Run      string   `json:"run"`
	Commit   string   `json:"commit"`
	Reads    []Read   `json:"reads,omitempty"`
	Writer   string   `json:"writer"`
	Complete bool     `json:"complete"`
}

// RecordFormat is the version of the stored form of a record. A store reads no other version.
const RecordFormat = 1

// NewRecord returns the record of one run of a unit, with the identity its content gives it. It
// takes its own copy of the unit name and the reads it is given.
func NewRecord(unit Unit, result Result, run, commit, writer string, reads []Read, complete bool) Record {
	rec := Record{Unit: unit.clone(), Result: result, Run: run, Commit: commit, Reads: slices.Clone(reads), Writer: writer, Complete: complete}
	rec.ID = rec.identity()
	return rec
}

func (r Record) clone() Record {
	copied := r
	copied.Unit.Name = slices.Clone(r.Unit.Name)
	copied.Reads = slices.Clone(r.Reads)
	return copied
}

func (r Record) identity() RecordID {
	h := sha256.New()
	writePart(h, string(r.Unit.Kind))
	writeCount(h, len(r.Unit.Name))
	for _, part := range r.Unit.Name {
		writePart(h, part)
	}
	writePart(h, string(r.Result.Kind))
	writePart(h, r.Result.Hash)
	writePart(h, r.Run)
	writePart(h, r.Commit)
	writePart(h, r.Writer)
	writeBool(h, r.Complete)
	writeCount(h, len(r.Reads))
	for _, read := range r.Reads {
		writePart(h, read.Question.Kind)
		writePart(h, read.Question.Name)
		writeBool(h, read.Answer.Absent)
		writePart(h, read.Answer.Hash)
	}
	return RecordID(hex.EncodeToString(h.Sum(nil)))
}

func writePart(h hash.Hash, part string) {
	writeCount(h, len(part))
	_, _ = io.WriteString(h, part)
}

func writeCount(h hash.Hash, n int) {
	var size [8]byte
	binary.BigEndian.PutUint64(size[:], uint64(n))
	h.Write(size[:])
}

func writeBool(h hash.Hash, b bool) {
	if b {
		h.Write([]byte{1})
		return
	}
	h.Write([]byte{0})
}

func knownKind(k UnitKind) bool {
	switch k {
	case UnitTest, UnitModuleBuild, UnitPipelineStage, UnitAnalysisStep:
		return true
	default:
		return false
	}
}

// Valid reports what refuses a unit: no kind, a kind of no unit, no name, or a name part that is
// not valid UTF-8, which the stored form of a record cannot carry back unchanged.
func (u Unit) Valid() error {
	if u.Kind == "" {
		return errors.New("unit has no kind")
	}
	if !knownKind(u.Kind) {
		return fmt.Errorf("unit kind %q is of no unit", u.Kind)
	}
	if len(u.Name) == 0 {
		return errors.New("unit has no name")
	}
	for _, part := range u.Name {
		if err := storable("unit name part", part); err != nil {
			return err
		}
	}
	return nil
}

func (u Unit) clone() Unit {
	u.Name = slices.Clone(u.Name)
	return u
}

func storable(what, s string) error {
	if !utf8.ValidString(s) {
		return fmt.Errorf("%s %q is not valid UTF-8", what, s)
	}
	return nil
}

func knownResultKind(k ResultKind) bool {
	switch k {
	case ResultPass, ResultFailure, ResultValue:
		return true
	default:
		return false
	}
}

// Valid reports what refuses a record: an invalid unit, a result of an unknown kind, no run, commit
// or writer, a stored string that is not valid UTF-8, an absent answer that also carries a hash,
// one question answered twice differently, or content that is not the content of its identity.
func (r Record) Valid() error {
	if err := r.Unit.Valid(); err != nil {
		return err
	}
	if !knownResultKind(r.Result.Kind) {
		return fmt.Errorf("result kind %q is of no result", r.Result.Kind)
	}
	if r.Run == "" {
		return errors.New("record names no run")
	}
	if r.Commit == "" {
		return errors.New("record names no commit")
	}
	if r.Writer == "" {
		return errors.New("record names no writer")
	}
	for what, text := range map[string]string{
		"result hash":     r.Result.Hash,
		"run name":        r.Run,
		"commit":          r.Commit,
		"writer":          r.Writer,
		"record identity": string(r.ID),
	} {
		if err := storable(what, text); err != nil {
			return err
		}
	}
	seen := make(map[Question]Answer, len(r.Reads))
	for _, read := range r.Reads {
		for what, text := range map[string]string{
			"question kind": read.Question.Kind,
			"question name": read.Question.Name,
			"answer hash":   read.Answer.Hash,
		} {
			if err := storable(what, text); err != nil {
				return err
			}
		}
		if read.Answer.Absent && read.Answer.Hash != "" {
			return fmt.Errorf("question %+v has an absent answer that also carries a hash", read.Question)
		}
		if prior, ok := seen[read.Question]; ok && !prior.Equal(read.Answer) {
			return fmt.Errorf("question %+v is answered twice differently", read.Question)
		}
		seen[read.Question] = read.Answer
	}
	if r.ID != r.identity() {
		return fmt.Errorf("record identity %q is not the identity of its content", r.ID)
	}
	return nil
}

const (
	unitSeparator = '|'
	unitEscape    = '\\'
)

// String renders a unit as its name in a store. The rendering is reversible: ParseUnit reads it
// back, whatever a name part holds.
func (u Unit) String() string {
	var b strings.Builder
	writeField(&b, string(u.Kind))
	for _, part := range u.Name {
		b.WriteByte(unitSeparator)
		writeField(&b, part)
	}
	return b.String()
}

func writeField(b *strings.Builder, field string) {
	for i := range len(field) {
		c := field[i]
		if c == unitSeparator || c == unitEscape {
			b.WriteByte(unitEscape)
		}
		b.WriteByte(c)
	}
}

// ParseUnit reads the name String renders.
func ParseUnit(name string) (Unit, error) {
	fields, err := splitFields(name)
	if err != nil {
		return Unit{}, err
	}
	unit := Unit{Kind: UnitKind(fields[0]), Name: fields[1:]}
	if err := unit.Valid(); err != nil {
		return Unit{}, err
	}
	return unit, nil
}

func splitFields(name string) ([]string, error) {
	fields := []string{}
	var field strings.Builder
	for i := 0; i < len(name); i++ {
		switch name[i] {
		case unitEscape:
			i++
			if i >= len(name) {
				return nil, fmt.Errorf("unit name %q ends on a dangling escape", name)
			}
			field.WriteByte(name[i])
		case unitSeparator:
			fields = append(fields, field.String())
			field.Reset()
		default:
			field.WriteByte(name[i])
		}
	}
	fields = append(fields, field.String())
	return fields, nil
}

type storedRecord struct {
	Version int       `json:"version"`
	Added   time.Time `json:"added"`
	Record  Record    `json:"record"`
}

// EncodeRecord returns the stored form of a record: the format version, the moment the store took
// it, and the record.
func EncodeRecord(rec Record, added time.Time) ([]byte, error) {
	if err := rec.Valid(); err != nil {
		return nil, err
	}
	return json.Marshal(storedRecord{Version: RecordFormat, Added: added.UTC(), Record: rec})
}

// DecodeRecord reads the stored form of a record, and the moment the store took it. It refuses a
// form of another version, one that does not parse, and one whose record is not valid.
func DecodeRecord(data []byte) (Record, time.Time, error) {
	var stored storedRecord
	if err := json.Unmarshal(data, &stored); err != nil {
		return Record{}, time.Time{}, fmt.Errorf("a record does not parse: %w", err)
	}
	if stored.Version != RecordFormat {
		return Record{}, time.Time{}, fmt.Errorf("a record is of format version %d, not %d", stored.Version, RecordFormat)
	}
	if err := stored.Record.Valid(); err != nil {
		return Record{}, time.Time{}, err
	}
	return stored.Record, stored.Added, nil
}
