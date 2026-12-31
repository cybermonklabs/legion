//go:build testhooks

package asks_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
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
	apitest.LegionExec(t, database, `update asks set created_at = $2 where id = any($1::uuid[])`, []string{fifth, sixth}, at)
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
		requireAgreementRefusal(t, "?"+query, response, http.StatusBadRequest, code)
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

func TestTheAskThreadsOfAHiddenIssueAnswerAsThoseOfNoIssue(t *testing.T) {
	t.Parallel()
	fixture := testserver.NewSightFixture(t)
	read := func(issue, login string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.OutsidePerson(login).Send(t, fixture.Rig.Handler, http.MethodGet, "/api/v2/issues/"+issue+"/ask-threads?include=thread", nil)
	}
	member := apitest.WantStatus(t, "a member's read", read(fixture.Hidden.Issue, apitest.SightControl), http.StatusOK)
	if !strings.Contains(member.Body.String(), fixture.Hidden.Ask) {
		t.Fatalf("a member's read of the hidden issue holds no ask %s: %s", fixture.Hidden.Ask, member.Body)
	}
	hidden, missing := read(fixture.Hidden.Issue, apitest.SightOutsider), read("NOPE-404", apitest.SightOutsider)
	requireAgreementRefusal(t, "an outsider's read of the hidden issue", hidden, http.StatusNotFound, "ISSUE_NOT_FOUND")
	if want := strings.ReplaceAll(missing.Body.String(), "NOPE-404", fixture.Hidden.Issue); hidden.Body.String() != want {
		t.Errorf("an outsider's read of the hidden issue answers %s, want what no issue answers, %s", hidden.Body, want)
	}
}
