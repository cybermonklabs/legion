package mergebot

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type settlement struct {
	waiting bool
	pending int
	doubt   bool
	merged  map[string]bool
	refused []MergeAction
}

func (s settlement) wait() *landWait {
	if s.pending != 0 {
		return &landWait{reason: stackMergeRuns(s.pending), atGitHub: true}
	}
	return &landWait{reason: "GitHub does not show a failure check that the merge bot sent"}
}

func stackMergeRuns(top int) string {
	return fmt.Sprintf("GitHub has not ended the stack merge of #%d; the landing goes on once GitHub merges or fails it", top)
}

func (l *landing) settle(ctx context.Context) (settlement, error) {
	merges, err := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return settlement{}, err
	}
	found, err := l.b.settleMerges(ctx, l.store, l.reads, l.writes, l.s.Repo, merges, true)
	if l.merged == nil {
		l.merged = map[string]bool{}
	}
	for request := range found.merged {
		l.merged[request] = true
	}
	return found, err
}

func (b *Bot) settleMerges(ctx context.Context, store LandStore, reads LandReads, writes LandWrites, repo string, merges []MergeAction, judge bool) (settlement, error) {
	found := settlement{merged: map[string]bool{}}
	requests := map[string]StackMerge{}
	var trailerErr error
	for _, a := range merges {
		if a.settled() {
			if a.Action == MergeFailurePosted && a.RefusedKind == RefusedStackMergeFailed {
				found.refused = append(found.refused, a)
			}
			continue
		}
		if a.FailurePlan.Reason != "" {
			done, err := b.postPlannedFailure(ctx, store, reads, writes, repo, a, sentEarlier)
			if err != nil {
				return settlement{}, err
			}
			found.waiting = found.waiting || !done
			if done && a.RefusedKind == RefusedStackMergeFailed {
				found.refused = append(found.refused, a)
			}
			continue
		}
		failed := ""
		if a.Request != "" && a.Refused == "" {
			state, read := requests[a.Request]
			if !read {
				var err error
				if state, err = writes.StackMerge(githubrate.WithCaller(ctx, GitHubCaller), repo, a.top().Number, a.Request); err != nil {
					return settlement{}, err
				}
				requests[a.Request] = state
			}
			switch state.Status {
			case StackMergePending:
				found.waiting, found.pending = true, a.top().Number
				continue
			case StackMergeFailed:
				failed = fmt.Sprintf("GitHub failed the stack merge of #%d: %s", a.top().Number, state.Message)
			case StackMergeMerged:
				found.merged[a.Request] = true
			}
		}
		layers, unmerged, err := layerMerges(ctx, store, reads, repo, a)
		if err != nil {
			return settlement{}, err
		}
		if inDoubt(a) && len(unmerged) > 0 {
			moved, err := topMoved(ctx, store, reads, repo, a)
			if err != nil {
				return settlement{}, err
			}
			if !moved {
				b.log().Info("dispatch: merge bot: GitHub may still run a stack merge whose request the merge bot did not record; the bot waits for the tested merges or evidence of a push after the merge attempt",
					"repo", repo, "merge", a.ID, "top", a.top().Number)
				found.doubt = true
				continue
			}
			if unmerged, err = refreshUnmergedLayers(ctx, store, reads, repo, a.ID, layers, unmerged); err != nil {
				return settlement{}, err
			}
			b.log().Info("dispatch: merge bot: a recorded push moved the top layer after the merge attempt; the bot reads the unresolved layers again before it clears a success",
				"repo", repo, "merge", a.ID, "top", a.top().Number, "unmerged", len(unmerged))
		}
		if len(unmerged) == 0 {
			if judge {
				continue
			}
			if a.RefusedKind == RefusedMergedOutside {
				for i := range layers {
					commit, err := reads.Commit(ctx, repo, layers[i].Commit)
					if err != nil {
						return settlement{}, err
					}
					bindLayerCommit(&layers[i], commit)
				}
				if err := store.PostedFailure(ctx, a.ID, layers); err != nil {
					return settlement{}, err
				}
				continue
			}
			commits, reason, err := readChain(ctx, reads, repo, layers)
			if err != nil {
				return settlement{}, err
			}
			if reason == "" {
				staging, ok, err := b.Stagings.Staging(ctx, repo, a.Staging)
				if err != nil {
					return settlement{}, err
				}
				if !ok {
					reason = fmt.Sprintf("the staging %s for the merge's trailers is missing", a.Staging)
				} else {
					bindLayerCommits(layers, commits)
					directTrailers := a.requiresDirectTrailers(merges)
					if !directTrailers && len(layers) == 1 {
						history, err := store.Merges(ctx, repo, a.Staging)
						if err != nil {
							return settlement{}, err
						}
						directTrailers = a.requiresDirectTrailers(history)
					}
					reason, err = recoveredLandTrailers(ctx, staging, a, layers, commits, directTrailers)
					if err != nil {
						trailerErr = errors.Join(trailerErr, err)
						continue
					}
				}
				if reason == "" {
					branch := cmp.Or(b.latest[repo].snapshot.DefaultBranch, staging.HeldRulesRef)
					reason, err = recoveredOnBranch(ctx, reads, repo, branch, layers[len(layers)-1])
					if err != nil {
						return settlement{}, err
					}
				}
			}
			if reason == "" {
				if err := store.ConfirmMerge(ctx, a.ID, layers, a.directReply() == "" && !found.merged[a.Request]); err != nil {
					return settlement{}, err
				}
				continue
			}
			if a.Refused == "" || a.refusedByGitHub() {
				if err := store.RefuseMerge(ctx, a.ID, RefusedMergedOutside, "unconfirmed merge: "+reason); err != nil {
					return settlement{}, err
				}
			}
			if err := store.PostedFailure(ctx, a.ID, layers); err != nil {
				return settlement{}, err
			}
			continue
		}
		reason := "the merge bot stopped before the merge"
		switch {
		case failed != "":
			if err := store.RefuseMerge(ctx, a.ID, RefusedStackMergeFailed, failed); err != nil {
				return settlement{}, err
			}
			a.RefusedKind, a.Refused = RefusedStackMergeFailed, failed
			reason = failed
		case a.refusedByGitHub():
			reason = a.refusal()
		}
		done, err := b.failUnmerged(ctx, store, reads, writes, repo, a.ID, layers, reason, sentEarlier)
		if err != nil {
			return settlement{}, err
		}
		found.waiting = found.waiting || !done
		if a.RefusedKind == RefusedStackMergeFailed {
			a.Layers = layers
			found.refused = append(found.refused, a)
		}
	}
	return found, trailerErr
}

