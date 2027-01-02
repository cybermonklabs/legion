//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	dismissalAgent      = "session-that-each-person-asks"
	otherDismissalAgent = "session-of-another-agent-of-SEEN"
)

type dismissalReader struct {
	name string
	send func(method, path string, body any) *httptest.ResponseRecorder
}

type answeredDismissals struct {
	*routedrives.SightFixture
	replies                  testserver.RoleRouteReplies
	outsider, member, narrow dismissalReader
	answered                 map[string]int
}

func newAnsweredDismissals(t *testing.T) *answeredDismissals {
	t.Helper()
	listener := apitest.NewRoleRouteListener(t)
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Register: apptest.RegisterModules, EnvoyURL: listener.Server.URL, Relay: true,
	}), nil)
	apitest.SeedExec(t, f.Rig.Database, "place the visible agents in SEEN",
		`insert into session_projects (session_id, project_key) select unnest($1::text[]), $2 on conflict do nothing`, []string{dismissalAgent, otherDismissalAgent}, apitest.SightSeen)
	for _, successor := range []string{f.HiddenSession, otherDismissalAgent} {
		listener.Replace(dismissalAgent, successor)
	}
	person := func(login string) dismissalReader {
		return dismissalReader{login, func(method, path string, body any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.Rig.Handler, method, path, body, login)
		}}
	}
	return &answeredDismissals{
		SightFixture: f, answered: map[string]int{},
		replies:  testserver.RoleRouteReplies{Listener: listener, Handler: f.Rig.Handler, Database: f.Rig.Database},
		outsider: person(apitest.SightOutsider), member: person(apitest.SightControl),
		narrow: dismissalReader{"the member's agent for SEEN", f.Rig.AgentOf(t, apitest.SightControl, apitest.SightSeen)},
	}
}

func (d *answeredDismissals) ask(t *testing.T, login, body string) model.Message {
	t.Helper()
	response := apitest.PostAgentMessage(t, d.Rig.Handler, dismissalAgent, map[string]any{"body": body, "delivery": "steer"}, login)
	if response.Code != http.StatusCreated {
		t.Fatalf("%s asks: %d %s, want 201", login, response.Code, response.Body.String())
	}
	root := apitest.DecodeBody[model.Message](t, response)
	if sent := testserver.SettledMessageDelivery(t, d.Rig.Database, root.ID, 1); sent.State != "sent" {
		t.Fatalf("the question of %s = %#v, want one attempt sent", login, sent)
	}
	return root
}

func (d *answeredDismissals) answer(t *testing.T, root model.Message, session string) string {
	t.Helper()
	response := d.replies.ReplyMessage(t, root, session, map[string]any{"body": fmt.Sprintf("Answer %d.", d.answered[root.ID]+1)}, d.answered[root.ID] > 0)
	if response.Code != http.StatusCreated {
		t.Fatalf("%s answers: %d %s, want 201", session, response.Code, response.Body.String())
	}
	d.answered[root.ID]++
	return apitest.DecodeBody[model.Message](t, response).ID
}

func (d *answeredDismissals) get(t *testing.T, by dismissalReader, path string) string {
	t.Helper()
	response := by.send(http.MethodGet, path, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("%s reads %s: %d %s, want 200", by.name, path, response.Code, response.Body.String())
	}
	return response.Body.String()
}

var readAt = regexp.MustCompile(`"as_of":"[^"]*"`)

func (d *answeredDismissals) everything(t *testing.T, by dismissalReader, root model.Message) map[string]string {
	t.Helper()
	paths := []string{
		"/api/v2/me/inbox?state=inbox", "/api/v2/me/inbox?state=unread", "/api/v2/me/inbox?shape=counts",
		"/api/v2/me/threads?kind=agent&state=dismissed&after=2000-01-01T00:00:00Z,00000000-0000-4000-8000-000000000000",
		"/api/v2/me/threads?kind=agent&state=dismissed&before=2100-01-01T00:00:00Z,00000000-0000-4000-8000-000000000000",
		"/api/v1/me/agents/state", "/api/v2/me/marks/agent/" + dismissalAgent, "/api/v2/me/marks/message/" + root.ID, "/api/v2/me/marks?kind=message",
	}
	for _, state := range []string{"inbox", "unread", "dismissed"} {
		paths = append(paths, "/api/v1/me/replies?kind=agent&state="+state, "/api/v2/me/threads?kind=agent&state="+state)
	}
	answers := map[string]string{}
	for _, path := range paths {
		response := by.send(http.MethodGet, path, nil)
		answers[path] = fmt.Sprintf("%d %s", response.Code, readAt.ReplaceAllString(response.Body.String(), `"as_of":"<now>"`))
	}
	return answers
}

