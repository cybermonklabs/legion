//go:build testhooks

package inbox_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

type followListed struct {
	Agent, Title string
	Node         struct{ Kind, ID string }
	How          string
	Since        *time.Time
	Subscription *struct{}
}

func newFollowsFixture(t *testing.T) *testserver.AnswersFixture {
	t.Helper()
	return testserver.NewAnswersFixtureServing(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
}

func sendFollow(t *testing.T, f *testserver.AnswersFixture, method, target string, body map[string]any, caller string) *httptest.ResponseRecorder {
	t.Helper()
	if !strings.HasPrefix(caller, "session-") {
		return apitest.DispatchRequest(t, f.Handler, method, target, body, caller)
	}
	body["actor"] = apitest.AnswersActor(caller)
	return apitest.SessionRequest(t, f.Handler, method, target, body)
}

func followsOf(t *testing.T, f *testserver.AnswersFixture, query, reader string) []followListed {
	t.Helper()
	response := sendFollow(t, f, http.MethodGet, "/api/v2/follows?"+query, nil, reader)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /follows?%s as %s: status=%d body=%s", query, reader, response.Code, response.Body.String())
	}
	page := apitest.DecodeBody[struct {
		Items []followListed
		Total int
	}](t, response)
	if page.Total != len(page.Items) {
		t.Fatalf("GET /follows?%s: total %d of %d items", query, page.Total, len(page.Items))
	}
	return page.Items
}

func whyOf(rows []followListed) map[string]string {
	why := map[string]string{}
	for _, row := range rows {
		why[row.Agent] = row.How
	}
	return why
}

func putFollow(t *testing.T, f *testserver.AnswersFixture, session, node, kind, state string) map[string]any {
	t.Helper()
	response := sendFollow(t, f, http.MethodPut, "/api/v2/follows/"+session+"/"+node, map[string]any{"kind": kind, "state": state}, session)
	if response.Code != http.StatusOK {
		t.Fatalf("PUT /follows of %s at %s %s: status=%d body=%s, want 200", session, kind, state, response.Code, response.Body.String())
	}
	var answer map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	named := answer["node"].(map[string]any)
	if answer["agent"] != session || answer["state"] != state || named["kind"] != kind {
		t.Fatalf("PUT /follows of %s at %s %s answers %s", session, kind, state, response.Body.String())
	}
	return answer
}

func followLinks(t *testing.T, f *testserver.AnswersFixture, askID, session string) (links []bool, removed int) {
	t.Helper()
	rows, err := f.Database.Pool.Query(context.Background(), `
		select asserted from graph_tuples
		where from_kind = 'ask' and from_id = $1 and kind = 'followed_by' and to_kind = 'session' and to_id = $2 order by seq`, askID, session)
	if err == nil {
		links, err = pgx.CollectRows(rows, pgx.RowTo[bool])
	}
	if err != nil {
		t.Fatal(err)
	}
	return links, f.Count(t, `select count(*) from events where type = 'ask.follower_removed' and payload ->> 'ask_id' = $1 and payload ->> 'session_id' = $2`, askID, session)
}

