// Package releaserecordtest is the one body of the release-record fixtures of Envoy's retained
// shared records: the files scripts/capture-release-records.sh writes from a deployed release's own
// types, and the head tests of each record read (listenerwire, internal/bus, internal/cistore and
// topology, each in its release_records_test.go). It imports the standard library alone, so the
// capture copies it into the release's tree, and the release's writer and reader write their
// fixtures with this same code (Capture).
//
// A package keeps its fixtures under Dir: one directory per release tag, holding the release's
// bytes of each record (<record>.json, a Written) and the release reader's reading of the head's
// bytes (<record>.head-read.json, a HeadRead), and HeadDir, the head's own bytes of each record,
// which the head test writes under -update and otherwise requires equal to what the head writes
// (RequireHead).
package releaserecordtest

import (
	"bytes"
	"crypto/sha256"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
)

// Dir is where a package keeps its release-record fixtures, from the package's directory.
const Dir = "testdata/release-records"

// HeadDir is the directory under Dir that holds the head's own bytes of each record.
const HeadDir = "head"

// UnknownField is the field WithUnknownField adds to a record: a field of a later release, which no
// reader of this repository knows.
const UnknownField = "later_release_field"

// Header names where a fixture came from: the tag of the release that wrote it (HeadDir for the
// head's own bytes), the tag's commit, the command that wrote it and the record it holds.
type Header struct {
	Tag     string `json:"tag"`
	Commit  string `json:"commit,omitempty"`
	Command string `json:"command"`
	Record  string `json:"record"`
}

// Written is the bytes one build writes of a record: a release's (<tag>/<record>.json) or the
// head's (HeadDir/<record>.json).
type Written struct {
	Header
	Cases []WrittenCase `json:"cases"`
}

// WrittenCase is one record as its writer stored it: the key it is stored under, its bytes, the
// writer's reading of the value it encoded, with its own reader's answers of those bytes, and the
// field paths the writer's type declares (DeclaredPaths), which RequireFieldCoverage asks a value
// of: a field that encoding/json leaves out when it is zero leaves no key in the bytes.
type WrittenCase struct {
	Name    string   `json:"name"`
	Key     string   `json:"key,omitempty"`
	Bytes   string   `json:"bytes"`
	Reading Reading  `json:"reading"`
	Paths   []string `json:"paths,omitempty"`
}

// HeadRead is a release reader's reading of each case of the head's bytes of a record
// (<tag>/<record>.head-read.json), with the SHA-256 of the head's file it read, so a head test
// finds a reading of bytes the head no longer writes.
type HeadRead struct {
	Header
	HeadSHA256 string     `json:"head_sha256"`
	Cases      []ReadCase `json:"cases"`
}

// ReadCase is a reader's reading of one case it was given, by the case's name.
type ReadCase struct {
	Name    string  `json:"name"`
	Reading Reading `json:"reading"`
}

// Reading is a field-by-field reading of one record (Read): each exported field of the record's
// type that encoding/json writes, by its Go name, as encoding/json writes the field's value, or null
// where the value is its type's zero; Derived, what a reader's own functions answer of the record,
// by a name its test gives each (a topic's forms, a notice's kind, whether a value names the key it
// is stored under); and Error, a reader's refusal of the record.
type Reading struct {
	Error   string                     `json:"error,omitempty"`
	Fields  map[string]json.RawMessage `json:"fields,omitempty"`
	Derived map[string]json.RawMessage `json:"derived,omitempty"`
}

// Reader is a build's reading of one record stored under key: the value its own decoding gives,
// a struct or a pointer to one, what its own functions answer of the record, or its refusal.
type Reader func(key string, data []byte) (value any, derived map[string]any, err error)

// Read is the reading of v, a struct or a pointer to one, with derived, each value encoded as
// encoding/json writes it.
func Read(v any, derived map[string]any) (Reading, error) {
	value := reflect.Indirect(reflect.ValueOf(v))
	if value.Kind() != reflect.Struct {
		return Reading{}, fmt.Errorf("releaserecordtest: read a %T, which is no struct", v)
	}
	reading := Reading{Fields: map[string]json.RawMessage{}}
	for i := range value.NumField() {
		field := value.Type().Field(i)
		if !readField(field) {
			continue
		}
		raw, err := encodeField(value.Field(i))
		if err != nil {
			return Reading{}, fmt.Errorf("releaserecordtest: read field %s of %T: %w", field.Name, v, err)
		}
		reading.Fields[field.Name] = raw
	}
	for name, answer := range derived {
		raw, err := json.Marshal(answer)
		if err != nil {
			return Reading{}, fmt.Errorf("releaserecordtest: read %s of %T: %w", name, v, err)
		}
		if reading.Derived == nil {
			reading.Derived = map[string]json.RawMessage{}
		}
		reading.Derived[name] = raw
	}
	return reading, nil
}

