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
	mask := zzMask.Load() & (ZZReceipts | ZZMessages | ZZRewrite | ZZPostOnce)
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
