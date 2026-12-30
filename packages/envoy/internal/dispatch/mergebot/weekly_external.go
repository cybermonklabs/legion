package mergebot

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/weeklyred"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// WeeklyExternal is a synchronous squash that TRAIN already vetted. The caller holds
// the merge-window lease and passes a write pinned to Head, using the route's own grant.
type WeeklyExternal struct {
	Repo, Base, Branch, Head string
	Number                   int
	Tree                     func(context.Context) (string, error)
	Write                    func(context.Context) error
	WriteReserved            func(context.Context) error
}

func (g *WeeklyRedGate) MergeExternal(ctx context.Context, store LandStore, reads LandReads, request WeeklyExternal) error {
	state, err := g.Store.WeeklyState(ctx, request.Repo)
	if err == nil {
		err = g.resolve(ctx, store, reads, request.Repo, &state, request.Branch)
	}
	if err == nil {
		err = verifyExternal(ctx, reads, request)
	}
	if err == nil {
		err = g.refresh(ctx, request.Repo, &state, time.Now(), true)
	}
	var permit weeklyred.Permit
	if err == nil {
		permit, err = g.externalPermit(ctx, state, request)
		if err == nil && len(permit.Fixes) != 0 {
			err = verifyExternal(ctx, reads, request)
		}
		if err == nil && len(permit.Fixes) != 0 {
			err = g.refreshPermit(ctx, request.Repo, &state, permit, time.Now())
		}
	}
	(&Bot{}).log().Info("dispatch: TRAIN weekly admission", "repo", request.Repo, "pr", request.Number,
		"would_hold", err != nil, "enforcing", g.Enforce, "version", state.Version, "unresolved", len(state.Reds), "reason", err)
	if err != nil {
		if g.Enforce {
			return err
		}
		return request.Write(ctx)
	}
	if !g.Enforce && len(permit.Fixes) == 0 {
		return request.Write(ctx)
	}
	pending := weeklyred.Submission{Permit: permit, External: &weeklyred.ExternalWrite{Number: request.Number, Head: request.Head, Branch: request.Branch}}
	if g.Enforce {
		pending.Heads = []string{request.Head}
	}
	if err := g.reserve(ctx, request.Repo, &state, pending); err != nil {
		if g.Enforce {
			return err
		}
		return request.Write(ctx)
	}
	if err := verifyExternal(ctx, reads, request); err != nil {
		releaseErr := g.release(ctx, request.Repo, &state, state.Version)
		if g.Enforce {
			return errors.Join(err, releaseErr)
		}
		return request.Write(ctx)
	}
	if err := state.Current(time.Now(), g.MaxAge); err != nil && g.Enforce {
		return errors.Join(err, g.release(ctx, request.Repo, &state, state.Version))
	}
	writeCtx, finishWrite := unitContext(ctx)
	defer finishWrite()
	state.Pending.External.SentUntil, _ = writeCtx.Deadline()
	state.Pending.External.Sent = true
	if err := saveWeekly(ctx, g.Store, request.Repo, state.Version, state); err != nil {
		if g.Enforce {
			return err
		}
		return request.Write(ctx)
	}
	write := request.WriteReserved
	if write == nil {
		write = request.Write
	}
	writeErr := write(writeCtx)
	settleCtx, cancel := unitContext(ctx)
	defer cancel()
	var notSent *MergeNotSent
	var refused *MergeRefusal
	if errors.As(writeErr, &notSent) || errors.As(writeErr, &refused) {
		state.Pending.External.Sent = false
		if err := saveWeekly(settleCtx, g.Store, request.Repo, state.Version, state); err != nil {
			return errors.Join(writeErr, err)
		}
		return errors.Join(writeErr, g.release(settleCtx, request.Repo, &state, state.Version))
	}
	return errors.Join(writeErr, g.resolveExternal(settleCtx, store, reads, request.Repo, &state))
}

func (g *WeeklyRedGate) externalPermit(ctx context.Context, state weeklyred.State, request WeeklyExternal) (weeklyred.Permit, error) {
	at := time.Now()
	if err := state.Current(at, g.MaxAge); err != nil {
		return weeklyred.Permit{}, err
	}
	candidate := weeklyred.Candidate{Repo: request.Repo, Base: request.Base}
	if len(state.Reds) != 0 && request.Tree != nil && g.ReadFix != nil {
		tree, err := request.Tree(ctx)
		if err != nil {
			return weeklyred.Permit{}, err
		}
		candidate.Tree = tree
	}
	return weeklyred.Admit(ctx, state, candidate, at, g.MaxAge, g.ReadFix)
}

func verifyExternal(ctx context.Context, reads LandReads, request WeeklyExternal) error {
	pr, err := reads.PullRequest(ctx, request.Repo, request.Number)
	if err != nil {
		return err
	}
	if pr.Closed || pr.Merged || pr.Head != request.Head || pr.Base != request.Branch {
		return errors.New("TRAIN pull request is closed, merged, or changed head or base branch")
	}
	return currentWeeklyBase(ctx, reads, request.Repo, request.Branch, request.Base)
}

func (g *WeeklyRedGate) resolveExternal(ctx context.Context, store LandStore, reads LandReads, repo string, state *weeklyred.State) error {
	pending := state.Pending.External
	if !pending.Sent {
		return g.release(ctx, repo, state, state.Version)
	}
	return g.resolveSquash(ctx, store, reads, repo, state, *pending)
}

func (g *WeeklyRedGate) resolveSquash(ctx context.Context, store LandStore, reads LandReads, repo string, state *weeklyred.State, pending weeklyred.ExternalWrite) error {
	version := state.Version
	pr, err := reads.PullRequest(ctx, repo, pending.Number)
	if err != nil {
		return err
	}
	if !pr.Merged || pr.MergeCommit == "" {
		if pr.Head != "" && pr.Head != pending.Head && !pending.SentUntil.IsZero() {
			moved, err := store.TopHeadMovedAfter(ctx, repo, pending.Number, pr.Head, pending.SentUntil.Add(mergewindow.GitHubClockSkew))
			if err != nil {
				return err
			}
			if moved {
				return g.release(ctx, repo, state, version)
			}
		}
		return fmt.Errorf("the squash of pull request #%d may still write the base", pending.Number)
	}
	permit := state.Pending.Permit
	squash, reason, err := squashOn(ctx, reads, repo, permit.Base, pending.Number, pr.MergeCommit)
	if err != nil {
		return err
	}
	if pr.Head != pending.Head || pr.Base != pending.Branch {
		reason = "the pull request merged at a different head or branch"
	}
	if reason == "" && permit.Tree != "" && squash.Tree != permit.Tree {
		reason = "the squash did not produce the proved tree"
	}
	if reason == "" && len(permit.Fixes) != 0 {
		head, err := reads.BranchHead(ctx, repo, pending.Branch)
		if err != nil {
			return err
		}
		if head == pr.MergeCommit {
			state.Clear(permit.Version, permit.Fixes)
		}
	}
	state.Checked = time.Time{}
	err = g.release(ctx, repo, state, version)
	if reason != "" {
		err = errors.Join(err, errors.New(reason))
	}
	return err
}
