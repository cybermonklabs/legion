//go:build testhooks

package delivery_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	issueswire "github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/payloadcases"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDeliveryRankRouteOrdersTheLineInOneBandWithoutWriting(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	key := apitest.BrokerTestProject
	p1 := rig.Issue(t, key, "P1 starting issue lower on the board", map[string]any{"priority": 1})
	p3 := rig.Issue(t, key, "P3 starting issue higher on the board", map[string]any{"priority": 3})
	older := rig.Issue(t, key, "Older returned issue", map[string]any{"priority": 3})
	newer := rig.Issue(t, key, "Newer returned issue", map[string]any{"priority": 1})
	apitest.SetBoardRank(t, rig.Database, p3, "a")
	apitest.SetBoardRank(t, rig.Database, p1, "b")
	request := issueswire.DeliveryRankRequest{Returned: []string{newer, older}, Starting: []string{p1, p3}}
	beforeSeq := func() issueswire.RankReadSet {
		issues := map[string]int64{}
		for _, issue := range []string{p1, p3, older, newer} {
			issues[issue] = int64(apitest.IssueLastSeq(t, rig.Database, issue))
		}
		return issueswire.RankReadSet{Issues: issues, Projects: map[string]int64{key: rankProjectSeq(t, rig.Database, key)}}
	}
	before := beforeSeq()
	var eventCount int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from events`).Scan(&eventCount); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/" + version + "/projects/" + key + "/delivery-rank"
			call := rig.Caller.Presenting(t, http.MethodPost, path, apitest.ScopedToken, request)
			call.Header.Set("Idempotency-Key", "rank-"+version)
			response := rig.Serve(call)
			answer := testserver.RequireDeliveryRank(t, response, key, []issueswire.RankBand{
				{Band: deliveryrank.All, Returned: []string{newer, older}, Starting: []string{p3, p1}},
			})
			if !reflect.DeepEqual(answer.ReadSet, before) || answer.HiddenInputs || answer.First != nil {
				t.Fatalf("rank inputs = %+v, hidden = %v, want %+v and no hidden inputs", answer.ReadSet, answer.HiddenInputs, before)
			}
		})
	}
	if after := beforeSeq(); !reflect.DeepEqual(before, after) {
		t.Fatalf("sequences changed: before %+v, after %+v", before, after)
	}
	var afterEvents, requestKeys int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select (select count(*) from events), (select count(*) from request_keys)`).Scan(&afterEvents, &requestKeys); err != nil {
		t.Fatal(err)
	}
	if afterEvents != eventCount || requestKeys != 0 {
		t.Fatalf("delivery rank changed the event count from %d to %d or stored request keys (%d)", eventCount, afterEvents, requestKeys)
	}
}

func TestDeliveryRankRouteNamesTheFirstWaitingKey(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	key := apitest.BrokerTestProject
	lower := rig.Issue(t, key, "Starting issue lower on the board", map[string]any{"priority": 1})
	higher := rig.Issue(t, key, "Starting issue higher on the board", map[string]any{"priority": 3})
	older := rig.Issue(t, key, "Older return", nil)
	newer := rig.Issue(t, key, "Newer return", nil)
	apitest.SetBoardRank(t, rig.Database, higher, "a")
	apitest.SetBoardRank(t, rig.Database, lower, "b")
	for _, tc := range []struct {
		waiting  []string
		want     string
		standing string
	}{
		{[]string{higher, older, newer}, newer, "the returned keys in the order sent, before starting"},
		{[]string{newer, higher}, newer, "returned before starting in the one band"},
		{[]string{lower, higher}, higher, "the starting keys in board order"},
	} {
		response := rig.Send(t, apitest.ScopedToken, http.MethodPost, "/api/v2/projects/"+key+"/delivery-rank",
			issueswire.DeliveryRankRequest{Returned: []string{newer, older}, Starting: []string{lower, higher}, Waiting: tc.waiting})
		answer := testserver.RequireDeliveryRank(t, response, key, []issueswire.RankBand{
			{Band: deliveryrank.All, Returned: []string{newer, older}, Starting: []string{higher, lower}},
		})
		if answer.First == nil || *answer.First != tc.want {
			t.Errorf("waiting %v: %s; want first %s, %s", tc.waiting, response.Body.String(), tc.want, tc.standing)
		}
	}
}

