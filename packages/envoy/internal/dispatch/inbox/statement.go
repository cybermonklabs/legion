package inbox

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// statement is the one statement of a read and its arguments.
type statement struct {
	text string
	args []any
	// counting is a statement that builds no entry (Request.Limit 0); atCut one that reads at the
	// cut its context carries, which reads no thread and no agent conversation.
	counting, atCut bool
}

// binder binds each new argument at the next placeholder.
type binder struct {
	args []any
}

func (b *binder) bind(value any) string {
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

// askType is the type an ask is, by the rule its thread row is typed with (inboxsql.AskThreadTypeOf).
var askType = inboxsql.AskThreadTypeOf("a")

// rankOf is the highest-ranked priority, live now, that the issue issue names advances, its own or
// inherited (priority_members), as a lateral of three columns: its id, its title and its rank.
func rankOf(issue string) string {
	return `left join lateral (
			select pn.id, pn.attributes->>'` + prioritystore.AttributeTitle + `' as title,
			       pn.attributes->>'` + prioritystore.AttributeRank + `' as rank
			from priority_members pm
			join priority_nodes pn on pn.kind = '` + prioritystore.KindPriority + `' and pn.id = pm.priority_id
			     and pn.state = '` + prioritystore.StateLive + `'
			where pm.issue_key = ` + issue + `
			order by pn.attributes->>'` + prioritystore.AttributeRank + `' collate "C", pn.id
			limit 1
		) rank on true`
}

// lazy binds value at the next placeholder the first time its answer is called, so a statement
// that names it nowhere binds no argument, which PostgreSQL could not type.
func (b *binder) lazy(value any) func() string {
	var bound string
	return func() string {
		if bound == "" {
			bound = b.bind(value)
		}
		return bound
	}
}

// build writes r's one statement.
//
// Its first three arguments are what the agent and thread fragments name as $1 to $3
// (unreadDirectRepliesArgs): the reader's canonical login, the raw id of the actor and the
// session an agent read narrows to, none here. Every fragment is bound to the statement's own
// placeholders (bindFragment).
//
// The entries are read first, without what they draw: each open ask the Inbox lists that the
// request keeps, each of the reader's thread rows in the request's state and each of their agent
// conversations in it, with the moment it is ordered by. The page is cut from them, newest first,
// and what the page's rows draw is read for them alone, each part by the statement the older read
// sends for it, over the ids of the page's rows of its kind. A statement that counts reads no part.
func build(ctx context.Context, r Request) (statement, error) {
	var b binder
	login := b.bind(r.Reader)
	rawID := b.lazy(r.Who.ID)
	_, atCut := asof.CutFrom(ctx)
	st := statement{counting: r.Limit != nil && *r.Limit == 0, atCut: atCut}

	var waiting any
	switch r.WaitingOn {
	case "", WaitingOnMe:
		waiting = r.Reader
	case WaitingOnAnyone:
	default:
		waiting = r.WaitingOn
	}
	waitingOn := b.bind(waiting) + `::text`
	var projects, types any
	if len(r.Projects) > 0 {
		projects = r.Projects
	}
	if len(r.Types) > 0 {
		types = r.Types
	}
	projectsParam := b.bind(projects) + `::text[]`
	typesParam := b.bind(types) + `::text[]`
	issue := b.bind(r.Issue) + `::text`
	var artifact any
	if r.Artifact != "" {
		artifact = r.Artifact
	}
	artifactParam := b.bind(artifact) + `::uuid`

	snoozeColumn, snoozeJoin := `null::timestamptz`, ``
	if !atCut {
		snoozeColumn, snoozeJoin = `sn.snoozed_until`, `
		left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = `+login
	}
	listed := bindFragment(inboxsql.InboxListedAsks, `''`)
	// open_asks is every open ask the Inbox lists, with whom it waits on, whose turn it is and
	// the reader's snooze, read once for the entries and for the counts, which are the reader's
	// whole Inbox whatever the request narrows.
	ctes := `
	open_asks as materialized (
		select a.id, a.issue_key, a.artifact_id, coalesce(i.project_key, ar.project_key) as project,
		       ` + askType + ` as type, coalesce(lr.created_at, a.created_at) as at,
		       ` + inboxsql.AskedOfPersonExpression + ` as person, ` + inboxsql.WaitingOnExpression + ` as turn,
		       ` + snoozeColumn + ` as snoozed_until
		from asks a` + inboxsql.AskedOfPersonJoins + inboxsql.LastReplyJoin + snoozeJoin + `
		where ` + listed + `
	),
	ask_entries as (
		select 'ask'::text as kind, o.id::text as id, o.type, o.at
		from open_asks o
		where (` + waitingOn + ` is null or o.person = ` + waitingOn + `)
		  and (` + projectsParam + ` is null or o.project = any(` + projectsParam + `))
		  and (` + issue + ` = '' or o.issue_key = ` + issue + `)
		  and (` + artifactParam + ` is null or o.artifact_id = ` + artifactParam + `)
	)`
	entries := `select * from ask_entries`
	threadsUnread := `0`
	agentsUnread := `0`
	threadsByType := `select null::text as type where false`
	if !atCut {
		threadRows := inboxsql.MyRepliesInbox
		agentRoots := inboxsql.MyAgentInboxRoots
		if r.State == StateUnread {
			threadRows, agentRoots = inboxsql.MyRepliesUnread, inboxsql.MyAgentUnreadRoots
		}
		owned := r.Issue != "" || r.Artifact != ""
		ctes += `,
	thread_rows as materialized (
		select u.thread_id, u.kind, u.replied_at, u.issue_key, u.project_key
		` + bindFragment(threadRows, login, issue, artifactParam) + `
	),
	thread_entries as (
		select 'thread'::text as kind, t.thread_id::text as id,
		       coalesce((select ` + askType + ` from asks a where t.kind = 'ask' and a.id = t.thread_id), 'thread') as type,
		       t.replied_at as at
		from thread_rows t
		where (` + projectsParam + ` is null or t.project_key = any(` + projectsParam + `))
	),
	unread_threads as materialized (
		select coalesce((select ` + askType + ` from asks a where u.kind = 'ask' and a.id = u.thread_id), 'thread') as type
		` + bindFragment(inboxsql.MyRepliesUnread, login, `''`, `null`) + `
	),
	unread_agents as materialized (
		` + bindFragment(inboxsql.MyAgentUnreadRoots, login, rawID(), `null`) + `
		select r.root_id from roots r
	)`
		entries += `
		union all select * from thread_entries`
		if !owned {
			ctes += `,
	agent_rows as materialized (
		` + bindFragment(agentRoots+inboxsql.MyAgentRowsSelect, login, rawID(), `null`) + `
	),
	agent_entries as (
		select 'agent'::text as kind, a.root_id as id, 'thread'::text as type, a.replied_at as at
		from agent_rows a
		where ` + projectsParam + ` is null
	)`
			entries += `
		union all select * from agent_entries`
		}
		threadsUnread = `(select count(*) from unread_threads)`
		agentsUnread = `(select count(*) from unread_agents)`
		threadsByType = `select u.type from unread_threads u union all select 'thread' from unread_agents`
	}
	ctes += `,
	entries as materialized (
		select e.* from (` + entries + `) e
		where (` + typesParam + ` is null or e.type = any(` + typesParam + `))
	),
	waiting_asks as materialized (
		select o.type from open_asks o
		where o.person = ` + login + ` and o.turn = 'human'
		  and (o.snoozed_until is null or o.snoozed_until <= now())
	),
	needing as (
		select w.type from waiting_asks w union all ` + threadsByType + `
	)`
	head := `
	select now(), (select count(*) from entries)::int,
	       (select count(*) from waiting_asks)::int, (` + threadsUnread + ` + ` + agentsUnread + `)::int,
	       coalesce((select jsonb_object_agg(n.type, n.count) from (
	           select type, count(*) as count from needing group by type) n), '{}')`
	if st.counting {
		st.text = `with recursive` + ctes + head
		st.args = b.args
		return st, nil
	}

	var limit any
	if r.Limit != nil {
		limit = *r.Limit
	}
	ctes += `,
	paged as materialized (
		select e.kind, e.id, e.type, e.at from entries e
		order by e.at desc, e.id desc
		offset ` + b.bind(r.Offset) + `::bigint limit ` + b.bind(limit) + `::bigint
	),
	page_asks(ids) as materialized (
		select coalesce(array_agg(p.id::uuid order by p.at desc, p.id desc), '{}') from paged p where p.kind = 'ask'
	),
	page_threads(ids) as materialized (
		select coalesce(array_agg(p.id::uuid order by p.at desc, p.id desc), '{}') from paged p where p.kind = 'thread'
	),
	page_roots(ids) as materialized (
		select coalesce(array_agg(p.id order by p.at desc, p.id desc), '{}') from paged p where p.kind = 'agent'
	)`
	// Each page set is cast, so `= any(...)` reads it as one array: a bare parenthesized subquery
	// there is the subquery form of ANY, which compares an id with the whole array.
	askIDs := `(select ids from page_asks)::uuid[]`
	threadIDs := `(select ids from page_threads)::uuid[]`
	replyIDs := `(select ids from reply_ids)::uuid[]`
	rootIDs := `(select ids from page_roots)::text[]`
	visibility := b.bind(refs.VisibilityArg(r.Who))

	askBlocks, err := refs.ReplyBlocksStatement(refs.ItemAsk)
	if err != nil {
		return statement{}, err
	}
	commentBlocks, err := refs.ReplyBlocksStatement(refs.ItemComment)
	if err != nil {
		return statement{}, err
	}
	ctes += `,
	ask_replies as materialized (
		select * from (` + bindFragment(inboxsql.AskReplyChains, askIDs) + `) chain
	),
	reply_ids(ids) as materialized (
		select coalesce(array_agg(r.id::uuid), '{}') from ask_replies r
	),
	ask_named as materialized (
		select * from (` + bindFragment(askBlocks, replyIDs, visibility) + `) named
	),
	comment_named as materialized (
		select * from (` + bindFragment(commentBlocks, replyIDs, visibility) + `) named
	),
	ask_edits(ask_id, previous, edited_by, at) as materialized (
		select * from (` + bindFragment(inboxsql.AskEdits(ctx), askIDs+`::text[]`) + `) edit
	)`

	gateKeys := `
			select a.issue_key from asks a where a.id = any(` + askIDs + `) and a.issue_key is not null`
	if !atCut && r.State != StateUnread {
		gateKeys += `
			union all
			select u.issue_key from user_threads u
			where u.login = ` + login + ` and u.thread_id = any(` + threadIDs + `) and u.issue_key is not null`
	}
	ctes += `,
	gate_keys(keys) as materialized (
		select coalesce(array_agg(distinct k.issue_key), '{}') from (` + gateKeys + `) k
	)`
	keys := `(select keys from gate_keys)`
	openRequests := inboxsql.GateOpenAsks
	if atCut {
		openRequests = inboxsql.GateOpenAsksAtCut
	}

	columns := []string{
		`array(select row(p.kind, p.id, p.type, p.at) from paged p order by p.at desc, p.id desc)`,
		// The asks as listInbox reads them, each with the priority its issue resolves to, climbed
		// once for the page from the issues of its asks (refs.IssuePriorityTerms), its identity
		// event and its priority rank.
		`array(select row(listed.*) from (
			with recursive subjects as (
				select distinct i.key from asks a join issues i on i.key = a.issue_key
				where a.id = any(` + askIDs + `)
			), ` + refs.IssuePriorityTerms + `
			select ` + inboxsql.AskReadColumns + `,
			       i.key, i.title, i.assignee, i.priority, ` + refs.IssuePriorityColumns + `,
			       ar.project_key, ar.slug, ar.name, ` + snoozeColumn + `,
			       ` + events.AskOpenedEventIDSQL(ctx) + `, ` + rankColumns(atCut) + `
			` + inboxsql.AskReadFrom + `
			` + refs.IssuePriorityJoin + snoozeJoin + rankJoin(atCut, `a.issue_key`) + `
			where a.id = any(` + askIDs + `)
			order by array_position(` + askIDs + `, a.id)
		) listed)`,
		`array(select row(r.*) from ask_replies r)`,
		`array(select row(side.*) from (` + bindFragment(inboxsql.CommentSideTables, replyIDs) + `) side)`,
		`array(select row(b.*) from ask_named b)`,
		`array(select row(b.*) from comment_named b)`,
		`array(select row(e.*) from ask_edits e)`,
		`array(select row(f.*) from (` + bindFragment(inboxsql.AskFollowers, askIDs) + `) f)`,
		`array(select row(reach.*) from (` + bindFragment(inboxsql.AskReaches, askIDs) + `) reach)`,
	}
	if atCut {
		columns = append(columns, `null::record[]`, `null::record[]`, `null::record[]`)
	} else {
		count, kinds, excluded, err := refs.BacklinkCountRead(graphstore.KindAsk, refs.AskBacklinkExclusions)
		if err != nil {
			return statement{}, err
		}
		countArgs := []string{askIDs + `::text[]`, b.bind(kinds), visibility}
		if excluded != nil {
			countArgs = append(countArgs, b.bind(excluded))
		}
		columns = append(columns,
			`array(select row(parts.*) from (`+bindFragment(refs.AskPartRowsStatement, askIDs)+`) parts)`,
			`array(select row(rewritten.*) from (`+bindFragment(inboxsql.AskRewrites, askIDs, b.bind(intervalOf(r.RewriteBound)))+`) rewritten)`,
			`array(select row(counted.*) from (`+bindFragment(count, countArgs...)+`) counted)`,
		)
	}
	columns = append(columns,
		`array(select row(review.*) from (`+bindFragment(inboxsql.GateReviews, keys)+`) review)`,
		`array(select row(request.*) from (`+bindFragment(openRequests, keys)+`) request)`,
		`array(select row(version.*) from (`+bindFragment(inboxsql.GateVersions, keys)+`) version)`,
	)
	if atCut {
		columns = append(columns, `null::record[]`, `null::record[]`, `null::record[]`, `null::record[]`, `null::record[]`)
	} else {
		answered := `array(select u.thread_id from user_threads u
				where u.login = ` + login + ` and u.thread_id = any(` + threadIDs + `)
				  and u.kind = 'ask' and u.last_reply_id = u.thread_id)`
		agents := `null::record[]`
		titles := `null::record[]`
		if r.Issue == "" && r.Artifact == "" {
			agents = `array(select row(a.*) from agent_rows a
				where a.root_id = any(` + rootIDs + `)
				order by array_position(` + rootIDs + `, a.root_id))`
			titles = `array(select row(titled.*) from (` + bindFragment(delivery.ResolveSessionTitlesQuery,
				`array(select distinct a.session_id from agent_rows a where a.root_id = any(`+rootIDs+`))`) + `) titled)`
		}
		columns = append(columns,
			`array(select row(listed.*) from (
				with recursive page as (
					select kept.thread_id, kept.kind, kept.replied_at, kept.dismissed_at, kept.last_reply_id,
					       kept.issue_key, kept.artifact_id, kept.read_through, kept.project_key, kept.unread, kept.version
					from user_threads kept
					where kept.login = `+login+` and kept.thread_id = any(`+threadIDs+`)
				),`+bindFragment(inboxsql.MyRepliesPageRest, login)+`
				order by array_position(`+threadIDs+`, p.thread_id)
			) listed)`,
			`array(select row(answer.*) from (`+bindFragment(inboxsql.MyReplyAnswers, answered)+`) answer)`,
			`array(select row(u.thread_id::text, rank.id, rank.title, rank.rank) from user_threads u `+rankJoin(false, `u.issue_key`)+`
				where u.login = `+login+` and u.thread_id = any(`+threadIDs+`))`,
			agents,
			titles,
		)
	}
	if r.Trees {
		latest := b.bind(int16(pmdoc.DisplayLatest)) + `::smallint`
		body := b.bind(int16(pmdoc.DisplayBody)) + `::smallint`
		ctes += `,
	page_texts as materialized (
		select row_number() over () as n, sha256(convert_to(t.text, 'UTF8')) as sum, t.mode from (` + pageTexts(askIDs, latest, body) + `
		) t where t.text <> ''
	)`
		columns = append(columns, `array(select row(tree.*) from (`+bindFragment(texttrees.ReadStatement,
			b.bind(pmdoc.DisplayTreeVersionNow()),
			`array(select t.sum from page_texts t order by t.n)`, `array(select t.mode from page_texts t order by t.n)`)+`) tree)`)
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
	return `
			select a.question as text, ` + latest + ` as mode from asks a where a.id = any(` + askIDs + `)
			union all
			select choice.value->>field.name, ` + latest + ` from asks a ` + optionTexts(`a.options`) + `
			where a.id = any(` + askIDs + `)
			union all
			select a.answer->>'text', ` + latest + ` from asks a where a.id = any(` + askIDs + `)
			union all
			select a.resolution->>'reason', ` + latest + ` from asks a where a.id = any(` + askIDs + `)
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
