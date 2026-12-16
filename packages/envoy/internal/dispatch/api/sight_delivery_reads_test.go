package api

// sight_delivery_reads_test.go holds the delivery timeline and measures to their caller's sight, on
// the org seeds of sight_org_reads_test.go: a full member not on HIDDEN's list reads nothing of
// HIDDEN's issues or sessions on a pull request, nor a priority that comes from an issue of
// HIDDEN's, and the control, who is on it, reads them.

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// orgPullRequest is the pull request id of the timeline body, failing t where it holds none.
func orgPullRequest(t *testing.T, body deliveryTimelineWithMeasures, id string) delivery.DeliveryPRView {
	t.Helper()
	for _, pr := range body.PRs {
		if pr.ID == id {
			return pr
		}
	}
	t.Fatalf("the timeline holds no pull request %s: %+v", id, body.PRs)
	return delivery.DeliveryPRView{}
}

// TestTheDeliveryReadsCarryNothingOfAnIssueOrSessionTheCallerDoesNotSee: the delivery timeline and
// measures of both versions answer sightOutsider HIDDEN's pull request with nothing of its issue
// and its session, no selection by that issue keeps it, the group holding HIDDEN's session alone is
// left out, and HIDDEN's open P0 issue with no owner is not listed; SEEN's pull request keeps its
// issue and its session, and its title keeps every word but HIDDEN's issue key, which no search
// finds it by. sightControl reads all of HIDDEN's. Once HIDDEN is public the outsider reads HIDDEN's
// pull request whole, and SEEN's title with HIDDEN's key.
//
// Controls, each a scratch change that fails the test:
//   - in getDeliveryTimeline, delete the call of deliveryPopulationSeen: the outsider's timeline
//     names HIDDEN's issue, failing at "GET /api/v1/delivery/timeline as outsider@example.com holds
//     \"HIDDEN\"";
//   - in deliveryPopulationSeen, delete `pr.Title = deliveryTitleSeen(pr.Title, hiddenKey)`: failing at
//     "SEEN's pull request's title answers the outsider \"Ship the seen work after HIDDEN-1\"".
func TestTheDeliveryReadsCarryNothingOfAnIssueOrSessionTheCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	f := newOrgSightFixture(t)
	p0 := f.lookup(`select key from issues where title = $1`, orgPrivateP0Title)
	for _, target := range []string{"/api/v1/delivery/timeline", "/api/v2/delivery/timeline", "/api/v1/delivery/measures", "/api/v2/delivery/measures"} {
		requireOrgTexts(t, "GET "+target+" as "+sightControl, orgRead(t, f, target, sightControl), true, sightHidden, p0)
		requireOrgTexts(t, "GET "+target+" as "+sightOutsider, orgRead(t, f, target, sightOutsider), false, orgHiddenTexts(f)...)
	}
	requireOrgTexts(t, "GET /api/v1/delivery/timeline as "+sightControl, orgRead(t, f, "/api/v1/delivery/timeline", sightControl), true,
		f.hiddenSession, orgPrivateCrew, "Hidden work")

	control, outsider := orgTimeline(t, f, "/api/v1/delivery/timeline", sightControl), orgTimeline(t, f, "/api/v1/delivery/timeline", sightOutsider)
	if pr := orgPullRequest(t, control, orgHiddenPullRequest); pr.Issue == nil || *pr.Issue != f.hidden.issue || pr.IssueTitle == nil ||
		!slices.Equal(pr.Sessions, []string{f.hiddenSession}) {
		t.Errorf("HIDDEN's pull request answers the control %+v, want its issue %s, the issue's title and its session", pr, f.hidden.issue)
	}
	if pr := orgPullRequest(t, outsider, orgHiddenPullRequest); pr.Issue != nil || pr.IssueTitle != nil || pr.Priority != nil ||
		len(pr.Components) != 0 || len(pr.Sessions) != 0 || pr.ParentAgent != nil {
		t.Errorf("HIDDEN's pull request answers the outsider %+v, want no issue, no issue title, priority or component, no session and no Parent agent", pr)
	}
	for _, body := range []deliveryTimelineWithMeasures{control, outsider} {
		if pr := orgPullRequest(t, body, orgSeenPullRequest); pr.Issue == nil || *pr.Issue != f.seen.issue ||
			!slices.Equal(pr.Sessions, []string{orgSeenSession}) {
			t.Errorf("SEEN's pull request answers %+v, want its issue %s and its session %s", pr, f.seen.issue, orgSeenSession)
		}
	}
	if title := orgPullRequest(t, control, orgSeenPullRequest).Title; title != orgSeenPullRequestTitle+" "+f.hidden.issue {
		t.Errorf("SEEN's pull request's title answers the control %q, want %q", title, orgSeenPullRequestTitle+" "+f.hidden.issue)
	}
	if title := orgPullRequest(t, outsider, orgSeenPullRequest).Title; strings.Contains(strings.ToUpper(title), sightHidden) ||
		!strings.HasPrefix(title, orgSeenPullRequestTitle) {
		t.Errorf("SEEN's pull request's title answers the outsider %q, want %q with no HIDDEN issue key after it", title, orgSeenPullRequestTitle)
	}
	searched := "/api/v1/delivery/timeline?" + url.Values{"q": {f.hidden.issue}}.Encode()
	found := func(login string) bool {
		return slices.ContainsFunc(orgTimeline(t, f, searched, login).PRs, func(pr delivery.DeliveryPRView) bool { return pr.ID == orgSeenPullRequest })
	}
	if !found(sightControl) || found(sightOutsider) {
		t.Errorf("a search for HIDDEN's issue key finds SEEN's pull request for the control %t and for the outsider %t, want the control alone",
			found(sightControl), found(sightOutsider))
	}
	grouped := func(body deliveryTimelineWithMeasures) bool {
		return slices.ContainsFunc(body.SessionGroups, func(group delivery.SessionGroup) bool { return group.Name == orgPrivateCrew })
	}
	if !grouped(control) || grouped(outsider) {
		t.Errorf("the group holding HIDDEN's session alone is listed to the control %t and to the outsider %t, want the control alone",
			grouped(control), grouped(outsider))
	}
	listed := func(body deliveryTimelineWithMeasures) bool {
		return slices.ContainsFunc(body.Measures.UnownedP0, func(issue delivery.UnownedIssue) bool { return issue.Key == p0 })
	}
	if !listed(control) || listed(outsider) {
		t.Errorf("HIDDEN's open P0 %s is listed to the control %t and to the outsider %t, want the control alone", p0, listed(control), listed(outsider))
	}
	selected := "/api/v1/delivery/timeline?" + url.Values{"issue": {f.hidden.issue}}.Encode()
	if got := len(orgTimeline(t, f, selected, sightControl).PRs); got != 1 {
		t.Errorf("a selection by HIDDEN's issue keeps %d pull requests for the control, want 1", got)
	}
	if got := len(orgTimeline(t, f, selected, sightOutsider).PRs); got != 0 {
		t.Errorf("a selection by HIDDEN's issue keeps %d pull requests for the outsider, want none", got)
	}

	f.hiddenNoLonger(t)
	if pr := orgPullRequest(t, orgTimeline(t, f, "/api/v1/delivery/timeline", sightOutsider), orgHiddenPullRequest); pr.Issue == nil ||
		*pr.Issue != f.hidden.issue || !slices.Equal(pr.Sessions, []string{f.hiddenSession}) {
		t.Errorf("with HIDDEN public its pull request answers the outsider %+v, want its issue %s and its session", pr, f.hidden.issue)
	}
	if title := orgPullRequest(t, orgTimeline(t, f, "/api/v1/delivery/timeline", sightOutsider), orgSeenPullRequest).Title; title != orgSeenPullRequestTitle+" "+f.hidden.issue {
		t.Errorf("with HIDDEN public SEEN's pull request's title answers the outsider %q, want %q", title, orgSeenPullRequestTitle+" "+f.hidden.issue)
	}
}

