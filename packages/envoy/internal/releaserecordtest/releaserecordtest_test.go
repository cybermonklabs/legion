package releaserecordtest

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

type sender struct {
	Session string `json:"session"`
	Machine string `json:"machine,omitempty"`
}

type record struct {
	Name     string            `json:"name"`
	Count    int               `json:"count,omitempty"`
	Sender   *sender           `json:"sender,omitempty"`
	Labels   map[string]string `json:"labels,omitempty"`
	Cache    string            `json:"-"`
	internal string
}

// recordPaths are the field paths record declares (DeclaredPaths).
var recordPaths = []string{"Count", "Labels", "Name", "Sender", "Sender/machine", "Sender/session"}

// readRecord is a reader of record: decoded, and refused with no name, its name's length answered.
func readRecord(_ string, data []byte) (any, map[string]any, error) {
	var r record
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, nil, err
	}
	if r.Name == "" {
		return nil, nil, errors.New("a record names itself")
	}
	return r, map[string]any{"name_length": len(r.Name)}, nil
}

// A reading names each field encoding/json writes by its Go name, writes a zero as null whatever its
// type's own encoding of a zero, and leaves out an unexported field and one tagged "-".
func TestAReadingNamesEachExportedFieldAndWritesAZeroAsNull(t *testing.T) {
	t.Parallel()
	reading, err := Read(record{Name: "a", Sender: &sender{Session: "s"}, Cache: "kept in memory", internal: "hidden"}, map[string]any{"forms": []string{"x", "y"}})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"Name": `"a"`, "Count": "null", "Sender": `{"session":"s"}`, "Labels": "null"}
	if len(reading.Fields) != len(want) {
		t.Errorf("fields = %v, want %v", reading.Fields, want)
	}
	for name, raw := range want {
		if got := string(reading.Fields[name]); got != raw {
			t.Errorf("field %s = %s, want %s", name, got, raw)
		}
	}
	if got := string(reading.Derived["forms"]); got != `["x","y"]` {
		t.Errorf("derived forms = %s, want [\"x\",\"y\"]", got)
	}
	if _, err := Read("a string", nil); err == nil {
		t.Error("a reading of a value that is no struct succeeded")
	}
}

// Differences finds a field read as another value, a field the writer set that the reader does not
// read, a field the reader's type lacks that holds a value, and a refusal; and finds none where the
// reader drops only zero fields, reads a null for an empty map, or holds an empty field the type
// lacks.
func TestDifferencesFindEachFieldReadOtherwise(t *testing.T) {
	t.Parallel()
	value := record{Name: "a", Count: 2, Sender: &sender{Session: "s"}}
	same, err := Read(value, nil)
	if err != nil {
		t.Fatal(err)
	}
	with := func(change func(map[string]json.RawMessage)) Reading {
		fields := map[string]json.RawMessage{}
		for name, raw := range same.Fields {
			fields[name] = raw
		}
		change(fields)
		return Reading{Fields: fields}
	}
	for _, row := range []struct {
		name       string
		reading    Reading
		value      any
		wantFields []string
	}{
		{"the same value", same, value, nil},
		{"a field read as another value", with(func(f map[string]json.RawMessage) { f["Count"] = json.RawMessage("3") }), value, []string{"Count"}},
		{"a nested field read as another value", with(func(f map[string]json.RawMessage) { f["Sender"] = json.RawMessage(`{"session":"t"}`) }), value, []string{"Sender"}},
		{"a set field the reader drops", with(func(f map[string]json.RawMessage) { delete(f, "Count") }), value, []string{"Count"}},
		{"a zero field the reader drops", with(func(f map[string]json.RawMessage) { delete(f, "Labels") }), value, nil},
		{"an empty map read as null", same, record{Name: "a", Count: 2, Sender: &sender{Session: "s"}, Labels: map[string]string{}}, nil},
		{"a field the type lacks with a value", with(func(f map[string]json.RawMessage) { f["Later"] = json.RawMessage(`"x"`) }), value, []string{"Later"}},
		{"a field the type lacks with none", with(func(f map[string]json.RawMessage) { f["Later"] = json.RawMessage("null") }), value, nil},
		{"a value that does not decode", with(func(f map[string]json.RawMessage) { f["Count"] = json.RawMessage(`"two"`) }), value, []string{"Count"}},
		{"a refusal", Reading{Error: "no"}, value, []string{"no"}},
		{"a renamed nested pointer field", with(func(f map[string]json.RawMessage) { f["Sender"] = json.RawMessage(`{"previous_session":"s"}`) }), record{Name: "a", Count: 2, Sender: &sender{}}, []string{"Sender"}},
		{"a renamed nested map field", Reading{Fields: map[string]json.RawMessage{"Checks": json.RawMessage(`{"run":{"previous_session":"s"}}`)}}, struct {
			Checks map[string]sender
		}{Checks: map[string]sender{"run": {}}}, []string{"Checks"}},
		{"a renamed nested slice field", Reading{Fields: map[string]json.RawMessage{"Checks": json.RawMessage(`[{"previous_session":"s"}]`)}}, struct {
			Checks []sender
		}{Checks: []sender{{}}}, []string{"Checks"}},
	} {
		got := Differences(row.reading, row.value)
		if len(got) != len(row.wantFields) {
			t.Errorf("%s: differences = %q, want differences for %q", row.name, got, row.wantFields)
			continue
		}
		for i, field := range row.wantFields {
			if !strings.Contains(got[i], field) {
				t.Errorf("%s: difference %q does not identify %q", row.name, got[i], field)
			}
		}
	}
}

