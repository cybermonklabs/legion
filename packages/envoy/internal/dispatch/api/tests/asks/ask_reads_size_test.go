//go:build testhooks

package asks_test

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	apiMoveAccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/inbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/threadpage"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

// TestAskReadsAtProductionSize explains the SQL from the route stages, not another version
// of the reads. Statements that yield arguments for the next stage are explained before the
// untimed read that obtains those arguments. The bare and threaded forms share measurements
// up to the point where their statements or page sizes differ.
// CI leaves DISPATCH_BENCH_DATABASE_URL unset, so the test runs on request alone
// (test_membership/on_request, api_on_request_test).
//
//nolint:paralleltest // it times statement planning and execution on the database openReadSize opens; another test could compete for CPU and PostgreSQL's shared buffers.
func TestAskReadsAtProductionSize(t *testing.T) {
	b := openReadSize(t)
	askIDs := b.ids("ask subjects", `
		with recursive replies(ask_id, id) as (
			select ask_id, id from comments where ask_id is not null
			union select r.ask_id, c.id from replies r join comments c on c.reply_to = r.id
		), scores as (
			select 'replies' as metric, ask_id::text as id, count(*) as n from replies group by ask_id
			union all
			select 'rewordings', payload->>'id', count(*) from events
			where type = 'ask.edited' group by payload->>'id'
			union all
			select 'answers', id, count(*) from (`+
		askrows.AnswerEvents(`e.payload->>'id' as id`, `events e`, `true`)+`
			) answers group by id
			union all
			select 'backlinks', to_id, count(*) from graph_edges
			where to_kind = 'ask' and not (kind = any($1)) group by to_id
		), ranked as (
			select s.id, row_number() over (partition by metric order by n desc, md5(s.id), s.id) as rank
			from scores s join asks a on a.id::text = s.id
		), heavy as (select distinct id from ranked where rank <= 20), sampled as (
			select id::text from asks where id::text not in (select id from heavy) order by md5(id::text), id limit 200
		)
		select id from (select 0 as cohort, id from heavy union all select 1, id from sampled) s
		order by cohort, md5(id), id`, refs.AskBacklinkExclusions)
	issueKeys := b.ids("issue ask-list subjects", `
		with heavy as (
			select issue_key as id from asks where issue_key is not null group by issue_key
			order by count(*) desc, md5(issue_key), issue_key limit 20
		), sampled as (
			select key as id from issues where key not in (select id from heavy) order by md5(key), key limit 200
		)
		select id from (select 0 as cohort, id from heavy union all select 1, id from sampled) s
		order by cohort, md5(id), id`)
	commentIDs := b.ids("comment thread subjects", `
		with recursive threads(root, id) as (
			select id, id from comments where reply_to is null
			union select t.root, c.id from threads t join comments c on c.reply_to = t.id
		), heavy as (
			select root as id from threads group by root having count(*) > 1
			order by count(*) desc, md5(root::text), root limit 20
		), sampled as (
			select id from comments where reply_to is null and id not in (select id from heavy)
			order by md5(id::text), id limit 200
		)
		select id::text from (select 0 as cohort, id from heavy union all select 1, id from sampled) s
		order by cohort, md5(id::text), id`)
	const inboxSize = 158
	open := b.ids("open Inbox asks", `select a.id::text from `+askrows.Judged(askrows.ID, askrows.Open, askrows.IssueOpen)+` a
		where a.open and a.issue_open order by md5(a.id::text), a.id limit $1`, inboxSize)
	var project string
	if err := b.conn.QueryRow(t.Context(), `select a.project_key from `+askrows.Judged(askrows.Open, askrows.IssueOpen, askrows.ProjectKey)+` a
		where a.open and a.issue_open and a.project_key is not null
		group by 1 order by abs(count(*) - $1::bigint), 1 limit 1`, inboxSize).Scan(&project); err != nil {
		t.Fatalf("find the Inbox project nearest %d open asks: %v", inboxSize, err)
	}
	if len(askIDs) == 0 || len(issueKeys) == 0 || len(commentIDs) == 0 || len(open) == 0 {
		t.Fatalf("need a seed with asks, issues, comment threads and open asks; found %d, %d, %d and %d", len(askIDs), len(issueKeys), len(commentIDs), len(open))
	}
	for _, id := range askIDs {
		for _, reader := range readSizeReaders {
			b.singleAsk(askSizeCall{apitest.SingleAskRoute, id, reader.name, reader.actor})
		}
	}
	for _, key := range issueKeys {
		for _, reader := range readSizeReaders {
			b.issueAskLists(askSizeCall{apitest.IssueAsksRoute, key, reader.name, reader.actor})
		}
	}
	for _, reader := range readSizeReaders {
		b.inboxReads(askSizeCall{apitest.InboxRoute, project, reader.name, reader.actor}, open)
		b.personalReplies(askSizeCall{apitest.MyRepliesRoute, reader.actor.ID, reader.name, reader.actor})
	}
	for _, id := range commentIDs {
		for _, reader := range readSizeReaders {
			b.commentThread(askSizeCall{apitest.V1CommentRoute, id, reader.name, reader.actor})
		}
	}
	b.Finish()
}

