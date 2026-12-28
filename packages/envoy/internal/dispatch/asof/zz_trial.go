package asof

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
)

const (
	ZZReceipts int64 = 1 << iota
	ZZMessages
	ZZSession
	ZZParam
	ZZList
	ZZAsks
	ZZListGrouped
	ZZRewrite
	ZZCount
	ZZAsksRow
	ZZAskDocument
	ZZListKeyed
	ZZPostOnce
	ZZCountRow
	ZZIssueRow
	ZZWindowTests
	ZZMessageCopy
)

var zzMask atomic.Int64

func init() {
	if mask, err := strconv.ParseInt(os.Getenv("ZZ_MASK"), 10, 64); err == nil {
		zzMask.Store(mask)
	}
}

func ZZSet(mask int64)    { zzMask.Store(mask) }
func ZZOn(bit int64) bool { return zzMask.Load()&bit != 0 }

var zzTemplates sync.Map

func zzTemplatesNow() *[len(shadows)]shadowTemplate {
	mask := zzMask.Load() & (ZZReceipts | ZZMessages | ZZRewrite | ZZPostOnce | ZZIssueRow | ZZMessageCopy)
	if held, ok := zzTemplates.Load(mask); ok {
		return held.(*[len(shadows)]shadowTemplate)
	}
	made := new([len(shadows)]shadowTemplate)
	for index := range shadows {
		made[index] = templateOf(shadows[index])
	}
	held, _ := zzTemplates.LoadOrStore(mask, made)
	return held.(*[len(shadows)]shadowTemplate)
}

func zzReceipts(key, id, kind, more, cut string) string {
	return `left join lateral (
		select e.id, e.payload from (` + ownEvents(key, id, "('"+kind+"')", false) + `) e
		where ` + more + ` and e.created_at <= ` + cut + `
		order by e.id desc limit 1
	) r on true`
}

func zzArgs(sql string, bound *string, cut Cut, args []any) []any {
	if !ZZOn(ZZParam) || *bound == sql || !strings.Contains(*bound, cut.Literal()) {
		return boundArgs(sql, *bound, args)
	}
	count := 0
	for _, arg := range args {
		switch arg.(type) {
		case pgx.QueryExecMode, pgx.QueryResultFormats, pgx.QueryResultFormatsByOID:
		default:
			count++
		}
	}
	*bound = strings.ReplaceAll(*bound, cut.Literal(), "$"+strconv.Itoa(count+1)+"::timestamptz")
	return append(append([]any{}, args...), cut.Time())
}

func ZZOpenAskCandidates(cut string) string {
	if ZZOn(ZZAsksRow) {
		return `(select p.id from public.asks p where p.created_at <= ` + cut + ` + interval '1 hour' and (p.state = 'open'
			or ($2::timestamptz is not null and p.created_at >= $2 - interval '1 hour')
			or coalesce(greatest((p.answer->>'at')::timestamptz, (p.resolution->>'at')::timestamptz), 'infinity') > ` + cut + ` - interval '1 hour'))`
	}
	return `(select p.id from public.asks p where p.state = 'open' or p.node_kind is not null
		or ($2::timestamptz is not null and p.created_at >= $2)
		or exists (select from (` + askEvents("p.id") + `) later where later.created_at > ` + cut + `))`
}

func zzBodyAtCut(post, column, states, rewrites, cut string) string {
	return `case when ` + post + `.deleted_at is not null then '' else (
			select ` + postBodyAtCut(post, column, "p", "f", states, rewrites, cut) + `
			from (select) one left join lateral (` + rewriteAfterCut(post, states, rewrites, cut) + `) f on true) end`
}

func ZZCommentCount(cut Cut) string {
	if ZZOn(ZZCountRow) {
		return `select count(*) from public.comments c where c.issue_key = $1 and c.created_at <= ` + cut.Literal() + ` + interval '1 hour'
			and (c.created_at <= ` + cut.Literal() + ` or exists (
				select from (` + postEvents("c.id", commentCreatedList) + `) r where r.created_at <= ` + cut.Literal() + `))`
	}
	return `select count(*) from public.comments c cross join lateral (
			select from (` + postEvents("c.id", commentCreatedList) + `) r where r.created_at <= ` + cut.Literal() + ` limit 1
		) created where c.issue_key = $1`
}

func ZZAsksOfDocument(document string) string {
	return ` and a.id in (select p.id from public.asks p where p.block_artifact_id = ` + document + `
		or p.issue_key = (select d.issue_key from public.artifacts d where d.id = ` + document + `))`
}