// encodeField is a field's value as encoding/json writes it, and null for its type's zero, whose
// encoding a type of its own may refuse (an unset listenerwire.ExpectsReply) and whose decoding a
// type of its own may refuse too (an unset check-run id of internal/cistore).
func encodeField(value reflect.Value) (json.RawMessage, error) {
	if value.IsZero() {
		return json.RawMessage("null"), nil
	}
	return json.Marshal(value.Interface())
}

// readWith is read's reading of data, stored under key: the value read decodes and its answers, or
// its refusal.
func readWith(read Reader, key string, data []byte) Reading {
	value, derived, err := read(key, data)
	if err != nil {
		return Reading{Error: err.Error()}
	}
	reading, err := Read(value, derived)
	if err != nil {
		return Reading{Error: err.Error()}
	}
	return reading
}

// NewCase is the case name of a record as a build writes it: data, the bytes it stores under key
// for v, with its reading of v, the answers of read, its own reader, of data, and the field paths
// v's type declares. A writer whose own reader refuses what it wrote is an error.
func NewCase(name, key string, data []byte, v any, read Reader) (WrittenCase, error) {
	_, derived, err := read(key, data)
	if err != nil {
		return WrittenCase{}, fmt.Errorf("case %s: the writer's own reader refuses it: %w", name, err)
	}
	reading, err := Read(v, derived)
	if err != nil {
		return WrittenCase{}, fmt.Errorf("case %s: %w", name, err)
	}
	return WrittenCase{Name: name, Key: key, Bytes: string(data), Reading: reading, Paths: DeclaredPaths(reflect.TypeOf(v))}, nil
}

// readField reports whether Read names field, a field of a record's type: it is exported and
// encoding/json writes it (its tag is not "-"), so a field kept in memory alone is no part of
// the record.
func readField(field reflect.StructField) bool {
	return field.IsExported() && field.Tag.Get("json") != "-"
}

// encoded reports whether encoding/json writes field of a struct: it is exported, or embedded,
// and its tag is not "-".
func encoded(field reflect.StructField) bool {
	return (field.IsExported() || field.Anonymous) && field.Tag.Get("json") != "-"
}

var (
	jsonMarshaler = reflect.TypeFor[json.Marshaler]()
	textMarshaler = reflect.TypeFor[encoding.TextMarshaler]()
)

// encodesItself reports whether encoding/json writes a value of t with t's own method: t or *t is
// a json.Marshaler or an encoding.TextMarshaler. A type with only its own decoder is walked.
func encodesItself(t reflect.Type) bool {
	pointer := reflect.PointerTo(t)
	return t.Implements(jsonMarshaler) || t.Implements(textMarshaler) || pointer.Implements(jsonMarshaler) || pointer.Implements(textMarshaler)
}

// DeclaredPaths is every field path that t, a record's type (a struct or a pointer to one),
// declares, sorted: each field encoding/json writes, by its Go name as Read names it, and each
// field inside it by the name encoding/json writes, segments joined by "/", through pointers, and
// through a map's values and a slice's or an array's elements as the segment "*". The walk stops
// at a type that encodes itself (encodesItself) and does not walk a type again inside itself; a
// map or a slice of no struct adds no path of its own beside its field's.
func DeclaredPaths(t reflect.Type) []string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	var paths []string
	for i := range t.NumField() {
		field := t.Field(i)
		if !readField(field) {
			continue
		}
		paths = append(paths, field.Name)
		paths = append(paths, nestedPaths(field.Type, field.Name, map[reflect.Type]bool{t: true})...)
	}
	sort.Strings(paths)
	return paths
}

