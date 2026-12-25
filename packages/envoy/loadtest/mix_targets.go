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
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

type mixTarget struct {
	id      string
	key     string
	person  string
	session string
	extra   string
	source  string
	replica int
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
	mixOpenIssueDocument = `a.issue_key is not null and exists (select 1 from public.issues i where i.key = a.issue_key and i.closed_at is null)`
	mixPlanDocument      = `coalesce(a.role = 'plan' or (a.role is null and a.slug = 'plan-md'), false)`
	mixNewestNumber      = `(select max(v.number) from public.artifact_versions v where v.artifact_id = a.id)`
	mixNewestVersion     = mixNewestNumber + `::text`
	mixHasVersion        = `exists (select 1 from public.artifact_versions v where v.artifact_id = a.id)`
	mixApprovedAtNewest  = `exists (select 1 from (select kind, state, version from public.artifact_reviews
			where artifact_id = a.id and ` + docs.CurrentReviewAuthoritySQL + ` order by ` + docs.ReviewOrder + ` limit 1) newest
		where newest.kind = '` + docs.ReviewKindPerson + `' and newest.state = 'approved' and newest.version = ` + mixNewestNumber + `)`
	mixOpenApprovalAsk = `exists (select 1 from (select a.id::text as artifact) document, public.asks a
		where a.kind = 'approval' and a.state = 'open' and ` + docs.ApprovalDocumentsJSONPath + ` ? document.artifact)`
)

