//go:build testhooks

package asks_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

type askThreadItem struct {
	ID             string `json:"id"`
	LastActivityAt string `json:"last_activity_at"`
	Thread         *struct {
		Replies []struct {
			Body string `json:"body"`
		} `json:"replies"`
	} `json:"thread"`
}

func (item askThreadItem) position() string { return item.LastActivityAt + "," + item.ID }

type askThreadLog struct {
	Items  []askThreadItem `json:"items"`
	Total  int             `json:"total"`
	Limit  int             `json:"limit"`
	Offset int             `json:"offset"`
}

type askThreads struct {
	handler http.Handler
	issue   string
}

func newAskThreads(t *testing.T, handler http.Handler) askThreads {
	t.Helper()
	return askThreads{handler: handler, issue: apitest.CreateOutsideIssue(t, handler, "THREADS", "Asks by their activity", "A spec.\n").Key}
}

func (threads askThreads) target(query string) string {
	return "/api/v2/issues/" + threads.issue + "/ask-threads?" + query
}

func (threads askThreads) open(t *testing.T, by apitest.OutsideCaller, question string) string {
	t.Helper()
	return apitest.DecodeBody[apitest.OutsideAsk](t, by.Must(t, threads.handler, http.MethodPost, "/api/v2/issues/"+threads.issue+"/asks",
		map[string]any{"question": question}, http.StatusCreated)).ID
}

func (threads askThreads) reply(t *testing.T, by apitest.OutsideCaller, ask, body string) {
	t.Helper()
	by.Must(t, threads.handler, http.MethodPost, "/api/v2/issues/"+threads.issue+"/comments", map[string]any{"body": body, "ask_id": ask}, http.StatusCreated)
}

func (threads askThreads) end(t *testing.T, by apitest.OutsideCaller, ask string, state map[string]any) {
	t.Helper()
	by.Must(t, threads.handler, http.MethodPut, "/api/v2/asks/"+ask+"/state", state, http.StatusOK)
}

func (threads askThreads) require(t *testing.T, query string, total int, want ...string) []askThreadItem {
	t.Helper()
	log := apitest.OutsideRead[askThreadLog](t, threads.handler, threads.target(query))
	ids := make([]string, len(log.Items))
	for index, item := range log.Items {
		ids[index] = item.ID
	}
	if !slices.Equal(ids, want) || log.Total != total {
		t.Fatalf("?%s: threads %v of a total of %d, want %v of %d", query, ids, log.Total, want, total)
	}
	if !strings.Contains(query, "before=") && !strings.Contains(query, "after=") {
		listed := apitest.OutsideRead[askThreadLog](t, threads.handler, "/api/v2/asks?issue="+threads.issue+"&sort=-last_activity_at&"+query)
		if !reflect.DeepEqual(listed.Items, log.Items) || listed.Total != total {
			t.Errorf("?%s: the list of asks holds %+v of a total of %d, want %+v of %d", query, listed.Items, listed.Total, log.Items, total)
		}
	}
	return log.Items
}

