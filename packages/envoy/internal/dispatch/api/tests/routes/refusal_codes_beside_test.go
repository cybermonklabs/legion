//go:build testhooks

package routes_test

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

const (
	v2CodesBeside        = "v2-refusal-codes-beside"
	theOldListOfCodes    = "testdata/" + v2CodesBeside + ".txt is there, and no test reads it: give each code that you added to it an empty file of its name, testdata/" + v2CodesBeside + "/<group>/<CODE>, and delete it"
	noGroupOfCodesBeside = " is in the folder of no group. Move it into the one whose sentence says how the caller's next step differs from that of every case:"
)

var groupsBeside = map[string]string{
	"another-was-first":    "Another caller acted first, or holds the name or the thing.",
	"caller-replaced":      "Another took the caller's place, or its sign-in changed: it reads who it is before it sends again.",
	"carrier-at-fault":     "The fault is in what carries a write, a header that every write takes or the connection, and in no value of the route.",
	"close-not-ready":      "What an issue still lacks before it closes.",
	"delivery-not-taken":   "Why a delivery cannot be taken.",
	"earlier-request":      "What became of an earlier request under the same key.",
	"not-offered-here":     "The deployment, or this server process, does not offer what the request needs.",
	"page-not-given":       "The answer is too large to give whole, or the place in a list is past its time.",
	"question-changed":     "What changed in a question that somebody answers.",
	"right-missing":        "Which right the caller lacks: each code says whom to ask.",
	"thing-does-not-admit": "What the thing is, or the state it stands in, does not admit the request.",
	"work-under-way":       "Other work is under way: the same request can succeed once that ends.",
}

func codesBeside(t *testing.T, testdata fs.FS) (codes, faults []string) {
	t.Helper()
	if _, err := fs.Stat(testdata, v2CodesBeside+".txt"); err == nil {
		faults = append(faults, theOldListOfCodes)
	}
	err := fs.WalkDir(testdata, v2CodesBeside, func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if groupsBeside[strings.TrimPrefix(path.Dir(file), v2CodesBeside+"/")] == "" {
			fault := "testdata/" + file + noGroupOfCodesBeside
			for _, group := range slices.Sorted(maps.Keys(groupsBeside)) {
				fault += fmt.Sprintf("\n%s: %s", group, groupsBeside[group])
			}
			faults = append(faults, fault)
		}
		codes = append(codes, path.Base(file))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return codes, faults
}

// TestEachCodeBesideTheCasesHasAFileInAGroup holds the codes of /api/v2 that stand beside the cases many
// routes meet (apicode.SharedRefusals) to one empty file each, testdata/v2-refusal-codes-beside/, in the
// folder of a group. A group says how the caller's next step differs from that of every case. A code that
// says what a case says has no file: the route declares the case's condition with the case's code. Two
// pull requests that each add a code then change no file in common. TestEachRefusalOfAV2RouteFollowsTheCases
// reads the codes.
//
// A list of these codes in one file, testdata/v2-refusal-codes-beside.txt, fails here, since no test reads it.
func TestEachCodeBesideTheCasesHasAFileInAGroup(t *testing.T) {
	t.Parallel()
	_, faults := codesBeside(t, os.DirFS("../../testdata"))
	for _, fault := range faults {
		t.Error(fault)
	}

	const held = v2CodesBeside + "/not-offered-here/FEATURE_OFF"
	for _, control := range []struct {
		name, file, fault string
		codes             []string
	}{
		{name: "a code in the folder of a group passes", file: v2CodesBeside + "/right-missing/NOT_AUTHOR", codes: []string{"FEATURE_OFF", "NOT_AUTHOR"}},
		{name: "the old list fails", file: v2CodesBeside + ".txt", codes: []string{"FEATURE_OFF"}, fault: theOldListOfCodes},
		{name: "a code in no folder fails", file: v2CodesBeside + "/PUSH_OFF", codes: []string{"PUSH_OFF", "FEATURE_OFF"}, fault: "testdata/" + v2CodesBeside + "/PUSH_OFF" + noGroupOfCodesBeside},
		{name: "a code in the folder of no group fails", file: v2CodesBeside + "/others/PUSH_OFF", codes: []string{"FEATURE_OFF", "PUSH_OFF"}, fault: "testdata/" + v2CodesBeside + "/others/PUSH_OFF" + noGroupOfCodesBeside},
	} {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			codes, faults := codesBeside(t, fstest.MapFS{held: {}, control.file: {}})
			if !slices.Equal(codes, control.codes) {
				t.Errorf("codes %q, want %q", codes, control.codes)
			}
			if got := strings.Join(faults, "\n"); len(faults) > 1 || !strings.HasPrefix(got, control.fault) || (got == "") != (control.fault == "") {
				t.Errorf("faults %q, want %q", faults, control.fault)
			}
		})
	}
}
