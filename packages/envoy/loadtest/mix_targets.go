package main

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

type mixTargetSpec struct {
	hole           string
	owns           string
	what           string
	writeKind      string
	byKind         bool
	once           bool
	noRefusal      bool
	held           string
	heldWithin     func(from, to time.Time) string
	refused        string
	needsProof     string
	decode         func(t *mixTarget, extra string) error
	next           func(t mixTarget, uses int, nonce int64) mixTarget
	feeds          string
	writerUnproven bool
	personalToken  bool
	caller         string
	writerBound    bool
	person         string
	sole           bool
	anyWriter      bool
	overridden     bool
	project        bool
	fit            func(t mixTarget) bool
	authored       bool

	refusesOnceTaken bool
}

const (
	mixOpenIssueDocument = `a.issue_key is not null and exists (select 1 from public.issues i where i.key = a.issue_key and i.closed_at is null)`
	mixNewestNumber      = `(select max(v.number) from public.artifact_versions v where v.artifact_id = a.id)`
	mixNewestVersion     = mixNewestNumber + `::text`
	mixHasVersion        = `exists (select 1 from public.artifact_versions v where v.artifact_id = a.id)`
	mixApprovedAtNewest  = `exists (select 1 from (select kind, state, version from public.artifact_reviews
			where artifact_id = a.id and ` + docs.CurrentReviewAuthoritySQL + ` order by ` + docs.ReviewOrder + ` limit 1) newest
		where newest.kind = '` + docs.ReviewKindPerson + `' and newest.state = 'approved' and newest.version = ` + mixNewestNumber + `)`
	// The planner expects a thousand documents of each request, too many to hash, and would read
	// all requests again for each document; distinct brings its estimate down to a size it hashes.
	mixOpenApprovalAsk = `a.id::text in (select distinct document #>> '{}' from public.asks k, jsonb_path_query(k.approval, '$.documents[*].artifact_id') document
		where k.kind = 'approval' and k.state = 'open')`
)

var (
	mixSharedTokenViewer    = access.ResolveArgumentSQL("'" + sharedTokenCredential + "'")
	mixSharedTokenIssue     = `i.project_key in ` + mixReadable + ` and ` + outsideProbeProjects("i.project_key")
	mixSharedTokenAsk       = mixSharedTokenItem("k")
	mixSharedTokenComment   = mixSharedTokenItem("c")
	mixSharedTokenResult    = mixIssueReadable("r.issue_key") + ` and ` + outsideProbeProjects("split_part(r.issue_key, '-', 1)") + ` and (r.check_issue_key is null or ` + mixIssueReadable("r.check_issue_key") + `)`
	mixLiveDocument         = mixVisibleDocument("a")
	mixNodesOpenIssue       = mixLookUp("issues", "i", `i.key = n.attributes->>'issue' and i.closed_at is null and `+mixSharedTokenIssue)
	mixPlanDocument         = mixRoleDocument("plan")
	mixVerificationDocument = mixRoleDocument("verification")
	mixRecordedChecks       = `select r.issue_key, '', '', jsonb_agg(jsonb_build_object('check', r.check_block_id, 'issue', checked.owner, 'document', checked.slug,
			'commit', r.commit_sha, 'negative_control', r.negative_control, 'verdict', r.verdict, 'failed', r.failed, 'skipped', r.skipped,
			'excluded', r.excluded) order by r.created_at, r.id)::text
		from (select r.issue_key, r.check_artifact_id, r.check_issue_key, a.issue_key as owner, a.slug
			from (select distinct issue_key, check_artifact_id, check_issue_key from public.check_results where session <> '') r
			join public.artifacts a on a.id = r.check_artifact_id
			where not exists (select 1 from public.issues i where i.key in (r.issue_key, r.check_issue_key) and i.closed_at is not null)
				and ` + mixVerificationDocument + ` and ` + mixLiveDocument + ` and ` + mixSharedTokenResult + `
				and (a.issue_key = r.issue_key or a.issue_key in (select unnest(` + refs.IssueAncestorsTerm(`(select parent_key from public.issues where key = r.issue_key)`) + `)))
			offset 0) checked
		join public.check_results r on r.issue_key = checked.issue_key and r.check_artifact_id = checked.check_artifact_id
			and r.check_issue_key is not distinct from checked.check_issue_key
		where r.session <> ''
			and exists (select 1 from public.document_blocks d where d.artifact_id = r.check_artifact_id and d.block_id = r.check_block_id and d.type = 'check')
		group by r.issue_key`
	mixResultSpec = mixTargetSpec{hole: "key", what: "an open issue with a check of a Verification document a session's result recorded",
		next: nextResult, held: mixRecordedChecks, decode: decodeChecks}
)

