//go:build testhooks

package issuelists_test

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type listedDeliveryRank struct {
	deliveryrank.OrderEntry
	SortKey      string                      `json:"sort_key"`
	StackLending []deliveryrank.StackLending `json:"stack_lending"`
}

type deliveryRankedIssue struct {
	Key          string              `json:"key"`
	Eligible     bool                `json:"eligible"`
	OpenAsks     int                 `json:"open_asks"`
	DeliveryRank *listedDeliveryRank `json:"delivery_rank"`
}

type deliveryRankedList struct {
	Items  []deliveryRankedIssue `json:"items"`
	Total  *int                  `json:"total"`
	Next   *string               `json:"next"`
	ReadAt *time.Time            `json:"read_at"`
}

func (list deliveryRankedList) keys() []string {
	keys := make([]string, len(list.Items))
	for index, item := range list.Items {
		keys[index] = item.Key
	}
	return keys
}

type deliveryRankPost struct {
	Order        []deliveryrank.OrderEntry   `json:"order"`
	StackLending []deliveryrank.StackLending `json:"stack_lending"`
	ReadAt       time.Time                   `json:"read_at"`
}

type rankReader struct {
	name string
	send func(t *testing.T, method, target string, body any) *httptest.ResponseRecorder
}

func (reader rankReader) list(t *testing.T, target string) (deliveryRankedList, string) {
	t.Helper()
	response := reader.send(t, http.MethodGet, target, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	list := apitest.DecodeBody[deliveryRankedList](t, response)
	if list.Total == nil || list.ReadAt == nil || list.ReadAt.IsZero() {
		t.Fatalf("GET %s states no total or no read_at: %s", target, response.Body.String())
	}
	for index, item := range list.Items {
		if item.DeliveryRank == nil {
			t.Fatalf("GET %s: %s has no delivery_rank: %s", target, item.Key, response.Body.String())
		}
		list.Items[index].DeliveryRank.Issue = item.Key
	}
	return list, response.Body.String()
}

func (reader rankReader) post(t *testing.T, keys []string) deliveryRankPost {
	t.Helper()
	response := reader.send(t, http.MethodPost, "/api/v2/delivery-rank", map[string]any{"issues": keys})
	if response.Code != http.StatusOK {
		t.Fatalf("POST /api/v2/delivery-rank for %v: status=%d body=%s", keys, response.Code, response.Body.String())
	}
	return apitest.DecodeStrict[deliveryRankPost](t, response)
}

type rankedIssues struct {
	foot, done, lowest, middle, top, shared, waiting, active, lent, plain string
	hiddenLender, hiddenDone                                              string
}

const (
	hiddenLenderTitle = "Concealed rank lender"
	hiddenDoneTitle   = "Concealed done dependent"
	hiddenPullRequest = 8123
)

func seedRankedIssues(t *testing.T, rig *testserver.PrivateProjectRig) rankedIssues {
	t.Helper()
	const here, there, private = apitest.BrokerTestProject, apitest.LegionOtherProject, apitest.PrivateTestProject
	rig.CreateProject(t, there)
	waitsOn := func(keys ...string) map[string]any { return map[string]any{"blocked_by": keys} }
	var made rankedIssues
	made.foot = rig.Issue(t, here, "Blocks a done issue", nil)
	made.done = rig.Issue(t, here, "Done", waitsOn(made.foot))
	made.lowest = rig.Issue(t, there, "Two links down", nil)
	made.middle = rig.Issue(t, here, "One link down", waitsOn(made.lowest))
	made.top = rig.Issue(t, there, "Lends down a chain", waitsOn(made.middle))
	made.waiting = rig.Issue(t, here, "Takes the second turn", nil)
	made.active = rig.Issue(t, here, "Takes the first turn", nil)
	made.shared = rig.Issue(t, there, "Lends to two", waitsOn(made.waiting, made.active))
	made.lent = rig.Issue(t, here, "Borrows from a concealed issue", nil)
	made.plain = rig.Issue(t, there, "Ranks by itself", nil)
	made.hiddenLender = rig.Issue(t, private, hiddenLenderTitle, waitsOn(made.lent))
	made.hiddenDone = rig.Issue(t, private, hiddenDoneTitle, waitsOn(made.lent))
	for key, rank := range map[string]string{
		made.hiddenLender: "a", made.top: "c", made.shared: "h", made.plain: "m", made.lent: "t", made.waiting: "u",
		made.active: "v", made.foot: "w", made.middle: "x", made.lowest: "y", made.done: "z", made.hiddenDone: "zz",
	} {
		apitest.SetBoardRank(t, rig.Database, key, rank)
	}
	apitest.SeedExec(t, rig.Database, "the statuses", `
		update issues set status = case when key = any($1) then 'done' when key = $2 then 'in_progress' else 'todo' end,
		                  closed_at = case when key = any($1) then now() end`,
		[]string{made.done, made.hiddenDone}, made.active)
	apitest.SeedExec(t, rig.Database, "the stack lending", `
		insert into merge_window_stack_lending (repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at) values
		  ('acme/widgets', 1, $1, 2, $2, 7, 'main', '2026-12-08T13:00:00Z'),
		  ('acme/widgets', 3, $1, 4, $3, 7, 'main', '2026-12-08T13:00:00Z'),
		  ('acme/widgets', 5, $1, $5, $4, 7, 'main', '2026-12-08T13:00:00Z')`,
		made.plain, made.waiting, made.shared, made.hiddenLender, hiddenPullRequest)
	rig.MakePrivate(t)
	return made
}

// TestTheV2IssueListInDeliveryRankIsTheOrderOfTheDeliveryRankRead holds sort=delivery_rank to
// POST /api/v2/delivery-rank for the same issues and the same caller: the order, and the reason of each
// rank. A caller who does not see an issue reads neither it nor a rank that it lends, and a list that
// leaves an issue out still holds the ranks that it lends. Lists of a part of the keys each merge into
// the whole list by sort_key.
func TestTheV2IssueListInDeliveryRankIsTheOrderOfTheDeliveryRankRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	made := seedRankedIssues(t, rig)
	const stranger, limited = "bob@example.com", "carol@example.com"
	apitest.SeedExec(t, rig.Database, "the member kinds", `
		insert into people (email, member_kind) values ($1, 'full'), ($2, 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind`, stranger, limited)
	tx, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, _, err := access.AddPrincipal(t.Context(), tx, rig.Deps.Events, apitest.BrokerTestProject, access.PrincipalPerson, limited,
		model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}); err != nil {
		t.Fatalf("give the limited member one project: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	person := func(login string) func(*testing.T, string, string, any) *httptest.ResponseRecorder {
		return func(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, method, target, body, login)
		}
	}
	credential := func(token string) func(*testing.T, string, string, any) *httptest.ResponseRecorder {
		return func(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
			return rig.Send(t, token, method, target, body)
		}
	}
	everything := []string{
		made.hiddenLender, made.lent, made.top, made.middle, made.lowest, made.active, made.shared, made.waiting, made.plain, made.foot, made.done, made.hiddenDone,
	}
	public := []string{
		made.top, made.middle, made.lowest, made.active, made.shared, made.waiting, made.plain, made.lent, made.foot, made.done,
	}
	here := "/api/v2/projects/" + apitest.BrokerTestProject + "/issues"
	for _, reader := range []struct {
		rankReader
		sees        []string
		readsHidden bool
	}{
		{rankReader{"the owner of the private project", person(apitest.BrokerTestPerson)}, everything, true},
		{rankReader{"a member who does not see it", person(stranger)}, public, false},
		{rankReader{"a limited member with one project", person(limited)}, []string{made.lent, made.waiting, made.active, made.foot, made.middle, made.done}, false},
		{rankReader{"the owner's token for one public project", credential(apitest.ScopedToken)}, public, false},
		{rankReader{"the owner's token for the private project", credential(apitest.NamingToken)}, everything, true},
	} {
		t.Run(reader.name, func(t *testing.T) {
			whole, _ := reader.list(t, "/api/v2/issues?sort=delivery_rank&limit=250")
			if got := whole.keys(); !slices.Equal(got, reader.sees) {
				t.Fatalf("the order is %v, want %v", got, reader.sees)
			}
			named := url.Values{"key": {made.lowest, made.foot, made.lent, made.plain, made.hiddenLender, apitest.MissingIssue}}.Encode()
			targets := []string{
				"/api/v2/issues", "/api/v2/issues?project=" + apitest.BrokerTestProject,
				"/api/v2/issues?project=" + apitest.BrokerTestProject + "&project=" + apitest.LegionOtherProject,
				"/api/v2/issues?status=todo", "/api/v2/issues?" + named, "/api/v2/issues?" + named + "&status=todo&include=steps",
				"/api/v2/issues?priority=0&priority=1&priority=2&priority=3&priority=none&open=true",
			}
			if reader.name != "the owner's token for the private project" {
				targets = append(targets, here, here+"?status=todo&status=in_progress")
			}
			for _, target := range targets {
				matching := apitest.DecodeV2IssueListPage(t, reader.send(t, http.MethodGet, apitest.WithQuery(target, "limit=20"), nil))
				keys := make([]string, len(matching.Items))
				for index, item := range matching.Items {
					keys[index] = item.Key
				}
				if len(keys) < 2 {
					t.Fatalf("GET %s lists %v, too few issues to have an order", target, keys)
				}
				posted := reader.post(t, keys)
				for _, sort := range []string{"delivery_rank", "-delivery_rank"} {
					list, body := reader.list(t, apitest.WithQuery(target, "limit=20&sort="+sort))
					want := slices.Clone(posted.Order)
					if sort[0] == '-' {
						slices.Reverse(want)
					}
					requireRanks(t, target+" in "+sort, list, want, posted.StackLending)
					if reader.readsHidden {
						continue
					}
					for _, secret := range []string{made.hiddenLender, made.hiddenDone, apitest.PrivateTestProject, hiddenLenderTitle, hiddenDoneTitle, fmt.Sprintf(`"number":%d`, hiddenPullRequest)} {
						if strings.Contains(body, secret) {
							t.Errorf("GET %s in %s exposes %q: %s", target, sort, secret, body)
						}
					}
				}
			}
			var merged []deliveryRankedIssue
			for part := range slices.Chunk(slices.Sorted(slices.Values(reader.sees)), 2) {
				list, _ := reader.list(t, "/api/v2/issues?sort=delivery_rank&"+url.Values{"key": part}.Encode())
				merged = append(merged, list.Items...)
			}
			slices.SortFunc(merged, func(a, b deliveryRankedIssue) int {
				return strings.Compare(a.DeliveryRank.SortKey, b.DeliveryRank.SortKey)
			})
			if !reflect.DeepEqual(merged, whole.Items) {
				t.Errorf("the lists of two keys each merge by sort_key into %v, want %v with the same ranks", deliveryRankedList{Items: merged}.keys(), reader.sees)
			}
		})
	}
	stranded, _ := rankReader{send: person(limited)}.list(t, here+"?sort=delivery_rank")
	lending, _ := rankReader{send: person(stranger)}.list(t, here+"?sort=delivery_rank")
	for _, reads := range []struct {
		list deliveryRankedList
		want string
	}{{stranded, ""}, {lending, made.top}} {
		index := slices.Index(reads.list.keys(), made.middle)
		if index < 0 || reads.list.Items[index].DeliveryRank.RankSource != reads.want {
			t.Errorf("the list of one project ranks %s as %+v, want the rank of %q from the other project", made.middle, reads.list.Items[index].DeliveryRank, reads.want)
		}
	}
}

