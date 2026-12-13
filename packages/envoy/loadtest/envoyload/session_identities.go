package envoyload

import "fmt"

func init() {
	RegisterSessionIdentitySource("counters-events", counterSessionCounts)
}

// MakerSessionIdentities consumes identities provisioned before the cluster starts. Keeping the
// reservation on the workload, not the step, prevents a later phase from reusing a kept session.
type MakerSessionIdentities interface {
	NextSessionID(prefix string) (string, error)
}

var _ MakerSessionIdentities = (*workloadSessions)(nil)

func (s *workloadSessions) NextSessionID(prefix string) (string, error) {
	return s.work.sessionIdentities.next(prefix)
}

func counterSessionCounts(run *EffectiveRun) (map[string]int, error) {
	counts := map[string]int{}
	for _, phase := range run.Phases {
		for _, event := range phase.Events {
			reserved, err := counterEventSessionCounts(event)
			if err != nil {
				return nil, fmt.Errorf("phase %s event %s: %w", phase.Name, event.Name, err)
			}
			for prefix, count := range reserved {
				if count > int(^uint(0)>>1)-counts[prefix] {
					return nil, fmt.Errorf("phase %s event %s: session count overflows for prefix %s", phase.Name, event.Name, prefix)
				}
				counts[prefix] += count
			}
		}
	}
	return counts, nil
}

func counterEventSessionCounts(event ScheduledEvent) (map[string]int, error) {
	prefix, parameter, fallback := "", "", 1
	switch event.Name {
	case restartLostEvent:
		if after, _ := event.Params["register_after_alert"].(bool); after {
			return nil, nil
		}
		prefix, parameter = "restart-target", "count"
	case repairAtConfirmEvent:
		prefix, parameter = "restart-target", "count"
	case resumeSessionEvent:
		prefix, parameter = "restart-target", "sessions"
	case plantGapEvent:
		prefix = "plant-gap"
	case forgetThenCompleteEvent:
		prefix = "forget-then-complete"
	case plantUnrelayedAtBindEvent:
		prefix, parameter, fallback = "unrelayed", "planted", 0
	case keepOwedRecipientEvent:
		state := eventString(event.Params, "state")
		if state != registryLive && state != registryUnresponsive {
			return nil, nil
		}
		prefix = "owed-" + state
	case reapSessionsEvent:
		if await, _ := event.Params["await"].(bool); await {
			return nil, nil
		}
		prefix, parameter = "reap-target", "sessions"
	case nakRecipientEvent:
		prefix = "nak-recipient"
	case expireKeptCopiesEvent:
		return map[string]int{"expiry-sender": 1, "expiry-claimant": 1}, nil
	case deadLettersEvent:
		return map[string]int{"dead-letter-sender": 1, "dead-letter-claimant": 1}, nil
	case relayRefusalEvent:
		if eventString(event.Params, "reason") != relayRefusalTooLarge {
			return nil, nil
		}
		prefix = "relay-refusal"
	default:
		return nil, nil
	}
	count := 1
	if parameter != "" {
		var err error
		count, err = eventCount(event.Params, parameter, fallback)
		if err != nil {
			return nil, err
		}
	}
	return map[string]int{prefix: count}, nil
}
