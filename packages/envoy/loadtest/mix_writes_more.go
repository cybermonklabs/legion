package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

// The daemon sends nearly all of a day's requests of these routes, and the server takes them from
// other callers too, so mixDaemonWrites leaves them out.
var mixDaemonCalls = map[string]bool{
	"DELETE /api/v1/issues/{key}/claim":         true,
	"POST /api/v1/projects/{key}/delivery-rank": true,
}

func sentByDaemon(mount string) bool { return mixDaemonWrites[mount] || mixDaemonCalls[mount] }

var mixWriteQueries = map[string]func(r *rand.Rand) string{
	"POST /api/v2/rum/forward": rumForwardQuery,
}

const (
	mixNeedsProof      = `exists (select 1 from public.issues i join public.projects p on p.key = i.project_key where i.key = t.id and p.proven_sessions)`
	mixTakenLast       = "last"
	mixOpenQuestion    = `k.state = 'open' and k.kind = 'question' and (k.issue_key is null or exists (select 1 from public.issues i where i.key = k.issue_key and i.closed_at is null))`
	mixSessionQuestion = `k.kind = 'question' and k.block_id is null and k.author->>'kind' = 'session' and k.author->>'id' <> ''`
	mixAnswerTakesIt   = `case when k.edited_at is null then '` + mixTakenLast + `' else '' end`
)

var (
	mixPersonsClaims = `select i.key, '', '', '' from public.issues i where i.closed_at is null and i.claimed_by->>'kind' in ('user', 'person')
			and ` + mixSharedTokenIssue
	mixRoleSessionSpec = mixTargetSpec{hole: "key", what: "an open issue the shared token reads", next: nextRoleSessions, decode: decodeTargetRecords,
		held: `select i.key, '', '', coalesce((select jsonb_agg(jsonb_build_object('role', h.role, 'session', h.session, 'claim', h.claim, 'works_step', h.works_step)
				order by h.role, h.session) from public.issue_role_session_holders h where h.issue_key = i.key), '[]')::text
			from public.issues i where i.closed_at is null and ` + mixSharedTokenIssue,
		needsProof: mixNeedsProof}
	mixAttestationSpec = mixTargetSpec{hole: "key", what: "an open issue with an attestation the shared token reads", next: nextAttestation, decode: decodeTargetRecords,
		held: `select i.key, '', '', jsonb_agg(n.attributes order by n.id)::text from public.workflow_nodes n
			join public.issues i on i.key = n.attributes->>'issue' and i.closed_at is null and ` + mixSharedTokenIssue + `
			where n.kind = '` + workflowstore.KindAttestation + `' group by i.key`}
	mixStepCommitsSpec = mixTargetSpec{hole: "id", what: "a step run of an open issue the shared token reads", next: nextStepCommits, decode: decodeAttributes,
		held: mixWorkflowNodes(workflowstore.KindStep, ` and n.attributes ? 'task' and n.attributes ? 'generation'`)}
	// The listener holds the replay's own sessions (sessionID) as live, and the server refuses the
	// daemon the release of a live session's claim.
	mixReleaseSpec = mixTargetSpec{hole: "key", what: "an open issue a session holds that the shared token reads", once: true, sole: true, anyWriter: true, overridden: true,
		held: `select i.key, '', i.claimed_by->>'id', '' from public.issues i where i.closed_at is null and i.claimed_by->>'kind' = 'session'
			and i.claimed_by->>'id' <> '' and i.claimed_by->>'id' not like 'ses-lg-%' and ` + mixSharedTokenIssue,
		refused: mixPersonsClaims}
	mixRankSpec = mixTargetSpec{hole: "key", project: true, what: "a project with an open issue labelled legion that is not parked and the shared token reads", decode: decodeLine,
		held: `select i.project_key, '', '', jsonb_agg(i.key order by i.rank, i.key)::text from public.issues i
			where i.closed_at is null and 'legion' = any(i.labels) and i.status not in ('backlog', 'icebox') and ` + mixSharedTokenIssue + ` group by i.project_key`}
	mixEditAskSpec = mixTargetSpec{hole: "id", what: "an open question of a session, in no document's block, that the shared token reads", sole: true, anyWriter: true, authored: true, decode: decodeLast,
		held: `select k.id::text, '', k.author->>'id', ` + mixAnswerTakesIt + ` from public.asks k where ` + mixOpenQuestion + `
			and ` + mixSessionQuestion + ` and ` + mixSharedTokenAsk,
		refused: `select k.id::text, '', k.author->>'id', '' from public.asks k where k.state <> 'open' and ` + mixSessionQuestion + ` and ` + mixSharedTokenAsk}
	// commit-trigger.sql reads the first marker of an event's payload, and an ask.resolved holds
	// the question before the reason that this write puts its own marker in.
	mixResolveAskSpec = mixTargetSpec{hole: "id", what: "an open question with no load test's marker that the shared token reads", once: true, sole: true, decode: decodeLast,
		held: `select k.id::text, '', '', ` + mixAnswerTakesIt + ` from public.asks k where ` + mixOpenQuestion + `
			and k.question !~ 'lgm[0-9]+x' and ` + mixSharedTokenAsk,
		refused: `select k.id::text, '', '', '' from public.asks k where k.state <> 'open' and k.kind = 'question' and ` + mixSharedTokenAsk}
)