// TestADeliveryPriorityFromAnIssueTheCallerDoesNotSeeAnswersNone: a pull request on a SEEN issue
// whose P0 comes from HIDDEN's P0 issue above it (seedHiddenOrgChain) answers sightControl P0 from
// that issue and sightOutsider no priority and no source, as the issue read answers such an issue;
// no selection by P0 keeps it for the outsider; and the SEEN issue is an open P0 with no owner to
// the control alone. Once HIDDEN is public the outsider reads P0 from HIDDEN's issue.
//
// Controls, each a scratch change that fails the test:
//   - in deliveryPopulationSeen, write `issue.resolvedPriority, issue.priorityFrom` for the call
//     of priorityFromSeen in the loop over pop.issues: failing at "the pull request on SEEN's
//     issue under HIDDEN's P0 issue answers the outsider P0";
//   - in readsP0, write `resolved := issue.resolvedPriority` for its call of priorityFromSeen:
//     failing at "the SEEN issue under HIDDEN's P0 issue is an open P0 with no owner to the
//     control true and to the outsider true".
func TestADeliveryPriorityFromAnIssueTheCallerDoesNotSeeAnswersNone(t *testing.T) {
	t.Parallel()
	f := newOrgChainSightFixture(t)
	p0, underP0 := orgIssueKey(t, f, orgPrivateP0Title), orgIssueKey(t, f, orgSeenUnderP0Title)
	timeline := "/api/v1/delivery/timeline"
	control, outsider := orgTimeline(t, f, timeline, sightControl), orgTimeline(t, f, timeline, sightOutsider)
	if pr := orgPullRequest(t, control, orgChainPullRequest); orgPointed(pr.Priority) != "P0" || orgPointed(pr.PriorityFrom) != p0 {
		t.Errorf("the pull request on SEEN's issue under HIDDEN's P0 issue answers the control %s from %s, want P0 from %s",
			orgPointed(pr.Priority), orgPointed(pr.PriorityFrom), p0)
	}
	if pr := orgPullRequest(t, outsider, orgChainPullRequest); orgPointed(pr.Issue) != underP0 || pr.Priority != nil || pr.PriorityFrom != nil {
		t.Errorf("the pull request on SEEN's issue under HIDDEN's P0 issue answers the outsider %s from %s on %s, want no priority on %s",
			orgPointed(pr.Priority), orgPointed(pr.PriorityFrom), orgPointed(pr.Issue), underP0)
	}
	selected := timeline + "?" + url.Values{"issue": {underP0}, "priority": {"P0"}}.Encode()
	if kept := [2]int{len(orgTimeline(t, f, selected, sightControl).PRs), len(orgTimeline(t, f, selected, sightOutsider).PRs)}; kept != [2]int{1, 0} {
		t.Errorf("a selection of SEEN's issue under HIDDEN's P0 issue at P0 keeps %d pull requests for the control and %d for the outsider, want 1 and 0",
			kept[0], kept[1])
	}
	listed := func(body deliveryTimelineWithMeasures) bool {
		return slices.ContainsFunc(body.Measures.UnownedP0, func(issue delivery.UnownedIssue) bool { return issue.Key == underP0 })
	}
	if !listed(control) || listed(outsider) {
		t.Errorf("the SEEN issue under HIDDEN's P0 issue is an open P0 with no owner to the control %t and to the outsider %t, want the control alone",
			listed(control), listed(outsider))
	}
	requireOrgTexts(t, "GET "+timeline+" as "+sightOutsider, orgRead(t, f, timeline, sightOutsider), false, orgHiddenTexts(f)...)

	f.hiddenNoLonger(t)
	if pr := orgPullRequest(t, orgTimeline(t, f, timeline, sightOutsider), orgChainPullRequest); orgPointed(pr.Priority) != "P0" || orgPointed(pr.PriorityFrom) != p0 {
		t.Errorf("with HIDDEN public the pull request on SEEN's issue under HIDDEN's P0 issue answers the outsider %s from %s, want P0 from %s",
			orgPointed(pr.Priority), orgPointed(pr.PriorityFrom), p0)
	}
}
