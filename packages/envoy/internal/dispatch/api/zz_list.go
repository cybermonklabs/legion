package api

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var zzListForm atomic.Int32

const (
	zzParentsByKey = 1 << iota
	zzRowUnchanged
	zzRowNewestEvent
)

const zzCutMark = "@ZZCUT@"

type zzListKey struct {
	text string
	form int32
}

var zzListTexts sync.Map

func zzList(ctx context.Context, text string) string {
	form := zzListForm.Load()
	if form == 0 {
		return text
	}
	cut, _ := asof.CutFrom(ctx)
	key := zzListKey{text, form}
	held, ok := zzListTexts.Load(key)
	if !ok {
		held, _ = zzListTexts.LoadOrStore(key, zzListText(text, form))
	}
	return strings.ReplaceAll(held.(string), zzCutMark, cut.Literal())
}

func zzSwap(text, old, with string) string {
	if strings.Count(text, old) != 1 {
		panic("the list's statement holds this not once: " + old)
	}
	return strings.Replace(text, old, with, 1)
}

func zzListText(text string, form int32) string {
	paged := strings.Contains(text, "listed.in_page")
	if form&zzParentsByKey != 0 && !paged {
		text = zzSwap(text, issueProgressGroupedJoin, `left join (
		select c.parent_key, count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from `+issueCandidates(asof.IssuesNamingParent(`any(array(select key from subjects))`))+`
		cross join lateral (select c.status, c.parent_key from issues c where c.key = candidate.candidate_key offset 0) c
		where c.parent_key in (select key from subjects)
		group by c.parent_key
	) progress on progress.parent_key = i.key`)
		text = zzSwap(text, refs.IssueChainTerm("subjects_chain", "filtered i"), refs.IssueChainTermByKey("subjects_chain", "filtered i", nil))
		text = zzSwap(text, `join issue_components ic on ic.issue_key = c.key`,
			`cross join lateral (select one.mode, one.reason from issue_components one where one.issue_key = c.key offset 0) ic`)
	}
	if form&(zzRowUnchanged|zzRowNewestEvent) == 0 {
		return text
	}
	const head, from = "filtered as (\n\t\tselect ", "\n\t\tfrom issues i"
	if strings.Count(text, head) != 1 {
		panic("the list's statement has no one filtered term")
	}
	start := strings.Index(text, head)
	end, depth, quoted := start+len("filtered as ("), 1, false
	for ; depth > 0; end++ {
		switch c := text[end]; {
		case c == '\'':
			quoted = !quoted
		case quoted:
		case c == '(':
			depth++
		case c == ')':
			depth--
		}
	}
	body := text[start+len(head) : end-1]
	at := strings.Index(body, from)
	columns, filters := body[:at], strings.TrimSpace(body[at+len(from):])
	if !strings.HasPrefix(filters, "where ") {
		panic("the list's filters do not start with where: " + filters[:40])
	}
	whole := func(column string) string {
		return `(select one.` + column + ` from issues one where one.key = r.key)`
	}
	unchanged, updated := `r.updated_at <= `+zzCutMark, `r.updated_at`
	if form&zzRowNewestEvent != 0 {
		updated = `case when ` + unchanged + ` then r.updated_at else ` + whole("updated_at") + ` end`
		unchanged = `(` + unchanged + ` or coalesce((select e.created_at from public.events e
				where e.issue_key = r.key and e.type in ` + asof.IssueStateList() + ` order by e.seq desc limit 1) <= ` + zzCutMark + `, false))`
	}
	closed := `case when $9::timestamptz is null and $10::timestamptz is null then r.closed_at else ` + whole("closed_at") + ` end`
	rows := func(selected string) string {
		return `select ` + selected + `
		from (select r.key, r.project_key, r.status, (r.rank collate "C") as rank, r.created_at, r.parent_key, r.labels, r.priority,
				` + updated + ` as updated_at, ` + closed + ` as closed_at
			from public.issues r where ` + unchanged + `) i
		` + filters + `
		union all
		select ` + selected + `
		from (select one.* from public.issues r cross join lateral (select o.* from issues o where o.key = r.key offset 0) one
			where r.updated_at > ` + zzCutMark + ` and not ` + unchanged + ` and ($1 = '' or r.project_key = $1)) i
		` + filters
	}
	filtered := `filtered as (
		` + rows(columns) + `
	)`
	if !paged {
		filtered = `matched as (
		` + rows(`i.key`) + `
	), filtered as (
		select ` + columns + `
		from matched cross join lateral (select one.* from issues one where one.key = matched.key offset 0) i
	)`
	}
	return text[:start] + filtered + text[end:]
}