func decodeLast(t *mixTarget, extra string) error {
	t.last = extra == mixTakenLast
	return nil
}

func decodeTargetRecords(t *mixTarget, extra string) error {
	if err := json.Unmarshal([]byte(extra), &t.records); err != nil {
		return fmt.Errorf("not a JSON array of the issue's records: %w", err)
	}
	return nil
}

func decodeLine(t *mixTarget, extra string) error {
	if err := json.Unmarshal([]byte(extra), &t.line); err != nil {
		return fmt.Errorf("not a JSON array of issue keys: %w", err)
	}
	return nil
}

func (p *mixTargetPool) free(t mixTarget) bool {
	owner, owned := p.owners[t.id]
	return !owned || owner == p.mount
}

func (p *mixTargetPool) own(t mixTarget) {
	if p.owners != nil {
		p.owners[t.id] = p.mount
	}
}

func (p *mixTargetPool) preferred(usable func(mixTarget) bool) func(mixTarget) bool {
	first := func(t mixTarget) bool { return !t.last && usable(t) }
	if slices.ContainsFunc(p.held, first) {
		return first
	}
	return usable
}

func writtenKey(t *mixTarget, issueKey string) string {
	if issueKey == "" && t != nil {
		return t.id
	}
	return issueKey
}

func stepIdentity(held map[string]any) map[string]any {
	body := map[string]any{}
	for _, name := range []string{workflowstore.AttributeTask, workflowstore.AttributeStep, workflowstore.AttributeKind,
		workflowstore.AttributeRole, workflowstore.AttributeType, workflowstore.AttributeAgent, workflowstore.AttributeGeneration} {
		if v, ok := held[name]; ok {
			body[name] = v
		}
	}
	return body
}

func nextRoleSessions(t mixTarget, uses int, nonce int64) mixTarget {
	role := legionclaim.Roles[uses%len(legionclaim.Roles)]
	session := mixRunID(t.id+":session-set:"+role, nonce, uses)
	project, _, _ := strings.Cut(t.id, "-")
	claim := legionclaim.RoleToken(strings.ToLower(project), t.id, role)
	holders := []map[string]any{{"role": role, "session": session, "claim": claim, "works_step": true}}
	for _, held := range t.records {
		if held["role"] == role || held["claim"] == claim {
			continue
		}
		holder := map[string]any{"role": held["role"], "session": held["session"]}
		if held["claim"] != "" {
			holder["claim"], holder["works_step"] = held["claim"], held["works_step"]
		}
		holders = append(holders, holder)
	}
	if t.refused {
		holders = append(holders, map[string]any{"role": mixNoIssueRole, "session": session + "-refused"})
	}
	t.body = map[string]any{"holders": holders}
	return t
}

func nextAttestation(t mixTarget, uses int, nonce int64) mixTarget {
	held := t.records[uses%len(t.records)]
	body := map[string]any{"step": held[workflowstore.AttributeRun],
		workflowstore.AttributeAttempt: heldNumber(held, workflowstore.AttributeAttempt) + 1 + uses/len(t.records)}
	for _, name := range []string{workflowstore.AttributeEntry, workflowstore.AttributeSourceHead, workflowstore.AttributeReadHead, workflowstore.AttributeVerdict,
		workflowstore.AttributeReport, workflowstore.AttributeTaskBlockID, workflowstore.AttributeAttesterBlockID} {
		if v, ok := held[name]; ok && v != "" {
			body[name] = v
		}
	}
	if t.refused {
		body[workflowstore.AttributeVerdict] = ""
	}
	t.body = body
	t.path = map[string]string{
		"generation": strconv.Itoa(heldNumber(held, workflowstore.AttributeGeneration)),
		"task":       fmt.Sprint(held[workflowstore.AttributeTask]),
		"attester":   fmt.Sprint(held[workflowstore.AttributeAttester]),
		"place":      strconv.Itoa(heldNumber(held, workflowstore.AttributePlace)),
	}
	return t
}

