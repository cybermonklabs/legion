//go:build testhooks

package checks_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// requireNoSuchIssue holds the list to the code with which the address under the issue refuses the same
// caller about the same issue, and to what it answers about an issue that does not exist.
func requireNoSuchIssue(t *testing.T, issue, missing string, read func(path string) *httptest.ResponseRecorder) {
	t.Helper()
	old, listed, absent := read("/api/v2/issues/"+issue+"/checks"), read(resultsListPath(issue)), read(resultsListPath(missing))
	if listed.Code != old.Code || apitest.ResponseCode(t, listed) != apitest.ResponseCode(t, old) || !strings.Contains(listed.Body.String(), `"detail":"no issue `+issue+`"`) {
		t.Errorf("the list answers %d %s, want the code of the address under the issue, %d %s, and the words no issue %s", listed.Code, listed.Body, old.Code, old.Body, issue)
	}
	if absent.Code != listed.Code || strings.ReplaceAll(absent.Body.String(), missing, issue) != listed.Body.String() {
		t.Errorf("the list answers %d %s about an issue that is kept from the caller, and %d %s about one that does not exist", listed.Code, listed.Body, absent.Code, absent.Body)
	}
}

func TestATokenBoundToOneProjectIsRefusedTheResultsOfAnIssueOfAnother(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	rig.Issue(t, apitest.BrokerTestProject, "An issue of the token's project", nil)
	other := rig.Issue(t, apitest.PrivateTestProject, "An issue of another project", nil)
	rig.MakePrivate(t)
	requireNoSuchIssue(t, other, apitest.PrivateTestProject+"-999", func(path string) *httptest.ResponseRecorder {
		return rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
	})
}

func TestAPersonIsRefusedTheResultsOfAnIssueThatIsHiddenFromThem(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	hidden := f.Project(t, "HID")
	f.MakePrivate(t, "HID")
	requireNoSuchIssue(t, hidden, "HID-999", func(path string) *httptest.ResponseRecorder {
		response := f.Send(t, http.MethodGet, path, nil, apitest.AccessFull)
		if response.Code != http.StatusNotFound || apitest.ResponseCode(t, response) != "ISSUE_NOT_FOUND" {
			t.Errorf("GET %s as a person who does not see the project: %d %s, want 404 ISSUE_NOT_FOUND", path, response.Code, response.Body)
		}
		return response
	})
}

type sharedCheckRig struct {
	testserver.AccessFixture
	seen, hidden, first, hiddenLater, hiddenEarlier, last, plan string
}

func (r sharedCheckRig) every() []string {
	return []string{r.last, r.hiddenEarlier, r.hiddenLater, r.first}
}

func newSharedCheckRig(t *testing.T, options testserver.TestServerOptions) sharedCheckRig {
	t.Helper()
	f := testserver.NewAccessFixture(t, options)
	seen, hidden := f.Project(t, "SEEN"), f.Project(t, "HID")
	apitest.WantStatus(t, "list the restricted member", f.Send(t, http.MethodPut,
		"/api/v2/projects/SEEN/access/persons/"+apitest.AccessRestricted, nil, apitest.AccessOwner), http.StatusOK)
	apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+seen, "verification.md", siblingChecks)
	apitest.WantStatus(t, "file the hidden issue under the one that is seen", f.Send(t, http.MethodPatch,
		"/api/v2/issues/"+hidden, map[string]any{"parent": seen}, apitest.AccessOwner), http.StatusOK)
	record := func(issue string) string {
		t.Helper()
		return apitest.RecordBranchResultAsPerson(t, f.Handler, issue, apitest.AccessOwner, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)).ID
	}
	rig := sharedCheckRig{AccessFixture: f, seen: seen, hidden: hidden}
	rig.first, rig.hiddenLater, rig.hiddenEarlier, rig.last = record(seen), record(hidden), record(hidden), record(seen)
	replace := func(later, earlier string) {
		t.Helper()
		apitest.SeedExec(t, f.Database, "say that one result replaced another", `
			insert into check_result_supersessions (earlier_result_id, later_result_id, reason, recorded_by, earlier_context, later_context)
			values ($1, $2, 'The second run repeats the first.', '{"kind":"user","id":"alice"}',
				'{"branch":"main","environment":"one"}', '{"branch":"main","environment":"two"}')`, earlier, later)
	}
	replace(rig.hiddenLater, rig.first)
	replace(rig.last, rig.hiddenEarlier)
	rig.plan = writeReviewPlan(t, f.Handler, "HID", hidden, apitest.AccessOwner)
	f.MakePrivate(t, "HID")
	return rig
}