// A writer of the issue's spec hears of a question that it never followed. It stops, and hears no more until it writes
// in the question's thread. The old address refuses the same stop, on a copy of the data of its own, and stores nothing.
func TestASpecsWriterStopsHearingOfAQuestionUntilItWritesThere(t *testing.T) {
	t.Parallel()
	credited := func() (*testserver.AnswersFixture, string) {
		t.Helper()
		f := newFollowsFixture(t)
		f.Credit(t, map[string]any{"kind": "session", "id": apitest.AnswersOther})
		return f, f.Ask(t, apitest.AnswersSession, "Which day do we cut the release?")
	}
	older, asked := credited()
	old := sendFollow(t, older, http.MethodDelete, "/api/v2/asks/"+asked+"/followers/"+apitest.AnswersOther, map[string]any{}, apitest.AnswersOther)
	if links, removed := followLinks(t, older, asked, apitest.AnswersOther); old.Code != http.StatusNotFound || !strings.Contains(old.Body.String(), "FOLLOWER_NOT_FOUND") || len(links) != 0 || removed != 0 {
		t.Fatalf("the old address answers %d %s and stores %v, %d events: want 404 FOLLOWER_NOT_FOUND and nothing", old.Code, old.Body.String(), links, removed)
	}

	f, ask := credited()
	said := func(body string) string {
		t.Helper()
		comment := f.Comment(t, map[string]any{"body": body, "ask_id": ask}, "alice")
		f.PublishOutbox(t)
		return comment
	}
	if first := said("Friday?"); !f.Reaches(t, first, apitest.AnswersOther) || !f.Reaches(t, first, apitest.AnswersSession) {
		t.Fatal("a person's comment on the question did not reach its asker and the spec's writer")
	}
	if why := whyOf(followsOf(t, f, "node="+ask, "alice")); len(why) != 2 || why[apitest.AnswersSession] != recipients.HowExplicit || why[apitest.AnswersOther] != recipients.HowSpec {
		t.Fatalf("who follows the question = %v, want its asker (explicit) and the spec's writer (spec)", why)
	}

	stopped := putFollow(t, f, apitest.AnswersOther, ask, "ask", "stopped")
	if stopped["since"] == nil {
		t.Errorf("the leave has no time: %v", stopped)
	}
	again := putFollow(t, f, apitest.AnswersOther, ask, "ask", "stopped")
	if links, removed := followLinks(t, f, ask, apitest.AnswersOther); fmt.Sprint(links) != "[false]" || removed != 1 || again["since"] != stopped["since"] {
		t.Fatalf("after two stops: links %v, %d events, since %v and %v; want one leave, one event and one time", links, removed, stopped["since"], again["since"])
	}
	if why := whyOf(followsOf(t, f, "node="+ask, "alice")); len(why) != 1 || why[apitest.AnswersSession] == "" {
		t.Fatalf("who follows the question after the stop = %v, want its asker alone", why)
	}
	if second := said("Or Monday?"); f.Reaches(t, second, apitest.AnswersOther) || !f.Reaches(t, second, apitest.AnswersSession) {
		t.Fatal("after the stop a person's comment reached the spec's writer, or not the asker")
	}

	const heir = "session-heir"
	f.Credit(t, map[string]any{"kind": "session", "id": heir})
	if told := said("Who cuts it?"); !f.Reaches(t, told, heir) || f.Reaches(t, told, apitest.AnswersOther) {
		t.Fatal("a person's comment did not reach the session that wrote the spec next, or reached the one that left")
	}

	f.Comment(t, map[string]any{"body": "Monday is a holiday.", "ask_id": ask}, apitest.AnswersOther)
	if why := whyOf(followsOf(t, f, "node="+ask, "alice")); why[apitest.AnswersOther] != recipients.HowExplicit {
		t.Fatalf("who follows the question after its writer wrote there = %v, want the writer again", why)
	}
	if third := said("Friday, then."); !f.Reaches(t, third, apitest.AnswersOther) {
		t.Fatal("a person's comment did not reach the spec's writer, which wrote in the thread after its leave")
	}
}