type askSizeCall struct {
	route, subject, reader string
	who                    model.Actor
}

func (b *readSize) Stage(call askSizeCall, name, sql string, args ...any) {
	b.t.Helper()
	b.measure(call.route, call.subject, call.reader, name, sql, args...)
}

func (b *readSize) ids(what, sql string, args ...any) []string {
	b.t.Helper()
	rows, err := b.conn.Query(b.t.Context(), sql, args...)
	if err != nil {
		b.t.Fatalf("read %s: %v", what, err)
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		b.t.Fatalf("read %s: %v", what, err)
	}
	return values
}

func (b *readSize) queued(call askSizeCall, names []string, queued []*pgx.QueuedQuery) {
	b.t.Helper()
	if len(queued) != len(names) {
		b.t.Fatalf("%s queued %d statements, want %v", call.route, len(queued), names)
	}
	for index, q := range queued {
		b.Stage(call, names[index], q.SQL, q.Arguments...)
	}
}

func (b *readSize) singleAsk(call askSizeCall) {
	ids := []string{call.subject}
	b.queued(call, []string{"asks.One"}, testserver.QueuedCase(b.t, b.t.Context(), asks.Reader{Who: call.who}, asks.One(call.subject)))
	b.askDetails(call, ids)
	b.askThreads(call, ids, true)
}

func (b *readSize) issueAskLists(call askSizeCall) {
	key, ctx, reader := call.subject, b.t.Context(), asks.Reader{Who: call.who}
	b.queued(call, []string{"asks.OfIssue"}, testserver.QueuedCase(b.t, ctx, reader, asks.OfIssue(key, asks.StateAll, nil)))
	ids := b.ids("the issue's ask IDs", `select id::text from asks where issue_key = $1 order by created_at, id`, key)
	b.askDetails(call, ids)
	call.route = apitest.IssueAsksRoute + "?thread=1"
	b.askThreads(call, ids, true)

	call.route = apitest.IssueAsksRoute + "?thread=1&order=activity"
	page, err := threadpage.Parse(url.Values{"order": {"activity"}})
	if err != nil {
		b.t.Fatal(err)
	}
	b.Stage(call, "asks.ThreadPageStatements", asks.ThreadPageStatements[asks.StateAll], page.Args(key)...)
	selected, err := api.ServerAskReadsForTest(testserver.UnsentAskServer()).In(b.conn).ThreadPageUnchecked(ctx, key, asks.StateAll, *page)
	if err != nil {
		b.t.Fatalf("read activity page of %s: %v", key, err)
	}
	if ids := selected.IDs(); len(ids) > 0 {
		b.queued(call, []string{"asks.Picked"}, testserver.QueuedCase(b.t, ctx, reader, asks.Picked(ids)))
		b.askDetails(call, ids)
		b.askThreads(call, ids, true)
	}

	call.route = apitest.V2IssueAsksRoute
	b.Stage(call, "issueHeldQuery", core.IssueHeldQueryForTest, key)
	_, fallback, _ := conversationkit.V2AskListForTest.Limits()
	for _, form := range []struct {
		thread bool
		limit  int
	}{{false, fallback}, {true, core.IncludedPageDefault(conversationkit.V2AskListForTest)}} {
		call.route = apitest.V2IssueAsksRoute
		if form.thread {
			call.route += "?include=thread"
		}
		ids := b.askPage(call, "asks.OfIssue", asks.OfIssue(key, asks.StateAll, &asks.Page{Limit: form.limit}))
		b.askDetails(call, ids)
		if form.thread {
			b.askThreads(call, ids, true)
		}
	}
}

