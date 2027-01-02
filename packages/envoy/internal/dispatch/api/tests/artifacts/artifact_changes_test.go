//go:build testhooks

package artifacts_test

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	documentswire "github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func runAfterSection(heading string, occurrence int, change string) apitest.ServedSection {
	return apitest.ServedSection{
		Heading: "", Occurrence: 0, Change: change,
		Place: "after_section", AfterHeading: &heading, AfterOccurrence: &occurrence,
	}
}

func readChanges(t *testing.T, handler http.Handler, artifactID string, from, to int) apitest.ServedChanges {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, apitest.ChangesPath(artifactID, from, to), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("changes from %d to %d: status=%d body=%s", from, to, response.Code, response.Body.String())
	}
	t.Logf("GET %s answered %s", apitest.ChangesPath(artifactID, from, to), response.Body.String())
	return apitest.DecodeBody[apitest.ServedChanges](t, response)
}

func uploadDocumentVersions(t *testing.T, handler http.Handler, name string, texts ...string) string {
	t.Helper()
	return apitest.UploadVersionsTo(t, handler, apitest.CreateArtifactIssue(t, handler).Key, name, texts...)
}

// A change to the text above the first `##` section, and to nothing else, is named: that run of
// the text outside every `##` section is named under the heading "" and occurrence 0, at its
// place before the first section, and the `##` section after it, left as it was, is not named.
func TestAChangeBeforeTheFirstSectionNamesTheRunBeforeTheFirstSection(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	artifactID := uploadDocumentVersions(t, handler, "plan.md",
		"# Plan\n\nThe plan ships in May.\n\n## Goal\n\nShip the service behind a flag.\n",
		"# Plan\n\nThe plan ships in June.\n\n## Goal\n\nShip the service behind a flag.\n")

	apitest.RequireChanges(t, readChanges(t, handler, artifactID, 1, 2),
		[]apitest.ServedSection{apitest.RunBeforeTheFirstSection("changed")}, []apitest.ServedBlockRef{})
}

// A requirement only the later version holds is added, and one only the earlier holds is
// removed; a requirement left as it was is not named. The section holding them changed with
// them, and is named too.
func TestTheChangeSetNamesAnAddedAndARemovedRequirement(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	artifactID := uploadDocumentVersions(t, handler, "requirements.md",
		"# Spec\n\n## Requirements\n\n:::requirement{#r1}\nThe read succeeds.\n:::\n\n:::requirement{#r2}\nThe read is fast.\n:::\n",
		"# Spec\n\n## Requirements\n\n:::requirement{#r1}\nThe read succeeds.\n:::\n\n:::requirement{#r3}\nThe read is logged.\n:::\n")

	apitest.RequireChanges(t, readChanges(t, handler, artifactID, 1, 2),
		[]apitest.ServedSection{{Heading: "Requirements", Occurrence: 0, Change: "changed"}},
		[]apitest.ServedBlockRef{
			{ID: "r3", Type: "requirement", Change: "added"},
			{ID: "r2", Type: "requirement", Change: "removed"},
		})
}

// A check whose `run` changed, one whose words changed, and one that names another CI run in its
// `ci_check` are each named changed; a check left as it was is not. The checks stand outside every
// `##` section, and the document has none, so its whole text is one run before the first section,
// the one section named.
func TestTheChangeSetNamesACheckWhoseRunOrWordsChanged(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const ciControl = `negative_control="Break the build and watch the run fail."`
	check := func(id, attributes, words string) string {
		return ":::check{#" + id + " " + attributes + "}\n" + words + "\n:::\n\n"
	}
	artifactID := uploadDocumentVersions(t, handler, "verification.md",
		check("k1", `surface="cli" run="go test ./a/"`, "The read returns 200.")+
			check("k2", `surface="api" run="go test ./b/"`, "The write returns 201.")+
			check("k3", ciControl+` ci_check="build"`, "The server builds at the head.")+
			check("k4", `surface="cli" run="go test ./d/"`, "The list is sorted."),
		check("k1", `surface="cli" run="go test ./a/ -run TestRead"`, "The read returns 200.")+
			check("k2", `surface="api" run="go test ./b/"`, "The write returns 201 with the row.")+
			check("k3", ciControl+` ci_check="test"`, "The server builds at the head.")+
			check("k4", `surface="cli" run="go test ./d/"`, "The list is sorted."))

	apitest.RequireChanges(t, readChanges(t, handler, artifactID, 1, 2), []apitest.ServedSection{apitest.RunBeforeTheFirstSection("changed")}, []apitest.ServedBlockRef{
		{ID: "k1", Type: "check", Change: "changed"},
		{ID: "k2", Type: "check", Change: "changed"},
		{ID: "k3", Type: "check", Change: "changed"},
	})
}

