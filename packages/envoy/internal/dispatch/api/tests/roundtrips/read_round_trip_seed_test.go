//go:build testhooks

package roundtrips_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type threadCorpus struct {
	ask, issue, artifact, comment string
	oneKind, bothKinds            string
	samples                       []roundTripSample
}

type roundTripSeedItem struct {
	name    string
	written [][]string
	tokens  func(i int) []string
	reads   [][]string
}

type roundTripSeed struct {
	n, handled, agentCount int
	prefix, heavy          string
	heavyComments, askID   string
	c                      threadCorpus
	items                  []roundTripSeedItem
	copies                 map[string][]roundTripUnit
}

var roundTripCorpusParts = []func(t *testing.T, handler http.Handler, served *api.ServerForTest, database *store.Store, n int){
	func(t *testing.T, handler http.Handler, served *api.ServerForTest, database *store.Store, n int) {
		seed := newRoundTripSeed(t, handler, served, database, n)
		seed.copyKinds(t, database, "ask reply", "backlink", "comment reply")
		copyRoundTripRewordings(t, database, seed.askID, seed.handled, n, func(i int) string { return seed.Body("wording", i) })
		seed.analyze(t, database)
		roundTripSeeds[n] = seed
	},
	func(t *testing.T, handler http.Handler, served *api.ServerForTest, database *store.Store, n int) {
		seed := roundTripSeedOf(t, n)
		seed.secondPart(t, handler, database)
		testserver.AwaitBackgroundWrites(t, served)
		seed.analyze(t, database)
	},
	func(t *testing.T, handler http.Handler, _ *api.ServerForTest, database *store.Store, n int) {
		seed := roundTripSeedOf(t, n)
		seed.thirdPart(t, handler, database)
		roundTripCorpora[n] = seed.Finish(t, handler, database)
	},
}

var roundTripSeeds = map[int]*roundTripSeed{}

func roundTripSeedOf(t *testing.T, n int) *roundTripSeed {
	t.Helper()
	seed, seeded := roundTripSeeds[n]
	if !seeded {
		t.Fatalf("the round-trip corpus of %d items has a template of its first part and no seed", n)
	}
	return seed
}

func (s *roundTripSeed) Body(kind string, index int) string {
	return fmt.Sprintf("%s %s %04d", s.prefix, kind, index)
}

func newRoundTripSeed(t *testing.T, handler http.Handler, served *api.ServerForTest, database *store.Store, n int) *roundTripSeed {
	t.Helper()
	s := &roundTripSeed{n: n, prefix: uuid.NewString(), copies: map[string][]roundTripUnit{}}
	body := s.Body
	s.heavy = apitest.CreateInteractionIssue(t, handler, "RHEAVY", "One long ask thread", "Scale fixture.\n\nUnpinned fixture.\n").Key
	issue := apitest.CreateInteractionIssue(t, handler, "RINB", "Open asks assigned to the reader", "Scale fixture.").Key
	apitest.AssignIssue(t, handler, issue, "alice")
	artifact := testserver.CreateProjectDocument(t, handler, "RHEAVY", "Document with its own asks", "Separate from the issue.\n")
	s.c = threadCorpus{issue: issue, artifact: artifact.ID}
	seedDocumentAskAlone(t, handler, body("document ask alone", 0))
	ask := apitest.CreatePartAsk(t, handler, s.heavy, body("question", 0), map[string]string{"label": "Yes"})
	s.askID, s.c.ask = ask.ID, ask.ID
	s.heavyComments = "/api/v1/issues/" + s.heavy + "/comments"
	issueComments := "/api/v1/issues/" + issue + "/comments"
	artifactPath := "/api/v1/artifacts/" + artifact.ID
	comment := apitest.CreateThreadComment(t, handler, s.heavy, map[string]any{"body": body("root", 0)}, "bob")
	s.c.comment = comment.ID
	block, _ := apitest.CommentBlockLayout(t, database, comment.ID)
	if block == "" {
		t.Fatal("the comment thread root has no indexed block")
	}
	s.items = []roundTripSeedItem{
		{name: "ask reply", tokens: func(i int) []string { return []string{body("ask reply", i), body("wording", i-1)} }, reads: [][]string{roundTripCommentReads}},
		{name: "backlink", tokens: func(i int) []string { return []string{body("backlink", i)} }, reads: [][]string{roundTripCommentReads}},
		{name: "comment reply", tokens: func(i int) []string { return []string{body("comment reply", i)} }, reads: [][]string{roundTripCommentReads}},
		{name: "issue ask", tokens: func(i int) []string {
			return []string{body("issue ask", i), body("issue reply", 2*i), body("issue reply", 2*i+1)}
		}, reads: [][]string{roundTripAskReads, roundTripCommentReads, roundTripCommentReads}},
		{name: "document ask", tokens: func(i int) []string { return []string{body("artifact ask", i), body("artifact reply", i)} },
			reads: [][]string{roundTripAskReads, roundTripCommentReads}},
	}
	s.handled = min(n, roundTripHandlerItems)
	for i := range s.handled {
		askReply := apitest.SessionComment(t, handler, s.heavyComments, map[string]any{"body": body("ask reply", i), "ask_id": ask.ID})
		rewordRoundTripAsk(t, handler, ask.ID, body("wording", i))
		backlink := apitest.CreateThreadComment(t, handler, s.heavy, map[string]any{
			"body": body("backlink", i) + " dispatch://" + s.heavy + "/ask/" + ask.ID,
		}, "bob")
		reply := map[string]any{"body": body("comment reply", i), "reply_to": comment.ID}
		if n > 1 {
			reply["reply_to_block"] = "b1"
		}
		commentReply := apitest.CreateThreadComment(t, handler, s.heavy, reply, "bob")

		listedAsk, documentAskBody := map[string]any{"question": body("issue ask", i), "actor": apitest.SessionActor()}, map[string]any{"question": body("artifact ask", i), "actor": apitest.SessionActor()}
		if i == 0 {
			listedAsk["anchor"] = map[string]any{"artifact": "spec", "quote": "Scale fixture."}
			documentAskBody["anchor"] = map[string]any{"artifact": artifact.ID, "quote": "Separate from the issue."}
		}
		listed := createRoundTripAsk(t, handler, "/api/v1/issues/"+issue+"/asks", listedAsk)
		issueAsk := []string{listed}
		for side := range 2 {
			issueAsk = append(issueAsk, apitest.SessionComment(t, handler, issueComments, map[string]any{"body": body("issue reply", 2*i+side), "ask_id": listed}).ID)
		}
		documentAsk := createRoundTripAsk(t, handler, artifactPath+"/asks", documentAskBody)
		documentReply := apitest.SessionComment(t, handler, artifactPath+"/comments", map[string]any{
			"body": body("artifact reply", i), "ask_id": documentAsk,
		})
		for k, ids := range [][]string{{askReply.ID}, {backlink.ID}, {commentReply.ID}, issueAsk, {documentAsk, documentReply.ID}} {
			s.items[k].written = append(s.items[k].written, ids)
		}
	}
	testserver.AwaitBackgroundWrites(t, served)
	return s
}