func TestDeliveryRankRouteComparesHoldersWithoutUnreadableInputs(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	key := apitest.BrokerTestProject
	waiter := rig.Issue(t, key, "Waiting issue", nil)
	low := rig.Issue(t, key, "Lower holder", nil)
	borrower := rig.Issue(t, key, "Holder with higher inherited rank", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Hidden holder lender", map[string]any{"blocked_by": []string{borrower}})
	for issue, rank := range map[string]string{hidden: "a", waiter: "m", borrower: "y", low: "z"} {
		apitest.SetBoardRank(t, rig.Database, issue, rank)
	}
	rig.MakePrivate(t)
	apitest.SeedExec(t, rig.Database, "lender sequence", `update issues set last_seq = 800003123 where key = $1`, hidden)
	request := issueswire.DeliveryRankRequest{
		Returned: []string{low}, Starting: []string{waiter}, Holding: []string{borrower, low}, Waiting: []string{waiter},
	}
	response := rig.Send(t, apitest.ScopedToken, http.MethodPost, "/api/v2/projects/"+key+"/delivery-rank", request)
	got := testserver.RequireDeliveryRank(t, response, key, []issueswire.RankBand{
		{Band: deliveryrank.All, Returned: []string{low}, Starting: []string{waiter}},
	})
	want := []issueswire.RankHolder{{Issue: borrower, BelowFirst: true}, {Issue: low, BelowFirst: true}}
	if got.First == nil || *got.First != waiter || !reflect.DeepEqual(got.Holders, want) {
		t.Errorf("first %v, holders = %+v, want first %s and holders %+v", got.First, got.Holders, waiter, want)
	}
	if got.HiddenInputs || len(got.ReadSet.Issues) != 3 || len(got.ReadSet.Projects) != 1 ||
		got.ReadSet.Issues[borrower] != int64(apitest.IssueLastSeq(t, rig.Database, borrower)) {
		t.Errorf("read set = %+v, hidden = %t; want the three readable issues and one project, without hidden inputs", got.ReadSet, got.HiddenInputs)
	}
	for _, secret := range []string{hidden, apitest.PrivateTestProject, "Hidden holder lender", "800003123"} {
		if strings.Contains(response.Body.String(), secret) {
			t.Errorf("rank decision exposes %q: %s", secret, response.Body.String())
		}
	}
}

func TestDeliveryRankRouteDecidesA33LinkChain(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	project := apitest.BrokerTestProject
	candidate := rig.Issue(t, project, "Prerequisite", nil)
	middle := rig.Issue(t, project, "Issue at the middle of the board", nil)
	const links = 33
	first := rig.Issue(t, project, "Dependent 1", map[string]any{"blocked_by": []string{candidate}})
	apitest.SetBoardRank(t, rig.Database, first, "y01")
	var previous string
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		with reserved as (
			update projects set next_number = next_number + $3::int where key = $1
			returning next_number - $3::int as first_number, next_number - 1 as last_number
		), dependents as (
			insert into issues (key, project_key, number, title, created_by, rank, last_seq)
			select $1::text || '-' || n, $1, n, 'Dependent ' || (n - first_number + 2),
			       (select created_by from issues where key = $2), 'z', 1
			from reserved cross join lateral generate_series(first_number, last_number) as n
			returning key, number
		), links as (
			insert into issue_links (issue_key, kind, target_key)
			select key, 'blocked_by', case when number = first_number then $2::text else $1 || '-' || (number - 1) end
			from dependents cross join reserved
			returning issue_key
		)
		select issue_key from links cross join reserved where issue_key = $1 || '-' || last_number
	`, project, first, links-2).Scan(&previous); err != nil {
		t.Fatalf("seed the middle delivery rank links: %v", err)
	}
	apitest.SeedExec(t, rig.Database, "the delivery rank board ranks", `
		update issues as dependent
		set rank = 'y' || lpad((dependent.number - first.number + 1)::text, 2, '0')
		from issues as first, issues as terminal
		where first.key = $1 and terminal.key = $2 and dependent.project_key = first.project_key
		  and dependent.number between first.number + 1 and terminal.number
	`, first, previous)
	last := rig.Issue(t, project, fmt.Sprintf("Dependent %d", links), map[string]any{"blocked_by": []string{previous}})
	apitest.SetBoardRank(t, rig.Database, last, fmt.Sprintf("y%02d", links))
	apitest.SetBoardRank(t, rig.Database, last, "a")
	apitest.SetBoardRank(t, rig.Database, middle, "m")
	apitest.SetBoardRank(t, rig.Database, candidate, "z")
	request := issueswire.DeliveryRankRequest{Returned: []string{}, Starting: []string{middle, candidate}}
	response := rig.Send(t, apitest.ScopedToken, http.MethodPost, "/api/v2/projects/"+project+"/delivery-rank", request)
	answer := testserver.RequireDeliveryRank(t, response, project,
		[]issueswire.RankBand{{Band: deliveryrank.All, Returned: []string{}, Starting: []string{candidate, middle}}})
	if !reflect.DeepEqual(answer.Holders, []issueswire.RankHolder{}) || answer.First != nil || !strings.Contains(response.Body.String(), `"first":null`) {
		t.Errorf("omitting holding and waiting must return an empty holders array and a null first, got %s", response.Body.String())
	}
	if len(answer.ReadSet.Issues) != 35 || answer.ReadSet.Issues[last] == 0 {
		t.Fatalf("read set = %+v, want all 35 issues including the last dependent", answer.ReadSet)
	}
}

func TestDeliveryRankRouteReadsOnlyReadableInputs(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	key := apitest.BrokerTestProject
	path := "/api/v2/projects/" + key + "/delivery-rank"
	candidate := rig.Issue(t, key, "Prerequisite", nil)
	middle := rig.Issue(t, key, "Issue at the middle of the board", nil)
	lender := rig.Issue(t, apitest.PrivateTestProject, "Dependency lending its rank", map[string]any{"blocked_by": []string{candidate}})
	for issue, rank := range map[string]string{lender: "a", middle: "m", candidate: "z"} {
		apitest.SetBoardRank(t, rig.Database, issue, rank)
	}
	apitest.SeedExec(t, rig.Database, "lender sequence", `update issues set last_seq = 800001123 where key = $1`, lender)
	publicProjectSeq := rankProjectSeq(t, rig.Database, apitest.PrivateTestProject)

	read := func() *httptest.ResponseRecorder {
		return rig.Send(t, apitest.ScopedToken, http.MethodPost, path, issueswire.DeliveryRankRequest{Returned: []string{}, Starting: []string{middle, candidate}})
	}
	want := []issueswire.RankBand{{Band: deliveryrank.All, Returned: []string{}, Starting: []string{candidate, middle}}}
	public := testserver.RequireDeliveryRank(t, read(), key, want)
	if public.HiddenInputs || public.ReadSet.Issues[lender] != 800001123 || public.ReadSet.Projects[apitest.PrivateTestProject] != publicProjectSeq {
		t.Fatalf("public lender was not reported: %+v", public)
	}
	rig.MakePrivate(t)
	apitest.SeedExec(t, rig.Database, "private lender project sequence", `update projects set last_seq = 800002123 where key = $1`, apitest.PrivateTestProject)
	response := read()
	private := testserver.RequireDeliveryRank(t, response, key, []issueswire.RankBand{
		{Band: deliveryrank.All, Returned: []string{}, Starting: []string{middle, candidate}},
	})
	if private.HiddenInputs || len(private.ReadSet.Projects) != 1 || len(private.ReadSet.Issues) != 2 {
		t.Fatalf("unreadable lender changed the read set: %+v", private)
	}
	for _, hidden := range []string{lender, apitest.PrivateTestProject, "800001123", "800002123"} {
		if bytes.Contains(response.Body.Bytes(), []byte(hidden)) {
			t.Errorf("rank answer exposes %q: %s", hidden, response.Body.String())
		}
	}
	authorized := testserver.RequireDeliveryRank(t, rig.AsPerson(t, http.MethodPost, path,
		issueswire.DeliveryRankRequest{Returned: []string{}, Starting: []string{middle, candidate}}), key, want)
	if authorized.HiddenInputs || authorized.ReadSet.Issues[lender] != 800001123 ||
		authorized.ReadSet.Projects[apitest.PrivateTestProject] != 800002123 {
		t.Fatalf("readable private lender was not reported: %+v", authorized)
	}
}

func TestDeliveryRankRouteRefusesBadInputAndWrongScope(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	key := apitest.BrokerTestProject
	issue := rig.Issue(t, key, "A candidate", nil)
	foreign := rig.Issue(t, apitest.PrivateTestProject, "Candidate of another project", nil)
	tooMany := make([]string, deliveryrank.MaxCandidates+1)
	for i := range tooMany {
		tooMany[i] = key + "-" + strconv.Itoa(i+1)
	}
	rig.MakePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/projects/" + key + "/delivery-rank"
		for _, test := range []struct {
			name, body, code string
		}{
			{"malformed JSON", `{"returned":[`, "INVALID_JSON"},
			{"omitted array", `{"returned":[]}`, "INVALID_BODY"},
			{"null array", `{"returned":[],"starting":null}`, "INVALID_BODY"},
			{"non-array", `{"returned":{},"starting":[]}`, "INVALID_JSON"},
			{"bad key", `{"returned":["no key"],"starting":[]}`, "INVALID_BODY"},
			{"within one part", fmt.Sprintf(`{"returned":[%q,%q],"starting":[]}`, issue, issue), "INVALID_BODY"},
			{"across parts", fmt.Sprintf(`{"returned":[%q],"starting":[%q]}`, issue, issue), "INVALID_BODY"},
			{"null holding", `{"returned":[],"starting":[],"holding":null}`, "INVALID_BODY"},
			{"null uppercase holding", `{"returned":[],"starting":[],"HOLDING":null}`, "INVALID_BODY"},
			{"duplicate holding", fmt.Sprintf(`{"returned":[],"starting":[],"holding":[%q,%q]}`, issue, issue), "INVALID_BODY"},
			{"null waiting", `{"returned":[],"starting":[],"waiting":null}`, "INVALID_BODY"},
			{"null uppercase waiting", `{"returned":[],"starting":[],"WAITING":null}`, "INVALID_BODY"},
			{"waiting outside the line", fmt.Sprintf(`{"returned":[],"starting":[],"holding":[%q],"waiting":[%q]}`, issue, issue), "INVALID_BODY"},
			{"waiting key with no part", fmt.Sprintf(`{"returned":[%q],"starting":[],"waiting":["no key"]}`, issue), "INVALID_BODY"},
			{"duplicate waiting", fmt.Sprintf(`{"returned":[%q],"starting":[],"waiting":[%q,%q]}`, issue, issue, issue), "INVALID_BODY"},
		} {
			t.Run(version+"/"+test.name, func(t *testing.T) {
				request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(test.body))
				request.Header.Set("Content-Type", "application/json")
				apitest.RequireRefused(t, rig.Serve(apitest.WithPerson(request, apitest.BrokerTestPerson)), http.StatusBadRequest, test.code)
			})
		}
		valid := issueswire.DeliveryRankRequest{Returned: []string{issue}, Starting: []string{}}
		apitest.RequireRefused(t, rig.Serve(apitest.BrokerRequest(t, http.MethodPost, path, valid, "", "")), http.StatusUnauthorized, "NO_IDENTITY")
		apitest.RequireRefused(t, rig.Send(t, apitest.NamingToken, http.MethodPost, path, valid), http.StatusForbidden, "PROJECT_SCOPE")
		apitest.RequireRefused(t, rig.AsPerson(t, http.MethodPost, "/api/"+version+"/projects/NONE/delivery-rank", valid), http.StatusNotFound, "PROJECT_NOT_FOUND")
		apitest.RequireRefused(t, rig.AsPerson(t, http.MethodPost, path, issueswire.DeliveryRankRequest{Returned: []string{}, Starting: []string{}, Holding: tooMany}), http.StatusBadRequest, "CAP_EXCEEDED")
		unread := rig.Send(t, apitest.ScopedToken, http.MethodPost, path, issueswire.DeliveryRankRequest{Returned: []string{}, Starting: []string{issue}, Holding: []string{foreign}})
		if unread.Code != http.StatusOK || strings.Contains(unread.Body.String(), foreign) {
			t.Fatalf("foreign holder: %d %s", unread.Code, unread.Body.String())
		}
		out := apitest.DecodeStrict[issueswire.DeliveryRankUnread](t, unread)
		if out.Project != key || out.Unread.Code != deliveryrank.RankInputMissing || out.Unread.Reason == "" || out.ReadAt.IsZero() {
			t.Fatalf("foreign holder: %s", unread.Body.String())
		}
		duplicate := rig.Send(t, apitest.ScopedToken, http.MethodPost, path,
			issueswire.DeliveryRankRequest{Returned: []string{}, Starting: []string{}, Holding: []string{foreign, foreign}})
		apitest.RequireRefused(t, duplicate, http.StatusBadRequest, "INVALID_BODY")
		if strings.Contains(duplicate.Body.String(), foreign) {
			t.Fatalf("duplicate refusal exposes the foreign holder: %s", duplicate.Body.String())
		}
	}
}

func rankProjectSeq(t *testing.T, db *store.Store, project string) int64 {
	t.Helper()
	var seq int64
	if err := db.Pool.QueryRow(t.Context(), `select last_seq from projects where key = $1`, project).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	return seq
}

func TestABoardMoveOfAnIssueInTheOrderPublishesTheNewOrder(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	keys := apitest.RankOrderIssues(t, handler, database, "CORE", "m", "n", "o")
	a, b, c := keys[0], keys[1], keys[2]
	apitest.SeedExec(t, database, "a and b to do", `update issues set status = 'todo' where key = any($1)`, []string{a, b})
	contract, route := testserver.NewTourContract(t), testserver.TableRoute(t, "GET /api/v2/projects/{key}/rank-order")
	requireRead := func(what string, keys ...string) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/CORE/rank-order", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read the rank order after %s: %d %s", what, response.Code, response.Body.String())
		}
		contract.Hold(t, route, response)
		if read := apitest.DecodeBody[apiissues.ProjectRankOrderAnswerForTest](t, response); read.Project != "CORE" || !slices.Equal(read.Keys, keys) {
			t.Errorf("after %s, the rank-order read answered %+v, want CORE with keys %v", what, read, keys)
		}
	}
	apitest.PatchRankOrderIssue(t, handler, c, map[string]any{"status": "todo"})
	testserver.RequirePublishedOrder(t, handler, database, "the move of "+c+" to todo", "CORE", 1, a, b, c)
	requireRead("the move of "+c+" to todo", a, b, c)
	apitest.PatchRankOrderIssue(t, handler, c, map[string]any{"rank": map[string]string{"before": a}})
	testserver.RequirePublishedOrder(t, handler, database, "the board move of "+c+" above "+a, "CORE", 2, c, a, b)
	requireRead("the board move of "+c+" above "+a, c, a, b)
	own := apitest.RecordedProject(t, database, "CORE", map[string]any{"rank_order.keys": []string{c, a, b}})
	own["rank_order.revision"] = own["rank_revision"]
	payloadcases.RequireNewest(t, database.Pool, apitest.RecordedPayloads+"project.updated-writer.json", own)
}

func TestAnOrderThatFailedToPublishIsPublishedOneSecondLater(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC))
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: fake})
	keys := apitest.RankOrderIssues(t, handler, database, "CORE", "m", "n", "o")
	a, b, c := keys[0], keys[1], keys[2]
	apitest.SeedExec(t, database, "a and b to do", `update issues set status = 'todo' where key = any($1)`, []string{a, b})
	apitest.PatchRankOrderIssue(t, handler, c, map[string]any{"status": "todo"})
	testserver.PublishRankOrders(t, database)
	apitest.SeedExec(t, database, "a first publish that fails", `
		create sequence rank_order_publishes;
		create function fail_first_rank_order_publish() returns trigger language plpgsql as $$
		begin
			if nextval('rank_order_publishes') = 1 then
				raise exception 'the first publish fails';
			end if;
			return old;
		end $$;
		create trigger fail_first_rank_order_publish before delete on delivery_rank_order_wakes
			for each row execute function fail_first_rank_order_publish()`)
	apitest.SetBoardRank(t, database, c, "a")
	apitest.SeedExec(t, database, "a committed order to publish", `insert into delivery_rank_order_wakes (project_key) values ('CORE')`)

	wake := make(chan struct{}, 1)
	wake <- struct{}{}
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		api.ServerRunRankOrdersFuncForTest(served)(ctx, wake)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the publisher of the orders to stop", stopped)
	})

	due := fake.Now().Add(time.Second)
	fake.AwaitArmedAt(t, "the wait after the failed publish", due)
	fake.Set(due.Add(-time.Nanosecond))
	if published := apitest.RankOrderPublications(t, database, "CORE"); len(published) != 1 {
		t.Fatalf("CORE holds %d order publications before the wait ends, want the first alone", len(published))
	}
	fake.Set(due)
	testwait.Until(t, "the publish tried again", func() (int, bool) {
		published := len(apitest.RankOrderPublications(t, database, "CORE"))
		return published, published > 1
	})
	testserver.RequirePublishedOrder(t, handler, database, "the publish tried again", "CORE", 2, c, a, b)
}

func TestAWriteThatChangesNoInputOfTheOrderPublishesNothing(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	keys := apitest.RankOrderIssues(t, handler, database, "CORE", "m", "n", "o")
	a, b, c := keys[0], keys[1], keys[2]
	apitest.SeedExec(t, database, "a and c to do, b in progress", `update issues set status = case key when $2 then 'in_progress' else 'todo' end where key = any($1)`, keys, b)
	apitest.PatchRankOrderIssue(t, handler, c, map[string]any{"status": "backlog"})
	testserver.RequirePublishedOrder(t, handler, database, "the move of "+c+" to backlog", "CORE", 1, a, b)
	for _, write := range []struct {
		issue string
		body  map[string]any
	}{
		{b, map[string]any{"status": "testing"}},
		{c, map[string]any{"status": "icebox"}},
		{a, map[string]any{"title": "A retitled issue"}},
		{a, map[string]any{"priority": 1}},
	} {
		apitest.PatchRankOrderIssue(t, handler, write.issue, write.body)
		if waiting := apitest.CountRows(t, database, `select count(*) from delivery_rank_order_wakes`); waiting != 0 {
			t.Errorf("the write of %v to %s left %d rows for the publisher, want none", write.body, write.issue, waiting)
		}
	}
	testserver.RequirePublishedOrder(t, handler, database, "the writes that change no input of the order", "CORE", 1, a, b)
}

func TestAWriteStagesOnlyAProjectWhoseOrderHoldsAnIssueThatItAffects(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	ordered := apitest.RankOrderIssues(t, handler, database, "CORE", "m", "n")
	blocker, active := ordered[0], ordered[1]
	apitest.SeedExec(t, database, "one issue of CORE in progress", `update issues set status = 'in_progress' where key = $1`, active)
	waiter := apitest.RankOrderIssues(t, handler, database, "SIDE", "a")[0]
	placed := apitest.RankOrderIssues(t, handler, database, "EDGE", "a", "b", "c")
	outside := placed[0]
	apitest.SeedExec(t, database, "two issues of EDGE to do", `update issues set status = 'todo' where key = any($1)`, placed[1:])
	for _, write := range []struct {
		name, issue string
		body        map[string]any
		staged      []string
	}{
		{"a waiter outside the order on a blocker outside the order", waiter, map[string]any{"needs_add": []string{blocker}}, nil},
		{"the blocker's entry into the order", blocker, map[string]any{"status": "todo"}, []string{"CORE"}},
		{"the waiter's close, which takes its rank from the blocker in the order", waiter, map[string]any{"status": "done"}, []string{"CORE"}},
		{"the blocker's exit from the order", blocker, map[string]any{"status": "backlog"}, []string{"CORE"}},
		{"the waiter's entry into the order", waiter, map[string]any{"status": "in_progress"}, []string{"SIDE"}},
		{"the links that the waiter has", waiter, map[string]any{"blocked_by": []string{blocker}}, nil},
		{"a list without the waiter's blocker", waiter, map[string]any{"blocked_by": []string{}}, []string{"SIDE"}},
		{"a list with the blocker again", waiter, map[string]any{"blocked_by": []string{blocker}}, []string{"SIDE"}},
		{"a second waiter, outside the order, on the blocker", outside, map[string]any{"needs_add": []string{blocker}}, nil},
		{"the second waiter's removal of its link", outside, map[string]any{"blocked_by": []string{}}, nil},
		{"a board move", placed[2], map[string]any{"rank": map[string]string{"before": placed[1]}}, []string{"EDGE"}},
		{"the board move to the place that the issue has", placed[2], map[string]any{"rank": map[string]string{"before": placed[1]}}, nil},
		{"the blocker's start, which changes nothing for its waiter", blocker, map[string]any{"status": "in_progress"}, []string{"CORE"}},
		{"the blocker's close, whose waiter is in the order", blocker, map[string]any{"status": "done"}, []string{"CORE", "SIDE"}},
	} {
		requireStaged(t, database, write.name, write.staged, func() { apitest.PatchRankOrderIssue(t, handler, write.issue, write.body) })
	}
	requireStaged(t, database, "a create of an issue that waits for a blocker of another", []string{"CORE"}, func() {
		apitest.PatchRankOrderIssue(t, handler, blocker, map[string]any{"status": "in_progress"})
		apitest.SeedExec(t, database, "forget the blocker's reopen", `delete from delivery_rank_order_wakes`)
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]any{
			"project": "EDGE", "title": "A third waiter", "blocked_by": []string{blocker}, "force": true,
		}, "alice")
		apitest.RequireTaken(t, "create a third waiter", created, http.StatusCreated)
	})
	below := apitest.RankOrderIssues(t, handler, database, "DEEP", "m", "n")
	apitest.SeedExec(t, database, "two issues of DEEP to do", `update issues set status = 'todo' where key = any($1)`, below)
	apitest.PatchRankOrderIssue(t, handler, blocker, map[string]any{"needs_add": []string{below[0]}})
	requireStaged(t, database, "the close of a waiter two links above an issue", []string{"CORE", "DEEP", "SIDE"}, func() {
		apitest.PatchRankOrderIssue(t, handler, waiter, map[string]any{"status": "done"})
	})
}

func requireStaged(t *testing.T, database *store.Store, what string, want []string, write func()) {
	t.Helper()
	apitest.SeedExec(t, database, "forget the orders staged so far", `delete from delivery_rank_order_wakes`)
	write()
	var staged []string
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(distinct project_key order by project_key) from delivery_rank_order_wakes`).Scan(&staged); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(staged, want) {
		t.Errorf("%s staged %v, want %v", what, staged, want)
	}
}

func TestAStateWriteStagesOnlyForItsStepsThatMoveAnOrder(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	parent := apitest.RankOrderIssues(t, handler, database, "CORE", "m")[0]
	child := apitest.RankOrderIssues(t, handler, database, "SIDE", "m")[0]
	apitest.PatchRankOrderIssue(t, handler, child, map[string]any{"parent": parent})
	apitest.SeedExec(t, database, "the parent in the order, the child outside it",
		`update issues set status = case key when $2 then 'backlog' else 'in_progress' end where key = any($1)`, []string{parent, child}, child)
	requireStaged(t, database, "a parent's step within the order with its child's entry into another", []string{"SIDE"}, func() {
		apitest.RequireTaken(t, "the parent's state with its child", apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/issues/"+parent+"/state",
			map[string]any{"state": "testing", "include_children": true}, "alice"), http.StatusOK)
	})
	waiter := apitest.RankOrderIssues(t, handler, database, "EDGE", "m")[0]
	apitest.PatchRankOrderIssue(t, handler, waiter, map[string]any{"needs_add": []string{child}, "status": "in_progress"})
	requireStaged(t, database, "the close of a blocker whose waiter is in the order of another project", []string{"EDGE", "SIDE"}, func() {
		apitest.RequireTaken(t, "the blocker's close", apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/issues/"+child+"/state",
			map[string]any{"state": "done"}, "alice"), http.StatusOK)
	})
}