const decisionSpec = "# Plan\n\n## Rollout\n\nThe service ships behind a flag.\n\n## Decisions\n\n" + apitest.WaveAsk

func answeredDecisionSpec(t *testing.T, handler http.Handler) string {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Change set of an answer", decisionSpec)
	asks := apitest.IndexedDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, waveBlock)
	apitest.AnswerDecisionBlock(t, handler, asks["wave"], "alice", []string{"Two"}, "", nil)
	apitest.WaitForArtifactVersion(t, handler, issue.PrimaryArtifactID, 2)
	if testserver.VersionMarkdown(t, handler, issue.PrimaryArtifactID, 1) == testserver.VersionMarkdown(t, handler, issue.PrimaryArtifactID, 2) {
		t.Fatal("version 2 holds version 1's text: the answer never reached the stored document")
	}
	return issue.PrimaryArtifactID
}

// An answer a person gave to an ask block is the whole difference between the version before
// it and the version it wrote: the change set is ask-only, and names no section and no block,
// the section that holds the block included.
func TestAnAnsweredAskAloneIsADecisionOnlyChange(t *testing.T) {
	t.Parallel()
	handler := testserver.ApprovalCarryHandler(t)
	artifactID := answeredDecisionSpec(t, handler)

	changes := readChanges(t, handler, artifactID, 1, 2)
	if !changes.DecisionOnly {
		t.Fatalf("decision_only = false, want true: %+v", changes)
	}
	if len(changes.Sections) != 0 || len(changes.Blocks) != 0 || changes.Sections == nil || changes.Blocks == nil {
		t.Fatalf("sections = %#v, blocks = %#v, want both empty lists", changes.Sections, changes.Blocks)
	}
}

// An answer beside a change to a section's words is no ask-only change: the changed section
// is named, and neither the ask block nor the section holding it is.
func TestAnAskAnsweredBesideAChangedSectionIsNoDecisionOnlyChange(t *testing.T) {
	t.Parallel()
	handler := testserver.ApprovalCarryHandler(t)
	artifactID := answeredDecisionSpec(t, handler)
	apitest.ReviseDocument(t, handler, artifactID, "behind a flag.", "behind a flag and a canary.", 3)

	apitest.RequireChanges(t, readChanges(t, handler, artifactID, 1, 3),
		[]apitest.ServedSection{{Heading: "Rollout", Occurrence: 0, Change: "changed"}}, []apitest.ServedBlockRef{})
}

// Two sections under one heading are two sections, told apart by how many before each carry that
// heading: a change to the second names occurrence 1 and leaves the first unnamed.
func TestTwoSectionsOfOneHeadingAreToldApartByOccurrence(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	artifactID := uploadDocumentVersions(t, handler, "steps.md",
		"# Steps\n\n## Step\n\nBuild it.\n\n## Step\n\nShip it.\n",
		"# Steps\n\n## Step\n\nBuild it.\n\n## Step\n\nShip it on a Tuesday.\n")

	apitest.RequireChanges(t, readChanges(t, handler, artifactID, 1, 2),
		[]apitest.ServedSection{{Heading: "Step", Occurrence: 1, Change: "changed"}}, []apitest.ServedBlockRef{})
}

const (
	goalSection    = "## Goal\n\nShip the service behind a flag.\n"
	scopeSection   = "## Scope\n\nTwo regions.\n"
	risksSection   = "## Risks\n\nNone known.\n"
	rolloutSection = "## Rollout\n\nOne region a day.\n"
)

func sectionedPlan(sections ...string) string {
	return "# Plan\n\n" + strings.Join(sections, "\n")
}

