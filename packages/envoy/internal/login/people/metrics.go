package people

import (
	"errors"
	"time"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/metrics"
)

// Cause is why a round of the Follower failed. Follower.Ask says which of the first five it was by an error
// that wraps it.
type Cause string

const (
	// Locked is Dispatch's refusal to answer while a change of its access data is open.
	Locked Cause = "locked"
	// Unavailable is another refusal of service.
	Unavailable Cause = "unavailable"
	// NoAnswer is no whole answer in the question's time, or one that came too late to count.
	NoAnswer Cause = "no_answer"
	// BadAnswer is an answer that does not read, that no configured key signed, or that is to another
	// question.
	BadAnswer Cause = "bad_answer"
	// IdentityRefused is a login's own account token that Dispatch refused, or that could not be read.
	IdentityRefused Cause = "identity_refused"
	// Database is a login's database that was not read or written, or that holds a list that does not read.
	Database Cause = "database"
	// CutsNotBegun is a list that is stored and whose cuts nothing has begun with, so that nothing more is
	// asked.
	CutsNotBegun Cause = "cuts_not_begun"
)

// Error is the cause's word, as the metric's label has it.
func (c Cause) Error() string { return string(c) }

func causeOf(err error) Cause {
	if cause, known := errors.AsType[Cause](err); known {
		return cause
	}
	switch {
	case errors.Is(err, ErrCutsPending):
		return CutsNotBegun
	case errors.Is(err, ErrSource):
		return Database
	case errors.Is(err, accesswire.ErrSignature), errors.Is(err, accesswire.ErrOtherQuestion), errors.Is(err, accesswire.ErrList):
		return BadAnswer
	case errors.Is(err, ErrOldRequest):
		return NoAnswer
	}
	return Database
}

// Metrics tells how a Follower's rounds ended and when the stored contact with Dispatch is from. A nil
// Metrics counts nothing.
type Metrics struct {
	answers, failures *metrics.Counter
	contact           *metrics.Gauge
}

// NewMetrics registers a follower's metrics, with each count and the contact at 0. A login that follows no
// Dispatch registers none, so that no alarm on the contact sounds for it.
func NewMetrics(registry *metrics.Registry) *Metrics {
	m := &Metrics{
		answers: registry.NewCounter("broker_nats_access_list_answers_total",
			"Verified answers of Dispatch to the auth service's question for its access list, by outcome."),
		failures: registry.NewCounter("broker_nats_access_list_failures_total",
			"Rounds of the auth service's question for Dispatch's access list that failed, by cause."),
		contact: registry.NewGauge("broker_nats_access_list_contact_timestamp_seconds",
			"When the question was sent that Dispatch's newest usable answer is to, by the clock of the login's database, as sign-ins count it: with the cut of connections on, no answer whose cuts have not begun. 0 before the first."),
	}
	for _, outcome := range []accesswire.Outcome{accesswire.Current, accesswire.Renumbered, accesswire.NewList, accesswire.ListMissing,
		accesswire.Late, accesswire.Contradicts, accesswire.Unknown} {
		m.answers.Declare([2]string{"outcome", string(outcome)})
	}
	for _, cause := range []Cause{Locked, Unavailable, NoAnswer, BadAnswer, IdentityRefused, Database, CutsNotBegun} {
		m.failures.Declare([2]string{"cause", string(cause)})
	}
	return m
}

func (m *Metrics) count(outcome accesswire.Outcome, err error) {
	if m == nil {
		return
	}
	if outcome != "" {
		m.answers.Inc([2]string{"outcome", string(outcome)})
	}
	if err != nil {
		m.failures.Inc([2]string{"cause", string(causeOf(err))})
	}
}

func (m *Metrics) contactAt(at *time.Time) {
	if m == nil || at == nil {
		return
	}
	m.contact.Set(at.Unix())
}
