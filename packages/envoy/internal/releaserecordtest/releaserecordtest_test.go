package releaserecordtest

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type sender struct {
	Session string `json:"session"`
}

type record struct {
	Name     string            `json:"name"`
	Count    int               `json:"count,omitempty"`
	Sender   *sender           `json:"sender,omitempty"`
	Labels   map[string]string `json:"labels,omitempty"`
	internal string
}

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

// A reading names each exported field by its Go name, writes a zero as null whatever its type's own
// encoding of a zero, and leaves an unexported field out.
func TestAReadingNamesEachExportedFieldAndWritesAZeroAsNull(t *testing.T) {
	t.Parallel()
	reading, err := Read(record{Name: "a", Sender: &sender{Session: "s"}, internal: "hidden"}, map[string]any{"forms": []string{"x", "y"}})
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

// A field that every case leaves empty or does not read is unpopulated, whatever its kind; a field
// one case sets is populated; a field no case's type declares is not asked for.
func TestFieldCoverageRequiresAValueInAtLeastOneCase(t *testing.T) {
	t.Parallel()
	captured := func(value record) WrittenCase {
		t.Helper()
		reading, err := Read(value, nil)
		if err != nil {
			t.Fatal(err)
		}
		return WrittenCase{Reading: reading}
	}
	full := record{Name: "set", Count: 1, Sender: &sender{Session: "s"}, Labels: map[string]string{"key": "value"}}
	for _, row := range []struct {
		name  string
		cases []WrittenCase
		want  []string
	}{
		{"all zero", []WrittenCase{captured(record{}), captured(record{})}, []string{"Count", "Labels", "Name", "Sender"}},
		{"missing or zero in every case", []WrittenCase{{Reading: Reading{}}, captured(record{})}, []string{"Count", "Labels", "Name", "Sender"}},
		{"one populated case", []WrittenCase{captured(record{}), captured(full)}, nil},
		{"fields populated in different cases", []WrittenCase{captured(record{Name: "set", Count: 1}), captured(record{Sender: full.Sender, Labels: full.Labels})}, nil},
		{"nil and empty containers", []WrittenCase{captured(record{Name: "set", Count: 1, Sender: full.Sender}), captured(record{Labels: map[string]string{}})}, []string{"Labels"}},
		{"a nonnil pointer to a zero struct", []WrittenCase{captured(record{Name: "set", Count: 1, Sender: &sender{}, Labels: full.Labels})}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			declared, unpopulated := fieldCoverage(row.cases)
			if want := []string{"Count", "Labels", "Name", "Sender"}; !slices.Equal(declared, want) {
				t.Errorf("declared fields = %v, want %v", declared, want)
			}
			if !slices.Equal(unpopulated, row.want) {
				t.Errorf("unpopulated fields = %v, want %v", unpopulated, row.want)
			}
		})
	}
	if declared, _ := fieldCoverage(nil); len(declared) != 0 {
		t.Errorf("no cases declare fields %v", declared)
	}
	olderType := []WrittenCase{{Reading: Reading{Fields: map[string]json.RawMessage{"Name": json.RawMessage(`"set"`)}}}}
	if declared, unpopulated := fieldCoverage(olderType); !slices.Equal(declared, []string{"Name"}) || unpopulated != nil {
		t.Errorf("a type that declares only Name: declared %v, unpopulated %v; want [Name] and none", declared, unpopulated)
	}
}

// The coverage takes as empty exactly the readings Differences takes as the same as an absent
// field, so a field it counts as set is one whose rename the comparison sees.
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
			cases := []WrittenCase{{Reading: Reading{Fields: map[string]json.RawMessage{"Value": json.RawMessage(row.raw)}}}}
			want := []string{"Value"}
			if row.set {
				want = nil
			}
			_, unpopulated := fieldCoverage(cases)
			if !slices.Equal(unpopulated, want) {
				t.Errorf("unpopulated fields = %v, want %v", unpopulated, want)
			}
			if same, err := sameJSON(json.RawMessage(row.raw), json.RawMessage("null")); err == nil && same == row.set {
				t.Errorf("Differences takes %s as an absent field: %v, but the coverage takes it as set: %v", row.raw, same, row.set)
			}
		})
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
