//go:build testhooks

package inbox_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type threadLogJSON struct {
	Items  []map[string]any `json:"items"`
	Total  int              `json:"total"`
	Limit  int              `json:"limit"`
	Offset int              `json:"offset"`
}

func (log threadLogJSON) position(index int) string {
	return fmt.Sprintf("%s,%s", log.Items[index]["last_activity_at"], log.Items[index]["id"])
}

func threadLogOf(list string) string {
	return strings.Replace(strings.TrimSuffix(list, "s"), "/api/v1/", "/api/v2/", 1) + "-threads"
}

func readThreadLog(t *testing.T, h http.Handler, log, query string) threadLogJSON {
	t.Helper()
	target := log + "?" + query
	return apitest.DecodeBody[threadLogJSON](t, apitest.WantStatus(t, "GET "+target, testserver.ListRead(t, h, target, apitest.ListReadOptions{}), http.StatusOK))
}

func threadLogPageJSON(t *testing.T, h http.Handler, list, query string) apitest.ThreadPageJSON {
	t.Helper()
	log := readThreadLog(t, h, threadLogOf(list), strings.TrimPrefix(query, "&"))
	page := apitest.ThreadPageJSON{Threads: make([]map[string]any, len(log.Items)), Remaining: log.Total - len(log.Items)}
	if page.Remaining > 0 {
		page.Before = new(log.position(len(log.Items) - 1))
	}
	first := "comment"
	if strings.HasSuffix(list, "/messages") {
		first = "message"
	}
	for i, item := range log.Items {
		page.Threads[i] = map[string]any{first: item, "replies": item["replies"], "last_activity_at": item["last_activity_at"]}
		delete(item, "replies")
		delete(item, "last_activity_at")
	}
	return page
}

func seedPageComment(t *testing.T, db *store.Store, key string, author model.Actor, parent, anchoredAs *string, n int) string {
	t.Helper()
	var id string
	if err := db.Pool.QueryRow(t.Context(), `insert into comments (issue_key, author, body, reply_to, anchor, created_at)
  values ($1,$2,$3,$4,(select anchor from comments where id = $5),$6) returning id::text`,
		key, author, fmt.Sprintf("Comment %d", n), parent, anchoredAs, fixtureTime(n)).Scan(&id); err != nil {
		t.Fatalf("seed comment: %v", err)
	}
	return id
}

func TestThreadPagesWalkTiedThreadsAndFindANestedReplyByTheDocumentAlone(t *testing.T) {
	t.Parallel()
	h, db := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, h, "PROJ", "Tied and nested", "A spec with selected words.")
	person, agent := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "session", ID: authorSession()}
	list := apitest.CommentListOf(issue.Key)
	anchored := apitest.CreateThreadComment(t, h, issue.Key,
		map[string]any{"body": "On the spec", "anchor": map[string]any{"artifact": "spec", "quote": "selected words"}}, "alice").ID
	timeFixtureEntry(t, db, "comments", anchored, 1)
	seedPageComment(t, db, issue.Key, person, nil, nil, 8)
	tied := make([]string, 5)
	for i := range tied {
		tied[i] = seedPageComment(t, db, issue.Key, person, nil, &anchored, 2)
	}
	slices.Sort(tied)
	slices.Reverse(tied)
	reply := seedPageComment(t, db, issue.Key, agent, &tied[2], nil, 2)
	nested := seedPageComment(t, db, issue.Key, agent, &reply, nil, 9)
	onDocument := "&artifact=" + issue.PrimaryArtifactID
	requirePageIDs(t, h, list, "comments", onDocument, 2, append(tied, anchored)...)
	for filter, want := range map[string][]string{"": {reply}, onDocument: {reply, nested}} {
		for _, thread := range pageJSON(t, h, list, filter).Threads {
			if pageThreadID("comments", thread) != tied[2] {
				continue
			}
			var replies []string
			for _, entry := range thread["replies"].([]any) {
				replies = append(replies, entry.(map[string]any)["id"].(string))
			}
			if !slices.Equal(replies, want) {
				t.Errorf("?%s: the thread holds the replies %v, want %v", filter, replies, want)
			}
		}
	}
}

func TestMessageThreadPagesAmongAgentsKeepTheAuthorsThreads(t *testing.T) {
	t.Parallel()
	h, db := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, h, "PROJ", "Agents alone", "A spec")
	agent, target := model.Actor{Kind: "session", ID: authorSession()}, new("session:another")
	write := func(actor model.Actor, parent, target *string, n int) string {
		return seedPageMessage(t, db, issue.Key, actor, parent, target, n)
	}
	mine := []string{write(agent, nil, target, 1), write(agent, nil, target, 1), write(agent, nil, target, 1)}
	slices.Sort(mine)
	slices.Reverse(mine)
	write(model.Actor{Kind: "session", ID: "another"}, nil, target, 2)
	answered := write(agent, nil, target, 3)
	write(model.Actor{Kind: "user", ID: "alice"}, &answered, nil, 4)
	write(agent, nil, nil, 5)
	requirePageIDs(t, h, "/api/v1/issues/"+issue.Key+"/messages", "messages", "&person=none&author="+authorSession(), 2, mine...)
}

