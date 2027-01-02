//go:build testhooks

package inbox_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func onEachFollowVersion(t *testing.T, check func(t *testing.T, version string)) {
	t.Helper()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(strings.TrimPrefix(version, "/api/"), func(t *testing.T) {
			t.Parallel()
			check(t, version)
		})
	}
}

func TestASessionThatLeftACommentThreadIsNotSentItsLaterReplies(t *testing.T) {
	t.Parallel()
	onEachFollowVersion(t, func(t *testing.T, version string) {
		f := testserver.NewAnswersFixture(t)
		root := f.Comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
		f.Comment(t, map[string]any{"body": "Friday.", "reply_to": root}, apitest.AnswersSession)
		f.Comment(t, map[string]any{"body": "Friday works for me too.", "reply_to": root}, apitest.AnswersOther)
		f.FollowThread(t, version, http.MethodDelete, root, apitest.AnswersSession)

		reply := f.Comment(t, map[string]any{"body": "Then Friday it is.", "reply_to": root}, "alice")
		f.PublishOutbox(t)

		if f.Reaches(t, reply, apitest.AnswersSession) {
			t.Fatalf("the reply reached %s, which left the thread", apitest.AnswersSession)
		}
		if !f.Reaches(t, reply, apitest.AnswersOther) {
			t.Fatalf("the reply did not reach %s, which wrote in the thread and stayed", apitest.AnswersOther)
		}
		f.Empty(t, apitest.AnswersSession)
		if item := f.Only(t, apitest.AnswersOther); item.ID != reply || item.Relation != model.SessionAnswerRelationRepliedInCommentThread {
			t.Fatalf("%s's item = %+v, want alice's reply %s in the thread", apitest.AnswersOther, item, reply)
		}
	})
}

func TestLeavingAThreadByAReplysIDLeavesTheWholeThread(t *testing.T) {
	t.Parallel()
	onEachFollowVersion(t, func(t *testing.T, version string) {
		f := testserver.NewAnswersFixture(t)
		root := f.Comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
		own := f.Comment(t, map[string]any{"body": "Friday.", "reply_to": root}, apitest.AnswersSession)
		f.FollowThread(t, version, http.MethodDelete, own, apitest.AnswersSession)

		reply := f.Comment(t, map[string]any{"body": "Then Friday it is.", "reply_to": own}, "alice")
		f.PublishOutbox(t)
		if f.Reaches(t, reply, apitest.AnswersSession) {
			t.Fatalf("the reply reached %s, which left the thread through its own reply's id", apitest.AnswersSession)
		}
	})
}

func TestLeavingAThreadByItsDeepestCommentTheOutboxCountsRecordsTheLeaveOnItsRoot(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	root := f.Comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	ctx := context.Background()
	deepest := root
	for range recipients.MaxDepth {
		if err := f.Database.Pool.QueryRow(ctx, `
			insert into comments (issue_key, author, body, reply_to)
			values ($1, '{"kind":"user","id":"alice"}', 'A legacy nested reply.', $2)
			returning id::text
		`, f.Issue, deepest).Scan(&deepest); err != nil {
			t.Fatalf("seed a nested reply: %v", err)
		}
	}
	f.FollowThread(t, "/api/v1", http.MethodDelete, deepest, apitest.AnswersSession)
	var recorded string
	if err := f.Database.Pool.QueryRow(ctx, `
		select from_id from graph_tuples where kind = 'followed_by' and to_id = $1 and not asserted
	`, apitest.AnswersSession).Scan(&recorded); err != nil {
		t.Fatalf("read the recorded leave: %v", err)
	}
	if recorded != root {
		t.Fatalf("the leave is recorded on %s, want the thread's root %s", recorded, root)
	}
}

func TestAReplyThatMentionsASessionThatLeftTheThreadStillReachesIt(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	root := f.Comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	f.Comment(t, map[string]any{"body": "Friday.", "reply_to": root}, apitest.AnswersSession)
	f.FollowThread(t, "/api/v1", http.MethodDelete, root, apitest.AnswersSession)

	mention := f.Comment(t, map[string]any{
		"body": "@answers, can you confirm Friday?", "reply_to": root,
		"mentions": []map[string]any{{"target": "session:" + apitest.AnswersSession}},
	}, "alice")
	f.PublishOutbox(t)
	if !f.SentCommentDelivery(t, mention, apitest.AnswersSession) {
		t.Fatalf("the mention of %s in the thread it left was not delivered", apitest.AnswersSession)
	}
	if item := f.Only(t, apitest.AnswersSession); item.ID != mention || item.Relation != model.SessionAnswerRelationMentionedYou {
		t.Fatalf("%s's item = %+v, want alice's mention %s", apitest.AnswersSession, item, mention)
	}
}

