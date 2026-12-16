package api

// sight_priority_reads_test.go holds the priority lists, a priority's acts and its counts through
// an issue of another project to their caller's sight, on the org seeds of sight_org_reads_test.go:
// a full member not on HIDDEN's list reads none of HIDDEN's issues or counts there, and the
// control, who is on it, reads them.

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestThePriorityListsCountNoIssueOfAProjectTheCallerDoesNotSee: both versions of the priority list
// answer sightOutsider, a full member not on HIDDEN's list, no key, title or count of HIDDEN's
// issues - not under the shared priority, not in either fault, not by project - and a named
// HIDDEN exactly as a project nobody holds; sightControl, on HIDDEN's list, reads them all, one
// more issue in flight and one more parked under the shared priority, one more in each fault.
// Once HIDDEN is public the outsider reads the control's bytes.
//
// Control: in readPriorities, replace `projects, counts, sight := priorityProjectsSeen(ctx, projects)`
// with `counts, sight := true, []byte(nil)`; the outsider's list then holds HIDDEN's keys and the
// test fails at "GET /api/v1/priorities as outsider@example.com holds \"HIDDEN\"".
func TestThePriorityListsCountNoIssueOfAProjectTheCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	f := newOrgSightFixture(t)
	for _, target := range []string{"/api/v1/priorities", "/api/v2/priorities?include=fault_issues", "/api/v1/priorities?project=" + sightHidden} {
		requireOrgTexts(t, "GET "+target+" as "+sightControl, orgRead(t, f, target, sightControl), true,
			sightHidden, orgPrivateParkedTitle)
		requireOrgTexts(t, "GET "+target+" as "+sightOutsider, orgRead(t, f, target, sightOutsider), false, orgHiddenTexts(f)...)
	}
	requireOrgTexts(t, "GET /api/v1/priorities as "+sightControl, orgRead(t, f, "/api/v1/priorities", sightControl), true,
		orgPrivateUnplacedTitle)

	control, outsider := orgPriorities(t, f, "", sightControl), orgPriorities(t, f, "", sightOutsider)
	controlWork, outsiderWork := priorityRow(t, control, orgSharedPriority).Work, priorityRow(t, outsider, orgSharedPriority).Work
	for status, more := range map[string]int{"in_progress": 1, "backlog": 1} {
		if got := controlWork.ByStatus[status] - outsiderWork.ByStatus[status]; got != more {
			t.Errorf("the shared priority's %s issues: the control counts %d, the outsider %d, want the control %d more",
				status, controlWork.ByStatus[status], outsiderWork.ByStatus[status], more)
		}
	}
	if got := control.WorkUnderNoPriority.Count - outsider.WorkUnderNoPriority.Count; got != 1 {
		t.Errorf("work under no priority: the control counts %d, the outsider %d, want the control 1 more",
			control.WorkUnderNoPriority.Count, outsider.WorkUnderNoPriority.Count)
	}
	if got := control.PriorityWorkParked.ByPriority[orgSharedPriority] - outsider.PriorityWorkParked.ByPriority[orgSharedPriority]; got != 1 {
		t.Errorf("parked under the shared priority: the control counts %d, the outsider %d, want the control 1 more",
			control.PriorityWorkParked.ByPriority[orgSharedPriority], outsider.PriorityWorkParked.ByPriority[orgSharedPriority])
	}
	if counted, held := outsider.WorkUnderNoPriority.ByProject[sightHidden]; held {
		t.Errorf("work under no priority counts %d of HIDDEN's to the outsider, want no count", counted)
	}
	controlSummary, outsiderSummary := orgPriorities(t, f, "summary=true", sightControl), orgPriorities(t, f, "summary=true", sightOutsider)
	if controlSummary.WorkUnderNoPriority.Count-outsiderSummary.WorkUnderNoPriority.Count != 1 ||
		controlSummary.PriorityWorkParked.Count-outsiderSummary.PriorityWorkParked.Count != 1 {
		t.Errorf("the summary counts %d and %d to the control, %d and %d to the outsider, want the control 1 more of each",
			controlSummary.WorkUnderNoPriority.Count, controlSummary.PriorityWorkParked.Count,
			outsiderSummary.WorkUnderNoPriority.Count, outsiderSummary.PriorityWorkParked.Count)
	}

	if hidden, missing := orgRead(t, f, "/api/v1/priorities?project="+sightHidden, sightOutsider),
		orgRead(t, f, "/api/v1/priorities?project=NOPE", sightOutsider); hidden != missing {
		t.Errorf("?project=HIDDEN answers the outsider\n%s\nwant what ?project=NOPE answers\n%s", hidden, missing)
	}

	f.hiddenNoLonger(t)
	if got, want := orgRead(t, f, "/api/v1/priorities", sightOutsider), orgRead(t, f, "/api/v1/priorities", sightControl); got != want {
		t.Errorf("with HIDDEN public the outsider reads\n%s\nwant the control's\n%s", got, want)
	}
}

