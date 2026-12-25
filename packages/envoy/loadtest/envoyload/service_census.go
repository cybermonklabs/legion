package envoyload

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
)

const (
	retentionConsumerNamePrefix  = "keep-to-max-age-g"
	exclusionRetentionConsumer   = "retention_consumer"
	exclusionUnreadConsumer      = "unread"
	exclusionCreatedAfterMessage = "created_after_message"
	exclusionNoMinuteFilter      = "no_same_minute_filter"
	exclusionOutsidePhase        = "outside_phase_window"
	exclusionRecreatedConsumer   = "recreated_consumer"
)

// ServiceConsumerObservation holds the consumer-list evidence used by the census.
// ReadAt is the reply time, not the time its evidence was uploaded.
type ServiceConsumerObservation struct {
	ReadAt             time.Time         `json:"read_at"`
	Durable            string            `json:"durable"`
	Metadata           map[string]string `json:"metadata"`
	FilterSubjects     []string          `json:"filter_subjects"`
	DeliveredStreamSeq uint64            `json:"delivered_stream_seq"`
}

// ServiceConsumerLifetime identifies one physical consumer generation by its exact creation instant.
type ServiceConsumerLifetime struct {
	Name         string                       `json:"name"`
	Created      time.Time                    `json:"created"`
	Observations []ServiceConsumerObservation `json:"observations"`
}

// ServiceConsumerEligibility preserves the lifetime identity of each message's service candidate.
type ServiceConsumerEligibility struct {
	Name     string
	Created  time.Time
	Eligible bool
	Reason   string
}

// ObserveServiceConsumer retains an independent copy of the census fields in info.
// The caller selects the notification stream; Stream may be absent in a monitoring reply.
func (l *RecipientLedger) ObserveServiceConsumer(readAt time.Time, info *jetstream.ConsumerInfo) {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := ServiceConsumerLifetime{Name: info.Name, Created: info.Created.UTC()}
	i, found := slices.BinarySearchFunc(l.serviceConsumers, key, func(lifetime *ServiceConsumerLifetime, key ServiceConsumerLifetime) int {
		return cmp.Or(strings.Compare(lifetime.Name, key.Name), lifetime.Created.Compare(key.Created))
	})
	if !found {
		l.serviceConsumers = slices.Insert(l.serviceConsumers, i, &ServiceConsumerLifetime{Name: key.Name, Created: key.Created})
	}
	lifetime := l.serviceConsumers[i]
	filters := info.Config.FilterSubjects
	if info.Config.FilterSubject != "" {
		filters = []string{info.Config.FilterSubject}
	}
	observation := ServiceConsumerObservation{
		ReadAt:             readAt.UTC(),
		Durable:            info.Config.Durable,
		DeliveredStreamSeq: info.Delivered.Stream,
	}
	var previous *ServiceConsumerObservation
	if n := len(lifetime.Observations); n > 0 {
		previous = &lifetime.Observations[n-1]
	}
	if previous != nil && slices.Equal(previous.FilterSubjects, filters) {
		observation.FilterSubjects = previous.FilterSubjects
	} else {
		observation.FilterSubjects = slices.Clone(filters)
		for _, filter := range filters {
			l.indexServiceConsumer(filter, lifetime)
		}
		if len(filters) == 0 {
			l.indexServiceConsumer(">", lifetime)
		}
	}
	if previous != nil && maps.Equal(previous.Metadata, info.Config.Metadata) {
		observation.Metadata = previous.Metadata
	} else {
		observation.Metadata = maps.Clone(info.Config.Metadata)
	}
	at, _ := slices.BinarySearchFunc(lifetime.Observations, observation.ReadAt, func(observed ServiceConsumerObservation, at time.Time) int {
		return observed.ReadAt.Compare(at)
	})
	lifetime.Observations = slices.Insert(lifetime.Observations, at, observation)
}

func (l *RecipientLedger) indexServiceConsumer(filter string, lifetime *ServiceConsumerLifetime) {
	index := l.serviceExact
	if strings.ContainsAny(filter, "*>") {
		index = l.serviceWildcard
	}
	if index[filter] == nil {
		index[filter] = make(map[*ServiceConsumerLifetime]bool)
	}
	index[filter][lifetime] = true
}

// ServiceConsumerInventory returns independent evidence copies from the inclusive phase window.
// Lifetimes are ordered by name and then creation time, including those with no matching messages.
func (l *RecipientLedger) ServiceConsumerInventory(from, until time.Time) []ServiceConsumerLifetime {
	l.mu.Lock()
	defer l.mu.Unlock()
	var inventory []ServiceConsumerLifetime
	for _, lifetime := range l.serviceConsumers {
		observations := lifetime.observationsInWindow(from, until)
		if len(observations) == 0 {
			continue
		}
		entry := ServiceConsumerLifetime{Name: lifetime.Name, Created: lifetime.Created, Observations: slices.Clone(observations)}
		for i := range entry.Observations {
			entry.Observations[i].Metadata = maps.Clone(entry.Observations[i].Metadata)
			entry.Observations[i].FilterSubjects = slices.Clone(entry.Observations[i].FilterSubjects)
		}
		inventory = append(inventory, entry)
	}
	return inventory
}