func mixRoleDocument(role string) string {
	return `coalesce(a.role = '` + role + `' or (a.role is null and a.slug = '` + role + `-md'), false)`
}

func mixWithin(column string, from, to time.Time) string {
	quote := func(at time.Time) string { return "'" + at.UTC().Format(time.RFC3339Nano) + "'::timestamptz" }
	return column + ` >= ` + quote(from) + ` and ` + column + ` < ` + quote(to)
}

func mixLaterVersions(within string) string {
	return `exists (select 1 from public.artifact_versions v where v.artifact_id = a.id and v.number > 1` + within + `)`
}

func mixEditable(within string) string {
	return mixLiveDocument + `
			and (a.issue_key is null or ` + mixOpenIssueDocument + `)
			and ` + mixLaterVersions(within)
}

func mixEditedDocuments(within string) string {
	return `select a.id::text, '', '', '' from public.artifacts a where ` + mixEditable(within)
}

var mixTargetSpecs = map[string]mixTargetSpec{
	"POST /api/v1/artifacts/{id}/edits": {hole: "id", what: "a document of two versions or more whose owner is open and the shared token reads",
		held: mixEditedDocuments(""),
		heldWithin: func(from, to time.Time) string {
			return mixEditedDocuments(" and " + mixWithin("v.created_at", from, to))
		}},
	"POST /api/v1/artifacts/{id}/plan-reviews": {hole: "id", what: "a plan document of an open issue", decode: decodeVersion,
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
	"PUT /api/v1/me/documents/{id}/read": {hole: "id", what: "a document with a version", decode: decodeVersion,
		held: `select a.id::text, '', '', ` + mixNewestVersion + ` from public.artifacts a where ` + mixLiveDocument + ` and ` + mixHasVersion},
	"PATCH /api/v1/comments/{id}": {hole: "id", what: "a comment a person or a session wrote that the shared token reads", byKind: true, authored: true,
		held: `select c.id::text, case when c.author->>'kind' in ('user', 'person') then c.author->>'id' else '' end,
			case when c.author->>'kind' = 'session' then c.author->>'id' else '' end, ''
			from public.comments c where c.deleted_at is null and c.author->>'kind' in ('user', 'person', 'session') and ` + mixSharedTokenComment},
	"POST /api/v1/results/{id}/retract": {hole: "id", what: "a result a session recorded and nobody retracted that the shared token reads", once: true, authored: true,
		held: `select r.id::text, '', r.session, '' from public.check_results r where r.session <> ''
			and not exists (select 1 from public.check_result_retractions x where x.result_id = r.id) and ` + mixSharedTokenResult,
		refused: `select r.id::text, '', r.session, '' from public.check_results r where r.session <> ''
			and exists (select 1 from public.check_result_retractions x where x.result_id = r.id) and ` + mixSharedTokenResult},
	mixAnswerRoute: mixAnswerSpec,
	"POST /api/v1/issues/{key}/claim": {hole: "key", what: "an open issue no person holds that the shared token reads", once: true, sole: true, refusesOnceTaken: true,
		held: `select i.key, '', '', '' from public.issues i where i.closed_at is null and coalesce(i.claimed_by->>'kind', '') not in ('user', 'person')
			and ` + mixSharedTokenIssue,
		refused: mixPersonsClaims},
	"PUT /api/v1/me/threads/{id}/read": {hole: "id", what: "a thread a person is in", noRefusal: true,
		held: `select t.thread_id::text, t.login, '', '' from public.user_threads t where t.dismissed_at is null and ` + outsideProbeProjects("t.project_key")},
	"POST /api/v1/me/inbox/dismiss": {owns: "threads", what: "an undismissed thread of a person", once: true, decode: decodeVersion,
		held: `select t.thread_id::text, t.login, '', t.version::text from public.user_threads t where t.dismissed_at is null and ` + outsideProbeProjects("t.project_key")},
	"PUT /api/v1/issues/{key}/plans/{id}": {hole: "id", what: "a plan of an open issue the shared token reads", next: nextPlan, decode: decodeAttributes,
		held: mixWorkflowNodes(workflowstore.KindPlan, "")},
	"PUT /api/v1/issues/{key}/steps/{id}": {hole: "id", what: "a step run of an open issue the shared token reads", next: nextStepRun, feeds: mixRatingRoute,
		decode: decodeAttributes, held: mixWorkflowNodes(workflowstore.KindStep, ` and n.attributes ? 'task' and n.attributes ? 'generation'`)},
	mixRatingRoute: {hole: "id", what: "a retro of an open issue the shared token reads that nobody rated", once: true, next: nextRating,
		decode: decodeAttributes, held: mixWorkflowNodes(workflowstore.KindStep, ` and n.attributes->>'kind' = '`+workflowstore.StepKindRetro+`' and not n.attributes ? 'rating'`)},
	mixResultRoute:              mixResultSpec,
	mixResultRoute + "/dry-run": mixResultSpec,
	"PUT /api/v1/issues/{key}/role-holders": {hole: "key", what: "an open issue the shared token reads", next: nextRoleHolders, decode: decodeHolders,
		held: `select i.key, '', '', coalesce((select jsonb_object_agg(h.role, h.session) from public.issue_role_holders h where h.issue_key = i.key), '{}')::text
			from public.issues i where i.closed_at is null and ` + mixSharedTokenIssue,
		needsProof: mixNeedsProof},
	"PUT /api/v1/issues/{key}/design-gates": {hole: "key", what: "an open issue with a spec", next: nextDesignGates, decode: decodeGate,
		held: `select i.key, '', '', jsonb_build_object('spec', a.id::text, 'holds', coalesce(g.holds, false))::text
			from public.issues i join public.artifacts a on a.issue_key = i.key and a.is_primary and ` + mixLiveDocument + `
			left join public.design_gates g on g.issue = i.key and g.step = '` + mixGatedStepSpec + `'
			where i.closed_at is null`},
	"PUT /api/v2/issues/{key}/role-holder-session-set":                             mixRoleSessionSpec,
	"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}": mixAttestationSpec,
	"PUT /api/v1/issues/{key}/steps/{id}/commit-set":                               mixStepCommitsSpec,
	"DELETE /api/v1/issues/{key}/claim":                                            mixReleaseSpec,
	"POST /api/v1/projects/{key}/delivery-rank":                                    mixRankSpec,
	"PATCH /api/v1/asks/{id}":                                                      mixEditAskSpec,
	"POST /api/v1/asks/{id}/resolve":                                               mixResolveAskSpec,
}

const (
	mixRatingRoute   = "PUT /api/v1/issues/{key}/steps/{id}/rating"
	mixResultRoute   = "POST /api/v1/issues/{key}/results"
	mixNoCheck       = "lgm-no-such-check"
	mixGatedStepSpec = "spec"
	mixNoGatedStep   = "design"
	mixNoIssueRole   = "controller"
)

func mixWorkflowNodes(kind, where string) string {
	return `select n.id::text, '', '', n.attributes::text from public.workflow_nodes n` + mixNodesOpenIssue + `
		where n.kind = '` + kind + `'` + where
}

type mixRecordedCheck struct {
	Check           string `json:"check"`
	Issue           string `json:"issue"`
	Document        string `json:"document"`
	Commit          string `json:"commit"`
	NegativeControl string `json:"negative_control"`
	Verdict         string `json:"verdict"`
	Failed          int    `json:"failed"`
	Skipped         int    `json:"skipped"`
	Excluded        int    `json:"excluded"`
}

type mixHeldGate struct {
	Spec  string `json:"spec"`
	Holds bool   `json:"holds"`
}

func decodeVersion(t *mixTarget, extra string) error {
	version, err := strconv.ParseInt(extra, 10, 64)
	if err != nil {
		return fmt.Errorf("not a version number: %w", err)
	}
	t.version = version
	return nil
}

func decodeAttributes(t *mixTarget, extra string) error {
	if err := json.Unmarshal([]byte(extra), &t.attributes); err != nil {
		return fmt.Errorf("not a JSON object of a workflow record's attributes: %w", err)
	}
	issue, _ := t.attributes[workflowstore.AttributeIssue].(string)
	if issue == "" {
		return errors.New("no issue among the workflow record's attributes")
	}
	for _, name := range []string{workflowstore.AttributeGeneration, workflowstore.AttributeVersion} {
		if v, held := t.attributes[name]; held {
			if _, number := v.(float64); !number {
				return fmt.Errorf("the workflow record's %s %v is not a number", name, v)
			}
		}
	}
	t.key = issue
	return nil
}

func decodeChecks(t *mixTarget, extra string) error {
	if err := json.Unmarshal([]byte(extra), &t.checks); err != nil {
		return fmt.Errorf("not a JSON array of recorded checks: %w", err)
	}
	if len(t.checks) == 0 {
		return errors.New("no recorded check")
	}
	for _, c := range t.checks {
		if c.Check == "" || c.Commit == "" || c.Verdict == "" {
			return errors.New("a recorded check names no block, commit or verdict")
		}
	}
	return nil
}

func decodeHolders(t *mixTarget, extra string) error {
	if err := json.Unmarshal([]byte(extra), &t.holders); err != nil {
		return fmt.Errorf("not a JSON object of each role's session: %w", err)
	}
	return nil
}

func decodeGate(t *mixTarget, extra string) error {
	if err := json.Unmarshal([]byte(extra), &t.gate); err != nil {
		return fmt.Errorf("not a JSON object of a spec and its gate: %w", err)
	}
	if t.gate.Spec == "" {
		return errors.New("no spec")
	}
	return nil
}

func mixRunID(id string, nonce int64, run int) string {
	sum := md5.Sum([]byte(id + ":run:" + formatNonce(nonce) + ":" + strconv.Itoa(run)))
	h := hex.EncodeToString(sum[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func heldNumber(held map[string]any, name string) int {
	n, _ := held[name].(float64)
	return int(n)
}

func nextPlan(t mixTarget, uses int, nonce int64) mixTarget {
	held := t.attributes
	body := map[string]any{"generation": held[workflowstore.AttributeGeneration], "source": held[workflowstore.AttributeSource],
		"tasks": held[workflowstore.AttributeTasks]}
	switch {
	case t.refused:
		body["generation"] = 0
	case held[workflowstore.AttributeSource] == workflowstore.PlanSourceOwner:
		body["artifact_id"] = held[workflowstore.AttributeArtifactID]
		body["version"] = heldNumber(held, workflowstore.AttributeVersion) + 1 + uses
	default:
		t.id = copyReplicaID(mixRunID(t.source, nonce, uses), t.replica)
		body["generation"] = heldNumber(held, workflowstore.AttributeGeneration) + 1 + uses
	}
	t.body = body
	return t
}

func nextStepRun(t mixTarget, uses int, nonce int64) mixTarget {
	held := t.attributes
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
	body := stepIdentity(held)
	t.id = copyReplicaID(mixRunID(t.source, nonce, uses/2), t.replica)
	if uses%2 == 0 {
		body["started_at"] = now
	} else {
		body["result"], body["ended_at"] = workflowstore.ResultPassed, now
		if held[workflowstore.AttributeKind] == workflowstore.StepKindRetro {
			t.fed = &mixTarget{id: t.id, key: t.key, source: mixRunID(t.source, nonce, uses/2), attributes: t.attributes, replica: t.replica}
		}
	}
	t.body = body
	return t
}

func nextRating(t mixTarget, uses int, nonce int64) mixTarget {
	t.body = map[string]any{"rating": 3}
	if t.refused {
		t.body["rating"] = 0
	}
	return t
}

func nextResult(t mixTarget, uses int, nonce int64) mixTarget {
	recorded := t.checks[uses%len(t.checks)]
	check := recorded.Check
	if ref, ok := text.FormatBlockRef(text.Ref{Kind: "block", IssueKey: recorded.Issue, ID: recorded.Document, Block: recorded.Check}); ok {
		check = ref
	}
	body := map[string]any{"check": check, "commit": recorded.Commit, "verdict": recorded.Verdict}
	if recorded.Failed > 0 {
		body["failed"] = recorded.Failed
	}
	if recorded.Skipped > 0 {
		body["skipped"] = recorded.Skipped
	}
	if recorded.Excluded > 0 {
		body["excluded"] = recorded.Excluded
	}
	if recorded.NegativeControl != "" {
		body["negative_control"] = recorded.NegativeControl
	}
	if t.refused {
		body["check"] = mixNoCheck
	}
	t.body = body
	return t
}

func nextRoleHolders(t mixTarget, uses int, nonce int64) mixTarget {
	role := legionclaim.Roles[uses%len(legionclaim.Roles)]
	replacement := mixRunID(t.id+":"+role, nonce, uses)
	holders := make([]map[string]any, 0, len(t.holders)+2)
	for _, name := range legionclaim.Roles {
		session, ok := t.holders[name]
		if name == role {
			session, ok = replacement, true
		}
		if ok {
			holders = append(holders, map[string]any{"role": name, "session": session})
		}
	}
	if t.refused {
		holders = append(holders, map[string]any{"role": mixNoIssueRole, "session": replacement})
	}
	t.body = map[string]any{"holders": holders}
	return t
}

func nextDesignGates(t mixTarget, uses int, nonce int64) mixTarget {
	step := mixGatedStepSpec
	if t.refused {
		step = mixNoGatedStep
	}
	t.body = map[string]any{"gates": []any{map[string]any{"step": step, "artifact_id": t.gate.Spec, "holds": t.gate.Holds == (uses%2 == 1)}}}
	return t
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
	if mixWeighedWrites[method+" "+route] {
		return correlateWeighed
	}
	return mixCorrelationOf(route, mixReadQueries[method+" "+route])
}

func (s *mixSetup) callerSpec(spec mixTargetSpec, caller, credential string) (_ mixTargetSpec, person bool) {
	person = caller == mixPersonKind || caller == accesslog.KindToken
	spec.writerUnproven = !person && credential != accesslog.KindBrokerToken
	spec.personalToken = credential == accesslog.KindToken
	spec.caller = caller
	spec.writerBound = credential == accesslog.KindBrokerToken
	spec.noRefusal = spec.noRefusal || (spec.overridden && credential == accesslog.KindToken)
	if caller == accesslog.KindToken {
		spec.person = s.pools.personalOwner
	}
	return spec, person
}

// writtenByItsAuthor tells whether the mount changes an item that its author alone may change.
func writtenByItsAuthor(mount string) bool {
	spec := mixTargetSpecs[mount]
	return spec.authored && !spec.anyWriter
}

func (d *mixDrawer) correlateTarget(r *rand.Rand, e *mixEntry, req *mixRequest) (*mixTarget, map[string]string, map[string]string, int, string) {
	s := d.s
	mount := e.Method + " " + e.Route
	spec, person := s.callerSpec(mixTargetSpecs[mount], req.caller, req.credential)
	drawn := func(t mixTarget, source string, remapped int) (*mixTarget, map[string]string, map[string]string, int, string) {
		vals, srcs := map[string]string{}, map[string]string{}
		if spec.hole != "" {
			vals[spec.hole], srcs[spec.hole] = t.id, source
		}
		issueKey := t.key
		if spec.hole == "key" && !spec.project {
			issueKey = t.id
		}
		for hole, value := range t.path {
			vals[hole], srcs[hole] = value, value
		}
		if t.key != "" {
			vals["key"], srcs["key"] = t.key, t.key
		}
		return &t, vals, srcs, remapped, issueKey
	}
	pool := s.pools.targets[mount]
	if s.pools.dry || pool == nil {
		src, _, standIn := d.drawSource(r, e, pool, spec.hole)
		remapped := 0
		if standIn {
			remapped = 1
		}
		switch {
		case spec.project && s.spans[src] == 0:
			src = s.project(r)
		case src == "" && spec.hole == "key":
			src = s.sourceKey(r)
		}
		return drawn(mixTarget{id: d.replicate(r, spec, src)}, src, remapped)
	}
	kind := d.kindOf(r, mount, &spec, person)
	t, source, remapped, ok := d.drawPooled(r, e, pool, spec, person)
	if !ok {
		return nil, nil, nil, 0, ""
	}
	d.weigh(kind, &t)
	return drawn(t, source, remapped)
}

func (d *mixDrawer) replicate(r *rand.Rand, spec mixTargetSpec, src string) string {
	if src == "" || spec.project {
		return src
	}
	if spec.hole == "key" {
		key, _ := d.s.replicaKey(src, r)
		return key
	}
	return copyReplicaID(src, d.s.drawReplica(r))
}

func (s *mixSetup) targetSources() int { return max(1, mixPoolLimit/max(1, s.copy.Multiple)) }

func mixTargetReads(p *mixPools, s *mixSetup) []mixListRead {
	owners := map[string]string{}
	specOf := func(e *mixEntry) (spec mixTargetSpec, sources int, ok bool) {
		if e.correlation == correlateVersion {
			return mixVersionSpec, holeSpread(e.source.Keys, mixVersionSpec.hole).Distinct, true
		}
		spec, ok = mixTargetSpecs[e.Method+" "+e.Route]
		return spec, s.targetSources(), ok
	}
	mounts, entries := s.entriesByMount(func(e *mixEntry) bool {
		_, _, ok := specOf(e)
		return ok
	})
	var reads []mixListRead
	for _, mount := range mounts {
		reads = append(reads, mixListRead{"the targets of " + mount, func(ctx context.Context, conn *pgx.Conn) (func(), error) {
			for _, e := range entries[mount] {
				spec, sources, _ := specOf(e)
				pool, err := loadMixTargetPool(ctx, conn, p, s, e, spec, sources)
				if err != nil {
					return nil, fmt.Errorf("the targets of %s: %w", mount, err)
				}
				if pool == nil {
					continue
				}
				if spec.sole {
					pool.owners, pool.mount = owners, mount
				}
				return func() { p.targets[mount] = pool }, nil
			}
			return nil, nil
		}})
	}
	return reads
}

const (
	mixSpecRoute     = "POST /api/v1/issues"
	mixSpecPoolLimit = 2000
)

func loadMixSpecs(ctx context.Context, conn *pgx.Conn, p *mixPools, s *mixSetup) error {
	done := s.listing("the issues' specs")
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
	p.specNext, p.lineSpecNext = new(atomic.Uint64), new(atomic.Uint64)
	if err != nil {
		return err
	}
	done(len(p.specs))
	return nil
}
