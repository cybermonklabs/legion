//go:build testhooks

package experiments_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

const (
	experimentTestRepo    = "example/exp-xb"
	experimentTestProject = "SBX"
	experimentTestID      = "exp-xb"
	experimentTestRunKey  = "exp-xb-r1"
)

// experimentSegmentFact is a row of the default segment: the project SBX's experiment exp-xb,
// bound to the launch exp-xb-r1, whose run key is not the experiment ID.
func experimentSegmentFact(kind string) telemetry.ExperimentMergeFact {
	return telemetry.ExperimentMergeFact{
		Kind: kind, Project: experimentTestProject, ExperimentID: experimentTestID, RunKey: new(experimentTestRunKey),
		Measure: new("c-throughput"), RegistrationVersion: new("3"), RepositoryID: new(uint64(4001)), Repo: experimentTestRepo,
		Version: "v-1", RunAt: experimentFactsAt,
	}
}

// experimentDeclaredFile is the modified Lean file path whose one declaration, of the kind kind
// and the name name, holds before placeholders before the merge and after after it, with its
// declarations given.
func experimentDeclaredFile(path, kind, name string, before, after uint32) telemetry.ExperimentMergeFile {
	return telemetry.ExperimentMergeFile{
		OldPath: new(path), NewPath: new(path), Status: "modified", Before: new(before), After: new(after), Complete: true,
		HasDeclarations: true, Declarations: []telemetry.ExperimentMergeDeclaration{
			{Side: "before", Kind: kind, Name: new(name), Count: before},
			{Side: "after", Kind: kind, Name: new(name), Count: after},
		},
	}
}

var experimentFactsAt = time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)

func experimentCoverageFact(from, until time.Time, state, reason string) telemetry.ExperimentMergeFact {
	fact := experimentSegmentFact("coverage")
	fact.CoveredFrom, fact.CoveredUntil, fact.State = new(from), new(until), new(state)
	if reason != "" {
		fact.Reason = new(reason)
	}
	return fact
}

func experimentMergeFact(sha string, pr uint64, merged time.Time, evidence string, files ...telemetry.ExperimentMergeFile) telemetry.ExperimentMergeFact {
	fact := experimentSegmentFact("merge")
	fact.SHA, fact.MergedAt, fact.Evidence, fact.Files = new(sha), new(merged), new(evidence), files
	if pr != 0 {
		fact.PR = new(pr)
	}
	return fact
}

func experimentCommitFact(sha, state string, committed *time.Time, evidence string, files ...telemetry.ExperimentMergeFile) telemetry.ExperimentMergeFact {
	fact := experimentSegmentFact("commit")
	fact.SHA, fact.PRState, fact.CommittedAt, fact.Evidence, fact.Files = new(sha), new(state), committed, new(evidence), files
	return fact
}

func experimentDeliveredJSON(t *testing.T, delivered api.ExperimentDeliveredReadForTest) string {
	t.Helper()
	text, err := json.Marshal(delivered)
	if err != nil {
		t.Fatalf("encode delivered: %v", err)
	}
	return string(text)
}

// experimentOtherSegment moves fact to a second segment of the same launch and publication: the
// measure c-time over the repository example/exp-xc.
func experimentOtherSegment(fact telemetry.ExperimentMergeFact) telemetry.ExperimentMergeFact {
	fact.Measure, fact.RepositoryID, fact.Repo = new("c-time"), new(uint64(4003)), "example/exp-xc"
	return fact
}