func (d *answeredDismissals) wantUnchanged(t *testing.T, when string, by dismissalReader, root model.Message, before map[string]string) {
	t.Helper()
	for path, now := range d.everything(t, by, root) {
		if now != before[path] {
			t.Errorf("%s, %s reads another answer at %s:\n%.700s\nwant\n%.700s", when, by.name, path, now, before[path])
		}
	}
}

func (d *answeredDismissals) wantUnread(t *testing.T, when string, by dismissalReader, root model.Message, unread []string) {
	t.Helper()
	type row struct {
		ThreadID       string   `json:"thread_id"`
		UnreadReplyIDs []string `json:"unread_reply_ids"`
	}
	find := func(state string) map[string]*row {
		found := map[string]*row{}
		var v1 struct {
			Rows []row `json:"rows"`
		}
		var v2 struct {
			Items []row `json:"items"`
		}
		var inbox struct {
			Items []struct {
				Thread *row `json:"thread"`
			} `json:"items"`
		}
		reads := map[string]any{"/api/v1/me/replies?kind=agent&state=" + state: &v1, "/api/v2/me/threads?kind=agent&state=" + state: &v2}
		if state != "dismissed" {
			reads["/api/v2/me/inbox?state="+state] = &inbox
		}
		for path, into := range reads {
			if err := json.Unmarshal([]byte(d.get(t, by, path)), into); err != nil {
				t.Fatalf("decode %s: %v", path, err)
			}
			rows := slices.Concat(v1.Rows, v2.Items)
			for _, item := range inbox.Items {
				if item.Thread != nil {
					rows = append(rows, *item.Thread)
				}
			}
			v1.Rows, v2.Items, inbox.Items = nil, nil, nil
			found[path] = nil
			for _, listed := range rows {
				if listed.ThreadID != root.ID {
					continue
				}
				if found[path] != nil {
					t.Errorf("%s, %s finds the conversation twice at %s", when, by.name, path)
				}
				found[path] = &listed
			}
		}
		return found
	}
	slices.Sort(unread)
	for state, listed := range map[string]bool{"inbox": unread != nil, "unread": len(unread) > 0, "dismissed": unread == nil} {
		for path, row := range find(state) {
			if (row != nil) != listed {
				t.Errorf("%s, %s finds the conversation at %s: %t, want %t", when, by.name, path, row != nil, listed)
				continue
			}
			if row == nil {
				continue
			}
			slices.Sort(row.UnreadReplyIDs)
			if !slices.Equal(row.UnreadReplyIDs, unread) {
				t.Errorf("%s, %s finds the unread answers %v at %s, want %v", when, by.name, row.UnreadReplyIDs, path, unread)
			}
		}
	}
	var mark struct {
		Dismissed *bool `json:"dismissed"`
	}
	path := "/api/v2/me/marks/message/" + root.ID
	if err := json.Unmarshal([]byte(d.get(t, by, path)), &mark); err != nil || mark.Dismissed == nil || *mark.Dismissed != (unread == nil) {
		t.Errorf("%s, %s reads the mark %+v of the conversation (%v), want dismissed %t", when, by.name, mark, err, unread == nil)
	}
}

func everyConversationThrough(at time.Time) map[string]any {
	return map[string]any{"kind": []string{"agent"}, "dismiss_through": at.UTC().Format(time.RFC3339Nano)}
}