// A follow and a stop store here what the older address stores, and a person's words then reach the agent alike. The
// answers differ: here a stop has one too, each names the node and its state, and the time stands in place of the title
// and of how the agent hears of a thread. Each request runs on a copy of the data of its own: on one copy the second would
// find what the first left.
func TestAFollowAndAStopStoreWhatTheOlderAddressStores(t *testing.T) {
	t.Parallel()
	const agent = apitest.AnswersOther
	for _, pair := range []struct {
		kind, state, method string
		older               int
		answers             string
		stored              string
		reached             bool
	}{
		{"ask", "following", http.MethodPut, http.StatusOK, "session_id since", "[ask.follower_added] [ask true]", true},
		{"ask", "stopped", http.MethodDelete, http.StatusNoContent, "", "[ask.follower_removed] [ask true, ask false]", false},
		{"comment", "following", http.MethodPut, http.StatusOK, "how session_id title", "[thread.follower_added] [comment true]", true},
		{"comment", "stopped", http.MethodDelete, http.StatusNoContent, "", "[thread.follower_removed] [comment true, comment false]", false},
	} {
		for _, here := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s %s, here %t", pair.kind, pair.state, here), func(t *testing.T) {
				f := newFollowsFixture(t)
				var node, under string
				if pair.kind == "ask" {
					node, under = f.Ask(t, apitest.AnswersSession, "Which day do we cut the release?"), "ask_id"
				} else {
					node, under = f.Comment(t, map[string]any{"body": "The notes are ready."}, "alice"), "reply_to"
				}
				older := "/api/v2/" + pair.kind + "s/" + node + "/followers/" + agent
				if pair.state == "stopped" {
					apitest.RequireTaken(t, "the follow that the stop ends", sendFollow(t, f, http.MethodPut, older, map[string]any{}, agent), http.StatusOK)
				}
				before := f.Count(t, `select coalesce(max(id), 0) from events`)

				method, target, body, status, members := pair.method, older, map[string]any{}, pair.older, pair.answers
				if here {
					members = "agent node since state"
					method, target, body, status = http.MethodPut, "/api/v2/follows/"+agent+"/"+node, map[string]any{"kind": pair.kind, "state": pair.state}, http.StatusOK
				}
				answer := sendFollow(t, f, method, target, body, agent)
				told := map[string]any{}
				if answer.Body.Len() > 0 {
					told = apitest.DecodeBody[map[string]any](t, answer)
				}
				delete(told, "write_recipients")
				if got := strings.Join(slices.Sorted(maps.Keys(told)), " "); answer.Code != status || got != members {
					t.Errorf("%s %s: %d %s, want %d with the members %q", method, target, answer.Code, answer.Body.String(), status, members)
				}
				if named, names := told["session_id"]; names && named != agent || here && told["agent"] != agent {
					t.Errorf("%s %s names %v, want %s", method, target, told, agent)
				}
				var stored string
				if err := f.Database.Pool.QueryRow(context.Background(), `
					select format('[%s] [%s]',
						(select string_agg(type, ', ' order by id) from events where id > $1 and type like '%follower%'),
						(select string_agg(from_kind || ' ' || asserted::text, ', ' order by seq) from graph_tuples
						 where kind = 'followed_by' and to_kind = 'session' and to_id = $2))`, before, agent).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				if stored != pair.stored {
					t.Errorf("%s %s stores the events and the links %s, want %s", method, target, stored, pair.stored)
				}
				said := f.Comment(t, map[string]any{"body": "Is it Friday?", under: node}, "alice")
				f.PublishOutbox(t)
				if reached := f.Reaches(t, said, agent); reached != pair.reached {
					t.Errorf("after %s %s a person's comment reaches the agent: %t, want %t", method, target, reached, pair.reached)
				}
			})
		}
	}
}

// Who follows a question is told here as the older list tells it: the same agents in the order of their ids, each since the
// same time. The title and the reason are new.
func TestWhoFollowsAQuestionIsToldAsTheOlderListTellsIt(t *testing.T) {
	t.Parallel()
	f := newFollowsFixture(t)
	ask := f.Ask(t, apitest.AnswersSession, "Which day do we cut the release?")
	f.Follow(t, http.MethodPut, ask, "session-z")
	f.Follow(t, http.MethodPut, ask, "session-0")
	older := apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v1/asks/"+ask+"/followers", nil, "alice")
	apitest.RequireTaken(t, "the older list", older, http.StatusOK)
	followers := apitest.DecodeBody[askroutes.AskFollowersRead](t, older).Followers
	slices.SortFunc(followers, func(a, b model.AskFollower) int { return strings.Compare(a.SessionID, b.SessionID) })
	rows := followsOf(t, f, "node="+ask, "alice")
	if len(rows) != 3 || len(followers) != len(rows) {
		t.Fatalf("the list has %d agents and the older one %d, want three", len(rows), len(followers))
	}
	for index, row := range rows {
		if was := followers[index]; row.Agent != was.SessionID || row.Since == nil || !row.Since.Equal(was.Since) || row.How != recipients.HowExplicit || row.Node.ID != ask {
			t.Errorf("the row %+v tells otherwise than the older one %+v", row, was)
		}
	}
}