func (s *roundTripSeed) copyKinds(t *testing.T, database *store.Store, names ...string) {
	t.Helper()
	for _, kind := range s.items {
		if slices.Contains(names, kind.name) {
			source := roundTripUnit{ids: kind.written[s.handled-1], tokens: kind.tokens(s.handled - 1)}
			s.copies[kind.name] = copyRoundTripUnit(t, database, source, s.handled, s.n, kind.tokens)
		}
	}
}

func (s *roundTripSeed) analyze(t *testing.T, database *store.Store) {
	t.Helper()
	if s.n == s.handled {
		return
	}
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, "analyze"); err != nil {
		t.Fatalf("analyze the corpus of %d items: %v", s.n, err)
	}
}

func (s *roundTripSeed) secondPart(t *testing.T, handler http.Handler, database *store.Store) {
	t.Helper()
	n, body := s.n, s.Body
	s.copyKinds(t, database, "issue ask", "document ask")
	if n > 1 {
		anchor := apitest.CreateThreadComment(t, handler, s.heavy, map[string]any{
			"body": body("anchor fixture", 0), "anchor": map[string]any{"artifact": "spec", "quote": "Scale fixture."},
		}, "bob").Anchor
		if anchor == nil || anchor.NamesNoBlock() {
			t.Fatalf("anchor fixture has no block: %+v", anchor)
		}
		unpinned := apitest.CreateThreadComment(t, handler, s.heavy, map[string]any{
			"body": body("unpinned anchor fixture", 0), "anchor": map[string]any{"artifact": "spec", "quote": "Scale fixture. Unpinned fixture."},
		}, "bob").Anchor
		if unpinned == nil || unpinned.Orphaned || !unpinned.NamesNoBlock() {
			t.Fatalf("cross-block anchor fixture is not live and unpinned: %+v", unpinned)
		}
		for _, kind := range []string{"ask reply", "comment reply"} {
			var replies [3]string
			for i := range replies {
				replies[i] = s.copies[kind][i].ids[0]
			}
			seedRoundTripOmissionReplies(t, database, replies, anchor, unpinned)
		}
	}
}

