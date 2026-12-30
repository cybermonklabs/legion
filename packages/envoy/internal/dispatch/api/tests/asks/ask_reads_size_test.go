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

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiMoveAccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
		core.AnswerEventsQueryForTest(`e.payload->>'id' as id`, `events e`, `true`)+`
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
	open := b.ids("open Inbox asks", `select a.id::text `+inboxsql.AskReadFrom+`
		where `+core.AskStateConditionForTest("open", true)+` order by md5(a.id::text), a.id limit $1`, inboxSize)
	var project string
	if err := b.conn.QueryRow(t.Context(), `select coalesce(i.project_key, ar.project_key) `+inboxsql.AskReadFrom+`
		where `+core.AskStateConditionForTest("open", true)+` and coalesce(i.project_key, ar.project_key) is not null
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

func (b *readSize) singleAsk(call askSizeCall) {
	ctx := b.t.Context()
	id := call.subject
	ids := []string{id}
	b.Stage(call, "askRowStatement", api.AskRowStatementForTest(ctx), id, refs.VisibilityArg(call.who))
	b.askCountsAndParts(call, ids)
	sql := fmt.Sprintf(core.ReplyChainQueryForTest, "ask_id")
	b.Stage(call, "replyChainQuery(ask_id)", sql, id)
	b.Stage(call, "askEditsAndRewriteStatement", api.AskEditsAndRewriteStatementForTest, id)
	b.Stage(call, "askAnswersStatement", core.AskAnswersStatementForTest(ctx), ids)
	var followers pgx.Batch
	asks.QueueFollowers(&followers, id, nil)
	q := followers.QueuedQueries[0]
	b.Stage(call, "asks.FollowersQuery", q.SQL, q.Arguments...)
	b.Stage(call, "inboxsql.AskReaches", inboxsql.AskReaches, ids)
	b.replySides(call, b.replyRows(sql, false, id))

	call.route = apitest.V2AskRoute
	read := *core.NewAskV2ReadForTest(core.AskV2ReadFieldsForTest{Order: "a.id", ScopeFor: &call.who})
	core.AskV2ReadWhereForTest(&read, "a.id = "+core.AskV2ReadArgumentForTest(&read, id))
	sql, args := core.AskV2RowsQueryForTest(read, nil)
	b.Stage(call, "askV2RowsQuery(by id)", sql, args...)
}

func (b *readSize) issueAskLists(call askSizeCall) {
	key := call.subject
	b.Stage(call, "readerIssueAsksQueryAll", core.ReaderIssueAsksQueryAllForTest, key, refs.VisibilityArg(call.who))
	ids := b.ids("the issue's ask IDs", `select id::text from asks where issue_key = $1 order by created_at, id`, key)
	b.askDetails(call, ids)
	call.route = apitest.IssueAsksRoute + "?thread=1"
	b.listedAskThreads(call, ids, true)

	call.route = apitest.IssueAsksRoute + "?thread=1&order=activity"
	page, err := core.ParseThreadPageForTest(url.Values{"order": {"activity"}})
	if err != nil {
		b.t.Fatal(err)
	}
	b.Stage(call, "askThreadPageQueryAll", api.AskThreadPageQueryAllForTest, core.ThreadPageArgsForTest(*page, key)...)
	selected, err := core.SelectThreadsForTest(b.t.Context(), b.conn, api.AskThreadPageQueryAllForTest, core.ThreadPageArgsForTest(*page, key)...)
	if err != nil {
		b.t.Fatalf("read activity page of %s: %v", key, err)
	}
	if ids := core.SelectedThreadsIdsForTest(selected); len(ids) > 0 {
		b.Stage(call, "askThreadRowsQuery", api.AskThreadRowsQueryForTest, ids, refs.VisibilityArg(call.who))
		b.askDetails(call, ids)
		b.listedAskThreads(call, ids, true)
	}

	call.route = apitest.V2IssueAsksRoute
	b.Stage(call, "issueHeldQuery", core.IssueHeldQueryForTest, key)
	read := *core.NewAskV2ReadForTest(core.AskV2ReadFieldsForTest{Order: "a.created_at, a.id", ScopeFor: &call.who})
	core.AskV2ReadWhereForTest(&read, "a.issue_key = "+core.AskV2ReadArgumentForTest(&read, key))
	b.Stage(call, "askV2Read.ownerCountQuery(issue)", core.AskV2ReadOwnerCountQueryForTest(read), core.AskV2ReadArgumentsForTest(&read)...)
	_, fallback, _ := core.V2AskListForTest.Limits()
	for _, form := range []struct {
		thread bool
		limit  int
	}{{false, fallback}, {true, core.IncludedPageDefaultForTest(core.V2AskListForTest)}} {
		call.route = apitest.V2IssueAsksRoute
		if form.thread {
			call.route += "?include=thread"
		}
		ids := b.v2AskPage(call, "issue", read, form.limit)
		b.askDetails(call, ids)
		if form.thread {
			b.listedAskThreads(call, ids, true)
		}
	}
}

