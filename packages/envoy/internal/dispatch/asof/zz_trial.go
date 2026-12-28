package asof

import (
	"sync"
	"sync/atomic"
)

const (
	ZZReceipts int64 = 1 << iota
	ZZMessages
	ZZSession
	ZZParam
	ZZList
	ZZAsks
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