// TestTheMergesOfAWindowAreKnownOnlyWhenTheFactsCoverIt holds the merges of a window to be known
// only when every segment of the facts' one answer is covered: each segment's one coverage row is
// complete, starts at or before the window's start and reaches the window's end, and every merge
// and commit belongs to a segment with a coverage row. Otherwise, with no coverage row, a coverage
// row that is not complete, starts after the window's start (with a merge in its covered part) or
// ends before the window's end, one of two segments not covered, a merge of no covered segment, or
// a merge with no single merge time, every count is null beside the reason, never 0. The
// repositories are the segments' own, for display, and none without a coverage row: no name is
// built from the ID. A covered window with no merge is 0. The source's version and published_at
// are those of the one publication every row of the answer names, also where no row is a coverage
// row. The run key differs from the experiment ID in every case, and the controls are known: a
// segment that holds exactly the window, and two covered segments of the publication.
func TestTheMergesOfAWindowAreKnownOnlyWhenTheFactsCoverIt(t *testing.T) {
	t.Parallel()
	from, to := experimentDay, experimentDay.Add(24*time.Hour)
	falls := experimentDeclaredFile("Linux/A/Proof.lean", "theorem", "Linux.A.cmp_spec", 1, 0)
	covered := experimentCoverageFact(from.Add(-time.Hour), to.Add(time.Hour), api.ExperimentCoverageCompleteForTest, "")
	noSegment := experimentMergeFact("m2", 8, from.Add(2*time.Hour), api.ExperimentDeclarationsCompleteForTest, falls)
	noSegment.RepositoryID = new(uint64(4002))
	undated := experimentMergeFact("m3", 9, from, api.ExperimentDeclarationsCompleteForTest, falls)
	undated.MergedAt = nil
	twoTimes := experimentMergeFact("m4", 10, from.Add(3*time.Hour), api.ExperimentDeclarationsCompleteForTest, falls)
	twoTimesAgain := experimentMergeFact("m4", 10, from.Add(4*time.Hour), api.ExperimentDeclarationsCompleteForTest, falls)
	merge := experimentMergeFact("m1", 7, from.Add(time.Hour), api.ExperimentDeclarationsCompleteForTest, falls)
	lateMerge := experimentMergeFact("m1", 7, from.Add(7*time.Hour), api.ExperimentDeclarationsCompleteForTest, falls)
	walking := experimentOtherSegment(experimentCoverageFact(from, to, "extending", "the walk has reached 26 Dec, 12:00 UTC"))
	repos := []string{experimentTestRepo}
	for _, tc := range []struct {
		name         string
		facts        []telemetry.ExperimentMergeFact
		reason       string
		repositories []string
	}{
		{"no coverage row", []telemetry.ExperimentMergeFact{merge}, "Merge coverage for this repository and period is not verified.", []string{}},
		{"no row at all", nil, "Merge coverage for this repository and period is not verified.", []string{}},
		{"coverage that ends before the window's end", []telemetry.ExperimentMergeFact{
			experimentCoverageFact(from, to.Add(-time.Hour), api.ExperimentCoverageCompleteForTest, ""), merge,
		}, "Merge coverage for this repository and period is not verified.", repos},
		{"coverage that starts after the window's start", []telemetry.ExperimentMergeFact{
			experimentCoverageFact(from.Add(6*time.Hour), to, api.ExperimentCoverageCompleteForTest, ""), lateMerge,
		}, "Merge coverage for this repository and period is not verified.", repos},
		{"coverage that is not complete gives its own reason", []telemetry.ExperimentMergeFact{
			experimentCoverageFact(from, to, "extending", "the walk has reached 26 Dec, 12:00 UTC"), merge,
		}, "the walk has reached 26 Dec, 12:00 UTC", repos},
		{"one of two segments not complete", []telemetry.ExperimentMergeFact{covered, merge, walking},
			"the walk has reached 26 Dec, 12:00 UTC", []string{experimentTestRepo, "example/exp-xc"}},
		{"a merge of no covered segment", []telemetry.ExperimentMergeFact{covered, merge, noSegment}, "no coverage row of its own", repos},
		{"a merge with no merge time", []telemetry.ExperimentMergeFact{covered, merge, undated}, "1 merge has no merge time", repos},
		{"a merge with two merge times", []telemetry.ExperimentMergeFact{covered, merge, twoTimes, twoTimesAgain}, "1 merge has no merge time", repos},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			delivered, source := experimentMergesOfOne(experimentTestProject, experimentTestID, tc.facts, from, to)
			if delivered.Merges != nil || delivered.Proofs != nil || delivered.ProofChanges != nil || delivered.Unknown != nil ||
				len(delivered.Pulls)+len(delivered.Days)+len(delivered.Commits) != 0 || delivered.Reason == nil ||
				!strings.Contains(*delivered.Reason, tc.reason) || source.Reason == nil || *source.Reason != *delivered.Reason {
				t.Errorf("delivered = %s, source %s; want every count null and no merge beside a reason holding %q",
					experimentDeliveredJSON(t, delivered), experimentJSON(t, source), tc.reason)
			}
			if !slices.Equal(delivered.Repositories, tc.repositories) {
				t.Errorf("repositories = %q, want %q", delivered.Repositories, tc.repositories)
			}
		})
	}
	delivered, source := experimentMergesOfOne(experimentTestProject, experimentTestID, []telemetry.ExperimentMergeFact{covered}, from, to)
	if want, wantSource := `{"repositories":["`+experimentTestRepo+`"],"merges":0,"proofs":0,"proof_changes":0,"unknown":0,"reason":null,`+
		`"days":[],"pulls":[],"commits":[]}`, `{"observed_at":null,"version":"v-1","published_at":"2026-12-27T01:00:00Z","reason":null}`; experimentDeliveredJSON(t, delivered) != want ||
		experimentJSON(t, source) != wantSource {
		t.Errorf("a covered window with no merge = %s, source %s; want %s and source %s",
			experimentDeliveredJSON(t, delivered), experimentJSON(t, source), want, wantSource)
	}
	_, source = experimentMergesOfOne(experimentTestProject, experimentTestID, []telemetry.ExperimentMergeFact{merge}, from, to)
	if source.Version == nil || *source.Version != "v-1" || source.PublishedAt == nil || !source.PublishedAt.Equal(experimentFactsAt) ||
		source.Reason == nil {
		t.Errorf("facts with no coverage row: source %s; want the publication v-1 of their merge, published at %v, beside the reason",
			experimentJSON(t, source), experimentFactsAt)
	}
	exact := experimentCoverageFact(from, to, api.ExperimentCoverageCompleteForTest, "")
	delivered, source = experimentMergesOfOne(experimentTestProject, experimentTestID, []telemetry.ExperimentMergeFact{exact, merge}, from, to)
	if delivered.Merges == nil || *delivered.Merges != 1 || source.Reason != nil {
		t.Errorf("control: a complete segment that holds exactly the window = %s, source %s; want its 1 merge known",
			experimentDeliveredJSON(t, delivered), experimentJSON(t, source))
	}
	second := experimentOtherSegment(experimentCoverageFact(from, to, api.ExperimentCoverageCompleteForTest, ""))
	secondMerge := experimentOtherSegment(experimentMergeFact("m7", 7, from.Add(2*time.Hour), api.ExperimentDeclarationsCompleteForTest, falls))
	delivered, source = experimentMergesOfOne(experimentTestProject, experimentTestID,
		[]telemetry.ExperimentMergeFact{covered, merge, second, secondMerge}, from, to)
	if delivered.Merges == nil || *delivered.Merges != 2 || delivered.Proofs == nil || *delivered.Proofs != 2 || source.Reason != nil ||
		!slices.Equal(delivered.Repositories, []string{experimentTestRepo, "example/exp-xc"}) ||
		source.Version == nil || *source.Version != "v-1" || source.PublishedAt == nil || !source.PublishedAt.Equal(experimentFactsAt) {
		t.Errorf("control: two covered segments of one publication = %s, source %s; want both merges, both repositories, "+
			"and the publication v-1 published at %v", experimentDeliveredJSON(t, delivered), experimentJSON(t, source), experimentFactsAt)
	}
	shared := experimentOtherSegment(experimentMergeFact("m1", 7, from.Add(time.Hour), api.ExperimentDeclarationsCompleteForTest, falls))
	shared.RepositoryID, shared.Repo = merge.RepositoryID, merge.Repo
	sharedCoverage := experimentOtherSegment(experimentCoverageFact(from, to, api.ExperimentCoverageCompleteForTest, ""))
	sharedCoverage.RepositoryID, sharedCoverage.Repo = merge.RepositoryID, merge.Repo
	delivered, source = experimentMergesOfOne(experimentTestProject, experimentTestID,
		[]telemetry.ExperimentMergeFact{covered, merge, sharedCoverage, shared}, from, to)
	if delivered.Merges == nil || *delivered.Merges != 1 || len(delivered.Pulls) != 1 || delivered.Pulls[0].Number == nil ||
		*delivered.Pulls[0].Number != 7 || source.Reason != nil {
		t.Errorf("a pull request two segments of the launch link = %s, source %s; want it counted once, as #7",
			experimentDeliveredJSON(t, delivered), experimentJSON(t, source))
	}
}

