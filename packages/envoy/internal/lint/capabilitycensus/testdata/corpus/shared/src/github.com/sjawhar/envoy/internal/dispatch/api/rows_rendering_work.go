package api

import (
	"context"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// goingError's Error starts a goroutine. No route of the tree reaches it, and the installers'
// walks leave out a rendering method a call runs by dispatch, so the census holds every such
// method of the module to doing no work another request can share.
type goingError struct{ reason string }

// corpus: shared/error-method-starts-a-goroutine
func (e goingError) Error() string {
	go audit(e.reason)
	return e.reason
}

// audit stands for work a goroutine does.
func audit(reason string) {}

// flightError's Error hands a function to a singleflight group, which runs it once for every
// caller that joins its key.
type flightError struct{ key string }

// corpus: shared/error-method-calls-a-singleflight-group
func (e flightError) Error() string {
	shareFlights.Do(e.key, func() (any, error) { return nil, nil })
	return e.key
}

// helperError's Error calls a helper of the module that starts a goroutine: the census walks the
// functions a method that renders or unwraps a value runs, and holds them to the same.
type helperError struct{ reason string }

// corpus: shared/error-method-calls-a-helper-that-starts-a-goroutine
func (e helperError) Error() string {
	auditLater(e.reason)
	return e.reason
}

// auditLater starts audit on a goroutine of its own.
func auditLater(reason string) {
	go audit(reason)
}

type waitGroupError struct{ reason string }

// corpus: shared/error-method-calls-a-helper-that-starts-a-wait-group-goroutine
func (e waitGroupError) Error() string {
	waitLater(e.reason)
	return e.reason
}

var waitAudits sync.WaitGroup

func waitLater(reason string) {
	waitAudits.Go(func() { audit(reason) })
}

// auditedError's Error calls a method of package store that starts a goroutine, which the census
// reads from the fact store's pass exports.
type auditedError struct {
	reason  string
	auditor *store.Auditor
}

// corpus: shared/error-method-calls-a-method-of-another-package-that-starts-a-goroutine
func (e auditedError) Error() string {
	e.auditor.Later(e.reason)
	return e.reason
}

// waitingError's Error hands its context to context.AfterFunc, which runs its function on a
// goroutine of its own once the context ends.
type waitingError struct{ ctx context.Context }

// corpus: shared/error-method-runs-a-context-after-func
func (e waitingError) Error() string {
	stop := context.AfterFunc(e.ctx, func() { audit("ended") })
	stop()
	return "waiting"
}

// readingError's Error reads a row: a call outside the module or through the error interface
// runs it with no edge the walks follow, so the census holds every such method to reading none.
type readingError struct{ key string }

// corpus: shared/error-method-reads-a-row
func (e readingError) Error() string {
	var title string
	_ = sharedPool.QueryRow(context.Background(), "select title from issues where key = $1", e.key).Scan(&title)
	return title
}

// lookupError's Error calls a helper of the module that reads a row, which the census holds to
// reading none too.
type lookupError struct{ key string }

// corpus: shared/error-method-calls-a-helper-that-reads-a-row
func (e lookupError) Error() string {
	return issueTitle(e.key)
}

// issueTitle reads the title of the issue key names.
func issueTitle(key string) string {
	var title string
	_ = sharedPool.QueryRow(context.Background(), "select title from issues where key = $1", key).Scan(&title)
	return title
}