func (b *readSize) askPage(call askSizeCall, name string, page asks.Case) []string {
	b.t.Helper()
	ctx, reader := b.t.Context(), asks.Reader{Who: call.who}
	b.queued(call, []string{name + " count", name + " page"}, testserver.QueuedCase(b.t, ctx, reader, page))
	read, err := api.ServerAskReadsForTest(testserver.UnsentAskServer()).In(b.conn).Read(ctx, reader, page)
	if err != nil {
		b.t.Fatalf("read the %s page of %s: %v", name, call.subject, err)
	}
	ids := make([]string, len(read.Asks))
	for i, ask := range read.Asks {
		ids[i] = ask.ID
	}
	return ids
}

func (b *readSize) askDetails(call askSizeCall, ids []string) {
	if len(ids) == 0 {
		return
	}
	b.queued(call, apitest.AskBesideNames, testserver.QueuedBeside(b.t, b.t.Context(), call.who, ids))
}

func (b *readSize) askThreads(call askSizeCall, ids []string, answers bool) {
	if len(ids) == 0 {
		return
	}
	names, histories := apitest.AskHistoryNames, testserver.QueuedHistories(b.t.Context(), ids)
	if !answers {
		at := slices.Index(names, "asks.Answers")
		names, histories = slices.Delete(slices.Clone(names), at, at+1), slices.Delete(histories, at, at+1)
	}
	b.queued(call, names, histories)
	b.Stage(call, "inboxsql.AskReplyChains", inboxsql.AskReplyChains, ids)
	b.replySides(call, b.replyRows(inboxsql.AskReplyChains, true, ids))
}

func (b *readSize) replyRows(sql string, listed bool, arg any) []model.Comment {
	b.t.Helper()
	rows, err := b.conn.Query(b.t.Context(), sql, arg)
	if err != nil {
		b.t.Fatalf("read reply rows: %v", err)
	}
	replies, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) {
		if listed {
			var askID string
			return conversationkit.ScanCommentForTest(row, &askID)
		}
		return conversationkit.ScanCommentForTest(row)
	})
	if err != nil {
		b.t.Fatalf("scan reply rows: %v", err)
	}
	return replies
}

func (b *readSize) replySides(call askSizeCall, replies []model.Comment) {
	if len(replies) == 0 {
		return
	}
	ids := make([]string, len(replies))
	blocks := map[refs.ItemKind][]string{refs.ItemAsk: {}, refs.ItemComment: {}}
	for i, reply := range replies {
		ids[i] = reply.ID
		if reply.RepliesToBlock != nil {
			owner := refs.ReplyBlockOwner(*reply.RepliesToBlock)
			blocks[owner] = append(blocks[owner], reply.ID)
		}
	}
	b.Stage(call, "scopedCommentSideTablesQuery", conversationkit.ScopedCommentSideTablesQueryForTest,
		append([]any{ids, (*time.Time)(nil), refs.VisibilityArg(call.who)}, refs.CommentScopeArgs(replies)...)...)
	times, timesArguments := conversationkit.FailedAttemptTimesQueryForTest(b.t.Context(), ids, `target`, model.IntentPostComment)
	b.Stage(call, "failedAttemptTimesSQL(target)", times, timesArguments...)
	var batch pgx.Batch
	for _, kind := range []refs.ItemKind{refs.ItemAsk, refs.ItemComment} {
		if err := refs.QueueReplyBlocks(&batch, call.who, kind, blocks[kind], nil, nil); err != nil {
			b.t.Fatal(err)
		}
		q := batch.QueuedQueries[batch.Len()-1]
		b.Stage(call, "refs.ReplyBlocksStatement("+string(kind)+")", q.SQL, q.Arguments...)
	}
}