func TestTheResultsListCountsOnlyWhatARestrictedMemberSees(t *testing.T) {
	t.Parallel()
	f := newSharedCheckRig(t, testserver.TestServerOptions{})
	seen, first, hiddenLater, hiddenEarlier, last := f.seen, f.first, f.hiddenLater, f.hiddenEarlier, f.last

	read := func(login string, parameters ...string) resultsList {
		t.Helper()
		return readResultsList(t, f.Send(t, http.MethodGet, resultsListPath(seen, parameters...), nil, login))
	}
	everything := read(apitest.AccessOwner)
	if !slices.Equal(everything.ids(), []string{last, hiddenEarlier, hiddenLater, first}) || everything.Total != 4 ||
		everything.row(t, first)["superseded_by"] != hiddenLater || everything.row(t, last)["supersession"] == nil {
		t.Errorf("the owner reads %v of %d, want all four results and both replacements", everything.Items, everything.Total)
	}
	for _, parameters := range [][]string{nil, {"include", "standing"}} {
		part := read(apitest.AccessRestricted, parameters...)
		if !slices.Equal(part.ids(), []string{last, first}) || part.Total != 2 {
			t.Errorf("%v: the restricted member reads %v of %d, want the two results of the issue that they see", parameters, part.ids(), part.Total)
		}
		if part.row(t, first)["superseded_by"] != nil || part.row(t, last)["supersession"] != nil {
			t.Errorf("%v: a row names a result of the hidden issue: %v", parameters, part.Items)
		}
	}
	one := func(login, id string) *httptest.ResponseRecorder {
		return f.Send(t, http.MethodGet, "/api/v2/results/"+id, nil, login)
	}
	absent, kept := one(apitest.AccessRestricted, uuid.NewString()), one(apitest.AccessRestricted, hiddenLater)
	if apitest.RequireRefused(t, kept, http.StatusNotFound, "RESULT_NOT_FOUND"); kept.Body.String() != absent.Body.String() {
		t.Errorf("a result of the hidden issue answers %s, and one that does not exist %s", kept.Body, absent.Body)
	}
	for _, login := range []string{apitest.AccessOwner, apitest.AccessRestricted} {
		for _, id := range []string{first, last} {
			row := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "read one result", one(login, id), http.StatusOK))
			if want := read(login).row(t, id); !reflect.DeepEqual(row, want) {
				t.Errorf("%s reads the result %s as\n\t%v\nwant its row of the list\n\t%v", login, id, row, want)
			}
		}
	}
	requireSameResults(t, "the restricted member's list", read(apitest.AccessRestricted, "include", "standing"),
		resultsOfChecks(t, f.Send(t, http.MethodGet, "/api/v2/issues/"+seen+"/checks", nil, apitest.AccessRestricted)))
	if whole := read(apitest.AccessRestricted, "limit", "2"); !slices.Equal(whole.ids(), []string{last, first}) || whole.Next != nil {
		t.Errorf("a page of two holds %v and the next page %v, want the two rows of the member's list and no next page", whole.ids(), whole.Next)
	}
	newest, ownersNewest := read(apitest.AccessRestricted, "limit", "1"), read(apitest.AccessOwner, "limit", "1")
	if !slices.Equal(newest.ids(), []string{last}) || newest.Next == nil || ownersNewest.Next == nil || *newest.Next != *ownersNewest.Next {
		t.Fatalf("a page of one holds %v and names %v, want %s and the place of that row, as the owner reads it: %v", newest.ids(), newest.Next, last, ownersNewest.Next)
	}
	if oldest := readResultsList(t, f.Send(t, http.MethodGet, *newest.Next, nil, apitest.AccessRestricted)); !slices.Equal(oldest.ids(), []string{first}) || oldest.Next != nil || oldest.Total != 2 {
		t.Errorf("the page after it holds %v of %d and the next page %v, want %s of 2 and no next page", oldest.ids(), oldest.Total, oldest.Next, first)
	}
	if count := read(apitest.AccessRestricted, "limit", "0"); count.Total != 2 || len(count.Items) != 0 {
		t.Errorf("the count alone answers %d with %d rows, want 2 with none", count.Total, len(count.Items))
	}
	var stored int
	if err := f.Database.Pool.QueryRow(context.Background(), `select count(*) from check_results`).Scan(&stored); err != nil || stored != 4 {
		t.Fatalf("the store holds %d results (%v), want 4", stored, err)
	}
}

