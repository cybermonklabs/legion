package inbox

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// statement is one statement of a read and its arguments.
type statement struct {
	text string
	args []any
	// counting is a statement that builds no entry (Request.CountsOnly); atCut one that reads at the
	// cut its context carries, which reads no thread and no agent conversation.
	counting, atCut bool
}

// half names one of the read's two statements: the asks that wait, or the reader's threads, agent
// conversations and waiting command-bar plans, each with its counts and every record its items
// draw. A list shares one
// snapshot between the halves; a counts-only read gives each statement its own snapshot. A read
// at a cut writes the ask half alone.
type half int

const (
	askHalf half = iota
	threadHalf
)

// argument is where one argument of a statement comes from: the request it is sent for, or a value
// of this build.
type argument func(Request) any

// fixed is the argument value whatever the request.
func fixed(value any) argument { return func(Request) any { return value } }

// template is a statement's text, with where each of its arguments comes from. Every request of
// one shape (shapeOf) is sent the same text, so a half's template is built once for each shape and
// kept (statementOf): building one splices a few kilobytes of fragments for a statement that
// counts and some hundred for a list, which is on the read's path before either half can start.
type template struct {
	text            string
	args            []argument
	counting, atCut bool
}

// bound is t's statement for r.
func (t template) bound(r Request) statement {
	args := make([]any, len(t.args))
	for index, arg := range t.args {
		args[index] = arg(r)
	}
	return statement{text: t.text, args: args, counting: t.counting, atCut: t.atCut}
}

// shape is everything of a request that a half's text depends on (build): any two requests of one
// shape differ in their arguments alone.
type shape struct {
	which half
	// counting is Request.CountsOnly; unread is State StateUnread; trees is Trees.
	counting, unread, trees bool
	// mine is a request whose ask entries wait on the reader (waitingOf), which reads no other
	// person's ask.
	mine bool
	// narrowed is a request that names an issue or an artifact, which reads no agent conversation
	// and no plan.
	narrowed bool
	checkIns bool
}

func shapeOf(r Request, which half) shape {
	return shape{
		which: which, counting: r.CountsOnly, unread: r.State == StateUnread, trees: r.Trees,
		mine: waitingOf(r) == any(r.Reader), narrowed: r.Issue != "" || r.Artifact != "",
		checkIns: r.CheckIns,
	}
}

// templates are the templates statementOf built, by shape.
var templates sync.Map

// statementOf is the statement of r's half which: its shape's template (templates), built the
// first time a request of that shape is read, bound to r. A read at a cut is built each time, since
// its text names the cut (asof.AskEventsAtCut).
func statementOf(ctx context.Context, r Request, which half) (statement, error) {
	if len(r.Credential) == 0 {
		return statement{}, fmt.Errorf("read the inbox: authenticated credential is required")
	}
	if _, atCut := asof.CutFrom(ctx); atCut {
		built, err := build(ctx, r, which)
		if err != nil {
			return statement{}, err
		}
		return built.bound(r), nil
	}
	key := shapeOf(r, which)
	if kept, held := templates.Load(key); held {
		return kept.(template).bound(r), nil
	}
	built, err := build(ctx, r, which)
	if err != nil {
		return statement{}, err
	}
	templates.Store(key, built)
	return built.bound(r), nil
}

// waitingOf is whom r's ask entries wait on: the reader, the person r names, or nil for anyone.
func waitingOf(r Request) any {
	switch r.WaitingOn {
	case "", WaitingOnMe:
		return r.Reader
	case WaitingOnAnyone:
		return nil
	default:
		return r.WaitingOn
	}
}

// binder binds each new argument at the next placeholder.
type binder struct {
	args []argument
}

func (b *binder) bind(value argument) string {
	b.args = append(b.args, value)
	return "$" + strconv.Itoa(len(b.args))
}

// placeholder is a placeholder of a statement spliced into the read's own.
var placeholder = regexp.MustCompile(`\$([0-9]+)`)