// TestAnAnswerOfTheMergeFactsThatDoesNotAgreeWithItselfAddsNoMergeAndNoPublication holds the facts'
// one answer for the window to add no merge, no repository and no publication, beside a reason
// that says it does not agree with itself and why, when a row names another project or experiment
// ID than the one asked for, or no positive repository ID, when the rows name more than one run
// key, publication or publication time, when a run key or publication is empty, or when a segment
// has two coverage rows. Its source's version and published_at are then null, so a page shows the
// age of the merges as unknown beside the reason. The controls keep their publication: two covered
// segments of one publication, and rows of one publication that name no launch.
func TestAnAnswerOfTheMergeFactsThatDoesNotAgreeWithItselfAddsNoMergeAndNoPublication(t *testing.T) {
	t.Parallel()
	from, to := experimentDay, experimentDay.Add(24*time.Hour)
	falls := experimentDeclaredFile("Linux/A/Proof.lean", "theorem", "Linux.A.cmp_spec", 1, 0)
	covered := experimentCoverageFact(from, to, api.ExperimentCoverageCompleteForTest, "")
	merge := experimentMergeFact("m1", 7, from.Add(time.Hour), api.ExperimentDeclarationsCompleteForTest, falls)
	second := experimentOtherSegment(covered)
	secondMerge := experimentOtherSegment(experimentMergeFact("m2", 8, from.Add(2*time.Hour), api.ExperimentDeclarationsCompleteForTest, falls))
	each := func(change func(fact *telemetry.ExperimentMergeFact), facts ...telemetry.ExperimentMergeFact) []telemetry.ExperimentMergeFact {
		changed := slices.Clone(facts)
		for i := range changed {
			change(&changed[i])
		}
		return changed
	}
	one := func(fact telemetry.ExperimentMergeFact, change func(fact *telemetry.ExperimentMergeFact)) telemetry.ExperimentMergeFact {
		change(&fact)
		return fact
	}
	later := func(fact *telemetry.ExperimentMergeFact) { fact.RunAt = experimentFactsAt.Add(time.Hour) }
	republished := func(fact *telemetry.ExperimentMergeFact) { fact.Version = "v-9" }
	for _, tc := range []struct {
		name  string
		facts []telemetry.ExperimentMergeFact
		cause string
	}{
		{"a row of another experiment", []telemetry.ExperimentMergeFact{covered, merge, second,
			one(secondMerge, func(fact *telemetry.ExperimentMergeFact) { fact.ExperimentID = "exp-xa" })},
			"it holds rows of another project or experiment than SBX's exp-xb"},
		{"a row of another project", []telemetry.ExperimentMergeFact{covered, merge,
			one(second, func(fact *telemetry.ExperimentMergeFact) { fact.Project = "OTHER" }), secondMerge},
			"it holds rows of another project or experiment than SBX's exp-xb"},
		{"a row with no repository ID", []telemetry.ExperimentMergeFact{covered, merge, second,
			one(secondMerge, func(fact *telemetry.ExperimentMergeFact) { fact.RepositoryID = nil })}, "a row names no positive repository ID"},
		{"a row whose repository ID is 0", []telemetry.ExperimentMergeFact{covered, merge,
			one(second, func(fact *telemetry.ExperimentMergeFact) { fact.RepositoryID = new(uint64(0)) })}, "a row names no positive repository ID"},
		{"rows of two launches", []telemetry.ExperimentMergeFact{covered, merge,
			one(second, func(fact *telemetry.ExperimentMergeFact) { fact.RunKey = new("exp-xb-r2") })}, "its rows name more than one run key"},
		{"rows with an empty run key", each(func(fact *telemetry.ExperimentMergeFact) { fact.RunKey = new("") }, covered, merge),
			"a row names an empty run key"},
		{"two segments of two publications", []telemetry.ExperimentMergeFact{covered, merge, one(second, republished), one(secondMerge, republished)},
			"its rows name more than one publication or publication time"},
		{"a merge of another publication", []telemetry.ExperimentMergeFact{covered, merge, second, one(secondMerge, republished)},
			"its rows name more than one publication or publication time"},
		{"two segments of two publication times", []telemetry.ExperimentMergeFact{covered, merge, one(second, later), one(secondMerge, later)},
			"its rows name more than one publication or publication time"},
		{"a merge of another publication time", []telemetry.ExperimentMergeFact{covered, merge, second, one(secondMerge, later)},
			"its rows name more than one publication or publication time"},
		{"rows with an empty publication", each(func(fact *telemetry.ExperimentMergeFact) { fact.Version = "" }, covered, merge),
			"a row names an empty publication"},
		{"two coverage rows of one segment", []telemetry.ExperimentMergeFact{covered, covered, merge}, "it gives one segment more than one coverage row"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			delivered, source := experimentMergesOfOne(experimentTestProject, experimentTestID, tc.facts, from, to)
			want := "the merge facts' answer for exp-xb over 2026-12-26T00:00:00Z to 2026-12-27T00:00:00Z does not agree with itself, " +
				"so it adds no merge and no coverage: " + tc.cause
			if delivered.Merges != nil || delivered.Proofs != nil || delivered.ProofChanges != nil || delivered.Unknown != nil ||
				len(delivered.Pulls)+len(delivered.Days)+len(delivered.Commits) != 0 || delivered.Repositories == nil ||
				len(delivered.Repositories) != 0 || core.Deref(delivered.Reason) != want || source.Version != nil || source.PublishedAt != nil ||
				core.Deref(source.Reason) != want {
				t.Errorf("delivered = %s, source %s;\nwant no merge, no repository, every count null, no version and no published_at "+
					"beside the reason %q", experimentDeliveredJSON(t, delivered), experimentJSON(t, source), want)
			}
		})
	}

	delivered, source := experimentMergesOfOne(experimentTestProject, experimentTestID,
		[]telemetry.ExperimentMergeFact{covered, merge, second, secondMerge}, from, to)
	if delivered.Merges == nil || *delivered.Merges != 2 || source.Reason != nil || core.Deref(source.Version) != "v-1" ||
		source.PublishedAt == nil || !source.PublishedAt.Equal(experimentFactsAt) {
		t.Errorf("control: two covered segments of one publication = %s, source %s; want 2 merges and the publication v-1 at %v",
			experimentDeliveredJSON(t, delivered), experimentJSON(t, source), experimentFactsAt)
	}
	delivered, source = experimentMergesOfOne(experimentTestProject, experimentTestID,
		each(func(fact *telemetry.ExperimentMergeFact) { fact.RunKey = nil }, covered, merge), from, to)
	if delivered.Merges != nil || !strings.Contains(core.Deref(delivered.Reason), "launch") || core.Deref(source.Version) != "v-1" ||
		source.PublishedAt == nil || !source.PublishedAt.Equal(experimentFactsAt) || core.Deref(source.Reason) != core.Deref(delivered.Reason) {
		t.Errorf("control: rows of one publication that name no launch = %s, source %s; want the merges unknown beside a reason "+
			"naming the launch, and the publication v-1 at %v", experimentDeliveredJSON(t, delivered), experimentJSON(t, source), experimentFactsAt)
	}
}