// TestAPrioritysActsNameNoIssueOfAProjectTheCallerDoesNotSee: the shared priority's history and
// acts answer sightOutsider its own acts and SEEN's issue's, and none of the two HIDDEN issues
// that advance it, while sightControl reads those two acts as well; once HIDDEN is public the
// outsider reads the control's bytes.
//
// Control: in priorityActsOf, add `|| len(acts) > 0` to the condition that returns every act; the
// outsider's history then names HIDDEN's issues and the test fails at
// "GET /api/v1/priorities/work-across-projects/history as outsider@example.com holds \"HIDDEN\"".
func TestAPrioritysActsNameNoIssueOfAProjectTheCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	f := newOrgSightFixture(t)
	history := "/api/v1/priorities/" + orgSharedPriority + "/history"
	acts := "/api/v2/priorities/" + orgSharedPriority + "/acts?limit=200"
	seenIssue := orgIssueKey(t, f, orgSeenSharedTitle)
	for _, target := range []string{history, acts} {
		requireOrgTexts(t, "GET "+target+" as "+sightControl, orgRead(t, f, target, sightControl), true, sightHidden, seenIssue)
		outsider := orgRead(t, f, target, sightOutsider)
		requireOrgTexts(t, "GET "+target+" as "+sightOutsider, outsider, false, orgHiddenTexts(f)...)
		requireOrgTexts(t, "GET "+target+" as "+sightOutsider, outsider, true, seenIssue)
	}
	issuesOf := func(login string) []string {
		response := dispatchRequest(t, f.rig.handler, http.MethodGet, history, nil, login)
		var named []string
		for _, act := range decodeBody[[]model.PriorityAct](t, response) {
			if act.Issue != "" {
				named = append(named, act.Issue)
			}
		}
		slices.Sort(named)
		return named
	}
	control, outsider := issuesOf(sightControl), issuesOf(sightOutsider)
	if len(control)-len(outsider) != 2 || !slices.Equal(outsider, []string{seenIssue}) {
		t.Errorf("the history's advances acts name %v to the control and %v to the outsider, want the outsider %s's alone and the control two more",
			control, outsider, seenIssue)
	}

	f.hiddenNoLonger(t)
	if got, want := orgRead(t, f, history, sightOutsider), orgRead(t, f, history, sightControl); got != want {
		t.Errorf("with HIDDEN public the outsider reads\n%s\nwant the control's\n%s", got, want)
	}
}

// TestAPriorityCountsNoIssueThroughAnIssueTheCallerDoesNotSee: to sightOutsider an issue of a
// project it sees answers as if no issue of HIDDEN stood above it (seedHiddenOrgChain). The shared
// priority counts in icebox, to sightControl, the SEEN issue under HIDDEN's P0 issue, HIDDEN's step
// and the two SEEN issues below the step, and to the outsider only the one of them that states the
// priority itself. That one is a parked fault to the outsider, since the one issue above it that
// carries the priority stands above HIDDEN's step, and is none to the control; and the SEEN issue
// below the step that states orgChainPriority carries the shared priority as inherited to the
// control alone. Once HIDDEN is public the outsider reads the control's bytes.
//
// Controls, each a scratch change that fails the test:
//   - in priorityMemberTermsSeenBy, leave seeds empty: the outsider counts the SEEN issue under
//     HIDDEN's P0 issue, and the test fails at "the shared priority's icebox issues: the control
//     counts 4 and the outsider 2, want 4 and 1";
//   - in priorityMemberTermsSeenBy, leave children empty: the outsider counts the SEEN issue below
//     the step, failing at the same line;
//   - in priorityBacklogTerms, leave climb empty: the restating issue is no fault to the outsider,
//     failing at "the restating issue is a parked fault to the control false and to the outsider
//     false, want the outsider alone";
//   - in priorityAdvancesColumns, return issueAdvancesColumns whatever viewerParam: failing at "the
//     issue below the step carries the shared priority as inherited to the control true and to the
//     outsider true, want the control alone".
func TestAPriorityCountsNoIssueThroughAnIssueTheCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	f := newOrgChainSightFixture(t)
	restating, below := orgIssueKey(t, f, orgSeenRestatingTitle), orgIssueKey(t, f, orgSeenBelowStepTitle)
	control, outsider := orgPriorities(t, f, "", sightControl), orgPriorities(t, f, "", sightOutsider)
	iced := func(body displaymodel.Priorities) int {
		return priorityRow(t, body, orgSharedPriority).Work.ByStatus["icebox"]
	}
	if iced(control) != 4 || iced(outsider) != 1 {
		t.Errorf("the shared priority's icebox issues: the control counts %d and the outsider %d, want 4 and 1", iced(control), iced(outsider))
	}
	parked := func(body displaymodel.Priorities, key string) (model.PriorityIssue, bool) {
		for _, issue := range body.PriorityWorkParked.Issues {
			if issue.Key == key {
				return issue, true
			}
		}
		return model.PriorityIssue{}, false
	}
	_, controlParked := parked(control, restating)
	_, outsiderParked := parked(outsider, restating)
	if controlParked || !outsiderParked {
		t.Errorf("the restating issue is a parked fault to the control %t and to the outsider %t, want the outsider alone",
			controlParked, outsiderParked)
	}
	inherits := func(body displaymodel.Priorities) bool {
		issue, held := parked(body, below)
		if !held {
			t.Fatalf("the issue below the step, which states a priority nothing above it carries, is no parked fault: %+v", body.PriorityWorkParked)
		}
		return slices.Contains(issue.Advances, model.IssueAdvance{ID: orgSharedPriority, Inherited: true})
	}
	if !inherits(control) || inherits(outsider) {
		t.Errorf("the issue below the step carries the shared priority as inherited to the control %t and to the outsider %t, want the control alone",
			inherits(control), inherits(outsider))
	}
	requireOrgTexts(t, "GET /api/v1/priorities as "+sightOutsider, orgRead(t, f, "/api/v1/priorities", sightOutsider), false, orgHiddenTexts(f)...)

	f.hiddenNoLonger(t)
	if got, want := orgRead(t, f, "/api/v1/priorities", sightOutsider), orgRead(t, f, "/api/v1/priorities", sightControl); got != want {
		t.Errorf("with HIDDEN public the outsider reads\n%s\nwant the control's\n%s", got, want)
	}
}