func TestAskThreadsPageByTheirNewestActivity(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	threads, asker, alice := newAskThreads(t, handler), apitest.OutsideSession("session-asks-threads"), apitest.OutsidePerson("alice")
	first := threads.open(t, asker, "The first?")
	second := threads.open(t, asker, "The second?")
	third := threads.open(t, asker, "The third?")
	fourth := threads.open(t, asker, "The fourth?")
	threads.reply(t, alice, first, "Moved to the front.")

	page := threads.require(t, "limit=2", 4, first, fourth)
	threads.reply(t, alice, second, "Written during the walk.")
	threads.require(t, "limit=2&before="+url.QueryEscape(page[1].position()), 1, third)
	threads.require(t, "after="+url.QueryEscape(page[0].position()), 1, second)
	whole := threads.require(t, "", 4, second, first, fourth, third)
	threads.require(t, "after="+url.QueryEscape(whole[3].position())+"&before="+url.QueryEscape(whole[1].position()), 1, fourth)
	threads.require(t, "limit=1&offset=1", 4, first)
	threads.require(t, "offset=9", 4)
	threads.require(t, "after="+url.QueryEscape(whole[0].position()), 0)

	if whole[0].Thread != nil {
		t.Errorf("without include=thread the item holds the thread %+v", *whole[0].Thread)
	}
	if read := threads.require(t, "include=thread&limit=1", 4, second)[0].Thread; read == nil || len(read.Replies) != 1 || read.Replies[0].Body != "Written during the walk." {
		t.Errorf("with include=thread the item's thread is %+v, want its one reply", read)
	}

	threads.end(t, alice, third, map[string]any{"state": "answered", "text": "Yes.", "expected_edited_at": nil})
	threads.require(t, "", 4, third, second, first, fourth)

	at := time.Date(2025, 1, 1, 0, 0, 0, 120000000, time.UTC)
	fifth, sixth := threads.open(t, asker, "The fifth?"), threads.open(t, asker, "The sixth?")
	facts.ExecItems(t, database.Pool, `update asks set created_at = $2 where id = any($1::uuid[])`, []string{fifth, sixth}, at)
	tied := []string{max(fifth, sixth), min(fifth, sixth)}
	read := threads.require(t, "limit=1&offset=4", 6, tied[0])
	if want := "2025-01-01T00:00:00.120000Z"; read[0].LastActivityAt != want {
		t.Errorf("last_activity_at = %q, want %q", read[0].LastActivityAt, want)
	}
	threads.require(t, "before="+url.QueryEscape(read[0].position()), 1, tied[1])
}

func TestAskThreadsKeepTheThreadsOfAnAuthorAndOfAState(t *testing.T) {
	t.Parallel()
	threads := newAskThreads(t, testserver.NewTestHandler(t))
	const session = "session-asks-threads"
	asker, alice, bob := apitest.OutsideSession(session), apitest.OutsidePerson("alice"), apitest.OutsidePerson("bob")
	asked := threads.open(t, alice, "Alice's own?")
	replied := threads.open(t, asker, "Alice replies?")
	threads.reply(t, alice, replied, "A reply.")
	answered := threads.open(t, asker, "Alice answers?")
	threads.end(t, alice, answered, map[string]any{"state": "answered", "text": "Yes.", "expected_edited_at": nil})
	declined := threads.open(t, asker, "Alice declines?")
	threads.end(t, alice, declined, map[string]any{"state": "declined", "reason": "Decide it yourself."})
	others := threads.open(t, bob, "Bob's own?")

	for _, author := range []string{"alice", "ALICE"} {
		threads.require(t, "author="+author, 4, declined, answered, replied, asked)
	}
	threads.require(t, "author="+session, 3, declined, answered, replied)
	threads.require(t, "author="+strings.ToUpper(session), 0)
	threads.require(t, "author=alice&state=open", 2, replied, asked)
	threads.require(t, "state=all", 5, others, declined, answered, replied, asked)
	threads.require(t, "state=open", 3, others, replied, asked)
	threads.require(t, "state=answered", 1, answered)
	threads.require(t, "state=resolved", 1, declined)
}

func TestAskThreadsRefuseAPositionOrAFilterThatTheyCannotRead(t *testing.T) {
	t.Parallel()
	threads := newAskThreads(t, testserver.NewTestHandler(t))
	const early, late, id = "2025-01-01T00:00:00.000000Z", "2999-01-01T00:00:00.000000Z", ",00000000-0000-4000-8000-000000000000"
	refused := func(query, code string, naming ...string) {
		t.Helper()
		response := apitest.OutsidePerson("alice").Send(t, threads.handler, http.MethodGet, threads.target(query), nil)
		t.Run("?"+query, func(t *testing.T) {
			apitest.RequireRefused(t, response, http.StatusBadRequest, code)
		})
		for _, named := range naming {
			if !strings.Contains(response.Body.String(), named) {
				t.Errorf("?%s: the refusal %s does not name %s", query, response.Body.String(), named)
			}
		}
	}
	refused("after="+early+id, "POSITION_INVALID", "after", "last_activity_at,id")
	threads.open(t, apitest.OutsidePerson("alice"), "The one thread?")
	threads.require(t, "before="+early+id, 0)
	refused("after="+late+id, "POSITION_INVALID", "after", "last_activity_at,id")
	refused("author=nobody&after="+late+id, "POSITION_INVALID", "after", "last_activity_at,id")
	for _, position := range []string{"", early, "yesterday" + id, "2025-01-01T00:00:00Z" + id, early + ",not-an-id", early + strings.ToUpper(",0000000a-0000-4000-8000-000000000000")} {
		for _, key := range []string{"before", "after"} {
			refused(key+"="+url.QueryEscape(position), "POSITION_INVALID", key, "last_activity_at,id")
		}
	}
	refused("author=", "INVALID_QUERY", "author")
	refused("state=closed", "INVALID_QUERY", "state")
	refused("include=mark", "INVALID_QUERY", "include")
	refused("order=activity", "QUERY_KEY_UNKNOWN", "order")
	refused("limit=101", "INVALID_LIMIT", "100")
	refused("limit=21&include=thread", "INVALID_LIMIT", "20")
	refused("offset=-1", "INVALID_OFFSET")
}