// The plan of an issue beneath counts too: it decides whether that issue's result of an absent job counts.
func TestTheStandingIsRefusedAlikeWhereThePlanOfAnIssueBeneathCannotBeRead(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	f := newSharedCheckRig(t, testserver.TestServerOptions{Logger: logger})
	apitest.SeedExec(t, f.Database, "the reviewer's result of an absent job",
		`update check_results set ci_absent = true, role = 'reviewer' where id = $1::uuid`, f.hiddenLater)
	standing := func(login string) *httptest.ResponseRecorder {
		return f.Send(t, http.MethodGet, resultsListPath(f.seen, "include", "standing"), nil, login)
	}
	for _, login := range []string{apitest.AccessOwner, apitest.AccessRestricted} {
		apitest.WantStatus(t, "with a plan that can be read, as "+login, standing(login), http.StatusOK)
	}
	for _, fault := range storedPlanFaults {
		apitest.SeedExec(t, f.Database, fault.name, fault.statement, f.plan)
		var first string
		for _, login := range []string{apitest.AccessOwner, apitest.AccessRestricted} {
			before := logged.Len()
			response := standing(login)
			apitest.RequireRefused(t, response, fault.status, fault.code)
			answer := response.Body.String()
			if first == "" {
				first = answer
			}
			if answer != first {
				t.Errorf("%s: %s reads %s, and the owner %s", fault.name, login, answer, first)
			}
			for _, named := range []string{f.hidden, f.plan, "Review the check."} {
				if strings.Contains(answer, named) {
					t.Errorf("%s: the answer to %s names %q: %s", fault.name, login, named, answer)
				}
			}
			if lines := logged.String()[before:]; strings.Count(lines, f.hidden) != 1 || strings.Contains(lines, "Review the check.") {
				t.Errorf("%s: the log says %q, want %s, the issue of the plan, once and no word of the plan", fault.name, lines, f.hidden)
			}
		}
	}
}

func TestTheResultsListReadsTheRowsOfTheResultsAndNoPlan(t *testing.T) {
	t.Parallel()
	f := newSharedCheckRig(t, testserver.TestServerOptions{})
	apitest.SeedExec(t, f.Database, "the reviewer's result of an absent job",
		`update check_results set ci_absent = true, role = 'reviewer' where id = $1::uuid`, f.hiddenLater)
	for _, fault := range storedPlanFaults {
		apitest.SeedExec(t, f.Database, fault.name, fault.statement, f.plan)
		for login, sees := range map[string][]string{apitest.AccessOwner: f.every(), apitest.AccessRestricted: {f.last, f.first}} {
			get := func(path string) *httptest.ResponseRecorder { return f.Send(t, http.MethodGet, path, nil, login) }
			if list := readResultsList(t, get(resultsListPath(f.seen))); !slices.Equal(list.ids(), sees) || list.Total != len(sees) {
				t.Errorf("%s: %s reads the list %v of %d, want %v", fault.name, login, list.ids(), list.Total, sees)
			}
			if count := readResultsList(t, get(resultsListPath(f.seen, "limit", "0"))); count.Total != len(sees) {
				t.Errorf("%s: %s reads the count %d, want %d", fault.name, login, count.Total, len(sees))
			}
			for _, id := range f.every() {
				one := get("/api/v2/results/" + id)
				if slices.Contains(sees, id) {
					apitest.WantStatus(t, fault.name+": read one result as "+login, one, http.StatusOK)
				} else {
					apitest.RequireRefused(t, one, http.StatusNotFound, "RESULT_NOT_FOUND")
				}
			}
		}
	}
}

func TestTheResultsListDoesNotMixOldAccessWithNewResults(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	issue := f.Project(t, "SNAP")
	apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+issue, "verification.md", siblingChecks)
	record := func() string {
		return apitest.RecordBranchResultAsPerson(t, f.Handler, issue, apitest.AccessOwner, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)).ID
	}
	first := record()
	commits := storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")
	reader, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, f.Database, commits)})
	read := func(login string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, reader, http.MethodGet, resultsListPath(issue), nil, login)
	}
	if before := readResultsList(t, read(apitest.AccessFull)); !slices.Equal(before.ids(), []string{first}) {
		t.Fatalf("the list answers %v while the project is public, want %s", before.ids(), first)
	}
	var second string
	commits.Arm(func() {
		second = record()
		f.MakePrivate(t, "SNAP")
	})
	answer := read(apitest.AccessFull)
	if !commits.Fired() || second == "" {
		t.Fatal("no new result landed while the request read project access")
	}
	if answer.Code != http.StatusNotFound || apitest.ResponseCode(t, answer) != "ISSUE_NOT_FOUND" {
		t.Errorf("the list answers %d %s, want 404 ISSUE_NOT_FOUND", answer.Code, answer.Body)
	}
	if owned := readResultsList(t, read(apitest.AccessOwner)); !slices.Equal(owned.ids(), []string{second, first}) {
		t.Errorf("the owner reads %v, want both results", owned.ids())
	}
}
