//go:build testhooks

package issues_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

const hiddenGoal = "hidden-goal"

var storedAgainstInherited = `
	with recursive ` + refs.IssueChainTerm("walked", "issues i") + `, ` + refs.IssueRepoTermsOn("walked") + `, ` +
	refs.IssueComponentOwnerTerms(refs.IssueComponentChainOn("walked"), true) + `, given as (
		select array_agg(key) as keys from issues
	), inherited as materialized (
		select v.* from given cross join lateral dispatch_issue_inherited_values(given.keys, null) v
	), stored as materialized (
		select i.key, r.priority, r.priority_source, r.repo, r.repo_too_deep, r.component_owner,
		       (select source.key from issues source where source.key = r.priority_source) as shown_source,
		       array(select m.priority_id from priority_members m ` + core.PriorityMembersLiveForTest + `
		             where m.issue_key = i.key and m.own order by m.priority_id collate "C") as ids,
		       array(select m.priority_id from priority_members m ` + core.PriorityMembersLiveForTest + `
		             where m.issue_key = i.key and m.inherited order by m.priority_id collate "C") as inherited,
		       coalesce((select max(t.seq) from priority_tuples t
		             where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority' and t.from_id = i.key), 0) as revision
		from issues i left join issue_resolved r on r.issue_key = i.key
	)
	select current_user::text, count(*),
	       count(*) filter (where s.component_owner <> s.key),
	       count(*) filter (where (s.repo, s.repo_too_deep, s.component_owner) is distinct from (walk.owned, walk.too_deep, owner.owner_key)),
	       count(*) filter (where s.priority_source is not null and s.shown_source is null),
	       count(*) filter (where s.inherited @> array['` + hiddenGoal + `']),
	       count(*) filter (where v.issue_key is null
	           or (s.priority, s.shown_source, s.ids, s.revision, s.inherited)
	              is distinct from (v.priority, v.priority_source, v.ids, v.revision, v.inherited)),
	       coalesce((array_agg(s.key || ': stored ' || to_jsonb(s) || ', inherited ' || coalesce(to_jsonb(v)::text, 'none')) filter (where v.issue_key is null
	           or (s.priority, s.shown_source, s.ids, s.revision, s.inherited)
	              is distinct from (v.priority, v.priority_source, v.ids, v.revision, v.inherited)))[1:5], '{}')
	from stored s left join inherited v on v.issue_key = s.key
	left join repo walk on walk.key = s.key left join comp_owner owner on owner.key = s.key collate "C"`

