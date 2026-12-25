//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package outbox

import "github.com/sjawhar/envoy/internal/bus"

// stopPass stops a pass of sendChains once its ctx ended. It reads, without waiting, the answer of
// each relay launched ahead and of each chain in inflight whose current send is a relay, then stops
// the window (bus.Sender.Stop), then waits for the answer of each window send of a chain in
// inflight - its current send and each later send of its run - which the stopped window has given
// by then, and then waits for each relay launched ahead whose answer was not in to end, dropping
// that answer. Once it returns, the current send of every chain in inflight and each send of that
// chain issued behind it hold their answers, so sendChains settles them without waiting.
func stopPass(chains, inflight []*chain, sender bus.Sender) {
	var running []<-chan error
	for _, c := range chains {
		for _, send := range c.sends {
			if !send.launchedAhead {
				continue
			}
			if answer, in := takeAnswer(send); !in {
				running = append(running, answer)
			}
		}
	}
	for _, c := range inflight {
		if send := c.sends[c.next]; send.dest.intent != nil && !send.launchedAhead {
			takeAnswer(send)
		}
	}
	sender.Stop()
	for _, c := range inflight {
		for k := c.next; k < len(c.sends) && (k == c.next || c.sends[k].batched); k++ {
			if send := c.sends[k]; send.dest.intent == nil {
				send.answer = failedAnswer(<-send.answer)
			}
		}
	}
	for _, answer := range running {
		<-answer
	}
}

// firstAnswered returns the first chain of inflight whose current send's answer is in, and that
// answer.
func firstAnswered(inflight []*chain) (int, error, bool) {
	for index, c := range inflight {
		select {
		case err := <-c.sends[c.next].answer:
			return index, err, true
		default:
		}
	}
	return 0, nil, false
}

func answerAtStop(c *chain) error {
	select {
	case err := <-c.sends[c.next].answer:
		return err
	default:
		return bus.ErrWindowStopped
	}
}

func takeAnswer(send *chainSend) (<-chan error, bool) {
	answer := send.answer
	select {
	case err := <-answer:
		send.answer = failedAnswer(err)
		return answer, true
	default:
		send.answer = failedAnswer(bus.ErrWindowStopped)
		return answer, false
	}
}