func (d *answeredDismissals) dismiss(t *testing.T, by dismissalReader, form string, root model.Message, unread ...string) string {
	t.Helper()
	row, newest := "agent:"+root.ID, ""
	if len(unread) > 0 {
		newest = unread[len(unread)-1]
	}
	send := map[string]func() *httptest.ResponseRecorder{
		"v1": func() *httptest.ResponseRecorder {
			return by.send(http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{"threads": []string{row},
				"seen_replies": map[string]any{row: map[string]any{"newest_reply": newest, "unread_replies": unread}}})
		},
		"v2": func() *httptest.ResponseRecorder {
			return by.send(http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []any{map[string]any{
				"kind": "message", "id": root.ID, "dismissed": true, "newest_reply": newest, "unread_replies": unread}}})
		},
		"every one": func() *httptest.ResponseRecorder {
			return by.send(http.MethodPost, "/api/v1/me/inbox/dismiss", everyConversationThrough(testserver.DatabaseNow(t, d.Rig.Database.Pool)))
		},
	}[form]
	response := send()
	if response.Code != http.StatusOK {
		t.Fatalf("%s dismisses the conversation by %s: %d %s, want 200", by.name, form, response.Code, response.Body.String())
	}
	said := response.Body.String()
	said = regexp.MustCompile(`"dismissed_at":"[^"]*"`).ReplaceAllString(said, `"dismissed_at":"<then>"`)
	said = regexp.MustCompile(`"event_ids":\[\d+\]`).ReplaceAllString(said, `"event_ids":[<the event>]`)
	return strings.ReplaceAll(said, root.ID, "<the conversation>")
}

func (d *answeredDismissals) restore(by dismissalReader, form string, root model.Message) *httptest.ResponseRecorder {
	method, path, body := http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{"threads": []string{"agent:" + root.ID}, "restore": true}
	if form == "v2" {
		method, path, body = http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []any{map[string]any{"kind": "message", "id": root.ID, "dismissed": false}}}
	}
	return by.send(method, path, body)
}

func (d *answeredDismissals) awaitInMemory(t *testing.T, writers int, what string, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	testwait.Until(t, what+" (the writers in memory last read)", func() (int, bool) {
		select {
		case response := <-answered:
			t.Fatalf("a request answered %d %s, want %s first", response.Code, response.Body.String(), what)
		default:
		}
		waiting := d.Rig.Database.Pool.WritersInMemoryForTest()
		return waiting, waiting >= writers
	})
}

func (d *answeredDismissals) wantStored(t *testing.T, when string, root model.Message, dismissed bool, uncovered ...string) {
	t.Helper()
	var stored bool
	var leftOut []string
	if err := d.Rig.Database.Pool.QueryRow(t.Context(), `
		select count(*) > 0, coalesce(array_agg(answer::text order by answer) filter (where answer is not null), '{}')
		from user_threads left join lateral unnest(uncovered) as answer on true where thread_id = $1 and dismissed_at is not null
	`, root.ID).Scan(&stored, &leftOut); err != nil {
		t.Fatalf("read the stored dismissal: %v", err)
	}
	slices.Sort(uncovered)
	if stored != dismissed || !slices.Equal(leftOut, uncovered) {
		t.Errorf("%s, a dismissal is stored: %t, without %v; want %t, without %v", when, stored, leftOut, dismissed, uncovered)
	}
}

