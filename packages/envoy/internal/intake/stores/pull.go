package stores

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
)

type pullRequest struct {
	Expires  time.Duration `json:"expires,omitempty"`
	Batch    int           `json:"batch"`
	MaxBytes int           `json:"max_bytes,omitempty"`
	NoWait   bool          `json:"no_wait,omitempty"`
}

const pendingMsgsHeader = "Nats-Pending-Messages"

// FetchPull pulls up to batch messages within maxBytes from stream's durable consumer using a fresh
// reply inbox per request. On replicated JetStream consumers (Replicas > 1), nats-server queues
// user deliveries behind Raft quorum before writing them to the inbox, but writes 409 Batch
// Completed and 409 Message Size Exceeds MaxBytes immediately ahead of those replicated deliveries.
// Legacy nats.go Subscription.Fetch aborts on that early 409 with zero messages and discards the
// in-flight batch, and its shared wildcard inbox also lets a trailing 409 leak across fetches.
// FetchPull isolates each request's inbox and uses Nats-Pending-Msgs to keep reading until every
// assigned delivery arrives.
func FetchPull(ctx context.Context, nc *nats.Conn, stream, durable string, batch, maxBytes int) ([]*nats.Msg, error) {
	if nc == nil {
		return nil, nats.ErrBadSubscription
	}
	if batch < 1 || maxBytes < 0 {
		return nil, nats.ErrInvalidArg
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	waitCtx, cancelWait := context.WithCancel(ctx)
	defer cancelWait()

	var disconnected atomic.Bool
	statusChanged := nc.StatusChanged()
	go func() {
		select {
		case <-waitCtx.Done():
		case <-statusChanged:
			disconnected.Store(true)
			cancelWait()
		}
		nc.RemoveStatusListener(statusChanged)
	}()

	nextSubject := "$JS.API.CONSUMER.MSG.NEXT." + stream + "." + durable

	attempt := func(noWait bool) ([]*nats.Msg, bool, error) {
		inbox := nc.NewInbox()
		ch := make(chan *nats.Msg, batch+4)
		sub, err := nc.ChanSubscribe(inbox, ch)
		if err != nil {
			return nil, false, err
		}
		defer func() { _ = sub.Unsubscribe() }()

		expires := 5 * time.Second
		if deadline, ok := waitCtx.Deadline(); ok {
			ttl := time.Until(deadline)
			if ttl <= 0 {
				return nil, false, waitCtx.Err()
			}
			margin := min(time.Duration(float64(ttl)*0.1), 5*time.Second)
			expires = ttl - margin
			if expires <= 0 {
				expires = ttl
			}
		}

		req, err := json.Marshal(pullRequest{
			Expires:  expires,
			Batch:    batch,
			MaxBytes: maxBytes,
			NoWait:   noWait,
		})
		if err != nil {
			return nil, false, err
		}
		if err := nc.PublishRequest(nextSubject, inbox, req); err != nil {
			return nil, false, err
		}

		msgs := make([]*nats.Msg, 0, batch)
		target := batch
		for len(msgs) < target {
			select {
			case msg, ok := <-ch:
				if !ok {
					return msgs, false, nats.ErrBadSubscription
				}
				if status := msg.Header.Get("Status"); len(msg.Data) == 0 && status != "" {
					switch status {
					case "100":
						continue
					case "503":
						return msgs, false, nats.ErrNoResponders
					case "404", "408":
						if noWait && len(msgs) == 0 {
							return nil, true, nil
						}
						if len(msgs) > 0 {
							return msgs, false, nil
						}
						return nil, false, nats.ErrTimeout
					case "409":
						descr := msg.Header.Get("Description")
						lower := strings.ToLower(descr)
						switch {
						case strings.Contains(lower, "batch completed"):
							if assigned, ok := assignedCount(msg, batch); ok && assigned < target {
								target = assigned
							}
							if len(msgs) >= target {
								return msgs, false, nil
							}
							continue
						case strings.Contains(lower, "message size exceeds maxbytes"):
							if assigned, ok := assignedCount(msg, batch); ok {
								if assigned == 0 {
									return nil, false, fmt.Errorf("nats: %s", descr)
								}
								if assigned < target {
									target = assigned
								}
								if len(msgs) >= target {
									return msgs, false, nil
								}
								continue
							}
							if len(msgs) > 0 {
								return msgs, false, nil
							}
							return nil, false, fmt.Errorf("nats: %s", descr)
						case strings.Contains(lower, "consumer deleted"):
							return msgs, false, nats.ErrConsumerDeleted
						case strings.Contains(lower, "leadership change"):
							return msgs, false, nats.ErrConsumerLeadershipChanged
						default:
							return msgs, false, fmt.Errorf("nats: %s", descr)
						}
					default:
						return msgs, false, fmt.Errorf("nats: %s", msg.Header.Get("Description"))
					}
				}
				msgs = append(msgs, msg)
			case <-waitCtx.Done():
				return msgs, false, waitCtx.Err()
			}
		}
		return msgs, false, nil
	}

	msgs, retryWaiting, err := attempt(batch > 1)
	if retryWaiting && len(msgs) == 0 && err == nil && waitCtx.Err() == nil {
		msgs, _, err = attempt(false)
	}
	if len(msgs) > 0 {
		return msgs, nil
	}
	if disconnected.Load() {
		return nil, nats.ErrFetchDisconnected
	}
	if err == nil && errors.Is(waitCtx.Err(), context.Canceled) {
		return nil, context.Canceled
	}
	return nil, err
}

func assignedCount(msg *nats.Msg, batch int) (int, bool) {
	raw := msg.Header.Get(pendingMsgsHeader)
	if raw == "" {
		return 0, false
	}
	pending, err := strconv.Atoi(raw)
	if err != nil || pending < 0 || pending > batch {
		return 0, false
	}
	return batch - pending, true
}
