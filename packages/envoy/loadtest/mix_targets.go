package main

import (
	"cmp"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type mixTarget struct {
	id      string
	key     string
	person  string
	session string
	extra   string
	body    map[string]any
	refused bool
	bound   bool
	fed     *mixTarget
	landed  func()
}

type mixTargetSpec struct {
	hole      string
	what      string
	byKind    bool
	once      bool
	noRefusal bool
	held      string
	refused   string
	next      func(t mixTarget, uses int) mixTarget
	feeds     string
}

const (
	mixLiveDocument = `a.kind = 'doc' and a.session_id is null
		and not exists (select 1 from public.artifact_retirements x where x.artifact_id = a.id)
		and not exists (select 1 from public.artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)`
	mixOpenIssueDocument = `a.issue_key is not null and exists (select 1 from public.issues i where i.key = a.issue_key and i.closed_at is null)`
	mixPlanDocument      = `coalesce(a.role = 'plan' or (a.role is null and a.slug = 'plan-md'), false)`
	mixNewestVersion     = `(select max(v.number) from public.artifact_versions v where v.artifact_id = a.id)::text`
	mixHasVersion        = `exists (select 1 from public.artifact_versions v where v.artifact_id = a.id)`
)

var mixTargetSpecs = map[string]mixTargetSpec{
	"POST /api/v1/artifacts/{id}/edits": {hole: "id", what: "a document of two versions or more whose owner is open",
		held: `select a.id::text, '', '', '' from public.artifacts a where ` + mixLiveDocument + `
			and (a.issue_key is null or ` + mixOpenIssueDocument + `)
			and exists (select 1 from public.artifact_versions v where v.artifact_id = a.id and v.number > 1)`},
	"POST /api/v1/artifacts/{id}/plan-reviews": {hole: "id", what: "a plan document of an open issue",
		held: `select a.id::text, '', '', ` + mixNewestVersion + ` from public.artifacts a where ` + mixLiveDocument + `
			and ` + mixOpenIssueDocument + ` and ` + mixPlanDocument + ` and ` + mixHasVersion,
		refused: `select a.id::text, '', '', '1' from public.artifacts a where ` + mixLiveDocument + `
			and ` + mixOpenIssueDocument + ` and not ` + mixPlanDocument + ` and ` + mixHasVersion},
	"POST /api/v1/artifacts/{id}/approval-requests": {hole: "id", what: "a document of an open issue other than its plan",
		held: `select a.id::text, '', '', '' from public.artifacts a where ` + mixLiveDocument + `
			and ` + mixOpenIssueDocument + ` and not ` + mixPlanDocument + ` and ` + mixHasVersion,
		refused: `select a.id::text, '', '', '' from public.artifacts a where ` + mixLiveDocument + `
			and ` + mixOpenIssueDocument + ` and ` + mixPlanDocument + ` and ` + mixHasVersion},
	"PUT /api/v1/me/documents/{id}/read": {hole: "id", what: "a document with a version",
		held: `select a.id::text, '', '', ` + mixNewestVersion + ` from public.artifacts a where a.kind = 'doc' and ` + mixHasVersion},
	"PATCH /api/v1/comments/{id}": {hole: "id", what: "a comment a person or a session wrote", byKind: true,
		held: `select c.id::text, case when c.author->>'kind' in ('user', 'person') then c.author->>'id' else '' end,
			case when c.author->>'kind' = 'session' then c.author->>'id' else '' end, ''
			from public.comments c where c.deleted_at is null and c.author->>'kind' in ('user', 'person', 'session')`},
	"POST /api/v1/results/{id}/retract": {hole: "id", what: "a result a session recorded and nobody retracted", once: true,
		held: `select r.id::text, '', r.session, '' from public.check_results r where r.session <> ''
			and not exists (select 1 from public.check_result_retractions x where x.result_id = r.id)`,
		refused: `select r.id::text, '', r.session, '' from public.check_results r where r.session <> ''
			and exists (select 1 from public.check_result_retractions x where x.result_id = r.id)`},
	"POST /api/v1/asks/{id}/answer": {hole: "id", what: "an open question never edited", once: true,
		held: `select k.id::text, '', '', '' from public.asks k where k.state = 'open' and k.kind = 'question' and k.edited_at is null
			and (k.issue_key is null or exists (select 1 from public.issues i where i.key = k.issue_key and i.closed_at is null))`,
		refused: `select k.id::text, '', '', '' from public.asks k where k.state = 'answered' and k.kind = 'question'`},
	"POST /api/v1/issues/{key}/claim": {hole: "key", what: "an open issue no person holds", once: true,
		held:    `select i.key, '', '', '' from public.issues i where i.closed_at is null and coalesce(i.claimed_by->>'kind', '') not in ('user', 'person')`,
		refused: `select i.key, '', '', '' from public.issues i where i.closed_at is null and i.claimed_by->>'kind' in ('user', 'person')`},
	"PUT /api/v1/me/threads/{id}/read": {hole: "id", what: "a thread a person is in", noRefusal: true,
		held: `select t.thread_id::text, t.login, '', '' from public.user_threads t where t.dismissed_at is null`},
	"POST /api/v1/me/inbox/dismiss": {what: "an undismissed thread of a person", once: true,
		held: `select t.thread_id::text, t.login, '', t.version::text from public.user_threads t where t.dismissed_at is null`},
	"PUT /api/v1/issues/{key}/plans/{id}": {hole: "id", what: "a plan of an open issue", next: nextPlan,
		held: mixWorkflowNodes(workflowstore.KindPlan, "")},
	"PUT /api/v1/issues/{key}/steps/{id}": {hole: "id", what: "a step run of an open issue", next: nextStepRun, feeds: mixRatingRoute,
		held: mixWorkflowNodes(workflowstore.KindStep, ` and n.attributes ? 'task' and n.attributes ? 'generation'`)},
	mixRatingRoute: {hole: "id", what: "a retro of an open issue nobody rated", once: true, next: nextRating,
		held: mixWorkflowNodes(workflowstore.KindStep, ` and n.attributes->>'kind' = '`+workflowstore.StepKindRetro+`' and not n.attributes ? 'rating'`)},
}

const (
	mixRefusedTargetLimit = 5000
	mixRatingRoute        = "PUT /api/v1/issues/{key}/steps/{id}/rating"
)

func mixWorkflowNodes(kind, where string) string {
	return `select n.id::text, '', '', n.attributes::text from public.workflow_nodes n
		join public.issues i on i.key = n.attributes->>'issue' and i.closed_at is null
		where n.kind = '` + kind + `'` + where
}

func heldAttributes(t mixTarget) map[string]any {
	held := map[string]any{}
	_ = json.Unmarshal([]byte(t.extra), &held)
	return held
}

func mixRunID(id string, run int) string {
	sum := md5.Sum([]byte(id + ":run:" + strconv.Itoa(run)))
	h := hex.EncodeToString(sum[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func heldNumber(held map[string]any, name string) int {
	n, _ := held[name].(float64)
	return int(n)
}

func nextPlan(t mixTarget, uses int) mixTarget {
	held := heldAttributes(t)
	t.key, _ = held[workflowstore.AttributeIssue].(string)
	body := map[string]any{"generation": held[workflowstore.AttributeGeneration], "source": held[workflowstore.AttributeSource],
		"tasks": held[workflowstore.AttributeTasks]}
	switch {
	case t.refused:
		body["generation"] = 0
	case held[workflowstore.AttributeSource] == workflowstore.PlanSourceOwner:
		body["artifact_id"] = held[workflowstore.AttributeArtifactID]
		body["version"] = heldNumber(held, workflowstore.AttributeVersion) + 1 + uses
	default:
		t.id = mixRunID(t.id, uses)
		body["generation"] = heldNumber(held, workflowstore.AttributeGeneration) + 1 + uses
	}
	t.body = body
	return t
}

func nextStepRun(t mixTarget, uses int) mixTarget {
	held := heldAttributes(t)
	t.key, _ = held[workflowstore.AttributeIssue].(string)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if t.refused {
		t.body = map[string]any{"result": "unfinished", "ended_at": now}
		return t
	}
	if _, ended := held[workflowstore.AttributeResult]; !ended {
		if uses == 0 {
			t.body = map[string]any{"result": workflowstore.ResultPassed, "ended_at": now}
			return t
		}
		uses--
	}
	body := map[string]any{}
	for _, name := range []string{workflowstore.AttributeTask, workflowstore.AttributeStep, workflowstore.AttributeKind,
		workflowstore.AttributeRole, workflowstore.AttributeType, workflowstore.AttributeAgent, workflowstore.AttributeGeneration} {
		if v, ok := held[name]; ok {
			body[name] = v
		}
	}
	t.id = mixRunID(t.id, uses/2)
	if uses%2 == 0 {
		body["started_at"] = now
	} else {
		body["result"], body["ended_at"] = workflowstore.ResultPassed, now
		if held[workflowstore.AttributeKind] == workflowstore.StepKindRetro {
			t.fed = &mixTarget{id: t.id, extra: t.extra}
		}
	}
	t.body = body
	return t
}

func nextRating(t mixTarget, uses int) mixTarget {
	held := heldAttributes(t)
	t.key, _ = held[workflowstore.AttributeIssue].(string)
	t.body = map[string]any{"rating": 3}
	if t.refused {
		t.body["rating"] = 0
	}
	return t
}

type mixTargetPool struct {
	mu            sync.Mutex
	held, refused []mixTarget
	byID          map[string]int
	used          map[string]bool
	uses          map[string]int
}

func (p *mixTargetPool) add(t mixTarget) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, held := p.byID[t.id]; held {
		return
	}
	p.byID[t.id] = len(p.held)
	p.held = append(p.held, t)
}

func (p *mixTargetPool) usable(t mixTarget, spec mixTargetSpec, person bool) bool {
	return (!spec.once || !p.used[t.id]) && (!spec.byKind || (t.person != "") == person)
}

func (p *mixTargetPool) pick(r *rand.Rand, spec mixTargetSpec, person bool) (mixTarget, bool) {
	for range 64 {
		if t := p.held[r.IntN(len(p.held))]; p.usable(t, spec, person) {
			return t, true
		}
	}
	for _, t := range p.held {
		if p.usable(t, spec, person) {
			return t, true
		}
	}
	return mixTarget{}, false
}

func (p *mixTargetPool) refusal(r *rand.Rand) mixTarget {
	if len(p.refused) > 0 {
		return p.refused[r.IntN(len(p.refused))]
	}
	t := p.held[r.IntN(len(p.held))]
	return mixTarget{id: t.id, extra: t.extra, refused: true}
}

func refusedShare(r *mixRoute) float64 {
	if r == nil {
		return 0
	}
	var total float64
	for _, n := range r.Statuses {
		total += n
	}
	if total <= 0 {
		return 0
	}
	return r.Statuses["4xx"] / total
}

func entryCorrelationOf(method, route string) mixCorrelation {
	if _, ok := mixTargetSpecs[method+" "+route]; ok {
		return correlateTarget
	}
	return mixCorrelationOf(route, mixReadQueries[method+" "+route])
}

func (req *mixRequest) actAs(t *mixTarget) {
	switch {
	case t == nil || t.refused:
	case t.person != "":
		req.caller, req.who, req.reader = mixPersonKind, who{person: t.person}, t.person
		req.credential, req.anonymous, req.conditional = "", false, false
	case t.session != "" && (t.bound || req.caller != mixPersonKind):
		req.caller, req.credential = accesslog.KindSession, accesslog.KindSharedToken
	}
}

func (d *mixDrawer) correlateTarget(r *rand.Rand, e *mixEntry, person bool) (*mixTarget, map[string]string, map[string]string, int, string) {
	s := d.s
	mount := e.Method + " " + e.Route
	spec := mixTargetSpecs[mount]
	src, pooled := "", true
	for _, h := range s.holes[e.Name] {
		if h.hole == spec.hole {
			src, pooled = h.draw(r)
		}
	}
	drawn := func(t mixTarget, source string, remapped int) (*mixTarget, map[string]string, map[string]string, int, string) {
		vals, srcs := map[string]string{}, map[string]string{}
		if spec.hole != "" {
			vals[spec.hole], srcs[spec.hole] = t.id, source
		}
		issueKey := t.key
		if spec.hole == "key" {
			issueKey = t.id
		}
		if t.key != "" {
			vals["key"], srcs["key"] = t.key, t.key
		}
		return &t, vals, srcs, remapped, issueKey
	}
	advance := func(t mixTarget, pool *mixTargetPool) mixTarget {
		if spec.next == nil {
			return t
		}
		held := t.id
		t = spec.next(t, pool.uses[held])
		pool.uses[held]++
		if fed, feeds := t.fed, s.pools.targets[spec.feeds]; fed != nil && feeds != nil {
			t.landed = func() { feeds.add(*fed) }
		}
		return t
	}
	pool := s.pools.targets[mount]
	if s.pools.dry || pool == nil {
		t := mixTarget{id: d.replicate(r, spec, src)}
		if t.id == "" && spec.hole == "key" {
			t.id = s.sourceKey(r)
		}
		return drawn(t, src, 0)
	}
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if !spec.noRefusal && (spec.refused == "" || len(pool.refused) > 0) && r.Float64() < refusedShare(e.source) {
		return drawn(advance(pool.refusal(r), pool), src, 0)
	}
	remapped := 0
	var t mixTarget
	found := false
	if !pooled && src != "" {
		if i, ok := pool.byID[d.replicate(r, spec, src)]; ok && pool.usable(pool.held[i], spec, person) {
			t, found = pool.held[i], true
		}
	}
	if !found {
		if t, found = pool.pick(r, spec, person); !found {
			t = pool.held[r.IntN(len(pool.held))]
		}
		if !pooled {
			remapped++
		}
	}
	if spec.once {
		pool.used[t.id] = true
	}
	t.bound = spec.byKind
	return drawn(advance(t, pool), cmp.Or(src, t.id), remapped)
}

func (d *mixDrawer) replicate(r *rand.Rand, spec mixTargetSpec, src string) string {
	if src == "" {
		return ""
	}
	if spec.hole == "key" {
		key, _ := d.s.replicaKey(src, r)
		return key
	}
	return copyReplicaID(src, d.s.drawReplica(r))
}

func mixTargetTop(s *mixSetup, e *mixEntry, spec mixTargetSpec) []string {
	var out []string
	for _, kw := range holeSpread(e.source.Keys, spec.hole).Top {
		if spec.hole == "key" {
			project, number, err := splitIssueKey(kw.Key)
			if span := s.spans[project]; err == nil && span > 0 && number <= span {
				for replica := range max(1, s.copy.Multiple) {
					out = append(out, project+"-"+strconv.Itoa(number+replica*span))
				}
			}
			continue
		}
		for replica := range max(1, s.copy.Multiple) {
			out = append(out, copyReplicaID(kw.Key, replica))
		}
	}
	return out
}

func loadMixTargets(ctx context.Context, conn *pgx.Conn, p *mixPools, s *mixSetup) error {
	for _, e := range s.entries {
		mount := e.Method + " " + e.Route
		spec, ok := mixTargetSpecs[mount]
		if !ok || p.targets[mount] != nil {
			continue
		}
		top := mixTargetTop(s, e, spec)
		pool := &mixTargetPool{byID: map[string]int{}, used: map[string]bool{}, uses: map[string]int{}}
		var err error
		if pool.held, err = readMixTargets(ctx, conn, spec.held, top, mixPoolLimit); err != nil {
			return fmt.Errorf("%s: %w", mount, err)
		}
		if len(pool.held) == 0 {
			continue
		}
		for i, t := range pool.held {
			if _, seen := pool.byID[t.id]; !seen {
				pool.byID[t.id] = i
			}
		}
		if spec.refused != "" {
			if pool.refused, err = readMixTargets(ctx, conn, spec.refused, nil, mixRefusedTargetLimit); err != nil {
				return fmt.Errorf("%s: %w", mount, err)
			}
			for i := range pool.refused {
				pool.refused[i].refused = true
			}
		}
		p.targets[mount] = pool
	}
	return nil
}

func readMixTargets(ctx context.Context, conn *pgx.Conn, query string, top []string, limit int) ([]mixTarget, error) {
	rows, err := conn.Query(ctx, `select t.id, t.person, t.session, t.extra from (`+query+`) t(id, person, session, extra)
		order by (t.id = any($1)) desc, md5(t.id) limit $2`, top, limit)
	if err != nil {
		return nil, err
	}
	var out []mixTarget
	var t mixTarget
	_, err = pgx.ForEachRow(rows, []any{&t.id, &t.person, &t.session, &t.extra}, func() error {
		out = append(out, t)
		return nil
	})
	return out, err
}

const (
	mixSpecRoute     = "POST /api/v1/issues"
	mixSpecPoolLimit = 2000
)

func loadMixSpecs(ctx context.Context, conn *pgx.Conn, p *mixPools, s *mixSetup) error {
	if !slices.ContainsFunc(s.entries, func(e *mixEntry) bool { return e.Method+" "+e.Route == mixSpecRoute }) {
		return nil
	}
	form, err := versionForm(ctx, conn)
	if err != nil {
		return err
	}
	rows, err := conn.Query(ctx, `select coalesce(`+form.TextOf("v")+`, '') from public.artifacts a
		join public.issues i on i.key = a.issue_key and i.closed_at is not null
		cross join lateral (select v.* from public.artifact_versions v where v.artifact_id = a.id and `+form.IsDocument("v")+`
			order by v.number limit 1) v
		where a.is_primary and a.kind = 'doc' and `+mixSourceIssue("a.issue_key", 2)+`
		order by md5(a.id::text) limit $1`, mixSpecPoolLimit, s.spans)
	if err != nil {
		return err
	}
	var text string
	_, err = pgx.ForEachRow(rows, []any{&text}, func() error {
		if text != "" && len(text) <= mixMarkdownMax {
			p.specs = append(p.specs, text)
		}
		return nil
	})
	p.specNext = new(atomic.Uint64)
	return err
}