func requireRanks(t *testing.T, what string, list deliveryRankedList, order []deliveryrank.OrderEntry, lending []deliveryrank.StackLending) {
	t.Helper()
	if *list.Total != len(order) || len(list.Items) != len(order) {
		t.Fatalf("%s lists %v with the total %d, want %d issues", what, list.keys(), *list.Total, len(order))
	}
	for index, want := range order {
		got := list.Items[index].DeliveryRank
		if !reflect.DeepEqual(got.OrderEntry, want) {
			t.Errorf("%s: place %d holds %+v, want %+v", what, index, got.OrderEntry, want)
		}
		lent := []deliveryrank.StackLending{}
		for _, one := range lending {
			if one.Issue == want.Issue {
				lent = append(lent, one)
			}
		}
		if !reflect.DeepEqual(got.StackLending, lent) {
			t.Errorf("%s: %s has the stack lending %+v, want %+v", what, want.Issue, got.StackLending, lent)
		}
	}
}

// TestTheNextPagesInDeliveryRankReadTheWholeOrderOnce holds the pages of one and of two issues to the
// whole order, each issue once, also where the last issue of the first page changes its rank or leaves
// the list before the second page is read, and where the routes' holders filter the list.
func TestTheNextPagesInDeliveryRankReadTheWholeOrderOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	handler := newContinuationRig(t, database, testserver.RosterListenerURL(t, &apitest.FakeRoster{})).handler
	apitest.CreateTestProject(t, handler, "WALK")
	create := func(title string, fields map[string]any) string {
		t.Helper()
		body := map[string]any{"project": "WALK", "title": title, "labels": []string{"walked"}, "force": true}
		for name, value := range fields {
			body[name] = value
		}
		return apitest.CreateIssue(t, handler, body, "alice").Key
	}
	borrower := create("Borrows", nil)
	first, second, fifth, sixth := create("First", nil), create("Second", nil), create("Fifth", nil), create("Sixth", nil)
	lender := create("Lends", map[string]any{"blocked_by": []string{borrower}})
	apitest.SeedExec(t, database, "a route that nobody holds", `update issues set route = 'role:nobody'`)
	ranks := map[string]string{first: "b", second: "c", lender: "d", fifth: "e", sixth: "f", borrower: "y"}
	whole := []string{first, second, lender, borrower, fifth, sixth}
	reader := rankReader{send: func(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, method, target, body, "alice")
	}}
	for _, form := range []struct {
		filters string
		limit   int
	}{{"label=walked", 1}, {"label=walked", 2}, {"label=walked", 5}, {"label=walked&route_status=no_holder", 1}, {"label=walked&route_status=no_holder", 2}} {
		limit, read := form.limit, whole[form.limit-1]
		for _, change := range []struct {
			name string
			do   func(t *testing.T)
			rest []string
		}{
			{"nothing changes", func(*testing.T) {}, whole[limit:]},
			{"the last issue read moves to the front", func(t *testing.T) { apitest.SetBoardRank(t, database, read, "A") }, whole[limit:]},
			{"the last issue read moves to the end", func(t *testing.T) { apitest.SetBoardRank(t, database, read, "z") }, append(slices.Clone(whole[limit:]), read)},
			{"the last issue read leaves the list", func(t *testing.T) {
				apitest.SeedExec(t, database, read+" leaves", `update issues set labels = '{}' where key = $1`, read)
			}, whole[limit:]},
		} {
			t.Run(fmt.Sprintf("%d to a page of %s, %s", limit, form.filters, change.name), func(t *testing.T) {
				for key, rank := range ranks {
					apitest.SetBoardRank(t, database, key, rank)
				}
				apitest.SeedExec(t, database, "the labels", `update issues set labels = '{walked}'`)
				page, _ := reader.list(t, fmt.Sprintf("/api/v2/issues?%s&sort=delivery_rank&limit=%d", form.filters, limit))
				if got := page.keys(); !slices.Equal(got, whole[:limit]) || page.Next == nil {
					t.Fatalf("the first page holds %v with the next page %v, want %v and a next page", got, page.Next, whole[:limit])
				}
				change.do(t)
				var rest []string
				for page.Next != nil && len(rest) <= len(whole) {
					page, _ = reader.list(t, *page.Next)
					rest = append(rest, page.keys()...)
				}
				if !slices.Equal(rest, change.rest) {
					t.Errorf("the later pages hold %v, want %v", rest, change.rest)
				}
			})
		}
	}
	for key, rank := range ranks {
		apitest.SetBoardRank(t, database, key, rank)
	}
	apitest.SeedExec(t, database, "the labels", `update issues set labels = '{walked}'`)
	page, _ := reader.list(t, "/api/v2/issues?label=walked&sort=delivery_rank&limit=2&offset=3")
	if got := page.keys(); !slices.Equal(got, whole[3:5]) || page.Next == nil {
		t.Fatalf("the page at offset 3 holds %v with the next page %v, want %v and a next page", got, page.Next, whole[3:5])
	}
	if last, _ := reader.list(t, *page.Next); !slices.Equal(last.keys(), whole[5:]) || last.Next != nil {
		t.Errorf("the page behind it holds %v with the next page %v, want %v and none", last.keys(), last.Next, whole[5:])
	}
	for _, sort := range []string{"delivery_rank", "-delivery_rank"} {
		for _, form := range []string{
			fmt.Sprintf("limit=1&offset=%d", len(whole)),
			fmt.Sprintf("limit=1&offset=%d", math.MaxInt),
			fmt.Sprintf("limit=250&offset=%d", math.MaxInt),
			fmt.Sprintf("limit=250&offset=%d", math.MaxInt-207),
			fmt.Sprintf("route_status=no_holder&limit=1&offset=%d", math.MaxInt),
		} {
			t.Run("past the end, sort="+sort+"&"+form, func(t *testing.T) {
				past, body := reader.list(t, "/api/v2/issues?label=walked&sort="+sort+"&"+form)
				if len(past.Items) != 0 || *past.Total != len(whole) || past.Next != nil {
					t.Errorf("the page is %s, want no issue, no next page and the total %d", body, len(whole))
				}
			})
		}
	}
}

