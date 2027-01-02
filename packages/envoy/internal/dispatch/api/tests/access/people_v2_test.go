//go:build testhooks

package access_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const peopleAdministrator = "administrator@example.com"

type listedPerson struct {
	Email      string  `json:"email"`
	Login      string  `json:"login"`
	Name       *string `json:"name"`
	MemberKind *string `json:"member_kind"`
}

type peopleAnswer struct {
	Code    string         `json:"code"`
	Items   []listedPerson `json:"items"`
	Total   *int           `json:"total"`
	Next    *string        `json:"next"`
	LeftOut []string       `json:"left_out"`
}

func peopleCallers(t *testing.T, rig *testserver.BrokerTokenRig) []testserver.AddressCaller {
	t.Helper()
	return append(rig.AddressCallers(t, apitest.SightControl, apitest.SightRestricted, apitest.SightSeen),
		rig.PersonCaller("an administrator", peopleAdministrator),
		rig.PersonalTokenCaller(t, "an administrator's token", peopleAdministrator, model.ScopePerson, model.ScopeApprove, model.ScopeSettings),
		rig.ProvenCaller(t, "an administrator's agent", func(jkt string) ciphertoken.Introspection {
			answer := apitest.PersonScopedTokenAnswer(jkt)
			answer.Person, answer.Projects = peopleAdministrator, []string{apitest.SightSeen}
			return answer
		}))
}

func newPeopleRig(t *testing.T) *routedrives.SightFixture {
	t.Helper()
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Admins: []string{peopleAdministrator}}), nil)
	testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, peopleAdministrator, "full", "")
	apitest.SeedExec(t, f.Rig.Database, "name a person", `update people set name = 'A Name' where email = $1`, apitest.SightControl)
	return f
}

func textOf(value *string) string {
	if value == nil {
		return "null"
	}
	return *value
}

func TestThePeopleHoldWhatTheOldListsAnswerEachCaller(t *testing.T) {
	t.Parallel()
	f := newPeopleRig(t)
	sawKinds, sawNames, refused := 0, 0, 0
	for _, caller := range peopleCallers(t, f.Rig) {
		read := func(path string) (int, peopleAnswer) {
			response := caller.Send(t, http.MethodGet, path, nil, "")
			return response.Code, apitest.DecodeBody[peopleAnswer](t, response)
		}
		status, people := read("/api/v2/people?limit=200")
		usersStatus, users := read("/api/v2/users?limit=200")
		membersStatus, members := read("/api/v2/members?limit=100")
		v1 := caller.Send(t, http.MethodGet, "/api/v1/people", nil, "")
		if v1.Code != usersStatus {
			t.Fatalf("%s: GET /api/v1/people answers %d and GET /api/v2/users %d", caller.Name, v1.Code, usersStatus)
		}
		if usersStatus != http.StatusOK {
			refused++
			if status != usersStatus || people.Code != users.Code || people.Code == "" || people.Items != nil {
				t.Errorf("%s: GET /api/v2/people answers %d %+v, want the %d %s of GET /api/v2/users", caller.Name, status, people, usersStatus, users.Code)
			}
			continue
		}
		if status != http.StatusOK || people.Total == nil || people.Items == nil || people.LeftOut == nil {
			t.Errorf("%s: GET /api/v2/people answers %d %+v, want a page", caller.Name, status, people)
			continue
		}
		was := make(map[string]string)
		for _, user := range users.Items {
			was[user.Login] = textOf(user.Name)
		}
		for _, person := range apitest.DecodeBody[[]listedPerson](t, v1) {
			if was[person.Email] != textOf(person.Name) {
				t.Errorf("%s: the old lists differ about %s", caller.Name, person.Email)
			}
		}
		is := make(map[string]string)
		for _, person := range people.Items {
			is[person.Email] = textOf(person.Name)
		}
		if !maps.Equal(is, was) || *people.Total != *users.Total {
			t.Errorf("%s: the people are %v of %d, want %v of %d", caller.Name, is, *people.Total, was, *users.Total)
		}
		sawNames++
		var kinds, oldKinds []string
		for _, person := range people.Items {
			kinds = append(kinds, person.Email+" "+textOf(person.MemberKind))
		}
		if membersStatus == http.StatusOK {
			sawKinds++
			for _, member := range members.Items {
				oldKinds = append(oldKinds, member.Email+" "+textOf(member.MemberKind))
			}
			if !slices.Equal(kinds, oldKinds) || len(people.LeftOut) != 0 {
				t.Errorf("%s: the kinds are %v with left_out %q, want %v", caller.Name, kinds, people.LeftOut, oldKinds)
			}
			continue
		}
		if slices.ContainsFunc(people.Items, func(person listedPerson) bool { return person.MemberKind != nil }) || !slices.Equal(people.LeftOut, []string{"member_kind"}) {
			t.Errorf("%s reads no member kind at the old route (%d %s), and the people are %v with left_out %q",
				caller.Name, membersStatus, members.Code, kinds, people.LeftOut)
		}
	}
	if sawKinds != 1 || sawNames < 4 || refused < 2 {
		t.Errorf("%d callers read the kinds, %d the names and %d are refused; want the administrator alone, four or more, and two or more", sawKinds, sawNames, refused)
	}
}