// captured is value as a writer's case holds it: its reading and its type's field paths.
func captured(t *testing.T, value any) WrittenCase {
	t.Helper()
	reading, err := Read(value, nil)
	if err != nil {
		t.Fatal(err)
	}
	return WrittenCase{Name: "captured", Reading: reading, Paths: DeclaredPaths(reflect.TypeOf(value))}
}

// A field that every case leaves empty or does not read is unpopulated, whatever its kind, and so
// is a nested field whose key no case's value holds; a field one case sets is populated; a field
// no case's type declares is not asked for; and a case that records no paths is refused.
func TestFieldCoverageRequiresAValueInAtLeastOneCase(t *testing.T) {
	t.Parallel()
	full := record{Name: "set", Count: 1, Sender: &sender{Session: "s", Machine: "m"}, Labels: map[string]string{"key": "value"}}
	for _, row := range []struct {
		name  string
		cases []WrittenCase
		want  []string
	}{
		{"all zero", []WrittenCase{captured(t, record{}), captured(t, record{})}, recordPaths},
		{"missing or zero in every case", []WrittenCase{{Name: "unread", Paths: recordPaths}, captured(t, record{})}, recordPaths},
		{"one populated case", []WrittenCase{captured(t, record{}), captured(t, full)}, nil},
		{"fields populated in different cases", []WrittenCase{captured(t, record{Name: "set", Count: 1}), captured(t, record{Sender: full.Sender, Labels: full.Labels})}, nil},
		{"nil and empty containers", []WrittenCase{captured(t, record{Name: "set", Count: 1, Sender: full.Sender}), captured(t, record{Labels: map[string]string{}})}, []string{"Labels"}},
		{"a nested field left out while zero in every case", []WrittenCase{captured(t, record{Name: "set", Count: 1, Sender: &sender{Session: "s"}, Labels: full.Labels})}, []string{"Sender/machine"}},
		{"a nonnil pointer to a zero struct, whose key without omitempty is written", []WrittenCase{captured(t, record{Name: "set", Count: 1, Sender: &sender{}, Labels: full.Labels}), captured(t, record{Sender: &sender{Machine: "m"}})}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			declared, unpopulated, err := fieldCoverage(row.cases)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(declared, recordPaths) {
				t.Errorf("declared fields = %v, want %v", declared, recordPaths)
			}
			if !slices.Equal(unpopulated, row.want) {
				t.Errorf("unpopulated fields = %v, want %v", unpopulated, row.want)
			}
		})
	}
	if declared, _, err := fieldCoverage(nil); len(declared) != 0 || err != nil {
		t.Errorf("no cases declare fields %v, %v", declared, err)
	}
	olderType := []WrittenCase{{Name: "older", Reading: Reading{Fields: map[string]json.RawMessage{"Name": json.RawMessage(`"set"`)}}, Paths: []string{"Name"}}}
	if declared, unpopulated, err := fieldCoverage(olderType); !slices.Equal(declared, []string{"Name"}) || unpopulated != nil || err != nil {
		t.Errorf("a type that declares only Name: declared %v, unpopulated %v, %v; want [Name] and none", declared, unpopulated, err)
	}
	unrecorded := []WrittenCase{captured(t, full), {Name: "before-the-paths", Reading: captured(t, full).Reading}}
	if _, _, err := fieldCoverage(unrecorded); err == nil || !strings.Contains(err.Error(), "case before-the-paths records no field paths") {
		t.Errorf("a case with no paths: %v, want it refused by name", err)
	}
}