func nextStepCommits(t mixTarget, uses int, nonce int64) mixTarget {
	if t.refused {
		t.body = map[string]any{workflowstore.AttributeStartCommit: "HEAD"}
		return t
	}
	run := mixRunID(t.source+":commits", nonce, uses/2)
	t.id = copyReplicaID(run, t.replica)
	t.generated = &mixTarget{id: t.id, source: run, replica: t.replica}
	t.body = stepIdentity(t.attributes)
	t.body[workflowstore.AttributeStartCommit] = mixHex(run + ":start")
	if uses%2 == 1 {
		t.body[workflowstore.AttributeEndCommit] = mixHex(run + ":end")
	}
	return t
}

func genAttestation(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	body := targetBody(in.target)
	if body == nil {
		body = map[string]any{"step": mixRunID(in.marker, 0, 0), "entry": 1, "attempt": 1,
			"source_head": mixHex(in.marker), "read_head": mixHex(in.marker), "verdict": "pass"}
	}
	return mixActor(body, in.session), ""
}

func genStepCommits(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	body := targetBody(in.target)
	if body == nil {
		body = map[string]any{"task": "task", "step": 1, "kind": workflowstore.StepKindStep, "role": "planner", "generation": 1, "start_commit": mixHex(in.marker)}
	}
	return mixActor(body, in.session), ""
}

// The marker stands in an option too: commit-trigger.sql reads the first marker of an event's
// payload, and an ask.edited holds the options first and the previous question before the new one.
func genEditAsk(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	return mixActor(map[string]any{"question": s.text(r, in.marker, 80),
		"options": []map[string]string{{"label": "Yes", "description": s.text(r, in.marker, 60)}, {"label": "No", "description": "Stop"}}}, in.session), ""
}

func genResolveAsk(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	return mixActor(map[string]any{"kind": "resolved", "reason": s.text(r, in.marker, 120)}, in.session), ""
}

// The mix holds the size of an answer and no request, so the count of keys comes from the size: an
// answer names each key in its order, in its read set and in its revisions. The slots are the
// daemon's default admission cap.
const (
	mixRankAnswerFixed  = 430
	mixRankAnswerPerKey = 53
	mixRankSlots        = 4
)

func genDeliveryRank(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	line := []string{}
	if in.target != nil && in.target.line != nil {
		line = in.target.line
	}
	if n := max(1, (answerSize(e, r)-mixRankAnswerFixed)/mixRankAnswerPerKey); n < len(line) {
		from := r.IntN(len(line) - n + 1)
		line = line[from : from+n]
	}
	slots := min(mixRankSlots, max(0, len(line)-1))
	holding, starting := slices.Clone(line[:slots]), line[slots:]
	slices.Sort(holding)
	body := map[string]any{"returned": []string{}, "starting": starting, "holding": holding, "waiting": starting}
	if in.target != nil && in.target.refused {
		delete(body, "starting")
	}
	return body, ""
}

type mixRawBody struct {
	contentType string
	payload     []byte
}

const (
	mixRUMContentType = "text/plain;charset=UTF-8"
	mixRUMVersion     = "7.19.0"
	mixRUMBatchMax    = 16 << 10
)

func mixDrawnID(r *rand.Rand) string {
	return mixRunID(strconv.FormatUint(r.Uint64(), 16), 0, 0)
}

func rumForwardQuery(r *rand.Rand) string {
	batch := url.Values{"ddsource": {"browser"}, "dd-api-key": {"load-test"}, "dd-evp-origin-version": {mixRUMVersion}, "dd-evp-origin": {"browser"},
		"dd-request-id": {mixDrawnID(r)}, "batch_time": {strconv.FormatInt(time.Now().UnixMilli(), 10)}, "_dd.api": {"fetch-keepalive"}}
	return "ddforward=" + url.QueryEscape("/api/v2/rum?"+batch.Encode())
}

func genRUMForward(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	size := mixRUMBatchMax/16 + r.IntN(mixRUMBatchMax*15/16)
	session, view := mixDrawnID(r), mixDrawnID(r)
	kinds := []string{"resource", "action", "long_task", "view"}
	var batch bytes.Buffer
	for batch.Len() < size {
		event, _ := json.Marshal(map[string]any{"type": kinds[r.IntN(len(kinds))], "date": time.Now().UnixMilli(), "source": "browser",
			"application": map[string]any{"id": mixDrawnID(r)}, "session": map[string]any{"id": session, "type": "user"},
			"view": map[string]any{"id": view, "url": "https://dispatch.example/", "referrer": ""}, "_dd": map[string]any{"format_version": 2},
			"context": map[string]any{"text": s.text(r, in.marker, 400)}})
		if batch.Len() > 0 {
			batch.WriteByte('\n')
		}
		batch.Write(event)
	}
	return mixRawBody{contentType: mixRUMContentType, payload: batch.Bytes()}, ""
}