func TestASessionRejoinsAThreadItLeftByFollowingOrByWritingInIt(t *testing.T) {
	t.Parallel()
	onEachFollowVersion(t, func(t *testing.T, version string) {
		t.Run("follow", func(t *testing.T) {
			t.Parallel()
			f := testserver.NewAnswersFixture(t)
			root := f.Comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
			f.Comment(t, map[string]any{"body": "Friday.", "reply_to": root}, apitest.AnswersSession)
			f.FollowThread(t, version, http.MethodDelete, root, apitest.AnswersSession)
			f.FollowThread(t, version, http.MethodPut, root, apitest.AnswersSession)

			reply := f.Comment(t, map[string]any{"body": "Then Friday it is.", "reply_to": root}, "alice")
			f.PublishOutbox(t)
			if !f.Reaches(t, reply, apitest.AnswersSession) {
				t.Fatalf("the reply did not reach %s, which followed the thread again", apitest.AnswersSession)
			}
		})
		t.Run("write", func(t *testing.T) {
			t.Parallel()
			f := testserver.NewAnswersFixture(t)
			root := f.Comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
			f.Comment(t, map[string]any{"body": "Friday.", "reply_to": root}, apitest.AnswersSession)
			f.FollowThread(t, version, http.MethodDelete, root, apitest.AnswersSession)
			f.Comment(t, map[string]any{"body": "On second thought, Thursday.", "reply_to": root}, apitest.AnswersSession)

			reply := f.Comment(t, map[string]any{"body": "Thursday it is.", "reply_to": root}, "alice")
			f.PublishOutbox(t)
			if !f.Reaches(t, reply, apitest.AnswersSession) {
				t.Fatalf("the reply did not reach %s, which wrote in the thread after it left", apitest.AnswersSession)
			}
		})
		t.Run("a thread never written in", func(t *testing.T) {
			t.Parallel()
			f := testserver.NewAnswersFixture(t)
			root := f.Comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
			f.FollowThread(t, version, http.MethodPut, root, apitest.AnswersSession)

			reply := f.Comment(t, map[string]any{"body": "Friday, then.", "reply_to": root}, "bob")
			f.PublishOutbox(t)
			if !f.Reaches(t, reply, apitest.AnswersSession) {
				t.Fatalf("the reply did not reach %s, which followed a thread it never wrote in", apitest.AnswersSession)
			}
		})
	})
}

func TestACommentsAnswerNamesTheThreadItMadeTheSessionFollow(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	comments := "/api/v1/issues/" + f.Issue + "/comments"
	post := func(actor string, body map[string]any) (id, joined string) {
		t.Helper()
		written := apitest.DecodeBody[struct {
			ID     string `json:"id"`
			Joined string `json:"joined_thread"`
		}](t, f.Request(t, http.MethodPost, comments, body, actor))
		return written.ID, written.Joined
	}
	reply := func(actor, root string) string {
		t.Helper()
		_, joined := post(actor, map[string]any{"body": "Friday.", "reply_to": root})
		return joined
	}

	root, joined := post("alice", map[string]any{"body": "Which day do we cut the release?"})
	if joined != "" {
		t.Fatalf("a person's comment names thread %s, want none", joined)
	}
	if joined := reply(apitest.AnswersSession, root); joined != root {
		t.Fatalf("the first reply of %s names thread %q, want %s", apitest.AnswersSession, joined, root)
	}
	latest := f.Comment(t, map[string]any{"body": "Which hour?", "reply_to": root}, "alice")
	f.PublishOutbox(t)
	if !f.Reaches(t, latest, apitest.AnswersSession) {
		t.Fatalf("the reply did not reach %s, which wrote in the thread", apitest.AnswersSession)
	}
	if f.Reaches(t, latest, apitest.AnswersOther) {
		t.Fatalf("the reply reached %s, which has nothing to do with the thread", apitest.AnswersOther)
	}
	if joined := reply(apitest.AnswersSession, latest); joined != "" {
		t.Fatalf("the second reply of %s names thread %s, which it already follows", apitest.AnswersSession, joined)
	}
	f.FollowThread(t, "/api/v1", http.MethodDelete, root, apitest.AnswersSession)
	if joined := reply(apitest.AnswersSession, latest); joined != root {
		t.Fatalf("the reply that rejoins %s to the thread names %q, want %s", apitest.AnswersSession, joined, root)
	}
	f.FollowThread(t, "/api/v1", http.MethodPut, root, apitest.AnswersOther)
	if joined := reply(apitest.AnswersOther, root); joined != "" {
		t.Fatalf("the first reply of %s names thread %s, which it followed before", apitest.AnswersOther, joined)
	}
	own, joined := post(apitest.AnswersSession, map[string]any{"body": "Shall we tag it too?"})
	if joined != own {
		t.Fatalf("a comment that starts a thread names thread %q, want itself, %s", joined, own)
	}
	if joined := reply(apitest.AnswersSession, own); joined != "" {
		t.Fatalf("a reply of %s in the thread it started names thread %s", apitest.AnswersSession, joined)
	}
	ask := f.Ask(t, apitest.AnswersOther, "Which database?")
	if _, joined := post(apitest.AnswersSession, map[string]any{"body": "Which version?", "ask_id": ask}); joined != "" {
		t.Fatalf("a reply to an ask names thread %s, want none", joined)
	}
}

