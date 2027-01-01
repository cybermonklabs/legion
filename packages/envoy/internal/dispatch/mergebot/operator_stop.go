package mergebot

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// OperatorStop is a stop of a repository's landings that an operator set, with PUT
// /api/internal/merge-bot/stops/{owner}/{repo}. While it stands, the bot sends no merge call and
// posts no merge-bot success in the repository. It reads the stop again before each of them, so a
// stop that is set while a landing is under way stops that landing before its next merge call. The
// bot still settles the merges that it sent, takes back each success that no merge holds, and keeps
// its stagings; a passed staging waits in flight and lands once the stop is cleared. By names the
// operator and Reason says why, in the operator's words.
type OperatorStop struct {
	Repo      string
	By        string
	Reason    string
	StoppedAt time.Time
}

const operatorStopReason = "an operator stopped the merge bot's landings in the repository"

var errOperatorStop = fmt.Errorf("%w: %s", errLandingWaits, operatorStopReason)

func (l *landing) operatorStop(ctx context.Context) error {
	stop, stands, err := l.store.OperatorStop(ctx, l.s.Repo)
	if err != nil {
		return fmt.Errorf("read the operator's stop of the landings: %w", err)
	}
	l.b.noticeOperatorStop(l.s.Repo, stop, stands)
	if stands {
		return errOperatorStop
	}
	return nil
}

func (b *Bot) noticeOperatorStop(repo string, stop OperatorStop, stands bool) {
	noticed, was := b.stopsNoticed[repo]
	if stands == was && (!stands || noticed.StoppedAt.Equal(stop.StoppedAt)) {
		return
	}
	if b.stopsNoticed == nil {
		b.stopsNoticed = map[string]OperatorStop{}
	}
	if !stands {
		delete(b.stopsNoticed, repo)
		b.log().Info("dispatch: merge bot lands again: the operator's stop of its landings was cleared", "repo", repo, "stopped_by", noticed.By)
		return
	}
	b.stopsNoticed[repo] = stop
	b.log().Warn("dispatch: merge bot posts no merge-bot success and sends no merge: an operator stopped its landings",
		"repo", repo, "stopped_by", stop.By, "reason", stop.Reason, "stopped_at", stop.StoppedAt)
}

func landingWaitReason(err error) string {
	if errors.Is(err, errOperatorStop) {
		return operatorStopReason
	}
	return "readiness changed before the merge"
}