// TestAnIssueListsStoredValuesAreThoseALimitedCallerInherits holds what GET /api/v1/issues reads from
// issue_resolved, priority_members and priority_tuples to what dispatch_issue_inherited_values gives a
// caller who may not see an issue above. A stored source that the caller may not see counts as none,
// since projectIssueSummaries takes it out of the answer. It holds the stored repository and component
// owner to the caller's own climb, which ends below a hidden issue. The writes run as requests, one of them by the
// limited caller above a hidden issue, so the triggers that fill the tables pass issues their writer
// may not see.
func TestAnIssueListsStoredValuesAreThoseALimitedCallerInherits(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(t.Context(), database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
	reader := core.WithRequestViewerForTest(api.ServerRequestContextForTest(mounted.Served, t.Context()), model.BrowserActor(corpus.Outsider))
	readable := 0
	compare := func(when string, inheritsGoal bool) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from issues where project_key <> $1`, corpus.PrivateProject).Scan(&readable); err != nil {
			t.Fatalf("count the readable issues: %v", err)
		}
		var role string
		var compared, inheritedComponents, walkDifferences, hiddenPriority, hiddenGoals, differences int
		var first []string
		if err := api.ServerDepsForTest(mounted.Served).Store.Pool.QueryRow(reader, storedAgainstInherited).Scan(&role, &compared, &inheritedComponents, &walkDifferences, &hiddenPriority, &hiddenGoals, &differences, &first); err != nil {
			t.Fatalf("%s: compare the stored values with the inherited ones: %v", when, err)
		}
		t.Logf("%s, as %s for %s: %d issues compared, %d take a priority from a hidden issue and %d its goal, %d differ; %d take their components from above, %d differ from the caller's climb",
			when, role, corpus.Outsider, compared, hiddenPriority, hiddenGoals, differences, inheritedComponents, walkDifferences)
		if walkDifferences != 0 {
			t.Errorf("%s: the stored repository or component owner of %d issues is not the one the caller's climb finds", when, walkDifferences)
		}
		if role != store.RequestRole || compared != readable || hiddenPriority == 0 || (hiddenGoals > 0) != inheritsGoal {
			t.Errorf("%s: read %d issues as %s, %d with a hidden issue's priority and %d with its goal; want %d as %s, some with its priority, and with its goal: %t",
				when, compared, role, hiddenPriority, hiddenGoals, readable, store.RequestRole, inheritsGoal)
		}
		if differences != 0 {
			t.Errorf("%s: %d issues differ, among them %v", when, differences, first)
		}
	}
	patch := func(login, key string, body map[string]any) {
		t.Helper()
		apitest.RequireTaken(t, "patch "+key+" as "+login, apitest.DispatchRequest(t, mounted.Handler, http.MethodPatch, "/api/v1/issues/"+key, body, login), http.StatusOK)
	}
	create := func(login string, body map[string]any) string {
		t.Helper()
		body["project"], body["force"] = corpus.PublicProject, true
		return apitest.CreateAdvancingIssue(t, mounted.Handler, body, login).Key
	}

	compare("as seeded", false)
	patch(corpus.Member, corpus.HiddenMiddle, map[string]any{"status": "todo"})
	patch(corpus.Outsider, corpus.PriorityTop, map[string]any{"status": "todo"})
	patch(corpus.Outsider, corpus.VisibleGrandchild, map[string]any{"status": "todo"})
	apitest.CreateTestPriority(t, mounted.Handler, map[string]any{"id": hiddenGoal, "title": "The hidden issue's own goal"}, corpus.Member)
	patch(corpus.Member, corpus.HiddenMiddle, map[string]any{"priority": 1, "advances": []string{hiddenGoal}})
	compare("after a member gave a hidden issue a priority and a goal", true)

	apitest.CreateTestPriority(t, mounted.Handler, map[string]any{"id": "visible-goal", "title": "A goal above the hidden issue"}, corpus.Outsider)
	patch(corpus.Outsider, corpus.PriorityTop, map[string]any{"priority": 2, "advances": []string{"access-01", "visible-goal"}})
	child := create(corpus.Outsider, map[string]any{"title": "Below what the caller sees", "parent": corpus.VisibleGrandchild})
	create(corpus.Outsider, map[string]any{"title": "States the hidden goal again", "parent": child, "advances": []string{hiddenGoal}})
	compare("after the limited caller wrote above and below a hidden issue", true)
	var throughHidden int
	if err := database.Pool.QueryRow(t.Context(), `
		with recursive below as (
			select key, project_key = $2 as hidden from issues where parent_key = $1
			union all
			select c.key, b.hidden or c.project_key = $2 from below b join issues c on c.parent_key = b.key
		)
		select count(*) from below b join priority_members m on m.issue_key = b.key and m.priority_id = 'visible-goal' and m.inherited
		join issues i on i.key = b.key where b.hidden and i.project_key <> $2`, corpus.PriorityTop, corpus.PrivateProject).Scan(&throughHidden); err != nil {
		t.Fatalf("count the issues that take the limited caller's goal through a hidden issue: %v", err)
	}
	if throughHidden == 0 {
		t.Error("no visible issue takes the goal the limited caller wrote through a hidden issue, so its write passed none")
	}

	const hiddenRepo, visibleRepo = "hidden-org/hidden-repo", "visible-org/visible-repo"
	stated := func(repo, reason string) map[string]any {
		return map[string]any{"repo": repo, "components": map[string]any{"mode": "none", "reason": reason}}
	}
	patch(corpus.Member, corpus.HiddenMiddle, stated(hiddenRepo, "Known to the hidden project alone"))
	patch(corpus.Member, corpus.HiddenLink, map[string]any{"status": "todo"})
	patch(corpus.Member, corpus.HiddenLink, map[string]any{"repo": nil})
	patch(corpus.Outsider, corpus.PriorityTop, stated(visibleRepo, "Stated above the hidden issue"))
	beside := create(corpus.Outsider, map[string]any{"title": "In the project of what states them", "parent": corpus.PriorityTop})
	compare("after a hidden issue and one above a hidden issue stated a repository and components", true)
	for _, row := range []struct{ what, key, repo, owner string }{
		{"the hidden issue that states them", corpus.HiddenMiddle, hiddenRepo, corpus.HiddenMiddle},
		{"the visible issue below it", corpus.VisibleChild, "", ""},
		{"the visible issue at the top that states them", corpus.PriorityTop, visibleRepo, corpus.PriorityTop},
		{"the hidden issue below that", corpus.HiddenLink, "", ""},
		{"the visible issue below the hidden one between", corpus.BelowHiddenLink, "", ""},
		{"a visible issue of the top's project", beside, visibleRepo, corpus.PriorityTop},
	} {
		var repo, owner string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(repo, ''), coalesce(component_owner, '') from issue_resolved where issue_key = $1`, row.key).Scan(&repo, &owner); err != nil {
			t.Fatalf("read the stored values of %s: %v", row.key, err)
		}
		if repo != row.repo || owner != row.owner {
			t.Errorf("%s, %s, stores the repository %q and the component owner %q, want %q and %q", row.what, row.key, repo, owner, row.repo, row.owner)
		}
	}

	patch(corpus.Member, corpus.HiddenMiddle, map[string]any{"priority": nil, "advances": []string{}})
	compare("after a member took both from the hidden issue", false)
}

