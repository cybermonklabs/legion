package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// CodegraphGap is what the delivery layer hands the CodeGraph scheduler for a GitHub message it
// lost, let expire or gave up (codegraphsched.Admin.Gap; ruling 213 item 4): the immutable
// repository ID of the message's repository, or 0 where the repository is unknown (a loss the
// delivery durable reveals), which names every enabled source, and the reason. The scheduler marks
// each chain of the source due and wakes its role, so the next run fetches the branch tip, and
// answers the number of chains it marked. The delivery package declares it rather than importing
// the scheduler, as it does CodegraphPush.
//
// The gaps it records: a loss the durable reveals at a later delivery (checkMissed), a take-over
// that finds the durable's saved start before the stream's first message or no saved start
// (recordCreatedPast), a push part the intake gives up (settle), and a kept push that the reconcile
// gives up at its replay or lets expire (replayOwedDeliveries, expireOwedDeliveries). A lost push
// whose envelope GitHub did not send names no repository CodeGraph trusts and records no gap of its
// own, as its live apply marks no chain (Intake.route).
type CodegraphGap struct {
	RepositoryID int64
	Reason       string
}

// codegraphGapLine is the gap's alert: an ERROR line for each gap that marked a chain, naming the
// repository ID (0 for every source), the reason and the chains.
const codegraphGapLine = "dispatch delivery: a GitHub message was lost, expired or given up; each chain of its CodeGraph source is due"

const codegraphGapUnrecorded = "dispatch delivery: the intake stopped with a CodeGraph gap it could not record; the gap is lost with this process unless its next take-over records it"

const (
	gapRetryFirst = 500 * time.Millisecond
	gapRetryLast  = 30 * time.Second
)

// handGap hands gap to hook, where one is wired, and logs the gap's ERROR line where it marked a
// chain.
func handGap(ctx context.Context, log *slog.Logger, hook func(context.Context, CodegraphGap) (int64, error), gap CodegraphGap) error {
	if hook == nil {
		return nil
	}
	chains, err := hook(ctx, gap)
	if err != nil {
		return fmt.Errorf("record the CodeGraph gap of repository %d: %w", gap.RepositoryID, err)
	}
	if chains > 0 {
		log.Error(codegraphGapLine, "repository_id", gap.RepositoryID, "reason", gap.Reason, "chains", chains)
	}
	return nil
}

// owedGaps are the gaps the intake found and has not yet recorded. A gap the durable reveals is
// found on the subscription's handler (checkMissed), which writes nothing; the handler records it
// before it takes the revealing delivery or any later one (Intake.landGaps).
type owedGaps struct {
	mu   sync.Mutex
	owed []CodegraphGap
}

func (g *owedGaps) owe(gap CodegraphGap) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.owed = append(g.owed, gap)
}

// landGaps records every gap the intake owes, trying again with a growing wait until each lands
// or ctx ends. The delivery that revealed a gap, and each after it, waits on the subscription's
// handler meanwhile, so none is acknowledged before the gap is recorded, and the durable delivers
// no more than the intake's in-flight slots (intakeMaxAckPending). It answers the last failure
// where ctx ended first; the gaps stay owed for the intake's next delivery, and the caller hands
// the message back. A process that stops with a gap owed loses it: nothing outside the process
// names the loss.
func (in *Intake) landGaps(ctx context.Context) error {
	if in.codegraphGap == nil {
		return nil
	}
	wait := gapRetryFirst
	for {
		err := in.handOwedGaps(ctx)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			in.tuning.log.Error(codegraphGapUnrecorded, "error", err)
			return err
		}
		in.tuning.log.Warn("dispatch delivery: a CodeGraph gap is not recorded yet; the delivery that revealed it waits", "error", err, "retry_in", wait)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			in.tuning.log.Error(codegraphGapUnrecorded, "error", err)
			return err
		case <-timer.C:
		}
		wait = min(2*wait, gapRetryLast)
	}
}

func (in *Intake) handOwedGaps(ctx context.Context) error {
	in.gaps.mu.Lock()
	defer in.gaps.mu.Unlock()
	for len(in.gaps.owed) > 0 {
		write, cancel := context.WithTimeout(ctx, intakeMessageTimeout)
		err := handGap(write, in.tuning.log, in.codegraphGap, in.gaps.owed[0])
		cancel()
		if err != nil {
			return err
		}
		in.gaps.owed = in.gaps.owed[1:]
	}
	return nil
}

// gapsLanded records the gaps the intake owes before the handler takes a delivery (landGaps).
func (d *intakeDelivery) gapsLanded() bool {
	return d.landGaps == nil || d.landGaps(d.handling) == nil
}

