package advice_test

import (
	"context"
	"errors"
	"net/url"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchclient"
	wire "github.com/sjawhar/envoy/dispatchwire/advice"
	"github.com/sjawhar/envoy/dispatchwire/search"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/advice"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const timedOut = "meaning search did not answer within 2 s"

type deadlines struct {
	*cmdtest.Exec
	left []time.Duration
}

func (d *deadlines) Step(ctx context.Context, name string, in dispatchcli.StepInput, answer any) (dispatchclient.Answer, error) {
	if at, ok := ctx.Deadline(); ok {
		d.left = append(d.left, time.Until(at))
	} else {
		d.left = append(d.left, -1)
	}
	return d.Exec.Step(ctx, name, in, answer)
}

func written() advice.Written {
	return advice.Written{Step: "search-related", Project: "DSP", Issue: "DSP-1", Document: "doc-1", Title: "Native workspace", Text: "Support it."}
}

func timedOutCheck() *advice.Suggestions {
	return &advice.Suggestions{
		Outcome: "found", Search: "keywords_only", SearchNote: timedOut,
		Related:         []advice.Hit{issueHit("DSP-5", "todo", "By keywords", "/issues/DSP-5")},
		LikelyDuplicate: &search.DuplicateCandidate{Key: "DSP-7", Title: "Same", Status: "todo", Href: "/issues/DSP-7"},
		NearCopyCheck:   "the check timed out",
		TitleMatches:    []search.DuplicateCandidate{{Key: "DSP-8", Title: "Near", Status: "backlog", Href: "/issues/DSP-8"}},
	}
}

func documentHit(artifact string) advice.Hit {
	return advice.Hit{Kind: "document", Owner: search.SearchOwner{Kind: "document", Project: "DSP", Slug: "notes", ArtifactID: artifact, Name: "Notes"}, Href: "/projects/DSP/documents/notes"}
}

func TestComparedByMeaningSendsNothingWhenTheMeaningSearchAnswered(t *testing.T) {
	x := &cmdtest.Exec{}
	a := &advice.Advice{IssueStatus: "todo", Suggestions: &advice.Suggestions{Outcome: "none", Search: "keywords_only", SearchNote: "meaning search is off"}}
	if got := advice.ComparedByMeaning(context.Background(), x, written(), a); got != a {
		t.Errorf("advice %+v, want the same advice", got)
	}
	if got := advice.ComparedByMeaning(context.Background(), x, written(), nil); got != nil {
		t.Errorf("no advice gave %+v", got)
	}
	if len(x.Calls) != 0 {
		t.Errorf("steps %q, want none", x.Names())
	}
}

func TestComparedByMeaningSearchesAgainWithinFiveSecondsAndKeepsTheNearCopies(t *testing.T) {
	other := issueHit("OPS-9", "done", "Their answer", "/issues/OPS-9")
	second := advice.Suggestions{
		Outcome: "found", Search: "meaning_and_keywords",
		Related:       []advice.Hit{documentHit("doc-1"), issueHit("DSP-2", "todo", "By meaning", "/issues/DSP-2"), documentHit("doc-2")},
		OtherProjects: []advice.Hit{other},
	}
	x := &deadlines{Exec: &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"search-related": {cmdtest.JSON(second)}}}}
	first := timedOutCheck()
	got := advice.ComparedByMeaning(context.Background(), x, written(), &advice.Advice{IssueStatus: "todo", Suggestions: first})
	if names := x.Names(); !slices.Equal(names, []string{"search-related"}) {
		t.Fatalf("steps %q, want one search-related", names)
	}
	in := x.Calls[0].In
	if !reflect.DeepEqual(in.Path, map[string]string{"key": "DSP"}) || !reflect.DeepEqual(in.Query, url.Values{"include": {"other_projects"}}) {
		t.Errorf("path %v query %v", in.Path, in.Query)
	}
	if !reflect.DeepEqual(in.Body, search.RelatedRequest{Title: "Native workspace", Text: "Support it.", ExcludeIssue: "DSP-1"}) {
		t.Errorf("body %#v", in.Body)
	}
	if len(x.left) != 1 || x.left[0] <= 0 || x.left[0] > 5*time.Second {
		t.Errorf("time left at the search %v, want at most 5 s", x.left)
	}
	s := got.Suggestions
	if s == nil || s.Outcome != "found" || s.Search != "meaning_and_keywords" || s.SearchNote != "" {
		t.Fatalf("suggestions %+v, want the second search's", s)
	}
	if len(s.Related) != 2 || s.Related[0].Owner.Key != "DSP-2" || s.Related[1].Owner.ArtifactID != "doc-2" {
		t.Errorf("related %+v, want DSP-2 and doc-2 without the written document", s.Related)
	}
	if len(s.OtherProjects) != 1 || s.OtherProjects[0].Owner.Key != "OPS-9" {
		t.Errorf("other projects %+v", s.OtherProjects)
	}
	if s.LikelyDuplicate == nil || s.LikelyDuplicate.Key != "DSP-7" || s.NearCopyCheck != "the check timed out" || len(s.TitleMatches) != 1 || s.TitleMatches[0].Key != "DSP-8" {
		t.Errorf("near copies %+v %q %+v, want the first check's", s.LikelyDuplicate, s.NearCopyCheck, s.TitleMatches)
	}
	if got.IssueStatus != "todo" {
		t.Errorf("issue status %q, want the rest of the advice kept", got.IssueStatus)
	}
	if first.Search != "keywords_only" || len(first.Related) != 1 {
		t.Errorf("the caller's check changed: %+v", first)
	}
}