// A section that moved and whose text changed is named changed, once, and never moved: its text
// is what a reader must read again. Two pairs of sections swap here, and the one moved of the
// first pair is the one whose words changed, while the one moved of the second kept its words and
// is named moved.
func TestAMovedSectionWhoseTextChangedIsNamedChangedNotMoved(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	artifactID := uploadDocumentVersions(t, handler, "plan.md",
		sectionedPlan(goalSection, scopeSection, risksSection, rolloutSection),
		sectionedPlan(scopeSection, "## Goal\n\nShip the service behind a flag and a canary.\n", rolloutSection, risksSection))

	apitest.RequireChanges(t, readChanges(t, handler, artifactID, 1, 2), []apitest.ServedSection{
		{Heading: "Goal", Occurrence: 0, Change: "changed"},
		{Heading: "Risks", Occurrence: 0, Change: "moved"},
	}, []apitest.ServedBlockRef{})
}

// A reorder beside an added section names both, in the later version's order: the moved section
// where the later version holds it, and the added one after it.
func TestTheChangeSetNamesAReorderBesideAnAddedSection(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	artifactID := uploadDocumentVersions(t, handler, "plan.md",
		sectionedPlan(goalSection, scopeSection, risksSection),
		sectionedPlan(scopeSection, goalSection, rolloutSection, risksSection))

	apitest.RequireChanges(t, readChanges(t, handler, artifactID, 1, 2), []apitest.ServedSection{
		{Heading: "Goal", Occurrence: 0, Change: "moved"},
		{Heading: "Rollout", Occurrence: 0, Change: "added"},
	}, []apitest.ServedBlockRef{})
}

const appendixRun = "# Appendix\n\nBackground.\n"

func setextScopeSection(words string) string {
	return "Scope\\\nwide\n---\n\n" + words + "\n"
}

func setextAppendixRun(words string) string {
	return "Appendix\\\nnotes\n===\n\n" + words + "\n"
}

// A heading that holds a line break cuts the document as every heading of its level does, though
// the store writes it in setext form, with no `#`. A `##` one opens a section, named by its
// heading's text with the line break a line feed, so a change under it is named under it and not
// under the section before it. A `#` one closes the section before it, so a change under it is the
// run of text after that section, and that section, left as it was, is not named. The first read
// holds the test to the setext form: a store that wrote these headings with `#`s would test
// nothing here.
func TestAChangeUnderASetextHeadingIsNamedUnderThatHeading(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	artifactID := uploadDocumentVersions(t, handler, "plan.md",
		sectionedPlan(goalSection, setextScopeSection("Two regions."), risksSection, setextAppendixRun("Background.")),
		sectionedPlan(goalSection, setextScopeSection("Three regions."), risksSection, setextAppendixRun("Background.")),
		sectionedPlan(goalSection, setextScopeSection("Three regions."), risksSection, setextAppendixRun("Background and history.")))
	stored := testserver.VersionMarkdown(t, handler, artifactID, 1)
	if !strings.Contains(stored, "\nScope\\\nwide\n---\n") || !strings.Contains(stored, "\nAppendix\\\nnotes\n===\n") {
		t.Fatalf("version 1 is stored as %q, want both headings in setext form", stored)
	}

	apitest.RequireChanges(t, readChanges(t, handler, artifactID, 1, 2),
		[]apitest.ServedSection{{Heading: "Scope\nwide", Occurrence: 0, Change: "changed"}}, []apitest.ServedBlockRef{})
	apitest.RequireChanges(t, readChanges(t, handler, artifactID, 2, 3),
		[]apitest.ServedSection{runAfterSection("Risks", 0, "changed")}, []apitest.ServedBlockRef{})
}