// The coverage takes as empty exactly the top-level readings Differences takes as the same as an
// absent field, so a field it counts as set is one whose rename the comparison sees.
func TestFieldCoverageUsesTheComparisonsEmptyValues(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		raw  string
		set  bool
	}{
		{"null", "null", false},
		{"empty object", "{}", false},
		{"empty array", "[]", false},
		{"no bytes", "", false},
		{"invalid JSON", "{", false},
		{"pointer to zero", "0", true},
		{"pointer to false", "false", true},
		{"pointer to empty text", `""`, true},
		{"object with a zero member", `{"session":""}`, true},
		{"array with a zero element", "[0]", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cases := []WrittenCase{{Name: "value", Reading: Reading{Fields: map[string]json.RawMessage{"Value": json.RawMessage(row.raw)}}, Paths: []string{"Value"}}}
			want := []string{"Value"}
			if row.set {
				want = nil
			}
			_, unpopulated, err := fieldCoverage(cases)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(unpopulated, want) {
				t.Errorf("unpopulated fields = %v, want %v", unpopulated, want)
			}
			if same, err := sameJSON(json.RawMessage(row.raw), json.RawMessage("null")); err == nil && same == row.set {
				t.Errorf("Differences takes %s as an absent field: %v, but the coverage takes it as set: %v", row.raw, same, row.set)
			}
		})
	}
}

type pathLeaf struct {
	ID     string `json:"id"`
	Skip   string `json:"-"`
	hidden string
}

type pathEmbedded struct {
	Flat string `json:"flat"`
}

type pathNode struct {
	pathEmbedded
	Leaf     pathLeaf            `json:"leaf"`
	Pointer  *pathLeaf           `json:"pointer,omitempty"`
	ByName   map[string]pathLeaf `json:"by_name"`
	List     []*pathLeaf         `json:"list"`
	Raw      json.RawMessage     `json:"raw"`
	At       time.Time           `json:"at"`
	Bytes    []byte              `json:"bytes"`
	Tags     []string            `json:"tags"`
	Next     *pathNode           `json:"next,omitempty"`
	Untagged int
}

type pathRecord struct {
	Node   pathNode `json:"node"`
	Memory string   `json:"-"`
	Count  int      `json:"count"`
}

// The declared paths name each top-level field by its Go name and each field inside it by the name
// encoding/json writes, through a pointer, a map's values and a slice's elements as "*" and an
// embedded struct's promoted fields; they stop at a type that encodes itself and at bytes, leave
// out a field tagged "-" and an unexported one, walk a type each time a sibling holds it, and
// name a field of the type being walked without walking it again.
func TestTheDeclaredPathsFollowEncodingJSON(t *testing.T) {
	t.Parallel()
	want := []string{"Count", "Node", "Node/Untagged", "Node/at", "Node/by_name", "Node/by_name/*/id", "Node/bytes", "Node/flat",
		"Node/leaf", "Node/leaf/id", "Node/list", "Node/list/*/id", "Node/next", "Node/pointer", "Node/pointer/id", "Node/raw", "Node/tags"}
	for _, value := range []any{pathRecord{}, &pathRecord{}} {
		if got := DeclaredPaths(reflect.TypeOf(value)); !slices.Equal(got, want) {
			t.Errorf("DeclaredPaths(%T) = %q, want %q", value, got, want)
		}
	}
	if got := DeclaredPaths(reflect.TypeOf("a string")); got != nil {
		t.Errorf("DeclaredPaths(string) = %q, want none", got)
	}
}

// A nested field is witnessed where its key is in its containing value, in some value of each "*"
// segment, a map's or a slice's, whatever the key's value; it is not where every case leaves the
// key out (an omitempty pointer left nil, a map or a slice with no value).
func TestANestedFieldIsWitnessedByItsKeyThroughMapsAndSlices(t *testing.T) {
	t.Parallel()
	leaf := pathLeaf{ID: "a"}
	for _, row := range []struct {
		name  string
		value pathRecord
		want  []string
	}{
		{"every key held once", pathRecord{Count: 1, Node: pathNode{ByName: map[string]pathLeaf{"x": {}, "y": leaf}, List: []*pathLeaf{&leaf}, Pointer: &leaf, Next: &pathNode{}}}, nil},
		{"keys left out", pathRecord{Count: 1, Node: pathNode{Untagged: 1, ByName: map[string]pathLeaf{}}}, []string{"Node/by_name/*/id", "Node/list/*/id", "Node/next", "Node/pointer", "Node/pointer/id"}},
	} {
		_, unpopulated, err := fieldCoverage([]WrittenCase{captured(t, row.value)})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(unpopulated, row.want) {
			t.Errorf("%s: unpopulated fields = %q, want %q", row.name, unpopulated, row.want)
		}
	}
}