func TestABlockerTakesTheRankOfTheIssueItBlocks(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	keys := apitest.RankOrderIssues(t, handler, database, "CORE", "m", "n", "o")
	a, b, c := keys[0], keys[1], keys[2]
	apitest.SeedExec(t, database, "a, b and c to do", `update issues set status = 'todo' where key = any($1)`, keys)
	top := apitest.RankOrderIssues(t, handler, database, "SIDE", "a")[0]
	apitest.PatchRankOrderIssue(t, handler, top, map[string]any{"needs_add": []string{c}})
	testserver.RequirePublishedOrder(t, handler, database, "the link from "+top+" to "+c, "CORE", 1, c, a, b)
	apitest.PatchRankOrderIssue(t, handler, top, map[string]any{"needs_remove": []string{c}})
	testserver.RequirePublishedOrder(t, handler, database, "the removal of the link from "+top+" to "+c, "CORE", 2, a, b, c)
}

func TestAClosedIssueLeavesTheOrder(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	keys := apitest.RankOrderIssues(t, handler, database, "CORE", "m", "n", "o")
	a, b, c := keys[0], keys[1], keys[2]
	empty := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/CORE/rank-order", nil, "alice")
	if read := apitest.DecodeBody[apiissues.ProjectRankOrderAnswerForTest](t, empty); empty.Code != http.StatusOK || read.Project != "CORE" || read.Keys == nil || len(read.Keys) != 0 {
		t.Errorf("the rank-order read of a project with no issue in its order answered %d %s, want keys []", empty.Code, empty.Body.String())
	}
	apitest.SeedExec(t, database, "a and b to do", `update issues set status = 'todo' where key = any($1)`, []string{a, b})
	apitest.PatchRankOrderIssue(t, handler, c, map[string]any{"status": "in_progress"})
	testserver.RequirePublishedOrder(t, handler, database, "the start of "+c, "CORE", 1, a, b, c)
	apitest.PatchRankOrderIssue(t, handler, b, map[string]any{"status": "done"})
	testserver.RequirePublishedOrder(t, handler, database, "the close of "+b, "CORE", 2, a, c)
}