// A section's place is among every top-level unit of the document: the `##` sections and each run
// of text outside every section, which a `#` heading opens. Each run is named on its own, at the
// place it stands. So a `# Appendix` run lifted above a section, its words the same, is that run
// moved, named after the section the later version holds it after. Lifted to the top, it joins
// the title's run: that run's text changed before the first section, and the run the earlier
// version held after Risks is removed. Lifted with its words changed, it shares neither its text
// nor its place with a run of the earlier version, so it is added where it now stands and the
// earlier run is removed where it stood. A section moved across the heading swaps places with the
// run, and of the two the one the later version holds second is named: the run, after Scope, when
// Scope moves above the heading, and Scope when it moves below. A swap or a lift of `##` sections
// beside such a run names the section it names without one, and the run keeps its place among the
// units, so it is not named although another section now stands before it. Each case is one pair
// of consecutive versions of one document, compared on its own.
func TestATopLevelHeadingLiftedAboveASectionNamesEachRunWhereItStands(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		before, after string
		want          []apitest.ServedSection
	}{
		{
			name:   "two sections swapped beside a `#` heading",
			before: sectionedPlan(goalSection, scopeSection, appendixRun, risksSection),
			after:  sectionedPlan(scopeSection, goalSection, appendixRun, risksSection),
			want:   []apitest.ServedSection{{Heading: "Goal", Occurrence: 0, Change: "moved"}},
		},
		{
			name:   "a section moved below a `#` heading",
			before: sectionedPlan(goalSection, scopeSection, appendixRun, risksSection),
			after:  sectionedPlan(goalSection, appendixRun, scopeSection, risksSection),
			want:   []apitest.ServedSection{{Heading: "Scope", Occurrence: 0, Change: "moved"}},
		},
		{
			name:   "a `#` heading lifted above two sections",
			before: sectionedPlan(goalSection, scopeSection, risksSection, appendixRun),
			after:  sectionedPlan(goalSection, appendixRun, scopeSection, risksSection),
			want:   []apitest.ServedSection{runAfterSection("Goal", 0, "moved")},
		},
		{
			name:   "a `#` heading lifted to the top, joining the title's run",
			before: sectionedPlan(goalSection, scopeSection, risksSection, appendixRun),
			after:  sectionedPlan(appendixRun, goalSection, scopeSection, risksSection),
			want:   []apitest.ServedSection{apitest.RunBeforeTheFirstSection("changed"), runAfterSection("Risks", 0, "removed")},
		},
		{
			name:   "a `#` heading lifted with its words changed",
			before: sectionedPlan(goalSection, scopeSection, risksSection, appendixRun),
			after:  sectionedPlan(goalSection, "# Appendix\n\nMore background.\n", scopeSection, risksSection),
			want:   []apitest.ServedSection{runAfterSection("Goal", 0, "added"), runAfterSection("Risks", 0, "removed")},
		},
		{
			name:   "a section moved above a `#` heading",
			before: sectionedPlan(goalSection, appendixRun, scopeSection, risksSection),
			after:  sectionedPlan(goalSection, scopeSection, appendixRun, risksSection),
			want:   []apitest.ServedSection{runAfterSection("Scope", 0, "moved")},
		},
		{
			name:   "a section lifted from last to first beside a `#` heading",
			before: sectionedPlan(goalSection, scopeSection, risksSection, rolloutSection, appendixRun),
			after:  sectionedPlan(rolloutSection, goalSection, scopeSection, risksSection, appendixRun),
			want:   []apitest.ServedSection{{Heading: "Rollout", Occurrence: 0, Change: "moved"}},
		},
	}
	texts := make([]string, 0, 2*len(cases))
	for _, tc := range cases {
		texts = append(texts, tc.before, tc.after)
	}
	handler := testserver.NewTestHandler(t)
	artifactID := uploadDocumentVersions(t, handler, "plan.md", texts...)

	for index, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			apitest.RequireChanges(t, readChanges(t, handler, artifactID, 2*index+1, 2*index+2), tc.want, []apitest.ServedBlockRef{})
		})
	}
}