// TestADismissalCoversTheAnswersThatItsReaderMayRead: a dismissal follows the rule for messages, in each form that a person has and
// for each kind of reader. The twin of each conversation has no answer of an agent of HIDDEN, and a dismissal of the two answers
// alike.
func TestADismissalCoversTheAnswersThatItsReaderMayRead(t *testing.T) {
	t.Parallel()
	d := newAnsweredDismissals(t)
	hidden := map[string][]string{}
	roots := map[string]model.Message{}
	for _, by := range []dismissalReader{d.outsider, d.narrow} {
		login := by.name
		if by.name == d.narrow.name {
			login = d.member.name
		}
		root, twin := d.ask(t, login, "Which port is it?"), d.ask(t, login, "Which host is it?")
		roots[by.name] = root
		first, firstOfTwin := d.answer(t, root, dismissalAgent), d.answer(t, twin, dismissalAgent)
		d.dismiss(t, by, "v2", root, first)
		d.dismiss(t, by, "v2", twin, firstOfTwin)
		before := d.everything(t, by, root)
		hidden[by.name] = append(hidden[by.name], d.answer(t, root, d.HiddenSession))
		d.wantUnchanged(t, "after a hidden answer", by, root, before)
		if by.name == d.narrow.name {
			d.wantUnread(t, "after an answer that their agent may not read", d.member, root, slices.Clone(hidden[by.name]))
		}

		for _, form := range []string{"v1", "v2", "every one"} {
			seen, seenOfTwin := d.answer(t, root, otherDismissalAgent), d.answer(t, twin, otherDismissalAgent)
			d.wantUnread(t, "after an answer of a visible agent", by, root, []string{seen})
			said, want := d.dismiss(t, by, form, root, seen), `{"dismissed":2,"write_recipients":{"known":false,"items":[],"event_ids":[<the event>]}}`+"\n"
			if form != "every one" {
				want = d.dismiss(t, by, form, twin, seenOfTwin)
			}
			if said != want {
				t.Errorf("%s dismisses the conversation with a hidden answer by %s and gets %s, want what it gets without one: %s", by.name, form, said, want)
			}
			d.wantUnread(t, "after a dismissal by "+form+" beside a hidden unread answer", by, root, nil)
			if by.name == d.narrow.name {
				d.wantUnread(t, "after a dismissal by their agent beside an answer that it may not read", d.member, root, slices.Clone(hidden[by.name]))
			}
			before = d.everything(t, by, root)
			hidden[by.name] = append(hidden[by.name], d.answer(t, root, d.HiddenSession))
			d.wantUnchanged(t, "after one more hidden answer", by, root, before)
		}
	}

	d.HiddenNoLonger(t)
	passed := len(hidden[d.outsider.name]) - 1
	d.wantUnread(t, "once HIDDEN is public, after they read past all but the last", d.outsider, roots[d.outsider.name], slices.Clone(hidden[d.outsider.name][passed:]))
	d.wantUnread(t, "once HIDDEN is public", d.member, roots[d.narrow.name], slices.Clone(hidden[d.narrow.name]))
}