// nestedPaths is every field path under prefix, a field of type t (DeclaredPaths). seen holds the
// struct types on the way from the record's type to this field.
func nestedPaths(t reflect.Type, prefix string, seen map[reflect.Type]bool) []string {
	for {
		if encodesItself(t) {
			return nil
		}
		switch t.Kind() {
		case reflect.Pointer:
			t = t.Elem()
		case reflect.Slice, reflect.Array:
			if t.Elem().Kind() == reflect.Uint8 {
				return nil // encoding/json writes bytes as one base64 string
			}
			t, prefix = t.Elem(), prefix+"/*"
		case reflect.Map:
			t, prefix = t.Elem(), prefix+"/*"
		case reflect.Struct:
			if seen[t] {
				return nil
			}
			seen[t] = true
			defer delete(seen, t)
			var paths []string
			for _, field := range jsonFields(t) {
				path := prefix + "/" + field.name
				paths = append(paths, path)
				paths = append(paths, nestedPaths(field.typ, path, seen)...)
			}
			return paths
		default:
			return nil
		}
	}
}

type jsonField struct {
	name string
	typ  reflect.Type
}

// jsonFields is each field encoding/json writes of a value of t, a struct, by the name it writes:
// the tag's name, else the Go name; an embedded struct with no tag name gives its own fields.
func jsonFields(t reflect.Type) []jsonField {
	var fields []jsonField
	for i := range t.NumField() {
		field := t.Field(i)
		if !encoded(field) {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if field.Anonymous && name == "" {
			embedded := field.Type
			if embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if embedded.Kind() == reflect.Struct {
				fields = append(fields, jsonFields(embedded)...)
				continue
			}
			if !field.IsExported() {
				continue
			}
		}
		if name == "" {
			name = field.Name
		}
		fields = append(fields, jsonField{name: name, typ: field.Type})
	}
	return fields
}

// WithUnknownField is data, a JSON object, with UnknownField added, so a reader that decodes it
// meets a field it does not know. The object's other keys keep their values; encoding/json writes
// them in key order.
func WithUnknownField(data []byte) ([]byte, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return nil, fmt.Errorf("releaserecordtest: add a field to a value that is no JSON object: %w", err)
	}
	object[UnknownField] = json.RawMessage(`{"held":"by a later release"}`)
	return json.Marshal(object)
}

// Encode is fixture as every fixture file holds it: indented JSON, HTML characters as they are,
// with a final newline.
func Encode(fixture any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(fixture); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// WrittenPath is the file of record's bytes in the package at root, under dir: a tag, or HeadDir.
func WrittenPath(root, dir, record string) string {
	return filepath.Join(root, Dir, dir, record+".json")
}

// HeadReadPath is the file of tag's reading of the head's bytes of record in the package at root.
func HeadReadPath(root, tag, record string) string {
	return filepath.Join(root, Dir, tag, record+".head-read.json")
}

// SHA256 is the lowercase hex SHA-256 of data.
func SHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Tags is every release tag whose fixtures the package in the working directory keeps, in order.
// A package that keeps none has read no release, and the test fails.
func Tags(t testing.TB) []string {
	t.Helper()
	tags, err := tagsAt(".")
	if err != nil {
		t.Fatal(err)
	}
	return tags
}

func tagsAt(root string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, Dir))
	if err != nil {
		return nil, fmt.Errorf("read the release-record fixtures: %w", err)
	}
	var tags []string
	for _, entry := range entries {
		if entry.IsDir() && entry.Name() != HeadDir {
			tags = append(tags, entry.Name())
		}
	}
	if len(tags) == 0 {
		return nil, fmt.Errorf("UNKNOWN: %s holds no release's directory; run scripts/capture-release-records.sh for each release a production pin names", Dir)
	}
	return tags, nil
}

// ReadWritten is tag's bytes of record in the package in the working directory.
func ReadWritten(t testing.TB, tag, record string) Written {
	t.Helper()
	written, err := readWrittenAt(".", tag, record)
	if err != nil {
		t.Fatal(err)
	}
	return written
}

func readWrittenAt(root, tag, record string) (Written, error) {
	path := WrittenPath(root, tag, record)
	var written Written
	if err := readFixture(path, &written); err != nil {
		return Written{}, err
	}
	if written.Tag != tag || written.Record != record {
		return Written{}, fmt.Errorf("%s names tag %q and record %q, want %q and %q", path, written.Tag, written.Record, tag, record)
	}
	return written, nil
}