// Each run of text outside every `##` section is named at the place it stands, so a reader is
// sent to that run and not to the top of the document. A `#` heading whose words changed where it
// stands is one run changed after the section before it; one added between two sections is added
// there; one removed is removed after the section the earlier version held it after. Two runs
// that change at once are each named, in document order: the title's before the first section,
// then the `#` heading's after its section. A `#` heading the document holds twice, with the same
// words, is two runs: removing one copy names that copy removed where it stood, and adding a copy
// names it added where it now stands, and the other copy, which keeps its words and its place, is
// not named, nor is any section that kept its place.
func TestTheChangeSetNamesEachRunOutsideTheSectionsWhereItStands(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		before, after string
		want          []apitest.ServedSection
	}{
		{
			name:   "a `#` heading's words changed where it stands",
			before: sectionedPlan(goalSection, appendixRun, scopeSection),
			after:  sectionedPlan(goalSection, "# Appendix\n\nMore background.\n", scopeSection),
			want:   []apitest.ServedSection{runAfterSection("Goal", 0, "changed")},
		},
		{
			name:   "a `#` heading added between two sections",
			before: sectionedPlan(goalSection, scopeSection),
			after:  sectionedPlan(goalSection, appendixRun, scopeSection),
			want:   []apitest.ServedSection{runAfterSection("Goal", 0, "added")},
		},
		{
			name:   "a `#` heading removed after the last section",
			before: sectionedPlan(goalSection, scopeSection, appendixRun),
			after:  sectionedPlan(goalSection, scopeSection),
			want:   []apitest.ServedSection{runAfterSection("Scope", 0, "removed")},
		},
		{
			name:   "the title and a `#` heading's words changed together",
			before: sectionedPlan(goalSection, appendixRun, scopeSection),
			after:  "# Plan for May\n\n" + goalSection + "\n# Appendix\n\nMore background.\n\n" + scopeSection,
			want:   []apitest.ServedSection{apitest.RunBeforeTheFirstSection("changed"), runAfterSection("Goal", 0, "changed")},
		},
		{
			name:   "one of two copies of a `#` heading removed",
			before: sectionedPlan(goalSection, appendixRun, scopeSection, appendixRun, risksSection),
			after:  sectionedPlan(goalSection, scopeSection, appendixRun, risksSection),
			want:   []apitest.ServedSection{runAfterSection("Goal", 0, "removed")},
		},
		{
			name:   "a second copy of a `#` heading added above the first",
			before: sectionedPlan(goalSection, scopeSection, appendixRun, risksSection),
			after:  sectionedPlan(goalSection, appendixRun, scopeSection, appendixRun, risksSection),
			want:   []apitest.ServedSection{runAfterSection("Goal", 0, "added")},
		},
	}
	texts := make([]string, 0, 2*len(cases))
	for _, tc := range cases {
		texts = append(texts, tc.before, tc.after)
	}
	handler := testserver.NewTestHandler(t)
	artifactID := uploadDocumentVersions(t, handler, "plan.md", texts...)

	for index, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			apitest.RequireChanges(t, readChanges(t, handler, artifactID, 2*index+1, 2*index+2), tc.want, []apitest.ServedBlockRef{})
		})
	}
}

