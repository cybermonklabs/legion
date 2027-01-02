package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
)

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
		asks, err := readList[pollsBlockAsk](ctx, a, "/api/v2/issues/"+bs.issue.Key+"/asks?state=all", who{})
		if err != nil {
			return false, fmt.Errorf("list asks on %s: %w", bs.issue.Key, err)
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

type pollsBlockAsk struct {
	ID            string  `json:"id"`
	BlockID       *string `json:"block_id"`
	BlockArtifact *struct {
		ID string `json:"id"`
	} `json:"block_artifact"`
}

type pollsQuestion struct {
	BlockID string `json:"question_block_id"`
	Ask     string `json:"id"`
}

func awaitPollsCopyTuples(ctx context.Context, a *api, copyDocs []pollsCopyDoc) error {
	return awaitPollsSettled(ctx, copyDocs, func(cd pollsCopyDoc) (bool, error) {
		questions, err := readList[pollsQuestion](ctx, a, "/api/v2/asks?source=artifact:"+cd.ArtifactID, who{person: seedPerson})
		if err != nil {
			return false, fmt.Errorf("read question map of copy %s (%s): %w", cd.IssueKey, cd.ArtifactID, err)
		}
		for _, q := range questions {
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

func pollsListedIDs(ctx context.Context, a *api, path string) (map[string]bool, error) {
	type listed struct {
		ID string `json:"id"`
	}
	rows, err := readList[listed](ctx, a, path, who{})
	if err != nil {
		return nil, err
	}
	present := make(map[string]bool, len(rows))
	for _, row := range rows {
		if row.ID == "" {
			return nil, fmt.Errorf("GET %s: a row with no id", path)
		}
		present[row.ID] = true
	}
	return present, nil
}

func verifyPollsReadBack(ctx context.Context, a *api, plan pollsPlan, ps pollsSeed, lg *log.Logger) ([]pollsSessionWindow, error) {
	wantBlockAsks := 0
	for _, bs := range plan.blockSpecs {
		wantBlockAsks += len(bs.questions)
	}
	var gotBlockAsks atomic.Int64
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for _, bs := range plan.blockSpecs {
		g.Go(func() error {
			asks, err := readList[pollsBlockAsk](gctx, a, "/api/v2/issues/"+bs.issue.Key+"/asks?state=all", who{})
			if err != nil {
				return fmt.Errorf("read back asks on %s: %w", bs.issue.Key, err)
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

	if err := awaitPollsCopyTuples(ctx, a, ps.CopiedDocs); err != nil {
		return nil, fmt.Errorf("read back copy docs: %w", err)
	}

	var gotChainComments atomic.Int64
	g, gctx = errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for _, ch := range ps.ReplyChains {
		g.Go(func() error {
			present, err := pollsListedIDs(gctx, a, "/api/v2/issues/"+ch.IssueKey+"/comments")
			if err != nil {
				return fmt.Errorf("read back comments on %s: %w", ch.IssueKey, err)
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
			present, err := pollsListedIDs(gctx, a, "/api/v2/issues/"+ak.issue.Key+"/asks?state=all")
			if err != nil {
				return fmt.Errorf("read back ask on %s: %w", ak.issue.Key, err)
			}
			if !present[wantID] {
				return fmt.Errorf("read back ask %s on %s: missing", wantID, ak.issue.Key)
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	if len(ps.QmapMessage) < pollsMessageCount {
		return nil, fmt.Errorf("recorded messages = %d, want %d", len(ps.QmapMessage), pollsMessageCount)
	}
	g, gctx = errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for i, m := range plan.messages {
		wantID := ps.QmapMessage[i]
		g.Go(func() error {
			present, err := pollsListedIDs(gctx, a, "/api/v2/issues/"+m.issue.Key+"/messages")
			if err != nil {
				return fmt.Errorf("read back messages on %s: %w", m.issue.Key, err)
			}
			if !present[wantID] {
				return fmt.Errorf("read back message %s on %s: missing", wantID, m.issue.Key)
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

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
				path := fmt.Sprintf("/api/v2/agents/%s/answers?max_chars=%d", w.sessionID, pollsAnswersMaxChars)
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

	minEmptyBody := 0
	g, gctx = errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for _, sid := range plan.emptySessions {
		g.Go(func() error {
			path := fmt.Sprintf("/api/v2/agents/%s/answers?max_chars=%d", sid, pollsAnswersMaxChars)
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

	lg.Printf("verified %d block asks, %d copy docs, %d chain comments, %d asks, %d messages, %d full windows (%d passing max_chars=%d, body %d..%d B), %d empty windows (body at least %d B)",
		gotBlockAsks.Load(), len(ps.CopiedDocs), gotChainComments.Load(), len(ps.QmapAsk), len(ps.QmapMessage),
		len(windows), passingCount, pollsAnswersMaxChars, minFullBody, maxFullBody, len(plan.emptySessions), minEmptyBody)
	return windows, nil
}