// TestOnlyTheAnswersThatADismissalLeavesOutCountAsUnread: an answer that a dismissal covers is read wherever answers are counted, also
// one that comes after an answer that the dismissal leaves out.
func TestOnlyTheAnswersThatADismissalLeavesOutCountAsUnread(t *testing.T) {
	t.Parallel()
	d := newAnsweredDismissals(t)
	for dismissed, form := range []string{"v1", "v2", "every one"} {
		root := d.ask(t, d.member.name, "Which port is it?")
		first, hidden, last := d.answer(t, root, dismissalAgent), d.answer(t, root, d.HiddenSession), d.answer(t, root, otherDismissalAgent)
		d.dismiss(t, d.narrow, form, root, first, last)
		when := "after a dismissal by " + form + " beside an answer that their agent may not read"
		d.wantUnread(t, when, d.narrow, root, nil)
		d.wantUnread(t, when, d.member, root, []string{hidden})
		for _, reader := range []struct {
			dismissalReader
			unread int
		}{{d.narrow, 0}, {d.member, dismissed + 1}} {
			var states inbox.UserAgentStates
			if err := json.Unmarshal([]byte(d.get(t, reader.dismissalReader, "/api/v1/me/agents/state")), &states); err != nil {
				t.Fatalf("decode the states of the agents: %v", err)
			}
			var mark inbox.UserAgentState
			if err := json.Unmarshal([]byte(d.get(t, reader.dismissalReader, "/api/v2/me/marks/agent/"+dismissalAgent)), &mark); err != nil {
				t.Fatalf("decode the mark of the agent: %v", err)
			}
			if state := states[dismissalAgent]; state.UnreadReplies != reader.unread || mark.UnreadReplies != reader.unread {
				t.Errorf("%s, %s counts %d unread answers in the states and %d in the mark, want %d", when, reader.name, state.UnreadReplies, mark.UnreadReplies, reader.unread)
			}
		}
		var page struct {
			Items []json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal([]byte(d.get(t, d.narrow, "/api/v2/agents/"+dismissalAgent+"/comments?unread=true")), &page); err != nil {
			t.Fatalf("decode the unread comments of the agent: %v", err)
		}
		if len(page.Items) != 0 {
			t.Errorf("%s, their agent finds %d unread conversations of the agent, want none", when, len(page.Items))
		}
	}
}

// TestADismissalThatLeavesAnAnswerOutEnds: a restore and an answer while no project is private end it as they end one that covers
// every answer. A later dismissal takes from it the answers that it covers, and no dismissal takes from another what that one covers,
// or its later moment.
func TestADismissalThatLeavesAnAnswerOutEnds(t *testing.T) {
	t.Parallel()
	d := newAnsweredDismissals(t)
	mustRestore := func(t *testing.T, form string, root model.Message, response *httptest.ResponseRecorder) {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("restore the conversation by %s: %d %s, want 200", form, response.Code, response.Body.String())
		}
		d.wantStored(t, "after a restore by "+form, root, false)
		d.wantUnread(t, "after a restore by "+form, d.outsider, root, []string{})
	}
	for _, form := range []string{"v1", "v2"} {
		root := d.ask(t, d.outsider.name, "Which port is it?")
		d.dismiss(t, d.outsider, form, root, d.answer(t, root, dismissalAgent))
		d.wantStored(t, "after a dismissal of the only answer", root, true)
		d.wantStoredAfterHidden(t, root)
		mustRestore(t, form, root, d.restore(d.outsider, form, root))
		before := d.everything(t, d.outsider, root)
		d.answer(t, root, d.HiddenSession)
		d.wantUnchanged(t, "after a restore and one more hidden answer", d.outsider, root, before)
	}

	for _, leftOut := range []bool{false, true} {
		root := d.ask(t, d.outsider.name, "Which port is it?")
		d.dismiss(t, d.outsider, "v2", root, d.answer(t, root, dismissalAgent))
		if leftOut {
			d.wantStoredAfterHidden(t, root)
		}
		held := apitest.BeginGateHold(t, d.Rig.Database, "a hidden answer, before commit")
		testserver.WriteAgentReply(t, held.Tx, root.ID, "session", d.HiddenSession, testserver.DatabaseNow(t, held.Tx))
		restored := make(chan *httptest.ResponseRecorder, 1)
		go func() { restored <- d.restore(d.outsider, "v2", root) }()
		d.awaitInMemory(t, 1, "the restore to wait for the answer", restored)
		held.Commit(t)
		mustRestore(t, "v2", root, testwait.Receive(t, "the restore to answer", restored))
	}

	shared := d.ask(t, d.member.name, "Which port is it?")
	d.dismiss(t, d.narrow, "v2", shared, d.answer(t, shared, dismissalAgent))
	older := d.wantStoredAfterHidden(t, shared)
	d.wantUnread(t, "after an answer that their agent may not read", d.member, shared, []string{older})
	d.dismiss(t, d.member, "every one", shared)
	d.wantStored(t, "after the person's own dismissal", shared, true)
	d.wantUnread(t, "after the person's own dismissal", d.narrow, shared, nil)
	apitest.SeedExec(t, d.Rig.Database, "forget that the person has read the answers",
		`update user_threads set read_through = (select created_at from comments where id = $1) where thread_id = $1`, shared.ID)
	apitest.SeedExec(t, d.Rig.Database, "forget each single answer that the person has read", `delete from user_agent_reply_read where reply_id in (select id from comments where reply_to = $1)`, shared.ID)
	d.dismiss(t, d.narrow, "v2", shared, d.answer(t, shared, dismissalAgent))
	d.wantStored(t, "after their agent's dismissal beside an unread answer that the one before covers", shared, true)
	newer, seen := d.wantStoredAfterHidden(t, shared), d.answer(t, shared, otherDismissalAgent)
	d.wantUnread(t, "after two more answers", d.narrow, shared, []string{seen})
	d.dismiss(t, d.narrow, "v2", shared, seen)
	d.wantStored(t, "after their agent's dismissal beside one that none covers", shared, true, newer)
	d.wantUnread(t, "after their agent's last dismissal", d.narrow, shared, nil)
	d.wantUnread(t, "after their agent's last dismissal", d.member, shared, []string{newer})

	later := d.ask(t, d.member.name, "Which port is it?")
	covered, left := d.answer(t, later, dismissalAgent), d.answer(t, later, d.HiddenSession)
	earlier := testserver.DatabaseNow(t, d.Rig.Database.Pool)
	d.dismiss(t, d.narrow, "v2", later, covered)
	d.wantStored(t, "after their agent's dismissal beside a hidden answer", later, true, left)
	moment := apitest.AgentThreadDismissal(t, d.Rig.Database, d.member.name, later.ID)
	if response := d.member.send(http.MethodPost, "/api/v1/me/inbox/dismiss", everyConversationThrough(earlier)); response.Code != http.StatusOK {
		t.Fatalf("dismiss every conversation through a moment before their agent's dismissal: %d %s, want 200", response.Code, response.Body.String())
	}
	d.wantStored(t, "after the person's dismissal through an earlier moment", later, true)
	if kept := apitest.AgentThreadDismissal(t, d.Rig.Database, d.member.name, later.ID); moment == nil || kept == nil || !kept.Equal(*moment) {
		t.Errorf("a dismissal through %s leaves the one of %v at %v, want its later moment kept", earlier, moment, kept)
	}

	dismissed := d.ask(t, d.outsider.name, "Which port is it?")
	d.dismiss(t, d.outsider, "v2", dismissed, d.answer(t, dismissed, dismissalAgent))
	hidden := d.wantStoredAfterHidden(t, dismissed)
	d.HiddenNoLonger(t)
	narrowed := d.ask(t, d.member.name, "Which port is it?")
	first := d.answer(t, narrowed, dismissalAgent)
	d.dismiss(t, d.narrow, "v2", narrowed, first, d.answer(t, narrowed, d.HiddenSession))
	d.wantStored(t, "after a dismissal by an agent while no project is private", narrowed, true)
	d.wantUnread(t, "after a dismissal by their agent while no project is private", d.member, narrowed, nil)

	const public = "after an answer while no project is private"
	seen = d.answer(t, dismissed, otherDismissalAgent)
	d.wantStored(t, public, dismissed, false)
	d.wantUnread(t, public, d.outsider, dismissed, []string{hidden, seen})
	testserver.MakeProjectPrivate(t, d.Rig.Database, d.Rig.Deps, apitest.SightHidden)
	d.wantUnread(t, "once HIDDEN is private again", d.outsider, dismissed, []string{seen})
}

