//go:build testhooks

package verification

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PassForTest runs one pass of the writer under lease, as Run does on a wake: a catch-up, then
// rounds until no due mark is left. It answers when the earliest kept mark falls due, or the zero
// time.
func (w *Writer) PassForTest(ctx context.Context, lease *pgxpool.Conn) time.Time {
	return w.pass(ctx, lease)
}

// logReadFaults holds, for each writer a test planted them in, the errors that its next reads of
// the journal after a publish step answer, one read each.
var logReadFaults struct {
	sync.Mutex
	next map[*Writer][]error
}

// failLogReads makes the writer's next reads of the journal after a publish step fail with errs,
// one read each, as a read that fails after GitHub took the write.
func (w *Writer) failLogReads(errs ...error) {
	logReadFaults.Lock()
	defer logReadFaults.Unlock()
	if logReadFaults.next == nil {
		logReadFaults.next = map[*Writer][]error{}
	}
	logReadFaults.next[w] = append(logReadFaults.next[w], errs...)
}

// logReadFault answers the next error a test planted for the writer's read of the journal after a
// publish step, or nil.
func (w *Writer) logReadFault() error {
	logReadFaults.Lock()
	defer logReadFaults.Unlock()
	errs := logReadFaults.next[w]
	if len(errs) == 0 {
		return nil
	}
	logReadFaults.next[w] = errs[1:]
	return errs[0]
}