func TestEachThreadFollowChangeIsOneEventAndOneLink(t *testing.T) {
	t.Parallel()
	onEachFollowVersion(t, func(t *testing.T, version string) {
		f := testserver.NewAnswersFixture(t)
		root := f.Comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
		own := f.Comment(t, map[string]any{"body": "Friday.", "reply_to": root}, apitest.AnswersSession)
		f.FollowThread(t, version, http.MethodPut, own, apitest.AnswersSession)
		f.FollowThread(t, version, http.MethodDelete, own, apitest.AnswersSession)
		f.FollowThread(t, version, http.MethodDelete, root, apitest.AnswersSession)
		f.FollowThread(t, version, http.MethodPut, root, apitest.AnswersSession)
		f.FollowThread(t, version, http.MethodPut, root, apitest.AnswersSession)

		rows, err := f.Database.Pool.Query(context.Background(), `
			select type, payload->>'comment_id', payload->>'session_id', payload->'by'->>'id', actor->>'id'
			from events where type like 'thread.%' order by id
		`)
		if err != nil {
			t.Fatalf("read thread follow events: %v", err)
		}
		defer rows.Close()
		var seen []string
		for rows.Next() {
			var kind, comment, session, by, actor string
			if err := rows.Scan(&kind, &comment, &session, &by, &actor); err != nil {
				t.Fatalf("scan thread follow event: %v", err)
			}
			if comment != root || session != apitest.AnswersSession || by != apitest.AnswersSession || actor != apitest.AnswersSession {
				t.Fatalf("%s names comment %s session %s by %s actor %s, want the root %s and %s throughout", kind, comment, session, by, actor, root, apitest.AnswersSession)
			}
			seen = append(seen, kind)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read thread follow events: %v", err)
		}
		if want := []string{"thread.follower_removed", "thread.follower_added"}; !slices.Equal(seen, want) {
			t.Fatalf("thread follow events = %v, want %v: a session that wrote in the thread already follows it, and each repeat changes nothing", seen, want)
		}
		links, _ := threadLinks(t, f, root, apitest.AnswersSession)
		want := []threadLink{
			{Follows: false, Who: apitest.AnswersSession, Cause: "thread.follower_removed"},
			{Follows: true, Who: apitest.AnswersSession, Cause: "thread.follower_added"},
		}
		if !slices.Equal(links, want) {
			t.Errorf("the links are %+v, want %+v", links, want)
		}
		if rows := apitest.CountRows(t, f.Database, `select count(*) from comment_thread_follows`); rows != 0 {
			t.Errorf("the follows left %d rows in comment_thread_follows, want none", rows)
		}
	})
}

type threadLink struct {
	Follows bool
	Who     string
	Cause   string
}

func threadLinks(t *testing.T, f *testserver.AnswersFixture, root, session string) ([]threadLink, []time.Time) {
	t.Helper()
	rows, err := f.Database.Pool.Query(t.Context(), `
		select t.asserted, `+store.TupleWriterSQL("t")+`->>'id', e.type, t.at
		from graph_tuples t
		join graph_nodes node on node.kind = t.to_kind and node.id = t.to_id
		left join events e on e.id = t.source_event and e.payload->>'comment_id' = t.from_id and e.payload->>'session_id' = t.to_id
		where t.from_kind = 'comment' and t.from_id = $1 and t.kind = 'followed_by' and t.to_kind = 'session' and t.to_id = $2
		order by t.seq
	`, root, session)
	if err != nil {
		t.Fatalf("read the links of thread %s to %s: %v", root, session, err)
	}
	var links []threadLink
	var times []time.Time
	var link threadLink
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&link.Follows, &link.Who, &link.Cause, &at}, func() error {
		links, times = append(links, link), append(times, at)
		return nil
	}); err != nil {
		t.Fatalf("read the links of thread %s to %s: %v", root, session, err)
	}
	return links, times
}

func TestEachFollowAndLeaveOfAThreadIsALinkOfItsFirstComment(t *testing.T) {
	t.Parallel()
	onEachFollowVersion(t, func(t *testing.T, version string) {
		f := testserver.NewAnswersFixture(t)
		root := f.Comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
		own := f.Comment(t, map[string]any{"body": "Friday.", "reply_to": root}, apitest.AnswersSession)
		if links, _ := threadLinks(t, f, root, apitest.AnswersSession); len(links) != 0 {
			t.Fatalf("a session that only wrote in the thread has the links %+v, want none", links)
		}

		f.FollowThread(t, version, http.MethodDelete, own, apitest.AnswersSession)
		f.Comment(t, map[string]any{"body": "Thursday, then.", "reply_to": root}, apitest.AnswersSession)
		f.FollowThread(t, version, http.MethodDelete, own, apitest.AnswersSession)
		follow := apitest.DispatchRequest(t, f.Handler, http.MethodPut, version+"/comments/"+root+"/followers/"+apitest.AnswersSession, nil, "alice")
		if follow.Code >= http.StatusBadRequest {
			t.Fatalf("a person makes %s follow: status=%d body=%s", apitest.AnswersSession, follow.Code, follow.Body.String())
		}

		links, times := threadLinks(t, f, root, apitest.AnswersSession)
		left := threadLink{Follows: false, Who: apitest.AnswersSession, Cause: "thread.follower_removed"}
		if want := []threadLink{left, left, {Follows: true, Who: "alice", Cause: "thread.follower_added"}}; !slices.Equal(links, want) {
			t.Fatalf("the links are %+v, want %+v", links, want)
		}
		if !slices.IsSortedFunc(times, time.Time.Compare) || times[0].Equal(times[1]) {
			t.Fatalf("the links are of %v, want each later than the one before", times)
		}
	})
}