// DerivedDifferences finds an answer the reading lacks, one it answers otherwise and one the other
// build does not answer, and none where the answers agree.
func TestDerivedDifferencesFindEachAnswerGivenOtherwise(t *testing.T) {
	t.Parallel()
	reading := Reading{Derived: map[string]json.RawMessage{"kind": json.RawMessage("3"), "forms": json.RawMessage(`["a","b"]`)}}
	for _, row := range []struct {
		name string
		want map[string]any
		got  []string
	}{
		{"the same answers", map[string]any{"kind": 3, "forms": []string{"a", "b"}}, nil},
		{"an answer given otherwise", map[string]any{"kind": 4, "forms": []string{"a", "b"}}, []string{"kind answers 3, want 4"}},
		{"forms in another order", map[string]any{"kind": 3, "forms": []string{"b", "a"}}, []string{`forms answers ["a","b"], want ["b","a"]`}},
		{"an answer not given", map[string]any{"kind": 3, "forms": []string{"a", "b"}, "valid": true}, []string{"valid is not answered, want true"}},
		{"an answer the other build does not give", map[string]any{"kind": 3}, []string{`forms answers ["a","b"], which the other build does not answer`}},
	} {
		if got := DerivedDifferences(reading, row.want); !slices.Equal(got, row.got) {
			t.Errorf("%s: differences = %q, want %q", row.name, got, row.got)
		}
	}
}

