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

const mixBodyMax = 256 << 10

func answerSize(e *mixEntry, r *rand.Rand) int {
	b := e.source.AnswerBytes
	n := float64(b.P50) + r.Float64()*float64(max(0, b.P95-b.P50))
	return int(min(max(n, 64), mixBodyMax))
}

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

func genComment(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"body": s.text(r, marker, answerSize(e, r))}, ""
}

func genAsk(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"question": s.text(r, marker, 80), "urgency": "low",
		"options": []map[string]string{{"label": "Yes", "description": "Go on"}, {"label": "No", "description": "Stop"}}}, ""
}

func genMessage(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"body": s.text(r, marker, answerSize(e, r)), "delivery": "btw"}, ""
}

func mixActor(body map[string]any, session string) map[string]any {
	if session != "" {
		body["actor"] = sessionActor(session)
	}
	return body
}

func mixHex(marker string) string {
	sum := sha256.Sum256([]byte(marker))
	return hex.EncodeToString(sum[:20])
}

func genIssueMessage(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"body": s.text(r, marker, answerSize(e, r))}, session), ""
}

func genPatchIssue(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"title": s.text(r, marker, 40)}, ""
}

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

type mixUpload struct {
	Name  string
	Actor map[string]any
	Size  int
}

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

func genClaim(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{}, session), ""
}

func genDesignGates(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"gates": []any{}}, session), ""
}

func genRoleHolders(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"holders": []any{}}, session), ""
}

func genHandoff(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	inner, _ := json.Marshal(map[string]any{"note": s.text(r, marker, min(answerSize(e, r), 4096))})
	return mixActor(map[string]any{"body": string(inner)}, session), ""
}

func genPlanRecord(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	body := map[string]any{"generation": 1, "source": "default",
		"tasks": []any{map[string]any{"id": "task", "steps": []string{"planner"}}}}
	return mixActor(body, session), ""
}

func genStepRecord(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"result": workflowstore.ResultPassed, "ended_at": time.Now().UTC().Format(time.RFC3339)}, session), ""
}

func genStepRating(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"rating": 3, "rating_reason": s.text(r, marker, 120)}, session), ""
}

func genCheckResult(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	body := map[string]any{"check": "check", "commit": mixHex(marker), "verdict": "pass",
		"observed": s.text(r, marker, min(answerSize(e, r), 4096))}
	return mixActor(body, session), ""
}

func genRetract(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"reason": s.text(r, marker, 120)}, session), ""
}

func genEditComment(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"body": s.text(r, marker, answerSize(e, r))}, session), ""
}

func genAnswerAsk(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"expected_edited_at": nil, "text": s.text(r, marker, answerSize(e, r))}, session), ""
}

func genApprovalRequest(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"summary": s.text(r, marker, 120)}, session), ""
}

func genArtifactEdit(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"ops": []any{}, "summary": s.text(r, marker, 120)}, ""
}

func genPlanReview(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"version": 1}, session), ""
}

func genDeploy(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"repo": "example/repo", "program": "dispatch", "commit": mixHex(marker)}, ""
}

func genMarkdownRoundTrip(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"markdown": s.text(r, marker, answerSize(e, r))}, ""
}

func genFileRoundTrip(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"file": []byte(s.text(r, marker, answerSize(e, r)))}, ""
}

func genDocumentRead(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"version": 1}, ""
}

func genUserState(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return mixActor(map[string]any{"last_read_seq": 1}, session), ""
}

func genThreadRead(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339)}, ""
}

func genInboxDismiss(s *mixSetup, e *mixEntry, r *rand.Rand, marker, session string) (any, string) {
	return map[string]any{"threads": []any{}, "seen_replies": map[string]any{}}, ""
}