// bindFragment is fragment, a statement or a part of one that another read writes over $1, $2...,
// with each of its placeholders bound to the expression values names at that position: a
// placeholder of this statement, or an expression over the page. Every fragment is a constant of
// this build, so a placeholder past values is a fault of this file, which Read's tests reach.
func bindFragment(fragment string, values ...string) string {
	return placeholder.ReplaceAllStringFunc(fragment, func(found string) string {
		position, _ := strconv.Atoi(found[1:])
		if position < 1 || position > len(values) {
			panic(fmt.Sprintf("bindFragment: %s is past the %d values bound to its fragment", found, len(values)))
		}
		return values[position-1]
	})
}

var askTypes = askrows.Judged(askrows.ID, askrows.Type)

// rankOf is the highest-ranked priority, live now, that the issue issue names advances, its own or
// inherited (priority_members), as a lateral of three columns: its id, its title and its rank. An
// inherited one counts for the viewer where a parent that advances it itself is reached through parents
// the viewer sees, as the v2 issue list counts it (api/issues/lists/issue_list_v2.go). Every issue between a
// member and the parent it inherits from is a member too, so a priority with no member hidden from the
// viewer counts without the climb.
func rankOf(issue string) string {
	seen := func(alias string) string { return access.ProjectClause(alias+".project_key", viewer) }
	return `left join lateral (
			select pn.id, pn.attributes->>'` + prioritystore.AttributeTitle + `' as title,
			       pn.attributes->>'` + prioritystore.AttributeRank + `' as rank
			from priority_members pm
			join priority_nodes pn on pn.kind = '` + prioritystore.KindPriority + `' and pn.id = pm.priority_id
			     and pn.state = '` + prioritystore.StateLive + `'
			where pm.issue_key = ` + issue + ` and (pm.own or case when ` + access.EveryRowSeen(viewer) + ` then true
				else pm.priority_id not in (
					select held.priority_id from priority_members held where (` + seen("held") + `) is not true
				) or exists (
				with recursive ` + refs.IssueChainTermByKey("seen_chain", "issues i where i.key = "+issue, seen) + `
				select from seen_chain c
				join priority_members origin on origin.issue_key = c.key and origin.priority_id = pm.priority_id and origin.own
				where c.depth > 0 and c.seen_open
				offset 0) end)
			order by pn.attributes->>'` + prioritystore.AttributeRank + `' collate "C", pn.id
			limit 1
		) rank on true`
}

// lazy binds value at the next placeholder the first time its answer is called, so a statement
// that names it nowhere binds no argument, which PostgreSQL could not type.
func (b *binder) lazy(value argument) func() string {
	var bound string
	return func() string {
		if bound == "" {
			bound = b.bind(value)
		}
		return bound
	}
}