func TestTheCommittedOrderPlacesAnEligibleActiveIssueBeforeTheTodoOfItsRank(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.EnablePlannedBlockerDelivery(t, database)
	keys := apitest.RankOrderIssues(t, handler, database, "CORE", "a", "m", "m")
	higher, waiting, active := keys[0], keys[1], keys[2]
	apitest.SeedExec(t, database, "the higher issue and the older one of the pair to do",
		`update issues set status = 'todo' where key = any($1)`, []string{higher, waiting})
	apitest.PatchRankOrderIssue(t, handler, active, map[string]any{"status": "in_progress"})
	testserver.RequirePublishedOrder(t, handler, database, "the start of "+active, "CORE", 1, higher, active, waiting)

	blocker := apitest.RankOrderIssues(t, handler, database, "SIDE", "b")[0]
	apitest.PatchRankOrderIssue(t, handler, active, map[string]any{"needs_add": []string{blocker}})
	testserver.RequirePublishedOrder(t, handler, database, "the blocker "+blocker+" of "+active, "CORE", 2, higher, waiting, active)
	apitest.PatchRankOrderIssue(t, handler, blocker, map[string]any{"status": "done"})
	testserver.RequirePublishedOrder(t, handler, database, "the ordinary close of "+blocker, "CORE", 3, higher, waiting, active)

	unranked := apitest.RankOrderIssues(t, handler, database, "EDGE", "", "")
	apitest.SeedExec(t, database, "the older unranked issue to do",
		`update issues set status = 'todo' where key = $1`, unranked[0])
	apitest.PatchRankOrderIssue(t, handler, unranked[1], map[string]any{"status": "in_progress"})
	testserver.RequirePublishedOrder(t, handler, database, "the start of the newer unranked issue", "EDGE", 1, unranked[0], unranked[1])
}