// A repeat with the key of a follow gets the first answer again, and nothing where the caller no longer sees the node.
func TestAFollowSentAgainWithItsKeyIsJudgedAgain(t *testing.T) {
	t.Parallel()
	f := newFollowsFixture(t)
	nodes := map[string]string{"ask": f.Ask(t, apitest.AnswersSession, "Which day do we cut the release?"), "comment": f.Comment(t, map[string]any{"body": "The notes are ready."}, "alice")}
	send := func(kind, node, key string) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, f.Handler, http.MethodPut, "/api/v2/follows/"+apitest.AnswersOther+"/"+node, map[string]any{"kind": kind, "state": "following"}, "bob", key)
	}
	key := func(kind string) string { return "a-follow-of-" + kind }
	first := map[string]string{}
	for kind, node := range nodes {
		answer := send(kind, node, key(kind))
		apitest.RequireTaken(t, "a follow of the "+kind, answer, http.StatusOK)
		first[kind] = answer.Body.String()
		if again := send(kind, node, key(kind)); again.Code != http.StatusOK || again.Body.String() != first[kind] || !apitest.Replayed(again) {
			t.Errorf("the same follow again: %d %s, want the first answer %s", again.Code, again.Body.String(), first[kind])
		}
	}
	if added := f.Count(t, `select count(*) from events where type in ('ask.follower_added', 'thread.follower_added') and payload ->> 'session_id' = $1`, apitest.AnswersOther); added != 2 {
		t.Errorf("the two follows, each sent twice, left %d events, want two", added)
	}
	project, _, _ := strings.Cut(f.Issue, "-")
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, project)
	for kind, node := range nodes {
		missing := uuid.NewString()
		hidden, unknown := send(kind, node, key(kind)), send(kind, missing, uuid.NewString())
		if hidden.Code != http.StatusNotFound || strings.ReplaceAll(hidden.Body.String(), node, missing) != unknown.Body.String() {
			t.Errorf("the follow of a %s that is hidden now, sent again: %d %s, want what an unknown one answers: %d %s", kind, hidden.Code, hidden.Body.String(), unknown.Code, unknown.Body.String())
		}
	}
}

// A follow whose answer was lost is not made again: its repeat is told that the write stands.
func TestAFollowWhoseAnswerIsLostIsNotMadeAgain(t *testing.T) {
	t.Parallel()
	f := newFollowsFixture(t)
	nodes := map[string]string{"ask": f.Ask(t, apitest.AnswersSession, "Which day do we cut the release?"), "comment": f.Comment(t, map[string]any{"body": "The notes are ready."}, "alice")}
	for kind, node := range nodes {
		key := "a-follow-of-" + kind
		send := func() *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, f.Handler, http.MethodPut, "/api/v2/follows/"+apitest.AnswersOther+"/"+node, map[string]any{"kind": kind, "state": "following"}, "bob", key)
		}
		apitest.RequireTaken(t, "a follow of the "+kind, send(), http.StatusOK)
		apitest.LoseAnswer(t, f.Database, key)
		if again := send(); again.Code != http.StatusConflict || apitest.RefusalCode(again.Body.Bytes()) != contracts.IdempotencyKeyCommitted {
			t.Errorf("the follow of the %s, sent again: %d %s, want 409 %s", kind, again.Code, again.Body.String(), contracts.IdempotencyKeyCommitted)
		}
	}
	if added := f.Count(t, `select count(*) from events where type in ('ask.follower_added', 'thread.follower_added') and payload ->> 'session_id' = $1`, apitest.AnswersOther); added != len(nodes) {
		t.Errorf("the two follows, each sent twice, left %d events, want two", added)
	}
}

// A writer of the issue's spec that follows a question by a row with no link leaves it for good: the row goes, and the leave
// is stored.
func TestASpecsWriterLeavesAQuestionThatItFollowsWithNoLink(t *testing.T) {
	t.Parallel()
	f := newFollowsFixture(t)
	f.Credit(t, map[string]any{"kind": "session", "id": apitest.AnswersOther})
	ask := f.Ask(t, apitest.AnswersSession, "Which day do we cut the release?")
	facts.LetRowsDiffer(t, f.Database.Pool)
	apitest.SeedExec(t, f.Database, "a follow with no link", `insert into ask_followers (ask_id, session_id) values ($1, $2)`, ask, apitest.AnswersOther)
	putFollow(t, f, apitest.AnswersOther, ask, "ask", "stopped")
	links, removed := followLinks(t, f, ask, apitest.AnswersOther)
	if rows := f.Count(t, `select count(*) from ask_followers where ask_id = $1 and session_id = $2`, ask, apitest.AnswersOther); rows != 0 || fmt.Sprint(links) != "[false]" || removed != 1 {
		t.Fatalf("the stop leaves %d rows, links %v and %d events, want no row, one leave and one event", rows, links, removed)
	}
	comment := f.Comment(t, map[string]any{"body": "Friday?", "ask_id": ask}, "alice")
	f.PublishOutbox(t)
	if f.Reaches(t, comment, apitest.AnswersOther) || !f.Reaches(t, comment, apitest.AnswersSession) {
		t.Fatal("after the stop a person's comment reached the spec's writer, or not the asker")
	}
	if why := whyOf(followsOf(t, f, "node="+ask, "alice")); why[apitest.AnswersOther] != "" {
		t.Fatalf("who follows the question after the stop = %v, want no writer of the spec", why)
	}
}

