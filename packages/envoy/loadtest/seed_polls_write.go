package main

// The writes of loadgen seed-polls (seed_polls.go): each class of poll fixture its plan holds, sent
// through Dispatch's API under an idempotency key, and pollsWrittenID, the id of a write that
// landed with no answer to give, read back from its route's own list.

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync/atomic"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// pollsQuestionBlocks are the blocks a block spec's questions add under it: a "Polls Questions"
// heading, then one typed ask block for each question.
func pollsQuestionBlocks(questions []pollsBlockQuestion) []*pmdoc.Node {
	blocks := []*pmdoc.Node{headingNode(2, "Polls Questions")}
	for _, q := range questions {
		blocks = append(blocks, askNode(q.blockID, q.question))
	}
	return blocks
}

// pollsCommentBody builds a deterministic ASCII string of exactly n bytes with no leading or
// trailing whitespace, so UTF-16 code units equal n and Dispatch's trim checks keep every byte.
func pollsCommentBody(seed uint64, prefix string, n int) string {
	if n <= 0 {
		return ""
	}
	r := rand.New(rand.NewPCG(seed, 7292))
	var b strings.Builder
	b.Grow(n + 32)
	b.WriteString(prefix)
	for b.Len() < n {
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(words[r.IntN(len(words))])
	}
	out := []byte(b.String()[:n])
	if out[len(out)-1] == ' ' {
		out[len(out)-1] = '.'
	}
	if out[0] == ' ' {
		out[0] = 'P'
	}
	return string(out)
}

func writePollsBlockSpecs(ctx context.Context, a *api, specs []pollsBlockSpecPlan) error {
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	var done atomic.Int64
	for _, bs := range specs {
		g.Go(func() error {
			res := a.callRetry(gctx, http.MethodGet, "/api/v1/artifacts/"+bs.issue.ArtifactID+"/text", who{}, nil)
			if !res.ok() {
				return fmt.Errorf("read spec %s (%s): %d %s %v", bs.issue.Key, bs.issue.ArtifactID, res.status, trunc(res.body), res.err)
			}
			var doc struct {
				Markdown string `json:"markdown"`
				Token    string `json:"token"`
			}
			if err := json.Unmarshal(res.body, &doc); err != nil || doc.Token == "" {
				return fmt.Errorf("decode spec %s text: %v %s", bs.issue.Key, err, trunc(res.body))
			}
			// The questions are written as pmdoc's writer writes their blocks, after the
			// document as Dispatch wrote it, a blank line apart.
			questions, err := writeDocument(pollsQuestionBlocks(bs.questions)...)
			if err != nil {
				return err
			}
			var content strings.Builder
			content.WriteString(strings.TrimRight(doc.Markdown, "\n"))
			content.WriteString("\n\n")
			content.WriteString(questions)
			body := map[string]any{
				"name":         specName,
				"content":      content.String(),
				"summary":      "seed-polls question blocks",
				"precondition": map[string]any{"document": doc.Token},
				"actor":        sessionActor("ses-polls"),
			}
			up := a.callRetryKeyed(gctx, http.MethodPost, "/api/v1/issues/"+bs.issue.Key+"/artifacts", who{}, body, "polls-spec-"+bs.issue.Key)
			if !up.landed() && (up.err != nil || up.status != http.StatusCreated) {
				return fmt.Errorf("upload spec with blocks on %s: %d %s %v", bs.issue.Key, up.status, trunc(up.body), up.err)
			}
			if n := done.Add(1); n%100 == 0 {
				log.Printf("seed-polls: uploaded %d/%d block specs", n, len(specs))
			}
			return nil
		})
	}
	return g.Wait()
}

