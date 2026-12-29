package main

import (
	"fmt"
	"slices"
	"strings"
)

const measureSharedProof = "outbox.shared_proof"

func sharedProofMeasures(in judgeInput, measures []measure) []measure {
	if !in.SharedProof {
		return nil
	}
	required := []string{measureAchievedSpike, measureAchievedOwner, measureAchievedTransaction, measureAttributionCommitToAck, "outbox.sampler", "outbox.oldest_owner_destination.age.p99", "live.bus.p99", "outbox.commit_to_bus_ack.count", "outbox.nats_rtt.before", "outbox.nats_rtt.after", "outbox.destination.owner_topic.publish_round_trip.count"}
	for _, kind := range outboxDestinationKinds {
		required = append(required, fmt.Sprintf("outbox.destination.%s.oldest_age.p99", kind), fmt.Sprintf("outbox.destination.%s.burst_oldest_age.p99", kind), fmt.Sprintf("outbox.destination.%s.unsent.max", kind))
	}
	m := measure{ID: measureSharedProof, Gated: true, State: measurePass, Reason: "required shared-run committed bursts, direct NATS RTT, bounded oldest owner, destination backlog and bus acknowledgement evidence"}
	var missing, failed []string
	for _, id := range required {
		i := slices.IndexFunc(measures, func(m measure) bool { return m.ID == id })
		if i < 0 || measures[i].State == measureUnmeasured || measures[i].State == measureAcceptedException {
			missing = append(missing, id)
		} else if measures[i].State != measurePass {
			failed = append(failed, id)
		}
	}
	if len(missing) > 0 {
		m.State = measureUnmeasured
		m.Reason += "; unavailable: " + strings.Join(missing, ", ")
	}
	if len(failed) > 0 {
		m.State = measureFail
		m.Reason += "; failed: " + strings.Join(failed, ", ")
	}
	return []measure{m}
}