func (b *readSize) Credential(call askSizeCall) []byte {
	b.t.Helper()
	who := call.who
	who.Credential = &model.Credential{}
	credential, err := access.CredentialArgument(who)
	if err != nil {
		b.t.Fatalf("bind the credential of %s: %v", call.reader, err)
	}
	return credential
}

func (b *readSize) inboxReads(call askSizeCall, open []string) {
	login := model.CanonicalLogin(call.who.ID)
	credential := b.Credential(call)
	snoozes := asks.Reader{Who: call.who, Snoozes: login}
	b.queued(call, []string{"asks.Waiting"}, testserver.QueuedCase(b.t, b.t.Context(), snoozes, asks.Waiting(credential, call.subject, nil, false)))
	if call.reader == "person" {
		filtered := call
		filtered.route += "?assignee=me"
		b.queued(filtered, []string{"asks.Waiting"}, testserver.QueuedCase(b.t, b.t.Context(), snoozes, asks.Waiting(credential, call.subject, &login, false)))
	}
	call.subject = fmt.Sprintf("%d sampled open asks", len(open))
	b.askDetails(call, open)
	b.askThreads(call, open, false)
	keys := b.ids("the open asks' issues",
		`select distinct issue_key from asks where id = any($1::uuid[]) and issue_key is not null`, open)
	var gates pgx.Batch
	documentkit.QueueApprovalGatesForTest(b.t.Context(), &gates, keys)
	gateNames := map[string]string{
		inboxsql.GateReviews: "inboxsql.GateReviews", inboxsql.GateOpenAsks: "inboxsql.GateOpenAsks",
		inboxsql.GateVersions: "inboxsql.GateVersions",
	}
	for _, q := range gates.QueuedQueries {
		name, named := gateNames[q.SQL]
		if !named {
			b.t.Fatalf("the Inbox's gate queued a statement this test does not name: %s", q.SQL)
		}
		b.Stage(call, name, q.SQL, q.Arguments...)
	}
	b.Stage(call, "routeRosterQuery", core.RouteRosterQueryForTest, (*time.Time)(nil))

	for _, mode := range []string{"all", "me"} {
		if mode == "me" && call.reader != "person" {
			continue
		}
		call.route = apitest.V2AsksRoute + "?state=open&include=thread"
		call.subject = "first page"
		filter := asks.Filter{State: asks.StateOpen}
		if mode == "me" {
			call.route += "&waiting_on=me"
			filter.WaitsOn = &call.who.ID
		}
		b.Stage(call, "asks.SnapshotTime", asks.SnapshotTime)
		ids := b.askPage(call, "asks.Across("+mode+")", asks.Across(credential, filter, &asks.Page{Limit: core.IncludedPageDefault(conversationkit.V2AskListForTest)}))
		b.askDetails(call, ids)
		b.askThreads(call, ids, true)
	}
}

func (b *readSize) commentThread(call askSizeCall) {
	id := call.subject
	b.Stage(call, "commentRowQuery", conversationkit.CommentRowQueryForTest, id)
	b.Stage(call, "commentThreadRepliesQuery", conversations.CommentThreadRepliesQueryForTest, id)
	root, err := conversationkit.ScanCommentForTest(b.conn.QueryRow(b.t.Context(), conversationkit.CommentRowQueryForTest, id))
	if err != nil {
		b.t.Fatalf("read comment %s: %v", id, err)
	}
	b.replySides(call, append([]model.Comment{root}, b.replyRows(conversations.CommentThreadRepliesQueryForTest, false, id)...))

	call.route = apitest.V2CommentRoute + "?include=blocks"
	kind := refs.ItemComment
	b.Stage(call, "itemBlockRowsQueries(comment)", conversations.ItemBlockRowsQueriesForTest[kind], id)
	who := call.who
	who.Credential = &model.Credential{}
	viewer, err := access.Resolve(b.t.Context(), b.conn, who)
	if err != nil {
		b.t.Fatalf("resolve what %s sees: %v", call.reader, err)
	}
	who = call.who
	who.Viewer = &viewer
	probe := new(apitest.StatementProbe)
	if _, _, err := refs.Node(b.t.Context(), probe, who, string(kind), id, false); !errors.Is(err, apitest.ErrStatementProbe) {
		b.t.Fatalf("get the comment node loader: %v", err)
	}
	b.Stage(call, "refs.loadCommentNodes", probe.Sql, apitest.DismissedScaleArgs(probe.Args)...)
	var batch pgx.Batch
	refs.QueueBlockEmbeddingStates(&batch, kind.WindowKind(), kind.WindowOwnerKey(id), nil)
	embedding := batch.QueuedQueries[0]
	b.Stage(call, "refs.BlockEmbeddingStatesQuery", embedding.SQL, embedding.Arguments...)
}

