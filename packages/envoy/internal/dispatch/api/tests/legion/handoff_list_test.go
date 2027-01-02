//go:build testhooks

package legion_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type listedHandoffs struct {
	Items []json.RawMessage `json:"items"`
	Total *int              `json:"total"`
	Next  *string           `json:"next"`
	Left  []string          `json:"left"`
}

func handoffIDsOf(t *testing.T, items []json.RawMessage) []string {
	t.Helper()
	ids := make([]string, len(items))
	for index, item := range items {
		var held struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(item, &held); err != nil {
			t.Fatalf("decode a listed handoff %s: %v", item, err)
		}
		ids[index] = held.ID
	}
	return ids
}

func TestHandoffsListsAnIssuesHandoffsAsTheIssuesAddressDoes(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "LIST", "Listed handoffs", "spec").Key
	other := apitest.CreateInteractionIssue(t, handler, "ELSE", "Another issue's handoffs", "spec").Key
	foreign := apitest.RecordedHandoff(t, handler, other, "plan", `{"step":"another issue's"}`).ID
	var ids []string
	for index, phase := range []string{"plan", "implement", "implement", "review", "implement"} {
		ids = append(ids, apitest.RecordedHandoff(t, handler, issue, phase, fmt.Sprintf(`{"summary":"Shipped the **parser**, part %d."}`, index)).ID)
	}
	apitest.SeedExec(t, database, "give the phase's first version the newest time", `update handoffs set created_at = now() + interval '1 hour' where id = $1::uuid`, ids[1])
	for _, query := range []string{"", "include=body", "limit=2", "phase=implement", "phase=implement&limit=1&include=body", "phase=tested"} {
		for _, trees := range []bool{false, true} {
			old := apitest.DecodeBody[listedHandoffs](t, apitest.WantStatus(t, "the issue's list ?"+query, apitest.TreesRequest(t, handler, "/api/v2/issues/"+issue+"/handoffs?"+query, trees), http.StatusOK))
			final := apitest.DecodeBody[listedHandoffs](t, apitest.WantStatus(t, "/handoffs ?"+query, apitest.TreesRequest(t, handler, "/api/v2/handoffs?issue="+issue+"&"+query, trees), http.StatusOK))
			if final.Total == nil || *final.Total != *old.Total || len(final.Left) != 0 {
				t.Errorf("/handoffs?%s counts %v and leaves out %v, want the %d of the issue's address and none", query, final.Total, final.Left, *old.Total)
			}
			if !slices.EqualFunc(final.Items, old.Items, func(a, b json.RawMessage) bool { return string(a) == string(b) }) {
				t.Errorf("/handoffs?%s, trees %t, lists\n\t%s\nwant what the issue's address lists\n\t%s", query, trees, final.Items, old.Items)
			}
		}
	}
	read := func(query string) listedHandoffs {
		t.Helper()
		return apitest.DecodeBody[listedHandoffs](t, apitest.WantStatus(t, "/handoffs ?"+query, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/handoffs?issue="+issue+"&"+query, nil, "alice"), http.StatusOK))
	}
	if newest, ofPhase := handoffIDsOf(t, read("limit=1").Items), handoffIDsOf(t, read("phase=implement").Items); !slices.Equal(newest, ids[1:2]) || !slices.Equal(ofPhase, []string{ids[1], ids[4], ids[2]}) {
		t.Errorf("the newest handoff is %v and the phase lists %v, want %v and the phase by time, not by version", newest, ofPhase, ids[1:2])
	}
	if counted := read("limit=0"); counted.Items == nil || len(counted.Items) != 0 || *counted.Total != 5 {
		t.Errorf("limit=0 answers %s of %d, want no row and the count 5", counted.Items, *counted.Total)
	}
	if picked := read("ids=" + foreign + "," + ids[0] + "," + uuid.NewString() + "," + ids[3]); !slices.Equal(handoffIDsOf(t, picked.Items), []string{ids[3], ids[0]}) || *picked.Total != 2 {
		t.Errorf("ids= answers %s of %d, want the two that this issue holds", picked.Items, *picked.Total)
	}
	if picked := read("phase=implement&ids=" + ids[1] + "," + ids[3]); !slices.Equal(handoffIDsOf(t, picked.Items), ids[1:2]) || *picked.Total != 1 {
		t.Errorf("phase= and ids= together answer %s of %d, want the one that both keep", picked.Items, *picked.Total)
	}
	var followed []string
	for next := "/api/v2/handoffs?phase=implement&limit=1&issue=" + issue; next != ""; {
		page := apitest.DecodeBody[listedHandoffs](t, apitest.WantStatus(t, next, apitest.DispatchRequest(t, handler, http.MethodGet, next, nil, "alice"), http.StatusOK))
		if followed = append(followed, handoffIDsOf(t, page.Items)...); *page.Total != 3 || len(followed) > 3 {
			t.Fatalf("%s: lists %v of %d so far, want the 3 of the phase", next, followed, *page.Total)
		}
		next = ""
		if page.Next != nil {
			next = *page.Next
		}
	}
	if want := []string{ids[1], ids[4], ids[2]}; !slices.Equal(followed, want) {
		t.Errorf("the pages of the phase hold %v, want %v, each once", followed, want)
	}
	apitest.SeedExec(t, database, "give every handoff one time", `update handoffs set created_at = '2026-12-01T00:00:00Z' where issue_key = $1`, issue)
	want := slices.Sorted(slices.Values(ids))
	slices.Reverse(want)
	if got := handoffIDsOf(t, read("").Items); !slices.Equal(got, want) {
		t.Errorf("handoffs of one time are listed as %v, want them by id from the last, %v", got, want)
	}
	apitest.SeedExec(t, database, "more handoffs than one page holds", `insert into handoffs (issue_key, phase, version, body, author)
		select $1, 'retro', n, '{}', '{"kind":"session","id":"ses_many"}'::jsonb from generate_series(1, 50) n`, issue)
	page := read("")
	if len(page.Items) != 50 || *page.Total != 55 || page.Next == nil {
		t.Fatalf("a list with no limit holds %d of %d, next %v, want 50 of 55 and a next page", len(page.Items), *page.Total, page.Next)
	}
	rest := apitest.DecodeBody[listedHandoffs](t, apitest.WantStatus(t, *page.Next, apitest.DispatchRequest(t, handler, http.MethodGet, *page.Next, nil, "alice"), http.StatusOK))
	rows, err := database.Pool.Query(t.Context(), `select id::text from handoffs where issue_key = $1 order by created_at desc, id desc`, issue)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if read := append(handoffIDsOf(t, page.Items), handoffIDsOf(t, rest.Items)...); !slices.Equal(read, stored) || *rest.Total != 55 || rest.Next != nil {
		t.Errorf("both pages hold %v of %d, next %v, want the 55 stored rows %v and no further page", read, *rest.Total, rest.Next, stored)
	}
	if picked := read("limit=2&ids=" + strings.Join(ids, ",")); len(picked.Items) != 2 || *picked.Total != 5 {
		t.Errorf("limit=2 of five ids holds %d of %d, want 2 of 5", len(picked.Items), *picked.Total)
	}
}

// TestHandoffsAnswersTheSameInEachStateOfRowSecurity lists the handoffs of an issue of a public project, of one of a private
// project and of no issue, beside a request pool. Each caller gets the same answers in each state, with the status and the code
// of the issue's own address, and the database role shows that the route's own statements ran as a request. At the end the
// handoffs of the public issue are hidden from the role of requests, and then the issue: the route reads both in that role.
func TestHandoffsAnswersTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const outsider, listed, unlisted = "erin@example.com", "carol@example.com", "dave@example.com"
	const ownDaemon, publicDaemon = "the private project's own daemon", "the public project's own daemon"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules),
	})
	held := func(project, title string) (issue, handoff string) {
		t.Helper()
		issue, handoff = rig.Issue(t, project, title, nil), uuid.NewString()
		apitest.SeedExec(t, rig.Database, "the handoff of "+issue, `insert into handoffs (id, issue_key, phase, version, body, author)
			values ($1::uuid, $2, 'plan', 1, '{}', '{"kind":"session","id":"ses_listed"}'::jsonb)`, handoff, issue)
		return issue, handoff
	}
	public, publicHandoff := held(apitest.BrokerTestProject, "An issue that everybody reads")
	private, privateHandoff := held(apitest.PrivateTestProject, "An issue of a private project")
	missing := apitest.BrokerTestProject + "-999"
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	for bearer, project := range map[string]string{ownDaemon: apitest.PrivateTestProject, publicDaemon: apitest.BrokerTestProject} {
		daemon := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, project)
		daemon.Person = apitest.UnlistedPerson
		rig.Broker.Says(bearer, daemon)
	}

	path := func(issue string) string { return "/api/v2/handoffs?include=body&issue=" + issue }
	type caller struct {
		name            string
		send            func(path string) *httptest.ResponseRecorder
		public, private bool
	}
	person := func(name, login string, public, private bool) caller {
		return caller{name, func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
		}, public, private}
	}
	bearer := func(name, token string, public, private bool) caller {
		return caller{name, func(path string) *httptest.ResponseRecorder {
			return rig.Send(t, token, http.MethodGet, path, nil)
		}, public, private}
	}
	full := []caller{
		person("a member", apitest.BrokerTestPerson, true, true),
		person("a full member who isn't on the list", outsider, true, false),
		bearer(ownDaemon+", whose person isn't on the list", ownDaemon, true, true),
		bearer(publicDaemon+", whose person isn't on the list", publicDaemon, true, false),
		bearer("a member's token for the private project", apitest.NamingToken, true, true),
		bearer("a member's token for the public project", apitest.ScopedToken, true, false),
	}
	limited := []caller{
		person("a limited member on the list", listed, false, true),
		person("a limited member who isn't on the list", unlisted, true, false),
	}
	requireListed := func(who string, answer *httptest.ResponseRecorder, want ...string) {
		t.Helper()
		list := apitest.DecodeBody[listedHandoffs](t, apitest.WantStatus(t, who, answer, http.StatusOK))
		if got := handoffIDsOf(t, list.Items); !slices.Equal(got, want) || *list.Total != len(want) {
			t.Errorf("%s: the list holds %v of %d, want %v", who, got, *list.Total, want)
		}
	}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, listed, "restricted", apitest.PrivateTestProject)
		testserver.SeedMember(t, rig.Database, rig.Deps, unlisted, "restricted", apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		callers := full
		if state.Policies {
			callers = slices.Concat(full, limited)
		}
		state.RequireRole(t, "the handoffs", func() {
			for _, caller := range callers {
				who := "while " + state.Name + ", " + caller.name
				gone := caller.send(path(missing))
				apitest.RequireRefused(t, gone, http.StatusNotFound, "ISSUE_NOT_FOUND")
				for _, issue := range []struct {
					key, handoff string
					sees         bool
				}{{public, publicHandoff, caller.public}, {private, privateHandoff, caller.private}} {
					answer := caller.send(path(issue.key))
					if issue.sees {
						requireListed(who+", at "+issue.key, answer, issue.handoff)
						continue
					}
					if got := strings.ReplaceAll(answer.Body.String(), issue.key, missing); answer.Code != gone.Code || got != gone.Body.String() {
						t.Errorf("%s, at %s: %d %s, want what no issue answers, %d %s", who, issue.key, answer.Code, answer.Body, gone.Code, gone.Body)
					}
				}
			}
		})
		for _, caller := range callers {
			for _, issue := range []string{public, private, missing} {
				list, issues := caller.send(path(issue)), caller.send("/api/v2/issues/"+issue+"/handoffs?include=body")
				if list.Code == http.StatusOK && issues.Code == http.StatusOK {
					continue
				}
				code, _ := testserver.RefusalOf(t, list)
				if want, _ := testserver.RefusalOf(t, issues); list.Code != issues.Code || code != want {
					t.Errorf("while %s, %s, at %s: %d %s, want %d %s as the issue's own address answers",
						state.Name, caller.name, issue, list.Code, code, issues.Code, want)
				}
			}
		}
	})

	storetest.HideFromRequests(t, rig.Database, "handoffs", `issue_key = '`+public+`'`)
	requireListed("a member, with the handoffs hidden from the role of requests", full[0].send(path(public)))
	storetest.HideFromRequests(t, rig.Database, "issues", `key = '`+public+`'`)
	for _, query := range []string{"", "&phase=Plan"} {
		apitest.RequireRefused(t, full[0].send(path(public)+query), http.StatusNotFound, "ISSUE_NOT_FOUND")
	}
}