// build writes the template of the half of r's read that which names, for every request of r's
// shape (shapeOf): each choice of text it makes reads a field of the shape, and each value of r it
// sends is an argument taken from the request it is bound to.
//
// Every fragment is bound to the statement's own placeholders (bindFragment).
//
// The half's entries are read first, without what they draw: each open ask the Inbox lists that
// the request keeps, or each of the reader's thread rows in the request's state, each of their
// agent conversations in it and each of their command-bar plans that waits for them, with the
// moment it is ordered by. What the entries draw is read for
// them alone, each part by the statement the older read sends for it, over the ids of the half's
// rows of its kind. A statement that counts reads no entry and no part. Both halves answer the
// same columns, in the same order (columns, read.go), a column the other half reads as null.
func build(ctx context.Context, r Request, which half) (template, error) {
	var b binder
	login := b.bind(func(r Request) any { return r.Reader })
	rawID := b.lazy(func(r Request) any { return r.Who.ID })
	credential := b.bind(func(r Request) any { return r.Credential })
	_, atCut := asof.CutFrom(ctx)
	sh := shapeOf(r, which)
	st := template{counting: sh.counting, atCut: atCut}
	asks := which == askHalf
	if atCut && !asks {
		return template{}, fmt.Errorf("build the inbox's thread half at a cut, which reads no thread")
	}

	// r is read only through sh below, and every value of it the statement sends is an argument.
	// The narrowing binds lazily: a statement that counts names none of it.
	typesArg := b.lazy(func(r Request) any {
		if len(r.Types) > 0 {
			return r.Types
		}
		return nil
	})
	issueArg := b.lazy(func(r Request) any { return r.Issue })
	artifactArg := b.lazy(func(r Request) any {
		if r.Artifact != "" {
			return r.Artifact
		}
		return nil
	})
	issue := func() string { return issueArg() + `::text` }
	artifactParam := func() string { return artifactArg() + `::uuid` }

	snoozeColumn, snoozeJoin := `null::timestamptz`, ``
	if !atCut {
		snoozeColumn, snoozeJoin = `sn.snoozed_until`, `
		left join `+askrows.SnoozedUnchecked+` sn on sn.ask_id = a.id and sn.login = `+login
	}
	// Read access once per statement, in the same snapshot as the rows it admits.
	// At a cut the resolver still reads the present ACL tables, not the historical row shadows.
	ctes := `
	request_visibility as materialized (select ` + access.ResolveArgumentSQL(credential) + ` as arg)`
	var entries string
	needing := `select w.type from waiting_asks w`
	asksWaiting, threadsUnread := `(select count(*) from waiting_asks)`, `0`
	plansWaiting, waitingPlans := `0`, `'{}'::text[]`
	if asks && st.counting && !atCut {
		// The count reads open asks waiting on the reader, at a person's turn, whose snooze has
		// expired or is absent, in two steps. `mine` picks the reader's by the ask's row, its issue
		// and its project, and works out the node's state and the turn for those alone: each costs a
		// read of another table, and most open asks are not the reader's. The CTE is materialized,
		// PostgreSQL's way to fix that order.
		ctes += `,
	mine as materialized (
		select a.id, a.type, a.open, a.turn
		from ` + askrows.Seen(viewer, askrows.ID, askrows.Type, askrows.Open, askrows.Turn, askrows.RowOpen, askrows.IssueOpen, askrows.AskedOf, askrows.Person) + ` a
		where a.row_open and a.issue_open and ` + askrows.WaitsOn(login) + `
	),
	waiting_asks as materialized (
		select a.type
		from mine a` + snoozeJoin + `
		where a.open and a.turn = 'human'
		  and (` + snoozeColumn + ` is null or ` + snoozeColumn + ` <= now())
	)`
	} else if asks {
		// open_asks is every open ask the Inbox lists, with whom it waits on, whose turn it is and
		// the reader's snooze, read once for the entries and for the counts, which are the reader's
		// whole Inbox whatever the request narrows. Where the entries are the reader's own asks too
		// (waiting_on me), or there are no entries, no other person's ask is read.
		mine := ``
		if st.counting || sh.mine || sh.checkIns {
			mine = `
		  and ` + askrows.WaitsOn(login)
		}
		ctes += `,
	open_asks as materialized (
		select a.id, a.issue_key, a.artifact_id, a.type, coalesce(a.last_reply_at, a.created_at) as at,
		       a.person, a.turn, ` + snoozeColumn + ` as snoozed_until
		from ` + askrows.Seen(viewer, askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.Type, askrows.CreatedAt,
			askrows.LastReplyAt, askrows.AskedOf, askrows.Person, askrows.Turn, askrows.Open, askrows.IssueOpen) + ` a` + snoozeJoin + `
		where a.open and a.issue_open` + mine + `
	),
	waiting_asks as materialized (
		select o.type from open_asks o
		where o.person = ` + login + ` and o.turn = 'human'
		  and (o.snoozed_until is null or o.snoozed_until <= now())
	)`
		if !st.counting && sh.checkIns {
			ctes += `,
	ask_entries as (
		select 'ask'::text as kind, o.id::text as id, o.type, o.at
		from open_asks o
		where false
	)`
		} else if !st.counting {
			waitingOn := b.bind(waitingOf) + `::text`
			ctes += `,
	ask_entries as (
		select 'ask'::text as kind, o.id::text as id, o.type, o.at
		from open_asks o
		where (` + waitingOn + ` is null or o.person = ` + waitingOn + `)
		  and (` + issue() + ` = '' or o.issue_key = ` + issue() + `)
		  and (` + artifactParam() + ` is null or o.artifact_id = ` + artifactParam() + `)
	)`
		}
		entries = `select * from ask_entries`
	} else {
		ctes += `,
	unread_threads as materialized (
		select coalesce((select a.type from ` + askTypes + ` a where u.kind = 'ask' and a.id = u.thread_id), 'thread') as type
		` + bindFragment(inboxsql.MyRepliesUnread, login, `''`, `null`) + `
		  and ` + inboxsql.ThreadVisible("u.project_key", viewer) + `
	),
	` + inboxsql.SeenConversations(bindFragment(inboxsql.MyAgentInboxRoots, login, rawID(), `null`), viewer) + `,
	unread_agents as materialized (
		` + bindFragment(inboxsql.MyAgentUnreadRoots(viewer), login, rawID(), `null`) + `
		select r.root_id from roots r where ` + inboxsql.ConversationSeen("r.root_id", viewer) + `
	),
	waiting_plans as materialized (` + bindFragment(goingrun.WaitingPlansOf(viewer), login, b.bind(fixed(goingrun.KeptSeconds())),
			b.bind(func(r Request) any { return r.AtOwnSignIn }), b.bind(func(r Request) any { return r.Writer })) + `
	)`
		if !st.counting {
			threadRows := inboxsql.MyRepliesInbox
			agentRoots := inboxsql.MyAgentInboxRoots
			if sh.unread {
				threadRows, agentRoots = inboxsql.MyRepliesUnread, inboxsql.MyAgentUnreadRoots(viewer)
			}
			if sh.checkIns {
				ctes += `,
	check_in_rows as materialized (` + checkInRows(sh, login, issue, artifactParam, viewer) + `
	),
	thread_rows as materialized (
		select c.thread_id, c.kind, coalesce(c.replied_at, root.created_at) as replied_at
		from check_in_rows c join comments root on root.id = c.thread_id
	),`
			} else {
				ctes += `,
	thread_rows as materialized (
		select u.thread_id, u.kind, u.replied_at
		` + bindFragment(threadRows, login, issue(), artifactParam()) + `
		  and ` + inboxsql.ThreadVisible("u.project_key", viewer) + `
	),`
			}
			ctes += `
	thread_entries as (
		select 'thread'::text as kind, t.thread_id::text as id,
		       coalesce((select a.type from ` + askTypes + ` a where t.kind = 'ask' and a.id = t.thread_id), 'thread') as type,
		       t.replied_at as at
		from thread_rows t
	)`
			entries = `select * from thread_entries`
			if !sh.narrowed && !sh.checkIns {
				ctes += `,
	agent_rows as materialized (
		` + bindFragment(agentRoots+inboxsql.MyAgentRowsSelect(viewer), login, rawID(), `null`) + `
		where ` + inboxsql.ConversationSeen("r.root_id", viewer) + `
	),
	agent_entries as (
		select 'agent'::text as kind, a.root_id as id, 'thread'::text as type, a.replied_at as at
		from agent_rows a
	)`
				ctes += `,
	plan_entries as (
		select 'plan'::text as kind, w.run_id as id, 'plan'::text as type, w.at
		from waiting_plans w
	)`
				entries += `
		union all select * from agent_entries
		union all select * from plan_entries`
			}
		}
		needing = `select u.type from unread_threads u union all select 'thread' from unread_agents
		union all select 'plan' from waiting_plans`
		asksWaiting, threadsUnread = `0`, `((select count(*) from unread_threads) + (select count(*) from unread_agents))`
		plansWaiting, waitingPlans = `(select count(*) from waiting_plans)`, `array(select w.run_id from waiting_plans w)`
	}
	if !st.counting {
		ctes += `,
	entries as materialized (
		select e.* from (` + entries + `) e
		where (` + typesArg() + `::text[] is null or e.type = any(` + typesArg() + `::text[]))
	)`
	}
	ctes += `,
	needing as (` + needing + `
	)`
	// A statement that counts reads no entry: the total is the list's, and the CTEs the entries
	// rest on, which no select of it names, are not run.
	total := `(select count(*) from entries)::int`
	if st.counting {
		total = `0`
	}
	head := `
	select now(), pg_current_snapshot()::text, ` + total + `,
	       ` + asksWaiting + `::int, ` + threadsUnread + `::int, ` + plansWaiting + `::int, ` + waitingPlans + `,
	       coalesce((select jsonb_object_agg(n.type, n.count) from (
	           select type, count(*) as count from needing group by type) n), '{}')`
	if st.counting {
		st.text = `with recursive` + ctes + head
		st.args = b.args
		return st, nil
	}

	ctes += `,
	paged as materialized (
		select e.kind, e.id, e.type, e.at from entries e
		order by e.at desc, e.id desc
	)`
	columns := []string{viewer, `array(select row(p.kind, p.id, p.type, p.at) from paged p order by p.at desc, p.id desc)`}
	var issueKeys string
	if asks {
		askColumns, askCTEs, err := buildAskParts(ctx, &b, login, snoozeColumn, snoozeJoin, atCut)
		if err != nil {
			return template{}, err
		}
		ctes += askCTEs
		columns = append(columns, askColumns...)
		issueKeys = `
			select a.issue_key from ` + askrows.Judged(askrows.ID, askrows.IssueKey) + ` a where a.id = any(` + pageAsks + `) and a.issue_key is not null`
	} else {
		ctes += `,
	page_threads(ids) as materialized (
		select coalesce(array_agg(p.id::uuid order by p.at desc, p.id desc), '{}') from paged p where p.kind = 'thread'
	),
	page_roots(ids) as materialized (
		select coalesce(array_agg(p.id order by p.at desc, p.id desc), '{}') from paged p where p.kind = 'agent'
	),
	page_plans(ids) as materialized (
		select coalesce(array_agg(p.id order by p.at desc, p.id desc), '{}') from paged p where p.kind = 'plan'
	)`
		columns = append(columns, nulls(askPartColumns)...)
		issueKeys = `
			select u.issue_key from ` + pageRowsOf(sh, login, "u") + `u.thread_id = any(` + pageThreads + `) and u.issue_key is not null`
	}
	ctes += `,
	page_issues(keys) as materialized (
		select coalesce(array_agg(distinct k.issue_key), '{}') from (` + issueKeys + `) k
	)`
	keys := `(select keys from page_issues)::text[]`
	gateKeys := keys
	if !asks && sh.unread {
		gateKeys = `'{}'::text[]`
	}
	openRequests := inboxsql.GateOpenAsks
	if atCut {
		openRequests = inboxsql.GateOpenAsksAtCut
	}
	columns = append(columns,
		`array(select row(review.*) from (`+bindFragment(inboxsql.GateReviews, gateKeys)+`) review)`,
		`array(select row(request.*) from (`+bindFragment(openRequests, gateKeys)+`) request)`,
		`array(select row(version.*) from (`+bindFragment(inboxsql.GateVersions, gateKeys)+`) version)`,
		`array(select row(i.key, i.labels) from issues i where i.key = any(`+keys+`) and cardinality(i.labels) > 0)`,
	)
	if asks {
		columns = append(columns, nulls(threadPartColumns)...)
	} else {
		visibility := b.bind(func(r Request) any { return refs.VisibilityArg(r.Who) })
		columns = append(columns, buildThreadParts(sh, login, visibility)...)
	}
	if asks && sh.trees {
		latest := b.bind(fixed(int16(pmdoc.DisplayLatest))) + `::smallint`
		body := b.bind(fixed(int16(pmdoc.DisplayBody))) + `::smallint`
		ctes += `,
	page_texts as materialized (
		select row_number() over () as n, sha256(convert_to(t.text, 'UTF8')) as sum, t.mode from (` + pageTexts(pageAsks, latest, body) + `
		) t where t.text <> ''
	)`
		columns = append(columns, `array(select row(tree.*) from (`+bindFragment(texttrees.ReadStatement,
			b.bind(func(Request) any { return pmdoc.DisplayTreeVersionNow() }),
			`array(select t.sum from page_texts t order by t.n)`, `array(select t.mode from page_texts t order by t.n)`,
			b.bind(func(r Request) any { return r.Schema.Digest() }))+`) tree)`)
	} else {
		columns = append(columns, `null::record[]`)
	}
	st.text = `with recursive` + ctes + head
	for _, column := range columns {
		st.text += `,
	       ` + column
	}
	st.args = b.args
	return st, nil
}