func TestWhoAThreadReachesIsReadFromItsLinks(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	const follower = "session-follower"
	root := f.Comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	f.Comment(t, map[string]any{"body": "Friday.", "reply_to": root}, apitest.AnswersSession)
	f.Comment(t, map[string]any{"body": "Friday works.", "reply_to": root}, apitest.AnswersOther)
	f.FollowThread(t, "/api/v1", http.MethodDelete, root, apitest.AnswersSession)
	f.FollowThread(t, "/api/v1", http.MethodPut, root, follower)

	f.RequireThreadFollowers(t, root, "after a leave and a follow", []conversations.CommentThreadFollowerForTest{
		{SessionID: apitest.AnswersOther, How: recipients.HowWriter},
		{SessionID: follower, How: recipients.HowExplicit},
	})
	reply := f.Comment(t, map[string]any{"body": "Then Friday it is.", "reply_to": root}, "alice")
	f.PublishOutbox(t)
	for session, want := range map[string]bool{apitest.AnswersSession: false, apitest.AnswersOther: true, follower: true} {
		if got := f.Reaches(t, reply, session); got != want {
			t.Errorf("the reply reached %s: %t, want %t", session, got, want)
		}
	}
	events := apitest.CountRows(t, f.Database, `select count(*) from events where type like 'thread.%'`)
	f.FollowThread(t, "/api/v1", http.MethodDelete, root, apitest.AnswersSession)
	f.FollowThread(t, "/api/v1", http.MethodPut, root, follower)
	if now := apitest.CountRows(t, f.Database, `select count(*) from events where type like 'thread.%'`); now != events {
		t.Errorf("a leave and a follow that stand already appended %d events, want none", now-events)
	}
}

func TestTheLinkOfAFollowIsTheOneThatTheTriggerWrites(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	root := f.Comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	written := func(t *testing.T, session string) string {
		t.Helper()
		var rows string
		if err := f.Database.Pool.QueryRow(t.Context(), `
			with link as (
				select t.* from graph_tuples t
				where t.from_kind = 'comment' and t.from_id = $1 and t.kind = 'followed_by' and t.to_id = $2 order by t.seq desc limit 1
			), node as (
				select node.* from graph_nodes node where node.kind = 'session' and node.id = $2
			)
			select jsonb_build_object(
				'link', (select to_jsonb(link) - array['seq', 'at', 'who'] || jsonb_build_object('writer', `+store.TupleWriterSQL("link")+`) from link),
				'node', (select to_jsonb(node) - 'made_at' || jsonb_build_object('made with the link', node.made_at = link.at) from node, link),
				'stated', (select jsonb_agg(to_jsonb(stated) - array['seq', 'at', 'who']
				                            || jsonb_build_object('writer', `+store.TupleWriterSQL("stated")+`, 'stated with the link', stated.at = link.at) order by stated.kind)
				           from link, graph_tuples stated where stated.from_kind = 'session' and stated.from_id = $2)
			)::text`, root, session).Scan(&rows); err != nil {
			t.Fatalf("read what the follow of %.40s wrote: %v", session, err)
		}
		return rows
	}
	forget := func(t *testing.T, session string) {
		t.Helper()
		for _, statement := range []string{
			`delete from graph_tuples where kind = 'followed_by' and to_kind = 'session' and to_id = $1`,
			`delete from graph_tuples where from_kind = 'session' and from_id = $1`,
			`delete from graph_nodes where kind = 'session' and id = $1`,
		} {
			apitest.SeedExec(t, f.Database, "forget the session", statement, session)
		}
	}
	for name, session := range map[string]string{
		"a session": "session-of-the-command", "an id too long for a node": strings.Repeat("s", graphstore.MaxAddressBytes+1),
	} {
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			fits := len(session) <= graphstore.MaxAddressBytes
			if method == http.MethodPut && !fits {
				continue
			}
			t.Run(method+" of "+name, func(t *testing.T) {
				forget(t, session)
				answer := apitest.DispatchRequest(t, f.Handler, method, "/api/v1/comments/"+root+"/followers/"+session, nil, "alice")
				apitest.WantStatus(t, method+" of "+name, answer, http.StatusNoContent)
				program := written(t, session)
				if strings.Contains(program, `"node": null`) == fits || !strings.Contains(program, `"kind": "followed_by"`) {
					t.Fatalf("the command wrote %.2000s, want the link, and the session's node where its id fits", program)
				}

				forget(t, session)
				apitest.SeedExec(t, f.Database, "store the same command in the table", `
					insert into comment_thread_follows (comment_id, session_id, follows, since) values ($1, $2, $3, clock_timestamp())
					on conflict (comment_id, session_id) do update set follows = excluded.follows, since = excluded.since`,
					root, session, method == http.MethodPut)
				if trigger := written(t, session); trigger != program {
					t.Errorf("the command wrote\n%.3000s\nand the trigger\n%.3000s", program, trigger)
				}
			})
		}
	}
}