func (b *readSize) personalReplies(call askSizeCall) {
	s := &api.ServerForTest{Server: &core.Server{}}
	ctx := b.t.Context()
	b.Stage(call, "clock", apiMoveAccess.SelectNowQueryForTest)
	who := call.who
	who.Credential = &model.Credential{}
	viewer, err := access.Resolve(ctx, b.conn, who)
	if err != nil {
		b.t.Fatalf("resolve what %s sees: %v", call.reader, err)
	}
	countArgs := []any{model.CanonicalLogin(call.who.ID), "", (*string)(nil), access.VisibilityArgument(viewer)}
	b.Stage(call, "myRepliesCountQuery", inbox.MyRepliesCountQueryForTest, countArgs...)
	b.Stage(call, "myRepliesPageQuery", inbox.MyRepliesPageQueryForTest, append(inbox.MyRepliesPageArgsForTest(countArgs, nil, nil), refs.VisibilityArg(call.who))...)
	reach := 50
	call.route += "?kind=reply,agent&limit=50"
	replyArgs := append(inbox.MyRepliesPageArgsForTest(countArgs, &reach, nil), refs.VisibilityArg(call.who))
	b.Stage(call, "myRepliesPageQuery", inbox.MyRepliesPageQueryForTest, replyArgs...)
	replyRows, err := b.conn.Query(ctx, inbox.MyRepliesPageQueryForTest, replyArgs...)
	if err != nil {
		b.t.Fatalf("query personal replies for %s: %v", call.reader, err)
	}
	rows, answered, err := api.ServerScanMyReplyRowsForTest(s, ctx, replyRows)
	replyRows.Close()
	if err != nil {
		b.t.Fatalf("read personal replies for %s: %v", call.reader, err)
	}
	args := inbox.MyRepliesPageArgsForTest(core.UnreadDirectRepliesArgsForTest(call.who.ID, nil), &reach, nil)
	agentQuery := inbox.MyAgentPageQueryForTest(inbox.MyRepliesStateUnreadForTest, nil, true)
	b.Stage(call, "myAgentPageQuery", agentQuery, args...)
	agentRows, err := b.conn.Query(ctx, agentQuery, args...)
	if err != nil {
		b.t.Fatalf("query agent replies for %s: %v", call.reader, err)
	}
	agent, _, err := api.ServerScanMyAgentRowsForTest(s, agentRows, true)
	agentRows.Close()
	if err != nil {
		b.t.Fatalf("read agent replies for %s: %v", call.reader, err)
	}
	rows = append(rows, agent...)
	slices.SortFunc(rows, func(left, right displaymodel.MyReplyRow) int {
		return cmp.Or(right.Reply.CreatedAt.Compare(left.Reply.CreatedAt), cmp.Compare(right.ThreadID, left.ThreadID))
	})
	page := rows[:min(reach, len(rows))]
	var batch pgx.Batch
	inbox.QueueMyReplyPageDetailsForTest(ctx, &batch, page, answered, false, api.ServerDepsForTest(s).Origins)
	for _, q := range batch.QueuedQueries {
		if len(q.Arguments[0].([]string)) == 0 {
			continue
		}
		switch q.SQL {
		case inboxsql.MyReplyAnswers:
			b.Stage(call, "inboxsql.MyReplyAnswers", q.SQL, q.Arguments...)
		case delivery.ResolveSessionTitlesQuery:
			b.Stage(call, "resolveSessionTitlesQuery", q.SQL, q.Arguments...)
		default:
			b.t.Fatalf("the page's second stage queued a statement this test does not name: %s", q.SQL)
		}
	}
}
