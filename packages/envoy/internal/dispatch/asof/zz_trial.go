package asof

import (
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
)

var zzMask atomic.Int64

func ZZSet(mask int64)    { zzMask.Store(mask) }
func ZZOn(bit int64) bool { return zzMask.Load()&bit != 0 }

var zzTemplates sync.Map

func zzTemplatesNow() *[len(shadows)]shadowTemplate {
	mask := zzMask.Load() & (ZZReceipts | ZZMessages)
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
	return `(select p.id from public.asks p where p.state = 'open' or p.node_kind is not null
		or ($2::timestamptz is not null and p.created_at >= $2)
		or exists (select from (` + askEvents("p.id") + `) later where later.created_at > ` + cut + `))`
}