func TestACommandCountsBesideARowThatTheReleaseBeforeWrote(t *testing.T) {
	t.Parallel()
	onEachFollowVersion(t, func(t *testing.T, version string) {
		f := testserver.NewAnswersFixture(t)
		root := f.Comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
		before := func(follows bool) {
			t.Helper()
			storetest.FollowThreads(t, f.Database, storetest.ThreadFollow{Root: root, Session: apitest.AnswersSession, Follows: follows})
		}
		following := []conversations.CommentThreadFollowerForTest{{SessionID: apitest.AnswersSession, How: recipients.HowExplicit}}
		for _, step := range []struct {
			when    string
			command func()
			want    []conversations.CommentThreadFollowerForTest
		}{
			{"the release before follows", func() { before(true) }, following},
			{"this one leaves", func() { f.FollowThread(t, version, http.MethodDelete, root, apitest.AnswersSession) }, nil},
			{"the release before follows again, and its row said so already", func() { before(true) }, following},
			{"this one follows what stands", func() { f.FollowThread(t, version, http.MethodPut, root, apitest.AnswersSession) }, following},
			{"the release before leaves", func() { before(false) }, nil},
			{"this one follows", func() { f.FollowThread(t, version, http.MethodPut, root, apitest.AnswersSession) }, following},
			{"the release before leaves again, and its row said so already", func() { before(false) }, nil},
		} {
			links, _ := threadLinks(t, f, root, apitest.AnswersSession)
			step.command()
			got := f.ThreadFollowersOf(t, version, root)
			if !slices.EqualFunc(got, step.want, func(a, b conversations.CommentThreadFollowerForTest) bool {
				return a.SessionID == b.SessionID && a.How == b.How
			}) {
				t.Fatalf("once %s, the followers are %+v, want %+v", step.when, got, step.want)
			}
			added := 1
			if strings.Contains(step.when, "what stands") {
				added = 0
			}
			if now, _ := threadLinks(t, f, root, apitest.AnswersSession); len(now) != len(links)+added {
				t.Fatalf("once %s, the thread has %d links to the session, want %d", step.when, len(now), len(links)+added)
			}
		}
	})
}

func TestOnlyACopySentForFollowingTheThreadSaysSo(t *testing.T) {
	t.Parallel()
	published := &apitest.RecordingOutboxPublisher{}
	f := testserver.NewAnswersFixtureThrough(t, published)
	const specOnly = "session-spec-only"
	f.Credit(t, apitest.AnswersActor(specSession))
	f.Credit(t, apitest.AnswersActor(specOnly))
	root := f.Comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	for _, session := range []string{apitest.AnswersSession, specSession, apitest.AnswersOther} {
		f.Comment(t, map[string]any{"body": "Friday.", "reply_to": root}, session)
	}

	// sent answers a person's reply with whether each session in want got a copy that says it
	// follows the thread, and fails on a copy that says so to anyone want does not mark.
	sent := func(body string, want map[string]bool) {
		t.Helper()
		reply := f.Comment(t, map[string]any{"body": body, "reply_to": root}, "alice")
		f.PublishOutbox(t)
		says := map[string]bool{}
		for topic, copied := range published.CopiesOf(t, "comment.created", reply) {
			var frame struct {
				FollowsThread bool `json:"follows_thread"`
			}
			if err := json.Unmarshal([]byte(copied.Payload), &frame); err != nil {
				t.Fatalf("decode the copy handed on %s: %v", topic, err)
			}
			says[topic] = frame.FollowsThread
		}
		marked := map[string]bool{}
		for session, follows := range want {
			topic := contracts.LegacyAgentSubject(session)
			got, delivered := says[topic]
			if !delivered || got != follows {
				t.Fatalf("%q: the copy to %s: sent=%t follows_thread=%t, want sent with %t", body, session, delivered, got, follows)
			}
			marked[topic] = follows
		}
		for topic, follows := range says {
			if follows && !marked[topic] {
				t.Fatalf("%q: the copy on %s says it follows the thread, want none there", body, topic)
			}
		}
	}

	// Nobody claims or routes the issue, so the spec's credit reaches its authors first.
	sent("Which hour?", map[string]bool{apitest.AnswersSession: true, specSession: true, apitest.AnswersOther: true, specOnly: false})
	claimed := apitest.SessionRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/"+f.Issue+"/claim", map[string]any{
		"actor": apitest.ClaimActorBody(apitest.AnswersOther, "The claimant"),
	})
	if claimed.Code != http.StatusOK {
		t.Fatalf("claim %s: status=%d body=%s", f.Issue, claimed.Code, claimed.Body.String())
	}
	sent("And the tag?", map[string]bool{apitest.AnswersSession: true, specSession: true, apitest.AnswersOther: false})
}