// TestTheV2IssueListInDeliveryRankRefusesWhatItCannotOrder holds the forms of the list that
// sort=delivery_rank does not take, and its bounds. A list past the bound is refused before any rank is
// read, and limit=0 still counts it.
func TestTheV2IssueListInDeliveryRankRefusesWhatItCannotOrder(t *testing.T) {
	t.Parallel()
	_, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	rig := newContinuationRig(t, database, "")
	const reader = "alice"
	const blocks = `insert into issue_links (issue_key, kind, target_key)
		select $1 || '-' || n, 'blocked_by', $1 || '-1' from generate_series(2, $2::int) n`
	seedNumberedIssues(t, database, "BULK", deliveryrank.MaxCandidates+1)
	seedNumberedIssues(t, database, "DEEP", deliveryrank.MaxClosure+2)
	apitest.SeedExec(t, database, "the dependents of DEEP-1", blocks, "DEEP", deliveryrank.MaxClosure+2)
	seedNumberedIssues(t, database, "LOOP", 2)
	apitest.SeedExec(t, database, "a cycle", `insert into issue_links (issue_key, kind, target_key) values ('LOOP-1', 'blocked_by', 'LOOP-2'), ('LOOP-2', 'blocked_by', 'LOOP-1')`)
	apitest.SeedExec(t, database, "statistics", `analyze issues, issue_links`)

	for _, refused := range []struct {
		target string
		code   apicode.Code
		want   string
	}{
		{"changed_after=0", apicode.InvalidQuery, "changed_after reads its page in the order of last_event_id, which takes no other sort"},
		{"continuation=true", apicode.InvalidQuery, "continuation=true keeps no list in the order of sort=delivery_rank, whose ranks each page reads anew: read the next page from the page's next"},
		{"project=BULK", apicode.CapExceeded, "the list that sort=delivery_rank orders is 1 over the 2000-item limit (2001/2000)"},
		{"key=DEEP-1", apicode.CapExceeded, "sort=delivery_rank orders a list on which at most 5000 issues wait: the dependency closure exceeds the delivery rank issue limit"},
		{"project=LOOP", apicode.CapExceeded, "sort=delivery_rank orders a list on which at most 5000 issues wait: the delivery rank dependency closure contains a cycle"},
	} {
		t.Run(refused.target, func(t *testing.T) {
			answer := rig.get(t, reader, "/api/v2/issues?sort=delivery_rank&"+refused.target)
			if refusal := apitest.RequireRefused(t, answer.resp, http.StatusBadRequest, refused.code.Name()); refusal.Error != refused.want {
				t.Errorf("%s is refused with %q, want %q", refused.target, refusal.Error, refused.want)
			}
			if reads := rankReads(answer); refused.target == "project=BULK" && reads != 0 {
				t.Errorf("a list past the bound sent %d rank reads, want none", reads)
			}
		})
	}

	within := rig.get(t, reader, "/api/v2/issues?sort=delivery_rank&project=BULK&status=todo&limit=1")
	if page := apitest.DecodeBody[deliveryRankedList](t, within.resp); within.resp.Code != http.StatusOK || page.Total == nil || *page.Total != deliveryrank.MaxCandidates || rankReads(within) != 1 {
		t.Errorf("a list at the bound: status=%d with %d rank reads, want its page, its total and one: %s", within.resp.Code, rankReads(within), within.resp.Body.String())
	}
	counted := rig.get(t, reader, "/api/v2/issues?sort=delivery_rank&project=BULK&limit=0")
	if page := apitest.DecodeV2IssueListPage(t, counted.resp); page.Total == nil || *page.Total != deliveryrank.MaxCandidates+1 || rankReads(counted) != 0 {
		t.Errorf("limit=0 past the bound answers %s with %d rank reads, want the total alone", counted.resp.Body.String(), rankReads(counted))
	}
	apitest.SeedExec(t, database, "one dependent fewer", `delete from issue_links where issue_key = 'DEEP-2'`)
	if shallower := rig.get(t, reader, "/api/v2/issues?sort=delivery_rank&key=DEEP-1"); shallower.resp.Code != http.StatusOK {
		t.Errorf("an issue on which %d issues wait: status=%d body=%s, want its rank", deliveryrank.MaxClosure, shallower.resp.Code, shallower.resp.Body.String())
	}
}

