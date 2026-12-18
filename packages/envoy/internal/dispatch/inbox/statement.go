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

// statement is one statement of a read and its arguments.
type statement struct {
	text string
	args []any
	// counting is a statement that builds no entry (Request.CountsOnly); atCut one that reads at the
	// cut its context carries, which reads no thread and no agent conversation.
	counting, atCut bool
}

// half names which of the read's two statements a build writes (Read runs them side by side over
// one snapshot): the asks that wait, with their counts and every record their items draw, or the
// reader's threads and agent conversations, with theirs. A read at a cut writes the ask half alone.
type half int

const (
	askHalf half = iota
	threadHalf
)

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

// build writes the half of r's read that which names.
//
// Its first three arguments are what the agent and thread fragments name as $1 to $3
// (unreadDirectRepliesArgs): the reader's canonical login, the raw id of the actor and the
// session an agent read narrows to, none here. Every fragment is bound to the statement's own
// placeholders (bindFragment).
//
// The half's entries are read first, without what they draw: each open ask the Inbox lists that
// the request keeps, or each of the reader's thread rows in the request's state and each of their
// agent conversations in it, with the moment it is ordered by. What the entries draw is read for
// them alone, each part by the statement the older read sends for it, over the ids of the half's
// rows of its kind. A statement that counts reads no entry and no part. Both halves answer the
// same columns, in the same order (columns, read.go), a column the other half reads as null.
func build(ctx context.Context, r Request, which half) (statement, error) {
	var b binder
	login := b.bind(r.Reader)
	rawID := b.lazy(r.Who.ID)
	_, atCut := asof.CutFrom(ctx)
	st := statement{counting: r.CountsOnly, atCut: atCut}
	asks := which == askHalf
	if atCut && !asks {
		return statement{}, fmt.Errorf("build the inbox's thread half at a cut, which reads no thread")
	}

	var waiting any
	switch r.WaitingOn {
	case "", WaitingOnMe:
		waiting = r.Reader
	case WaitingOnAnyone:
	default:
		waiting = r.WaitingOn
	}
	var types any
	if len(r.Types) > 0 {
		types = r.Types
	}
	// The narrowing binds lazily: a statement that counts names none of it.
	typesArg, issueArg := b.lazy(types), b.lazy(r.Issue)
	var artifact any
	if r.Artifact != "" {
		artifact = r.Artifact
	}
	artifactArg := b.lazy(artifact)
	issue := func() string { return issueArg() + `::text` }
	artifactParam := func() string { return artifactArg() + `::uuid` }

	snoozeColumn, snoozeJoin := `null::timestamptz`, ``
	if !atCut {
		snoozeColumn, snoozeJoin = `sn.snoozed_until`, `
		left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = `+login
	}
	var ctes, entries, needing, asksWaiting, threadsUnread string
	if asks {
		listed := bindFragment(inboxsql.InboxListedAsks, `''`)
		// open_asks is every open ask the Inbox lists, with whom it waits on, whose turn it is and
		// the reader's snooze, read once for the entries and for the counts, which are the reader's
		// whole Inbox whatever the request narrows. Where the entries are the reader's own asks too
		// (waiting_on me), or there are no entries, no other person's ask is read; and a statement
		// that counts reads no ask's newest reply, which only an entry's moment takes.
		at, lastReply, mine := `coalesce(lr.created_at, a.created_at)`, inboxsql.LastReplyJoin, ``
		if st.counting {
			at, lastReply = `null::timestamptz`, ``
		}
		if st.counting || waiting == r.Reader {
			mine = `
		  and ` + inboxsql.AskedOfPersonExpression + ` = ` + login
		}
		ctes = `
	open_asks as materialized (
		select a.id, a.issue_key, a.artifact_id,
		       ` + askType + ` as type, ` + at + ` as at,
		       ` + inboxsql.AskedOfPersonExpression + ` as person, ` + inboxsql.WaitingOnExpression + ` as turn,
		       ` + snoozeColumn + ` as snoozed_until
		from asks a` + inboxsql.AskedOfPersonJoins + lastReply + snoozeJoin + `
		where ` + listed + mine + `
	),
	waiting_asks as materialized (
		select o.type from open_asks o
		where o.person = ` + login + ` and o.turn = 'human'
		  and (o.snoozed_until is null or o.snoozed_until <= now())
	)`
		if !st.counting {
			waitingOn := b.bind(waiting) + `::text`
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
		needing = `select w.type from waiting_asks w`
		asksWaiting, threadsUnread = `(select count(*) from waiting_asks)`, `0`
	} else {
		ctes = `
	unread_threads as materialized (
		select coalesce((select ` + askType + ` from asks a where u.kind = 'ask' and a.id = u.thread_id), 'thread') as type
		` + bindFragment(inboxsql.MyRepliesUnread, login, `''`, `null`) + `
	),
	unread_agents as materialized (
		` + bindFragment(inboxsql.MyAgentUnreadRoots, login, rawID(), `null`) + `
		select r.root_id from roots r
	)`
		if !st.counting {
			threadRows := inboxsql.MyRepliesInbox
			agentRoots := inboxsql.MyAgentInboxRoots
			if r.State == StateUnread {
				threadRows, agentRoots = inboxsql.MyRepliesUnread, inboxsql.MyAgentUnreadRoots
			}
			ctes += `,
	thread_rows as materialized (
		select u.thread_id, u.kind, u.replied_at
		` + bindFragment(threadRows, login, issue(), artifactParam()) + `
	),
	thread_entries as (
		select 'thread'::text as kind, t.thread_id::text as id,
		       coalesce((select ` + askType + ` from asks a where t.kind = 'ask' and a.id = t.thread_id), 'thread') as type,
		       t.replied_at as at
		from thread_rows t
	)`
			entries = `select * from thread_entries`
			if r.Issue == "" && r.Artifact == "" {
				ctes += `,
	agent_rows as materialized (
		` + bindFragment(agentRoots+inboxsql.MyAgentRowsSelect, login, rawID(), `null`) + `
	),
	agent_entries as (
		select 'agent'::text as kind, a.root_id as id, 'thread'::text as type, a.replied_at as at
		from agent_rows a
	)`
				entries += `
		union all select * from agent_entries`
			}
		}
		needing = `select u.type from unread_threads u union all select 'thread' from unread_agents`
		asksWaiting, threadsUnread = `0`, `((select count(*) from unread_threads) + (select count(*) from unread_agents))`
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
	       ` + asksWaiting + `::int, ` + threadsUnread + `::int,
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
	columns := []string{`array(select row(p.kind, p.id, p.type, p.at) from paged p order by p.at desc, p.id desc)`}
	var gateKeys string
	if asks {
		askColumns, askCTEs, err := buildAskParts(ctx, r, &b, login, snoozeColumn, snoozeJoin, atCut)
		if err != nil {
			return statement{}, err
		}
		ctes += askCTEs
		columns = append(columns, askColumns...)
		gateKeys = `
			select a.issue_key from asks a where a.id = any(` + pageAsks + `) and a.issue_key is not null`
	} else {
		ctes += `,
	page_threads(ids) as materialized (
		select coalesce(array_agg(p.id::uuid order by p.at desc, p.id desc), '{}') from paged p where p.kind = 'thread'
	),
	page_roots(ids) as materialized (
		select coalesce(array_agg(p.id order by p.at desc, p.id desc), '{}') from paged p where p.kind = 'agent'
	)`
		columns = append(columns, nulls(askPartColumns)...)
		gateKeys = `
			select null::text as issue_key where false`
		if r.State != StateUnread {
			gateKeys = `
			select u.issue_key from user_threads u
			where u.login = ` + login + ` and u.thread_id = any(` + pageThreads + `) and u.issue_key is not null`
		}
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
	columns = append(columns,
		`array(select row(review.*) from (`+bindFragment(inboxsql.GateReviews, keys)+`) review)`,
		`array(select row(request.*) from (`+bindFragment(openRequests, keys)+`) request)`,
		`array(select row(version.*) from (`+bindFragment(inboxsql.GateVersions, keys)+`) version)`,
	)
	if asks {
		columns = append(columns, nulls(threadPartColumns)...)
	} else {
		columns = append(columns, buildThreadParts(r, login)...)
	}
	if asks && r.Trees {
		latest := b.bind(int16(pmdoc.DisplayLatest)) + `::smallint`
		body := b.bind(int16(pmdoc.DisplayBody)) + `::smallint`
		ctes += `,
	page_texts as materialized (
		select row_number() over () as n, sha256(convert_to(t.text, 'UTF8')) as sum, t.mode from (` + pageTexts(pageAsks, latest, body) + `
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

// Each page set is cast, so `= any(...)` reads it as one array: a bare parenthesized subquery
// there is the subquery form of ANY, which compares an id with the whole array.
const (
	pageAsks    = `(select ids from page_asks)::uuid[]`
	pageThreads = `(select ids from page_threads)::uuid[]`
	pageReplies = `(select ids from reply_ids)::uuid[]`
	pageRoots   = `(select ids from page_roots)::text[]`
)

// askPartColumns and threadPartColumns are how many columns each half's own parts take (columns,
// read.go), which the other half answers as null.
const (
	askPartColumns    = 11
	threadPartColumns = 5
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
func buildAskParts(ctx context.Context, r Request, b *binder, login, snoozeColumn, snoozeJoin string, atCut bool) ([]string, string, error) {
	visibility := b.bind(refs.VisibilityArg(r.Who))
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
		select * from (` + bindFragment(inboxsql.AskEdits(ctx), pageAsks+`::text[]`) + `) edit
	)`
	columns := []string{
		// The asks as listInbox reads them, each with the priority its issue resolves to, climbed
		// once for the page from the issues of its asks (refs.IssuePriorityTerms), its identity
		// event and its priority rank.
		`array(select row(listed.*) from (
			with recursive subjects as (
				select distinct i.key from asks a join issues i on i.key = a.issue_key
				where a.id = any(` + pageAsks + `)
			), ` + refs.IssuePriorityTerms + `
			select ` + inboxsql.AskReadColumns + `,
			       i.key, i.title, i.assignee, i.priority, ` + refs.IssuePriorityColumns + `,
			       ar.project_key, ar.slug, ar.name, ` + snoozeColumn + `,
			       ` + events.AskOpenedEventIDSQL(ctx) + `, ` + rankColumns(atCut) + `
			` + inboxsql.AskReadFrom + `
			` + refs.IssuePriorityJoin + snoozeJoin + rankJoin(atCut, `a.issue_key`) + `
			where a.id = any(` + pageAsks + `)
			order by array_position(` + pageAsks + `, a.id)
		) listed)`,
		`array(select row(r.*) from ask_replies r)`,
		`array(select row(side.*) from (` + bindFragment(inboxsql.CommentSideTables, pageReplies) + `) side)`,
		`array(select row(b.*) from ask_named b)`,
		`array(select row(b.*) from comment_named b)`,
		`array(select row(e.*) from ask_edits e)`,
		`array(select row(f.*) from (` + bindFragment(inboxsql.AskFollowers, pageAsks) + `) f)`,
		`array(select row(reach.*) from (` + bindFragment(inboxsql.AskReaches, pageAsks) + `) reach)`,
	}
	if atCut {
		return append(columns, nulls(3)...), ctes, nil
	}
	count, kinds, excluded, err := refs.BacklinkCountRead(graphstore.KindAsk, refs.AskBacklinkExclusions)
	if err != nil {
		return nil, "", err
	}
	countArgs := []string{pageAsks + `::text[]`, b.bind(kinds), visibility}
	if excluded != nil {
		countArgs = append(countArgs, b.bind(excluded))
	}
	return append(columns,
		`array(select row(parts.*) from (`+bindFragment(refs.AskPartRowsStatement, pageAsks)+`) parts)`,
		`array(select row(rewritten.*) from (`+bindFragment(inboxsql.AskRewrites, pageAsks, b.bind(intervalOf(r.RewriteBound)))+`) rewritten)`,
		`array(select row(counted.*) from (`+bindFragment(count, countArgs...)+`) counted)`,
	), ctes, nil
}

// buildThreadParts writes the thread half's threadPartColumns columns, in read.go's order: the
// page's thread rows as readMyReplies reads them, the answers of the asks whose newest write by
// somebody else is that answer, each row's priority rank, and the agent rows with their sessions'
// names, which an owner's narrowing leaves out.
func buildThreadParts(r Request, login string) []string {
	answered := `array(select u.thread_id from user_threads u
				where u.login = ` + login + ` and u.thread_id = any(` + pageThreads + `)
				  and u.kind = 'ask' and u.last_reply_id = u.thread_id)`
	agents, titles := `null::record[]`, `null::record[]`
	if r.Issue == "" && r.Artifact == "" {
		agents = `array(select row(a.*) from agent_rows a
				where a.root_id = any(` + pageRoots + `)
				order by array_position(` + pageRoots + `, a.root_id))`
		titles = `array(select row(titled.*) from (` + bindFragment(delivery.ResolveSessionTitlesQuery,
			`array(select distinct a.session_id from agent_rows a where a.root_id = any(`+pageRoots+`))`) + `) titled)`
	}
	return []string{
		`array(select row(listed.*) from (
				with recursive page as (
					select kept.thread_id, kept.kind, kept.replied_at, kept.dismissed_at, kept.last_reply_id,
					       kept.issue_key, kept.artifact_id, kept.read_through, kept.project_key, kept.unread, kept.version
					from user_threads kept
					where kept.login = ` + login + ` and kept.thread_id = any(` + pageThreads + `)
				),` + bindFragment(inboxsql.MyRepliesPageRest, login) + `
				order by array_position(` + pageThreads + `, p.thread_id)
			) listed)`,
		`array(select row(answer.*) from (` + bindFragment(inboxsql.MyReplyAnswers, answered) + `) answer)`,
		`array(select row(u.thread_id::text, rank.id, rank.title, rank.rank) from user_threads u ` + rankJoin(false, `u.issue_key`) + `
				where u.login = ` + login + ` and u.thread_id = any(` + pageThreads + `))`,
		agents,
		titles,
	}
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
