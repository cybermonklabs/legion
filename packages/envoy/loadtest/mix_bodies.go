package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/rand/v2"
	"mime/multipart"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// The bodies of a saved mix's replay's writes: each carries the run's marker in its text, of the
// sizes the copy and the mix give.

// text is about n bytes of the copy's words after the marker.
func (s *mixSetup) text(r *rand.Rand, marker string, n int) string {
	var b strings.Builder
	b.WriteString(marker)
	words := s.pools.words
	if len(words) == 0 {
		words = []string{"load"}
	}
	for b.Len() < n {
		b.WriteByte(' ')
		b.WriteString(words[r.IntN(len(words))])
	}
	return b.String()
}

// sizeFrom draws a size from a distribution's quantiles, linear between them.
func sizeFrom(d copyDistribution, u float64) int {
	pts := []struct{ q, v float64 }{{0, 0}, {0.5, d.P50}, {0.9, d.P90}, {0.95, d.P95}, {0.99, d.P99}, {1, d.Max}}
	for i := 1; i < len(pts); i++ {
		if u <= pts[i].q {
			a, b := pts[i-1], pts[i]
			return int(a.v + (b.v-a.v)*(u-a.q)/(b.q-a.q))
		}
	}
	return int(d.Max)
}

// mixBodyMax bounds a write body's text.
const mixBodyMax = 256 << 10

// answerSize is a write's text size by its route's answer bytes, which echo what it wrote: between
// their p50 and p95.
func answerSize(e *mixEntry, r *rand.Rand) int {
	b := e.source.AnswerBytes
	n := float64(b.P50) + r.Float64()*float64(max(0, b.P95-b.P50))
	return int(min(max(n, 64), mixBodyMax))
}

// genIssueCreate is POST /api/v1/issues: its project follows the named day's split of
// issue.created by project (write_targets), its spec the copy's issue sizes.
func genIssueCreate(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	targets := s.createTargets[mixBodyTargets[e.Method+" "+e.Route]]
	var total int64
	for _, t := range targets {
		total += t.Count
	}
	project := ""
	if total > 0 {
		x := r.Int64N(total)
		for _, t := range targets {
			if x < t.Count {
				project = t.Project
				break
			}
			x -= t.Count
		}
	}
	size := min(max(sizeFrom(s.copy.Census.Sizes.Copy.IssueBytes, r.Float64()), 64), mixBodyMax)
	return map[string]any{"project": project, "title": s.text(r, marker, 40), "spec": s.text(r, marker, size)}, project
}

// genComment is a comment's body, of its route's answer size.
func genComment(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"body": s.text(r, marker, answerSize(e, r))}, ""
}

// genAsk is an ask with two options.
func genAsk(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"question": s.text(r, marker, 80), "urgency": "low",
		"options": []map[string]string{{"label": "Yes", "description": "Go on"}, {"label": "No", "description": "Stop"}}}, ""
}

// genMessage is a person's message to a session: its body and its delivery, which the route
// requires (createAgentMessageInput, internal/dispatch/api/messages.go:100-102).
func genMessage(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"body": s.text(r, marker, answerSize(e, r)), "delivery": "btw"}, ""
}

// mixActor names the calling session in a write's body, as an agent write does (api.go's api
// comment); a person's request (session "") names nobody, since the identity header carries it.
func mixActor(body map[string]any, session string) map[string]any {
	if session != "" {
		body["actor"] = sessionActor(session)
	}
	return body
}

// mixHex is a 40-character hex string from marker, for a write body that names a commit.
func mixHex(marker string) string {
	sum := sha256.Sum256([]byte(marker))
	return hex.EncodeToString(sum[:20])
}

// genIssueMessage is POST /api/v1/issues/{key}/messages: its body carries the marker
// (createMessageInput, internal/dispatch/api/messages.go:29-31).
func genIssueMessage(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"body": s.text(r, marker, answerSize(e, r))}, session), ""
}

// genPatchIssue is PATCH /api/v1/issues/{key}: a title under the cap, carrying the marker
// (updateIssueInput, internal/dispatch/api/issue_patch.go:42).
func genPatchIssue(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"title": s.text(r, marker, 40)}, ""
}