// If this test fails because it is brittle, delete it.
func TestTheThreadFollowRouteActsOnTheCallersOwnSessionAndRefusesAnAsksThread(t *testing.T) {
	t.Parallel()
	onEachFollowVersion(t, func(t *testing.T, version string) {
		f := testserver.NewAnswersFixture(t)
		root := f.Comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
		f.Comment(t, map[string]any{"body": "Friday.", "reply_to": root}, apitest.AnswersSession)
		follower := func(comment string) string {
			return version + "/comments/" + comment + "/followers/" + apitest.AnswersSession
		}

		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			other := apitest.SessionRequest(t, f.Handler, method, follower(root), map[string]any{
				"actor": apitest.AnswersActor(apitest.AnswersOther),
			})
			if other.Code != http.StatusForbidden || apitest.ResponseCode(t, other) != "FOLLOWER_FORBIDDEN" {
				t.Fatalf("another session's %s: status=%d body=%s, want 403 FOLLOWER_FORBIDDEN", method, other.Code, other.Body.String())
			}
		}

		person := apitest.DispatchRequest(t, f.Handler, http.MethodDelete, follower(root), nil, "alice")
		if person.Code != http.StatusNoContent {
			t.Fatalf("a person's unfollow of %s: status=%d body=%s", apitest.AnswersSession, person.Code, person.Body.String())
		}
		var actor, by string
		if err := f.Database.Pool.QueryRow(context.Background(), `
			select actor->>'id', payload->'by'->>'id' from events where type = 'thread.follower_removed'
		`).Scan(&actor, &by); err != nil {
			t.Fatalf("read the person's thread.follower_removed: %v", err)
		}
		if actor != "alice" || by != "alice" {
			t.Fatalf("thread.follower_removed actor=%s by=%s, want alice's own act", actor, by)
		}

		askID := f.Ask(t, apitest.AnswersSession, "Which database backs the queue?")
		askReply := f.Comment(t, map[string]any{"body": "Which pool size?", "ask_id": askID}, "alice")
		own := map[string]any{"actor": apitest.AnswersActor(apitest.AnswersSession)}
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			refused := apitest.SessionRequest(t, f.Handler, method, follower(askReply), own)
			if refused.Code != http.StatusConflict || apitest.ResponseCode(t, refused) != "ASK_THREAD" {
				t.Fatalf("%s on an ask thread's comment: status=%d body=%s, want 409 ASK_THREAD", method, refused.Code, refused.Body.String())
			}
			remedy := version + "/asks/" + askID + "/followers/" + apitest.AnswersSession
			if !strings.Contains(refused.Body.String(), method+" "+remedy) {
				t.Fatalf("%s on an ask thread's comment: body=%s, want it to name %s %s", method, refused.Body.String(), method, remedy)
			}
			if followed := apitest.SessionRequest(t, f.Handler, method, remedy, own); followed.Code >= http.StatusBadRequest {
				t.Fatalf("the refusal's own %s %s: status=%d body=%s, want it to work", method, remedy, followed.Code, followed.Body.String())
			}
		}
	})
}

func TestAThreadFollowOfACommentItsCallerCannotReadAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	onEachFollowVersion(t, func(t *testing.T, version string) {
		f := testserver.NewAnswersFixture(t)
		root := f.Comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
		if _, err := f.Database.Pool.Exec(t.Context(), `
			update projects set owner = 'alice', visibility = 'private' where key = (select project_key from issues where key = $1)
		`, f.Issue); err != nil {
			t.Fatalf("make the issue's project private: %v", err)
		}
		code := map[string]string{"/api/v1": "NOT_FOUND", "/api/v2": "COMMENT_NOT_FOUND"}[version]
		const missing = "00000000-0000-4000-8000-000000000001"
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			follow := func(comment string) *httptest.ResponseRecorder {
				return apitest.SessionRequest(t, f.Handler, method, version+"/comments/"+comment+"/followers/"+apitest.AnswersSession, map[string]any{
					"actor": apitest.AnswersActor(apitest.AnswersSession),
				})
			}
			absent, hidden := follow(missing), follow(root)
			if absent.Code != http.StatusNotFound || apitest.ResponseCode(t, absent) != code {
				t.Fatalf("%s on a comment that does not exist: status=%d body=%s, want 404 %s", method, absent.Code, absent.Body.String(), code)
			}
			if want := strings.ReplaceAll(absent.Body.String(), missing, root); hidden.Code != absent.Code || hidden.Body.String() != want {
				t.Fatalf("%s on a comment of a project the session cannot read: status=%d body=%s, want what a missing comment answers: status=%d body=%s",
					method, hidden.Code, hidden.Body.String(), absent.Code, want)
			}
		}
		if n := apitest.CountRows(t, f.Database, `select count(*) from graph_tuples where kind = 'followed_by'`); n != 0 {
			t.Fatalf("the refused writes left %d follows, want none", n)
		}
	})
}

func TestFollowerWritesRequireALiteralSubjectToken(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	ask := f.Ask(t, apitest.AnswersSession, "Which database backs the queue?")
	comment := f.Comment(t, map[string]any{"body": "Which pool size?"}, "alice")
	for i, tc := range []struct {
		path string
		want int
	}{
		{"/api/v1/asks/" + ask + "/followers/", http.StatusNoContent},
		{"/api/v2/asks/" + ask + "/followers/", http.StatusOK},
		{"/api/v1/comments/" + comment + "/followers/", http.StatusNoContent},
		{"/api/v2/comments/" + comment + "/followers/", http.StatusOK},
	} {
		ok := apitest.KeyedRequest(t, f.Handler, http.MethodPut, tc.path+"run-holds%2Fexample", nil, "alice", fmt.Sprintf("valid-follow-%d", i))
		if ok.Code != tc.want {
			t.Errorf("PUT %srun-holds%%2Fexample: %d %s, want %d", tc.path, ok.Code, ok.Body.String(), tc.want)
		}
		refused := apitest.KeyedRequest(t, f.Handler, http.MethodPut, tc.path+"TT.victim", nil, "alice", fmt.Sprintf("invalid-follow-%d", i))
		if refused.Code != http.StatusBadRequest || apitest.ResponseCode(t, refused) != "FOLLOWER_INPUT" {
			t.Errorf("PUT %sTT.victim: %d %s, want 400 FOLLOWER_INPUT", tc.path, refused.Code, refused.Body.String())
		}
	}
	if _, err := f.Database.Pool.Exec(t.Context(),
		`insert into ask_followers (ask_id, session_id) values ($1, 'TT.victim')`, ask); err != nil {
		t.Fatal(err)
	}
	removed := apitest.KeyedRequest(t, f.Handler, http.MethodDelete, "/api/v2/asks/"+ask+"/followers/TT.victim", nil, "alice", "remove-legacy-follow")
	if removed.Code != http.StatusNoContent {
		t.Errorf("DELETE of the stored follower: %d %s, want 204", removed.Code, removed.Body.String())
	}
	if n := apitest.CountRows(t, f.Database, `select count(*) from ask_followers where ask_id = $1 and session_id = 'TT.victim'`, ask); n != 0 {
		t.Errorf("DELETE left %d invalid followers, want none", n)
	}
	apitest.AnswerAskV2(t, f.Handler, ask, "alice", map[string]any{"text": "PostgreSQL."})
	f.PublishOutbox(t)
	if got := f.Destinations(t, "ask.answered", ask); !slices.Contains(got, "notifications.agent.run-holds/example") {
		t.Errorf("answer destinations %v lack the slash-ID follower's subject", got)
	}
}