// R2 of dispatch://INFRA-175 sends the session holding the work a task naming what an approved new
// version changed, read off this change set. decision_only (ask blocks alone) tells nobody anything
// of the work, and unchanged is no change at all; neither sends a task. Every other change set
// must name a section or a block, since one that names neither tells the session the document
// changed and nothing of where to read. This test drives the route over each kind of pair this
// tree has met, and holds each to that invariant - exactly one of ask-only, unchanged, and
// at least one item named - and to the one of the three its case must be. The store renders every
// upload, so a version that differs from the one before it in blank lines alone is stored as the
// same text, and is unchanged as an identical version is.
func TestTheChangeSetEitherNamesWhatChangedOrReportsNoChange(t *testing.T) {
	t.Parallel()
	const (
		decisionOnly = "ask-only"
		unchanged    = "unchanged"
		named        = "named"
	)
	requirements := func(words string) string {
		return "# Spec\n\n## Requirements\n\n:::requirement{#r1}\n" + words + "\n:::\n"
	}
	cases := []struct {
		name          string
		before, after string
		want          string
	}{
		{
			name:   "an identical version",
			before: sectionedPlan(goalSection, scopeSection, risksSection),
			after:  sectionedPlan(goalSection, scopeSection, risksSection),
			want:   unchanged,
		},
		{
			name:   "a version that differs in blank lines alone",
			before: sectionedPlan(goalSection, scopeSection, risksSection),
			after:  "# Plan\n\n\n\n" + goalSection + "\n\n\n" + scopeSection + "\n\n" + risksSection + "\n\n\n",
			want:   unchanged,
		},
		{
			name:   "two sections swapped",
			before: sectionedPlan(goalSection, scopeSection, risksSection),
			after:  sectionedPlan(scopeSection, goalSection, risksSection),
			want:   named,
		},
		{
			name:   "a section lifted to the top",
			before: sectionedPlan(goalSection, scopeSection, risksSection, rolloutSection),
			after:  sectionedPlan(rolloutSection, goalSection, scopeSection, risksSection),
			want:   named,
		},
		{
			name:   "a section moved across a `#` heading",
			before: sectionedPlan(goalSection, appendixRun, scopeSection, risksSection),
			after:  sectionedPlan(goalSection, scopeSection, appendixRun, risksSection),
			want:   named,
		},
		{
			name:   "a `#` heading lifted above two sections",
			before: sectionedPlan(goalSection, scopeSection, risksSection, appendixRun),
			after:  sectionedPlan(goalSection, appendixRun, scopeSection, risksSection),
			want:   named,
		},
		{
			name:   "a `#` heading lifted to the top",
			before: sectionedPlan(goalSection, scopeSection, risksSection, appendixRun),
			after:  sectionedPlan(appendixRun, goalSection, scopeSection, risksSection),
			want:   named,
		},
		{
			name:   "a reworded requirement",
			before: requirements("The read succeeds."),
			after:  requirements("The read succeeds at once."),
			want:   named,
		},
		{
			name:   "an added section",
			before: sectionedPlan(goalSection, scopeSection),
			after:  sectionedPlan(goalSection, scopeSection, risksSection),
			want:   named,
		},
		{
			name:   "one of two copies of a `#` heading removed",
			before: sectionedPlan(goalSection, appendixRun, scopeSection, appendixRun, risksSection),
			after:  sectionedPlan(goalSection, scopeSection, appendixRun, risksSection),
			want:   named,
		},
		{
			name:   "a second copy of a `#` heading added",
			before: sectionedPlan(goalSection, scopeSection, appendixRun, risksSection),
			after:  sectionedPlan(goalSection, appendixRun, scopeSection, appendixRun, risksSection),
			want:   named,
		},
	}
	state := func(t *testing.T, changes apitest.ServedChanges) string {
		t.Helper()
		namesSome := len(changes.Sections)+len(changes.Blocks) > 0
		switch {
		case changes.DecisionOnly && (changes.Unchanged || namesSome), changes.Unchanged && namesSome:
			t.Fatalf("the change set is more than one of ask-only, unchanged and naming what changed: %+v", changes)
		case changes.DecisionOnly:
			return decisionOnly
		case changes.Unchanged:
			return unchanged
		case !namesSome:
			t.Fatalf("the change set is neither ask-only nor unchanged and names no section and no block, so it says the document changed and nothing of where: %+v", changes)
		}
		return named
	}
	handler := testserver.ApprovalCarryHandler(t)
	decided := answeredDecisionSpec(t, handler)
	texts := make([]string, 0, 2*len(cases))
	for _, tc := range cases {
		texts = append(texts, tc.before, tc.after)
	}
	artifactID := apitest.UploadVersionsTo(t, handler, testserver.CreatePlainIssue(t, handler, "CHG"), "plan.md", texts...)

	t.Run("an answered ask block", func(t *testing.T) {
		if got := state(t, readChanges(t, handler, decided, 1, 2)); got != decisionOnly {
			t.Fatalf("the change set is %s, want %s", got, decisionOnly)
		}
	})
	for index, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := state(t, readChanges(t, handler, artifactID, 2*index+1, 2*index+2)); got != tc.want {
				t.Fatalf("the change set is %s, want %s", got, tc.want)
			}
		})
	}
}

// Every block the change set names carries an id its own stored version names. The parse gives a
// block that repeats an earlier block's id a fresh id of its own, and a typed block that shares its
// id with an ask before it is one such block, so a version that holds either is read with ids in
// neither document. No block is named under such an id: named, it would be an addition and a
// removal of blocks neither version holds. The block whose id the stored text does name is
// compared under it as any other. The texts are compared as the route compares two stored
// versions (compareVersions): no write path stores a repeated id, so none can be uploaded.
func TestAChangeSetNamesNoBlockUnderAnIDNeitherStoredVersionCarries(t *testing.T) {
	t.Parallel()
	requirement := func(id, words string) string { return ":::requirement{#" + id + "}\n" + words + "\n:::\n\n" }
	for _, tc := range []struct {
		name          string
		before, after string
		want          []documentswire.ArtifactBlockChange
	}{
		{
			name: "a repeated requirement id",
			before: "# Spec\n\n## Requirements\n\n" + requirement("r1", "The read succeeds.") +
				requirement("r1", "The read is fast."),
			after: "# Spec\n\n## Requirements\n\n" + requirement("r1", "The read succeeds at once.") +
				requirement("r1", "The read is fast."),
			want: []documentswire.ArtifactBlockChange{{ID: "r1", Type: "requirement", Change: "changed"}},
		},
		{
			name:   "a requirement that shares its id with an ask",
			before: "# Spec\n\n## Decisions\n\n" + apitest.WaveAsk + "\n" + requirement("wave", "The read succeeds."),
			after: "# Spec\n\n## Decisions\n\n" + apitest.WaveAsk + "\n" + requirement("wave", "The read succeeds at once.") +
				requirement("r2", "The read is logged."),
			want: []documentswire.ArtifactBlockChange{{ID: "r2", Type: "requirement", Change: "added"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changes, err := documents.CompareVersionsForTest(t.Context(), versions.Stored{Text: tc.before}, versions.Stored{Text: tc.after}, nil)
			if err != nil {
				t.Fatalf("compare the two versions: %v", err)
			}
			if !reflect.DeepEqual(changes.Blocks, tc.want) {
				t.Fatalf("the change set names the blocks %+v, want %+v: every id named must be one a stored version carries", changes.Blocks, tc.want)
			}
		})
	}
}

// A pair whose from is not below its to is refused 400 INVALID_VERSION, as a version number that
// is not positive is, and the refusal is the error envelope every artifact route answers.
func TestTheChangeSetRefusesFromNotBelowTo(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	artifactID := uploadDocumentVersions(t, handler, "plan.md", "# Plan\n\nOne.\n", "# Plan\n\nTwo.\n")

	for _, query := range []string{"from=2&to=2", "from=2&to=1", "from=0&to=2", "from=one&to=2", "to=2"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/changes?"+query, nil, "alice")
		if response.Code != http.StatusBadRequest {
			t.Fatalf("?%s: status=%d body=%s, want 400", query, response.Code, response.Body.String())
		}
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); refusal.Code != "INVALID_VERSION" || refusal.Error == "" {
			t.Fatalf("?%s: refusal = %+v, want INVALID_VERSION with a message", query, refusal)
		}
	}
}

