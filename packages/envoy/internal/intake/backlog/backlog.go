// Package backlog reports the operations that change a Pub/Sub work backlog.
package backlog

import (
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
)

type Operation string

const (
	StoreStarted Operation = "store_started"
	NotStored    Operation = "not_stored"
	Acknowledged Operation = "acknowledged"
)

type Producer string

const (
	Receiver Producer = "receiver"
	Resend   Producer = "resend"
	Listener Producer = "listener"
)

// Report records an operation at its effective time. Its zero value discards records.
type Report func(Operation, delivery.Lane, time.Time)

func (r Report) Record(op Operation, lane delivery.Lane, at time.Time) {
	if r != nil {
		r(op, lane, at)
	}
}

// ForQueues writes count-only lines for the Pub/Sub lanes among the validated addresses.
func ForQueues(w io.Writer, producer Producer, ciAddr, otherAddr string) Report {
	isPubSub := func(address string) bool {
		scheme, _, _ := strings.Cut(address, "://")
		return strings.EqualFold(scheme, "pubsub")
	}
	ci, other := isPubSub(ciAddr), isPubSub(otherAddr)
	if !ci && !other {
		return nil
	}
	var mu sync.Mutex
	unterminated := false
	return func(op Operation, lane delivery.Lane, at time.Time) {
		if !(ci && lane == delivery.LaneCI || other && lane == delivery.LaneOther) {
			return
		}
		line, err := json.Marshal(struct {
			Message   string        `json:"msg"`
			Operation Operation     `json:"operation"`
			Lane      delivery.Lane `json:"lane"`
			Producer  Producer      `json:"producer"`
			Time      time.Time     `json:"time"`
		}{
			Message: "intake backlog count", Operation: op, Lane: lane, Producer: producer, Time: at.UTC(),
		})
		if err != nil {
			slog.Warn("intake backlog count encode failed", "operation", op, "lane", lane, "producer", producer, "error", err)
			return
		}
		line = append(line, '\n')
		mu.Lock()
		if unterminated {
			line = append([]byte{'\n'}, line...)
		}
		n, err := w.Write(line)
		if n > 0 {
			unterminated = n < len(line) && line[n-1] != '\n'
		}
		mu.Unlock()
		if err == nil && n != len(line) {
			err = io.ErrShortWrite
		}
		if err != nil {
			slog.Warn("intake backlog count write failed", "operation", op, "lane", lane, "producer", producer, "error", err)
		}
	}
}
