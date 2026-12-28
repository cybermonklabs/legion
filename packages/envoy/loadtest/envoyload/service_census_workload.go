package envoyload

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
)

func (w *loadWorkload) observeConsumers(read consumerRead, survivors killWindowRead, killed bool) {
	if !killed {
		for _, page := range read.pages {
			answered := read.requests[page.slot].AnsweredAt
			if answered == nil || page.stream != bus.Stream {
				continue
			}
			for _, info := range page.healthy {
				w.observeConsumer(*answered, info)
			}
		}
		for _, direct := range read.directReads {
			answered := read.requests[direct.slot].AnsweredAt
			if direct.value != nil && answered != nil && direct.stream == bus.Stream {
				w.observeConsumer(*answered, direct.value)
			}
		}
		return
	}
	for _, answer := range survivors.answers {
		for _, page := range answer.pages {
			if page.read.CompletedAt == nil {
				continue
			}
			var reply struct {
				Accounts []struct {
					Streams []struct {
						Name      string                    `json:"name"`
						Consumers []*jetstream.ConsumerInfo `json:"consumer_detail"`
					} `json:"stream_detail"`
				} `json:"account_details"`
			}
			if json.Unmarshal(page.raw, &reply) != nil {
				continue
			}
			for _, account := range reply.Accounts {
				for _, stream := range account.Streams {
					if stream.Name != bus.Stream {
						continue
					}
					for _, info := range stream.Consumers {
						if info != nil {
							w.observeConsumer(*page.read.CompletedAt, info)
						}
					}
				}
			}
		}
	}
}

func (w *loadWorkload) observeConsumer(readAt time.Time, info *jetstream.ConsumerInfo) {
	if info == nil || info.Name == "" {
		return
	}
	w.streamReads.observe(readAt, info)
	if isSessionConsumer(info) {
		return
	}
	w.ledger.ObserveServiceConsumer(readAt, info)
}

func isSessionConsumer(info *jetstream.ConsumerInfo) bool {
	return strings.HasPrefix(info.Name, consumernames.SessionFixedPrefix) || info.Config.Metadata[consumernames.SessionIDMetadataKey] != ""
}

type serviceConsumerPhase struct {
	From      time.Time                   `json:"from"`
	Until     time.Time                   `json:"until"`
	Stored    int                         `json:"stored"`
	Consumers []serviceConsumerComparison `json:"consumers"`
}

type serviceConsumerComparison struct {
	Name                  string         `json:"name"`
	Created               time.Time      `json:"created"`
	Durable               string         `json:"durable"`
	Samples               int            `json:"samples"`
	FirstReadAt           time.Time      `json:"first_read_at"`
	LastReadAt            time.Time      `json:"last_read_at"`
	FilterSubjects        []string       `json:"filter_subjects"`
	MaxDeliveredStreamSeq uint64         `json:"max_delivered_stream_seq"`
	Eligible              int            `json:"eligible"`
	Excluded              map[string]int `json:"excluded"`
}

type serviceConsumerKey struct {
	name    string
	created time.Time
}

func (w *loadWorkload) serviceConsumerCensus(stored []StoredMessage, from, until time.Time) serviceConsumerPhase {
	census := serviceConsumerPhase{From: from, Until: until, Stored: len(stored), Consumers: []serviceConsumerComparison{}}
	indices := make(map[serviceConsumerKey]int)
	for _, lifetime := range w.ledger.ServiceConsumerInventory(from, until) {
		first := lifetime.Observations[0]
		last := lifetime.Observations[len(lifetime.Observations)-1]
		filters := []string{}
		seenFilters := map[string]bool{}
		var maxDelivered uint64
		for _, obs := range lifetime.Observations {
			if obs.DeliveredStreamSeq > maxDelivered {
				maxDelivered = obs.DeliveredStreamSeq
			}
			for _, f := range obs.FilterSubjects {
				if !seenFilters[f] {
					seenFilters[f] = true
					filters = append(filters, f)
				}
			}
		}
		slices.Sort(filters)
		excluded := map[string]int{}
		if len(stored) > 0 {
			excluded["filter_mismatch"] = len(stored)
		}
		indices[serviceConsumerKey{lifetime.Name, lifetime.Created}] = len(census.Consumers)
		census.Consumers = append(census.Consumers, serviceConsumerComparison{
			Name:                  lifetime.Name,
			Created:               lifetime.Created,
			Durable:               first.Durable,
			Samples:               len(lifetime.Observations),
			FirstReadAt:           first.ReadAt,
			LastReadAt:            last.ReadAt,
			FilterSubjects:        filters,
			MaxDeliveredStreamSeq: maxDelivered,
			Excluded:              excluded,
		})
	}
	for _, message := range stored {
		eligible := w.ledger.EligibleRecipientsInWindow(message, from, until)
		w.tracker.RecordEligibleRecipients(message.StreamSeq, eligible.ByKind)
		for _, candidate := range eligible.ServiceConsumers {
			index, present := indices[serviceConsumerKey{candidate.Name, candidate.Created}]
			if !present {
				continue
			}
			comparison := &census.Consumers[index]
			if n := comparison.Excluded["filter_mismatch"] - 1; n > 0 {
				comparison.Excluded["filter_mismatch"] = n
			} else {
				delete(comparison.Excluded, "filter_mismatch")
			}
			if candidate.Eligible {
				comparison.Eligible++
			} else {
				comparison.Excluded[candidate.Reason]++
			}
		}
	}
	return census
}