// passUnread moves the time up to which the person read the conversation to now, and leaves the answers unread.
func (d *answeredDismissals) passUnread(t *testing.T, root model.Message, answers ...string) {
	t.Helper()
	apitest.SeedChange(t, d.Rig.Database, "read the conversation past the answers",
		`update user_threads set read_through = now(), passed_unread_replies = nullif($2::uuid[], '{}') where thread_id = $1`, root.ID, slices.Concat([]string{}, answers))
	apitest.SeedExec(t, d.Rig.Database, "leave the answers out of the older list", `delete from user_agent_reply_read where reply_id = any($1::uuid[])`, answers)
}

// TestAHiddenAnswerThatIsKeptUnreadGivesNoSign: whoever may not read an answer in passed_unread_replies gets each answer, count and number of
// events that they get of its twin, a conversation without that answer.
func TestAHiddenAnswerThatIsKeptUnreadGivesNoSign(t *testing.T) {
	t.Parallel()
	d := newAnsweredDismissals(t)
	for _, by := range []dismissalReader{d.outsider, d.narrow} {
		login := by.name
		if by.name == d.narrow.name {
			login = d.member.name
		}
		root, twin := d.ask(t, login, "Which port is it?"), d.ask(t, login, "Which host is it?")
		d.dismiss(t, by, "v2", root, d.answer(t, root, dismissalAgent))
		d.dismiss(t, by, "v2", twin, d.answer(t, twin, dismissalAgent))
		hidden := d.answer(t, root, d.HiddenSession)
		wantHiddenUnread := func(when string) {
			t.Helper()
			if by.name == d.narrow.name {
				d.wantUnread(t, when, d.member, root, []string{hidden})
			}
		}
		wantTwins := func(what string, send func(root model.Message) *httptest.ResponseRecorder) {
			t.Helper()
			said := map[string]string{}
			for _, asked := range []model.Message{root, twin} {
				response := send(asked)
				if response.Code != http.StatusOK {
					t.Fatalf("%s sends %s: %d %s, want 200", by.name, what, response.Code, response.Body.String())
				}
				text := regexp.MustCompile(`"event_ids":\[\d+\]`).ReplaceAllString(response.Body.String(), `"event_ids":[<the event>]`)
				said[asked.ID] = strings.ReplaceAll(text, asked.ID, "<the conversation>")
			}
			if said[root.ID] != said[twin.ID] {
				t.Errorf("%s gets %s for %s of the conversation with a hidden answer, want what its twin gets, %s", by.name, said[root.ID], what, said[twin.ID])
			}
		}

		before := d.everything(t, by, root)
		d.passUnread(t, root, hidden)
		d.passUnread(t, twin)
		d.wantUnchanged(t, "after a dismissal and a read past a hidden answer", by, root, before)
		wantHiddenUnread("after a dismissal and a read past a hidden answer")
		wantTwins("a restore", func(asked model.Message) *httptest.ResponseRecorder { return d.restore(by, "v2", asked) })
		d.wantUnread(t, "after a restore", by, root, []string{})
		wantHiddenUnread("after a restore")

		read := func(model.Message) *httptest.ResponseRecorder {
			return by.send(http.MethodPost, "/api/v1/me/inbox/read", map[string]any{"kind": []string{"agent"},
				"read_through": testserver.DatabaseNow(t, d.Rig.Database.Pool).UTC().Format(time.RFC3339Nano)})
		}
		wantTwins("a read of one more answer", func(asked model.Message) *httptest.ResponseRecorder {
			d.wantUnread(t, "after one more answer", by, asked, []string{d.answer(t, asked, dismissalAgent)})
			return read(asked)
		})
		wantTwins("the same read again", read)
		d.wantUnread(t, "after the read", by, root, []string{})
		wantHiddenUnread("after the read")
	}
}