func heldInDoubt(merges []MergeAction, except uuid.UUID) map[int]int64 {
	held := map[int]int64{}
	for _, a := range merges {
		if a.Staging == except || !inDoubt(a) {
			continue
		}
		for _, layer := range a.Layers {
			held[layer.Number] = a.ID
		}
	}
	return held
}

func directCallMayStillLand(merges []MergeAction, unit []Member, now time.Time) (int64, time.Time, bool) {
	for _, a := range merges {
		if !a.directPending() || !a.ConfirmedAt.IsZero() || a.PostedAt.IsZero() {
			continue
		}
		layer := a.Layers[0]
		if !slices.ContainsFunc(unit, func(m Member) bool { return m.Number == layer.Number && m.Head == layer.Head }) {
			continue
		}
		if until := a.PostedAt.Add(landUnitBudget + mergewindow.GitHubWorks + mergewindow.GitHubClockSkew); now.Before(until) {
			return a.ID, until, true
		}
	}
	return 0, time.Time{}, false
}

func topMoved(ctx context.Context, store LandStore, reads LandReads, repo string, a MergeAction) (bool, error) {
	top := a.top()
	pull, err := reads.PullRequest(ctx, repo, top.Number)
	if err != nil {
		return false, err
	}
	if pull.Head == "" || pull.Head == top.Head || a.PostedAt.IsZero() {
		return false, nil
	}
	cutoff := a.PostedAt.Add(landUnitBudget + mergewindow.GitHubClockSkew)
	return store.TopHeadMovedAfter(ctx, repo, top.Number, pull.Head, cutoff)
}

