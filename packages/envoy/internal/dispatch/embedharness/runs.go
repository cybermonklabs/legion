package embedharness

import (
	"strconv"
	"time"
)

// A setup is one candidate at one text of the change, and its label names both, joined by a dot:
// score_set.py takes a label of letters, digits, dots, underscores and hyphens, and a candidate's
// name holds no dot (ParseCandidates). The three texts are the steps the pull request reports:
// main's text; the passages' context of RC1 with main's issue text; and that context with the
// issue's text of RC2 at one candidate length.

// TextOneLabel is the label of candidate at text version 1, main's text for every passage and
// issue.
func TextOneLabel(candidate string) string { return candidate + ".text-1" }

// ContextLabel is the label of candidate at the passages' context of text version 2 with each
// issue's text of version 1: the step of RC1 alone.
func ContextLabel(candidate string) string { return candidate + ".text-2-issue-1" }

// LengthLabel is the label of candidate at text version 2 with each issue's text cut at specRunes
// runes of its spec: the step of RC2, at one candidate length.
func LengthLabel(candidate string, specRunes int) string {
	return candidate + ".text-2-issue-" + strconv.Itoa(specRunes)
}

// FloorLabel is the label of setup's list fused with the keyword-only answers at floor.
func FloorLabel(setup string, floor Floor) string { return setup + ".floor-" + floor.String() }

// DocumentsCommentsLabel is the label of setup's list of documents and comments alone: the
// sample's items of those two kinds, ranked by cosine with setup's vectors, which the measure of
// documents and comments scores beside the setup's own list.
func DocumentsCommentsLabel(setup string) string { return setup + ".documents-comments" }

// RunSpec is what every line of one saved run the harness writes shares: the run's label, the
// version of the set it answers, how many results a query keeps, the commit and the settings its
// header records, and when the run began and ended.
type RunSpec struct {
	Label      string
	SetVersion int
	Limit      int
	Commit     string
	Settings   map[string]any
	StartedAt  time.Time
	EndedAt    time.Time
}

// AnswerRun is the saved run of spec that answers queries, each with the results results gives
// for its index. It is a full-search run, since what it holds is a ranked answer to score. Each
// query carries one request that answered 200 at the run's start: the harness asked no server,
// and a line of a saved run holds at least one request, which says whether its results stand.
func AnswerRun(spec RunSpec, queries []Query, results func(query int) []RunResult) SavedRun {
	run := SavedRun{
		Header: RunHeader{
			Label: spec.Label, SetVersion: spec.SetVersion, Mode: ModeFull, ProgramVersion: ProgramVersion,
			StartedAt: runTime(spec.StartedAt), Limit: spec.Limit, Commit: spec.Commit, Settings: spec.Settings,
			EndedAt: runTime(spec.EndedAt),
		},
		Lines: make([]RunLine, len(queries)),
	}
	answered := 200
	for index, query := range queries {
		run.Lines[index] = RunLine{
			ID:       query.ID,
			Requests: []RunRequest{{At: runTime(spec.StartedAt), Status: &answered}},
			Results:  results(index),
		}
	}
	return run
}