// A row of ask_followers that goes away without a leave is none: the spec's writer still hears of the question.
func TestAFollowThatGoesAwayWithoutALeaveIsNoLeave(t *testing.T) {
	t.Parallel()
	f := newFollowsFixture(t)
	f.Credit(t, map[string]any{"kind": "session", "id": apitest.AnswersOther})
	ask := f.Ask(t, apitest.AnswersSession, "Which day do we cut the release?")
	putFollow(t, f, apitest.AnswersOther, ask, "ask", "following")
	apitest.SeedExec(t, f.Database, "the follow's row gone", `delete from ask_followers where ask_id = $1 and session_id = $2`, ask, apitest.AnswersOther)
	if why := whyOf(followsOf(t, f, "node="+ask, "alice")); why[apitest.AnswersOther] != recipients.HowSpec {
		t.Fatalf("who follows the question = %v, want the spec's writer by the spec", why)
	}
	comment := f.Comment(t, map[string]any{"body": "Friday?", "ask_id": ask}, "alice")
	f.PublishOutbox(t)
	if !f.Reaches(t, comment, apitest.AnswersOther) {
		t.Fatal("a person's comment did not reach the spec's writer, which never left")
	}
}

// Every change of a question's follow shows in what the agent follows, and a thread is followed and left by any of its
// comments. A comment under a question stands for the question in the list, and is refused by the write.
func TestAnAgentFollowsAndLeavesQuestionsAndThreads(t *testing.T) {
	t.Parallel()
	f := newFollowsFixture(t)
	ask := f.Ask(t, apitest.AnswersSession, "Which day do we cut the release?")
	under := f.Comment(t, map[string]any{"body": "Friday?", "ask_id": ask}, "alice")
	mine := func() string {
		t.Helper()
		var nodes []string
		for _, row := range followsOf(t, f, "agent="+apitest.AnswersOther, "alice") {
			if row.Agent != apitest.AnswersOther || row.Since == nil || row.Subscription != nil {
				t.Fatalf("a row of what the agent follows = %+v", row)
			}
			nodes = append(nodes, row.Node.Kind+" "+row.Node.ID)
		}
		return strings.Join(nodes, ", ")
	}
	if got := mine(); got != "" {
		t.Fatalf("before its first follow the agent follows %q", got)
	}
	for _, step := range []struct{ state, want string }{
		{"following", "ask " + ask}, {"following", "ask " + ask}, {"stopped", ""}, {"stopped", ""}, {"following", "ask " + ask},
	} {
		putFollow(t, f, apitest.AnswersOther, ask, "ask", step.state)
		if got := mine(); got != step.want {
			t.Fatalf("after %s the agent follows %q, want %q", step.state, got, step.want)
		}
	}
	if links, removed := followLinks(t, f, ask, apitest.AnswersOther); fmt.Sprint(links) != "[true false true]" || removed != 1 {
		t.Fatalf("links %v and %d events of a leave, want a follow, a leave and a follow, and one event", links, removed)
	}
	if rows := followsOf(t, f, "node="+under, "alice"); len(rows) != 2 || rows[0].Node.Kind != "ask" || rows[0].Node.ID != ask {
		t.Fatalf("who follows a comment under the question = %+v, want the question's two followers", rows)
	}
	for _, stop := range []struct{ method, target, instead string }{
		{http.MethodPut, "/api/v2/follows/" + apitest.AnswersOther + "/" + under, "(PUT /api/v2/follows/" + apitest.AnswersOther + "/" + ask + " with the kind ask)"},
		{http.MethodDelete, "/api/v2/comments/" + under + "/followers/" + apitest.AnswersOther, "(DELETE /api/v2/asks/" + ask + "/followers/" + apitest.AnswersOther + ")"},
	} {
		body := map[string]any{}
		if stop.method == http.MethodPut {
			body = map[string]any{"kind": "comment", "state": "stopped"}
		}
		refused := sendFollow(t, f, stop.method, stop.target, body, apitest.AnswersOther)
		if said := refused.Body.String(); refused.Code != http.StatusConflict || !strings.Contains(said, "ASK_THREAD") || !strings.Contains(said, stop.instead) {
			t.Fatalf("%s %s, a comment under the question: %d %s, want 409 ASK_THREAD that names %s", stop.method, stop.target, refused.Code, said, stop.instead)
		}
	}

	root := f.Comment(t, map[string]any{"body": "The notes are ready."}, "alice")
	reply := f.Comment(t, map[string]any{"body": "I read them.", "reply_to": root}, apitest.AnswersSession)
	if answer := putFollow(t, f, apitest.AnswersOther, reply, "comment", "following"); answer["node"].(map[string]any)["id"] != root || answer["since"] == nil {
		t.Fatalf("a follow by a reply answers %v, want the thread's first comment %s and a time", answer, root)
	}
	thread := followsOf(t, f, "node="+reply, "alice")
	if why := whyOf(thread); len(why) != 2 || why[apitest.AnswersSession] != recipients.HowWriter || why[apitest.AnswersOther] != recipients.HowExplicit {
		t.Fatalf("who follows the thread = %v, want its writer and its follower", why)
	}
	var here, there []string
	for _, row := range thread {
		here = append(here, fmt.Sprintf("%s %q %s", row.Agent, row.Title, row.How))
	}
	for _, row := range f.ThreadFollowersOf(t, "/api/v2", reply) {
		there = append(there, fmt.Sprintf("%s %q %s", row.SessionID, row.Title, row.How))
	}
	slices.Sort(there)
	if !slices.Equal(here, there) {
		t.Errorf("the list of the thread tells %v, and the older list %v", here, there)
	}
	for _, row := range thread {
		if (row.Since != nil) != (row.How == recipients.HowExplicit) {
			t.Errorf("%+v, want a time for the follow alone", row)
		}
	}
	if got, want := mine(), "ask "+ask+", comment "+root; got != want {
		t.Fatalf("after a follow of the thread the agent follows %q, want %q", got, want)
	}
	if rows := followsOf(t, f, "agent="+apitest.AnswersSession, "alice"); len(rows) != 1 || rows[0].Node.ID != ask {
		t.Fatalf("the thread's writer follows %+v, want its question alone", rows)
	}
	putFollow(t, f, apitest.AnswersOther, root, "comment", "stopped")
	putFollow(t, f, apitest.AnswersSession, root, "comment", "stopped")
	if rows := followsOf(t, f, "node="+root, "alice"); len(rows) != 0 {
		t.Fatalf("who follows the thread that both left = %+v", rows)
	}
	if got := mine(); got != "ask "+ask {
		t.Fatalf("after it left the thread the agent follows %q, want the question", got)
	}
}