func TestComparedByMeaningKeepsTheFirstCheckWhenTheSecondIsNoBetter(t *testing.T) {
	for name, reply := range map[string]cmdtest.Reply{
		"not made":      cmdtest.JSON(advice.Suggestions{Outcome: "not_made", Missing: "no index"}),
		"keywords only": cmdtest.JSON(advice.Suggestions{Outcome: "found", Search: "keywords_only", SearchNote: timedOut, Related: []advice.Hit{issueHit("DSP-2", "todo", "x", "/issues/DSP-2")}}),
		"failed":        {Err: errors.New("deadline exceeded")},
	} {
		x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"search-related": {reply}}}
		first := timedOutCheck()
		got := advice.ComparedByMeaning(context.Background(), x, written(), &advice.Advice{Suggestions: first})
		if len(x.Calls) != 1 || got.Suggestions != first {
			t.Errorf("%s: steps %q suggestions %+v, want one search and the first check", name, x.Names(), got.Suggestions)
		}
	}
}

func TestComparedByMeaningThatFoundOnlyTheWrittenDocumentKeepsTheFirstItemsAndTakesOtherProjects(t *testing.T) {
	other := issueHit("OPS-9", "done", "Their answer", "/issues/OPS-9")
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"search-related": {cmdtest.JSON(advice.Suggestions{
		Outcome: "found", Search: "meaning_and_keywords", Related: []advice.Hit{documentHit("doc-1")}, OtherProjects: []advice.Hit{other},
	})}}}
	got := advice.ComparedByMeaning(context.Background(), x, written(), &advice.Advice{Suggestions: timedOutCheck()}).Suggestions
	if got.Search != "keywords_only" || len(got.Related) != 1 || got.Related[0].Owner.Key != "DSP-5" {
		t.Errorf("suggestions %+v, want the first check's items", got)
	}
	if len(got.OtherProjects) != 1 || got.OtherProjects[0].Owner.Key != "OPS-9" {
		t.Errorf("other projects %+v, want the second search's", got.OtherProjects)
	}
}

func TestComparedByMeaningChecksEachAskBlockThatTimedOut(t *testing.T) {
	answered := &advice.Suggestions{Outcome: "none", Search: "meaning_and_keywords"}
	a := &advice.Advice{EditBlocks: &wire.EditBlocks[advice.Hit]{DecisionBlocksAdded: 2, DecisionBlockChecks: []wire.DecisionBlockCheck[advice.Hit]{
		{BlockID: "b1", Question: "Which database?", Suggestions: answered},
		{BlockID: "b2", Question: "Ship it now?", Suggestions: timedOutCheck()},
	}}}
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"related-ask": {cmdtest.JSON(advice.Suggestions{
		Outcome: "found", Search: "meaning_and_keywords", Related: []advice.Hit{issueHit("DSP-3", "todo", "Shipping", "/issues/DSP-3")},
	})}}}
	w := advice.Written{Step: "related-ask", Project: "DSP", Issue: "DSP-1", Document: "doc-1", AskBlocks: true}
	got := advice.ComparedByMeaning(context.Background(), x, w, a)
	if len(x.Calls) != 1 {
		t.Fatalf("steps %q, want one related-ask", x.Names())
	}
	if body := x.Calls[0].In.Body; !reflect.DeepEqual(body, search.RelatedRequest{Text: "Ship it now?", ExcludeIssue: "DSP-1"}) {
		t.Errorf("body %#v, want the question of b2", body)
	}
	checks := got.DecisionBlockChecks
	if len(checks) != 2 || checks[0].Suggestions != answered || checks[1].BlockID != "b2" || len(checks[1].Suggestions.Related) != 1 || checks[1].Suggestions.Related[0].Owner.Key != "DSP-3" {
		t.Errorf("checks %+v", checks)
	}
	if a.DecisionBlockChecks[1].Suggestions.Search != "keywords_only" {
		t.Errorf("the caller's checks changed: %+v", a.DecisionBlockChecks[1].Suggestions)
	}
}