type threadLogFixture struct {
	h         http.Handler
	name, log string
	seed      func(n int) string
}

func eachThreadLog(t *testing.T, test func(t *testing.T, f threadLogFixture)) {
	t.Helper()
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, name := range []string{"comment", "message"} {
		t.Run(name, func(t *testing.T) {
			h, db := testserver.NewTestHandlerWithStore(t)
			issue := apitest.CreateInteractionIssue(t, h, "PROJ", "A log of threads", "A spec").Key
			test(t, threadLogFixture{h: h, name: name, log: "/api/v2/issues/" + issue + "/" + name + "-threads", seed: func(n int) string {
				if name == "comment" {
					return seedPageComment(t, db, issue, alice, nil, nil, n)
				}
				return seedPageMessage(t, db, issue, alice, nil, nil, n)
			}})
		})
	}
}

func TestThreadLogsKeepTheThreadsBetweenTwoPositions(t *testing.T) {
	t.Parallel()
	eachThreadLog(t, func(t *testing.T, f threadLogFixture) {
		require := func(query string, total int, want ...string) threadLogJSON {
			t.Helper()
			log := readThreadLog(t, f.h, f.log, query)
			ids := []string{}
			for _, item := range log.Items {
				ids = append(ids, item["id"].(string))
			}
			if !slices.Equal(ids, want) || log.Total != total {
				t.Fatalf("?%s: threads %v of a total of %d, want %v of %d", query, ids, log.Total, want, total)
			}
			return log
		}
		require("", 0)
		oldest := f.seed(1)
		tied := []string{f.seed(2), f.seed(2)}
		slices.Sort(tied)
		newest := f.seed(3)
		whole := require("", 4, newest, tied[1], tied[0], oldest)
		at := func(index int) string { return url.QueryEscape(whole.position(index)) }
		require("after="+at(2), 2, newest, tied[1])
		require("after="+at(3)+"&before="+at(1), 1, tied[0])
		require("after="+at(0), 0)
		require("before="+at(3), 0)
		require("offset=9", 4)
		if page := require("limit=2&offset=1", 4, tied[1], tied[0]); page.Limit != 2 || page.Offset != 1 {
			t.Errorf("the page says limit %d and offset %d, want 2 and 1", page.Limit, page.Offset)
		}
	})
}

func TestThreadLogsRefuseAPositionOrAFilterThatTheyCannotRead(t *testing.T) {
	t.Parallel()
	const early, late, id = "2025-01-01T00:00:00.000000Z", "2999-01-01T00:00:00.000000Z", ",0000000a-0000-4000-8000-000000000000"
	eachThreadLog(t, func(t *testing.T, f threadLogFixture) {
		refused := func(query, code, naming string) {
			t.Helper()
			for _, etag := range []string{"", "*"} {
				response := testserver.ListRead(t, f.h, f.log+"?"+query, apitest.ListReadOptions{Etag: etag})
				apitest.RequireRefusal(t, "?"+query, response, code, naming)
				if got := response.Header().Get("ETag"); got != "" {
					t.Errorf("?%s: the refusal carries the ETag %s", query, got)
				}
			}
		}
		refused("after="+early+id, "POSITION_INVALID", "after")
		f.seed(1)
		refused("after="+late+id, "POSITION_INVALID", "last_activity_at,id")
		refused("author=nobody&after="+late+id, "POSITION_INVALID", "after")
		for _, person := range []string{"", "out", "IN"} {
			refused("person="+person, "INVALID_QUERY", "person")
		}
		if f.name != "comment" {
			refused("artifact="+id[1:], "QUERY_KEY_UNKNOWN", "artifact")
		}
		refused("order=activity", "QUERY_KEY_UNKNOWN", "order")
		refused("limit=0", "INVALID_LIMIT", "100")
		refused("limit=101", "INVALID_LIMIT", "100")
		refused("offset=-1", "INVALID_OFFSET", "offset")
	})
}

func TestTheThreadLogsOfNoIssueAreNotFoundWhereNoProjectIsPrivate(t *testing.T) {
	t.Parallel()
	h := testserver.NewTestHandler(t)
	for _, name := range []string{"comment", "message"} {
		response := testserver.ListRead(t, h, "/api/v2/issues/NOPE-404/"+name+"-threads", apitest.ListReadOptions{})
		apitest.RequireRefused(t, response, http.StatusNotFound, "ISSUE_NOT_FOUND")
	}
}