func (s *roundTripSeed) thirdPart(t *testing.T, handler http.Handler, database *store.Store) {
	t.Helper()
	n, body := s.n, s.Body
	personalThreads := &apitest.DismissedScaleShape{Database: database, Issue: s.heavy}
	apitest.DismissedScaleCommentPairs(t, personalThreads, s.prefix+" personal", n-1, 2)
	if n > 1 {
		apitest.DismissedScaleMessagePairs(t, personalThreads, s.prefix+" direct", n, 2)
		s.agentCount = n
	}
	answerText := func(i int) string { return body("answer", i%100) }
	answerRoundTripAsk(t, handler, s.askID, 0, s.handled, answerText)
	copyRoundTripAnswers(t, database, s.askID, s.handled, n, answerText)
}

func (s *roundTripSeed) Finish(t *testing.T, handler http.Handler, database *store.Store) threadCorpus {
	t.Helper()
	n, body, c := s.n, s.Body, s.c
	personal := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+s.heavy+"/asks", map[string]any{
		"question": body("personal ask", 0), "anchor": map[string]any{"artifact": "spec", "quote": "Scale fixture."},
	}, "alice")
	personalID := requireAnchoredRoundTripAsk(t, personal)
	apitest.SessionComment(t, handler, s.heavyComments, map[string]any{"body": body("personal clarification", 0), "ask_id": personalID})
	answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+personalID+"/answer", map[string]any{"text": body("personal answer", 0)}, "bob")
	apitest.RequireRoundTripSeedResponse(t, answered, http.StatusOK, "answer Alice's ask")

	c.oneKind = seedRoundTripBlockKinds(t, handler, s.heavy, body("one kind", 0), false)
	c.bothKinds = seedRoundTripBlockKinds(t, handler, s.heavy, body("both kinds", 0), true)
	seedFailedRoundTripDeliveries(t, database)
	if n > s.handled {
		s.analyze(t, database)
		for _, kind := range s.items {
			for at, reads := range kind.reads {
				label := kind.name
				if at > 0 {
					label += fmt.Sprintf(" (its item %d)", at+1)
				}
				c.samples = append(c.samples, roundTripSample{label: label, handler: kind.written[roundTripHandlerSample][at], bulk: s.copies[kind.name][len(s.copies[kind.name])-1].ids[at], reads: reads})
			}
		}
		c.samples = append(c.samples,
			roundTripSample{label: "rewording", kind: roundTripRewording,
				handler: roundTripEventOf(t, database, "ask.edited", s.askID, roundTripHandlerSample), bulk: roundTripEventOf(t, database, "ask.edited", s.askID, n-2)},
			roundTripSample{label: "answer", kind: roundTripAnswer,
				handler: roundTripEventOf(t, database, "ask.answered", s.askID, roundTripHandlerSample), bulk: roundTripEventOf(t, database, "ask.answered", s.askID, n-2)})
	}

	read, comments := requireRoundTripCorpusHolds(t, handler, c, n, func(path string) string { return path })
	requireRoundTripOmissionReplies(t, "ask", read.Replies, n)
	if read.Ask.ReferencedByCount == nil {
		t.Fatal("long ask returned no backlink count")
	}
	apitest.RequireSeedCount(t, "long-ask backlinks", *read.Ask.ReferencedByCount, n)
	if n == 1000 {
		texts := map[string]bool{}
		for _, reply := range read.Replies {
			texts[reply.Body] = true
		}
		for _, edit := range read.Edits {
			texts[edit.Previous.Question] = true
		}
		for _, answer := range read.Answers {
			if answer.Text != nil {
				texts[*answer.Text] = true
			}
		}
		apitest.RequireSeedCount(t, "distinct reply, rewording and answer texts", len(texts), 2100)
	}
	answers := apitest.RoundTripSeedRead[struct{ Total int }](t, handler, "/api/v1/me/answers")
	apitest.RequireSeedCount(t, "long-ask answers on the answer list", answers.Total, n)
	requireRoundTripOmissionReplies(t, "comment", comments.Replies, n)
	if n > 1 && comments.Replies[0].ReplyBlock == nil {
		t.Fatal("comment reply answered no block")
	}
	readReplies := apitest.GetMyReplies(t, handler, "alice", "?kind=reply,agent")
	kinds := map[string]int{}
	for _, thread := range readReplies.Rows {
		if thread.Kind == "agent" {
			kinds["agent"]++
		} else {
			kinds["reply"]++
		}
	}
	apitest.RequireSeedCount(t, "personal reply threads", kinds["reply"], n)
	apitest.RequireSeedCount(t, "personal agent threads", kinds["agent"], s.agentCount)
	return c
}

