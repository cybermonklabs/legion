package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"math/rand/v2"
	"mime/multipart"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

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

func genIssueCreate(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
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
	if s.opt.createProject != "" {
		project = s.opt.createProject
	}
	var spec string
	if specs := s.pools.specs; len(specs) > 0 {
		spec = specs[(s.pools.specNext.Add(1)-1)%uint64(len(specs))]
	} else {
		spec = s.text(r, in.marker, min(max(sizeFrom(s.copy.Census.Sizes.Copy.IssueBytes, r.Float64()), 64), mixBodyMax))
	}
	body := map[string]any{"project": project, "title": s.text(r, in.marker, 40), "spec": spec}
	if r.Float64() < s.pools.forcedCreates {
		body["force"] = true
	}
	return mixActor(body, in.session), project
}

func loadMixForcedCreates(ctx context.Context, conn *pgx.Conn, p *mixPools, s *mixSetup) error {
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

func genComment(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	source, replica := s.sourceIssue(in.issue)
	day, own, held := s.pools.content.comments.draw(r, source)
	if !held {
		return mixActor(map[string]any{"body": s.text(r, in.marker, answerSize(e, r))}, in.session), ""
	}
	if replica < len(day.replicas) && day.replicas[replica] != "" {
		day.body = day.replicas[replica]
	}
	text, mentions := day.nameSessions(in.sessions, r.IntN(max(1, len(in.sessions))))
	body := map[string]any{"body": in.marker + "\n\n" + text}
	if len(mentions) > 0 {
		body["mentions"] = mentions
		if day.delivery != "" {
			body["delivery"] = day.delivery
		}
	}
	if own && day.replyTo != "" {
		body["reply_to"] = copyReplicaID(day.replyTo, replica)
	}
	return mixActor(body, in.session), ""
}

func genAsk(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	return mixActor(map[string]any{"question": s.text(r, in.marker, 80), "urgency": "low",
		"options": []map[string]string{{"label": "Yes", "description": "Go on"}, {"label": "No", "description": "Stop"}}}, in.session), ""
}

func genMessage(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	return map[string]any{"body": s.text(r, in.marker, answerSize(e, r)), "delivery": "btw"}, ""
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

func genIssueMessage(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	return mixActor(map[string]any{"body": s.text(r, in.marker, answerSize(e, r))}, in.session), ""
}

func genPatchIssue(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	body := map[string]any{"title": s.text(r, in.marker, 40)}
	source, _ := s.sourceIssue(in.issue)
	if change, _, held := s.pools.content.changes.draw(r, source); held {
		s.changeIssue(body, change, in.issue)
	}
	return mixActor(body, in.session), ""
}

func genUploadArtifact(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	up := mixUpload{Name: in.marker + ".bin"}
	if in.session != "" {
		up.Actor = sessionActor(in.session)
	}
	if e.Method+" "+e.Route == mixUploadRoute {
		source, replica := s.sourceIssue(in.issue)
		if day, own, held := s.pools.content.uploads.draw(r, source); held {
			return s.uploadAsTheDay(up, day, day.again && own, replica, in.marker), ""
		}
	}
	if sizes := s.pools.uploadSizes; len(sizes) > 0 {
		up.Size = sizes[r.IntN(len(sizes))]
	}
	return up, ""
}

func (s *mixSetup) uploadAsTheDay(up mixUpload, day mixRecordedUpload, again bool, replica int, marker string) any {
	if day.document {
		doc := &mixDocumentUpload{walks: s.edits, id: copyReplicaID(day.artifact, replica), name: "copy of " + marker + ".md", marker: marker, actor: up.Actor, again: again}
		if again {
			doc.name = day.name
		}
		return doc
	}
	up.Size = day.size
	if again {
		up.Name, up.Summary = day.name, marker
	}
	return up
}

type mixUpload struct {
	Name    string
	Summary string
	Actor   map[string]any
	Size    int
}

func requestPayload(body any) (string, []byte, error) {
	switch body := body.(type) {
	case nil:
		return "", nil, nil
	case mixUpload:
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("name", body.Name)
		if body.Summary != "" {
			_ = mw.WriteField("summary", body.Summary)
		}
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

func genClaim(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	return mixActor(map[string]any{}, in.session), ""
}

func genDesignGates(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	body := targetBody(in.target)
	if body == nil {
		body = map[string]any{"gates": []any{}}
	}
	return mixActor(body, in.session), ""
}

func genRoleHolders(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	body := targetBody(in.target)
	if body == nil {
		body = map[string]any{"holders": []any{}}
	}
	return mixActor(body, in.session), ""
}

func genHandoff(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	inner, _ := json.Marshal(map[string]any{"note": s.text(r, in.marker, min(answerSize(e, r), 4096))})
	return mixActor(map[string]any{"body": string(inner)}, in.session), ""
}

func genPlanRecord(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	if body := targetBody(in.target); body != nil {
		return mixActor(body, in.session), ""
	}
	body := map[string]any{"generation": 1, "source": "default",
		"tasks": []any{map[string]any{"id": "task", "steps": []string{"planner"}}}}
	return mixActor(body, in.session), ""
}

func targetBody(t *mixTarget) map[string]any {
	if t == nil || t.body == nil {
		return nil
	}
	return maps.Clone(t.body)
}

func genStepRecord(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	if body := targetBody(in.target); body != nil {
		return mixActor(body, in.session), ""
	}
	return mixActor(map[string]any{"result": workflowstore.ResultPassed, "ended_at": time.Now().UTC().Format(time.RFC3339)}, in.session), ""
}

func genStepRating(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	body := targetBody(in.target)
	if body == nil {
		body = map[string]any{"rating": 3}
	}
	body["rating_reason"] = s.text(r, in.marker, 120)
	return mixActor(body, in.session), ""
}

func genCheckResult(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	body := targetBody(in.target)
	if body == nil {
		body = map[string]any{"check": "check", "commit": mixHex(in.marker), "verdict": "pass"}
	}
	body["observed"] = s.text(r, in.marker, min(answerSize(e, r), 4096))
	if _, named := body["negative_control"]; !named && body["verdict"] == "pass" {
		body["negative_control"] = s.text(r, in.marker, 120)
	}
	return mixActor(body, in.session), ""
}

func genRetract(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	return mixActor(map[string]any{"reason": s.text(r, in.marker, 120)}, in.session), ""
}

func genEditComment(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	return mixActor(map[string]any{"body": s.text(r, in.marker, answerSize(e, r))}, in.session), ""
}

func genAnswerAsk(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	return mixActor(map[string]any{"expected_edited_at": nil, "text": s.text(r, in.marker, answerSize(e, r))}, in.session), ""
}

func genApprovalRequest(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	return mixActor(map[string]any{"summary": s.text(r, in.marker, 120)}, in.session), ""
}

func genArtifactEdit(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	var actor map[string]any
	if in.session != "" {
		actor = sessionActor(in.session)
	}
	id, refused := "", false
	if in.target != nil {
		id, refused = in.target.id, in.target.refused
	}
	edit := newMixEdit(s.edits, id, in.marker, actor, refused)
	edit.guarded = r.Float64() < mixGuardedEdits
	return edit, ""
}

func genPlanReview(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	return mixActor(map[string]any{"version": targetVersion(in.target)}, in.session), ""
}

func targetVersion(t *mixTarget) int64 {
	if t == nil || t.version <= 0 {
		return 1
	}
	return t.version
}

func genDeploy(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	repo, program := s.drawDeployPair(r)
	return map[string]any{"repo": repo, "program": program, "commit": mixHex(in.marker)}, ""
}

func genMarkdownRoundTrip(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	return map[string]any{"markdown": s.text(r, in.marker, answerSize(e, r))}, ""
}

func genFileRoundTrip(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	return map[string]any{"file": []byte(s.text(r, in.marker, answerSize(e, r)))}, ""
}

func genDocumentRead(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	if in.target != nil && in.target.refused {
		return map[string]any{"version": -1}, ""
	}
	return map[string]any{"version": targetVersion(in.target)}, ""
}

func genUserState(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	return mixActor(map[string]any{"last_read_seq": 1}, in.session), ""
}

func genThreadRead(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	return map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)}, ""
}

func genInboxDismiss(s *mixSetup, e *mixEntry, r *rand.Rand, in mixBodyIn) (any, string) {
	if in.target == nil || in.target.id == "" {
		return map[string]any{"dismiss_through": time.Now().UTC().Format(time.RFC3339Nano)}, ""
	}
	version := int64(-1)
	if !in.target.refused {
		version = in.target.version
	}
	row := "reply:" + in.target.id
	return map[string]any{"threads": []string{row}, "seen_replies": map[string]any{row: map[string]any{"version": version}}}, ""
}