// TestAnAnswerThatADismissalLeavesOutCanBeRead: once the person reads an answer that stands in uncovered and in passed_unread_replies, the
// conversation is in their Inbox with nothing unread, as after the read of an answer that stands in uncovered alone. For their
// agent, which may not read the answer, it stays dismissed.
func TestAnAnswerThatADismissalLeavesOutCanBeRead(t *testing.T) {
	t.Parallel()
	d := newAnsweredDismissals(t)
	for _, kept := range []bool{false, true} {
		root := d.ask(t, d.member.name, "Which port is it?")
		d.dismiss(t, d.narrow, "v2", root, d.answer(t, root, dismissalAgent))
		hidden := d.wantStoredAfterHidden(t, root)
		if kept {
			d.passUnread(t, root, hidden)
		}
		when := fmt.Sprintf("with an answer that the dismissal leaves out, in passed_unread_replies %t,", kept)
		before := d.everything(t, d.narrow, root)
		d.wantUnread(t, when+" before the read", d.member, root, []string{hidden})
		if response := d.member.send(http.MethodPatch, "/api/v2/me/marks/agent/"+d.HiddenSession, map[string]any{"read_replies": []string{hidden}}); response.Code != http.StatusOK {
			t.Fatalf("the person reads the answer: %d %s, want 200", response.Code, response.Body.String())
		}
		d.wantUnread(t, when+" after the read", d.member, root, []string{})
		d.wantStored(t, when+" after the read", root, true, hidden)
		d.wantUnchanged(t, when+" after the read", d.narrow, root, before)
	}
}

