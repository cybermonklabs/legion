package mergebot

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sendgate"
)

// OperatorStop is an operator's stop of a repository's landings as it stands, set with PATCH
// /api/v2/settings and its member merge_bot. While Stopped, the bot sends no merge call and posts no
// merge-bot success in the repository. It reads the stop again before each of them, so a stop that
// is set while a landing is under way stops that landing before its next merge call. The bot still
// settles the merges that it sent, takes back each success that no merge holds, and keeps its
// stagings; a passed staging waits in flight and lands once the stop is cleared. Reason, By and At
// are the words, the operator and the time of the change that made the state so, the stop or the
// resume; By and At are zero where nobody ever stopped the repository. Removed counts the send
// records that a stop's confirmation removed while that change was the repository's latest.
type OperatorStop struct {
	Repo    string
	Stopped bool
	Reason  string
	By      model.Actor
	At      time.Time
	Removed OperatorStopRemoval
}

// OperatorStopRemoval counts the send records that a stop's confirmation reported and removed:
// Unanswered records of sends whose call returned after its context ended, and Gone records of sends
// whose server process left the registry before they settled. At is the time of the last removal,
// zero where none was removed. Each removed send may have reached GitHub, so an operator checks the
// repository's pull requests on GitHub where a count is not 0.
type OperatorStopRemoval struct {
	Unanswered, Gone int
	At               time.Time
}

const (
	operatorStopReason       = "an operator stopped the merge bot's landings in the repository"
	operatorStopUnreadReason = "the merge bot could not record its send or read the operator's stop before it sent"
	readinessChangedReason   = "readiness changed before the merge"
)

var (
	errOperatorStop       = fmt.Errorf("%w: %s", errLandingWaits, operatorStopReason)
	errOperatorStopUnread = errors.New(operatorStopUnreadReason)
)

func (l *landing) operatorStop(ctx context.Context) error {
	stop, err := l.store.OperatorStop(ctx, l.s.Repo)
	if err != nil {
		return fmt.Errorf("%w: %w", errOperatorStopUnread, err)
	}
	return l.noticeOperatorStop(stop)
}

func (l *landing) unlessStopped(ctx context.Context, send func(context.Context) error) error {
	var ran bool
	stop, err := l.store.SendUnlessStopped(ctx, l.s.Repo, func(ctx context.Context) error {
		ran = true
		return send(ctx)
	})
	switch {
	case ran && !refusedBeforeSend(err):
		return err
	case ran && !stop.Stopped, !ran && err != nil:
		return fmt.Errorf("%w: %w", errOperatorStopUnread, err)
	}
	return l.noticeOperatorStop(stop)
}

func refusedBeforeSend(err error) bool {
	var refused *sendgate.Refused
	return errors.As(err, &refused)
}

func (l *landing) noticeOperatorStop(stop OperatorStop) error {
	l.b.noticeOperatorStop(l.s.Repo, stop)
	if stop.Stopped {
		return errOperatorStop
	}
	return nil
}

func unsentReason(err error, otherwise string) (string, error) {
	switch {
	case errors.Is(err, errOperatorStopUnread):
		return operatorStopUnreadReason, err
	case errors.Is(err, errOperatorStop):
		return operatorStopReason, besideWaits(err)
	case errors.Is(err, errLandingWaits):
		return readinessChangedReason, besideWaits(err)
	}
	return otherwise, err
}

// StopRefusedCall reports whether an operator's stop kept the bot from sending the merge call of a.
// A merge action makes at most one merge call, and its failure takes this reason only where the
// stop kept that call back, so such an action's merge does not reach GitHub. A release before the
// operator stop never wrote the reason.
func (a MergeAction) StopRefusedCall() bool { return a.FailurePlan.Reason == operatorStopReason }

func besideWaits(err error) error {
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return nil
	}
	var others []error
	for _, e := range joined.Unwrap() {
		if !errors.Is(e, errLandingWaits) {
			others = append(others, e)
		}
	}
	return errors.Join(others...)
}

func (b *Bot) noticeOperatorStop(repo string, stop OperatorStop) {
	noticed, was := b.stopsNoticed[repo]
	if stop.Stopped == was && (!was || noticed.At.Equal(stop.At)) {
		return
	}
	if b.stopsNoticed == nil {
		b.stopsNoticed = map[string]OperatorStop{}
	}
	if !stop.Stopped {
		delete(b.stopsNoticed, repo)
		b.log().Info("dispatch: merge bot lands again: an operator resumed its landings", "repo", repo, "resumed_by", stop.By.ID, "reason", stop.Reason)
		return
	}
	b.stopsNoticed[repo] = stop
	b.log().Warn("dispatch: merge bot posts no merge-bot success and sends no merge: an operator stopped its landings",
		"repo", repo, "stopped_by", stop.By.ID, "reason", stop.Reason, "stopped_at", stop.At)
}

func (b *Bot) noteRefusedCall(id int64, reason string) {
	if b.refusedCalls == nil {
		b.refusedCalls = map[int64]string{}
	}
	b.refusedCalls[id] = reason
}