func layerMerges(ctx context.Context, store LandStore, reads LandReads, repo string, a MergeAction) ([]MergeLayer, []*MergeLayer, error) {
	layers := slices.Clone(a.Layers)
	if reply := a.directReply(); reply != "" {
		layers[0].Commit = cmp.Or(layers[0].Commit, reply)
		return layers, nil, nil
	}
	unmerged := make([]*MergeLayer, 0, len(layers))
	for i := range layers {
		if layers[i].Commit == "" {
			unmerged = append(unmerged, &layers[i])
		}
	}
	read, err := refreshUnmergedLayers(ctx, store, reads, repo, a.ID, layers, slices.Clone(unmerged))
	if _, unread := errors.AsType[*landWait](err); unread && a.RefusedKind == RefusedByGitHub {
		return layers, unmerged, nil
	}
	return layers, read, err
}

func refreshUnmergedLayers(ctx context.Context, store LandStore, reads LandReads, repo string, id int64, layers []MergeLayer, pending []*MergeLayer) ([]*MergeLayer, error) {
	unmerged := pending[:0]
	for _, layer := range pending {
		pull, err := reads.PullRequest(ctx, repo, layer.Number)
		if err != nil {
			wait := memberWait(Member{Number: layer.Number, Head: layer.Head}, fmt.Sprintf("GitHub does not say whether it merged #%d", layer.Number), err)
			wait.stays = true
			return nil, wait
		}
		if err := recordLayerMerge(ctx, store, id, layers, layer, pull); err != nil {
			return nil, err
		}
		if !layer.ObservedMerged {
			unmerged = append(unmerged, layer)
		}
	}
	return unmerged, nil
}

func recordLayerMerge(ctx context.Context, store LandStore, id int64, layers []MergeLayer, layer *MergeLayer, pull PullRequestState) error {
	if !pull.Merged || pull.Head != layer.Head {
		return nil
	}
	before := *layer
	layer.ObservedMerged = true
	if layer.Commit == "" {
		layer.Commit = pull.MergeCommit
	}
	if layer.LandedAt.IsZero() && !pull.MergedAt.IsZero() {
		layer.LandedAt = pull.MergedAt.UTC()
	}
	if *layer == before {
		return nil
	}
	return store.RecordLayerMerges(ctx, id, layers)
}

type successSent int

const (
	sentByThisPass successSent = iota + 1
	sentEarlier
)

func (b *Bot) failUnmerged(ctx context.Context, store LandStore, reads LandReads, writes LandWrites, repo string, id int64, layers []MergeLayer, reason string, success successSent) (bool, error) {
	saved, err := store.PlanFailure(ctx, id, layers, reason)
	if err != nil {
		return false, err
	}
	return b.postPlannedFailure(ctx, store, reads, writes, repo, saved, success)
}

func (b *Bot) successMayArrive(ctx context.Context, reads LandReads, repo string, a MergeAction, head string) (bool, error) {
	settledAt := a.IntendedAt.Add(mergewindow.CheckCreateSettledAfter)
	if a.Action != MergeIntended || !b.now().Before(settledAt) {
		return false, nil
	}
	runID, err := reads.CheckRunForPost(ctx, repo, mergeBotPost(a.ID, head, true, ""))
	if err != nil || runID != 0 {
		return false, err
	}
	b.log().InfoContext(ctx, "dispatch: merge bot: waiting for a success that an earlier pass may have sent",
		"repo", repo, "merge", a.ID, "head", head, "retry_at", settledAt)
	return true, nil
}

