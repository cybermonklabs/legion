//go:build testhooks

package cireconcile

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type passHooks struct {
	afterExpiryCheck func()
	afterHeadsListed func(heads []unreadHead)
	afterHeadLocked  func(repo string, number int, sha string)
	beforeClear      func(head unreadHead)
	beforeLedgerRead func(scopes []string)
	beforeAnswerWait func(running int)
	afterTakenUp     func(head contracts.CIHead, read bool)
}

func (h passHooks) runAfterExpiryCheck() {
	if h.afterExpiryCheck != nil {
		h.afterExpiryCheck()
	}
}

func (h passHooks) runAfterHeadsListed(heads []unreadHead) {
	if h.afterHeadsListed != nil {
		h.afterHeadsListed(heads)
	}
}

func (h passHooks) runAfterHeadLocked(repo string, number int, sha string) {
	if h.afterHeadLocked != nil {
		h.afterHeadLocked(repo, number, sha)
	}
}

func (h passHooks) runBeforeClear(head unreadHead) {
	if h.beforeClear != nil {
		h.beforeClear(head)
	}
}

func (h passHooks) runBeforeLedgerRead(scopes []string) {
	if h.beforeLedgerRead != nil {
		h.beforeLedgerRead(scopes)
	}
}

func (h passHooks) runBeforeAnswerWait(running int) {
	if h.beforeAnswerWait != nil {
		h.beforeAnswerWait(running)
	}
}

func (h passHooks) runAfterTakenUp(head contracts.CIHead, read bool) {
	if h.afterTakenUp != nil {
		h.afterTakenUp(head, read)
	}
}

// StampCarriedForTest writes the stamp a pass writes on a head whose webhooks carry its record,
// created at created in a bucket that keeps a record for kept. An end-to-end test that holds the
// CI reconcile's lease stamps a head through it, so the stamp stays the pass's own.
func StampCarriedForTest(ctx context.Context, pool *store.Pool, repo string, number int, sha string, created time.Time, kept time.Duration) error {
	head := unreadHead{repo: repo, number: number, sha: sha}
	if err := pool.QueryRow(ctx, `select ci_head_version from pull_request_heads where repo = $1 and number = $2 and head_sha = $3`,
		repo, number, sha).Scan(&head.headVersion); err != nil {
		return err
	}
	r := &Reconciler{Pool: pool, Logger: slog.Default()}
	r.stampRead(ctx, keptFor{kept: kept}, head, true, created, false)
	return nil
}

type keptFor struct {
	Writer
	kept time.Duration
}

func (w keptFor) MaxAge() (time.Duration, error) { return w.kept, nil }