func requireRoundTripCorpusHolds(t *testing.T, handler http.Handler, c threadCorpus, n int, at func(path string) string) (askroutes.AskRead, core.CommentReadForTest) {
	t.Helper()
	read := apitest.RoundTripSeedRead[askroutes.AskRead](t, handler, at("/api/v1/asks/"+c.ask))
	apitest.RequireSeedCount(t, "long-ask replies", len(read.Replies), n)
	apitest.RequireSeedCount(t, "long-ask edits", len(read.Edits), n)
	apitest.RequireSeedCount(t, "long-ask answers", len(read.Answers), n)
	requireRoundTripListedAsksHold(t, handler, c, n, at)
	comments := apitest.RoundTripSeedRead[core.CommentReadForTest](t, handler, at("/api/v1/comments/"+c.comment))
	apitest.RequireSeedCount(t, "comment thread replies", len(comments.Replies), n)
	for _, reply := range slices.Concat(read.Replies, comments.Replies) {
		if len(reply.Deliveries) != 1 || reply.Deliveries[0].FirstTriedAt == nil || reply.Deliveries[0].StoppedAt == nil {
			t.Fatalf("reply %s holds the deliveries %+v, want one that failed, with the times of its first try and its end", reply.ID, reply.Deliveries)
		}
	}
	requireRoundTripInboxHolds(t, handler, n, at)
	return read, comments
}

const failedRoundTripDeliveries = `
	with replies as (
		select c.id, c.issue_key, case when c.issue_key is null then c.artifact_id end as artifact_id, c.ask_id,
			coalesce(i.last_seq, a.last_seq) as last_seq
		from comments c
		left join issues i on i.key = c.issue_key
		left join artifacts a on a.id = c.artifact_id
		where c.ask_id is not null or c.reply_to is not null
	), attempts as (
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, error)
		select id, 'session:s-refuses', 1, 'btw', 'failed', 'The session refused it.' from replies
	), intents as (
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id,
			state, attempt_count, first_tried_at, settled_at)
		select 'comment', id, 'session:s-refuses', 1, 's-refuses', 'mention', 'btw', 'round-trip:' || id, 'failed', 1, now(), now()
		from replies
	)
	insert into events (issue_key, artifact_id, seq, type, actor, payload, notify, published_at)
	select issue_key, artifact_id, last_seq + row_number() over (partition by issue_key, artifact_id order by id),
		'comment.delivery', '{"kind":"user","id":"alice"}', jsonb_build_object('comment_id', id, 'ask_id', ask_id,
			'target', 'session:s-refuses', 'attempt', 1, 'delivery', 'btw', 'session_id', null, 'state', 'failed',
			'error', 'The session refused it.', 'reply_id', null), false, now()
	from replies
	returning coalesce('issue_key=' || issue_key, 'artifact_id=' || artifact_id)`

func seedFailedRoundTripDeliveries(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := t.Context()
	if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, failedRoundTripDeliveries)
		if err != nil {
			return err
		}
		owners, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		slices.Sort(owners)
		for _, owner := range slices.Compact(owners) {
			column, id, _ := strings.Cut(owner, "=")
			if _, err := tx.Exec(ctx, roundTripOwners[column].settle, id); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed a failed delivery of each reply: %v", err)
	}
}

func requireRoundTripListedAsksHold(t *testing.T, handler http.Handler, c threadCorpus, n int, at func(path string) string) {
	t.Helper()
	listed := apitest.RoundTripSeedRead[[]displaymodel.IssueAskRow](t, handler, at("/api/v1/issues/"+c.issue+"/asks?thread=1"))
	apitest.RequireSeedCount(t, "issue asks", len(listed), n)
	for _, ask := range listed {
		if ask.Thread == nil {
			t.Fatalf("issue ask %s has no thread", ask.ID)
		}
		apitest.RequireSeedCount(t, "replies in issue ask "+ask.ID, len(ask.Thread.Replies), 2)
	}
	document := apitest.RoundTripSeedRead[[]model.Ask](t, handler, at("/api/v1/artifacts/"+c.artifact+"/asks"))
	apitest.RequireSeedCount(t, "unlinked document asks", len(document), n)
}

func requireRoundTripInboxHolds(t *testing.T, handler http.Handler, n int, at func(path string) string) {
	t.Helper()
	inbox := apitest.RoundTripSeedRead[[]core.InboxAskForTest](t, handler, at("/api/v1/inbox?project=RINB"))
	apitest.RequireSeedCount(t, "open Inbox asks", len(inbox), n)
	for _, ask := range inbox {
		apitest.RequireSeedCount(t, "replies in Inbox ask "+ask.ID, len(ask.Thread.Replies), 2)
	}
}

func seedDocumentAskAlone(t *testing.T, handler http.Handler, question string) {
	t.Helper()
	project := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "RDOC", "name": "RDOC project"}, "alice")
	apitest.RequireRoundTripSeedResponse(t, project, http.StatusCreated, "create the project of a document ask alone")
	document := testserver.CreateProjectDocument(t, handler, "RDOC", "Document with an ask alone", "No issue.\n")
	createRoundTripAsk(t, handler, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": question, "actor": apitest.SessionActor(), "anchor": map[string]any{"artifact": document.ID, "quote": "No issue."},
	})
	inbox := apitest.RoundTripSeedRead[[]core.InboxAskForTest](t, handler, "/api/v1/inbox?project=RDOC")
	apitest.RequireSeedCount(t, "RDOC Inbox asks", len(inbox), 1)
	if inbox[0].Issue != nil || len(inbox[0].Thread.Replies) != 0 {
		t.Fatalf("RDOC's Inbox ask has issue %+v and %d replies, want none of either", inbox[0].Issue, len(inbox[0].Thread.Replies))
	}
}