// ReadHeadRead is tag's reading of the head's bytes of record in the package in the working
// directory. It fails the test where that reading is of other bytes than the head's file holds now:
// the head's bytes changed, and the capture must run again.
func ReadHeadRead(t testing.TB, tag, record string) HeadRead {
	t.Helper()
	read, err := readHeadReadAt(".", tag, record)
	if err != nil {
		t.Fatal(err)
	}
	return read
}

func readHeadReadAt(root, tag, record string) (HeadRead, error) {
	path := HeadReadPath(root, tag, record)
	var read HeadRead
	if err := readFixture(path, &read); err != nil {
		return HeadRead{}, err
	}
	if read.Tag != tag || read.Record != record {
		return HeadRead{}, fmt.Errorf("%s names tag %q and record %q, want %q and %q", path, read.Tag, read.Record, tag, record)
	}
	head, err := os.ReadFile(WrittenPath(root, HeadDir, record))
	if err != nil {
		return HeadRead{}, fmt.Errorf("read the head's bytes of %s: %w", record, err)
	}
	if sum := SHA256(head); read.HeadSHA256 != sum {
		return HeadRead{}, fmt.Errorf("%s is a reading of head bytes of SHA-256 %s, but the head's file is %s now: the head's bytes changed since the capture; run scripts/capture-release-records.sh --tag %s again",
			path, read.HeadSHA256, sum, tag)
	}
	return read, nil
}

func readFixture(path string, into any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	return nil
}

// HeadCase is one case of a record as the head writes it: the key it is stored under, its bytes,
// and the value they encode.
type HeadCase struct {
	Name  string
	Key   string
	Bytes []byte
	Value any
}

// RequireHead requires the file of the head's bytes of record, in the package in the working
// directory, to hold cases, each with its reading and the answers of read, the head's reader, or
// writes it there where update is set. command is the command that writes it, which the file's
// header names.
func RequireHead(t testing.TB, record, command string, cases []HeadCase, read Reader, update bool) {
	t.Helper()
	if err := requireHeadAt(".", record, command, cases, read, update); err != nil {
		t.Fatal(err)
	}
}

func requireHeadAt(root, record, command string, cases []HeadCase, read Reader, update bool) error {
	written := Written{Header: Header{Tag: HeadDir, Command: command, Record: record}}
	for _, c := range cases {
		headCase, err := NewCase(c.Name, c.Key, c.Bytes, c.Value, read)
		if err != nil {
			return fmt.Errorf("the head's %s: %w", record, err)
		}
		written.Cases = append(written.Cases, headCase)
	}
	want, err := Encode(written)
	if err != nil {
		return fmt.Errorf("encode the head's bytes of %s: %w", record, err)
	}
	path := WrittenPath(root, HeadDir, record)
	if update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		return os.WriteFile(path, want, 0o644)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read the head's bytes of %s: %w; run %s", record, err, command)
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("%s differs from what the head writes: run %s, then scripts/capture-release-records.sh for each release, so each release reads the head's new bytes\nfile:\n%s\nthe head writes:\n%s",
			path, command, got, want)
	}
	return nil
}

// RequireHeadReads requires the head to read each case of tag's bytes of record as the release
// wrote it (RequireHeadReadsCase), and the release to have written the cases named names.
func RequireHeadReads(t *testing.T, tag, record string, names []string, read Reader) {
	t.Helper()
	written := ReadWritten(t, tag, record)
	RequireCaseNames(t, tag+"'s "+record, written.Cases, names)
	for _, c := range written.Cases {
		t.Run(tag+"/"+c.Name, func(t *testing.T) {
			RequireHeadReadsCase(t, c, read)
		})
	}
}

// RequireHeadReadsCase requires read, the head's reader, to take c, a case a release wrote, and to
// read each field of it as the release's reading of the value it encoded holds it (Differences),
// and to answer of it what the release's own reader answers (DerivedDifferences).
func RequireHeadReadsCase(t testing.TB, c WrittenCase, read Reader) {
	t.Helper()
	value, derived, err := read(c.Key, []byte(c.Bytes))
	if err != nil {
		t.Fatalf("the head refuses %s: %v", c.Name, err)
	}
	for _, difference := range append(Differences(c.Reading, value), DerivedDifferences(c.Reading, derived)...) {
		t.Errorf("the head reads %s otherwise than the release wrote it: %s", c.Name, difference)
	}
}