func TestAnAskThreadPageKeepsItsValidatorUntilAThreadMoves(t *testing.T) {
	t.Parallel()
	threads := newAskThreads(t, testserver.NewTestHandler(t))
	alice := apitest.OutsidePerson("alice")
	ask := threads.open(t, alice, "Read twice?")
	for _, query := range []string{"", "include=thread"} {
		target := threads.target(query)
		etag := apitest.ListETagOf(t, testserver.ListRead(t, threads.handler, target, apitest.ListReadOptions{}), "the first read")
		if again := apitest.ListETagOf(t, testserver.ListRead(t, threads.handler, target, apitest.ListReadOptions{}), "the second read"); again != etag {
			t.Fatalf("?%s: two reads of one page carry the ETags %s and %s", query, etag, again)
		}
		apitest.RequireNotModified(t, testserver.ListRead(t, threads.handler, target, apitest.ListReadOptions{Etag: etag}), etag, "a read with the ETag")
		threads.reply(t, alice, ask, "A new reply.")
		moved := testserver.ListRead(t, threads.handler, target, apitest.ListReadOptions{Etag: etag})
		if after := apitest.ListETagOf(t, moved, "the read after a reply"); after == etag {
			t.Fatalf("?%s: the ETag %s stays after a new reply", query, etag)
		}
	}
}

type snapshotThreads struct {
	askThreads
	rig *testserver.PrivateProjectRig
	ask string
}

func newSnapshotThreads(t *testing.T, tracer pgx.QueryTracer) snapshotThreads {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: tracer})
	apitest.SeedSnapshotReader(t, rig.Database)
	issue := rig.Issue(t, apitest.PrivateTestProject, "Asks that the reader loses", nil)
	return snapshotThreads{askThreads: askThreads{handler: rig.Handler, issue: issue}, rig: rig, ask: rig.OpenAsk(t, issue)}
}

func (threads snapshotThreads) read(t *testing.T, query string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, threads.handler, http.MethodGet, threads.target(query), nil, apitest.SnapshotReader)
}

func (threads snapshotThreads) replyAfterTheLoss(t *testing.T) {
	t.Helper()
	apitest.TakeProjectFromTheReader(t, threads.rig.Database, threads.rig.Deps.Events, apitest.PrivateTestProject)
	threads.reply(t, apitest.OutsidePerson(apitest.BrokerTestPerson), threads.ask, "Written after the loss.")
}

func TestAskThreadsJudgeTheirReaderInTheSnapshotOfTheirPage(t *testing.T) {
	t.Parallel()
	hook := &apitest.AfterTheViewerRead{}
	threads := newSnapshotThreads(t, hook)
	apitest.RequireTaken(t, "the read before the loss", threads.read(t, "include=thread"), http.StatusOK)

	hook.Act = func() { threads.replyAfterTheLoss(t) }
	hook.Armed.Store(true)
	lost := threads.read(t, "include=thread")
	if !hook.Ran.Load() {
		t.Fatalf("the read asked nothing of what its reader sees, so nothing was taken from them: %d %s", lost.Code, lost.Body)
	}
	if code, _ := testserver.RefusalOf(t, lost); lost.Code != http.StatusNotFound || code != "ISSUE_NOT_FOUND" {
		t.Errorf("a reader who lost the project after the gate reads %d %s, want 404 ISSUE_NOT_FOUND", lost.Code, lost.Body)
	}
}

