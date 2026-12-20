package docs

import (
	"github.com/sjawhar/envoy/internal/metrics"
)

// SpellingEventsMetric counts the events of the documents' spellings by kind (the label event):
// each stop at the work bound or at H, each write that let go of its lock and spelled again, each
// settlement that deferred its version after its tries, and each request that spelled under its
// issue's owner lock after them. The alert reads the log lines of the same events, so it needs no
// scrape of this series.
const SpellingEventsMetric = "dispatch_document_spelling_events_total"

// The values of SpellingEventsMetric's label event.
const (
	spellingEventWorkBound = "work-bound"
	spellingEventHoldBound = "hold-bound"
	spellingEventRetry     = "retry"
	spellingEventDeferral  = "deferral"
	spellingEventUnderLock = "under-lock"
)

var spellingEvents = []string{spellingEventWorkBound, spellingEventHoldBound, spellingEventRetry, spellingEventDeferral, spellingEventUnderLock}

// RegisterSpellingEvents registers SpellingEventsMetric on registry, each of its events declared
// at 0, and counts the service's spelling events into it from then on.
func (s *Service) RegisterSpellingEvents(registry *metrics.Registry) {
	counter := registry.NewCounter(SpellingEventsMetric,
		"The documents' spelling events: each stop at the work bound or at the hold bound, each retry after a write's tree changed under it, each settlement's deferral and each request's spelling under its issue's owner lock.")
	for _, event := range spellingEvents {
		counter.Declare([2]string{"event", event})
	}
	s.spellEvents.Store(counter)
}

// countSpellingEvent counts one event of SpellingEventsMetric; a service whose series is not
// registered counts nothing.
func (s *Service) countSpellingEvent(event string) {
	s.spellEvents.Load().Inc([2]string{"event", event})
}