// Each page set is cast, so `= any(...)` reads it as one array: a bare parenthesized subquery
// there is the subquery form of ANY, which compares an id with the whole array.
const (
	pageAsks    = `(select ids from page_asks)::uuid[]`
	pageThreads = `(select ids from page_threads)::uuid[]`
	pageReplies = `(select ids from reply_ids)::uuid[]`
	pageRoots   = `(select ids from page_roots)::text[]`
	pagePlans   = `(select ids from page_plans)::text[]`
)

const viewer = `(select arg from request_visibility)`

// askPartColumns and threadPartColumns are how many columns each half's own parts take (columns,
// read.go), which the other half answers as null.
const (
	askPartColumns    = 11
	threadPartColumns = 7
)

// nulls is n columns that read no record.
func nulls(n int) []string {
	columns := make([]string, n)
	for index := range columns {
		columns[index] = `null::record[]`
	}
	return columns
}

// buildAskParts writes the ask half's parts: the CTEs over the page's asks and the askPartColumns
// columns, in read.go's order.
func buildAskParts(ctx context.Context, b *binder, login, snoozeColumn, snoozeJoin string, atCut bool) ([]string, string, error) {
	visibility := b.bind(func(r Request) any { return refs.VisibilityArg(r.Who) })
	askBlocks, err := refs.ReplyBlocksStatement(refs.ItemAsk)
	if err != nil {
		return nil, "", err
	}
	commentBlocks, err := refs.ReplyBlocksStatement(refs.ItemComment)
	if err != nil {
		return nil, "", err
	}
	ctes := `,
	page_asks(ids) as materialized (
		select coalesce(array_agg(p.id::uuid order by p.at desc, p.id desc), '{}') from paged p where p.kind = 'ask'
	),
	ask_replies as materialized (
		select * from (` + bindFragment(inboxsql.AskReplyChains, pageAsks) + `) chain
	),
	reply_ids(ids) as materialized (
		select coalesce(array_agg(r.id::uuid), '{}') from ask_replies r
	),
	ask_named as materialized (
		select * from (` + bindFragment(askBlocks, pageReplies, visibility) + `) named
	),
	comment_named as materialized (
		select * from (` + bindFragment(commentBlocks, pageReplies, visibility) + `) named
	),
	ask_edits(ask_id, previous, edited_by, at) as materialized (
		select * from (` + bindFragment(asks.EditsStatementUnchecked(ctx), pageAsks+`::text[]`) + `) edit
	)`
	replyScopes := refs.CommentScopesForRows(`select distinct on (r.id)
		r.id::uuid as id, r.issue_key, r.artifact_id::uuid as artifact_id, r.anchor,
		r.ask_id::uuid as ask_id, r.reply_to::uuid as reply_to, r.replies_to_block
		from ask_replies r`, `array(select distinct r.ask_id::uuid from ask_replies r where r.ask_id is not null)`, visibility)
	var replySides string
	if cut, ok := asof.CutFrom(ctx); ok {
		replySides = bindFragment(inboxsql.CommentSideTablesAtCut, pageReplies, cut.Literal())
	} else {
		replySides = bindFragment(inboxsql.CommentSideTables, pageReplies)
	}
	columns := []string{
		// The asks as listInbox reads them, each with the priority its issue resolves to, climbed
		// once for the page from the issues of its asks (refs.IssuePriorityTerms), its identity
		// event and its priority rank.
		`array(select row(listed.*) from (
			with recursive subjects as (
				select distinct i.key from ` + askrows.Judged(askrows.ID, askrows.IssueKey) + ` a join issues i on i.key = a.issue_key
				where a.id = any(` + pageAsks + `)
			), ` + refs.IssuePriorityTerms + `
			select ` + askrows.WholeOf("a") + `,
			       ` + refs.IssuePriorityColumns + `, ` + snoozeColumn + `,
			       ` + events.AskOpenedEventIDSQL(ctx) + `, ` + rankColumns(atCut) + `,
			       ` + refs.ScopeColumn("ask", "a.id", visibility) + `
			from ` + askrows.Judged(askrows.Whole...) + ` a
			` + refs.IssuePriorityJoinOn("a.issue_key") + snoozeJoin + rankJoin(atCut, `a.issue_key`) + `
			where a.id = any(` + pageAsks + `)
			order by array_position(` + pageAsks + `, a.id)
		) listed)`,
		`array(select row(r.*, scopes.body_scope, scopes.block_scope)
			from ask_replies r left join ` + replyScopes + ` scopes on scopes.id = r.id::uuid
			order by r.thread_id::uuid, r.created_at, r.id::uuid)`,
		`array(select row(side.*) from (` + replySides + `) side)`,
		`array(select row(b.*) from ask_named b)`,
		`array(select row(b.*) from comment_named b)`,
		`array(select row(e.*) from ask_edits e)`,
		`array(select row(f.*) from (` + askrows.FollowersOfUnchecked(pageAsks) + `) f)`,
		`array(select row(reach.*) from (` + bindFragment(askrows.ReachesUnchecked, pageAsks) + `) reach)`,
	}
	if atCut {
		return append(columns, nulls(3)...), ctes, nil
	}
	count, kinds, excluded := refs.AskBacklinkCountRead()
	return append(columns,
		`array(select row(parts.*) from (`+bindFragment(refs.AskPartRowsStatement, pageAsks)+`) parts)`,
		`array(select row(rewritten.*) from (`+bindFragment(askrows.RewordingsUnchecked, pageAsks, b.bind(func(r Request) any { return intervalOf(r.RewriteBound) }))+`) rewritten)`,
		`array(select row(counted.*) from (`+bindFragment(count, pageAsks+`::text[]`, b.bind(fixed(kinds)), visibility, b.bind(fixed(excluded)))+`) counted)`,
	), ctes, nil
}

