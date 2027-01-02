package mergebotgithub

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// heldHead is a head whose stored runs only first receipts hold (cievents.StoredRuns.
// HeldByFirstReceipts): receipts the listener stored before it published their copies, with no copy
// accepted. Such a receipt holds the runs as main's receipt holds them at the same position of the
// receipt stream, so the reads ask GitHub there as main's do. It can stay where the listener ended
// between its two receipts, until the ends of its hold (20270101091002_ci_receipt_copy_proof), so the
// reads keep GitHub's answer of the head under its evidence generation, which each applied receipt or
// copy that changes the head raises: such a receipt costs each read of the head one answer from GitHub
// (keptAnswers).
type heldHead struct {
	repo, sha, event string
	generation       int64
}

// answerKey is a kept answer: the read that asked it (runs for delivery.ListRunsAt, merge_group for
// delivery.ListMergeGroupRuns, event_runs for EventRuns) and its held head.
type answerKey struct {
	read string
	head heldHead
}

const keptAnswersMost = 4096

// keptAnswers holds GitHub's 4096 newest answers of held heads; an older generation's answer is
// never read again and leaves first.
type keptAnswers struct {
	mu      sync.Mutex
	answers map[answerKey]any
	order   []answerKey
}

func (k *keptAnswers) get(key answerKey) (any, bool) {
	if k == nil {
		return nil, false
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	answer, ok := k.answers[key]
	return answer, ok
}

func (k *keptAnswers) keep(key answerKey, answer any) {
	if k == nil {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.answers == nil {
		k.answers = map[answerKey]any{}
	}
	if _, held := k.answers[key]; !held {
		k.order = append(k.order, key)
		if len(k.order) > keptAnswersMost {
			delete(k.answers, k.order[0])
			k.order = slices.Delete(k.order, 0, 1)
		}
	}
	k.answers[key] = answer
}

// keptAnswer is ask's answer, kept under held where held names a head that only first receipts hold
// (heldHead); a nil held asks each time, as main's reads do. A failed ask keeps nothing.
func keptAnswer[E any](r Reads, held *heldHead, read string, ask func() ([]E, error)) ([]E, error) {
	if held == nil {
		return ask()
	}
	key := answerKey{read: read, head: *held}
	key.head.repo = strings.ToLower(key.head.repo)
	if answer, ok := r.held.get(key); ok {
		if answer, ok := answer.([]E); ok {
			return slices.Clone(answer), nil
		}
	}
	answer, err := ask()
	if err == nil {
		r.held.keep(key, slices.Clone(answer))
	}
	return answer, err
}

// listRunsAt is delivery.ListRunsAt of event's runs at sha, kept while held stands (keptAnswer).
func (r Reads) listRunsAt(ctx context.Context, owner, name, event, sha string, held *heldHead) ([]delivery.FetchedRun, error) {
	return keptAnswer(r, held, "runs", func() ([]delivery.FetchedRun, error) {
		return delivery.ListRunsAt(ctx, r.clock, r.client, owner, name, event, sha)
	})
}

// listMergeGroupRuns is delivery.ListMergeGroupRuns at sha, kept while held stands (keptAnswer).
func (r Reads) listMergeGroupRuns(ctx context.Context, owner, name, sha string, held *heldHead) ([]delivery.FetchedRun, error) {
	return keptAnswer(r, held, mergeGroupEvent, func() ([]delivery.FetchedRun, error) {
		return delivery.ListMergeGroupRuns(ctx, r.clock, r.client, owner, name, sha)
	})
}

// keptEventRuns is EventRuns of event's runs at sha, kept while held stands (keptAnswer): its listing
// and the first attempt of each re-run run it reads.
func (r Reads) keptEventRuns(ctx context.Context, repo, sha, event string, held *heldHead) ([]mergebot.StagingRun, error) {
	return keptAnswer(r, held, "event_runs", func() ([]mergebot.StagingRun, error) {
		return r.EventRuns(ctx, repo, sha, event)
	})
}