// The merges of a covered window each have their kind; their counts and each day's are known
// only when no merge is unknown and no commit whose pull request is not resolved may touch a proof
// declaration; the reason counts each gap. A merge outside the window is not listed. A merge whose
// rows name two pull requests has no number. A merge lists changed paths that hold a proof
// declaration or that the facts did not count whole. A direct push that touches a proof
// declaration is listed beside the merges with its kind and counts in nothing. A direct push
// that touches no Lean or Rocq file is not listed.
func TestTheMergesOfACoveredWindowCountEachKindAndEachGap(t *testing.T) {
	t.Parallel()
	from, to := experimentDay, experimentDay.Add(24*time.Hour)
	proof := "Linux/A/Proof.lean"
	falls := experimentDeclaredFile(proof, "theorem", "Linux.A.cmp_spec", 1, 0)
	stays := experimentDeclaredFile(proof, "theorem", "Linux.A.cmp_spec", 1, 1)
	definition := experimentDeclaredFile("Linux/A/Spec.lean", "def", "Linux.A.cmp", 1, 0)
	covered := experimentCoverageFact(from, to, api.ExperimentCoverageCompleteForTest, "")
	later := from.Add(30 * time.Hour)
	day2 := from.Add(-2 * time.Hour)
	base := []telemetry.ExperimentMergeFact{
		covered,
		experimentMergeFact("m1", 901, from.Add(10*time.Hour), api.ExperimentDeclarationsCompleteForTest, falls, definition),
		experimentMergeFact("m2", 902, from.Add(12*time.Hour), api.ExperimentDeclarationsCompleteForTest, stays),
		experimentMergeFact("m3", 903, from.Add(13*time.Hour), api.ExperimentNoLeanOrRocqFileForTest),
		experimentMergeFact("m0", 900, day2, api.ExperimentDeclarationsCompleteForTest, falls),
		experimentCommitFact("d1", api.ExperimentDirectPushForTest, new(from.Add(15*time.Hour)), api.ExperimentDeclarationsCompleteForTest, stays),
		experimentCommitFact("d2", api.ExperimentDirectPushForTest, new(from.Add(16*time.Hour)), api.ExperimentNoLeanOrRocqFileForTest),
		experimentCommitFact("d3", api.ExperimentDirectPushForTest, new(later), api.ExperimentDeclarationsCompleteForTest, falls),
	}
	delivered, source := experimentMergesOfOne(experimentTestProject, experimentTestID, base, from, to)
	if want := `{"repositories":["` + experimentTestRepo + `"],"merges":3,"proofs":1,"proof_changes":1,"unknown":0,"reason":null,` +
		`"days":[{"day":"2026-12-26T00:00:00Z","merges":3,"proofs":1,"proof_changes":1}],` +
		`"pulls":[{"repo":"` + experimentTestRepo + `","number":901,"sha":"m1","merged_at":"2026-12-26T10:00:00Z","kind":"proof","changed_paths":[{"path":"Linux/A/Proof.lean","reason":null}]},` +
		`{"repo":"` + experimentTestRepo + `","number":902,"sha":"m2","merged_at":"2026-12-26T12:00:00Z","kind":"proof_change","changed_paths":[{"path":"Linux/A/Proof.lean","reason":null}]},` +
		`{"repo":"` + experimentTestRepo + `","number":903,"sha":"m3","merged_at":"2026-12-26T13:00:00Z","kind":"other","changed_paths":null}],` +
		`"commits":[{"repo":"` + experimentTestRepo + `","sha":"d1","committed_at":"2026-12-26T15:00:00Z","kind":"proof_change","changed_paths":[{"path":"Linux/A/Proof.lean","reason":null}]}]}`; experimentDeliveredJSON(t, delivered) != want || core.Deref(source.Version) != "v-1" || source.Reason != nil {
		t.Errorf("a covered window = %s, source %s;\nwant %s, version v-1 and no reason",
			experimentDeliveredJSON(t, delivered), experimentJSON(t, source), want)
	}

	twoPulls := experimentMergeFact("m5", 904, from.Add(14*time.Hour), api.ExperimentDeclarationsCompleteForTest, falls)
	twoPullsAgain := experimentMergeFact("m5", 905, from.Add(14*time.Hour), api.ExperimentDeclarationsCompleteForTest, falls)
	noPull := experimentMergeFact("m8", 0, from.Add(19*time.Hour), api.ExperimentDeclarationsCompleteForTest, falls)
	noCount := experimentDeclaredFile(proof, "theorem", "Linux.A.cmp_spec", 1, 0)
	noCount.After, noCount.Declarations = nil, noCount.Declarations[:1]
	uncounted := experimentMergeFact("m9", 907, from.Add(20*time.Hour), api.ExperimentDeclarationsCompleteForTest, noCount)
	notWhole := telemetry.ExperimentMergeFile{
		OldPath: new("Linux/B/Proof.lean"), NewPath: new("Linux/B/Proof.lean"), Status: "modified", Before: new(uint32(0)), After: new(uint32(0)),
		HasDeclarations: true, Declarations: []telemetry.ExperimentMergeDeclaration{},
	}
	unread := experimentMergeFact("m10", 908, from.Add(21*time.Hour), api.ExperimentDeclarationsCompleteForTest, falls, notWhole)
	unknowns := append(slices.Clone(base), twoPulls, twoPullsAgain, noPull, uncounted, unread)
	delivered, source = experimentMergesOfOne(experimentTestProject, experimentTestID, unknowns, from, to)
	kinds := map[string]string{}
	numbers := map[string]*int{}
	paths := map[string][]api.ExperimentChangedPathReadForTest{}
	for _, pull := range delivered.Pulls {
		kinds[pull.SHA], numbers[pull.SHA], paths[pull.SHA] = pull.Kind, pull.Number, pull.ChangedPaths
	}
	unreadPaths := []api.ExperimentChangedPathReadForTest{{Path: proof}, {Path: "Linux/B/Proof.lean", Reason: new("the merge facts give no reason for this file")}}
	if kinds["m5"] != "unknown" || numbers["m5"] != nil || kinds["m8"] != "unknown" ||
		numbers["m8"] != nil || kinds["m9"] != "unknown" || kinds["m10"] != "unknown" ||
		experimentJSON(t, paths["m10"]) != experimentJSON(t, unreadPaths) {
		t.Errorf("pulls = %s; want m5 and m8 unknown with no number, m9 unknown, "+
			"and m10 unknown with the paths of its theorem's file and of the file the facts did not count whole",
			experimentDeliveredJSON(t, delivered))
	}
	if delivered.Merges == nil || *delivered.Merges != 7 || delivered.Unknown == nil || *delivered.Unknown != 4 ||
		delivered.Proofs != nil || delivered.ProofChanges != nil || source.Reason != nil || delivered.Reason == nil ||
		*delivered.Reason != "the facts give 2 merges no single pull request and merge time; "+
			"a Lean or Rocq file in 2 merges has no certain count" || len(delivered.Days) != 1 || delivered.Days[0].Merges != 7 || delivered.Days[0].Proofs != nil {
		t.Errorf("delivered = %s; want 7 merges, 4 unknown, proofs and proof changes null on the window and its day, "+
			"beside the reason counting 2 attribution gaps and 2 count gaps, and no source reason", experimentDeliveredJSON(t, delivered))
	}

	unresolved := append(slices.Clone(base),
		experimentCommitFact("u1", "none", new(from.Add(18*time.Hour)), api.ExperimentDeclarationsCompleteForTest, falls),
		experimentCommitFact("u2", "unresolved", new(from.Add(19*time.Hour)), api.ExperimentNoLeanOrRocqFileForTest))
	delivered, _ = experimentMergesOfOne(experimentTestProject, experimentTestID, unresolved, from, to)
	if delivered.Merges == nil || *delivered.Merges != 3 || delivered.Unknown == nil || *delivered.Unknown != 0 || delivered.Proofs != nil ||
		delivered.ProofChanges != nil || delivered.Days[0].Proofs != nil || len(delivered.Commits) != 1 || delivered.Reason == nil ||
		*delivered.Reason != "1 commit may touch a proof declaration and has no resolved pull request" {
		t.Errorf("delivered = %s; want the 3 merges, proofs null on the window and its day, only d1 listed, "+
			"beside the reason of the 1 unresolved commit u1 touching a proof declaration", experimentDeliveredJSON(t, delivered))
	}
	quiet := append(slices.Clone(base),
		experimentCommitFact("u2", "unresolved", new(from.Add(19*time.Hour)), api.ExperimentNoLeanOrRocqFileForTest))
	delivered, _ = experimentMergesOfOne(experimentTestProject, experimentTestID, quiet, from, to)
	if delivered.Proofs == nil || *delivered.Proofs != 1 || delivered.Reason != nil {
		t.Errorf("delivered = %s; want 1 proof and no reason: an unresolved commit of no Lean or Rocq file has no effect on proofs",
			experimentDeliveredJSON(t, delivered))
	}
}

