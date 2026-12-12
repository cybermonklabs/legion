package main

// The waits and the read-back of loadgen seed-polls (seed_polls.go): the waits for Dispatch's
// settlement to index the block asks and the copied_from tuples, which share awaitPollsSettled, and
// the read-back of every fixture class through Dispatch's API before polls-seed.json is written;
// then the question page's own wait for its block asks and its check of its anchored comments.

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
)

// awaitPollsSettled asks settled of each pending item, then, every pollsSettlePoll, again of those
// it has not yet settled, until every one is. It stops at the first error settled answers, when ctx
// ends, and once pollsSettleTimeout has passed with items still pending, with the error timedOut
// makes of them.
func awaitPollsSettled[T any](ctx context.Context, pending []T, settled func(T) (bool, error), timedOut func(pending []T) error) error {
	deadline := time.Now().Add(pollsSettleTimeout)
	for len(pending) > 0 {
		var next []T
		for _, item := range pending {
			ok, err := settled(item)
			if err != nil {
				return err
			}
			if !ok {
				next = append(next, item)
			}
		}
		pending = next
		if len(pending) == 0 {
			break
		}
		if time.Now().After(deadline) {
			return timedOut(pending)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollsSettlePoll):
		}
	}
	return nil
}

func awaitPollsBlockAsks(ctx context.Context, a *api, specs []pollsBlockSpecPlan) (map[blockAskKey]string, error) {
	found := map[blockAskKey]string{}
	err := awaitPollsSettled(ctx, specs, func(bs pollsBlockSpecPlan) (bool, error) {
		res := a.callRetry(ctx, http.MethodGet, "/api/v1/issues/"+bs.issue.Key+"/asks?state=all", who{}, nil)
		if !res.ok() {
			return false, fmt.Errorf("list asks on %s: %d %s %v", bs.issue.Key, res.status, trunc(res.body), res.err)
		}
		var asks []struct {
			ID            string  `json:"id"`
			BlockID       *string `json:"block_id"`
			BlockArtifact *struct {
				ID string `json:"id"`
			} `json:"block_artifact"`
		}
		if err := json.Unmarshal(res.body, &asks); err != nil {
			return false, fmt.Errorf("decode asks on %s: %w", bs.issue.Key, err)
		}
		matched := 0
		for _, q := range bs.questions {
			for _, ask := range asks {
				if ask.BlockID != nil && *ask.BlockID == q.blockID && ask.BlockArtifact != nil && ask.BlockArtifact.ID == bs.issue.ArtifactID {
					found[blockAskKey{bs.issue.Key, q.blockID}] = ask.ID
					matched++
					break
				}
			}
		}
		return matched == len(bs.questions), nil
	}, func(pending []pollsBlockSpecPlan) error {
		return fmt.Errorf("timed out waiting for block asks to settle: %d specs still pending (first: %s)", len(pending), pending[0].issue.Key)
	})
	if err != nil {
		return nil, err
	}
	return found, nil
}

type pollsQuestionMapAnswer struct {
	Document  string `json:"document"`
	Questions []struct {
		BlockID   string `json:"block_id"`
		Ask       string `json:"ask"`
		Reference string `json:"reference"`
	} `json:"questions"`
}

func awaitPollsCopyTuples(ctx context.Context, a *api, copyDocs []pollsCopyDoc) error {
	return awaitPollsSettled(ctx, copyDocs, func(cd pollsCopyDoc) (bool, error) {
		res := a.callRetry(ctx, http.MethodGet, "/api/v1/references/questions?kind=artifact&id="+cd.ArtifactID, who{person: seedPerson}, nil)
		if !res.ok() {
			return false, fmt.Errorf("read question map of copy %s (%s): %d %s %v", cd.IssueKey, cd.ArtifactID, res.status, trunc(res.body), res.err)
		}
		var qm pollsQuestionMapAnswer
		if err := json.Unmarshal(res.body, &qm); err != nil {
			return false, fmt.Errorf("decode question map of copy %s: %w", cd.ArtifactID, err)
		}
		for _, q := range qm.Questions {
			if q.BlockID == cd.BlockID {
				if q.Ask != cd.SourceAskID {
					return false, fmt.Errorf("copy doc %s on %s settled block %s to own ask %s instead of copying %s",
						cd.ArtifactID, cd.IssueKey, cd.BlockID, q.Ask, cd.SourceAskID)
				}
				return true, nil
			}
		}
		return false, nil
	}, func(pending []pollsCopyDoc) error {
		return fmt.Errorf("timed out waiting for %d copy documents to settle copied_from tuples (first: %s %s)",
			len(pending), pending[0].IssueKey, pending[0].ArtifactID)
	})
}