func TestTheThreadFollowersReadListsEachSessionTheThreadReachesToTheSharedToken(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	const editor = "session-editor"
	f.Credit(t, apitest.ClaimActorBody(editor, "The editor"))
	root := f.Comment(t, map[string]any{
		"body": "Is this the spec we ship?", "anchor": map[string]any{"artifact": "spec", "quote": "The issue's spec."},
	}, "alice")
	replied := apitest.SessionRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments", map[string]any{
		"body": "It is.", "reply_to": root, "actor": apitest.ClaimActorBody(apitest.AnswersSession, "The writer"),
	})
	if replied.Code != http.StatusCreated {
		t.Fatalf("%s replies in the thread: status=%d body=%s", apitest.AnswersSession, replied.Code, replied.Body.String())
	}
	reply := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, replied).ID
	followed := apitest.SessionRequest(t, f.Handler, http.MethodPut, "/api/v2/comments/"+root+"/followers/"+apitest.AnswersOther, map[string]any{
		"actor": apitest.ClaimActorBody(apitest.AnswersOther, "The follower"),
	})
	if followed.Code != http.StatusOK {
		t.Fatalf("%s follows the thread: status=%d body=%s", apitest.AnswersOther, followed.Code, followed.Body.String())
	}

	want := []conversations.CommentThreadFollowerForTest{
		{SessionID: apitest.AnswersSession, Title: "The writer", How: recipients.HowWriter},
		{SessionID: editor, Title: "The editor", How: recipients.HowDocument},
		{SessionID: apitest.AnswersOther, Title: "The follower", How: recipients.HowExplicit},
	}
	if follower := apitest.DecodeBody[conversations.CommentThreadFollowerForTest](t, followed); follower != want[2] {
		t.Fatalf("the follow answers %+v, want %+v", follower, want[2])
	}
	versions := []string{"/api/v1", "/api/v2"}
	for _, version := range versions {
		for _, comment := range []string{root, reply} {
			if got := f.ThreadFollowersOf(t, version, comment); !slices.Equal(got, want) {
				t.Fatalf("%s/comments/%s/followers lists %+v, want %+v", version, comment, got, want)
			}
		}
	}
	for index, leaving := range want {
		f.FollowThread(t, "/api/v1", http.MethodDelete, root, leaving.SessionID)
		for _, version := range versions {
			if got, rest := f.ThreadFollowersOf(t, version, reply), want[index+1:]; !slices.Equal(got, rest) {
				t.Fatalf("after %s left, %s/comments/%s/followers lists %+v, want %+v", leaving.SessionID, version, reply, got, rest)
			}
		}
	}
}