// A follower stored under an id that is no address can leave a question and a thread.
func TestAStoredFollowerWhoseIDIsNoAddressCanLeave(t *testing.T) {
	t.Parallel()
	f := newFollowsFixture(t)
	ask := f.Ask(t, apitest.AnswersSession, "Which day do we cut the release?")
	root := f.Comment(t, map[string]any{"body": "The notes are ready."}, "alice")
	for name, agent := range map[string]string{"a wildcard": "TT.victim", "past the bound": strings.Repeat("s", 1025)} {
		apitest.SeedExec(t, f.Database, "a stored follower", `insert into ask_followers (ask_id, session_id) values ($1, $2)`, ask, agent)
		storetest.FollowThreads(t, f.Database, storetest.ThreadFollow{Root: root, Session: agent, Follows: true})
		for kind, node := range map[string]string{"ask": ask, "comment": root} {
			t.Run(kind+", "+name, func(t *testing.T) {
				if why := whyOf(followsOf(t, f, "node="+node, "alice")); why[agent] != recipients.HowExplicit {
					t.Fatalf("before the leave the list has %d agents and not the stored one", len(why))
				}
				left := sendFollow(t, f, http.MethodPut, "/api/v2/follows/"+agent+"/"+node, map[string]any{"kind": kind, "state": "stopped"}, "alice")
				if left.Code != http.StatusOK || !strings.Contains(left.Body.String(), `"state":"stopped"`) {
					t.Fatalf("the leave: %d %.300s, want 200 stopped", left.Code, left.Body.String())
				}
				if why := whyOf(followsOf(t, f, "node="+node, "alice")); why[agent] != "" {
					t.Errorf("after the leave the list still has the agent, by %s", why[agent])
				}
			})
		}
	}
}

