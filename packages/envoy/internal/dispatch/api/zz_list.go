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
	zzWholeRow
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
	if form&zzRowUnchanged == 0 {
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
	unchanged := `r.updated_at <= ` + zzCutMark
	closed := `case when $9::timestamptz is null and $10::timestamptz is null then r.closed_at else ` + whole("closed_at") + ` end`
	rows := func(selected, changed string) string {
		return `select ` + selected + strings.Replace(changed, "@", "false", 1) + `
		from (select r.key, r.project_key, r.status, (r.rank collate "C") as rank, r.created_at, r.parent_key, r.labels, r.priority,
				r.updated_at, ` + closed + ` as closed_at
			from public.issues r where ` + unchanged + `) i
		` + filters + `
		union all
		select ` + selected + strings.Replace(changed, "@", "true", 1) + `
		from issues i
		` + filters + `
		  and i.key in (select r.key from public.issues r where r.updated_at > ` + zzCutMark + `)`
	}
	source := func(key, changed string) string {
		return `(select r.key, r.project_key, r.title, r.status, r.priority, (r.rank collate "C") as rank, r.labels, r.parent_key,
				s.payload->>'repo' as repo, r.due_date, r.assignee, r.route, r.updated_at, r.last_seq, r.created_by, r.created_at,
				r.claimed_by, r.claimed_at, r.tasks_done, r.tasks_total, r.tasks_version, (s.payload->>'closed_at')::timestamptz as closed_at
			from public.issues r cross join lateral (
				select e.payload from public.events e where e.issue_key = r.key and e.type in ` + asof.IssueStateList() + `
				order by e.seq desc limit 1) s
			where r.key = ` + key + ` and not ` + changed + `
			union all
			select one.key, one.project_key, one.title, one.status, one.priority, one.rank, one.labels, one.parent_key,
				one.repo, one.due_date, one.assignee, one.route, one.updated_at, one.last_seq, one.created_by, one.created_at,
				one.claimed_by, one.claimed_at, one.tasks_done, one.tasks_total, one.tasks_version, one.closed_at
			from issues one where one.key = ` + key + ` and ` + changed + `)`
	}
	if paged {
		if form&zzWholeRow != 0 {
			filtered := `filtered as (
		` + rows(columns, `, @ as changed`) + `
	)`
			text = text[:start] + filtered + text[end:]
			text = zzSwap(text, "select i.key from filtered i\n", "select i.key, i.changed from filtered i\n")
			text = zzSwap(text, "select p.key, true as in_page from page p", "select p.key, true as in_page, p.changed from page p")
			text = zzSwap(text, "select (select f.key from filtered f limit 1), false where not exists (select 1 from page)",
				"select f.key, false, f.changed from (select 1) as one(n) left join (select g.key, g.changed from filtered g limit 1) f on true where not exists (select 1 from page)")
			return zzSwap(text, "from listed join issues i on i.key = listed.key", "from listed cross join lateral "+source("listed.key", "listed.changed")+" i")
		}
		return text[:start] + `filtered as (
		` + rows(columns, "") + `
	)` + text[end:]
	}
	built := `(select one.* from issues one where one.key = matched.key offset 0)`
	if form&zzWholeRow != 0 {
		built = source("matched.key", "matched.changed")
	}
	return text[:start] + `matched as (
		` + rows(`i.key`, `, @ as changed`) + `
	), filtered as (
		select ` + columns + `
		from matched cross join lateral ` + built + ` i
	)` + text[end:]
}