func createRoundTripAsk(t *testing.T, handler http.Handler, path string, ask map[string]any) string {
	t.Helper()
	created := apitest.SessionRequest(t, handler, http.MethodPost, path, ask)
	if ask["anchor"] != nil {
		return requireAnchoredRoundTripAsk(t, created)
	}
	apitest.RequireRoundTripSeedResponse(t, created, http.StatusCreated, "open an ask on "+path)
	return apitest.DecodeBody[model.Ask](t, created).ID
}

func requireAnchoredRoundTripAsk(t *testing.T, created *httptest.ResponseRecorder) string {
	t.Helper()
	apitest.RequireRoundTripSeedResponse(t, created, http.StatusCreated, "open an anchored ask")
	ask := apitest.DecodeBody[model.Ask](t, created)
	if ask.Anchor == nil || ask.Anchor.NamesNoBlock() {
		t.Fatalf("the anchored ask %s names no block: %+v", ask.ID, ask.Anchor)
	}
	return ask.ID
}

func seedRoundTripOmissionReplies(t *testing.T, database *store.Store, ids [3]string, anchor, unpinned *model.Anchor) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `
		with replies as (
			update comments
			set anchor = case id when $1 then $4::jsonb when $2 then $5::jsonb else anchor end,
			    body = case id when $3 then '' else body end
			where id in ($1, $2, $3)
			returning id, anchor, body
		)
		update events e
		set payload = e.payload || jsonb_build_object('anchor', r.anchor, 'body', r.body)
		from replies r
		where e.type = 'comment.created' and e.payload->>'id' = r.id::text
	`, ids[0], ids[1], ids[2], anchor, unpinned)
	if err != nil {
		t.Fatalf("seed comment omission inputs: %v", err)
	}
	apitest.RequireSeedCount(t, "comment omission input events", int(tag.RowsAffected()), len(ids))
}

func requireRoundTripOmissionReplies(t *testing.T, thread string, replies []displaymodel.ShapedComment, n int) {
	t.Helper()
	var pinned, unpinned, emptied int
	for _, reply := range replies {
		if reply.Anchor != nil && !reply.Anchor.Orphaned {
			if reply.Anchor.NamesNoBlock() {
				unpinned++
			} else {
				pinned++
			}
		}
		if reply.Body == "" && reply.DeletedAt == nil {
			emptied++
		}
	}
	want := 0
	if n > 1 {
		want = 1
	}
	apitest.RequireSeedCount(t, thread+" replies with pinned anchors", pinned, want)
	apitest.RequireSeedCount(t, thread+" replies with unpinned anchors", unpinned, want)
	apitest.RequireSeedCount(t, thread+" replies with empty bodies", emptied, want)
}

func rewordRoundTripAsk(t *testing.T, handler http.Handler, askID, question string) {
	t.Helper()
	edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+askID, map[string]any{"question": question, "actor": apitest.SessionActor()})
	apitest.RequireRoundTripSeedResponse(t, edited, http.StatusOK, "reword ask "+askID)
}

func answerRoundTripAsk(t *testing.T, handler http.Handler, askID string, from, to int, text func(i int) string) {
	t.Helper()
	read := apitest.RoundTripSeedRead[askroutes.AskRead](t, handler, "/api/v1/asks/"+askID)
	var previous *string
	if read.Ask.Answer != nil {
		previous = new(apiform.Timestamp(read.Ask.Answer.At))
	}
	for i := from; i < to; i++ {
		answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
			"selected": []string{"Yes"}, "text": text(i), "expected_edited_at": read.Ask.EditedAt, "expected_answer_at": previous,
		}, "alice")
		apitest.RequireRoundTripSeedResponse(t, answered, http.StatusOK, "answer ask "+askID)
		answer := apitest.DecodeBody[model.Ask](t, answered).Answer
		if answer == nil {
			t.Fatal("answer write returned no answer")
		}
		previous = new(apiform.Timestamp(answer.At))
	}
}