func TestTheThreadFollowersReadRefusesAnAsksThreadAMissingCommentAndAProjectTheCallerCannotRead(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	root := f.Comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	f.Comment(t, map[string]any{"body": "Friday.", "reply_to": root}, apitest.AnswersSession)
	askID := f.Ask(t, apitest.AnswersSession, "Which database backs the queue?")
	askReply := f.Comment(t, map[string]any{"body": "Which pool size?", "ask_id": askID}, "alice")
	const missing = "00000000-0000-4000-8000-000000000001"
	versions := []string{"/api/v1", "/api/v2"}
	for _, version := range versions {
		inAsk := apitest.DispatchRequestBearer(t, f.Handler, version+"/comments/"+askReply+"/followers")
		if inAsk.Code != http.StatusConflict || apitest.ResponseCode(t, inAsk) != "ASK_THREAD" ||
			!strings.Contains(inAsk.Body.String(), "GET /api/v2/asks/"+askID+"?include=thread") {
			t.Fatalf("%s: the followers of an ask thread's comment: status=%d body=%s, want 409 ASK_THREAD naming the read of the ask that lists them",
				version, inAsk.Code, inAsk.Body.String())
		}
		absent := apitest.DispatchRequestBearer(t, f.Handler, version+"/comments/"+missing+"/followers")
		if absent.Code != http.StatusNotFound || apitest.ResponseCode(t, absent) != "COMMENT_NOT_FOUND" {
			t.Fatalf("%s: the followers of a comment that does not exist: status=%d body=%s, want 404 COMMENT_NOT_FOUND",
				version, absent.Code, absent.Body.String())
		}
	}

	if _, err := f.Database.Pool.Exec(context.Background(), `
		update projects set owner = 'alice', visibility = 'private' where key = (select project_key from issues where key = $1)
	`, f.Issue); err != nil {
		t.Fatalf("make the issue's project private: %v", err)
	}
	for _, version := range versions {
		absent := apitest.DispatchRequestBearer(t, f.Handler, version+"/comments/"+missing+"/followers")
		for _, comment := range []string{root, askReply} {
			hidden := apitest.DispatchRequestBearer(t, f.Handler, version+"/comments/"+comment+"/followers")
			if want := strings.ReplaceAll(absent.Body.String(), missing, comment); hidden.Code != http.StatusNotFound ||
				hidden.Code != absent.Code || hidden.Body.String() != want {
				t.Fatalf("%s: the followers of comment %s, of a project the shared token cannot read: status=%d body=%s, want what a comment that does not exist answers: status=%d body=%s",
					version, comment, hidden.Code, hidden.Body.String(), absent.Code, want)
			}
		}
		owner := apitest.DispatchRequest(t, f.Handler, http.MethodGet, version+"/comments/"+root+"/followers", nil, "alice")
		if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), `"session_id":"`+apitest.AnswersSession+`"`) {
			t.Fatalf("%s: the project's owner reads the followers: status=%d body=%s, want 200 listing %s",
				version, owner.Code, owner.Body.String(), apitest.AnswersSession)
		}
	}
}

const specSession = "session-spec"

func TestTheThreadFollowersReadListsASessionOnlyTheIssuesSpecCreditsUntilItLeaves(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	f.Credit(t, apitest.ClaimActorBody(specSession, "The spec writer"))
	root := f.Comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	reply := f.Comment(t, map[string]any{"body": "Friday?", "reply_to": root}, "bob")

	listed := []conversations.CommentThreadFollowerForTest{{SessionID: specSession, Title: "The spec writer", How: recipients.HowSpec}}
	for _, comment := range []string{root, reply} {
		f.RequireThreadFollowers(t, comment, "on an issue nobody routes or claims", listed)
	}
	f.FollowThread(t, "/api/v1", http.MethodDelete, root, specSession)
	f.RequireThreadFollowers(t, reply, "after "+specSession+" left the thread", []conversations.CommentThreadFollowerForTest{})
}

func TestTheThreadFollowersReadListsNoSpecSessionOnceASessionClaimsTheIssue(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	f.Credit(t, apitest.ClaimActorBody(specSession, "The spec writer"))
	root := f.Comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	f.RequireThreadFollowers(t, root, "before the claim", []conversations.CommentThreadFollowerForTest{
		{SessionID: specSession, Title: "The spec writer", How: recipients.HowSpec},
	})

	claimed := apitest.SessionRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/"+f.Issue+"/claim", map[string]any{
		"actor": apitest.ClaimActorBody(apitest.AnswersOther, "The claimant"),
	})
	if claimed.Code != http.StatusOK {
		t.Fatalf("claim %s as %s: status=%d body=%s", f.Issue, apitest.AnswersOther, claimed.Code, claimed.Body.String())
	}
	var routed bool
	if err := f.Database.Pool.QueryRow(context.Background(), `
		select coalesce(route, '') <> '' from issues where key = $1
	`, f.Issue).Scan(&routed); err != nil || routed {
		t.Fatalf("after the claim, %s has a route (%v, %v): want none, so the claim alone decides", f.Issue, routed, err)
	}
	f.RequireThreadFollowers(t, root, "once "+apitest.AnswersOther+" claims the issue", []conversations.CommentThreadFollowerForTest{})
}

func TestTheThreadFollowersReadListsNoSpecSessionOnARoutedIssue(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	f.Credit(t, apitest.ClaimActorBody(specSession, "The spec writer"))
	root := f.Comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	f.RequireThreadFollowers(t, root, "before the route", []conversations.CommentThreadFollowerForTest{
		{SessionID: specSession, Title: "The spec writer", How: recipients.HowSpec},
	})

	f.Route(t, "role:reviewer")
	f.RequireThreadFollowers(t, root, "once the issue is routed to role:reviewer", []conversations.CommentThreadFollowerForTest{})
}

func TestTheThreadFollowersReadListsAWriterTheSpecAlsoCreditsOnceAsAWriter(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	f.Credit(t, apitest.ClaimActorBody(apitest.AnswersSession, "The writer"))
	f.Credit(t, apitest.ClaimActorBody(specSession, "The spec writer"))
	root := f.Comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
	replied := apitest.SessionRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments", map[string]any{
		"body": "Friday.", "reply_to": root, "actor": apitest.ClaimActorBody(apitest.AnswersSession, "The writer"),
	})
	if replied.Code != http.StatusCreated {
		t.Fatalf("%s replies in the thread: status=%d body=%s", apitest.AnswersSession, replied.Code, replied.Body.String())
	}

	f.RequireThreadFollowers(t, root, "with a writer the spec credits too", []conversations.CommentThreadFollowerForTest{
		{SessionID: apitest.AnswersSession, Title: "The writer", How: recipients.HowWriter},
		{SessionID: specSession, Title: "The spec writer", How: recipients.HowSpec},
	})
}