func TestExperimentRevisionAttributionUsesEveryEvidenceRow(t *testing.T) {
	t.Parallel()
	from, to := experimentDay, experimentDay.Add(24*time.Hour)
	at := from.Add(time.Hour)
	covered := experimentCoverageFact(from, to, "complete", "")
	falls := experimentDeclaredFile("Sample/Read.lean", "theorem", "Sample.read", 1, 0)
	fallsElsewhere := experimentDeclaredFile("Sample/Write.lean", "theorem", "Sample.write", 1, 0)
	unread := experimentDeclaredFile("Sample/Unread.v", "Theorem", "Sample.unread", 1, 0)
	unread.Complete, unread.Reason = false, "comparison_too_large"
	noReason := unread
	noReason.Reason = ""
	merge := experimentMergeFact("merge-a", 31, at, "declarations_complete", falls)
	pushed := experimentCommitFact("push-a", "direct", new(at), "declarations_complete", falls)
	second := func(fact telemetry.ExperimentMergeFact) telemetry.ExperimentMergeFact {
		fact.Measure = new("review-rate")
		return fact
	}
	renamed := func(fact telemetry.ExperimentMergeFact) telemetry.ExperimentMergeFact {
		fact.Repo = "example/archive"
		return fact
	}
	distinct := func(fact telemetry.ExperimentMergeFact) telemetry.ExperimentMergeFact {
		fact.RepositoryID = new(uint64(8309))
		return fact
	}
	checkOrdersWithReason := func(t *testing.T, facts []telemetry.ExperimentMergeFact, reason string, check func(*testing.T, api.ExperimentDeliveredReadForTest)) {
		t.Helper()
		run := func(t *testing.T, rows []telemetry.ExperimentMergeFact) {
			t.Helper()
			delivered, source := experimentMergesOfOne(experimentTestProject, experimentTestID, rows, from, to)
			if core.Deref(source.Reason) != reason || (source.Reason == nil) != (reason == "") ||
				core.Deref(source.Version) != "v-1" || source.PublishedAt == nil || !source.PublishedAt.Equal(experimentFactsAt) {
				t.Errorf("source = %s, want publication v-1 at %s with reason %q", experimentJSON(t, source), experimentFactsAt, reason)
			}
			check(t, delivered)
		}
		t.Run("as listed", func(t *testing.T) { run(t, facts) })
		t.Run("reversed", func(t *testing.T) {
			reverse := slices.Clone(facts)
			slices.Reverse(reverse)
			run(t, reverse)
		})
	}
	checkOrders := func(t *testing.T, facts []telemetry.ExperimentMergeFact, check func(*testing.T, api.ExperimentDeliveredReadForTest)) {
		t.Helper()
		checkOrdersWithReason(t, facts, "", check)
	}
	row := func(evidence string, files ...telemetry.ExperimentMergeFile) telemetry.ExperimentMergeFact {
		return experimentMergeFact("merge-a", 31, at, evidence, files...)
	}
	registered := func(fact telemetry.ExperimentMergeFact) telemetry.ExperimentMergeFact {
		fact.RegistrationVersion = new("4")
		return fact
	}
	elsewhere := row("declarations_complete", fallsElsewhere)
	repeated := row("declarations_complete", experimentDeclaredFile("Sample/Read.lean", "theorem", "Sample.read", 1, 0))
	differentDeclaration := experimentDeclaredFile("Sample/Read.lean", "theorem", "Sample.read_alternate", 1, 0)
	reversedDeclarations := falls
	reversedDeclarations.Declarations = slices.Clone(falls.Declarations)
	slices.Reverse(reversedDeclarations.Declarations)
	emptyDeclarations := unread
	emptyDeclarations.Declarations = []telemetry.ExperimentMergeDeclaration{}
	missingDeclarations := emptyDeclarations
	missingDeclarations.HasDeclarations, missingDeclarations.Declarations = false, nil
	partial := row("declarations_complete", falls, unread)
	otherReason := unread
	otherReason.Reason = "rocq_not_read"
	partialRead := falls
	partialRead.Complete, partialRead.Reason = false, "comparison_unavailable"
	unreadElsewhere := noReason
	unreadElsewhere.OldPath, unreadElsewhere.NewPath = new("Sample/write.v"), new("Sample/write.v")
	staysElsewhere := experimentDeclaredFile("Sample/Write.lean", "theorem", "Sample.write", 1, 1)
	definition := experimentDeclaredFile("Sample/Read.lean", "def", "Sample.read", 1, 0)

	const (
		fitGap     = "the file status, paths, or declaration counts of 1 merge do not agree"
		countGap   = "a Lean or Rocq file in 1 merge has no certain count"
		readPath   = `[{"path":"Sample/Read.lean","reason":null}]`
		writePath  = `[{"path":"Sample/Write.lean","reason":null}]`
		readWrite  = `[{"path":"Sample/Read.lean","reason":null},{"path":"Sample/Write.lean","reason":null}]`
		readUnread = `[{"path":"Sample/Read.lean","reason":null},{"path":"Sample/Unread.v","reason":"comparison_too_large"}]`
	)
	for _, tc := range []struct {
		name          string
		pulls         []telemetry.ExperimentMergeFact
		extraCoverage []telemetry.ExperimentMergeFact
		kind          string
		paths         string
		reason        string
	}{
		{
			name: "different complete files in one segment", pulls: []telemetry.ExperimentMergeFact{merge, elsewhere},
			kind: "unknown", paths: `null`, reason: fitGap,
		},
		{
			name: "different complete files with only measure changed", pulls: []telemetry.ExperimentMergeFact{merge, second(elsewhere)},
			extraCoverage: []telemetry.ExperimentMergeFact{second(covered)}, kind: "unknown", paths: `null`, reason: fitGap,
		},
		{
			name:  "different evidence with the same unread files",
			pulls: []telemetry.ExperimentMergeFact{partial, row("declarations_incomplete", falls, unread)},
			kind:  "unknown", paths: `null`, reason: fitGap,
		},
		{
			name:  "different declaration name in the same file",
			pulls: []telemetry.ExperimentMergeFact{merge, row("declarations_complete", differentDeclaration)},
			kind:  "unknown", paths: `null`, reason: fitGap,
		},
		{
			name:  "different declaration order in the same file",
			pulls: []telemetry.ExperimentMergeFact{merge, row("declarations_complete", reversedDeclarations)},
			kind:  "unknown", paths: `null`, reason: fitGap,
		},
		{
			name: "missing and empty declarations in the same file",
			pulls: []telemetry.ExperimentMergeFact{
				row("declarations_complete", falls, missingDeclarations), row("declarations_complete", falls, emptyDeclarations),
			},
			kind: "unknown", paths: `null`, reason: fitGap,
		},
		{
			name: "the other complete file alone", pulls: []telemetry.ExperimentMergeFact{elsewhere},
			kind: "proof", paths: writePath,
		},
		{
			name: "identical rows with separately allocated files and declarations", pulls: []telemetry.ExperimentMergeFact{merge, repeated},
			kind: "proof", paths: readPath,
		},
		{
			name: "file order alone",
			pulls: []telemetry.ExperimentMergeFact{
				row("declarations_complete", fallsElsewhere, falls), row("declarations_complete", falls, fallsElsewhere),
			},
			kind: "proof", paths: readWrite,
		},
		{
			name: "file reason alone",
			pulls: []telemetry.ExperimentMergeFact{
				row("declarations_complete", falls, otherReason), row("declarations_complete", falls, noReason), partial,
			},
			kind: "unknown", paths: readUnread, reason: countGap,
		},
		{
			name: "distinct registration with the same kind", pulls: []telemetry.ExperimentMergeFact{merge, registered(elsewhere)},
			extraCoverage: []telemetry.ExperimentMergeFact{registered(covered)}, kind: "proof", paths: readWrite,
		},
		{
			name:          "distinct registration with a different kind",
			pulls:         []telemetry.ExperimentMergeFact{merge, registered(row("declarations_complete", staysElsewhere))},
			extraCoverage: []telemetry.ExperimentMergeFact{registered(covered)}, kind: "unknown", paths: readWrite, reason: fitGap,
		},
		{
			name: "a complete definition resolves another segment's unread path",
			pulls: []telemetry.ExperimentMergeFact{
				row("declarations_complete", fallsElsewhere, partialRead),
				registered(row("declarations_complete", fallsElsewhere, definition)),
			},
			extraCoverage: []telemetry.ExperimentMergeFact{registered(covered)}, kind: "unknown", paths: readWrite, reason: fitGap,
		},
		{
			name: "conflict drops only its own segment's paths", pulls: []telemetry.ExperimentMergeFact{merge, elsewhere, registered(merge)},
			extraCoverage: []telemetry.ExperimentMergeFact{registered(covered)}, kind: "unknown", paths: readPath, reason: fitGap,
		},
		{
			name: "path reasons across distinct registrations",
			pulls: []telemetry.ExperimentMergeFact{
				row("declarations_complete", falls, otherReason),
				registered(row("declarations_complete", unreadElsewhere, partialRead, unread)),
			},
			extraCoverage: []telemetry.ExperimentMergeFact{registered(covered)}, kind: "unknown", reason: countGap,
			paths: `[{"path":"Sample/Read.lean","reason":null},{"path":"Sample/Unread.v","reason":"comparison_too_large"},` +
				`{"path":"Sample/write.v","reason":"the merge facts give no reason for this file"}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := append([]telemetry.ExperimentMergeFact{covered}, tc.extraCoverage...)
			for _, pull := range tc.pulls {
				push := pushed
				push.Measure, push.RegistrationVersion = pull.Measure, pull.RegistrationVersion
				push.Evidence, push.Files = pull.Evidence, pull.Files
				facts = append(facts, pull, push)
			}
			checkOrders(t, facts, func(t *testing.T, got api.ExperimentDeliveredReadForTest) {
				if got.Merges == nil || *got.Merges != 1 || len(got.Days) != 1 || got.Days[0].Merges != 1 ||
					len(got.Pulls) != 1 || len(got.Commits) != 1 {
					t.Fatalf("delivered = %s, want one merge and one direct push", experimentDeliveredJSON(t, got))
				}
				proofs, changes, unknown := "1", "0", "0"
				if tc.kind == "unknown" {
					proofs, changes, unknown = "null", "null", "1"
				}
				if experimentJSON(t, got.Proofs) != proofs || experimentJSON(t, got.ProofChanges) != changes ||
					experimentJSON(t, got.Unknown) != unknown || experimentJSON(t, got.Days[0].Proofs) != proofs ||
					experimentJSON(t, got.Days[0].ProofChanges) != changes || core.Deref(got.Reason) != tc.reason ||
					(got.Reason == nil) != (tc.reason == "") {
					t.Errorf("delivered = %s, want proofs=%s, proof_changes=%s, unknown=%s and reason %q",
						experimentDeliveredJSON(t, got), proofs, changes, unknown, tc.reason)
				}
				pull, push := got.Pulls[0], got.Commits[0]
				if paths := experimentJSON(t, pull.ChangedPaths); pull.Kind != tc.kind || paths != tc.paths {
					t.Errorf("pull kind=%q, changed_paths=%s, want kind=%q, changed_paths=%s", pull.Kind, paths, tc.kind, tc.paths)
				}
				if paths := experimentJSON(t, push.ChangedPaths); push.Kind != tc.kind || paths != tc.paths {
					t.Errorf("direct push kind=%q, changed_paths=%s, want kind=%q, changed_paths=%s", push.Kind, paths, tc.kind, tc.paths)
				}
			})
		})
	}

	t.Run("disagreeing merge and direct push", func(t *testing.T) {
		t.Parallel()
		partialMerge := second(experimentMergeFact("merge-a", 31, at, "declarations_incomplete", noReason, falls))
		moreMerge := second(experimentMergeFact("merge-a", 31, at, "declarations_incomplete", unread, falls))
		partialPush := second(experimentCommitFact("push-b", "direct", new(at), "declarations_complete", unread))
		otherPush := experimentCommitFact("push-b", "direct", new(at), "no_lean_or_rocq_file")
		checkOrders(t, []telemetry.ExperimentMergeFact{
			covered, merge, otherPush, second(covered), partialMerge, moreMerge, partialPush,
		}, func(t *testing.T, got api.ExperimentDeliveredReadForTest) {
			if got.Merges == nil || *got.Merges != 1 || got.Unknown == nil || *got.Unknown != 1 ||
				got.Proofs != nil || got.ProofChanges != nil || len(got.Days) != 1 || got.Days[0].Merges != 1 ||
				got.Days[0].Proofs != nil || got.Days[0].ProofChanges != nil ||
				core.Deref(got.Reason) != "the file status, paths, or declaration counts of 1 merge do not agree" {
				t.Errorf("delivered = %s, want one unknown merge with a fit gap and unknown proof counts", experimentDeliveredJSON(t, got))
			}
			if pulls := experimentJSON(t, got.Pulls); len(got.Pulls) != 1 ||
				!strings.Contains(pulls, `"kind":"unknown","changed_paths":null`) {
				t.Errorf("pulls = %s, want one unknown merge with null changed_paths", pulls)
			}
			if commits := experimentJSON(t, got.Commits); len(got.Commits) != 1 ||
				!strings.Contains(commits, `"kind":"unknown","changed_paths":null`) {
				t.Errorf("commits = %s, want one unknown direct push with null changed_paths", commits)
			}
		})
	})
	t.Run("disagreeing unresolved commit", func(t *testing.T) {
		t.Parallel()
		other := experimentCommitFact("push-a", "unresolved", new(at), "no_lean_or_rocq_file")
		checkOrders(t, []telemetry.ExperimentMergeFact{covered, merge, other, second(covered), second(pushed)}, func(t *testing.T, got api.ExperimentDeliveredReadForTest) {
			if got.Merges == nil || *got.Merges != 1 || got.Unknown == nil || *got.Unknown != 0 ||
				got.Proofs != nil || got.ProofChanges != nil || len(got.Days) != 1 || got.Days[0].Proofs != nil ||
				got.Days[0].ProofChanges != nil || len(got.Commits) != 0 ||
				core.Deref(got.Reason) != "1 commit may touch a proof declaration and has no resolved pull request" {
				t.Errorf("delivered = %s, want one known merge, no direct pushes and unknown proof totals", experimentDeliveredJSON(t, got))
			}
		})
	})
	t.Run("other commits with conflicting evidence", func(t *testing.T) {
		t.Parallel()
		noLean := experimentCommitFact("push-other", "direct", new(at), "no_lean_or_rocq_file")
		onlyDefinition := experimentCommitFact("push-other", "direct", new(at), "declarations_complete", definition)
		checkOrders(t, []telemetry.ExperimentMergeFact{covered, merge, noLean, onlyDefinition}, func(t *testing.T, got api.ExperimentDeliveredReadForTest) {
			if len(got.Commits) != 1 || got.Commits[0].Kind != "unknown" || experimentJSON(t, got.Commits[0].ChangedPaths) != "null" ||
				experimentJSON(t, got.Proofs) != "1" || got.Reason != nil {
				t.Errorf("delivered = %s, want the conflicting direct push with unknown kind and no changed paths beside one known proof",
					experimentDeliveredJSON(t, got))
			}
		})
		noLean.PRState, onlyDefinition.PRState = new("unresolved"), new("unresolved")
		t.Run("unresolved", func(t *testing.T) {
			checkOrders(t, []telemetry.ExperimentMergeFact{covered, merge, noLean, onlyDefinition}, func(t *testing.T, got api.ExperimentDeliveredReadForTest) {
				if len(got.Commits) != 0 || got.Proofs != nil || got.ProofChanges != nil || len(got.Days) != 1 ||
					got.Days[0].Proofs != nil || got.Days[0].ProofChanges != nil ||
					core.Deref(got.Reason) != "1 commit may touch a proof declaration and has no resolved pull request" {
					t.Errorf("delivered = %s, want unknown proof totals for an unresolved conflicting commit", experimentDeliveredJSON(t, got))
				}
			})
		})
	})
	t.Run("repository rename keeps one revision", func(t *testing.T) {
		t.Parallel()
		otherMerge, otherPush := renamed(merge), renamed(pushed)
		otherMerge.Files, otherPush.Files = []telemetry.ExperimentMergeFile{fallsElsewhere}, []telemetry.ExperimentMergeFile{fallsElsewhere}
		checkOrders(t, []telemetry.ExperimentMergeFact{covered, merge, pushed, renamed(covered), otherMerge, otherPush}, func(t *testing.T, got api.ExperimentDeliveredReadForTest) {
			if got.Merges == nil || *got.Merges != 1 || got.Proofs == nil || *got.Proofs != 1 || got.Reason != nil ||
				len(got.Pulls) != 1 || len(got.Commits) != 1 {
				t.Fatalf("delivered = %s, want one merge, one proof and one direct push", experimentDeliveredJSON(t, got))
			}
			const wantPaths = `[{"path":"Sample/Read.lean","reason":null},{"path":"Sample/Write.lean","reason":null}]`
			pull, commit := got.Pulls[0], got.Commits[0]
			if pull.Repo != "example/archive" || pull.Number == nil || *pull.Number != 31 || commit.Repo != "example/archive" ||
				pull.Kind != "proof" || commit.Kind != "proof" ||
				experimentJSON(t, pull.ChangedPaths) != wantPaths || experimentJSON(t, commit.ChangedPaths) != wantPaths {
				t.Errorf("delivered = %s, want both kinds proof, both repository labels example/archive, pull number 31 and both read paths", experimentDeliveredJSON(t, got))
			}
		})
	})
	t.Run("one pull request names distinct merge revisions", func(t *testing.T) {
		t.Parallel()
		otherMerge := experimentMergeFact("merge-b", 31, at.Add(time.Hour), "declarations_complete", falls)
		otherPull := experimentMergeFact("merge-a", 32, at, "declarations_complete", falls)
		for _, tc := range []struct {
			name         string
			facts        []telemetry.ExperimentMergeFact
			repositories string
			pull         string
		}{
			{"same repository name", []telemetry.ExperimentMergeFact{covered, merge, otherMerge, pushed}, `["example/exp-xb"]`, "example/exp-xb#31"},
			{"renamed repository", []telemetry.ExperimentMergeFact{covered, merge, renamed(covered), renamed(otherMerge)},
				`["example/archive","example/exp-xb"]`, "example/archive#31"},
			{"one revision also names another pull request", []telemetry.ExperimentMergeFact{covered, merge, otherPull, otherMerge},
				`["example/exp-xb"]`, "example/exp-xb#31"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				reason := "1 pull request has more than one merge commit in the merge facts (" + tc.pull + "), so when it merged is not known and the merges of the window cannot be counted"
				checkOrdersWithReason(t, tc.facts, reason, func(t *testing.T, got api.ExperimentDeliveredReadForTest) {
					want := `{"repositories":` + tc.repositories + `,"merges":null,"proofs":null,"proof_changes":null,"unknown":null,` +
						`"reason":"` + reason + `",` +
						`"days":[],"pulls":[],"commits":[]}`
					if wire := experimentDeliveredJSON(t, got); wire != want {
						t.Errorf("delivered = %s;\nwant %s", wire, want)
					}
				})
			})
		}
	})
	t.Run("neither revision falls in the requested window", func(t *testing.T) {
		t.Parallel()
		before := experimentMergeFact("merge-before", 40, from.Add(-time.Millisecond), "declarations_complete", falls)
		atEnd := experimentMergeFact("merge-at-end", 40, to, "declarations_complete", falls)
		checkOrders(t, []telemetry.ExperimentMergeFact{covered, before, merge, atEnd}, func(t *testing.T, got api.ExperimentDeliveredReadForTest) {
			if got.Merges == nil || *got.Merges != 1 || got.Proofs == nil || *got.Proofs != 1 || got.Reason != nil ||
				len(got.Pulls) != 1 || got.Pulls[0].SHA != "merge-a" {
				t.Errorf("delivered = %s, want the one in-window merge and proof, with no reason", experimentDeliveredJSON(t, got))
			}
		})
	})
	t.Run("same name and SHA in distinct repositories", func(t *testing.T) {
		t.Parallel()
		otherMerge := distinct(experimentMergeFact("merge-a", 31, at, "no_lean_or_rocq_file"))
		otherPush := distinct(experimentCommitFact("push-a", "direct", new(at), "declarations_complete", fallsElsewhere))
		checkOrders(t, []telemetry.ExperimentMergeFact{covered, merge, pushed, distinct(covered), otherMerge, otherPush}, func(t *testing.T, got api.ExperimentDeliveredReadForTest) {
			if got.Merges == nil || *got.Merges != 2 || got.Proofs == nil || *got.Proofs != 1 || got.Reason != nil ||
				len(got.Pulls) != 2 || len(got.Commits) != 2 {
				t.Fatalf("delivered = %s, want two distinct merges and direct pushes, with one delivered proof", experimentDeliveredJSON(t, got))
			}
			if got.Pulls[0].Kind != "proof" || got.Pulls[1].Kind != "other" ||
				len(got.Commits[0].ChangedPaths) != 1 || got.Commits[0].ChangedPaths[0].Path != "Sample/Read.lean" ||
				len(got.Commits[1].ChangedPaths) != 1 || got.Commits[1].ChangedPaths[0].Path != "Sample/Write.lean" {
				t.Errorf("delivered = %s, want repository IDs to break ties reproducibly", experimentDeliveredJSON(t, got))
			}
		})
	})
}

// TestEachChangedPathHasItsReasonWhenTheRuleDidNotReadItsFile lists the changed paths of a merge and
// of a direct push from files in the forms the store writes. A file the facts counted whole, which
// the proof rule reads, has a null reason. A file they did not count whole has their reason for it,
// the eighth member, or, as a tuple of six or seven members that gives none, the merge facts give
// no reason for this file. A file of no proof declaration that the facts counted whole is not
// listed. The reason sets no kind: both are unknown, by the files the facts did not count whole.
func TestEachChangedPathHasItsReasonWhenTheRuleDidNotReadItsFile(t *testing.T) {
	t.Parallel()
	var files []telemetry.ExperimentMergeFile
	text := `[["Linux/A/Proof.lean", "Linux/A/Proof.lean", "modified", 1, 0, 1, ` +
		`[["before", "theorem", "Linux.A.cmp_spec", 1], ["after", "theorem", "Linux.A.cmp_spec", 0]], ""], ` +
		`["Kernel/B.v", "Kernel/B.v", "modified", null, null, 0, [], "rocq_not_read"], ` +
		`["Linux/C/Proof.lean", "Linux/C/Proof.lean", "modified", null, null, 0, []], ` +
		`["Linux/D/Proof.lean", "Linux/D/Proof.lean", "modified", null, null, 0], ` +
		`["Linux/A/Spec.lean", "Linux/A/Spec.lean", "modified", 0, 0, 1, [["before", "def", "Linux.A.cmp", 0]], ""]]`
	if err := json.Unmarshal([]byte(text), &files); err != nil {
		t.Fatalf("read the files: %v", err)
	}
	from, to := experimentDay, experimentDay.Add(24*time.Hour)
	facts := []telemetry.ExperimentMergeFact{
		experimentCoverageFact(from, to, api.ExperimentCoverageCompleteForTest, ""),
		experimentMergeFact("m1", 901, from.Add(time.Hour), api.ExperimentDeclarationsCompleteForTest, files...),
		experimentCommitFact("d1", api.ExperimentDirectPushForTest, new(from.Add(2*time.Hour)), api.ExperimentDeclarationsCompleteForTest, files...),
	}
	delivered, _ := experimentMergesOfOne(experimentTestProject, experimentTestID, facts, from, to)
	want := `[{"path":"Kernel/B.v","reason":"rocq_not_read"},{"path":"Linux/A/Proof.lean","reason":null},` +
		`{"path":"Linux/C/Proof.lean","reason":"the merge facts give no reason for this file"},` +
		`{"path":"Linux/D/Proof.lean","reason":"the merge facts give no reason for this file"}]`
	if len(delivered.Pulls) != 1 || len(delivered.Commits) != 1 {
		t.Fatalf("delivered = %s; want the merge m1 and the direct push d1", experimentDeliveredJSON(t, delivered))
	}
	if pull, commit := delivered.Pulls[0], delivered.Commits[0]; experimentJSON(t, pull.ChangedPaths) != want ||
		experimentJSON(t, commit.ChangedPaths) != want || pull.Kind != "unknown" || commit.Kind != "unknown" {
		t.Errorf("merge %s %s and push %s %s;\nwant both unknown with the changed paths %s",
			pull.Kind, experimentJSON(t, pull.ChangedPaths), commit.Kind, experimentJSON(t, commit.ChangedPaths), want)
	}
}

// experimentMergesOfOne reads facts as the one answer of the merge facts over the whole hours that
// cover [from, to).
func experimentMergesOfOne(project, id string, facts []telemetry.ExperimentMergeFact, from, to time.Time) (api.ExperimentDeliveredReadForTest, api.ExperimentSourceReadForTest) {
	since, until := api.ExperimentCoveringHoursForTest(from, to)
	return api.ExperimentMergesOfForTest(project, id, []api.ExperimentMergeAnswerForTest{*api.NewExperimentMergeAnswerForTest(api.ExperimentMergeAnswerFieldsForTest{Since: since, Until: until, Facts: facts})}, from, to)
}

// TestTheMergesOfAWindowAreReadInCoveringPiecesAndKeptByTheirTimes holds the merges of a window of
// seven days from 19:09Z, answered in its two covering pieces, 168 hours and 1 hour, of one
// publication. The merges at the window's start and 1 ms before its end are kept, from either
// piece; the merges 1 ms before the start and at the end are inside the pieces but outside the
// window, and are left out, as is a direct push a minute before the start, while one inside is
// listed. Each piece's coverage must reach the part of the window it holds: a coverage that starts
// at the window's start is enough, and so is a coverage of each piece over its own part alone, while
// one that starts a minute later, or a second piece's coverage that ends at the first piece's end, is
// not. A missing second piece, a second piece that does not agree with itself, and two pieces of two
// publications each leave the merges unknown; two publications give the newest one's version and
// the oldest one's run_at, beside a reason that names both times.
func TestTheMergesOfAWindowAreReadInCoveringPiecesAndKeptByTheirTimes(t *testing.T) {
	t.Parallel()
	from := experimentDay.Add(19*time.Hour + 9*time.Minute)
	to := from.Add(7 * 24 * time.Hour)
	pieces := api.ExperimentCoveringPiecesForTest(from, to)
	if len(pieces) != 2 {
		t.Fatalf("the window's covering pieces = %v, want two", pieces)
	}
	falls := experimentDeclaredFile("Linux/A/Proof.lean", "theorem", "Linux.A.cmp_spec", 1, 0)
	merge := func(sha string, pr uint64, at time.Time) telemetry.ExperimentMergeFact {
		return experimentMergeFact(sha, pr, at, api.ExperimentDeclarationsCompleteForTest, falls)
	}
	push := func(sha string, at time.Time) telemetry.ExperimentMergeFact {
		return experimentCommitFact(sha, api.ExperimentDirectPushForTest, new(at), api.ExperimentDeclarationsCompleteForTest, falls)
	}
	covered := experimentCoverageFact(from.Add(-24*time.Hour), to.Add(24*time.Hour), api.ExperimentCoverageCompleteForTest, "")
	first := func(coverage telemetry.ExperimentMergeFact) []telemetry.ExperimentMergeFact {
		return []telemetry.ExperimentMergeFact{coverage, merge("early", 1, from.Add(-time.Millisecond)), merge("start", 2, from),
			push("push-out", from.Add(-time.Minute)), push("push-in", from.Add(time.Hour))}
	}
	second := func(coverage telemetry.ExperimentMergeFact) []telemetry.ExperimentMergeFact {
		return []telemetry.ExperimentMergeFact{coverage, merge("last", 3, to.Add(-time.Millisecond)), merge("end", 4, to)}
	}
	answers := func(facts ...[]telemetry.ExperimentMergeFact) []api.ExperimentMergeAnswerForTest {
		var each []api.ExperimentMergeAnswerForTest
		for index, rows := range facts {
			each = append(each, *api.NewExperimentMergeAnswerForTest(api.ExperimentMergeAnswerFieldsForTest{Since: api.ExperimentPieceSinceForTest(&pieces[index]), Until: api.ExperimentPieceUntilForTest(&pieces[index]), Facts: rows}))
		}
		return each
	}
	kept := func(delivered api.ExperimentDeliveredReadForTest) string {
		var shas []string
		for _, pull := range delivered.Pulls {
			shas = append(shas, pull.SHA)
		}
		for _, commit := range delivered.Commits {
			shas = append(shas, "commit "+commit.SHA)
		}
		return strings.Join(shas, " ")
	}

	delivered, source := api.ExperimentMergesOfForTest(experimentTestProject, experimentTestID, answers(first(covered), second(covered)), from, to)
	if delivered.Merges == nil || *delivered.Merges != 2 || delivered.Proofs == nil || *delivered.Proofs != 2 || delivered.Reason != nil ||
		kept(delivered) != "start last commit push-in" || source.Reason != nil || core.Deref(source.Version) != "v-1" ||
		source.PublishedAt == nil || !source.PublishedAt.Equal(experimentFactsAt) {
		t.Errorf("two covered pieces: delivered = %s, source %s; want the merges start and last, the push inside, 2 proofs and v-1",
			experimentDeliveredJSON(t, delivered), experimentJSON(t, source))
	}
	fromStart := experimentCoverageFact(from, to.Add(24*time.Hour), api.ExperimentCoverageCompleteForTest, "")
	if delivered, _ := api.ExperimentMergesOfForTest(experimentTestProject, experimentTestID, answers(first(fromStart), second(fromStart)), from, to); delivered.Merges == nil ||
		*delivered.Merges != 2 {
		t.Errorf("a coverage that starts at the window's start: delivered = %s, want the 2 merges known", experimentDeliveredJSON(t, delivered))
	}
	ownFirst := experimentCoverageFact(from, api.ExperimentPieceUntilForTest(&pieces[0]), api.ExperimentCoverageCompleteForTest, "")
	ownSecond := experimentCoverageFact(api.ExperimentPieceSinceForTest(&pieces[1]), to, api.ExperimentCoverageCompleteForTest, "")
	if delivered, _ := api.ExperimentMergesOfForTest(experimentTestProject, experimentTestID, answers(first(ownFirst), second(ownSecond)), from, to); delivered.Merges == nil ||
		*delivered.Merges != 2 || delivered.Reason != nil {
		t.Errorf("a coverage of each piece over its own part of the window alone: delivered = %s, want the 2 merges known",
			experimentDeliveredJSON(t, delivered))
	}

	late := experimentCoverageFact(from.Add(time.Minute), to.Add(24*time.Hour), api.ExperimentCoverageCompleteForTest, "")
	short := experimentCoverageFact(from.Add(-24*time.Hour), api.ExperimentPieceUntilForTest(&pieces[0]), api.ExperimentCoverageCompleteForTest, "")
	disagreeing := second(covered)
	disagreeing[1].RunKey = new("exp-xb-r2")
	newer := second(covered)
	for index := range newer {
		newer[index].Version, newer[index].RunAt = "v-2", experimentFactsAt.Add(time.Hour)
	}
	conflict := "the answers of the merge facts of exp-xb over the window name conflicting publications or run keys: " +
		"v-1 (run key exp-xb-r1, published 2026-12-27T01:00:00Z), v-2 (run key exp-xb-r1, published 2026-12-27T02:00:00Z)"
	for _, tc := range []struct {
		what    string
		answers []api.ExperimentMergeAnswerForTest
		reason  string
	}{
		{"a coverage that starts a minute after the window's start", answers(first(late), second(late)), "Merge coverage for this repository and period is not verified."},
		{"a second piece whose coverage ends at the first piece's end", answers(first(covered), second(short)), "Merge coverage for this repository and period is not verified."},
		{"no second piece", answers(first(covered)),
			"the merge facts of exp-xb were not read for 2027-01-02T19:00:00Z to 2027-01-02T19:09:00Z, inside the window"},
		{"a second piece that does not agree with itself", answers(first(covered), disagreeing),
			"the merge facts' answer for exp-xb over 2027-01-02T19:00:00Z to 2027-01-02T20:00:00Z does not agree with itself"},
		{"two pieces of two publications", answers(first(covered), newer), conflict},
	} {
		delivered, source := api.ExperimentMergesOfForTest(experimentTestProject, experimentTestID, tc.answers, from, to)
		if delivered.Merges != nil || delivered.Proofs != nil || len(delivered.Pulls)+len(delivered.Commits)+len(delivered.Days) != 0 ||
			delivered.Reason == nil || !strings.Contains(*delivered.Reason, tc.reason) ||
			source.Reason == nil || !strings.Contains(*source.Reason, *delivered.Reason) {
			t.Errorf("%s: delivered = %s, source %s; want no merge beside a reason holding %q, which the source holds too",
				tc.what, experimentDeliveredJSON(t, delivered), experimentJSON(t, source), tc.reason)
		}
	}

	_, mixed := api.ExperimentMergesOfForTest(experimentTestProject, experimentTestID, answers(first(covered), newer), from, to)
	if want := conflict + "; the answers over the window name 2 publications of the merge facts, published from 2026-12-27T01:00:00Z " +
		"to 2026-12-27T02:00:00Z: the time shown is the oldest one's, and the version is the newest one"; core.Deref(mixed.Version) != "v-2" ||
		mixed.PublishedAt == nil || !mixed.PublishedAt.Equal(experimentFactsAt) || core.Deref(mixed.Reason) != want {
		t.Errorf("two publications: source = %s; want version v-2, published_at %s and the reason %q",
			experimentJSON(t, mixed), experimentFactsAt.Format(time.RFC3339), want)
	}
}
