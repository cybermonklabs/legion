package handover

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
)

// The coverage protocol's names, as Dispatch's grant and the processor's hold them (R11): the ask
// a Dispatch replica under DISPATCH_CI_LOOPS=intake publishes, which no stream captures, and the
// family its reply subjects are of (internal/bus's IntakeCoverageAskSubject).
const (
	CoverageAskSubject = "envoy.intake.coverage.ask"
	// AnswerWithin is how soon after an ask's receipt the holder of the reconcile lease answers.
	AnswerWithin = time.Second
	// EndedWithin is how far back an answer names the repositories whose coverage ended.
	EndedWithin = 2 * time.Minute
)

// CoverageAnswer is one answer to a coverage ask, a JSON body: the repositories the processor
// covers at the moment it answers, and those whose coverage it ended in the EndedWithin before,
// each owner/repository. Dispatch's coverage view decodes the same shape.
type CoverageAnswer struct {
	Covered []string `json:"covered"`
	Ended   []string `json:"ended"`
}

// Coverage is what the processor covers, which its reconcile serves (p-reads): a repository is
// covered once a live grant names it and a reconcile of it under that grant finished, for as long
// as both hold, and in memory alone, so after a restart nothing is covered until its first
// reconcile finishes.
type Coverage interface {
	// Coverage answers the repositories covered at now and those whose coverage ended after since.
	Coverage(now, since time.Time) (covered, ended []string)
}

// LeaseHolder says whether this process holds the reconcile lease (lease.reconcile) now.
type LeaseHolder interface {
	Holds() bool
}

// AnswererConfig is one processor's answerer of Dispatch's coverage asks.
type AnswererConfig struct {
	// Conn is the processor's NATS connection, whose grant subscribes the ask and publishes under
	// the reply family.
	Conn *nats.Conn
	// Lease says whether the process holds the reconcile lease; only its holder answers.
	Lease LeaseHolder
	// Coverage is what the processor covers.
	Coverage Coverage
	Clock    clock.Clock
	Logger   *slog.Logger
}

// Answerer answers each coverage ask while this process holds the reconcile lease, from its
// coverage at the moment it answers, on the ask's reply subject; a process that does not hold the
// lease sends no answer at all, so Dispatch hears only the holder's (or, for a moment, two that
// each think they hold it, of which a covering one counts).
type Answerer struct {
	config AnswererConfig
}

// NewAnswerer is the answerer config describes.
func NewAnswerer(config AnswererConfig) (*Answerer, error) {
	if config.Conn == nil || config.Lease == nil || config.Coverage == nil {
		return nil, errors.New("intake handover answerer: the connection, the lease and the coverage are required")
	}
	if config.Clock == nil {
		config.Clock = clock.Real()
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	return &Answerer{config: config}, nil
}

// Run subscribes the ask and answers until ctx ends.
func (a *Answerer) Run(ctx context.Context) error {
	stop, err := a.Start()
	if err != nil {
		return err
	}
	defer stop()
	<-ctx.Done()
	return nil
}

// Start subscribes the ask, and returns once the server has the subscription, with the stop that
// ends it.
func (a *Answerer) Start() (stop func(), err error) {
	sub, err := a.config.Conn.Subscribe(CoverageAskSubject, a.answer)
	if err != nil {
		return nil, err
	}
	if err := a.config.Conn.Flush(); err != nil {
		_ = sub.Unsubscribe()
		return nil, err
	}
	return func() { _ = sub.Unsubscribe() }, nil
}

// answer answers one ask, where the process holds the lease and the ask names a reply subject.
func (a *Answerer) answer(ask *nats.Msg) {
	if ask.Reply == "" || !a.config.Lease.Holds() {
		return
	}
	now := a.config.Clock.Now()
	covered, ended := a.config.Coverage.Coverage(now, now.Add(-EndedWithin))
	body, err := json.Marshal(CoverageAnswer{Covered: nonNil(covered), Ended: nonNil(ended)})
	if err != nil {
		a.config.Logger.Error("intake handover answerer: could not encode an answer", "error", err)
		return
	}
	if err := a.config.Conn.Publish(ask.Reply, body); err != nil {
		a.config.Logger.Warn("intake handover answerer: could not send an answer", "error", err)
	}
}

// nonNil is names, or an empty list for nil, so an answer always holds both lists.
func nonNil(names []string) []string {
	if names == nil {
		return []string{}
	}
	return names
}