func seedRoundTripBlockKinds(t *testing.T, handler http.Handler, issue, question string, both bool) string {
	t.Helper()
	ask := apitest.CreatePartAsk(t, handler, issue, question, map[string]string{"label": "First"}, map[string]string{"label": "Second"})
	root := apitest.CreateThreadComment(t, handler, issue, map[string]any{
		"body": question + " first reply.", "ask_id": ask.ID, "reply_to_block": "b2",
	}, "bob")
	reply := map[string]any{"body": question + " second reply.", "ask_id": ask.ID, "reply_to_block": "b2"}
	if both {
		delete(reply, "ask_id")
		reply["reply_to"], reply["reply_to_block"] = root.ID, "b1"
	}
	apitest.CreateThreadComment(t, handler, issue, reply, "bob")
	read := apitest.RoundTripSeedRead[askroutes.AskRead](t, handler, "/api/v1/asks/"+ask.ID)
	apitest.RequireSeedCount(t, "block replies", len(read.Replies), 2)
	for _, got := range read.Replies {
		if got.ReplyBlock == nil {
			t.Fatalf("reply %s in %s names no block", got.ID, ask.ID)
		}
	}
	return ask.ID
}

func testRoundTripReplyBlockKinds(t *testing.T, rig testserver.ReadWireRig, corpus threadCorpus, targetAt func(*testing.T, string) string, n int, when string,
	table *strings.Builder, names map[string]string, descriptions map[string]bool, counts map[string]readCounts) {
	t.Helper()
	ask := roundTripRoutes[0]
	for _, fixture := range []struct{ label, id string }{{"one kind", corpus.oneKind}, {"both kinds", corpus.bothKinds}} {
		t.Run(fixture.label, func(t *testing.T) {
			row := ask
			row.query = ""
			target := targetAt(t, "/api/v1/asks/"+fixture.id)
			stages, status, code := row.expected(when)
			var first readCounts
			for i := range 2 {
				response, read := rig.Request(t, target, false)
				measurement := measureRead(t, names, descriptions, read)
				label := row.label() + " (reply blocks: " + fixture.label + ")"
				reportReadResponse(t, table, label, n, when, fmt.Sprint(i+1), response, measurement, status, code)
				row.requireStages(t, measurement, when, status, stages)
				if i == 1 {
					compareRoundTripSizes(t, counts, label, n, measurement)
					first = measurement.Counts()
				}
			}
			if fixture.id == corpus.oneKind {
				counts["one kind at same size"] = first
			} else if first != counts["one kind at same size"] {
				t.Errorf("both reply-block kinds sent %v, one kind sent %v", first, counts["one kind at same size"])
			}
		})
	}
}

func testRoundTripMissingRoots(t *testing.T, rig testserver.ReadWireRig, n int, when string, table *strings.Builder, names map[string]string, descriptions map[string]bool) {
	t.Helper()
	for _, fixture := range []struct{ pattern, target string }{
		{apitest.SingleAskRoute, "/api/v1/asks/" + apitest.MissingReadID}, {v2AskRoute, "/api/v2/asks/" + apitest.MissingReadID},
		{apitest.V1CommentRoute, "/api/v1/comments/" + apitest.MissingReadID}, {apitest.V2CommentRoute, "/api/v2/comments/" + apitest.MissingReadID},
		{apitest.V2IssueAsksRoute, "/api/v2/issues/RINB-999999/asks"},
	} {
		for _, row := range roundTripRoutes {
			if row.pattern != fixture.pattern || row.query != "" {
				continue
			}
			t.Run(row.pattern, func(t *testing.T) {
				response, read := rig.Request(t, fixture.target, false)
				measurement := measureRead(t, names, descriptions, read)
				reportReadResponse(t, table, row.label()+" (missing root)", n, when, "1", response, measurement, http.StatusNotFound, "")
				requireReadStages(t, measurement, slices.Concat(apitest.SightGateStages, row.missingRootStages()))
			})
		}
	}
}

type routedRead struct {
	target string
	routed bool
}

func requireRefusedLastReadLeavesTheAsks(t *testing.T, database *store.Store, noListener http.Handler, envoyURL string, reads []routedRead) {
	t.Helper()
	var acquired, refused atomic.Int32
	refusing := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.PrepareConn = func(context.Context, *pgx.Conn) (bool, error) {
			if acquired.Add(1) == refused.Load() {
				return true, apitest.ErrAcquireRefused
			}
			return true, nil
		}
	})
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: refusing, Identity: apitest.HeaderIdentity(database), Settle: time.Hour, EnvoyURL: envoyURL})
	testwait.Receive(t, "the server's boot mark", api.ServerBootMarkForTest(served))
	for _, read := range reads {
		t.Run(read.target, func(t *testing.T) {
			refused.Store(0)
			acquired.Store(0)
			answered := apitest.DispatchRequest(t, handler, http.MethodGet, read.target, nil, "alice")
			last := acquired.Swap(0)
			apitest.RequireRoundTripSeedResponse(t, answered, http.StatusOK, "read the asks with every connection")
			if live := strings.Contains(answered.Body.String(), `"route_status":"live"`); live != read.routed {
				t.Fatalf("a read with every connection holds a live route: %t, want %t: %s", live, read.routed, answered.Body.Bytes())
			}
			refused.Store(last)
			got := apitest.DispatchRequest(t, handler, http.MethodGet, read.target, nil, "alice")
			want := apitest.DispatchRequest(t, noListener, http.MethodGet, read.target, nil, "alice")
			apitest.RequireRoundTripSeedResponse(t, want, http.StatusOK, "read the asks without a configured listener")
			if acquired.Load() < last || got.Code != http.StatusOK || !bytes.Equal(got.Body.Bytes(), want.Body.Bytes()) {
				t.Errorf("the asks whose last read got no connection answered %d %s, want 200 with any route unknown: %s", got.Code, got.Body.Bytes(), want.Body.Bytes())
			}
		})
	}
}