func TestHandoffsLeavesOutTheTextsPastItsBoundAndNamesThem(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "LARGE", "Large handoffs", "spec").Key
	var ids []string
	texts := map[string]string{}
	record := func(phase, text string) {
		t.Helper()
		id := apitest.RecordedHandoff(t, handler, issue, phase, text).ID
		ids, texts[id] = append([]string{id}, ids...), text
	}
	requireTexts := func(what string, trees bool, fit int) {
		t.Helper()
		list := apitest.DecodeBody[listedHandoffs](t, apitest.TreesRequest(t, handler, "/api/v2/handoffs?include=body&issue="+issue, trees))
		page := ids[:min(len(ids), 20)]
		if listed := handoffIDsOf(t, list.Items); !slices.Equal(listed, page) || !slices.Equal(list.Left, page[fit:]) || *list.Total != len(ids) {
			t.Fatalf("%s: lists %v of %d and leaves out %v, want %v of %d and the texts of the first %d", what, listed, *list.Total, list.Left, page, len(ids), fit)
		}
		for index, item := range list.Items {
			var held wireHandoffBody
			if err := json.Unmarshal(item, &held); err != nil {
				t.Fatalf("%s: decode %.300s: %v", what, item, err)
			}
			if index >= fit && held.Body != nil || index < fit && (held.Body == nil || *held.Body != texts[held.ID]) {
				t.Errorf("%s: item %d is %.300s, want the recorded text in the first %d and no other", what, index, item, fit)
			}
			if got, want := held.FieldTrees != nil, trees && index < fit; got != want {
				t.Errorf("%s: item %d holds trees: %t, want %t", what, index, got, want)
			}
		}
	}
	for index := range 5 {
		record("large", handoffBodySentAs(t, fmt.Sprint(index), 250_000))
	}
	requireTexts("five texts", false, 4)
	requireTexts("five texts with their trees", true, 2)
	asked := []string{ids[4], ids[0], ids[3], ids[1], ids[2]}
	for trees, fit := range map[bool]int{false: 4, true: 2} {
		list := apitest.DecodeBody[listedHandoffs](t, apitest.TreesRequest(t, handler, "/api/v2/handoffs?include=body&issue="+issue+"&ids="+strings.Join(asked, ","), trees))
		if listed := handoffIDsOf(t, list.Items); !slices.Equal(listed, ids) || !slices.Equal(list.Left, asked[fit:]) {
			t.Errorf("five ids, trees %t: lists %v and leaves out %v, want %v, newest first, and the last ones asked, %v", trees, listed, list.Left, ids, asked[fit:])
		}
		for index, item := range list.Items {
			var held wireHandoffBody
			if err := json.Unmarshal(item, &held); err != nil {
				t.Fatalf("five ids: decode %.300s: %v", item, err)
			}
			if first := slices.Index(asked, held.ID) < fit; (held.Body != nil) != first || first && *held.Body != texts[held.ID] {
				t.Errorf("five ids, trees %t: item %d is %.300s, want the recorded texts of the first %d asked, %v, and no other", trees, index, item, fit, asked[:fit])
			}
		}
	}
	for range 16 {
		record("small", `{}`)
	}
	requireTexts("more texts than one page holds", false, 20)
	full := apitest.DecodeBody[listedHandoffs](t, apitest.TreesRequest(t, handler, "/api/v2/handoffs?include=body&issue="+issue, false))
	behind := apitest.WantStatus(t, "the page behind the first 20 texts", apitest.TreesRequest(t, handler, *full.Next, true), http.StatusOK)
	var oldest wireHandoffBody
	if last := apitest.DecodeBody[listedHandoffs](t, behind); len(last.Items) != 1 || last.Next != nil || len(last.Left) != 0 {
		t.Errorf("the page behind the first 20 texts lists %d, next %v and leaves out %v, want the oldest alone", len(last.Items), last.Next, last.Left)
	} else if err := json.Unmarshal(last.Items[0], &oldest); err != nil || oldest.ID != ids[20] || oldest.Body == nil || *oldest.Body != texts[ids[20]] || oldest.FieldTrees == nil {
		t.Errorf("the page behind the first 20 texts holds %.300s, %v, want the text of %s with its trees", last.Items[0], err, ids[20])
	}
	record("escaped", `{"text":"`+strings.Repeat("<", contracts.HandoffBodiesMaxBytes/len(`\u003c`))+`"}`)
	requireTexts("a first text that passes the bound alone", false, 1)
}

