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

var logReadFaults struct {
	sync.Mutex
	next map[*Writer][]error
}

func (w *Writer) failLogReads(errs ...error) {
	logReadFaults.Lock()
	defer logReadFaults.Unlock()
	if logReadFaults.next == nil {
		logReadFaults.next = map[*Writer][]error{}
	}
	logReadFaults.next[w] = append(logReadFaults.next[w], errs...)
}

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
