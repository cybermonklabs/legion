package mergewindowreplay

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// Canonical answer identities and batch bounds are the worker's, not replay rules.
const (
	MethodVersion = conflicts.MethodVersion
	MaxBatchSize  = conflicts.MaxBatchSize
)

type (
	ConflictResponse     = conflicts.Response
	ForwardMergeResponse = conflicts.ForwardMergeResponse
)

// LocalExecutor is the explicit filesystem/Git boundary for a captured clone.
// It answers real directional questions, without HTTP or JSON. Its only origin
// is a fresh file:// repository; neither the source's remotes nor credentials
// are imported. Missing commits or blobs remain per-answer errors.
// A LocalExecutor has no usable zero value.
type LocalExecutor struct {
	mu     sync.RWMutex
	root   string
	repo   string
	origin *conflicts.ReadOnlyOrigin
	worker *conflicts.Batch
	closed bool
}

// NewLocalExecutor creates fresh owned scratch under an existing caller-owned
// scratchParent, outside capturedPath and its common object store. capturedPath
// may name a bare clone, a regular clone or a linked worktree. It is only read.
// parallel has NewHandler's meaning; 0 uses GOMAXPROCS. Close must be called.
func NewLocalExecutor(ctx context.Context, capturedPath, repo, scratchParent string, parallel int) (*LocalExecutor, error) {
	if scratchParent == "" {
		return nil, errors.New("local Git executor requires a scratch parent")
	}
	parent, err := filepath.Abs(scratchParent)
	if err != nil {
		return nil, fmt.Errorf("resolve local Git scratch parent: %w", err)
	}
	origin, err := conflicts.OpenReadOnlyOrigin(ctx, capturedPath, repo, parent)
	if err != nil {
		return nil, err
	}
	root, err := os.MkdirTemp(parent, "mwr-local-*")
	if err != nil {
		return nil, errors.Join(fmt.Errorf("create local Git scratch: %w", err), origin.Close())
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(err, os.RemoveAll(root), origin.Close())
	}
	return &LocalExecutor{root: root, repo: repo, origin: origin, worker: conflicts.NewBatch(root, origin.URL(), parallel)}, nil
}

// Conflicts asks at base, preserving Below/Head/Protected direction, question
// order, method identity, validation and the canonical bound of MaxBatchSize.
// Git failures are error answers; invalid requests and cancellation return errors.
func (e *LocalExecutor) Conflicts(ctx context.Context, base string, questions []Question) (ConflictResponse, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.closed {
		return ConflictResponse{}, os.ErrClosed
	}
	return e.worker.Conflicts(ctx, conflicts.Request{Repo: e.repo, Base: base, Questions: questions})
}

// ForwardMerges asks From/To pairs at their planned base. A successful answer
// retains its complete non-nil conflict-merge list; no accounts are inferred.
func (e *LocalExecutor) ForwardMerges(ctx context.Context, base string, pairs []ForwardMergePair) (ForwardMergeResponse, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.closed {
		return ForwardMergeResponse{}, os.ErrClosed
	}
	return e.worker.ForwardMerges(ctx, conflicts.ForwardMergeRequest{Repo: e.repo, Base: base, Pairs: pairs})
}

// Close stops new calls, waits for in-flight calls and canonical maintenance,
// then removes only this executor's worker and origin directories. It never
// removes scratchParent, capturedPath, or caller-created sibling inputs.
// Repeated calls are harmless. Calls after Close return os.ErrClosed.
func (e *LocalExecutor) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil
	}
	e.closed = true
	e.worker.WaitMaintenance()
	return errors.Join(os.RemoveAll(e.root), e.origin.Close())
}