func TestThePeopleComeInPages(t *testing.T) {
	t.Parallel()
	f := newPeopleRig(t)
	apitest.SeedExec(t, f.Rig.Database, "fill more than two pages", `
		insert into people (email) select 'person-' || to_char(n, 'FM000') || '@example.com' from generate_series(1, 201) n`)
	read := func(target string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, target, nil, apitest.SightControl)
	}
	page := func(target string) peopleAnswer {
		t.Helper()
		response := read(target)
		apitest.RequireTaken(t, "read "+target, response, http.StatusOK)
		if link := response.Header().Values("Link"); len(link) != 0 {
			t.Errorf("%s answers the Link header %q, want the next page in the body alone", target, link)
		}
		answer := apitest.DecodeBody[map[string]any](t, response)
		if names := slices.Sorted(maps.Keys(answer)); !slices.Equal(names, []string{"items", "left_out", "next", "total"}) {
			t.Errorf("%s answers the members %q", target, names)
		}
		return apitest.DecodeBody[peopleAnswer](t, response)
	}
	everyone := int(apitest.CountRows(t, f.Rig.Database, `select count(*) from people`))

	const limit = 90
	var seen []string
	target := fmt.Sprintf("/api/v2/people?limit=%d", limit)
	for pages := 1; ; pages++ {
		answer := page(target)
		if *answer.Total != everyone {
			t.Errorf("page %d counts %d people, want %d", pages, *answer.Total, everyone)
		}
		for _, person := range answer.Items {
			seen = append(seen, person.Email)
		}
		if answer.Next == nil {
			break
		}
		if len(answer.Items) != limit {
			t.Fatalf("page %d holds %d people and names a next page, want %d", pages, len(answer.Items), limit)
		}
		target = *answer.Next
		if pages == 1 {
			apitest.SeedExec(t, f.Rig.Database, "take the last person read out", `delete from people where email = $1`, seen[len(seen)-1])
			apitest.SeedExec(t, f.Rig.Database, "a person joins before the reader's place", `insert into people (email) values ('aaa@example.com')`)
		}
	}
	if len(seen) != everyone || !slices.IsSorted(seen) || len(slices.Compact(slices.Clone(seen))) != len(seen) {
		t.Errorf("the pages hold %d people, in order %t, want each of the %d who stayed once", len(seen), slices.IsSorted(seen), everyone)
	}

	if all := page("/api/v2/people?limit=" + strconv.Itoa(limit)).Next; all == nil || !strings.HasPrefix(*all, "/api/v2/people?limit=90&page_token=") {
		t.Errorf("the next page is %v", all)
	}
	if count := page("/api/v2/people?limit=0"); *count.Total != everyone || len(count.Items) != 0 || count.Next != nil {
		t.Errorf("limit=0 answers %d people of %d with the next page %v, want the count alone", len(count.Items), *count.Total, count.Next)
	}
	if got := len(page("/api/v2/people").Items); got != 50 {
		t.Errorf("a page with no limit holds %d people, want 50 as GET /api/v2/users", got)
	}
	apitest.SeedExec(t, f.Rig.Database, "leave 200 people", `delete from people where email in (select email from people where email like 'person-%' order by email desc limit $1)`, everyone-200)
	if full := page("/api/v2/people?limit=200"); len(full.Items) != 200 || full.Next != nil {
		t.Errorf("a page that holds everyone holds %d people with the next page %v, want 200 and none", len(full.Items), full.Next)
	}
}

func TestThePeopleRefuseAQueryTheyDoNotTake(t *testing.T) {
	t.Parallel()
	f := newPeopleRig(t)
	first := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v2/people?limit=1", nil, apitest.SightControl)
	apitest.RequireTaken(t, "read the first page", first, http.StatusOK)
	_, next, _ := strings.Cut(*apitest.DecodeBody[peopleAnswer](t, first).Next, "?")
	for _, refused := range []struct{ query, code string }{
		{"limit=-1", "INVALID_INPUT"}, {"limit=201", "INVALID_INPUT"}, {"limit=ten", "INVALID_INPUT"},
		{"offset=0", "QUERY_KEY_UNKNOWN"}, {"name=alice", "QUERY_KEY_UNKNOWN"},
		{"page_token=", "PAGE_TOKEN_INVALID"}, {"page_token=alice", "PAGE_TOKEN_INVALID"}, {next + "AAAA", "PAGE_TOKEN_INVALID"},
		{next + "&session=planner", "PAGE_TOKEN_FILTERS"}, {next + "&offset=0", "QUERY_KEY_UNKNOWN"},
	} {
		response := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v2/people?"+refused.query, nil, apitest.SightControl)
		if code := apitest.DecodeBody[peopleAnswer](t, response).Code; response.Code != http.StatusBadRequest || code != refused.code {
			t.Errorf("%s answers %d %s, want 400 %s", refused.query, response.Code, response.Body, refused.code)
		}
	}
}