// TestAV1ListHidesTheKeysOfAHiddenProjectAlone holds the blockers GET /api/v1/issues names to the rule of
// access.IssueKeyHiddenClause. A present blocker is an issue, by a foreign key. A past one is a key of an
// event, so it can name an issue, or a project, that is gone: the reader sees such a key unless it names a
// project he may not read.
func TestAV1ListHidesTheKeysOfAHiddenProjectAlone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Hidden blocker", nil)
	shown := rig.Issue(t, apitest.BrokerTestProject, "Visible blocker", nil)
	waiting := rig.Issue(t, apitest.BrokerTestProject, "Waits for both", map[string]any{"blocked_by": []string{hidden, shown}})
	const goneIssue, goneProject = apitest.PrivateTestProject + "-999999", "GONE-7"
	apitest.SeedExec(t, rig.Database, "name two issues that are gone", `
		update events set payload = jsonb_set(payload, '{blocked_by}', to_jsonb($2::text[])) where issue_key = $1 and type = 'issue.created'`,
		waiting, []string{hidden, shown, goneIssue, goneProject})
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	rig.MakePrivate(t)

	list := "/api/v1/issues?project=" + apitest.BrokerTestProject
	for _, read := range []struct {
		login, path string
		want        []string
	}{
		{"bob", list, []string{shown}},
		{"bob", list + "&limit=20", []string{shown}},
		{apitest.BrokerTestPerson, list, []string{hidden, shown}},
		{"bob", testserver.WithAsOf(t, list, cut), []string{shown, goneProject}},
		{"bob", testserver.WithAsOf(t, list+"&limit=20", cut), []string{shown, goneProject}},
		{apitest.BrokerTestPerson, testserver.WithAsOf(t, list, cut), []string{hidden, goneIssue, shown, goneProject}},
	} {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, read.path, nil, read.login)
		apitest.RequireTaken(t, "list the issue that waits", response, http.StatusOK)
		var rows []displaymodel.IssueSummary
		if strings.Contains(read.path, "limit=") {
			rows = apitest.DecodeBody[displaymodel.IssueSummaryPage](t, response).Issues
		} else {
			rows = apitest.DecodeBody[[]displaymodel.IssueSummary](t, response)
		}
		at := slices.IndexFunc(rows, func(row displaymodel.IssueSummary) bool { return row.Key == waiting })
		if at < 0 {
			t.Fatalf("%s as %s lists no %s: %s", read.path, read.login, waiting, response.Body)
		}
		slices.Sort(read.want)
		for member, keys := range map[string][]string{"blocked_by": rows[at].BlockedBy, "needs": rows[at].Needs} {
			if got := slices.Sorted(slices.Values(keys)); !slices.Equal(got, read.want) {
				t.Errorf("%s as %s: %s = %v, want %v", read.path, read.login, member, got, read.want)
			}
		}
	}
}