// EligibleRecipientsInWindow uses actual consumer-list evidence within [from, until].
// Session and role judgments use the same ledger state as EligibleRecipients.
func (l *RecipientLedger) EligibleRecipientsInWindow(msg StoredMessage, from, until time.Time) EligibleResult {
	return l.eligibleRecipients(msg, from, until, true)
}

func (l *RecipientLedger) observedServiceRecipients(msg StoredMessage, from, until time.Time, result *EligibleResult) {
	candidates := make(map[*ServiceConsumerLifetime]bool)
	maps.Copy(candidates, l.serviceExact[msg.Subject])
	for filter, lifetimes := range l.serviceWildcard {
		if subjectMatches(filter, msg.Subject) {
			maps.Copy(candidates, lifetimes)
		}
	}
	for _, lifetime := range slices.SortedFunc(maps.Keys(candidates), compareServiceConsumerLifetime) {
		reason := l.serviceConsumerExclusion(lifetime, msg, from, until)
		result.ServiceConsumers = append(result.ServiceConsumers, ServiceConsumerEligibility{
			Name: lifetime.Name, Created: lifetime.Created, Eligible: reason == "", Reason: reason,
		})
		if reason == "" {
			result.add(RecipientServiceDurable, lifetime.Name)
		} else {
			result.exclude(RecipientServiceDurable, lifetime.Name, reason)
		}
	}
}

func (l *RecipientLedger) serviceConsumerExclusion(lifetime *ServiceConsumerLifetime, msg StoredMessage, from, until time.Time) string {
	observations := lifetime.observationsInWindow(from, until)
	if len(observations) == 0 {
		return exclusionOutsidePhase
	}
	if strings.HasPrefix(lifetime.Name, retentionConsumerNamePrefix) {
		return exclusionRetentionConsumer
	}
	if strings.HasPrefix(lifetime.Name, consumernames.SessionFixedPrefix) || slices.ContainsFunc(observations, func(observation ServiceConsumerObservation) bool {
		return observation.Metadata[consumernames.SessionIDMetadataKey] != ""
	}) {
		return exclusionSessionDurable
	}
	if observations[0].Durable == "" {
		return exclusionEphemeral
	}
	if strings.HasPrefix(lifetime.Name, passedOverConsumerNamePrefix) {
		return exclusionPassedOver
	}
	if lifetime.Created.After(msg.StoredAt) {
		return exclusionCreatedAfterMessage
	}
	i, _ := slices.BinarySearchFunc(l.serviceConsumers, lifetime, compareServiceConsumerLifetime)
	for _, next := range l.serviceConsumers[i+1:] {
		if next.Name != lifetime.Name || next.Created.After(msg.StoredAt) {
			break
		}
		if len(next.observationsInWindow(from, until)) > 0 {
			return exclusionRecreatedConsumer
		}
	}
	minute := msg.StoredAt.UTC().Truncate(time.Minute)
	minuteReads := lifetime.observationsInWindow(minute, minute.Add(time.Minute-time.Nanosecond))
	minuteMatch := slices.ContainsFunc(minuteReads, func(observation ServiceConsumerObservation) bool {
		return !observation.ReadAt.Before(from) && !observation.ReadAt.After(until) && serviceFilterMatches(observation.FilterSubjects, msg.Subject)
	})
	if !minuteMatch {
		return exclusionNoMinuteFilter
	}
	for i := len(observations) - 1; i >= 0; i-- {
		if observations[i].DeliveredStreamSeq >= msg.StreamSeq {
			return ""
		}
	}
	return exclusionUnreadConsumer
}

func (lifetime *ServiceConsumerLifetime) observationsInWindow(from, until time.Time) []ServiceConsumerObservation {
	if from.After(until) {
		return nil
	}
	observations := lifetime.Observations
	start, _ := slices.BinarySearchFunc(observations, from, func(observed ServiceConsumerObservation, at time.Time) int {
		return observed.ReadAt.Compare(at)
	})
	end, _ := slices.BinarySearchFunc(observations[start:], until, func(observed ServiceConsumerObservation, at time.Time) int {
		if observed.ReadAt.After(at) {
			return 1
		}
		return -1
	})
	return observations[start : start+end]
}

func serviceFilterMatches(filters []string, subject string) bool {
	return len(filters) == 0 || slices.ContainsFunc(filters, func(filter string) bool {
		return subjectMatches(filter, subject)
	})
}

func compareServiceConsumerLifetime(a, b *ServiceConsumerLifetime) int {
	return cmp.Or(strings.Compare(a.Name, b.Name), a.Created.Compare(b.Created))
}