// genUploadArtifact is POST /api/v1/issues/{key}/artifacts and POST /api/v1/projects/{key}/artifacts:
// a file named for the marker, of a size the copy's uploads of the mix's day took, sent as the
// upload route's multipart form (mixUpload).
func genUploadArtifact(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	up := mixUpload{Name: marker + ".bin"}
	if session != "" {
		up.Actor = sessionActor(session)
	}
	if sizes := s.pools.uploadSizes; len(sizes) > 0 {
		up.Size = sizes[r.IntN(len(sizes))]
	}
	return up, ""
}

// mixUpload is an upload's body: the multipart form Dispatch's upload route takes (name, actor
// and the file, as replay_run.go's multipartFile writes it), the file Size bytes of the file
// store's stream (fileStoreStream), so the file-store stand-in serves it back as it does a stored
// version of that size. Its bytes are made where the request is sent (requestPayload), not on
// the arrival loop.
type mixUpload struct {
	Name  string
	Actor map[string]any
	Size  int
}

// requestPayload is the content type and the bytes of a request's body: an upload's multipart
// form, any other body as JSON, and none for no body.
func requestPayload(body any) (string, []byte, error) {
	switch body := body.(type) {
	case nil:
		return "", nil, nil
	case mixUpload:
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("name", body.Name)
		if body.Actor != nil {
			actor, err := json.Marshal(body.Actor)
			if err != nil {
				return "", nil, err
			}
			_ = mw.WriteField("actor", string(actor))
		}
		part, err := mw.CreateFormFile("file", body.Name)
		if err != nil {
			return "", nil, err
		}
		if _, err := part.Write(fileStoreStream(body.Size)); err != nil {
			return "", nil, err
		}
		if err := mw.Close(); err != nil {
			return "", nil, err
		}
		return mw.FormDataContentType(), buf.Bytes(), nil
	}
	payload, err := json.Marshal(body)
	return "application/json", payload, err
}

// genClaim is POST /api/v1/issues/{key}/claim: the calling session, no text (claimIssueInput,
// internal/dispatch/api/issue_claim.go:738-741).
func genClaim(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{}, session), ""
}

// genDesignGates is PUT /api/v1/issues/{key}/design-gates: the empty set, which the daemon
// publishes for an issue whose gates record none (issueDesignGatesInput,
// internal/dispatch/api/issue_design_gates.go:82-85).
func genDesignGates(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"gates": []any{}}, session), ""
}

// genRoleHolders is PUT /api/v1/issues/{key}/role-holders: the empty set, which the daemon
// publishes for an issue where no session holds a role (issueRoleHoldersInput,
// internal/dispatch/api/issue_role_holders.go:137-140).
func genRoleHolders(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"holders": []any{}}, session), ""
}

// genHandoff is POST /api/v1/issues/{key}/handoffs/{phase}: body is one JSON object as a string,
// carrying the marker (createHandoffInput, internal/dispatch/api/handoffs.go:45-48).
func genHandoff(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	inner, _ := json.Marshal(map[string]any{"note": s.text(r, marker, min(answerSize(e, r), 4096))})
	return mixActor(map[string]any{"body": string(inner)}, session), ""
}

// genPlanRecord is PUT /api/v1/issues/{key}/plans/{id}: the default source and one task
// (planRecordInput, internal/dispatch/api/plans.go:46-52).
func genPlanRecord(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	body := map[string]any{"generation": 1, "source": "default",
		"tasks": []any{map[string]any{"id": "task", "steps": []string{"planner"}}}}
	return mixActor(body, session), ""
}

// genStepRecord is PUT /api/v1/issues/{key}/steps/{id}: the end of the run, its result and its
// time, which a node that holds them already keeps (stepRecordInput,
// internal/dispatch/api/steps.go:102-117). It carries no marker: its one text, the report, is the
// id of a handoff.
func genStepRecord(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"result": workflowstore.ResultPassed, "ended_at": time.Now().UTC().Format(time.RFC3339)}, session), ""
}

// genStepRating is PUT /api/v1/issues/{key}/steps/{id}/rating: a rating and its reason, which the
// reason carries the marker (stepRatingInput, internal/dispatch/api/steps.go:141-144).
func genStepRating(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"rating": 3, "rating_reason": s.text(r, marker, 120)}, session), ""
}