func (b *readSize) v2AskPage(call askSizeCall, form string, read core.AskV2ReadForTest, limit int) []string {
	b.t.Helper()
	page := core.PageQueryForTest{Limit: limit}
	sql, args := core.AskV2RowsQueryForTest(read, &page)
	b.Stage(call, "askV2RowsQuery("+form+")", sql, args...)
	rows, err := api.ServerAskV2RowsForTest((&api.ServerForTest{Server: &core.Server{}}), b.t.Context(), b.conn, read, &page)
	if err != nil {
		b.t.Fatalf("read %s ask page of %s: %v", form, call.subject, err)
	}
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	return ids
}

func (b *readSize) askDetails(call askSizeCall, ids []string) {
	if len(ids) == 0 {
		return
	}
	var batch pgx.Batch
	events.QueueOpenedEventIDs(b.t.Context(), &batch, ids, nil)
	q := batch.QueuedQueries[0]
	b.Stage(call, "openedEventIDsStatement", q.SQL, q.Arguments...)
	b.askCountsAndParts(call, ids)
	b.Stage(call, "inboxsql.AskRewrites", inboxsql.AskRewrites, ids, core.IntervalOfForTest(core.AskRewriteBoundForTest()))
}

func (b *readSize) askCountsAndParts(call askSizeCall, ids []string) {
	var batch pgx.Batch
	if err := refs.QueueAskBacklinkCounts(b.t.Context(), &batch, call.who, ids, nil); err != nil {
		b.t.Fatal(err)
	}
	refs.QueueAskPartRows(&batch, ids)
	read := slices.DeleteFunc(slices.Clone(batch.QueuedQueries), func(q *pgx.QueuedQuery) bool { return apitest.StatementBoundName(q.SQL) != "" })
	for i, name := range []string{"refs.QueueAskBacklinkCounts", "refs.AskPartRowsStatement"} {
		q := read[i]
		b.Stage(call, name, q.SQL, q.Arguments...)
	}
}