// A version the document does not have is 404 NOT_FOUND, the answer GET …/versions/{number}
// gives it, and the version it names is in the message; an id that names no artifact is the 404
// ARTIFACT_NOT_FOUND every artifact route answers.
func TestTheChangeSetAnswersAMissingVersionNotFound(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	artifactID := uploadDocumentVersions(t, handler, "plan.md", "# Plan\n\nOne.\n", "# Plan\n\nTwo.\n")

	missing := apitest.DispatchRequest(t, handler, http.MethodGet, apitest.ChangesPath(artifactID, 1, 3), nil, "alice")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("version 3 of a document of two: status=%d body=%s, want 404", missing.Code, missing.Body.String())
	}
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, missing); refusal.Code != "NOT_FOUND" || refusal.Error != "the document has no version 3" {
		t.Fatalf("version 3 of a document of two: refusal = %+v, want NOT_FOUND naming version 3", refusal)
	}
	if direct := apitest.DispatchRequest(t, handler, http.MethodGet, fmt.Sprintf("/api/v1/artifacts/%s/versions/3", artifactID), nil, "alice"); direct.Code != http.StatusNotFound || apitest.DecodeBody[apitest.RefusalAnswer](t, direct).Code != "NOT_FOUND" {
		t.Fatalf("the version route on version 3: status=%d body=%s, want the same 404 NOT_FOUND", direct.Code, direct.Body.String())
	}

	unknown := apitest.DispatchRequest(t, handler, http.MethodGet, apitest.ChangesPath("00000000-0000-0000-0000-00000000c0de", 1, 2), nil, "alice")
	if unknown.Code != http.StatusNotFound || apitest.DecodeBody[apitest.RefusalAnswer](t, unknown).Code != "ARTIFACT_NOT_FOUND" {
		t.Fatalf("an id that names no artifact: status=%d body=%s, want 404 ARTIFACT_NOT_FOUND", unknown.Code, unknown.Body.String())
	}
}

// A picture read as a document is 400 INVALID_INPUT on /api/v2, and NOT_DOCUMENT on /api/v1. A prefix
// of a block id is looked up before that, so it is 404 BLOCK_NOT_FOUND.
func TestAPictureReadAsADocumentAnswersTheCodeOfItsAPI(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	picture := apitest.UploadImage(t, handler, apitest.CreateArtifactIssue(t, handler).Key, "map.png", "pixels").Artifact.ID
	for path, code := range map[string]string{
		"/api/v2/artifacts/" + picture + "/changes?version_from=1&version_to=2": "INVALID_INPUT",
		"/api/v2/artifacts/" + picture + "/spec-form":                           "INVALID_INPUT",
		"/api/v2/artifacts/" + picture + "/blocks/b1":                           "INVALID_INPUT",
		"/api/v1/artifacts/" + picture + "/changes?from=1&to=2":                 "NOT_DOCUMENT",
		"/api/v1/artifacts/" + picture + "/spec-form":                           "NOT_DOCUMENT",
		"/api/v1/artifacts/" + picture + "/blocks/b1":                           "NOT_DOCUMENT",
	} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusBadRequest, code)
	}
	prefix := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+picture+"/blocks/deadbeef", nil, "alice")
	apitest.RequireRefused(t, prefix, http.StatusNotFound, "BLOCK_NOT_FOUND")
}

