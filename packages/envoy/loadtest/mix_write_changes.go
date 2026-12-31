package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	mixKindStatus     = "status"
	mixKindLinks      = "external links"
	mixKindTitle      = "title"
	mixKindRank       = "rank"
	mixKindParent     = "parent"
	mixKindPriority   = "priority"
	mixKindNoChange   = "no change"
	mixKindCloses     = "close or reopen"
	mixKindOption     = "an option of a question"
	mixKindText       = "a text to a question"
	mixKindApproval   = "an approval"
	mixKindChanges    = "a request for changes"
	mixNoClose        = "closes are an entry of their own"
	mixNoSuchChange   = "the replay has no body for it"
	mixNeighboursOf   = 50
	mixApprovalAnswer = `case when k.answer->'selected' ? '` + docs.ApprovalOptionApprove + `' or k.answer->'selected'->>0 = k.options->0->>'label' then '` +
		mixKindApproval + `' else '` + mixKindChanges + `' end`
)

var mixChangedFields = []struct{ field, kind string }{
	{"closed_at", mixKindCloses}, {"status", mixKindStatus}, {"external_links", mixKindLinks}, {"title", mixKindTitle}, {"rank", mixKindRank},
	{"parent", mixKindParent}, {"priority", mixKindPriority},
}

var mixDerivedFields = []string{"priority_from", "resolved_priority", "repo"}

func mixChangeKind(changed []string) string {
	if len(changed) == 0 {
		return mixKindNoChange
	}
	for _, known := range mixChangedFields {
		if slices.Contains(changed, known.field) {
			return known.kind
		}
	}
	asked := slices.DeleteFunc(slices.Clone(changed), func(field string) bool { return slices.Contains(mixDerivedFields, field) })
	if len(asked) == 0 {
		return ""
	}
	return asked[0]
}

type mixUntitledChange map[string]any

func (mixUntitledChange) eventType() string { return "" }