// RequireReleaseReads requires tag's reader to have read each of cases, the head's bytes of record,
// as the head wrote it: tag's reading of the head's file as it is now (ReadHeadRead), with each
// field the head's value (Differences) and each answer read's, the head's reader's
// (DerivedDifferences).
func RequireReleaseReads(t *testing.T, tag, record string, cases []HeadCase, read Reader) {
	t.Helper()
	headRead := ReadHeadRead(t, tag, record)
	names := make([]string, 0, len(cases))
	for _, c := range cases {
		names = append(names, c.Name)
	}
	RequireCaseNames(t, tag+"'s reading of the head's "+record, headRead.Cases, names)
	for i, c := range cases {
		t.Run(tag+"/"+c.Name, func(t *testing.T) {
			_, derived, err := read(c.Key, c.Bytes)
			if err != nil {
				t.Fatalf("the head refuses its own %s: %v", c.Name, err)
			}
			reading := headRead.Cases[i].Reading
			for _, difference := range append(Differences(reading, c.Value), DerivedDifferences(reading, derived)...) {
				t.Errorf("%s reads the head's %s otherwise than the head wrote it: %s", tag, c.Name, difference)
			}
		})
	}
}

func (c WrittenCase) caseName() string { return c.Name }

func (c ReadCase) caseName() string { return c.Name }

// RequireCaseNames fails the test where cases, what a fixture holds, are not named want, in order.
func RequireCaseNames[C interface{ caseName() string }](t testing.TB, what string, cases []C, want []string) {
	t.Helper()
	got := make([]string, 0, len(cases))
	for _, c := range cases {
		got = append(got, c.caseName())
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s holds the cases %s, want %s", what, strings.Join(got, ", "), strings.Join(want, ", "))
	}
}

// RequireFieldCoverage requires each field path that tag's cases of record declare (HeadDir for the
// head's own bytes), the case's own type's (WrittenCase.Paths), nested fields included, to be
// witnessed in at least one case whose type declares it: a field never witnessed reads the same
// under any spelling, so neither release direction would see its rename. A field a release's type
// does not declare is not asked of it. A case that records no paths fails: its fixture is from
// before the paths, and the capture must run again.
func RequireFieldCoverage(t testing.TB, tag, record string) {
	t.Helper()
	declared, unpopulated, err := fieldCoverage(ReadWritten(t, tag, record).Cases)
	if err != nil {
		t.Fatalf("%s's %s: %v", tag, record, err)
	}
	if len(declared) == 0 {
		t.Fatalf("%s's %s declares no field in any case", tag, record)
	}
	for _, path := range unpopulated {
		t.Errorf("%s's %s leaves field %s unwitnessed in every case: set it in one, or a rename of it passes both directions", tag, record, path)
	}
}

// fieldCoverage is every field path cases declare, and those of them that no case witnesses
// (witnessed).
func fieldCoverage(cases []WrittenCase) (declared, unpopulated []string, err error) {
	populated := map[string]bool{}
	for _, c := range cases {
		if len(c.Paths) == 0 {
			return nil, nil, fmt.Errorf("case %s records no field paths of its type: write it again (scripts/capture-release-records.sh, or the head test's -update)", c.Name)
		}
		for _, path := range c.Paths {
			populated[path] = populated[path] || witnessed(c.Reading, path)
		}
	}
	for _, path := range sortedKeys(populated) {
		declared = append(declared, path)
		if !populated[path] {
			unpopulated = append(unpopulated, path)
		}
	}
	return declared, unpopulated, nil
}

// witnessed reports whether reading would show a rename of the field at path, as Differences
// compares: a top-level field holds a nonempty reading (null, an empty object and an empty array
// are the same as an absent field), and a nested field's key is in its containing value's JSON,
// in some value of a "*" segment, since Differences compares a nested object's keys whatever
// their values.
func witnessed(reading Reading, path string) bool {
	top, rest, nested := strings.Cut(path, "/")
	raw, ok := reading.Fields[top]
	if !ok {
		return false
	}
	value, err := decodeJSON(raw)
	if err != nil {
		return false
	}
	if !nested {
		return !empty(value)
	}
	return holdsKey(value, strings.Split(rest, "/"))
}