func TestTheCommittedOrderUsesTheBlockersVerifiedClose(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "RORD")
	apitest.EnablePlannedBlockerDelivery(t, rig.Database)
	keys := apitest.RankOrderIssues(t, rig.Handler, rig.Database, "CORE", "m", "m")
	waiting, active := keys[0], keys[1]
	apitest.SeedExec(t, rig.Database, "the older issue in todo", `update issues set status = 'todo' where key = $1`, waiting)
	apitest.PatchRankOrderIssue(t, rig.Handler, active, map[string]any{"status": "in_progress", "needs_add": []string{rig.Issue}})
	testserver.RequirePublishedOrder(t, rig.Handler, rig.Database, "the blocked start", "CORE", 1, waiting, active)

	rig.PatchDone(t, rig.Issue)
	if mark := rig.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseOrdinary {
		t.Fatalf("the ordinary close left mark %+v", mark)
	}
	testserver.RequirePublishedOrder(t, rig.Handler, rig.Database, "the ordinary close", "CORE", 2, waiting, active)
	apitest.PatchRankOrderIssue(t, rig.Handler, rig.Issue, map[string]any{"status": "in_progress"})
	apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{})
	rig.Verification(t, apitest.CloseDocumentCheck)
	rig.Record(t, "d1", "pass", apitest.MergeCommit)
	rig.PassStands(t, "d1", model.PassStandsYes)
	testserver.RequirePublishedOrder(t, rig.Handler, rig.Database, "the reopened blocker", "CORE", 3, waiting, active)
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	if mark := rig.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified {
		t.Fatalf("the verified close left mark %+v", mark)
	}
	testserver.RequirePublishedOrder(t, rig.Handler, rig.Database, "the verified close", "CORE", 4, active, waiting)
}