func writePollsCopyDocs(ctx context.Context, a *api, copies []pollsCopyPlan, blockAskIDs map[blockAskKey]string) ([]pollsCopyDoc, error) {
	out := make([]pollsCopyDoc, len(copies))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for i, cp := range copies {
		sourceAskID := blockAskIDs[blockAskKey{cp.issue.Key, cp.blockID}]
		if sourceAskID == "" {
			return nil, fmt.Errorf("copy plan for %s %s has no settled source ask", cp.issue.Key, cp.blockID)
		}
		g.Go(func() error {
			content, err := writeDocument(headingNode(1, "Copied Question"), askNode(cp.blockID, cp.question))
			if err != nil {
				return err
			}
			body := map[string]any{
				"name":    pollsCopyDocName,
				"content": content,
				"actor":   sessionActor("ses-polls"),
			}
			res := a.callRetryKeyed(gctx, http.MethodPost, "/api/v1/issues/"+cp.issue.Key+"/artifacts", who{}, body, "polls-copy-"+cp.issue.Key)
			landed := res.landed()
			if !landed && (res.err != nil || res.status != http.StatusCreated) {
				return fmt.Errorf("upload copy doc on %s: %d %s %v", cp.issue.Key, res.status, trunc(res.body), res.err)
			}
			artifactID := ""
			if !landed {
				artifactID = idOf(res.body)
			} else {
				var err error
				artifactID, err = refReadBack(gctx, a, cp.issue.Key, pollsCopyDocName)
				if err != nil {
					return err
				}
			}
			if artifactID == "" {
				return fmt.Errorf("upload copy doc on %s: no artifact id in %s", cp.issue.Key, trunc(res.body))
			}
			out[i] = pollsCopyDoc{
				IssueKey:         cp.issue.Key,
				ArtifactID:       artifactID,
				SourceArtifactID: cp.sourceArtifactID,
				BlockID:          cp.blockID,
				SourceAskID:      sourceAskID,
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return out, nil
}

// pollsWrittenID is the id of what a keyed write of the polls seed made: the id its 2xx answer
// names, or, for a write that landed with no answer to give (callResult.landed), the id of the
// element of the list a GET of list answers whose field (under within, where within is not "")
// holds text, as refReadBack finds a landed document by its name. Every body and question the
// polls seed writes is one object's own, so at most one element holds it.
func pollsWrittenID(ctx context.Context, a *api, res callResult, list, within, field, text string) (string, error) {
	if !res.landed() {
		if !res.ok() {
			return "", fmt.Errorf("%d %s %v", res.status, trunc(res.body), res.err)
		}
		if id := idOf(res.body); id != "" {
			return id, nil
		}
		return "", fmt.Errorf("no id in %s", trunc(res.body))
	}
	back := a.callRetry(ctx, http.MethodGet, list, who{}, nil)
	if !back.ok() {
		return "", fmt.Errorf("landed, and the read back of %s answered %d %s %v", list, back.status, trunc(back.body), back.err)
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(back.body, &rows); err != nil {
		return "", fmt.Errorf("landed, and the read back of %s: %w", list, err)
	}
	for _, row := range rows {
		if within != "" {
			var inner map[string]json.RawMessage
			if json.Unmarshal(row[within], &inner) != nil {
				continue
			}
			row = inner
		}
		var got, id string
		if json.Unmarshal(row[field], &got) == nil && got == text && json.Unmarshal(row["id"], &id) == nil && id != "" {
			return id, nil
		}
	}
	return "", fmt.Errorf("landed, and %s holds nothing whose %s is %q", list, field, text)
}

func writePollsReplyChains(ctx context.Context, a *api, chains []pollsChainPlan) ([]pollsReplyChain, error) {
	out := make([]pollsReplyChain, len(chains))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for i, ch := range chains {
		g.Go(func() error {
			comments := "/api/v1/issues/" + ch.issue.Key + "/comments"
			ids := make([]string, 0, ch.depth+1)
			rootText := fmt.Sprintf("Polls reply chain %03d root (depth %d) on %s.", i+1, ch.depth, ch.issue.Key)
			rootBody := map[string]any{
				"body":  rootText,
				"actor": sessionActor("ses-polls"),
			}
			rootRes := a.callRetryKeyed(gctx, http.MethodPost, comments, who{}, rootBody, fmt.Sprintf("polls-chain-%03d-0", i))
			rootID, err := pollsWrittenID(gctx, a, rootRes, comments, "", "body", rootText)
			if err != nil {
				return fmt.Errorf("create chain %d root on %s: %w", i, ch.issue.Key, err)
			}
			ids = append(ids, rootID)
			for step := 1; step <= ch.depth; step++ {
				replyText := fmt.Sprintf("Polls reply chain %03d step %d/%d on %s.", i+1, step, ch.depth, ch.issue.Key)
				replyBody := map[string]any{
					"body":     replyText,
					"reply_to": rootID,
					"actor":    sessionActor("ses-polls"),
				}
				res := a.callRetryKeyed(gctx, http.MethodPost, comments, who{}, replyBody, fmt.Sprintf("polls-chain-%03d-%d", i, step))
				cid, err := pollsWrittenID(gctx, a, res, comments, "", "body", replyText)
				if err != nil {
					return fmt.Errorf("create chain %d reply %d on %s: %w", i, step, ch.issue.Key, err)
				}
				ids = append(ids, cid)
			}
			out[i] = pollsReplyChain{
				IssueKey:   ch.issue.Key,
				Depth:      ch.depth,
				CommentIDs: ids,
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return out, nil
}

func writePollsAsks(ctx context.Context, a *api, asks []pollsAskPlan) (unanchored, anchored []string, err error) {
	ids := make([]string, len(asks))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for i, ak := range asks {
		g.Go(func() error {
			body := map[string]any{
				"question": ak.question,
				"urgency":  "med",
				"actor":    sessionActor("ses-polls"),
			}
			if ak.anchored {
				body["anchor"] = map[string]any{"artifact": "spec", "quote": ak.quote}
			}
			asks := "/api/v1/issues/" + ak.issue.Key + "/asks"
			res := a.callRetryKeyed(gctx, http.MethodPost, asks, who{}, body, fmt.Sprintf("polls-ask-%03d", i))
			id, err := pollsWrittenID(gctx, a, res, asks+"?state=all", "", "question", ak.question)
			if err != nil {
				return fmt.Errorf("create ask %d on %s: %w", i, ak.issue.Key, err)
			}
			ids[i] = id
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, nil, err
	}
	for i, ak := range asks {
		if ak.anchored {
			anchored = append(anchored, ids[i])
		} else {
			unanchored = append(unanchored, ids[i])
		}
	}
	return unanchored, anchored, nil
}

func writePollsMessages(ctx context.Context, a *api, msgs []pollsMessagePlan) ([]string, error) {
	ids := make([]string, len(msgs))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for i, m := range msgs {
		g.Go(func() error {
			body := map[string]any{
				"body":  m.body,
				"actor": sessionActor("ses-polls"),
			}
			messages := "/api/v1/issues/" + m.issue.Key + "/messages"
			res := a.callRetryKeyed(gctx, http.MethodPost, messages, who{}, body, fmt.Sprintf("polls-msg-%03d", i))
			id, err := pollsWrittenID(gctx, a, res, messages, "message", "body", m.body)
			if err != nil {
				return fmt.Errorf("create message %d on %s: %w", i, m.issue.Key, err)
			}
			ids[i] = id
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return ids, nil
}

func writePollsAnswerComments(ctx context.Context, a *api, windows []pollsWindowPlan) error {
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	var written atomic.Int64
	for wi, w := range windows {
		g.Go(func() error {
			for item := range w.items {
				prefix := fmt.Sprintf("Polls answer %s #%02d: ", w.sessionID, item+1)
				text := pollsCommentBody(uint64(wi)*100+uint64(item)+1, prefix, w.textLen)
				body := map[string]any{"body": text}
				res := a.callRetryKeyed(gctx, http.MethodPost, "/api/v1/issues/"+w.issue.Key+"/comments",
					who{person: w.person}, body, fmt.Sprintf("polls-ans-%03d-%02d", wi, item))
				if !res.landed() && !res.ok() {
					return fmt.Errorf("create person comment %d/%d on %s (%s): %d %s %v",
						item+1, w.items, w.issue.Key, w.sessionID, res.status, trunc(res.body), res.err)
				}
				if n := written.Add(1); n%500 == 0 {
					log.Printf("seed-polls: wrote %d person answer comments", n)
				}
			}
			return nil
		})
	}
	return g.Wait()
}