// holdsKey reports whether value holds the key that segments name, each segment an object's key
// and "*" each value of an object or each element of an array.
func holdsKey(value any, segments []string) bool {
	var next []any
	switch v := value.(type) {
	case map[string]any:
		if segments[0] == "*" {
			for _, key := range sortedKeys(v) {
				next = append(next, v[key])
			}
		} else if member, ok := v[segments[0]]; ok {
			if len(segments) == 1 {
				return true
			}
			next = append(next, member)
		}
	case []any:
		if segments[0] == "*" {
			next = v
		}
	}
	if len(segments) == 1 {
		return false
	}
	for _, member := range next {
		if holdsKey(member, segments[1:]) {
			return true
		}
	}
	return false
}

// Differences is every way a reading of a record differs from value, the reading build's value of
// the same record, a struct or a pointer to one: each exported field of value whose reading
// differs, each field of the reading value has no field for whose reading is not empty, and a
// refusal. Compare the builds' independently encoded values: decoding the reading through value's
// tags would discard a renamed nested field on both sides. A null, an empty object and an empty
// array are the same value, as a nil and an empty map or slice are.
func Differences(reading Reading, value any) []string {
	if reading.Error != "" {
		return []string{"the reader refused the record: " + reading.Error}
	}
	v := reflect.Indirect(reflect.ValueOf(value))
	var differences []string
	known := map[string]bool{}
	for i := range v.NumField() {
		field := v.Type().Field(i)
		if !readField(field) {
			continue
		}
		known[field.Name] = true
		raw, read := reading.Fields[field.Name]
		if !read {
			raw = json.RawMessage("null")
		}
		if string(raw) != "null" {
			if err := json.Unmarshal(raw, reflect.New(field.Type).Interface()); err != nil {
				differences = append(differences, fmt.Sprintf("field %s: %s does not decode into %s: %v", field.Name, raw, field.Type, err))
				continue
			}
		}
		wantJSON, err := encodeField(v.Field(i))
		var same bool
		if err == nil {
			same, err = sameJSON(raw, wantJSON)
		}
		switch {
		case err != nil:
			differences = append(differences, fmt.Sprintf("field %s: %v", field.Name, err))
		case !same && !read:
			differences = append(differences, fmt.Sprintf("field %s is not read, want %s", field.Name, wantJSON))
		case !same:
			differences = append(differences, fmt.Sprintf("field %s reads %s, want %s", field.Name, raw, wantJSON))
		}
	}
	for _, name := range sortedKeys(reading.Fields) {
		if !known[name] && !emptyJSON(reading.Fields[name]) {
			differences = append(differences, fmt.Sprintf("field %s reads %s, which %s has no field for", name, reading.Fields[name], v.Type()))
		}
	}
	return differences
}