func (d *answeredDismissals) wantStoredAfterHidden(t *testing.T, root model.Message) string {
	t.Helper()
	hidden := d.answer(t, root, d.HiddenSession)
	d.wantStored(t, "after a hidden answer", root, true, hidden)
	return hidden
}

// TestTwoDismissalsAtOnceCountOnce: of two dismissals of a conversation that its person sends at the same time, the first answers
// that it dismissed it and appends an event. The other finds it dismissed, so it answers 0 and appends none, whichever answers
// there are.
func TestTwoDismissalsAtOnceCountOnce(t *testing.T) {
	t.Parallel()
	d := newAnsweredDismissals(t)
	for _, leftOut := range []bool{false, true} {
		root := d.ask(t, d.outsider.name, "Which port is it?")
		d.answer(t, root, dismissalAgent)
		if leftOut {
			d.answer(t, root, d.HiddenSession)
		}
		events := apitest.CountEvents(t, d.Rig.Database, model.UserAgentStateUpdatedEventType)
		held := apitest.HoldGateRow(t, d.Rig.Database, "the conversation's first post", `select 1 from comments where id = $1 for update`, root.ID)
		answered := make(chan *httptest.ResponseRecorder, 2)
		for sent := range cap(answered) {
			everyOne := everyConversationThrough(testserver.DatabaseNow(t, d.Rig.Database.Pool))
			go func() { answered <- d.outsider.send(http.MethodPost, "/api/v1/me/inbox/dismiss", everyOne) }()
			d.awaitInMemory(t, sent+1, "each dismissal to find the conversation and to wait for its first post", answered)
		}
		held.Release()
		var dismissed []int
		for range cap(answered) {
			response := testwait.Receive(t, "a dismissal to answer", answered)
			if response.Code != http.StatusOK {
				t.Fatalf("a dismissal of two at once: %d %s, want 200", response.Code, response.Body.String())
			}
			dismissed = append(dismissed, apitest.DismissedBy(t, response))
		}
		slices.Sort(dismissed)
		appended := apitest.CountEvents(t, d.Rig.Database, model.UserAgentStateUpdatedEventType) - events
		if !slices.Equal(dismissed, []int{0, 1}) || appended != 1 {
			t.Errorf("with a hidden answer %t, two dismissals at once answer %v and append %d events, want one of them to count and one event", leftOut, dismissed, appended)
		}
	}
}

// TestTheListOfMarksAsksOnceForEachAgent: the list of marks asks one question of all the agents that the conversations are with,
// and judges each other agent that answered in them by itself, once.
func TestTheListOfMarksAsksOnceForEachAgent(t *testing.T) {
	t.Parallel()
	d := newAnsweredDismissals(t)
	const dismissed, others = 3, 1
	for range dismissed {
		root := d.ask(t, apitest.SightOutsider, "Is it out?")
		d.dismiss(t, d.outsider, "v2", root, d.answer(t, root, dismissalAgent))
		d.answer(t, root, d.HiddenSession)
	}
	reader := access.VisibilityArgument(model.Viewer{Person: apitest.SightOutsider, Open: true, AnyPrivate: true, Sees: []string{apitest.SightSeen}})
	plans := explaintest.ExplainEach(t, t.Context(), d.Rig.Database.Pool, []explaintest.Statement{
		{SQL: inbox.SeenMessageMarksQueryForTest, Args: []any{apitest.SightOutsider, 50, 0, reader}},
	}, "force_custom_plan")
	nodes, asked := explaintest.Nodes(t, plans[0]), 0.0
	for _, node := range nodes {
		if node.Type == "Function Scan" && strings.HasPrefix(node.Alias, "party") {
			asked += node.Loops
		}
	}
	if listed := nodes[0].Rows; asked != others || listed != dismissed {
		t.Errorf("the list of marks holds %v conversations in which %d other agent answered and judges such agents by themselves %v times, want %d and once for each", listed, others, asked, dismissed)
	}
}