func (b *readSize) listedAskThreads(call askSizeCall, ids []string, answers bool) {
	if len(ids) == 0 {
		return
	}
	ctx := b.t.Context()
	b.Stage(call, "inboxsql.AskReplyChains", inboxsql.AskReplyChains, ids)
	b.Stage(call, "inboxsql.AskEdits", inboxsql.AskEdits(ctx), ids)
	b.Stage(call, "inboxsql.AskFollowers", inboxsql.AskFollowers, ids)
	b.Stage(call, "inboxsql.AskReaches", inboxsql.AskReaches, ids)
	if answers {
		b.Stage(call, "askAnswersStatement", core.AskAnswersStatementForTest(ctx), ids)
	}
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
			return core.ScanCommentForTest(row, &askID)
		}
		return core.ScanCommentForTest(row)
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
			owner := core.ReplyBlockOwnerForTest(*reply.RepliesToBlock)
			blocks[owner] = append(blocks[owner], reply.ID)
		}
	}
	b.Stage(call, "scopedCommentSideTablesQuery", core.ScopedCommentSideTablesQueryForTest,
		append([]any{ids, (*time.Time)(nil), refs.VisibilityArg(call.who)}, refs.CommentScopeArgs(replies)...)...)
	times, timesArguments := core.FailedAttemptTimesQueryForTest(b.t.Context(), ids, `target`, model.IntentPostComment)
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
	b.Stage(call, "inboxRowsQuery", api.InboxRowsQueryForTest(false), call.subject, "", "", string(credential), login, refs.VisibilityArg(call.who))
	if call.reader == "person" {
		filtered := call
		filtered.route += "?assignee=me"
		b.Stage(filtered, "inboxRowsQuery", api.InboxRowsQueryForTest(false), call.subject, "login", login, string(credential), login, refs.VisibilityArg(call.who))
	}
	call.subject = fmt.Sprintf("%d sampled open asks", len(open))
	b.askDetails(call, open)
	b.listedAskThreads(call, open, false)
	keys := b.ids("the open asks' issues",
		`select distinct issue_key from asks where id = any($1::uuid[]) and issue_key is not null`, open)
	var gates pgx.Batch
	core.QueueApprovalGatesForTest(b.t.Context(), &gates, keys)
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
		read := *core.NewAskV2ReadForTest(core.AskV2ReadFieldsForTest{Order: api.AskListOrderForTest(core.QuerySort{}), ScopeFor: &call.who})
		core.AskV2ReadWhereForTest(&read, core.AskStateConditionForTest("open", true))
		if mode == "me" {
			call.route += "&waiting_on=me"
			core.AskV2ReadWhereForTest(&read, inboxsql.AskedOfPersonExpression+" = "+core.AskV2ReadArgumentForTest(&read, call.who.ID))
		}
		core.AskV2ReadWhereForTest(&read, inboxsql.InboxAskVisible(access.ResolveArgumentSQL(core.AskV2ReadArgumentForTest(&read, string(credential)))))
		b.Stage(call, "askSnapshotV2Query", api.AskSnapshotV2QueryForTest)
		b.Stage(call, "askV2Read.countsQuery("+mode+")", core.AskV2ReadCountsQueryForTest(read), core.AskV2ReadArgumentsForTest(&read)...)
		ids := b.v2AskPage(call, mode, read, core.IncludedPageDefaultForTest(core.V2AskListForTest))
		b.askDetails(call, ids)
		b.listedAskThreads(call, ids, true)
	}
}

func (b *readSize) commentThread(call askSizeCall) {
	id := call.subject
	b.Stage(call, "commentRowQuery", core.CommentRowQueryForTest, id)
	b.Stage(call, "commentThreadRepliesQuery", conversations.CommentThreadRepliesQueryForTest, id)
	root, err := core.ScanCommentForTest(b.conn.QueryRow(b.t.Context(), core.CommentRowQueryForTest, id))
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
	b.Stage(call, "myRepliesCountQuery", apiMoveAccess.MyRepliesCountQueryForTest, countArgs...)
	b.Stage(call, "myRepliesPageQuery", apiMoveAccess.MyRepliesPageQueryForTest, append(apiMoveAccess.MyRepliesPageArgsForTest(countArgs, nil, nil), refs.VisibilityArg(call.who))...)
	reach := 50
	call.route += "?kind=reply,agent&limit=50"
	replyArgs := append(apiMoveAccess.MyRepliesPageArgsForTest(countArgs, &reach, nil), refs.VisibilityArg(call.who))
	b.Stage(call, "myRepliesPageQuery", apiMoveAccess.MyRepliesPageQueryForTest, replyArgs...)
	replyRows, err := b.conn.Query(ctx, apiMoveAccess.MyRepliesPageQueryForTest, replyArgs...)
	if err != nil {
		b.t.Fatalf("query personal replies for %s: %v", call.reader, err)
	}
	rows, answered, err := api.ServerScanMyReplyRowsForTest(s, ctx, replyRows)
	replyRows.Close()
	if err != nil {
		b.t.Fatalf("read personal replies for %s: %v", call.reader, err)
	}
	args := apiMoveAccess.MyRepliesPageArgsForTest(core.UnreadDirectRepliesArgsForTest(call.who.ID, nil), &reach, nil)
	agentQuery := apiMoveAccess.MyAgentPageQueryForTest(apiMoveAccess.MyRepliesStateUnreadForTest, nil, true)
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
	apiMoveAccess.QueueMyReplyPageDetailsForTest(ctx, &batch, page, answered, false, api.ServerDepsForTest(s).Origins)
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