func seedNumberedIssues(t *testing.T, database *store.Store, project string, count int) {
	t.Helper()
	apitest.SeedExec(t, database, "the project "+project, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project)
	apitest.SeedExec(t, database, "the issues of "+project, `insert into issues (key, project_key, number, title, created_by, rank, status)
		select $1 || '-' || n, $1, n, 'Issue ' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0'), case when n = 1 then 'icebox' else 'todo' end
		from generate_series(1, $2::int) n`, project, count)
}

const rankReadTime = "select now()"

func rankReads(answer continuationAnswer) int {
	return countMatching(answer.statements, func(sql string) bool { return strings.TrimSpace(sql) == rankReadTime })
}

// TestEachOrderOfTheV2IssueListSendsItsOwnStatementsAlone holds each order to the statements of
// sort=created in the same run: a plain order sends as many and reads no rank. Only sort=delivery_rank
// reads the ranks, once, and it sends as many statements for one issue of a page as for a longer list,
// because it reads the whole list, the ranks and the page in one snapshot.
func TestEachOrderOfTheV2IssueListSendsItsOwnStatementsAlone(t *testing.T) {
	t.Parallel()
	_, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	rig := newContinuationRig(t, database, "")
	seedNumberedIssues(t, database, "COUNT", 3)
	seedNumberedIssues(t, database, "MORE", 9)
	read := func(project, sort string, limit int) continuationAnswer {
		t.Helper()
		target := fmt.Sprintf("/api/v2/issues?project=%s&sort=%s&limit=%d", project, sort, limit)
		rig.get(t, "alice", target)
		answer := rig.get(t, "alice", target)
		if answer.resp.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, answer.resp.Code, answer.resp.Body.String())
		}
		if snapshots := countMatching(answer.statements, isBeginStatement); snapshots != 1 {
			t.Errorf("GET %s read in %d transactions, want one", target, snapshots)
		}
		return answer
	}
	for _, limit := range []int{1, 250} {
		plain := len(read("COUNT", "created", limit).statements)
		for _, sort := range []string{"created", "status", "-status", "rank", "closed_at"} {
			answer := read("COUNT", sort, limit)
			if sent, ranks := len(answer.statements), rankReads(answer); sent != plain || ranks != 0 {
				t.Errorf("sort=%s with limit=%d sent %d statements with %d rank reads, want the %d of sort=created and none", sort, limit, sent, ranks, plain)
			}
		}
	}
	page := len(read("COUNT", "delivery_rank", 1).statements)
	for _, list := range []struct {
		project string
		limit   int
	}{{"COUNT", 1}, {"COUNT", 250}, {"MORE", 1}, {"MORE", 250}} {
		answer := read(list.project, "delivery_rank", list.limit)
		if sent, ranks := len(answer.statements), rankReads(answer); sent != page || ranks != 1 {
			t.Errorf("sort=delivery_rank of %s with limit=%d sent %d statements with %d rank reads, want the %d of a page of one issue and one", list.project, list.limit, sent, ranks, page)
		}
	}
}