// genCheckResult is POST /api/v1/issues/{key}/results and its dry run: a result naming a check, a
// commit and a verdict, its observed text carrying the marker (checkResultInput,
// internal/dispatch/api/results.go:101-115).
func genCheckResult(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	body := map[string]any{"check": "check", "commit": mixHex(marker), "verdict": "pass",
		"observed": s.text(r, marker, min(answerSize(e, r), 4096))}
	return mixActor(body, session), ""
}

// genRetract is POST /api/v1/results/{id}/retract: a reason carrying the marker
// (checkResultRetractionInput, internal/dispatch/api/results_retract.go:29-32).
func genRetract(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"reason": s.text(r, marker, 120)}, session), ""
}

// genEditComment is PATCH /api/v1/comments/{id}: a new body carrying the marker (editCommentInput,
// internal/dispatch/api/comment_actions.go:240-242).
func genEditComment(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"body": s.text(r, marker, answerSize(e, r))}, session), ""
}

// genAnswerAsk is POST /api/v1/asks/{id}/answer: the required expected_edited_at (null, the ask
// was never edited) and a text carrying the marker (answerAskInput,
// internal/dispatch/api/ask_transitions.go:204-212).
func genAnswerAsk(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"expected_edited_at": nil, "text": s.text(r, marker, answerSize(e, r))}, session), ""
}

// genApprovalRequest is POST /api/v1/artifacts/{id}/approval-requests: an optional summary
// carrying the marker (approvalRequestInput, internal/dispatch/api/reviews.go:631-634).
func genApprovalRequest(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"summary": s.text(r, marker, 120)}, session), ""
}

// genArtifactEdit is POST /api/v1/artifacts/{id}/edits: a summary carrying the marker and no ops,
// since the replay holds no quote of the copy's documents to anchor one (editArtifactInput,
// internal/dispatch/api/artifacts.go:1809-1812).
func genArtifactEdit(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"ops": []any{}, "summary": s.text(r, marker, 120)}, ""
}

// genPlanReview is POST /api/v1/artifacts/{id}/plan-reviews: the plan version it approves
// (createPlanReviewInput, internal/dispatch/api/reviews.go:1300-1302).
func genPlanReview(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"version": 1}, session), ""
}

// genDeploy is POST /api/v1/deploys: a program's build (deployInput,
// internal/dispatch/api/results_deploys.go:20-26).
func genDeploy(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"repo": "example/repo", "program": "dispatch", "commit": mixHex(marker)}, ""
}

// genMarkdownRoundTrip is POST /api/v1/markdown/round-trip: the text to check, carrying the marker
// (markdownRoundTripInput, internal/dispatch/api/markdown_round_trip.go:116-118). It writes nothing.
func genMarkdownRoundTrip(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"markdown": s.text(r, marker, answerSize(e, r))}, ""
}

// genFileRoundTrip is POST /api/v1/markdown/file-round-trip: the file bytes, which JSON encodes as
// base64 (fileRoundTripInput, internal/dispatch/api/markdown_round_trip.go:127-129). It writes nothing.
func genFileRoundTrip(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"file": []byte(s.text(r, marker, answerSize(e, r)))}, ""
}

// genDocumentRead is PUT /api/v1/me/documents/{id}/read: the read version (documentReadInput,
// internal/dispatch/api/decisions.go:886-888).
func genDocumentRead(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"version": 1}, ""
}

// genUserState is PUT /api/v1/me/issues/{key}/state: the caller's read mark (userIssueStateInput,
// internal/dispatch/api/state.go:69-79).
func genUserState(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"last_read_seq": 1}, session), ""
}

// genThreadRead is PUT /api/v1/me/threads/{id}/read: the time the mark moves to (threadReadInput,
// internal/dispatch/api/replies.go:973-975).
func genThreadRead(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339)}, ""
}

// genInboxDismiss is POST /api/v1/me/inbox/dismiss: the empty thread set with its seen replies
// (inboxDismissRequest, internal/dispatch/api/inbox_dismiss.go:261-265).
func genInboxDismiss(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"threads": []any{}, "seen_replies": map[string]any{}}, ""
}