func createdPastReason(recorded uint64) string {
	if recorded == 0 {
		return "the delivery durable was created at the stream's next message with no start of its own"
	}
	return fmt.Sprintf("the delivery durable's saved start at stream sequence %d precedes the stream's retained messages", recorded)
}

// gapGivenUp records the CodeGraph gap of each part of GitHub's push that the intake gives up: the
// push part, or the envelope part of a branch push whose payload cannot be read, whose repository
// is then unknown.
func (in *Intake) gapGivenUp(handling context.Context, subject string, envelope *contracts.Envelope, givenUp []partFailure) error {
	if in.codegraphGap == nil || envelope.Source != "github" {
		return nil
	}
	for _, f := range givenUp {
		if f.part != partPush && (f.part != partEnvelope || !branchPushSubject(subject)) {
			continue
		}
		write, cancel := context.WithTimeout(handling, intakeMessageTimeout)
		err := handGap(write, in.tuning.log, in.codegraphGap, CodegraphGap{RepositoryID: pushRepositoryID([]byte(envelope.Payload)),
			Reason: fmt.Sprintf("the intake gave up the push %s: %v", envelope.SourceEventID, githubapp.ShownErr(f.err))})
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}

func branchPushSubject(subject string) bool {
	tokens := strings.Split(subject, ".")
	return len(tokens) == 7 && tokens[0] == "notifications" && tokens[1] == "github" && tokens[4] == "push" && tokens[5] == "branch"
}

// pushRepositoryID is the repository ID a push payload names, 0 where it names none.
func pushRepositoryID(payload []byte) int64 {
	var fields map[string]json.RawMessage
	if json.Unmarshal(payload, &fields) != nil {
		return 0
	}
	id, err := strconv.ParseInt(flatPayload(fields)["repository_id"], 10, 64)
	if err != nil || id < 0 {
		return 0
	}
	return id
}

// MarkCodegraphGaps supplies the CodeGraph scheduler's gap for a kept push that the reconcile gives
// up or lets expire, the gap the intake records for a push it gives up (IntakeDeps.CodegraphGap).
func (r *Reconcile) MarkCodegraphGaps(gap func(context.Context, CodegraphGap) (int64, error)) *Reconcile {
	r.codegraphGap = gap
	return r
}

// gapGivenUp records the CodeGraph gap of a kept push whose replay failed for good (err), before the
// reconcile deletes it. It answers false where the gap failed, and the caller then keeps the push
// owed, so the next replay gives it up and records the gap again. A kept payload with no repository
// ID, such as one whose envelope GitHub did not send (withoutRepositoryIdentity), records none.
func (r *Reconcile) gapGivenUp(ctx context.Context, delivery owedDelivery, err error) bool {
	if err == nil || delivery.Kind != "push" {
		return true
	}
	id := pushRepositoryID(delivery.Payload)
	if id <= 0 {
		return true
	}
	if gapErr := handGap(ctx, r.logger(), r.codegraphGap, CodegraphGap{RepositoryID: id,
		Reason: fmt.Sprintf("the reconcile gave up the kept push %s: %v", delivery.GUID, githubapp.ShownErr(err))}); gapErr != nil {
		r.logger().Warn("dispatch delivery: the CodeGraph gap of a given-up kept push is not recorded; the push stays owed", "delivery_guid", delivery.GUID, "error", gapErr)
		return false
	}
	return true
}

// gapExpiringPushes records the CodeGraph gap of each kept push that expireOwedDeliveries is about
// to delete, in the order and the batch it deletes them. A failure returns before anything is
// deleted, so the next pass records the gap again.
func (r *Reconcile) gapExpiringPushes(ctx context.Context, cutoff time.Time) error {
	if r.codegraphGap == nil {
		return nil
	}
	type expiring struct {
		GUID    string
		Payload []byte
	}
	rows, err := r.pool.Query(ctx, `
		select delivery_guid, payload from (
			select delivery_guid, payload, kind from delivery_owed_envelopes where owed_since < $1
			order by owed_since, delivery_guid limit $2
		) o where kind = 'push'`, cutoff, owedDeliveryBatch)
	if err != nil {
		return err
	}
	pushes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[expiring])
	if err != nil {
		return err
	}
	for _, push := range pushes {
		id := pushRepositoryID(push.Payload)
		if id <= 0 {
			continue
		}
		if err := handGap(ctx, r.logger(), r.codegraphGap, CodegraphGap{RepositoryID: id,
			Reason: "the kept push " + push.GUID + " expired with its work still owed"}); err != nil {
			return err
		}
	}
	return nil
}
