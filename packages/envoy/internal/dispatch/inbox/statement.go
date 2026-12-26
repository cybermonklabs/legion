package inbox

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type statement struct {
	text            string
	args            []any
	counting, atCut bool
}

type half int

const (
	askHalf half = iota
	threadHalf
)

type argument func(Request) any

func fixed(value any) argument { return func(Request) any { return value } }

type template struct {
	text            string
	args            []argument
	counting, atCut bool
}

func (t template) bound(r Request) statement {
	args := make([]any, len(t.args))
	for index, arg := range t.args {
		args[index] = arg(r)
	}
	return statement{text: t.text, args: args, counting: t.counting, atCut: t.atCut}
}

type shape struct {
	which                   half
	counting, unread, trees bool
	mine                    bool
	narrowed                bool
}

func shapeOf(r Request, which half) shape {
	return shape{
		which: which, counting: r.CountsOnly, unread: r.State == StateUnread, trees: r.Trees,
		mine: waitingOf(r) == any(r.Reader), narrowed: r.Issue != "" || r.Artifact != "",
	}
}

var templates sync.Map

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

type binder struct {
	args []argument
}

func (b *binder) bind(value argument) string {
	b.args = append(b.args, value)
	return "$" + strconv.Itoa(len(b.args))
}

var placeholder = regexp.MustCompile(`\$([0-9]+)`)

func bindFragment(fragment string, values ...string) string {
	return placeholder.ReplaceAllStringFunc(fragment, func(found string) string {
		position, _ := strconv.Atoi(found[1:])
		if position < 1 || position > len(values) {
			panic(fmt.Sprintf("bindFragment: %s is past the %d values bound to its fragment", found, len(values)))
		}
		return values[position-1]
	})
}

var askType = inboxsql.AskThreadTypeOf("a")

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