func (b *Bot) postPlannedFailure(ctx context.Context, store LandStore, reads LandReads, writes LandWrites, repo string, a MergeAction, success successSent) (bool, error) {
	ctx = githubrate.WithCaller(ctx, GitHubCaller)
	for i := a.FailurePlan.Posted; i < len(a.FailurePlan.Heads); i++ {
		post := mergeBotPost(a.ID, a.FailurePlan.Heads[i], false, a.FailurePlan.Reason)
		var runID int64
		var err error
		if at := a.FailurePlan.AttemptedAt; i == a.FailurePlan.Posted && at != nil {
			runID, err = reads.CheckRunForPost(ctx, repo, post)
			if err != nil {
				return false, err
			}
			retryAt := at.Add(mergewindow.CheckCreateSettledAfter)
			if runID == 0 && b.now().Before(retryAt) {
				b.log().InfoContext(ctx, "dispatch: merge bot: waiting for the failure check to appear on GitHub",
					"repo", repo, "merge", a.ID, "head", post.HeadSHA, "retry_at", retryAt)
				return false, nil
			}
		} else if success == sentEarlier {
			if wait, err := b.successMayArrive(ctx, reads, repo, a, post.HeadSHA); err != nil || wait {
				return false, err
			}
		}
		if runID == 0 {
			merged, err := refreshPlannedHead(ctx, store, reads, repo, a, post.HeadSHA)
			if err != nil {
				return false, err
			}
			if merged {
				if err := store.SkipMergedFailurePost(ctx, a.ID, i); err != nil {
					return false, err
				}
				continue
			}
			at := b.now()
			if err := store.SetFailurePostAttempt(ctx, a.ID, i, &at); err != nil {
				return false, err
			}
			runID, err = writes.PostCheck(ctx, repo, post, nil)
			if err != nil {
				var unsent *CheckPostNotSent
				if errors.As(err, &unsent) {
					err = errors.Join(err, store.SetFailurePostAttempt(ctx, a.ID, i, nil))
				}
				return false, err
			}
		}
		if err := store.AcknowledgeFailurePost(ctx, a.ID, i, runID); err != nil {
			return false, err
		}
	}
	if err := readMergedPart(ctx, reads, repo, a); err != nil {
		return false, err
	}
	return true, store.PostedFailure(ctx, a.ID, a.Layers)
}

func readMergedPart(ctx context.Context, reads LandReads, repo string, a MergeAction) error {
	merged := 0
	for merged < len(a.Layers) && a.Layers[merged].Commit != "" {
		merged++
	}
	if merged == 0 {
		return nil
	}
	commits, reason, err := readChain(ctx, reads, repo, a.Layers[:merged])
	if err != nil {
		layer := a.Layers[merged-1]
		wait := memberWait(Member{Number: layer.Number, Head: layer.Head}, fmt.Sprintf("GitHub does not answer the merge bot's read of the merge of #%d", layer.Number), err)
		wait.stays = true
		return wait
	}
	if reason == "" {
		bindLayerCommits(a.Layers, commits)
	}
	return nil
}

func refreshPlannedHead(ctx context.Context, store LandStore, reads LandReads, repo string, a MergeAction, head string) (bool, error) {
	for i := range a.Layers {
		layer := &a.Layers[i]
		if layer.Head != head {
			continue
		}
		if layer.ObservedMerged || layer.Commit != "" {
			return true, nil
		}
		pull, err := reads.PullRequest(ctx, repo, layer.Number)
		if err != nil && a.RefusedKind == RefusedByGitHub {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if err := recordLayerMerge(ctx, store, a.ID, a.Layers, layer, pull); err != nil {
			return false, err
		}
		if layer.ObservedMerged {
			return true, nil
		}
	}
	return false, nil
}

func mergeBotPost(id int64, head string, success bool, reason string) githubapp.CheckRunPost {
	externalID := "merge-bot-merge-" + strconv.FormatInt(id, 10)
	if !success {
		return notMergedPost(head, externalID, reason)
	}
	title := "tested in its group; the merge bot merges it now"
	return githubapp.CheckRunPost{Name: checknames.MergeBotCheck, HeadSHA: head, ExternalID: externalID, Conclusion: "success", Title: title, Summary: title}
}

func notMergedPost(head, externalID, reason string) githubapp.CheckRunPost {
	title := "not merged: " + strings.TrimSuffix(reason, ".")
	return githubapp.CheckRunPost{Name: checknames.MergeBotCheck, HeadSHA: head, ExternalID: externalID, Conclusion: "failure", Title: title,
		Summary: title + ". The pull request waits to be tested again in a later group; the merge bot posts merge-bot success on its head only right before it merges it."}
}

func (l *landing) endWithNoMerge(ctx context.Context) error {
	const reason = "every pull request of the group left the landing, and none merged"
	_, err := l.store.DiscardStaging(ctx, l.s.Repo, l.s.ID, reason)
	return err
}
