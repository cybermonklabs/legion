package outbox

const (
	defaultLaneWindow = 2 * batchSize
	// A fast batch costs two round trips, its first message's answer and its commit's, so a shorter
	// run goes one at a time.
	minLaneBatch = 3
)

func (d Deps) laneWindow() int {
	if d.LaneWindow == 0 {
		return defaultLaneWindow
	}
	return d.LaneWindow
}

// A forward, relay or copy decided at send time needs its own send in the chain's order.
func laneRun(c *chain, window int) []*chainSend {
	end := c.next
	for end < len(c.sends) && end-c.next < window && batchable(c.sends[end]) {
		end++
	}
	return c.sends[c.next:end]
}

func batchable(send *chainSend) bool {
	dest := send.dest
	return dest.key() == ownerTopicKey && dest.forward == nil && dest.intent == nil &&
		dest.postIntentComment == "" && (send.after == nil || send.after.passed())
}

type batchRun struct {
	done chan struct{}
}

// Buffered answers let a held-back chain leave them unread without leaking the batch's goroutine.
func launchRun(sends []*chainSend, outcome func() (covered int, err error)) *batchRun {
	run := &batchRun{done: make(chan struct{})}
	answers := make([]chan error, len(sends))
	for i, send := range sends {
		answers[i] = make(chan error, 1)
		send.answer, send.run = answers[i], run
	}
	go func() {
		defer close(run.done)
		covered, err := outcome()
		for i, answer := range answers {
			if i < covered {
				answer <- nil
			} else {
				answer <- err
			}
		}
	}()
	return run
}