func TestHandoffsRefusesWhatItDoesNotRead(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "LIST", "Refused lists", "spec").Key
	other := apitest.CreateInteractionIssue(t, handler, "ELSE", "Another issue", "spec").Key
	for range 2 {
		apitest.RecordedHandoff(t, handler, issue, "plan", `{}`)
	}
	first := apitest.DecodeBody[listedHandoffs](t, apitest.WantStatus(t, "the first page", apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/handoffs?limit=1&issue="+issue, nil, "alice"), http.StatusOK))
	_, query, _ := strings.Cut(*first.Next, "?")
	inPhase := apitest.DecodeBody[listedHandoffs](t, apitest.WantStatus(t, "the first page of a phase", apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/handoffs?limit=1&phase=plan&issue="+issue, nil, "alice"), http.StatusOK))
	_, ofPhase, _ := strings.Cut(*inPhase.Next, "?")
	tooMany := make([]string, contracts.HandoffBodiesMaxIDs+1)
	for index := range tooMany {
		tooMany[index] = uuid.NewString()
	}
	for _, refused := range []struct {
		query, code string
		status      int
		says        []string
	}{
		{"", "INVALID_INPUT", http.StatusBadRequest, []string{"issue"}},
		{"ids=" + uuid.NewString(), "INVALID_INPUT", http.StatusBadRequest, []string{"issue"}},
		{"issue=LIST-999", "ISSUE_NOT_FOUND", http.StatusNotFound, []string{"LIST-999"}},
		{"issue=LIST-999&phase=Plan", "ISSUE_NOT_FOUND", http.StatusNotFound, []string{"LIST-999"}},
		{"issue=" + issue + "&phase=Plan", "INVALID_INPUT", http.StatusBadRequest, []string{"phase"}},
		{"issue=" + issue + "&limit=201", "INVALID_INPUT", http.StatusBadRequest, []string{"limit", "200"}},
		{"issue=" + issue + "&limit=-1", "INVALID_INPUT", http.StatusBadRequest, []string{"limit"}},
		{"issue=" + issue + "&limit=x", "INVALID_INPUT", http.StatusBadRequest, []string{"limit"}},
		{"issue=" + issue + "&limit=+2", "INVALID_INPUT", http.StatusBadRequest, []string{"limit"}},
		{"issue=" + issue + "&limit=", "INVALID_INPUT", http.StatusBadRequest, []string{"limit"}},
		{"issue=" + issue + "&limit=1&limit=2", "INVALID_INPUT", http.StatusBadRequest, []string{"limit"}},
		{"issue=" + issue + "&include=body&limit=21", "INVALID_INPUT", http.StatusBadRequest, []string{"limit", "from 0 to 20"}},
		{"issue=" + issue + "&sort=-version", "QUERY_KEY_UNKNOWN", http.StatusBadRequest, []string{"sort"}},
		{"issue=" + issue + "&offset=1", "QUERY_KEY_UNKNOWN", http.StatusBadRequest, []string{"offset", "issue", "phase", "ids", "include", "limit", "page_token"}},
		{"issue=" + issue + "&ids=", "INVALID_INPUT", http.StatusBadRequest, []string{"ids"}},
		{"issue=" + issue + "&ids=first", "INVALID_INPUT", http.StatusBadRequest, []string{"ids", "first"}},
		{"issue=" + issue + "&ids=" + strings.Join(tooMany, ","), "CAP_EXCEEDED", http.StatusBadRequest, []string{"ids", "at most"}},
		{"issue=" + issue + "&page_token=first", "PAGE_TOKEN_INVALID", http.StatusBadRequest, []string{"page_token"}},
		{query + "&phase=plan", "PAGE_TOKEN_FILTERS", http.StatusBadRequest, []string{"other filters"}},
		{strings.Replace(ofPhase, "phase=plan", "", 1), "PAGE_TOKEN_FILTERS", http.StatusBadRequest, []string{"other filters"}},
		{strings.Replace(query, "issue="+issue, "issue="+other, 1), "PAGE_TOKEN_FILTERS", http.StatusBadRequest, []string{"other filters"}},
	} {
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/handoffs?"+refused.query, nil, "alice")
		code, words := testserver.RefusalOf(t, answer)
		if answer.Code != refused.status || code != refused.code {
			t.Errorf("?%.80s answers %d %s, want %d %s", refused.query, answer.Code, answer.Body.String(), refused.status, refused.code)
		}
		for _, word := range refused.says {
			if !strings.Contains(words, word) {
				t.Errorf("?%.80s says %q, want it to name %s", refused.query, words, word)
			}
		}
	}
	const past = "as_of=2026-12-01T00:00:00Z"
	old := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/handoffs?"+past, nil, "alice")
	answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/handoffs?issue="+issue+"&"+past, nil, "alice")
	oldCode, _ := testserver.RefusalOf(t, old)
	if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusBadRequest || answer.Code != old.Code || code != oldCode {
		t.Errorf("a past time answers %d %s, want the 400 of the issue's address, %d %s", answer.Code, code, old.Code, oldCode)
	}
}
