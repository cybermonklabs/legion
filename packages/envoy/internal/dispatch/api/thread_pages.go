package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type askThreadRow struct {
	core.IssueAskRow `dispatch:"private"`
	LastActivityAt   string `json:"last_activity_at"`
}

type askThreadPage struct {
	Threads   []askThreadRow `json:"threads"`
	Before    *string        `json:"before"`
	Remaining int            `json:"remaining"`
}

var (
	askThreadPageQueryAll      = askThreadPageStatement("")
	askThreadPageQueryOpen     = askThreadPageStatement(" and " + asks.NodeStateOf("a") + " = 'open'")
	askThreadPageQueryAnswered = askThreadPageStatement(" and " + asks.NodeStateOf("a") + " = 'answered'")
	askThreadRowsQuery         = `select ` + inboxsql.AskReadColumns + `, ` + core.AskReaderScopeColumn(2) + ` ` + askReadFromByKey + `
		where a.id = any($1::uuid[])
		order by array_position($1::uuid[], a.id)`
)

func askThreadPageStatement(stateFilter string) string {
	resolution := `(` + asks.NodeResolutionOf("a") + `)`
	return `
 with threads as (
  select a.id, greatest(a.created_at, max(c.created_at),
   regexp_replace(` + asks.NodeAnsweredAtTextOf("a") + `, '(\.\d{6})\d+', '\1')::timestamptz,
   regexp_replace(` + resolution + `->>'at', '(\.\d{6})\d+', '\1')::timestamptz
  ) as last_activity_at
  from asks a left join comments c on c.ask_id = a.id
  where a.issue_key = $1` + stateFilter + `
  group by a.id
  having $2 = '' or ` + core.ThreadAuthorMatches("a.author") + `
   or bool_or(` + core.ThreadAuthorMatches("c.author") + `)
   or user_threads_login(` + asks.NodeAnswererOf("a") + `) = user_threads_login($2)
   or ` + core.ThreadAuthorMatches("("+resolution+"->'actor')") + `
 )` + core.SelectThreadPage
}

func (s *server) readAskThreadPage(ctx context.Context, who model.Actor, key, state string, page core.ThreadPage, withThread, trees bool) (askThreadPage, error) {
	var statement string
	switch state {
	case "open":
		statement = askThreadPageQueryOpen
	case "answered":
		statement = askThreadPageQueryAnswered
	default:
		statement = askThreadPageQueryAll
	}
	pool := s.Deps.Store.Pool
	selected, err := core.SelectThreads(ctx, pool, statement, page.Args(key)...)
	if err != nil {
		return askThreadPage{}, err
	}
	result := askThreadPage{Threads: make([]askThreadRow, 0, len(selected.Positions)), Before: selected.Before, Remaining: selected.Remaining}
	if len(selected.Positions) == 0 {
		return result, nil
	}
	ids := selected.Ids()
	var stage pgx.Batch
	var asks []model.Ask
	var lastReplies map[string]model.AskLastReply
	core.QueueAskReads(&stage, &asks, &lastReplies, askThreadRowsQuery, ids, refs.VisibilityArg(who))
	var threads *core.ListedAskThreadRows
	if withThread {
		threads = &core.ListedAskThreadRows{IncludeAnswers: true}
	}
	apply := core.QueueAskListDetails(ctx, &stage, who, ids, threads, trees)
	if err := pool.SendBatchInOneTrip(ctx, &stage).Close(); err != nil {
		return askThreadPage{}, err
	}
	if err := apply(core.AskReadPointers(asks)); err != nil {
		return askThreadPage{}, err
	}
	if threads != nil {
		if err := s.CompleteListedAskThreads(ctx, nil, who, ids, threads, trees); err != nil {
			return askThreadPage{}, err
		}
	}
	reads := s.shapeIssueAskRows(ctx, asks, lastReplies, threads, trees)
	for i, read := range reads {
		result.Threads = append(result.Threads, askThreadRow{IssueAskRow: read, LastActivityAt: selected.Positions[i].Activity()})
	}
	return result, nil
}

func (s *server) shapeIssueAskRows(ctx context.Context, asks []model.Ask, lastReplies map[string]model.AskLastReply, threads *core.ListedAskThreadRows, trees bool) []core.IssueAskRow {
	reader := s.ReadDisplayTrees(ctx, trees)
	rows := make([]core.IssueAskRow, len(asks))
	for i, ask := range asks {
		rows[i].ShapedAsk.Ask = ask
		rows[i].ShapedAsk.Shape(reader)
		if reply, ok := lastReplies[ask.ID]; ok {
			rows[i].LastReply = &reply
		}
		if threads != nil {
			thread := threads.Shape(ask.ID, reader)
			rows[i].Thread = &thread
		}
	}
	reader.Resolve()
	return rows
}