type pollsAnswersResp struct {
	SessionID string `json:"session_id"`
	Total     int    `json:"total"`
	Items     []struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
		Text string `json:"text"`
	} `json:"items"`
}

func verifyPollsReadBack(ctx context.Context, a *api, plan pollsPlan, ps pollsSeed) ([]pollsSessionWindow, error) {
	// 1. Block asks across all 300 block specs.
	wantBlockAsks := 0
	for _, bs := range plan.blockSpecs {
		wantBlockAsks += len(bs.questions)
	}
	var gotBlockAsks atomic.Int64
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for _, bs := range plan.blockSpecs {
		g.Go(func() error {
			res := a.callRetry(gctx, http.MethodGet, "/api/v1/issues/"+bs.issue.Key+"/asks?state=all", who{}, nil)
			if !res.ok() {
				return fmt.Errorf("read back asks on %s: %d %s %v", bs.issue.Key, res.status, trunc(res.body), res.err)
			}
			var asks []struct {
				BlockID       *string `json:"block_id"`
				BlockArtifact *struct {
					ID string `json:"id"`
				} `json:"block_artifact"`
			}
			if err := json.Unmarshal(res.body, &asks); err != nil {
				return fmt.Errorf("decode asks on %s: %w", bs.issue.Key, err)
			}
			n := 0
			for _, ask := range asks {
				if ask.BlockID != nil && ask.BlockArtifact != nil && ask.BlockArtifact.ID == bs.issue.ArtifactID {
					n++
				}
			}
			if n < len(bs.questions) {
				return fmt.Errorf("read back %s: %d block asks, want %d", bs.issue.Key, n, len(bs.questions))
			}
			gotBlockAsks.Add(int64(n))
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	if int(gotBlockAsks.Load()) < wantBlockAsks {
		return nil, fmt.Errorf("read back block asks = %d, want at least %d", gotBlockAsks.Load(), wantBlockAsks)
	}

	// 2. Copied documents via question map.
	if err := awaitPollsCopyTuples(ctx, a, ps.CopiedDocs); err != nil {
		return nil, fmt.Errorf("read back copy docs: %w", err)
	}

	// 3. Reply chains via issue comments list.
	var gotChainComments atomic.Int64
	g, gctx = errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for _, ch := range ps.ReplyChains {
		g.Go(func() error {
			res := a.callRetry(gctx, http.MethodGet, "/api/v1/issues/"+ch.IssueKey+"/comments", who{}, nil)
			if !res.ok() {
				return fmt.Errorf("read back comments on %s: %d %s %v", ch.IssueKey, res.status, trunc(res.body), res.err)
			}
			var comments []struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(res.body, &comments); err != nil {
				return fmt.Errorf("decode comments on %s: %w", ch.IssueKey, err)
			}
			present := make(map[string]bool, len(comments))
			for _, c := range comments {
				present[c.ID] = true
			}
			for _, cid := range ch.CommentIDs {
				if !present[cid] {
					return fmt.Errorf("read back chain comment %s on %s: missing", cid, ch.IssueKey)
				}
			}
			gotChainComments.Add(int64(len(ch.CommentIDs)))
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	// 4. Unanchored and anchored asks.
	if len(ps.UnanchoredAsks) < pollsUnanchoredAskCount || len(ps.AnchoredAsks) < pollsAnchoredAskCount {
		return nil, fmt.Errorf("recorded asks: %d unanchored, %d anchored, want %d and %d",
			len(ps.UnanchoredAsks), len(ps.AnchoredAsks), pollsUnanchoredAskCount, pollsAnchoredAskCount)
	}
	g, gctx = errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for i, ak := range plan.asks {
		var wantID string
		if ak.anchored {
			wantID = ps.AnchoredAsks[i-pollsUnanchoredAskCount]
		} else {
			wantID = ps.UnanchoredAsks[i]
		}
		g.Go(func() error {
			res := a.callRetry(gctx, http.MethodGet, "/api/v1/issues/"+ak.issue.Key+"/asks?state=all", who{}, nil)
			if !res.ok() {
				return fmt.Errorf("read back ask on %s: %d %s %v", ak.issue.Key, res.status, trunc(res.body), res.err)
			}
			var asks []struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(res.body, &asks); err != nil {
				return fmt.Errorf("decode asks on %s: %w", ak.issue.Key, err)
			}
			for _, row := range asks {
				if row.ID == wantID {
					return nil
				}
			}
			return fmt.Errorf("read back ask %s on %s: missing", wantID, ak.issue.Key)
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	// 5. Issue messages.
	if len(ps.QmapMessage) < pollsMessageCount {
		return nil, fmt.Errorf("recorded messages = %d, want %d", len(ps.QmapMessage), pollsMessageCount)
	}
	g, gctx = errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for i, m := range plan.messages {
		wantID := ps.QmapMessage[i]
		g.Go(func() error {
			res := a.callRetry(gctx, http.MethodGet, "/api/v1/issues/"+m.issue.Key+"/messages", who{}, nil)
			if !res.ok() {
				return fmt.Errorf("read back messages on %s: %d %s %v", m.issue.Key, res.status, trunc(res.body), res.err)
			}
			var msgs []struct {
				Message struct {
					ID string `json:"id"`
				} `json:"message"`
			}
			if err := json.Unmarshal(res.body, &msgs); err != nil {
				return fmt.Errorf("decode messages on %s: %w", m.issue.Key, err)
			}
			for _, row := range msgs {
				if row.Message.ID == wantID {
					return nil
				}
			}
			return fmt.Errorf("read back message %s on %s: missing", wantID, m.issue.Key)
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	// 6. All 200 full-window sessions: wait until outbox has published every person comment so
	// GET /api/v1/agents/{session_id}/answers?max_chars=8000 serves them.
	windows := make([]pollsSessionWindow, len(plan.fullWindows))
	deadline := time.Now().Add(pollsSettleTimeout)
	var mu sync.Mutex
	remaining := make([]int, len(plan.fullWindows))
	for i := range plan.fullWindows {
		remaining[i] = i
	}
	for len(remaining) > 0 {
		var next []int
		g, gctx = errgroup.WithContext(ctx)
		g.SetLimit(pollsWorkers)
		for _, idx := range remaining {
			w := plan.fullWindows[idx]
			g.Go(func() error {
				path := fmt.Sprintf("/api/v1/agents/%s/answers?max_chars=%d", w.sessionID, pollsAnswersMaxChars)
				res := a.callRetry(gctx, http.MethodGet, path, who{}, nil)
				if !res.ok() {
					return fmt.Errorf("read answers for %s: %d %s %v", w.sessionID, res.status, trunc(res.body), res.err)
				}
				var ans pollsAnswersResp
				if err := json.Unmarshal(res.body, &ans); err != nil {
					return fmt.Errorf("decode answers for %s: %w", w.sessionID, err)
				}
				if ans.Total < w.items {
					mu.Lock()
					next = append(next, idx)
					mu.Unlock()
					return nil
				}
				returnedChars := 0
				for _, it := range ans.Items {
					returnedChars += len(it.Text)
				}
				windows[idx] = pollsSessionWindow{
					SessionID:      w.sessionID,
					IssueKey:       w.issue.Key,
					Items:          ans.Total,
					TotalChars:     w.items * w.textLen,
					BodyBytes:      len(res.body),
					PassesMaxChars: len(ans.Items) < ans.Total || returnedChars > pollsAnswersMaxChars,
				}
				return nil
			})
		}
		if err := g.Wait(); err != nil {
			return nil, err
		}
		remaining = next
		if len(remaining) == 0 {
			break
		}
		if time.Now().After(deadline) {
			w := plan.fullWindows[remaining[0]]
			return nil, fmt.Errorf("timed out waiting for %d full-window sessions to publish answers (first: %s on %s, want %d items)",
				len(remaining), w.sessionID, w.issue.Key, w.items)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pollsSettlePoll):
		}
	}

	passingCount, minFullBody, maxFullBody := 0, 0, 0
	for _, w := range windows {
		if w.PassesMaxChars {
			passingCount++
		}
		if minFullBody == 0 || w.BodyBytes < minFullBody {
			minFullBody = w.BodyBytes
		}
		if w.BodyBytes > maxFullBody {
			maxFullBody = w.BodyBytes
		}
	}
	if passingCount < pollsPassingWindowMin {
		return nil, fmt.Errorf("only %d answer windows pass max_chars=%d, want at least %d",
			passingCount, pollsAnswersMaxChars, pollsPassingWindowMin)
	}

	// 7. All 200 empty-window sessions must answer 0 items.
	minEmptyBody := 0
	g, gctx = errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for _, sid := range plan.emptySessions {
		g.Go(func() error {
			path := fmt.Sprintf("/api/v1/agents/%s/answers?max_chars=%d", sid, pollsAnswersMaxChars)
			res := a.callRetry(gctx, http.MethodGet, path, who{}, nil)
			if !res.ok() {
				return fmt.Errorf("read empty answers for %s: %d %s %v", sid, res.status, trunc(res.body), res.err)
			}
			var ans pollsAnswersResp
			if err := json.Unmarshal(res.body, &ans); err != nil {
				return fmt.Errorf("decode empty answers for %s: %w", sid, err)
			}
			if ans.Total != 0 || len(ans.Items) != 0 {
				return fmt.Errorf("empty session %s returned %d total (%d items), want 0", sid, ans.Total, len(ans.Items))
			}
			mu.Lock()
			if minEmptyBody == 0 || len(res.body) < minEmptyBody {
				minEmptyBody = len(res.body)
			}
			mu.Unlock()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	log.Printf("seed-polls: verified %d block asks, %d copy docs, %d chain comments, %d asks, %d messages, %d full windows (%d passing max_chars=%d, body %d..%d B), %d empty windows (body at least %d B)",
		gotBlockAsks.Load(), len(ps.CopiedDocs), gotChainComments.Load(), len(ps.QmapAsk), len(ps.QmapMessage),
		len(windows), passingCount, pollsAnswersMaxChars, minFullBody, maxFullBody, len(plan.emptySessions), minEmptyBody)
	return windows, nil
}

// pollsPageBlock is one question block of the page graph: the synthetic ids of its document and
// of the block.
type pollsPageBlock struct {
	document, block string
}

// awaitPollsPageBlocks waits, as the browser fixture's settledQuestions does, until the question
// map of each document of the page graph names every block of it with its settled ask (a block
// with an ask and a reference), and records each block's ask id under the block's synthetic id
// in ids. Past pollsSettleTimeout it fails, naming each block still unsettled and its document.
func awaitPollsPageBlocks(ctx context.Context, a *api, g pageGraph, ids map[string]string) error {
	var pending []pollsPageBlock
	for _, d := range g.Documents {
		for _, b := range d.Blocks {
			pending = append(pending, pollsPageBlock{document: d.ID, block: b})
		}
	}
	return awaitPollsSettled(ctx, pending, func(pb pollsPageBlock) (bool, error) {
		docID := ids[pb.document]
		res := a.callRetry(ctx, http.MethodGet, "/api/v1/references/questions?kind=artifact&id="+docID, who{person: seedPerson}, nil)
		if !res.ok() {
			return false, fmt.Errorf("read question map of page document %s (%s): %d %s %v", pb.document, docID, res.status, trunc(res.body), res.err)
		}
		var qm pollsQuestionMapAnswer
		if err := json.Unmarshal(res.body, &qm); err != nil {
			return false, fmt.Errorf("decode question map of page document %s (%s): %w", pb.document, docID, err)
		}
		for _, q := range qm.Questions {
			if q.BlockID == pb.block && q.Ask != "" && q.Reference != "" {
				ids[pb.block] = q.Ask
				return true, nil
			}
		}
		return false, nil
	}, func(pending []pollsPageBlock) error {
		names := make([]string, len(pending))
		for i, pb := range pending {
			names[i] = pb.block + " of " + pb.document
		}
		return fmt.Errorf("timed out after %s waiting for the page graph's block asks to settle: %s still unsettled", pollsSettleTimeout, strings.Join(names, ", "))
	})
}

// checkPollsPageAnchors reads the page issue's comments back and refuses one written anchored
// whose stored anchor is not on the document the graph anchors it to, as the browser fixture
// checks its anchored comment: an artifact comment's write can take another owner, and the page
// needs an issue comment on that document.
func checkPollsPageAnchors(ctx context.Context, a *api, g pageGraph, ids map[string]string) error {
	key := ids[g.Issue.ID]
	res := a.callRetry(ctx, http.MethodGet, "/api/v1/issues/"+key+"/comments", who{}, nil)
	if !res.ok() {
		return fmt.Errorf("read back page comments on %s: %d %s %v", key, res.status, trunc(res.body), res.err)
	}
	var comments []struct {
		ID     string `json:"id"`
		Anchor *struct {
			ArtifactID string `json:"artifact_id"`
		} `json:"anchor"`
	}
	if err := json.Unmarshal(res.body, &comments); err != nil {
		return fmt.Errorf("decode page comments on %s: %w", key, err)
	}
	anchoredTo := make(map[string]string, len(comments)) // comment id -> its anchor's document, "" for none
	for _, c := range comments {
		anchoredTo[c.ID] = ""
		if c.Anchor != nil {
			anchoredTo[c.ID] = c.Anchor.ArtifactID
		}
	}
	for _, w := range g.Writes {
		if w.Anchor == nil {
			continue
		}
		want := ids[w.Anchor.Document]
		got, ok := anchoredTo[ids[w.ID]]
		switch {
		case !ok:
			return fmt.Errorf("page comment %s (%s) is not among %s's comments", w.ID, ids[w.ID], key)
		case got != want:
			return fmt.Errorf("page comment %s (%s) is anchored to %q, want %s (%s)", w.ID, ids[w.ID], got, w.Anchor.Document, want)
		}
	}
	return nil
}