var (
	mixLiveDocument         = liveDocumentSQL("a") + ` and a.session_id is null`
	mixVerificationDocument = `coalesce(a.role = '` + model.ArtifactRoleVerification + `' or (a.role is null and a.slug = '` +
		model.RoleDocumentSlugs[model.ArtifactRoleVerification] + `'), false)`
	mixRecordedChecks = `select r.issue_key, '', '', jsonb_agg(jsonb_build_object('check', r.check_block_id, 'commit', r.commit_sha,
			'negative_control', r.negative_control, 'verdict', r.verdict, 'failed', r.failed, 'skipped', r.skipped,
			'excluded', r.excluded) order by r.created_at, r.id)::text
		from public.check_results r join public.artifacts a on a.id = r.check_artifact_id
		where r.session <> '' and ` + mixVerificationDocument + ` and ` + mixLiveDocument + `
			and exists (select 1 from public.document_blocks d where d.artifact_id = a.id and d.block_id = r.check_block_id and d.type = 'check')
			and not exists (select 1 from public.issues i where i.key in (r.issue_key, r.check_issue_key) and i.closed_at is not null)
		group by r.issue_key`
	mixResultSpec = mixTargetSpec{hole: "key", what: "an open issue with a check of a Verification document a session's result recorded",
		next: nextResult, held: mixRecordedChecks}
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
	"POST /api/v1/artifacts/{id}/approval-requests": {hole: "id", once: true,
		what: "a document of an open issue other than its plan that no person approved at its newest version and no open approval request names",
		held: `select a.id::text, '', '', '' from public.artifacts a where ` + mixLiveDocument + `
			and ` + mixOpenIssueDocument + ` and not ` + mixPlanDocument + ` and ` + mixHasVersion + `
			and not ` + mixApprovedAtNewest + ` and not ` + mixOpenApprovalAsk,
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
	mixResultRoute:              mixResultSpec,
	mixResultRoute + "/dry-run": mixResultSpec,
	"PUT /api/v1/issues/{key}/role-holders": {hole: "key", what: "an open issue", next: nextRoleHolders,
		held: `select i.key, '', '', coalesce((select jsonb_object_agg(h.role, h.session) from public.issue_role_holders h where h.issue_key = i.key), '{}')::text
			from public.issues i where i.closed_at is null`},
	"PUT /api/v1/issues/{key}/design-gates": {hole: "key", what: "an open issue with a spec", next: nextDesignGates,
		held: `select i.key, '', '', jsonb_build_object('spec', a.id::text, 'holds', coalesce(g.holds, false))::text
			from public.issues i join public.artifacts a on a.issue_key = i.key and a.is_primary and ` + mixLiveDocument + `
			left join public.design_gates g on g.issue = i.key and g.step = '` + model.GatedStepSpec + `'
			where i.closed_at is null`},
}

const (
	mixRefusedTargetLimit = 5000
	mixRatingRoute        = "PUT /api/v1/issues/{key}/steps/{id}/rating"
	mixResultRoute        = "POST /api/v1/issues/{key}/results"
	mixNoCheck            = "lgm-no-such-check"
	mixNoGatedStep        = "design"
	mixNoIssueRole        = "controller"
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
			t.fed = &mixTarget{id: t.id, extra: t.extra, replica: t.replica}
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

// nextResult is the evidence a session's result of the issue recorded for one of its checks, the
// checks taken in turn: the check, the commit, the verdict, the counts of a fail and the negative
// control a before_merge pass needs.
func nextResult(t mixTarget, uses int) mixTarget {
	var checks []map[string]any
	_ = json.Unmarshal([]byte(t.extra), &checks)
	if len(checks) == 0 {
		return t
	}
	recorded := checks[uses%len(checks)]
	body := map[string]any{"check": recorded["check"], "commit": recorded["commit"], "verdict": recorded["verdict"]}
	for _, count := range []string{"failed", "skipped", "excluded"} {
		if n := heldNumber(recorded, count); n > 0 {
			body[count] = n
		}
	}
	if control, _ := recorded["negative_control"].(string); control != "" {
		body["negative_control"] = control
	}
	if t.refused {
		body["check"] = mixNoCheck
	}
	t.body = body
	return t
}

// nextRoleHolders is the issue's holder set with a new session in one role, the roles taken in
// turn, as the daemon publishes the set once a new claim holds a role: each write names a set
// that differs from the one before it.
func nextRoleHolders(t mixTarget, uses int) mixTarget {
	held := heldAttributes(t)
	role := legionclaim.Roles[uses%len(legionclaim.Roles)]
	held[role] = mixRunID(t.id+":"+role, uses)
	holders := make([]map[string]any, 0, len(held)+1)
	for _, name := range legionclaim.Roles {
		if session, ok := held[name].(string); ok {
			holders = append(holders, map[string]any{"role": name, "session": session})
		}
	}
	if t.refused {
		holders = append(holders, map[string]any{"role": mixNoIssueRole, "session": held[role]})
	}
	t.body = map[string]any{"holders": holders}
	return t
}

// nextDesignGates is the gate of the issue's spec with the other verdict than the write before
// it, the first the other of the verdict the copy holds.
func nextDesignGates(t mixTarget, uses int) mixTarget {
	held := heldAttributes(t)
	holds, _ := held["holds"].(bool)
	step := model.GatedStepSpec
	if t.refused {
		step = mixNoGatedStep
	}
	t.body = map[string]any{"gates": []any{map[string]any{"step": step, "artifact_id": held["spec"], "holds": holds == (uses%2 == 1)}}}
	return t
}

type mixReplicaOf struct {
	source  string
	replica int
}

// mixSources are a pool's items of replica 0 in the order a route's recorded spread takes them.
// A recorded item the copy holds is itself; one it lacks (a seed's copy holds none of the day's)
// has an item no recorded one names stand in for it, so its weight stays on one item; and the
// rest of the day's spread falls on as many more items as the day named beside its top ones.
type mixSources struct {
	list  []string
	stand map[string]string
	tail  []string
}

func (src *mixSources) spread(spread mixKeySpread) {
	held := make(map[string]bool, len(src.list))
	for _, id := range src.list {
		held[id] = true
	}
	named := map[string]bool{}
	for _, kw := range spread.Top {
		named[kw.Key] = true
	}
	var others []string
	for _, id := range src.list {
		if !named[id] {
			others = append(others, id)
		}
	}
	src.stand = map[string]string{}
	next := 0
	for _, kw := range spread.Top {
		if held[kw.Key] || len(others) == 0 {
			continue
		}
		src.stand[kw.Key] = others[next%len(others)]
		next++
	}
	if rest := spreadRest(spread); rest > 0 && len(others) > 0 {
		from := next
		if from >= len(others) {
			from = 0
		}
		src.tail = others[from:min(len(others), from+rest)]
	}
}

type mixTargetPool struct {
	mu            sync.Mutex
	held, refused []mixTarget
	byID          map[string]int
	replicas      map[mixReplicaOf]int
	sources       mixSources
	named         map[string]bool
	perReplica    bool
	unused        map[int]int
	unusedAll     int
	used          map[string]bool
	uses          map[string]int
	read          func(ctx context.Context, conn *pgx.Conn) ([]mixTarget, error)
	exhausted     bool
}

func newMixTargetPool(perReplica bool, read func(ctx context.Context, conn *pgx.Conn) ([]mixTarget, error)) *mixTargetPool {
	return &mixTargetPool{byID: map[string]int{}, replicas: map[mixReplicaOf]int{}, named: map[string]bool{}, perReplica: perReplica,
		unused: map[int]int{}, used: map[string]bool{}, uses: map[string]int{}, read: read}
}

// hold takes a row into the pool under its source and replica, and answers whether the pool held
// no row of its id before.
func (p *mixTargetPool) hold(t mixTarget) bool {
	i, held := p.byID[t.id]
	if !held {
		i = len(p.held)
		p.byID[t.id] = i
		p.held = append(p.held, t)
		p.unused[t.replica]++
		p.unusedAll++
	}
	if _, ok := p.replicas[mixReplicaOf{t.source, t.replica}]; !ok {
		p.replicas[mixReplicaOf{t.source, t.replica}] = i
	}
	if !p.named[t.source] {
		p.named[t.source] = true
		p.sources.list = append(p.sources.list, t.source)
	}
	return !held
}

func (p *mixTargetPool) add(t mixTarget) {
	p.mu.Lock()
	defer p.mu.Unlock()
	t.source = t.id
	p.hold(t)
}

func (p *mixTargetPool) spend(t mixTarget) {
	if p.used[t.id] {
		return
	}
	p.used[t.id] = true
	p.unused[p.held[p.byID[t.id]].replica]--
	p.unusedAll--
}

func (p *mixTargetPool) wanted() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exhausted
}

func (p *mixTargetPool) refill(rows []mixTarget) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.exhausted = false
	added := 0
	for _, t := range rows {
		if p.hold(t) {
			added++
		}
	}
	return added
}