// buildThreadParts writes the thread half's threadPartColumns columns, in read.go's order: the
// page's thread rows as readMyReplies reads them, the answers of the asks whose newest write by
// somebody else is that answer, each row's priority rank, the agent rows with their sessions'
// names and the waiting plans' rows, which an owner's narrowing or a check-in list leaves out,
// and the page's check-ins.
func buildThreadParts(sh shape, login, visibility string) []string {
	answered := `array(select u.thread_id from user_threads u
				where u.login = ` + login + ` and u.thread_id = any(` + pageThreads + `)
				  and u.kind = 'ask' and u.last_reply_id = u.thread_id)`
	agents, titles, plans := `null::record[]`, `null::record[]`, `null::record[]`
	if !sh.narrowed && !sh.checkIns {
		plans = `array(select row(w.*) from waiting_plans w
				where w.run_id = any(` + pagePlans + `)
				order by array_position(` + pagePlans + `, w.run_id))`
		agents = `array(select row(a.*) from agent_rows a
				where a.root_id = any(` + pageRoots + `)
				order by array_position(` + pageRoots + `, a.root_id))`
		titles = `array(select row(titled.*) from (` + bindFragment(delivery.ResolveSessionTitlesQuery,
			`array(select distinct a.session_id from agent_rows a where a.root_id = any(`+pageRoots+`))`) + `) titled)`
	}
	return []string{
		`array(select row(listed.*) from (
				with recursive page as (
					select kept.thread_id, case kept.kind when 'message' then 'comment' else kept.kind end as kind,
					       kept.replied_at, kept.dismissed_at, kept.last_reply_id,
					       kept.issue_key, kept.artifact_id, kept.read_through, kept.project_key, kept.unread, kept.version
					from ` + pageRowsOf(sh, login, "kept") + `kept.thread_id = any(` + pageThreads + `)
				),` + bindFragment(inboxsql.MyRepliesPageRestFor("$2"), login, visibility) + `
				order by array_position(` + pageThreads + `, p.thread_id)
			) listed)`,
		`array(select row(answer.*) from (` + bindFragment(inboxsql.MyReplyAnswers, answered) + `) answer)`,
		`array(select row(u.thread_id::text, rank.id, rank.title, rank.rank) from ` + pageRowsJoined(sh, login, "u", rankJoin(false, `u.issue_key`)) +
			`u.thread_id = any(` + pageThreads + `))`,
		agents,
		titles,
		plans,
		`array(select row(checked.*) from (` + bindFragment(inboxsql.PageCheckIns, pageThreads) + `) checked)`,
	}
}