// A capture writes a release's cases and its reading of each case of the head's bytes, under the
// package's tree, and a head test reads both back; a reading whose head bytes have changed since is
// refused as stale, and the head's file is held to what the head writes until -update rewrites it.
func TestACaptureIsReadBackAndARewrittenHeadMakesItStale(t *testing.T) {
	t.Parallel()
	head := filepath.Join(t.TempDir(), "head")
	out := filepath.Join(t.TempDir(), "out")
	pkg := filepath.Join(head, "internal", "thing")
	headCases := func(name string) []HeadCase {
		data, err := json.Marshal(record{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return []HeadCase{{Name: "named", Key: "thing.1", Bytes: data, Value: record{Name: name}}}
	}
	const command = "go test ./internal/thing -run '^TestThing$' -update"
	if err := requireHeadAt(pkg, "thing", command, headCases("the head"), readRecord, false); err == nil || !strings.Contains(err.Error(), "run "+command) {
		t.Fatalf("a missing head file: %v, want an error naming the command that writes it", err)
	}
	if err := requireHeadAt(pkg, "thing", command, headCases("the head"), readRecord, true); err != nil {
		t.Fatal(err)
	}
	if err := requireHeadAt(pkg, "thing", command, headCases("the head"), readRecord, false); err != nil {
		t.Fatalf("the head file as the head writes it: %v", err)
	}
	if err := requireHeadAt(pkg, "thing", command, headCases("the head, renamed"), readRecord, false); err == nil || !strings.Contains(err.Error(), "differs from what the head writes") {
		t.Fatalf("a head file of other bytes: %v, want it to differ", err)
	}

	writeRelease := func() ([]WrittenCase, error) {
		data, err := json.Marshal(record{Name: "the release", Count: 1})
		if err != nil {
			return nil, err
		}
		c, err := NewCase("named", "thing.1", data, record{Name: "the release", Count: 1}, readRecord)
		return []WrittenCase{c}, err
	}
	capture := Capture{Tag: "legion-envoy-v1.2.3", Commit: "0123abcd", Command: "bash capture --tag legion-envoy-v1.2.3 --out <dir>", Head: head, Out: out}
	if err := capture.Write([]Record{{Package: "internal/thing", Name: "thing", Write: writeRelease, Read: readRecord}}); err != nil {
		t.Fatal(err)
	}
	captured := filepath.Join(out, "internal", "thing")
	if tags, err := tagsAt(captured); err != nil || !slices.Equal(tags, []string{"legion-envoy-v1.2.3"}) {
		t.Fatalf("tags = %v, %v; want the one captured", tags, err)
	}
	written, err := readWrittenAt(captured, "legion-envoy-v1.2.3", "thing")
	if err != nil {
		t.Fatal(err)
	}
	if written.Commit != "0123abcd" || written.Command != capture.Command || len(written.Cases) != 1 {
		t.Fatalf("written = %+v, want the capture's header and its one case", written)
	}
	if differences := Differences(written.Cases[0].Reading, record{Name: "the release", Count: 1}); differences != nil {
		t.Errorf("the release's case reads %q", differences)
	}

	if err := os.MkdirAll(filepath.Join(captured, Dir, HeadDir), 0o755); err != nil {
		t.Fatal(err)
	}
	headFile, err := os.ReadFile(WrittenPath(pkg, HeadDir, "thing"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(WrittenPath(captured, HeadDir, "thing"), headFile, 0o644); err != nil {
		t.Fatal(err)
	}
	read, err := readHeadReadAt(captured, "legion-envoy-v1.2.3", "thing")
	if err != nil {
		t.Fatal(err)
	}
	if differences := Differences(read.Cases[0].Reading, record{Name: "the head"}); len(read.Cases) != 1 || differences != nil {
		t.Errorf("the release's reading of the head = %+v, differences %q", read.Cases, differences)
	}
	if err := requireHeadAt(captured, "thing", command, headCases("the head, renamed"), readRecord, true); err != nil {
		t.Fatal(err)
	}
	if _, err := readHeadReadAt(captured, "legion-envoy-v1.2.3", "thing"); err == nil || !strings.Contains(err.Error(), "run scripts/capture-release-records.sh --tag legion-envoy-v1.2.3 again") {
		t.Fatalf("a reading of head bytes since rewritten: %v, want it stale", err)
	}
}

// A capture whose head bytes are missing fails naming the record; a release whose reader refuses a
// case of the head's records the refusal; and a package with no release's directory has read none.
func TestACaptureRecordsARefusalAndFailsWithoutTheHeadsBytes(t *testing.T) {
	t.Parallel()
	head, out := t.TempDir(), t.TempDir()
	none := func() ([]WrittenCase, error) { return nil, nil }
	capture := Capture{Tag: "envoy-infra-v1.0.0", Commit: "abc", Command: "c", Head: head, Out: out}
	if err := capture.Write([]Record{{Package: "thing", Name: "thing", Write: none, Read: readRecord}}); err == nil || !strings.Contains(err.Error(), "thing thing: read the head's bytes") {
		t.Fatalf("a capture with no head bytes: %v, want an error naming the record", err)
	}
	unnamed, err := json.Marshal(record{})
	if err != nil {
		t.Fatal(err)
	}
	accept := func(string, []byte) (any, map[string]any, error) { return record{}, nil, nil }
	if err := requireHeadAt(filepath.Join(head, "thing"), "thing", "c", []HeadCase{{Name: "unnamed", Bytes: unnamed, Value: record{}}}, accept, true); err != nil {
		t.Fatal(err)
	}
	if err := capture.Write([]Record{{Package: "thing", Name: "thing", Write: none, Read: readRecord}}); err != nil {
		t.Fatal(err)
	}
	var read HeadRead
	if err := readFixture(HeadReadPath(filepath.Join(out, "thing"), "envoy-infra-v1.0.0", "thing"), &read); err != nil {
		t.Fatal(err)
	}
	if len(read.Cases) != 1 || read.Cases[0].Reading.Error != "a record names itself" {
		t.Errorf("the release's reading = %+v, want its refusal", read.Cases)
	}
	if _, err := tagsAt(filepath.Join(head, "thing")); err == nil || !strings.HasPrefix(err.Error(), "UNKNOWN: ") {
		t.Errorf("a package with only the head's directory: %v, want UNKNOWN", err)
	}
}

// A field of a later release is added to an object and leaves its other keys as they were; a value
// that is no object is refused.
func TestAnUnknownFieldIsAddedBesideTheOthers(t *testing.T) {
	t.Parallel()
	data, err := WithUnknownField([]byte(`{"name":"a","count":2}`))
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		t.Fatal(err)
	}
	if len(object) != 3 || string(object["name"]) != `"a"` || string(object["count"]) != "2" || object[UnknownField] == nil {
		t.Errorf("object = %s, want name, count and %s", data, UnknownField)
	}
	if _, err := WithUnknownField([]byte(`["a"]`)); err == nil {
		t.Error("a field was added to an array")
	}
}