func (p *mixTargetPool) usable(t mixTarget, spec mixTargetSpec, person bool) bool {
	return (!spec.once || !p.used[t.id]) && (!spec.byKind || (t.person != "") == person)
}

// take draws the row a write lands on: replica's row of the item the drawn source names, or of its
// stand-in. Where that row is spent or of the other kind of writer, another item's row of the
// replica, and with no replica pinned any replica's. A once-only pool with no such row left takes
// none and asks for a refill (refillTargets): it reuses no spent row. Every other pool takes a row
// of the other kind of writer before none.
func (p *mixTargetPool) take(r *rand.Rand, spec mixTargetSpec, src string, pooled bool, replica int, person, pinned bool) (mixTarget, bool, bool) {
	source, remapped := src, false
	if stand, ok := p.sources.stand[src]; ok && !pooled {
		source, remapped = stand, true
	}
	if spec.once && (p.unusedAll == 0 || (pinned && p.perReplica && p.unused[replica] == 0)) {
		p.exhausted = true
		return mixTarget{}, remapped, false
	}
	usable := func(t mixTarget) bool { return p.usable(t, spec, person) }
	if i, ok := p.replicas[mixReplicaOf{source, replica}]; ok && usable(p.held[i]) {
		return p.held[i], remapped, true
	}
	remapped = remapped || (!pooled && src != "")
	fits := []func(mixTarget) bool{usable}
	if !spec.once {
		fits = append(fits, func(mixTarget) bool { return true })
	}
	for _, fit := range fits {
		if t, ok := p.anyOf(r, replica, fit); ok {
			return t, remapped, true
		}
		if pinned {
			continue
		}
		if t, ok := p.anyHeld(r, fit); ok {
			return t, remapped, true
		}
	}
	p.exhausted = true
	return mixTarget{}, remapped, false
}

func (p *mixTargetPool) anyOf(r *rand.Rand, replica int, fit func(mixTarget) bool) (mixTarget, bool) {
	list := p.sources.list
	at := func(source string) (mixTarget, bool) {
		i, ok := p.replicas[mixReplicaOf{source, replica}]
		return p.heldAt(i, ok && fit(p.held[i]))
	}
	for range min(64, len(list)) {
		if t, ok := at(list[r.IntN(len(list))]); ok {
			return t, true
		}
	}
	for _, source := range list {
		if t, ok := at(source); ok {
			return t, true
		}
	}
	return mixTarget{}, false
}