func issueRead(key, project, parent string, labels ...string) cmdtest.Reply {
	issue := map[string]any{"key": key, "project": project, "labels": labels, "parent": nil}
	if parent != "" {
		issue["parent"] = parent
	}
	return cmdtest.JSON(issue)
}

func TestLegionRunsPostedIssueReadsNothingWithoutCadenceAdvice(t *testing.T) {
	x := &cmdtest.Exec{}
	for name, c := range map[string]struct {
		tool  string
		issue string
		a     *advice.Advice
		reply bool
	}{
		"two posts":    {"dispatch_message", "DSP-1", &advice.Advice{IssueStatus: "todo", SessionWritesSinceHuman: intOf(2)}, false},
		"no issue":     {"dispatch_message", "", &advice.Advice{IssueStatus: "todo", SessionWritesSinceHuman: intOf(4)}, false},
		"an ask reply": {"dispatch_comment", "DSP-1", &advice.Advice{IssueStatus: "todo", SessionWritesSinceHuman: intOf(4)}, true},
		"an update":    {"dispatch_issue_update", "DSP-1", &advice.Advice{IssueStatus: "todo", SessionWritesSinceHuman: intOf(4)}, false},
		"no advice":    {"dispatch_message", "DSP-1", nil, false},
	} {
		if advice.LegionRunsPostedIssue(context.Background(), x, "read-advice-issue", advice.Post{Tool: c.tool, Issue: c.issue, AskReply: c.reply}, c.a) {
			t.Errorf("%s: true, want false", name)
		}
	}
	if len(x.Calls) != 0 {
		t.Errorf("steps %q, want none", x.Names())
	}
}

func TestLegionRunsPostedIssueTakesTheServersAnswer(t *testing.T) {
	x := &cmdtest.Exec{}
	post := advice.Post{Tool: "dispatch_ask", Issue: "DSP-1"}
	for _, managed := range []bool{true, false} {
		a := &advice.Advice{IssueStatus: "todo", SessionWritesSinceHuman: intOf(3), LegionManagedStatus: &managed}
		if got := advice.LegionRunsPostedIssue(context.Background(), x, "read-advice-issue", post, a); got != managed {
			t.Errorf("legion_managed_status %t gave %t", managed, got)
		}
	}
	if len(x.Calls) != 0 {
		t.Errorf("steps %q, want none", x.Names())
	}
}

func TestLegionRunsPostedIssueReadsTheParentsUntilALegionLabel(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"read-advice-issue": {
		issueRead("DSP-3", "DSP", "DSP-2", "bug"),
		issueRead("DSP-2", "DSP", "DSP-1", "Legion"),
	}}}
	a := &advice.Advice{IssueStatus: "todo", SessionWritesSinceHuman: intOf(3)}
	if !advice.LegionRunsPostedIssue(context.Background(), x, "read-advice-issue", advice.Post{Tool: "dispatch_message", Issue: "DSP-3"}, a) {
		t.Errorf("false, want true from the parent's label")
	}
	if len(x.Calls) != 2 {
		t.Fatalf("steps %q, want two reads", x.Names())
	}
	for i, key := range []string{"DSP-3", "DSP-2"} {
		in := x.Calls[i].In
		if !reflect.DeepEqual(in.Path, map[string]string{"key": key}) || !reflect.DeepEqual(in.Query, url.Values{"exclude": {"artifacts"}}) || in.Body != nil {
			t.Errorf("read %d: %+v, want key %s and exclude=artifacts", i, in, key)
		}
	}
}

func TestLegionRunsPostedIssueStopsAtTheTopAnotherProjectALoopOrAFailure(t *testing.T) {
	a := &advice.Advice{IssueStatus: "todo", SessionWritesSinceHuman: intOf(3)}
	post := advice.Post{Tool: "dispatch_message", Issue: "DSP-3"}
	for name, c := range map[string]struct {
		replies []cmdtest.Reply
		reads   int
	}{
		"top":           {[]cmdtest.Reply{issueRead("DSP-3", "DSP", "")}, 1},
		"other project": {[]cmdtest.Reply{issueRead("DSP-3", "DSP", "OPS-1"), issueRead("OPS-1", "OPS", "", "legion")}, 2},
		"loop":          {[]cmdtest.Reply{issueRead("DSP-3", "DSP", "DSP-2"), issueRead("DSP-2", "DSP", "DSP-3")}, 2},
		"failure":       {[]cmdtest.Reply{issueRead("DSP-3", "DSP", "DSP-2"), {Err: errors.New("503")}}, 2},
	} {
		x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"read-advice-issue": c.replies}}
		if advice.LegionRunsPostedIssue(context.Background(), x, "read-advice-issue", post, a) {
			t.Errorf("%s: true, want false", name)
		}
		if len(x.Calls) != c.reads {
			t.Errorf("%s: steps %q, want %d reads", name, x.Names(), c.reads)
		}
	}
}