func TestTheThreadLogsOfAHiddenIssueAnswerAsThoseOfNoIssue(t *testing.T) {
	t.Parallel()
	fixture := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true}), func(f *routedrives.SightFixture) {
		f.Hidden.Message = testserver.SeededID(t, f.Rig, "message", "/api/v1/issues/"+f.Hidden.Issue+"/messages", map[string]any{
			"body": "A note to HIDDEN's session.", "target": "session:" + apitest.SightHiddenSession, "delivery": "aside",
		})
	})
	for name, held := range map[string]string{"comment": fixture.Hidden.Comment, "message": fixture.Hidden.Message} {
		t.Run(name, func(t *testing.T) {
			read := func(issue, login string) *httptest.ResponseRecorder {
				return testserver.ListRead(t, fixture.Rig.Handler, "/api/v2/issues/"+issue+"/"+name+"-threads", apitest.ListReadOptions{Login: login})
			}
			member := apitest.WantStatus(t, "a member's read", read(fixture.Hidden.Issue, apitest.SightControl), http.StatusOK)
			if !strings.Contains(member.Body.String(), held) {
				t.Fatalf("a member's read of the hidden issue holds no %s %s: %s", name, held, member.Body)
			}
			hidden, missing := read(fixture.Hidden.Issue, apitest.SightOutsider), read("NOPE-404", apitest.SightOutsider)
			apitest.RequireRefused(t, hidden, http.StatusNotFound, "ISSUE_NOT_FOUND")
			if want := strings.ReplaceAll(missing.Body.String(), "NOPE-404", fixture.Hidden.Issue); hidden.Body.String() != want {
				t.Errorf("an outsider's read of the hidden issue answers %s, want what no issue answers, %s", hidden.Body, want)
			}
		})
	}
}

type tracedThreadLog struct {
	rig   *testserver.PrivateProjectRig
	log   string
	write func(parent *string, n int) string
}

func eachTracedThreadLog(t *testing.T, tracer func() pgx.QueryTracer, test func(t *testing.T, f tracedThreadLog, tracer pgx.QueryTracer)) {
	t.Helper()
	alice := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	for _, name := range []string{"comment", "message"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			traced := tracer()
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: traced})
			issue := rig.Issue(t, apitest.PrivateTestProject, "A log read during a change", nil)
			test(t, tracedThreadLog{rig: rig, log: "/api/v2/issues/" + issue + "/" + name + "-threads", write: func(parent *string, n int) string {
				if name == "comment" {
					return seedPageComment(t, rig.Database, issue, alice, parent, nil, n)
				}
				return seedPageMessage(t, rig.Database, issue, alice, parent, nil, n)
			}}, traced)
		})
	}
}

func TestThreadLogsReadTheirThreadsInTheSnapshotOfTheirPage(t *testing.T) {
	t.Parallel()
	selection := strings.TrimSpace(threadpage.Select)
	eachTracedThreadLog(t, func() pgx.QueryTracer {
		return &apitest.SweepQueryTrace{Match: func(_ context.Context, sql string) bool { return strings.HasSuffix(sql, selection) }}
	}, func(t *testing.T, f tracedThreadLog, tracer pgx.QueryTracer) {
		thread := f.write(nil, 1)
		reply := func() { f.write(&thread, 2) }
		tracer.(*apitest.SweepQueryTrace).End = func(string, pgx.TraceQueryEndData) {
			if write := reply; write != nil {
				reply = nil
				write()
			}
		}
		during := readThreadLog(t, f.rig.Handler, f.log, "")
		if reply != nil {
			t.Fatal("the read chose no page, so nothing was written between its page and its threads")
		}
		if replies := during.Items[0]["replies"].([]any); len(replies) != 0 {
			t.Errorf("a page chosen before the reply holds it, with last_activity_at %s: %v", during.Items[0]["last_activity_at"], replies)
		}
		after := readThreadLog(t, f.rig.Handler, f.log, "limit=50")
		if replies := after.Items[0]["replies"].([]any); len(replies) != 1 || after.position(0) == during.position(0) {
			t.Errorf("control: the read after the reply answers %v at %s, want one reply above %s", replies, after.position(0), during.position(0))
		}
	})
}

func TestThreadLogsJudgeTheirReaderInTheSnapshotOfTheirPage(t *testing.T) {
	t.Parallel()
	eachTracedThreadLog(t, func() pgx.QueryTracer { return &apitest.AfterTheViewerRead{} }, func(t *testing.T, f tracedThreadLog, tracer pgx.QueryTracer) {
		apitest.SeedSnapshotReader(t, f.rig.Database)
		f.write(nil, 1)
		read := func(query string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.rig.Handler, http.MethodGet, f.log+query, nil, apitest.SnapshotReader)
		}
		apitest.WantStatus(t, "the read before the loss", read("?limit=50"), http.StatusOK)
		hook := tracer.(*apitest.AfterTheViewerRead)
		hook.Act = func() {
			apitest.TakeProjectFromTheReader(t, f.rig.Database, f.rig.Deps.Events, apitest.PrivateTestProject)
		}
		hook.Armed.Store(true)
		lost := read("")
		if !hook.Ran.Load() {
			t.Fatalf("the read asked nothing of what its reader sees, so nothing was taken from them: %d %s", lost.Code, lost.Body)
		}
		apitest.RequireRefused(t, lost, http.StatusNotFound, "ISSUE_NOT_FOUND")
		if etag := lost.Header().Get("ETag"); etag != "" {
			t.Errorf("the refusal carries the ETag %s", etag)
		}
	})
}