// Nobody begins to follow under an id that is no address, and no other state takes one.
func TestAFollowUnderAnIDThatIsNoAddressIsRefused(t *testing.T) {
	t.Parallel()
	f := newFollowsFixture(t)
	ask := f.Ask(t, apitest.AnswersSession, "Which day do we cut the release?")
	root := f.Comment(t, map[string]any{"body": "The notes are ready."}, "alice")
	for _, agent := range []string{"TT.victim", strings.Repeat("s", 1025)} {
		for _, sent := range []struct{ node, kind, state string }{
			{ask, "ask", "following"}, {root, "comment", "following"}, {f.Issue, "issue", "stopped"},
		} {
			refused := sendFollow(t, f, http.MethodPut, "/api/v2/follows/"+agent+"/"+sent.node,
				map[string]any{"kind": sent.kind, "state": sent.state}, "alice")
			if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "{follower}") {
				t.Errorf("%s %s under an id of %d bytes: %d %.300s, want 400 for the follower", sent.kind, sent.state, len(agent), refused.Code, refused.Body.String())
			}
		}
	}
	if stored := f.Count(t, `select (select count(*) from ask_followers where session_id = $1) + (select count(*) from graph_tuples where kind = 'followed_by' and to_id = $1)`, "TT.victim"); stored != 0 {
		t.Errorf("the refused follows left %d rows, want none", stored)
	}
}

type commitInASnapshot struct {
	batchedCommitBetweenReads
	step atomic.Pointer[func()]
}

func (c *commitInASnapshot) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, string(pgx.RepeatableRead)) {
		if step := c.step.Swap(nil); step != nil {
			c.Arm(*step)
		}
	}
	return c.batchedCommitBetweenReads.TraceQueryStart(ctx, conn, data)
}

// A reader who loses a project while the list is read does not hear of a follow there that came after. The change comes
// behind the first read of the list's snapshot, and not behind the same read by a gate before it.
func TestTheFollowsReadDoesNotMixOldAccessWithNewFollows(t *testing.T) {
	t.Parallel()
	for _, list := range []string{"node", "agent"} {
		t.Run(list, func(t *testing.T) {
			database := storetest.Open(t)
			commits := &commitInASnapshot{batchedCommitBetweenReads: batchedCommitBetweenReads{storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")}}
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commits), Register: apptest.RegisterModules})
			writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, Register: apptest.RegisterModules})
			apitest.CreateTestProject(t, writer, countsPrivateProject)
			issue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, writer, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": countsPrivateProject, "title": "Release checklist"}, "alice"))
			ask := testserver.OpenAskAs(t, writer, issue.Key, "session-snapshot-ask", "Is the checklist ready?")
			const late = "session-snapshot-late"
			target := "/api/v2/follows?" + map[string]string{"node": "node=" + ask, "agent": "agent=" + late}[list]
			apitest.SeedExec(t, database, "where the agent works", `insert into session_projects (session_id, project_key) values ($1, $2)`, late, countsPrivateProject)
			apitest.SeedExec(t, database, "the session pairs are filled", `insert into session_projects_filled default values on conflict do nothing`)
			step := func() {
				apitest.RequireTaken(t, "a later follow", apitest.DispatchRequest(t, writer, http.MethodPut, "/api/v2/follows/"+late+"/"+ask,
					map[string]any{"kind": "ask", "state": "following"}, "alice"), http.StatusOK)
				makeInboxFixtureProjectPrivate(t, database, deps)
			}
			commits.step.Store(&step)
			response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "bob")
			if !commits.Fired() {
				t.Fatal("no follow landed while the request read project access")
			}
			if response.Code != http.StatusOK || strings.Contains(response.Body.String(), `"agent":"`+late) {
				t.Errorf("bob reads %d %s, want 200 without the later follow", response.Code, response.Body.String())
			}
			if owner := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); !strings.Contains(owner.Body.String(), `"agent":"`+late) {
				t.Errorf("the owner does not read the later follow: %d %s", owner.Code, owner.Body.String())
			}
		})
	}
}
