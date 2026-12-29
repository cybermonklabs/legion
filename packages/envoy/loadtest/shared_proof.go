package main

import (
	"fmt"
	"math"
	"slices"
	"strings"
)

const measureSharedProof = "outbox.shared_proof"

func sharedProofMeasures(in judgeInput, measures []measure) []measure {
	if !in.SharedProof {
		return nil
	}
	required := []string{measureAchievedSpike, measureAchievedOwner, measureAchievedTransaction, measureAttributionCommitToAck, "outbox.sampler", "outbox.clocks", "outbox.oldest_owner_destination.age.p99", "outbox.oldest_owner_destination.burst_age.p99", "live.bus.p99", "outbox.commit_to_bus_ack.count", "outbox.commit_to_bus_ack.population", "outbox.nats_rtt.before", "outbox.nats_rtt.load", "outbox.nats_rtt.after", "outbox.destination.owner_topic.publish_round_trip.count"}
	for _, kind := range outboxDestinationKinds {
		required = append(required, fmt.Sprintf("outbox.destination.%s.oldest_age.p99", kind), fmt.Sprintf("outbox.destination.%s.burst_oldest_age.p99", kind), fmt.Sprintf("outbox.destination.%s.unsent.max", kind))
	}
	m := measure{ID: measureSharedProof, Gated: true, State: measurePass, Reason: "shared-run committed bursts, direct NATS RTT, both oldest-owner windows, destination backlog and complete bus acknowledgement evidence"}
	var missing, failed []string
	for _, id := range required {
		i := slices.IndexFunc(measures, func(m measure) bool { return m.ID == id })
		if i < 0 || measures[i].State == measureUnmeasured || measures[i].State == measureAcceptedException {
			missing = append(missing, id)
		} else if measures[i].State != measurePass {
			failed = append(failed, id)
		}
	}
	for _, id := range []string{measureAttributionCommitToAck, "outbox.destination.owner_topic.publish_round_trip.count"} {
		i := slices.IndexFunc(measures, func(m measure) bool { return m.ID == id })
		if i < 0 || measures[i].State != measurePass {
			continue
		}
		v := measures[i].Value
		if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
			missing = append(missing, id)
		} else if (id == measureAttributionCommitToAck && (*v < 0 || *v > 1)) || (id != measureAttributionCommitToAck && *v <= 0) {
			failed = append(failed, id)
		}
	}
	if in.OutboxSampler == nil || !in.OutboxSampler.FractionalAge || outboxSamplerMeasure(in.OutboxSampler, in.ProductCommit).State != measurePass {
		missing = append(missing, "fractional destination ages and matching product/sampler source")
	}
	loadPods := 0
	for _, r := range in.NATSRTT {
		if r.Phase == "load" {
			loadPods++
			if r.At.Before(in.Measured.From) || !r.At.Before(in.Measured.To) {
				missing = append(missing, "RTT under-load timestamp")
			}
		}
	}
	if loadPods == 0 {
		missing = append(missing, "RTT under-load population")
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