func (b *binder) lazy(value argument) func() string {
	var bound string
	return func() string {
		if bound == "" {
			bound = b.bind(value)
		}
		return bound
	}
}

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
		left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = `+login
	}
	ctes := `
	request_visibility as materialized (select ` + access.ResolveArgumentSQL(credential) + ` as arg)`
	const viewer = `(select arg from request_visibility)`
	var entries, needing, asksWaiting, threadsUnread string
	if asks && st.counting && !atCut {
		ctes += `,
	mine as materialized (
		select a.*
		from asks a
		left join lateral (
			select i.key, i.assignee, i.project_key, i.closed_at from issues i
			where i.key = a.issue_key limit 1
		) i on true
		where ` + inboxsql.AskRowOpenOf("a") + `
		  and ` + inboxsql.InboxIssueOpen + `
		  and ` + inboxsql.InboxAskVisibleByLookup(viewer) + `
		  and ` + inboxsql.AskedOfPersonLookup + ` = ` + login + `
	),
	waiting_asks as materialized (
		select ` + askType + ` as type
		from mine a` + inboxsql.LastReplyJoin + snoozeJoin + `
		where ` + inboxsql.AskOpenOf("a") + `
		  and ` + inboxsql.WaitingOnExpression + ` = 'human'
		  and (` + snoozeColumn + ` is null or ` + snoozeColumn + ` <= now())
	)`
		needing = `select w.type from waiting_asks w`
		asksWaiting, threadsUnread = `(select count(*) from waiting_asks)`, `0`
	} else if asks {
		listed := inboxsql.InboxListedAsks(`''`, viewer)
		mine := ``
		if st.counting || sh.mine {
			mine = `
		  and ` + inboxsql.AskedOfPersonExpression + ` = ` + login
		}
		ctes += `,
	open_asks as materialized (
		select a.id, a.issue_key, a.artifact_id,
		       ` + askType + ` as type, coalesce(lr.created_at, a.created_at) as at,
		       ` + inboxsql.AskedOfPersonExpression + ` as person, ` + inboxsql.WaitingOnExpression + ` as turn,
		       ` + snoozeColumn + ` as snoozed_until
		from asks a` + inboxsql.AskedOfPersonJoins + inboxsql.LastReplyJoin + snoozeJoin + `
		where ` + listed + mine + `
	),
	waiting_asks as materialized (
		select o.type from open_asks o
		where o.person = ` + login + ` and o.turn = 'human'
		  and (o.snoozed_until is null or o.snoozed_until <= now())
	)`
		if !st.counting {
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
		needing = `select w.type from waiting_asks w`
		asksWaiting, threadsUnread = `(select count(*) from waiting_asks)`, `0`
	} else {
		ctes += `,
	unread_threads as materialized (
		select coalesce((select ` + askType + ` from asks a where u.kind = 'ask' and a.id = u.thread_id), 'thread') as type
		` + bindFragment(inboxsql.MyRepliesUnread, login, `''`, `null`) + `
		  and ` + inboxsql.ThreadVisible("u.project_key", viewer) + `
	),
	unread_agents as materialized (
		` + bindFragment(inboxsql.MyAgentUnreadRoots, login, rawID(), `null`) + `
		select r.root_id from roots r
	)`
		if !st.counting {
			threadRows := inboxsql.MyRepliesInbox
			agentRoots := inboxsql.MyAgentInboxRoots
			if sh.unread {
				threadRows, agentRoots = inboxsql.MyRepliesUnread, inboxsql.MyAgentUnreadRoots
			}
			ctes += `,
	thread_rows as materialized (
		select u.thread_id, u.kind, u.replied_at
		` + bindFragment(threadRows, login, issue(), artifactParam()) + `
		  and ` + inboxsql.ThreadVisible("u.project_key", viewer) + `
	),
	thread_entries as (
		select 'thread'::text as kind, t.thread_id::text as id,
		       coalesce((select ` + askType + ` from asks a where t.kind = 'ask' and a.id = t.thread_id), 'thread') as type,
		       t.replied_at as at
		from thread_rows t
	)`
			entries = `select * from thread_entries`
			if !sh.narrowed {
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
		askColumns, askCTEs, err := buildAskParts(ctx, &b, login, snoozeColumn, snoozeJoin, atCut)
		if err != nil {
			return template{}, err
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
		if !sh.unread {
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

const (
	pageAsks    = `(select ids from page_asks)::uuid[]`
	pageThreads = `(select ids from page_threads)::uuid[]`
	pageReplies = `(select ids from reply_ids)::uuid[]`
	pageRoots   = `(select ids from page_roots)::text[]`
)

const (
	askPartColumns    = 11
	threadPartColumns = 5
)

func nulls(n int) []string {
	columns := make([]string, n)
	for index := range columns {
		columns[index] = `null::record[]`
	}
	return columns
}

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
		select * from (` + bindFragment(inboxsql.AskEdits(ctx), pageAsks+`::text[]`) + `) edit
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
		`array(select row(listed.*) from (
			with recursive subjects as (
				select distinct i.key from asks a join issues i on i.key = a.issue_key
				where a.id = any(` + pageAsks + `)
			), ` + refs.IssuePriorityTerms + `
			select ` + inboxsql.AskReadColumns + `,
			       i.key, i.title, i.assignee, i.priority, ` + refs.IssuePriorityColumns + `,
			       ar.project_key, ar.slug, ar.name, ` + snoozeColumn + `,
			       ` + events.AskOpenedEventIDSQL(ctx) + `, ` + rankColumns(atCut) + `,
			       ` + refs.ScopeColumn("ask", "a.id", visibility) + `
			` + inboxsql.AskReadFrom + `
			` + refs.IssuePriorityJoin + snoozeJoin + rankJoin(atCut, `a.issue_key`) + `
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
	countArgs := []string{pageAsks + `::text[]`, b.bind(fixed(kinds)), visibility}
	if excluded != nil {
		countArgs = append(countArgs, b.bind(fixed(excluded)))
	}
	return append(columns,
		`array(select row(parts.*) from (`+bindFragment(refs.AskPartRowsStatement, pageAsks)+`) parts)`,
		`array(select row(rewritten.*) from (`+bindFragment(inboxsql.AskRewrites, pageAsks, b.bind(func(r Request) any { return intervalOf(r.RewriteBound) }))+`) rewritten)`,
		`array(select row(counted.*) from (`+bindFragment(count, countArgs...)+`) counted)`,
	), ctes, nil
}

func buildThreadParts(sh shape, login, visibility string) []string {
	answered := `array(select u.thread_id from user_threads u
				where u.login = ` + login + ` and u.thread_id = any(` + pageThreads + `)
				  and u.kind = 'ask' and u.last_reply_id = u.thread_id)`
	agents, titles := `null::record[]`, `null::record[]`
	if !sh.narrowed {
		agents = `array(select row(a.*) from agent_rows a
				where a.root_id = any(` + pageRoots + `)
				order by array_position(` + pageRoots + `, a.root_id))`
		titles = `array(select row(titled.*) from (` + bindFragment(deliverystore.SessionTitles.SQL(),
			`array(select distinct a.session_id from agent_rows a where a.root_id = any(`+pageRoots+`))`) + `) titled)`
	}
	return []string{
		`array(select row(listed.*) from (
				with recursive page as (
					select kept.thread_id, kept.kind, kept.replied_at, kept.dismissed_at, kept.last_reply_id,
					       kept.issue_key, kept.artifact_id, kept.read_through, kept.project_key, kept.unread, kept.version
					from user_threads kept
					where kept.login = ` + login + ` and kept.thread_id = any(` + pageThreads + `)
				),` + bindFragment(inboxsql.MyRepliesPageRestFor("$2"), login, visibility) + `
				order by array_position(` + pageThreads + `, p.thread_id)
			) listed)`,
		`array(select row(answer.*) from (` + bindFragment(inboxsql.MyReplyAnswers, answered) + `) answer)`,
		`array(select row(u.thread_id::text, rank.id, rank.title, rank.rank) from user_threads u ` + rankJoin(false, `u.issue_key`) + `
				where u.login = ` + login + ` and u.thread_id = any(` + pageThreads + `))`,
		agents,
		titles,
	}
}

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

func intervalOf(d time.Duration) string {
	return strconv.FormatInt(d.Microseconds(), 10) + " microseconds"
}