// DerivedDifferences is every way the answers a reading holds differ from want, a build's own
// answers of the same record: each name of want the reading lacks or answers otherwise, and each
// name the reading answers that want does not.
func DerivedDifferences(reading Reading, want map[string]any) []string {
	var differences []string
	for _, name := range sortedKeys(want) {
		wantJSON, err := json.Marshal(want[name])
		if err != nil {
			differences = append(differences, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		got, ok := reading.Derived[name]
		if !ok {
			differences = append(differences, fmt.Sprintf("%s is not answered, want %s", name, wantJSON))
			continue
		}
		if same, err := sameJSON(got, wantJSON); err != nil {
			differences = append(differences, fmt.Sprintf("%s: %v", name, err))
		} else if !same {
			differences = append(differences, fmt.Sprintf("%s answers %s, want %s", name, got, wantJSON))
		}
	}
	for _, name := range sortedKeys(reading.Derived) {
		if _, ok := want[name]; !ok {
			differences = append(differences, fmt.Sprintf("%s answers %s, which the other build does not answer", name, reading.Derived[name]))
		}
	}
	return differences
}

func sameJSON(a, b []byte) (bool, error) {
	left, err := decodeJSON(a)
	if err != nil {
		return false, err
	}
	right, err := decodeJSON(b)
	if err != nil {
		return false, err
	}
	return sameDecoded(left, right), nil
}

func decodeJSON(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return value, nil
}

func emptyJSON(data json.RawMessage) bool {
	value, err := decodeJSON(data)
	return err == nil && empty(value)
}

func empty(value any) bool {
	switch v := value.(type) {
	case nil:
		return true
	case map[string]any:
		return len(v) == 0
	case []any:
		return len(v) == 0
	}
	return false
}

func sameDecoded(a, b any) bool {
	if empty(a) || empty(b) {
		return empty(a) && empty(b)
	}
	switch left := a.(type) {
	case map[string]any:
		right, ok := b.(map[string]any)
		if !ok || len(left) != len(right) {
			return false
		}
		for key, value := range left {
			other, ok := right[key]
			if !ok || !sameDecoded(value, other) {
				return false
			}
		}
		return true
	case []any:
		right, ok := b.([]any)
		if !ok || len(left) != len(right) {
			return false
		}
		for i := range left {
			if !sameDecoded(left[i], right[i]) {
				return false
			}
		}
		return true
	}
	return a == b
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// Record is one record a release's capture writes and reads: the package directory that keeps its
// fixtures, from the Envoy module's root; its name; its writer, which writes the release's cases;
// and its reader, which reads each case of the head's bytes with the release's own decoding, nil
// for a record whose other direction a test of its own holds.
type Record struct {
	Package string
	Name    string
	Write   func() ([]WrittenCase, error)
	Read    Reader
}

// Capture is what one run of a release's capture writes with: the release's tag and commit, the
// command each fixture's header names, the head's Envoy module, whose HeadDir files the readers
// read, and the directory the fixtures go under, laid out as the Envoy module is.
type Capture struct {
	Tag, Commit, Command string
	Head, Out            string
}

// Main is the main function of a release's capture program: it reads a Capture from args
// (-tag, -commit, -command, -head and -out, each required) and writes records with it.
func Main(args []string, records []Record) error {
	flags := flag.NewFlagSet("release-records-capture", flag.ContinueOnError)
	var c Capture
	flags.StringVar(&c.Tag, "tag", "", "the release's tag")
	flags.StringVar(&c.Commit, "commit", "", "the tag's commit")
	flags.StringVar(&c.Command, "command", "", "the command each fixture's header names")
	flags.StringVar(&c.Head, "head", "", "the head's Envoy module, whose head bytes the readers read")
	flags.StringVar(&c.Out, "out", "", "the directory the fixtures go under")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if c.Tag == "" || c.Commit == "" || c.Command == "" || c.Head == "" || c.Out == "" || flags.NArg() > 0 {
		return errors.New("usage: release-records-capture -tag <tag> -commit <sha> -command <command> -head <envoy module> -out <dir>")
	}
	return c.Write(records)
}

// Write writes each record's fixtures of c.Tag under c.Out: the release's bytes, and the release
// reader's reading of the head's bytes for each record with a reader.
func (c Capture) Write(records []Record) error {
	var failures []error
	for _, record := range records {
		if err := c.write(record); err != nil {
			failures = append(failures, fmt.Errorf("%s %s: %w", record.Package, record.Name, err))
		}
	}
	return errors.Join(failures...)
}

func (c Capture) write(record Record) error {
	header := Header{Tag: c.Tag, Commit: c.Commit, Command: c.Command, Record: record.Name}
	cases, err := record.Write()
	if err != nil {
		return err
	}
	out := filepath.Join(c.Out, filepath.FromSlash(record.Package))
	if err := writeFixture(WrittenPath(out, c.Tag, record.Name), Written{Header: header, Cases: cases}); err != nil {
		return err
	}
	if record.Read == nil {
		return nil
	}
	headPath := WrittenPath(filepath.Join(c.Head, filepath.FromSlash(record.Package)), HeadDir, record.Name)
	data, err := os.ReadFile(headPath)
	if err != nil {
		return fmt.Errorf("read the head's bytes: %w", err)
	}
	var head Written
	if err := json.Unmarshal(data, &head); err != nil {
		return fmt.Errorf("decode %s: %w", headPath, err)
	}
	read := HeadRead{Header: header, HeadSHA256: SHA256(data)}
	for _, headCase := range head.Cases {
		read.Cases = append(read.Cases, ReadCase{Name: headCase.Name, Reading: readWith(record.Read, headCase.Key, []byte(headCase.Bytes))})
	}
	return writeFixture(HeadReadPath(out, c.Tag, record.Name), read)
}

func writeFixture(path string, fixture any) error {
	data, err := Encode(fixture)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}