func testRoundTripRoster(t *testing.T, database *store.Store, seed, noListener http.Handler, n int, table *strings.Builder,
	names map[string]string, descriptions map[string]bool, counts map[string]readCounts) {
	t.Helper()
	listener := newRoundTripListener(t, nil)
	routed := apitest.RoutedIssueKey(t, seed, "session:s1")
	askID := testserver.OpenAskAs(t, seed, routed, "s1", "Routed question?")
	unrecorded, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, Identity: apitest.HeaderIdentity(database), Settle: time.Hour, EnvoyURL: listener.URL})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = time.Hour
	apitest.RoundTripSeedRead[askroutes.AskRead](t, unrecorded, "/api/v1/asks/"+askID)
	testwait.Returns(t, "the storage of the listener's answer to end", served.ReadWorkers.Wait)
	emptyRig := testserver.NewReadWireRig(t, database, 2, testserver.TestServerOptions{EnvoyURL: listener.URL})
	emptyResponse, emptySent := emptyRig.Request(t, "/api/v1/asks/"+askID, false)
	if emptyResponse.Code != http.StatusOK {
		t.Fatalf("read the routed ask without replies: %d %s", emptyResponse.Code, emptyResponse.Body.String())
	}
	emptyRead := apitest.DecodeBody[askroutes.AskRead](t, emptyResponse)
	if core.DerefForTest(emptyRead.RouteStatus) != "live" || core.DerefForTest(emptyRead.RouteHolder) != "s1" || len(emptyRead.Replies) != 0 {
		t.Fatalf("routed ask without replies: reach=%+v replies=%+v", emptyRead.AskReach, emptyRead.Replies)
	}
	requireReadStages(t, measureRead(t, names, descriptions, emptySent),
		slices.Concat(apitest.SightGateStages, roundTripRoutes[0].stages[:1], []apitest.ReadStage{{"routeRosterQuery"}}))
	plain := apitest.CreateInteractionIssue(t, seed, "RPLAIN", "No route", "No route.").Key
	testserver.OpenAskAs(t, seed, plain, "s1", "Question without a route?")
	requireRefusedLastReadLeavesTheAsks(t, database, noListener, listener.URL, []routedRead{
		{"/api/v1/asks/" + askID, true},
		{"/api/v1/issues/" + routed + "/asks?thread=1", true},
		{"/api/v1/issues/" + routed + "/asks?" + activityForm, true},
		{"/api/v2/issues/" + routed + "/asks?include=thread", true},
		{"/api/v1/issues/" + plain + "/asks?thread=1", false},
		{"/api/v2/issues/" + plain + "/asks?include=thread", false},
	})
	comment := apitest.CreateThreadComment(t, unrecorded, routed, map[string]any{
		"body": "Please see the routed question.", "ask_id": askID, "mentions": []map[string]string{{"target": "session:s1"}},
	}, "bob")
	testserver.SettledCommentDeliveries(t, database, comment.ID)
	target := "/api/v1/asks/" + askID
	warm := apitest.RoundTripSeedRead[askroutes.AskRead](t, unrecorded, target)
	if core.DerefForTest(warm.RouteStatus) != "live" || len(warm.Replies) != 1 || len(warm.Replies[0].Mentions) == 0 || len(warm.Replies[0].Deliveries) == 0 {
		t.Fatalf("the routed ask needs a fresh live roster, a reply, a mention and a delivery: reach=%+v replies=%+v", warm.AskReach, warm.Replies)
	}
	unknown := apitest.DispatchRequest(t, noListener, http.MethodGet, target, nil, "alice")
	apitest.RequireRoundTripSeedResponse(t, unknown, http.StatusOK, "read the route without a configured listener")
	rig := testserver.NewReadWireRig(t, database, 2, testserver.TestServerOptions{EnvoyURL: listener.URL})
	conn := rig.Acquire(t)
	conn.Release()
	stages := withRouteLookup(slices.Concat(apitest.SightGateStages, roundTripRoutes[0].stages))
	stagesAfterARefusal := slices.Concat(apitest.SightGateStages, roundTripRoutes[0].stages[:1], []apitest.ReadStage{{"routeRosterQuery"}}, roundTripRoutes[0].stages[1:])
	var live int
	for _, roster := range []string{"fresh roster", "unreadable roster"} {
		if roster == "unreadable roster" {
			if _, err := database.Pool.Exec(t.Context(), `alter table route_roster rename to route_roster_unreadable`); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if _, err := database.Pool.Exec(t.Context(), `alter table route_roster_unreadable rename to route_roster`); err != nil {
					t.Error(err)
				}
			}()
		}
		for i := range 2 {
			response, read := rig.Request(t, target, false)
			unprepared := roster == "unreadable roster" && i == 1
			if roster == "unreadable roster" && !unprepared {
				read.Trips = withoutTheCloseAtRelease(t, read.Trips)
			}
			measurement := measureRead(t, names, descriptions, read)
			label := roundTripRoutes[0].label() + " (" + roster + ")"
			reportReadResponse(t, table, label, n, "present", fmt.Sprint(i+1), response, measurement, http.StatusOK, "")
			if !unprepared {
				requireReadStages(t, measurement, stages)
			} else if !slices.EqualFunc(measurement.stages, stagesAfterARefusal, apitest.SameReadStage) {
				t.Errorf("stage statements after a refused roster = %v, want %v; exchanges: %v", measurement.stages, stagesAfterARefusal, measurement.exchanges)
			}
			if roster == "fresh roster" {
				if got := apitest.DecodeBody[testserver.AskReachRead](t, response); core.DerefForTest(got.RouteStatus) != "live" || core.DerefForTest(got.RouteHolder) != "s1" {
					t.Errorf("fresh roster answered %v, want live s1", got)
				}
				live = len(read.Trips)
			} else {
				if !bytes.Equal(response.Body.Bytes(), unknown.Body.Bytes()) {
					t.Errorf("unreadable roster changed the base unknown-route answer\ngot: %s\nwant: %s", response.Body.Bytes(), unknown.Body.Bytes())
				}
				if !unprepared && len(read.Trips) != live {
					t.Errorf("unreadable roster sent %d exchanges, fresh roster sent %d: %v", len(read.Trips), live, measurement.exchanges)
				}
			}
			if i == 1 {
				compareRoundTripSizes(t, counts, label, n, measurement)
			}
		}
	}
}