func (p *mixTargetPool) anyHeld(r *rand.Rand, fit func(mixTarget) bool) (mixTarget, bool) {
	for range min(64, len(p.held)) {
		if t := p.held[r.IntN(len(p.held))]; fit(t) {
			return t, true
		}
	}
	for _, t := range p.held {
		if fit(t) {
			return t, true
		}
	}
	return mixTarget{}, false
}

func (p *mixTargetPool) heldAt(i int, ok bool) (mixTarget, bool) {
	if !ok {
		return mixTarget{}, false
	}
	return p.held[i], true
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

// actAs sends a write as the writer its item holds: a person's comment as that person, a
// session's under a credential that carries the session its body names. A broker token proves a
// session of its own and a person's sign-in names none, so such a caller's edit goes on the
// shared token; every other credential stays the one the day's line named.
func (req *mixRequest) actAs(t *mixTarget) {
	switch {
	case t == nil || t.refused:
	case t.person != "":
		req.caller, req.who, req.reader = mixPersonKind, who{person: t.person}, t.person
		req.credential, req.anonymous, req.conditional = "", false, false
	case t.session != "" && (t.bound || req.caller != mixPersonKind):
		if req.caller == mixPersonKind || req.credential == accesslog.KindBrokerToken {
			req.who, req.conditional, req.credential = who{}, false, accesslog.KindSharedToken
		}
		req.caller = accesslog.KindSession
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
		if src == "" && spec.hole == "key" {
			src = s.sourceKey(r)
		}
		t := mixTarget{id: d.replicate(r, spec, src)}
		return drawn(t, src, 0)
	}
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if !spec.noRefusal && (spec.refused == "" || len(pool.refused) > 0) && r.Float64() < refusedShare(e.source) {
		return drawn(advance(pool.refusal(r), pool), src, 0)
	}
	t, remapped, ok := pool.take(r, spec, src, pooled, s.drawReplica(r), person, s.pin > 0)
	if !ok {
		return nil, nil, nil, 0, ""
	}
	if spec.once {
		pool.spend(t)
	}
	t.bound = spec.byKind
	n := 0
	if remapped {
		n = 1
	}
	return drawn(advance(t, pool), cmp.Or(src, t.source), n)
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

// mixReplicaForm is how a pool's items repeat across the copy's replicas: an issue key's replica
// k is its number plus k spans, a replicated table's id the copy's uid of it, and any other row is
// every replica's.
type mixReplicaForm struct {
	multiple   int
	key        bool
	replicated bool
	spans      map[string]int
}

func mixReplicaFormOf(s *mixSetup, route, hole string) mixReplicaForm {
	f := mixReplicaForm{multiple: max(1, s.copy.Multiple), spans: s.spans}
	switch hole {
	case "":
	case "key":
		f.key = true
	default:
		_, table := holeResolver(route, hole)
		how, _ := table.held()
		f.replicated = how == mixIDReplicated
	}
	return f
}

func mixTargetTop(s *mixSetup, spread mixKeySpread, hole string) []string {
	var out []string
	for _, kw := range spread.Top {
		if hole == "key" {
			project, number, err := splitIssueKey(kw.Key)
			if span := s.spans[project]; err != nil || span == 0 || number > span {
				continue
			}
		}
		out = append(out, kw.Key)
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
		pool, err := loadMixTargetPool(ctx, conn, s, e, spec.hole, spec.held)
		if err != nil || pool == nil {
			if err != nil {
				return fmt.Errorf("%s: %w", mount, err)
			}
			continue
		}
		if spec.refused != "" {
			if pool.refused, err = readMixRefusals(ctx, conn, spec.refused); err != nil {
				return fmt.Errorf("%s: %w", mount, err)
			}
		}
		p.targets[mount] = pool
	}
	return nil
}

// loadMixTargetPool reads the items of held, each source of replica 0 with its row in every
// replica, the day's recorded items first; nil where the copy holds none.
func loadMixTargetPool(ctx context.Context, conn *pgx.Conn, s *mixSetup, e *mixEntry, hole, held string) (*mixTargetPool, error) {
	spread := holeSpread(e.source.Keys, hole)
	form := mixReplicaFormOf(s, e.Route, hole)
	top := mixTargetTop(s, spread, hole)
	read := func(ctx context.Context, conn *pgx.Conn) ([]mixTarget, error) {
		return readMixTargets(ctx, conn, held, top, mixPoolLimit, form)
	}
	rows, err := read(ctx, conn)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	pool := newMixTargetPool(form.key || form.replicated, read)
	for _, t := range rows {
		pool.hold(t)
	}
	pool.sources.spread(spread)
	return pool, nil
}

func readMixTargets(ctx context.Context, conn *pgx.Conn, held string, top []string, limit int, f mixReplicaForm) ([]mixTarget, error) {
	source, replica := "true", "s.id"
	args := []any{top, max(1, limit/f.multiple), f.multiple}
	switch {
	case f.key:
		source = `split_part(h.id, '-', 2) ~ '^[0-9]+$' and split_part(h.id, '-', 2)::bigint <= ($4::jsonb ->> split_part(h.id, '-', 1))::bigint`
		replica = `split_part(s.id, '-', 1) || '-' || (split_part(s.id, '-', 2)::bigint + r.k * ($4::jsonb ->> split_part(s.id, '-', 1))::bigint)`
		args = append(args, f.spans)
	case f.replicated && f.multiple > 1:
		source = `exists (select 1 from h twin where twin.id = md5(h.id || ':1')::uuid::text)`
		replica = `case when r.k = 0 then s.id else md5(s.id || ':' || r.k)::uuid::text end`
	}
	rows, err := conn.Query(ctx, `with h as materialized (select t.id, t.person, t.session, t.extra from (`+held+`) t(id, person, session, extra)),
		s as (select h.id, row_number() over (order by (h.id = any($1)) desc, md5(h.id)) o from h where `+source+` order by o limit $2)
		select h.id, h.person, h.session, h.extra, s.id, r.k from s cross join generate_series(0, $3::integer - 1) r(k)
		join h on h.id = `+replica+` order by s.o, r.k`, args...)
	if err != nil {
		return nil, err
	}
	var out []mixTarget
	var t mixTarget
	_, err = pgx.ForEachRow(rows, []any{&t.id, &t.person, &t.session, &t.extra, &t.source, &t.replica}, func() error {
		out = append(out, t)
		return nil
	})
	return out, err
}

func readMixRefusals(ctx context.Context, conn *pgx.Conn, query string) ([]mixTarget, error) {
	rows, err := conn.Query(ctx, `select t.id, t.person, t.session, t.extra from (`+query+`) t(id, person, session, extra)
		order by md5(t.id) limit $1`, mixRefusedTargetLimit)
	if err != nil {
		return nil, err
	}
	var out []mixTarget
	t := mixTarget{refused: true}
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
	rows, err := conn.Query(ctx, `select s.text from (select coalesce(`+form.TextOf("v")+`, '') text, md5(a.id::text) o from public.artifacts a
		join public.issues i on i.key = a.issue_key and i.closed_at is not null
		cross join lateral (select v.* from public.artifact_versions v where v.artifact_id = a.id and `+form.IsDocument("v")+`
			order by v.number limit 1) v
		where a.is_primary and a.kind = 'doc' and `+mixSourceIssue("a.issue_key", 2)+`) s
		where s.text <> '' group by s.text order by min(s.o) limit $1`, mixSpecPoolLimit, s.spans)
	if err != nil {
		return err
	}
	var text string
	_, err = pgx.ForEachRow(rows, []any{&text}, func() error {
		if len(text) <= mixMarkdownMax {
			p.specs = append(p.specs, text)
		}
		return nil
	})
	p.specNext = new(atomic.Uint64)
	if err != nil {
		return err
	}
	_, from, to := s.uploadWindow()
	var forced, creates int64
	if err := conn.QueryRow(ctx, `select count(*) filter (where force), count(*) from public.near_copy_checks
		where created_at >= $1 and created_at < $2`, from, to).Scan(&forced, &creates); err != nil {
		return err
	}
	if creates > 0 {
		p.forcedCreates = float64(forced) / float64(creates)
	}
	return nil
}
