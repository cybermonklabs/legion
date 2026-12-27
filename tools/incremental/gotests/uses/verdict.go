package uses

import (
	"cmp"
	"slices"

	"github.com/sjawhar/legion/tools/incremental/gotests/marks"
	"github.com/sjawhar/legion/tools/testkeys/analysis"
)

// Verdict is what the engine would do with one test of a recorded run after an edit, and why.
//
// OwnMoved, LeftMoved and SharedMoved are the declarations whose answer is another one now, by why the
// test depends on them. Static says that testkeys' key of the test changed.
type Verdict struct {
	Test
	OwnMoved    []string
	LeftMoved   []string
	SharedMoved []string
	Runs        bool
	Static      bool
}

// Verdicts compares a process recorded at was with the tree of now, the top-level tests before those below
// them. Whole says why every test runs, where
// something moved on which every test depends.
func Verdicts(p marks.Process, was, now *analysis.Binary) (verdicts []Verdict, whole string) {
	switch {
	case was.Unknown != "" || now.Unknown != "":
		whole = "unknown " + cmp.Or(was.Unknown, now.Unknown)
	case was.Build != now.Build:
		whole = "the build"
	case was.Order != now.Order:
		whole = "the order of start-up"
	}
	today := make(map[string]string, len(now.Uses))
	for _, u := range now.Uses {
		today[u.ID] = u.Code
	}
	moved := func(list []int32) (out []string) {
		for _, i := range list {
			if u := was.Uses[i]; today[u.ID] != u.Code {
				out = append(out, u.ID)
			}
		}
		return out
	}
	run := Of(p, was)
	shared := moved(run.Shared)
	for _, t := range slices.Concat(run.Tests, run.Subtests) {
		v := Verdict{Test: t, OwnMoved: moved(t.Own), LeftMoved: moved(t.Left), SharedMoved: shared}
		v.Runs = whole != "" || t.Unknown != "" || len(v.OwnMoved)+len(v.LeftMoved)+len(shared) > 0
		v.Static = was.Keys[t.Name] == "" || was.Keys[t.Name] != now.Keys[t.Name]
		verdicts = append(verdicts, v)
	}
	return verdicts, whole
}
