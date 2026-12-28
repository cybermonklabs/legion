package telemetry_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// TestAMergeFileGivesItsDeclarationsInBothFormsTheStoreWrites reads one changed Lean or Rocq file
// of the merge facts in both forms ClickHouse writes a tuple in: an array where the read's body
// names no element, and an object where it names them, each declaration in the same form as its
// file. The seventh member, declarations, gives each declaration's side, kind, name (null for one
// with no name) and placeholder count. A file with no seventh member, an object with no
// declarations member, and a declarations member that is null give no declaration evidence, and
// an empty list is a known list of none: the two must stay apart, since a version 4 row reaches
// the reader with an empty list. The eighth member, reason, is empty for a file the read counted
// with certainty and a code such as rocq_not_read for one it did not; a tuple of six or seven
// members and an object with no reason member give an empty reason. An empty path is a side that
// does not exist. A tuple of another length, a reason that is not text, and a declaration that is
// not a whole tuple are errors, never a file.
func TestAMergeFileGivesItsDeclarationsInBothFormsTheStoreWrites(t *testing.T) {
	t.Parallel()
	proof := "Linux/A/Proof.lean"
	name := "Linux.A.cmp_spec"
	falls := []telemetry.ExperimentMergeDeclaration{
		{Side: "before", Kind: "theorem", Name: &name, Count: 1},
		{Side: "after", Kind: "theorem", Name: nil, Count: 0},
	}
	one, zero := uint32(1), uint32(0)
	modified := telemetry.ExperimentMergeFile{OldPath: &proof, NewPath: &proof, Status: "modified", Before: &one, After: &zero, Complete: true}
	with := func(declarations []telemetry.ExperimentMergeDeclaration) telemetry.ExperimentMergeFile {
		file := modified
		file.HasDeclarations, file.Declarations = true, declarations
		return file
	}
	added := telemetry.ExperimentMergeFile{NewPath: new("Kernel/B.v"), Status: "added", After: &zero, Complete: true, HasDeclarations: true,
		Declarations: []telemetry.ExperimentMergeDeclaration{{Side: "after", Kind: "Lemma", Name: new("Kernel.B.l"), Count: 0}}}
	notCounted := telemetry.ExperimentMergeFile{OldPath: new("Kernel/B.v"), NewPath: new("Kernel/B.v"), Status: "modified", HasDeclarations: true,
		Declarations: []telemetry.ExperimentMergeDeclaration{}, Reason: "rocq_not_read"}
	for _, tc := range []struct {
		name, text string
		want       telemetry.ExperimentMergeFile
	}{
		{"a tuple of seven members", `["Linux/A/Proof.lean", "Linux/A/Proof.lean", "modified", 1, 0, 1, ` +
			`[["before", "theorem", "Linux.A.cmp_spec", 1], ["after", "theorem", null, 0]]]`, with(falls)},
		{"an object with declarations", `{"old_path": "Linux/A/Proof.lean", "new_path": "Linux/A/Proof.lean", "status": "modified", ` +
			`"before_count": 1, "after_count": 0, "complete": 1, "declarations": [` +
			`{"side": "before", "kind": "theorem", "name": "Linux.A.cmp_spec", "count": 1}, ` +
			`{"side": "after", "kind": "theorem", "name": null, "count": 0}]}`, with(falls)},
		{"an added file with no old side", `{"old_path": "", "new_path": "Kernel/B.v", "status": "added", "before_count": null, ` +
			`"after_count": 0, "complete": 1, "declarations": [{"side": "after", "kind": "Lemma", "name": "Kernel.B.l", "count": 0}]}`, added},
		{"a tuple with an empty list", `["Linux/A/Proof.lean", "Linux/A/Proof.lean", "modified", 1, 0, 1, []]`,
			with([]telemetry.ExperimentMergeDeclaration{})},
		{"a tuple of eight members", `["Linux/A/Proof.lean", "Linux/A/Proof.lean", "modified", 1, 0, 1, ` +
			`[["before", "theorem", "Linux.A.cmp_spec", 1], ["after", "theorem", null, 0]], ""]`, with(falls)},
		{"a tuple of eight members with a reason", `["Kernel/B.v", "Kernel/B.v", "modified", null, null, 0, [], "rocq_not_read"]`,
			notCounted},
		{"an object with a reason", `{"old_path": "Kernel/B.v", "new_path": "Kernel/B.v", "status": "modified", ` +
			`"before_count": null, "after_count": null, "complete": 0, "declarations": [], "reason": "rocq_not_read"}`, notCounted},
		{"an object with an empty list", `{"old_path": "Linux/A/Proof.lean", "new_path": "Linux/A/Proof.lean", "status": "modified", ` +
			`"before_count": 1, "after_count": 0, "complete": 1, "declarations": []}`, with([]telemetry.ExperimentMergeDeclaration{})},
		{"a tuple of six members", `["Linux/A/Proof.lean", "Linux/A/Proof.lean", "modified", 1, 0, 1]`, modified},
		{"an object with no declarations member", `{"old_path": "Linux/A/Proof.lean", "new_path": "Linux/A/Proof.lean", ` +
			`"status": "modified", "before_count": 1, "after_count": 0, "complete": 1}`, modified},
		{"a null declarations member", `{"old_path": "Linux/A/Proof.lean", "new_path": "Linux/A/Proof.lean", ` +
			`"status": "modified", "before_count": 1, "after_count": 0, "complete": 1, "declarations": null}`, modified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var file telemetry.ExperimentMergeFile
			if err := json.Unmarshal([]byte(tc.text), &file); err != nil {
				t.Fatalf("read %s: %v", tc.text, err)
			}
			if !reflect.DeepEqual(file, tc.want) || (file.Declarations == nil) != (tc.want.Declarations == nil) {
				t.Errorf("read %s\n= %+v (declarations %+v),\nwant %+v (declarations %+v)", tc.text, file, file.Declarations, tc.want, tc.want.Declarations)
			}
		})
	}
	for _, text := range []string{
		`["Linux/A/Proof.lean", "Linux/A/Proof.lean", "modified", 1, 0]`,
		`["Linux/A/Proof.lean", "Linux/A/Proof.lean", "modified", 1, 0, 1, [], "", "extra"]`,
		`["Linux/A/Proof.lean", "Linux/A/Proof.lean", "modified", 1, 0, 1, [], 7]`,
		`["Linux/A/Proof.lean", "Linux/A/Proof.lean", "modified", 1, 0, 1, [["before", "theorem", "Linux.A.cmp_spec"]]]`,
		`["Linux/A/Proof.lean", "Linux/A/Proof.lean", "modified", 1, 0, 1, [["before", "theorem", "Linux.A.cmp_spec", -1]]]`,
	} {
		var file telemetry.ExperimentMergeFile
		if err := json.Unmarshal([]byte(text), &file); err == nil {
			t.Errorf("read %s = %+v, want an error", text, file)
		}
	}
}