func TestALinkWriteBesideAStatusWriteOfItsTargetsProjectPublishesTheOrderBothLeave(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	keys := apitest.RankOrderIssues(t, handler, database, "CORE", "m", "n", "o")
	a, b, c := keys[0], keys[1], keys[2]
	apitest.SeedExec(t, database, "a, b and c to do", `update issues set status = 'todo' where key = any($1)`, keys)
	top := apitest.RankOrderIssues(t, handler, database, "SIDE", "a")[0]
	gate, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(t.Context())
	if err := store.LockOwner(t.Context(), gate, store.ProjectOwner("CORE")); err != nil {
		t.Fatal(err)
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	go func() {
		responses <- apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+b, map[string]any{"status": "backlog"}, "alice")
	}()
	apitest.WaitForDatabaseLocks(t, gate, 1)
	elsewhere := testserver.AnotherProcess(t, database)
	go func() {
		responses <- apitest.DispatchRequest(t, elsewhere, http.MethodPatch, "/api/v2/issues/"+top, map[string]any{"needs_add": []string{c}}, "alice")
	}()
	apitest.WaitForDatabaseLocks(t, gate, 2)
	if err := gate.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if response := apitest.AwaitResponse(t, responses); response.Code != http.StatusOK {
			t.Errorf("a status write and a link write of one project's order side by side: %d %s", response.Code, response.Body.String())
		}
	}
	testserver.RequirePublishedOrder(t, handler, database, "the move of "+b+" to backlog beside the link from "+top+" to "+c, "CORE", 1, c, a)
}