func TestAskThreadsNameTheSourceOfAPriorityByTheSnapshotOfTheirPage(t *testing.T) {
	t.Parallel()
	hook := &apitest.AfterTheViewerRead{}
	threads := newSnapshotThreads(t, hook)
	apitest.RequireTaken(t, "give the private issue P1", threads.rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+threads.issue, map[string]any{"priority": 1}), http.StatusOK)
	source := threads.issue
	threads.issue = threads.rig.Issue(t, apitest.BrokerTestProject, "Under the private issue", map[string]any{"parent": source})
	threads.rig.OpenAsk(t, threads.issue)
	require := func(when, from string) {
		t.Helper()
		page := apitest.DecodeBody[struct {
			Items []struct {
				ResolvedPriority *int    `json:"resolved_priority"`
				PriorityFrom     *string `json:"priority_from"`
			} `json:"items"`
		}](t, apitest.WantStatus(t, when, threads.read(t, ""), http.StatusOK))
		if len(page.Items) != 1 || page.Items[0].ResolvedPriority == nil || *page.Items[0].ResolvedPriority != 1 {
			t.Fatalf("%s: the page holds %s, want one ask with resolved_priority 1", when, apitest.AsJSON(t, page))
		}
		if named := page.Items[0].PriorityFrom; (named == nil) != (from == "") || named != nil && *named != from {
			t.Errorf("%s: the page is %s, want priority_from %q", when, apitest.AsJSON(t, page), from)
		}
	}
	require("the read before the loss", source)

	hook.Act = func() {
		apitest.TakeProjectFromTheReader(t, threads.rig.Database, threads.rig.Deps.Events, apitest.PrivateTestProject)
	}
	hook.Armed.Store(true)
	require("the read whose reader loses the private project after the gate", "")
	if !hook.Ran.Load() {
		t.Fatal("the read asked nothing of what its reader sees, so nothing was taken from them")
	}
}

func TestAskThreadsReadTheirAsksInTheSnapshotOfTheirPage(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, query string
		change      func(t *testing.T, threads snapshotThreads)
	}{
		{"a reply after the reader lost the project", "state=open&include=thread", func(t *testing.T, threads snapshotThreads) { threads.replyAfterTheLoss(t) }},
		{"an answer to an open ask", "state=open&include=thread", func(t *testing.T, threads snapshotThreads) {
			threads.end(t, apitest.OutsidePerson(apitest.BrokerTestPerson), threads.ask, map[string]any{"state": "answered", "text": "Ship it.", "expected_edited_at": nil})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var change func()
			threads := newSnapshotThreads(t, &apitest.SweepQueryTrace{
				Match: func(_ context.Context, sql string) bool {
					return sql == strings.TrimSpace(asks.ThreadPageStatements[asks.StateOpen])
				},
				End: func(string, pgx.TraceQueryEndData) {
					if act := change; act != nil {
						change = nil
						act()
					}
				},
			})
			before := apitest.WantStatus(t, "the read before the change", threads.read(t, test.query), http.StatusOK)
			changed := false
			change = func() {
				test.change(t, threads)
				changed = true
			}
			during := apitest.WantStatus(t, "the read during the change", threads.read(t, test.query), http.StatusOK)
			if !changed {
				t.Fatal("the read chose no page, so nothing changed between its page and its asks")
			}
			if during.Body.String() != before.Body.String() {
				t.Errorf("a page chosen before the change answers\n%s\nwant what stood when it was chosen\n%s", during.Body, before.Body)
			}
			if after := apitest.DispatchRequest(t, threads.handler, http.MethodGet, threads.target("include=thread"), nil, apitest.BrokerTestPerson); after.Body.String() == before.Body.String() {
				t.Errorf("control: the owner's read after the change still answers %s", after.Body)
			}
		})
	}
}