func checkInRows(sh shape, login string, issue, artifact func() string, viewer string) string {
	rows := bindFragment(inboxsql.MyCheckInRows, login, issue(), artifact()) + `
	  and ` + inboxsql.ThreadVisible("u.project_key", viewer)
	if sh.unread {
		rows += `
	  and u.unread`
	}
	return rows
}

func pageRowsOf(sh shape, login, alias string) string {
	return pageRowsJoined(sh, login, alias, ``)
}

func pageRowsJoined(sh shape, login, alias, joins string) string {
	if sh.checkIns {
		return `check_in_rows ` + alias + joins + `
				where `
	}
	return `user_threads ` + alias + joins + `
				where ` + alias + `.login = ` + login + ` and `
}

// rankColumns and rankJoin read an issue's priority rank (rankOf). At a cut they read none: the
// membership keeps no history, so the answer leaves the rank out.
func rankColumns(atCut bool) string {
	if atCut {
		return `null::text, null::text, null::text`
	}
	return `rank.id, rank.title, rank.rank`
}

func rankJoin(atCut bool, issue string) string {
	if atCut {
		return ``
	}
	return `
			` + rankOf(issue)
}

// pageTexts is every text the page's asks may register with the request's reader, each in the
// mode it registers it in (latest and body name the one-element mode arrays): an ask's own texts,
// the excerpt of an ask's part a reply names and its rewordings in the latest mode, and a reply's
// body and the excerpt of a comment's block it names in the body mode (texttrees.ModeOfKind). A text
// it leaves out is read for display instead, so it errs on the side of naming more.
func pageTexts(askIDs, latest, body string) string {
	optionTexts := func(options string) string {
		return `cross join lateral jsonb_array_elements(case when jsonb_typeof(` + options + `) = 'array' then ` + options + ` else '[]'::jsonb end) choice
			cross join (values ('label'), ('description')) field(name)`
	}
	texts := askrows.Judged(askrows.ID, askrows.Question, askrows.Options, askrows.RowAnswer, askrows.RowResolution)
	return `
			select a.question as text, ` + latest + ` as mode from ` + texts + ` a where a.id = any(` + askIDs + `)
			union all
			select choice.value->>field.name, ` + latest + ` from ` + texts + ` a ` + optionTexts(`a.options`) + `
			where a.id = any(` + askIDs + `)
			union all
			select a.row_answer->>'text', ` + latest + ` from ` + texts + ` a where a.id = any(` + askIDs + `)
			union all
			select a.row_resolution->>'reason', ` + latest + ` from ` + texts + ` a where a.id = any(` + askIDs + `)
			union all
			select b.excerpt, ` + latest + ` from ask_named b
			union all
			select e.previous->>'question', ` + latest + ` from ask_edits e
			union all
			select choice.value->>field.name, ` + latest + ` from ask_edits e ` + optionTexts(`e.previous->'options'`) + `
			union all
			select r.body, ` + body + ` from ask_replies r
			union all
			select b.excerpt, ` + body + ` from comment_named b`
}

// intervalOf is d as an interval PostgreSQL reads.
func intervalOf(d time.Duration) string {
	return strconv.FormatInt(d.Microseconds(), 10) + " microseconds"
}