func (l *mixWeighedLoad) issueChanges(ctx context.Context) (mixKindDraw, error) {
	rows, err := l.conn.Query(ctx, `select coalesce(e.payload->'changed', '[]')::text, count(*) from public.events e
		where e.type = '`+evIssueUpdated+`' and `+l.day("e.created_at")+` and not e.payload ? 'cause' group by 1`)
	if err != nil {
		return nil, fmt.Errorf("the day's issue changes: %w", err)
	}
	days := map[string]int64{}
	differs := &mixChangeDifferences{}
	var total int64
	var raw string
	var n int64
	if _, err := pgx.ForEachRow(rows, []any{&raw, &n}, func() error {
		var changed []string
		if err := json.Unmarshal([]byte(raw), &changed); err != nil {
			return fmt.Errorf("the fields %.200q of an issue change: %w", raw, err)
		}
		if kind := mixChangeKind(changed); kind != "" {
			days[kind] += n
			total += n
			differs.count(changed, n)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("the day's issue changes: %w", err)
	}
	if total > 0 {
		l.weights.changes = differs
	}
	var kinds mixKindDraw
	var small int64
	for _, name := range sortedKeys(days) {
		kind := &mixWeighedKind{name: name, day: days[name]}
		switch name {
		case mixKindStatus:
			err = l.changes(ctx, kind, `i.status = any(array['`+model.IssueStatusesInFlight[0]+`', '`+model.IssueStatusesInFlight[1]+`', '`+
				model.IssueStatusesInFlight[2]+`', '`+model.IssueStatusesInFlight[3]+`'])`, nextStatus)
		case mixKindLinks:
			err = l.changes(ctx, kind, `exists (select 1 from public.issue_external_links x where x.issue_key = i.key)`, nextLinks)
		case mixKindParent:
			err = l.changes(ctx, kind, `exists (select 1 from public.issues o where o.key = i.parent_key and o.closed_at is null and o.project_key = i.project_key)`, nextParent)
		case mixKindPriority:
			err = l.changes(ctx, kind, `i.priority is distinct from 0`, nextPriority)
		case mixKindRank:
			err = l.rankChanges(ctx, kind)
		case mixKindTitle:
			kind.write = func(d *mixDrawer, r *rand.Rand, in mixBodyIn, _ mixTarget) any {
				return mixActor(map[string]any{"title": d.s.text(r, in.marker, 40)}, in.session)
			}
		case mixKindNoChange:
			kind.write = func(_ *mixDrawer, _ *rand.Rand, in mixBodyIn, _ mixTarget) any {
				return mixUntitledChange(mixActor(map[string]any{"labels_add": []string{}}, in.session))
			}
		case mixKindCloses:
			kind.notSent = mixNoClose
		default:
			if float64(days[name]) < mixKindNamedAbove*float64(total) {
				small += days[name]
				continue
			}
			kind.notSent = mixNoSuchChange
		}
		if err != nil {
			return nil, err
		}
		kinds = append(kinds, kind)
	}
	if small > 0 {
		kinds = append(kinds, &mixWeighedKind{name: mixSmallKinds, day: small, notSent: mixNoSuchChange})
	}
	return kinds, nil
}

func (l *mixWeighedLoad) changes(ctx context.Context, kind *mixWeighedKind, where string, next func(t mixTarget, uses int, nonce int64) mixTarget) error {
	kind.write = func(_ *mixDrawer, _ *rand.Rand, in mixBodyIn, t mixTarget) any {
		return mixUntitledChange(mixActor(targetBody(&t), in.session))
	}
	return l.targets(ctx, kind, mixTargetSpec{hole: "key", needsProof: mixNeedsProof, next: next, decode: decodeChanged,
		held: `select i.key, '', '', jsonb_build_object('status', i.status, 'priority', i.priority, 'parent', i.parent_key, 'project', i.project_key,
				'links', coalesce((select jsonb_agg(jsonb_build_object('url', x.url, 'kind', x.kind) order by x.url) from public.issue_external_links x where x.issue_key = i.key), '[]'))::text
			from public.issues i where i.closed_at is null and ` + where + ` and ` + mixSharedTokenIssue})
}

func decodeChanged(t *mixTarget, extra string) error {
	if err := json.Unmarshal([]byte(extra), &t.attributes); err != nil {
		return fmt.Errorf("not a JSON object of an issue's fields: %w", err)
	}
	return nil
}

func nextStatus(t mixTarget, uses int, _ int64) mixTarget {
	held, _ := t.attributes["status"].(string)
	at := slices.Index(model.IssueStatusesInFlight, held) + 1 + uses
	t.body = map[string]any{"status": model.IssueStatusesInFlight[at%len(model.IssueStatusesInFlight)]}
	return t
}

func nextLinks(t mixTarget, uses int, _ int64) mixTarget {
	links, _ := t.attributes["links"].([]any)
	if uses%2 == 0 {
		links = links[:len(links)-1]
	}
	t.body = map[string]any{"external_links": links}
	return t
}

func nextParent(t mixTarget, uses int, _ int64) mixTarget {
	t.body = map[string]any{"parent": nil}
	if uses%2 == 1 {
		t.body["parent"] = t.attributes["parent"]
	}
	return t
}

func nextPriority(t mixTarget, uses int, _ int64) mixTarget {
	first := 2
	if held, _ := t.attributes["priority"].(float64); held == 2 {
		first = 3
	}
	t.body = map[string]any{"priority": first}
	if uses%2 == 1 {
		t.body["priority"] = 5 - first
	}
	return t
}

func (l *mixWeighedLoad) rankChanges(ctx context.Context, kind *mixWeighedKind) error {
	rows, err := l.conn.Query(ctx, `with open as (select i.project_key, i.key, i.rank, i.created_at, row_number() over (partition by i.project_key order by md5(i.key)) as o
			from public.issues i where i.closed_at is null and `+mixSharedTokenIssue+`)
		select i.project_key, i.key from open i where i.o <= $1 and not exists (select 1 from public.issues f where f.rank = i.rank
			and (f.created_at, f.key collate "C") < (i.created_at, i.key collate "C")) order by i.project_key, i.o`, mixNeighboursOf)
	if err != nil {
		return fmt.Errorf("the issues a rank change goes before: %w", err)
	}
	neighbours := map[string][]string{}
	var project, key string
	if _, err := pgx.ForEachRow(rows, []any{&project, &key}, func() error {
		if !l.pools.heldForClose(mixTarget{key: key}) {
			neighbours[project] = append(neighbours[project], key)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("the issues a rank change goes before: %w", err)
	}
	beside := func(t mixTarget) []string {
		project, _ := t.attributes["project"].(string)
		return slices.DeleteFunc(slices.Clone(neighbours[project]), func(key string) bool { return key == t.id })
	}
	if err := l.changes(ctx, kind, `true`, nil); err != nil {
		return err
	}
	kind.spec.fit = func(t mixTarget) bool { return len(beside(t)) > 0 }
	if kind.pool != nil && !slices.ContainsFunc(kind.pool.held, kind.spec.fit) {
		kind.notSent = mixNoTargetHeld
	}
	kind.write = func(_ *mixDrawer, r *rand.Rand, in mixBodyIn, t mixTarget) any {
		before := beside(t)
		return mixUntitledChange(mixActor(map[string]any{"rank": map[string]any{"before": before[r.IntN(len(before))]}}, in.session))
	}
	return nil
}

var mixAnswerSpec = mixTargetSpec{hole: "id", what: "an open question never edited that the shared token reads", once: true, sole: true, decode: decodeAsked,
	fit: mixAsksQuestion,
	held: `select k.id::text, '', '', jsonb_build_object('kind', k.kind,
			'labels', coalesce((select jsonb_agg(o.value->>'label') from jsonb_array_elements(k.options) o), '[]'))::text
		from public.asks k where k.state = 'open' and k.edited_at is null
			and (k.issue_key is null or exists (select 1 from public.issues i where i.key = k.issue_key and i.closed_at is null))
			and ` + mixSharedTokenAsk,
	refused: `select k.id::text, '', '', '' from public.asks k where k.state = 'answered' and k.kind = 'question' and ` + mixSharedTokenAsk}

func decodeAsked(t *mixTarget, extra string) error {
	if extra == "" {
		return nil
	}
	if err := json.Unmarshal([]byte(extra), &t.attributes); err != nil {
		return fmt.Errorf("not a JSON object of an ask's kind and labels: %w", err)
	}
	return nil
}

func mixAsksQuestion(t mixTarget) bool { return t.attributes["kind"] == "question" }

func mixAsksOption(t mixTarget) bool { return mixAsksQuestion(t) && len(mixLabels(t)) > 0 }

func mixAsksApproval(t mixTarget) bool { return t.attributes["kind"] == "approval" }

func mixLabels(t mixTarget) []any {
	labels, _ := t.attributes["labels"].([]any)
	return labels
}

func (l *mixWeighedLoad) answers(ctx context.Context) (mixKindDraw, error) {
	rows, err := l.conn.Query(ctx, `select case when k.kind = 'approval' then `+mixApprovalAnswer+`
			when jsonb_typeof(k.answer->'selected') = 'array' and k.answer->'selected' <> '[]' then '`+mixKindOption+`' else '`+mixKindText+`' end, count(*)
		from public.events e join public.asks k on k.id = (e.payload->>'id')::uuid
		where e.type = '`+evAskAnswered+`' and `+l.day("e.created_at")+` and k.answer is not null group by 1 order by 1`)
	if err != nil {
		return nil, fmt.Errorf("the day's answers: %w", err)
	}
	pool := l.pools.targets[mixAnswerRoute]
	var kinds mixKindDraw
	var name string
	var n int64
	if _, err := pgx.ForEachRow(rows, []any{&name, &n}, func() error {
		kind := &mixWeighedKind{name: name, day: n, byPerson: name == mixKindApproval || name == mixKindChanges}
		kind.spec.fit = map[string]func(mixTarget) bool{mixKindOption: mixAsksOption, mixKindText: mixAsksQuestion,
			mixKindApproval: mixAsksApproval, mixKindChanges: mixAsksApproval}[name]
		if pool == nil || !slices.ContainsFunc(pool.held, kind.spec.fit) {
			kind.notSent = mixNoTargetHeld
		}
		answered := name
		kind.write = func(d *mixDrawer, r *rand.Rand, in mixBodyIn, t mixTarget) any {
			body := map[string]any{"expected_edited_at": nil, "text": in.marker}
			switch answered {
			case mixKindOption:
				labels := mixLabels(t)
				body["selected"] = []any{labels[r.IntN(len(labels))]}
			case mixKindApproval:
				body["selected"] = []any{docs.ApprovalOptionApprove}
			case mixKindChanges:
				body["selected"] = []any{docs.ApprovalOptionRequestChanges}
				body["text"] = d.s.text(r, in.marker, answerSize(l.entry, r))
			default:
				body["text"] = d.s.text(r, in.marker, answerSize(l.entry, r))
			}
			return mixActor(body, in.session)
		}
		kinds = append(kinds, kind)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("the day's answers: %w", err)
	}
	return kinds, nil
}