func TestAProjectsDaemonReadsItsCommittedOrder(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	caller := testserver.NewBrokerCaller(t)
	if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": apitest.BrokerTestProject, "name": apitest.BrokerTestProject}); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", apitest.BrokerTestProject, created.Code, created.Body.String())
	}
	issue := apitest.CreatedIssue(t, "file an issue of the order", rig.AsPerson(t, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": apitest.BrokerTestProject, "title": "An issue that waits for a slot", "force": true,
	})).Key
	apitest.SeedExec(t, rig.Database, "the issue to do", `update issues set status = 'todo' where key = $1`, issue)
	const daemonToken = "the-daemons-broker-token"
	rig.Broker.Says(daemonToken, testserver.LiveDaemonTokenOf(caller.Jkt, apitest.BrokerTestProject))
	path := "/api/v2/projects/" + apitest.BrokerTestProject + "/rank-order"
	for name, response := range map[string]*httptest.ResponseRecorder{
		"the daemon's broker token": rig.Serve(caller.Presenting(t, http.MethodGet, path, daemonToken, nil)),
		"the shared agent token":    apitest.BearerRequest(t, rig.Handler, http.MethodGet, path, nil),
	} {
		apitest.RequireTaken(t, name+"'s read of "+apitest.BrokerTestProject+"'s committed order", response, http.StatusOK)
		read := apitest.DecodeBody[apiissues.ProjectRankOrderAnswerForTest](t, response)
		if read.Project != apitest.BrokerTestProject || !slices.Equal(read.Keys, []string{issue}) {
			t.Errorf("%s read %+v, want project %s and keys [%s]", name, read, apitest.BrokerTestProject, issue)
		}
	}
}