func ZZAsksOfDocuments(documents, owner string) string {
	return ` and a.id in (select p.id from public.asks p where p.block_artifact_id in (select d.id from public.artifacts d where ` + documents + `)
		or p.issue_key = ` + owner + `)`
}

func zzEditedAfter(post, cut string) string {
	return ` and ` + post + `.deleted_at is null and ` + post + `.edited_at > ` + cut + ` - interval '1 hour'`
}

func zzRewriteOfEdited(post, states, rewrites, cut string) string {
	return `select r.id, r.created_at from (` + postEvents(post+".id", states) + `) r
		where r.type in ` + rewrites + ` and r.created_at > ` + cut + zzEditedAfter(post, cut) + `
		order by r.id limit 1`
}

func zzCommentStates(cut string) (joins, filter string) {
	joins = `cross join lateral (
		select r.id, r.type, r.payload from (` + postEvents("c.id", commentStateList) + `) r
		where r.created_at <= ` + cut + `
		order by r.id desc limit 1
	) p`
	return joins, `
	where (p.type in ` + commentCreatedList + ` or exists (
		select from (` + postEvents("c.id", commentCreatedList) + `) r where r.created_at <= ` + cut + `))`
}

func zzIssuesShadow(cut string) string {
	unchanged := IssueUnchangedAfter("i", cut)
	of := func(row, rebuilt string) string {
		return `case when ` + unchanged + ` then ` + row + ` else ` + rebuilt + ` end`
	}
	title := of("i.title", `coalesce(s.payload->>'title', '')`)
	return `select i.key as key,
		i.project_key as project_key,
		i.number as number,
		` + title + ` as title,
		` + of("i.status", `coalesce(s.payload->>'status', 'triage')`) + ` as status,
		` + of("i.labels", textArray(`s.payload->'labels'`)) + ` as labels,
		` + of("i.parent_key", `s.payload->>'parent'`) + ` as parent_key,
		` + of("i.route", `s.payload->>'route'`) + ` as route,
		i.created_by as created_by,
		i.created_at as created_at,
		` + of("i.updated_at", `greatest(
			`+issueActivityAt("max(e.created_at)", cut)+`,
			(select max(e.created_at) from public.events e
				where e.issue_key = i.key and e.type in `+issueStateList+` and e.created_at <= `+cut+`),
			(s.payload->>'updated_at')::timestamptz)`) + ` as updated_at,
		` + of("i.closed_at", `(s.payload->>'closed_at')::timestamptz`) + ` as closed_at,
		` + of("i.last_seq", `greatest(s.seq, `+issueActivityAt("max(e.seq)", cut)+`)`) + ` as last_seq,
		public.issue_search_vector(i.key, ` + title + `, (
			select ` + issuesShadowVersionText + ` from public.artifacts a join public.artifact_versions v on v.artifact_id = a.id
			where a.issue_key = i.key and a.is_primary and v.created_at <= ` + cut + `
			order by v.number desc limit 1)) as search,
		(` + of(`i.rank`, `coalesce(s.payload->>'rank', '')`) + ` collate "C") as rank,
		` + of("i.priority", `(s.payload->>'priority')::smallint`) + ` as priority,
		` + of("i.assignee", `s.payload->>'assignee'`) + ` as assignee,
		` + of("i.claimed_by", issueClaimAt("i", "s", cut)+`->'actor'`) + ` as claimed_by,
		` + of("i.claimed_at", `(`+issueClaimAt("i", "s", cut)+`->>'at')::timestamptz`) + ` as claimed_at,
		i.tasks_done as tasks_done,
		i.tasks_total as tasks_total,
		i.tasks_version as tasks_version,
		public.title_lexemes(` + title + `) as title_lexemes,
		` + of("i.repo", `s.payload->>'repo'`) + ` as repo,
		null::timestamptz as last_event_at,
		null::bigint as last_event_at_seq,
		` + of("i.due_date", `(s.payload->>'due_date')::date`) + ` as due_date
	from public.issues i
	left join lateral (select * from (select ` + unchanged + ` as unchanged) one
		cross join lateral (` + strings.Replace(issueStateAt("i", cut), "where e.issue_key", "where not one.unchanged and e.issue_key", 1) + `) st) s on true
	where ` + unchanged + ` or s.seq is not null`
}

func zzMessageCopy(cut string) string {
	return `left join lateral (
		select e.id, e.payload from (
			select e.id, e.type, e.created_at, e.payload from public.events e
			where coalesce(e.payload->>'message_id', e.payload->>'id') = d.message_id::text and e.type like 'message.%'
			offset 0
		) e
		where e.type = 'message.delivery' and e.payload->>'attempt' = d.attempt::text and e.created_at <= ` + cut + `
		order by e.id desc limit 1
	) r on true`
}