func withoutTheCloseAtRelease(t *testing.T, trips []storetest.RoundTrip) []storetest.RoundTrip {
	t.Helper()
	last := len(trips) - 1
	if last < 0 || trips[last].Closes == 0 || len(trips[last].Statements)+len(trips[last].Prepared)+len(trips[last].Refused) != 0 {
		t.Errorf("the request's last exchange does not only close what the refused statements left prepared: %+v", trips)
		return trips
	}
	return trips[:last]
}

func runDisplayTreeRow(t *testing.T, rig testserver.ReadWireRig, table *strings.Builder, row roundTripRoute, target string, n int,
	when string, names map[string]string, descriptions map[string]bool, counts map[string]readCounts) {
	t.Helper()
	stages, status, code := row.expected(when)
	pmdoc.ForgetDisplayTreesForTest()
	rig.Request(t, target, true)
	for _, cache := range []string{"cold", "warm"} {
		want := stages
		if cache == "cold" {
			pmdoc.ForgetDisplayTreesForTest()
			if status == http.StatusOK && !routesThatReadNoStoredTree[row.pattern] {
				want = append(slices.Clone(stages), apitest.ReadStage{"texttrees.ReadStatement"})
			}
		}
		response, sent := rig.Request(t, target, true)
		measurement := measureRead(t, names, descriptions, sent)
		label := row.label() + " (Dispatch-Trees: 1, " + cache + ")"
		reportReadResponse(t, table, label, n, when, cache, response, measurement, status, code)
		requireRoundTripListed(t, row, n, response)
		row.requireStages(t, measurement, when, status, want)
		compareRoundTripSizes(t, counts, label, n, measurement)
		if response.Code != http.StatusOK {
			continue
		}
		if body := response.Body.Bytes(); !bytes.Contains(body, []byte(`"rows":[]`)) && !bytes.Contains(body, []byte(`_tree":`)) {
			t.Errorf("%s answered rows with no tree: %.500s", label, body)
		}
		if row.pattern == apitest.SingleAskRoute {
			read := apitest.DecodeBody[askroutes.AskRead](t, response)
			apitest.RequireSeedCount(t, "replies with Dispatch-Trees", len(read.Replies), n)
			if !bytes.Contains(response.Body.Bytes(), []byte(`"body_tree":`)) {
				t.Error("Dispatch-Trees answer contains no reply tree")
			}
		}
	}
}

var routesThatReadNoStoredTree = map[string]bool{apitest.MyRepliesRoute: true, myThreadsRoute: true}