// GET /api/v2/artifacts/{id}/changes answers the change set GET /api/v1/artifacts/{id}/changes
// answers, its two versions named by the decoded query's version_from and version_to.
// /api/v1 keeps its own keys, and from
// and to are no keys of the /api/v2 row, so a /api/v2 query naming them is refused 400
// QUERY_KEY_UNKNOWN as any undeclared key is. A pair the /api/v2 row does not take is 400
// INVALID_INPUT, a version the document does not have 404 VERSION_NOT_FOUND, and an id that names no
// artifact 404 ARTIFACT_NOT_FOUND.
func TestTheV2ChangeSetIsTheV1ChangeSetUnderItsOwnKeys(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	artifactID := uploadDocumentVersions(t, handler, "plan.md",
		"# Plan\n\n## Goal\n\nShip the service behind a flag.\n\n## Scope\n\nTwo regions.\n\n## Risks\n\nNone known.\n",
		"# Plan\n\n## Goal\n\nShip the service behind a flag and a canary.\n\n## Scope\n\nTwo regions.\n\n## Rollout\n\nOne region a day.\n")
	v2Path := func(query string) string { return "/api/v2/artifacts/" + artifactID + "/changes?" + query }

	v1 := apitest.DispatchRequest(t, handler, http.MethodGet, apitest.ChangesPath(artifactID, 1, 2), nil, "alice")
	v2 := apitest.DispatchRequest(t, handler, http.MethodGet, v2Path("version_from=1&version_to=2"), nil, "alice")
	if v1.Code != http.StatusOK || v2.Code != http.StatusOK {
		t.Fatalf("versions 1 to 2: /api/v1 answered %d %s, /api/v2 %d %s, want 200 from both",
			v1.Code, v1.Body.String(), v2.Code, v2.Body.String())
	}
	changes := apitest.DecodeBody[apitest.ServedChanges](t, v2)
	if changes.ArtifactID != artifactID || changes.From != 1 || changes.To != 2 {
		t.Fatalf("the /api/v2 answer names artifact %q versions %d to %d, want %q versions 1 to 2",
			changes.ArtifactID, changes.From, changes.To, artifactID)
	}
	apitest.RequireChanges(t, changes, []apitest.ServedSection{
		{Heading: "Goal", Occurrence: 0, Change: "changed"},
		{Heading: "Rollout", Occurrence: 0, Change: "added"},
		{Heading: "Risks", Occurrence: 0, Change: "removed"},
	}, []apitest.ServedBlockRef{})

	for _, refused := range []struct {
		path   string
		status int
		code   string
	}{
		{v2Path("from=1&to=2"), http.StatusBadRequest, "QUERY_KEY_UNKNOWN"},
		{v2Path("version_from=1&version_to=2&from=1"), http.StatusBadRequest, "QUERY_KEY_UNKNOWN"},
		{v2Path("version_from=2&version_to=2"), http.StatusBadRequest, "INVALID_INPUT"},
		{v2Path("version_from=2&version_to=1"), http.StatusBadRequest, "INVALID_INPUT"},
		{v2Path("version_from=0&version_to=2"), http.StatusBadRequest, "INVALID_QUERY"},
		{v2Path("version_from=one&version_to=2"), http.StatusBadRequest, "INVALID_QUERY"},
		{v2Path("version_to=2"), http.StatusBadRequest, "INVALID_INPUT"},
		{v2Path("version_from=1&version_to=3"), http.StatusNotFound, "VERSION_NOT_FOUND"},
		{"/api/v2/artifacts/00000000-0000-0000-0000-00000000c0de/changes?version_from=1&version_to=2", http.StatusNotFound, "ARTIFACT_NOT_FOUND"},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, refused.path, nil, "alice")
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); response.Code != refused.status || refusal.Code != refused.code || refusal.Error == "" {
			t.Errorf("GET %s: status=%d body=%s, want %d %s with a message", refused.path, response.Code, response.Body.String(), refused.status, refused.code)
		}
	}
}