// TestTheFirstReadyIssueInDeliveryRankIsTheNextIssue holds the choice of a project's next issue that one
// read of the list makes to the choice of three reads: the project's todo issues, its open asks, and the
// delivery rank of the issues that wait for neither a blocker nor an answer.
func TestTheFirstReadyIssueInDeliveryRankIsTheNextIssue(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, handler, "NEXT", "ELSE")
	create := func(project, title, rank, status string, blockedBy ...string) string {
		t.Helper()
		key := apitest.CreateIssue(t, handler, map[string]any{"project": project, "title": title, "blocked_by": blockedBy, "force": true}, "alice").Key
		apitest.SeedExec(t, database, "the place of "+key, `update issues set rank = $2, status = $3 where key = $1`, key, rank, status)
		return key
	}
	blocker := create("ELSE", "Is not finished", "zz", "todo")
	create("NEXT", "Waits for a blocker", "a", "todo", blocker)
	asked := create("NEXT", "Waits for an answer", "b", "todo")
	apitest.CreateIssueAsk(t, handler, asked, "Which way?")
	create("NEXT", "Waits for no slot", "c", "icebox")
	next := create("NEXT", "Borrows the rank of another project's issue", "y", "todo")
	create("ELSE", "Lends its rank", "d", "todo", next)
	second := create("NEXT", "Ranks by itself", "e", "todo")
	get := func(target string) *httptest.ResponseRecorder {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		return response
	}

	asks := apitest.DecodeBody[struct {
		Items []struct {
			IssueKey *string `json:"issue_key"`
		} `json:"items"`
	}](t, get("/api/v2/asks?project=NEXT"))
	waits := map[string]bool{}
	for _, ask := range asks.Items {
		if ask.IssueKey != nil {
			waits[*ask.IssueKey] = true
		}
	}
	var ready []string
	for _, issue := range apitest.DecodeBody[deliveryRankedList](t, get("/api/v2/projects/NEXT/issues?status=todo")).Items {
		if issue.Eligible && !waits[issue.Key] {
			ready = append(ready, issue.Key)
		}
	}
	reader := rankReader{send: func(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, method, target, body, "alice")
	}}
	var today []string
	for _, entry := range reader.post(t, ready).Order {
		today = append(today, entry.Issue)
	}
	if want := []string{next, second}; !slices.Equal(today, want) || !waits[asked] {
		t.Fatalf("the three reads order %v and hold %s for its ask: %t, want %v and true", today, asked, waits[asked], want)
	}

	list, _ := reader.list(t, "/api/v2/projects/NEXT/issues?status=todo&sort=delivery_rank")
	var ordered []string
	for _, issue := range list.Items {
		if issue.Eligible && issue.OpenAsks == 0 {
			ordered = append(ordered, issue.Key)
		}
	}
	if !slices.Equal(ordered, today) {
		t.Errorf("the one read orders %v, want %v", ordered, today)
	}
}
