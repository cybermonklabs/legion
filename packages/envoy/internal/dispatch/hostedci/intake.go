package hostedci

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/topology"
)

const intakeConnectionName = "dispatch-hosted-ci-intake"

const (
	intakeHoldTTL    = 15 * time.Second
	intakeHoldRenew  = 5 * time.Second
	intakeHoldMargin = 2 * time.Second
	intakeBindEvery  = 5 * time.Second
	intakeFetchWait  = 5 * time.Second
	intakeBatch      = 100
	intakeRetryFirst = time.Second
	intakeRetryMost  = 30 * time.Second
)

func nextRetry(previous time.Duration) time.Duration {
	if previous <= 0 {
		return intakeRetryFirst
	}
	return min(2*previous, intakeRetryMost)
}

// IntakeLeaseCallers are the lease callers the worker job reserves: one to take and release its
// hold, one for the hold's renewals.
func IntakeLeaseCallers() []string {
	return []string{"hosted CI intake", "hosted CI intake renewal"}
}

// ReserveIntakeLeases reserves the worker job's two lease connections.
func ReserveIntakeLeases(callers *store.LeaseCallers) (*store.RawLeasePool, error) {
	return callers.ForAll(IntakeLeaseCallers()...)
}

type busSource struct {
	client *bus.Client
}

// BusSource is the durable dispatch-hosted-ci of the CI copy stream on client. The topology
// provisioner makes the durable and sets its filter; the source only reads it, pulls and acks.
func BusSource(client *bus.Client) Source {
	return busSource{client: client}
}

func (s busSource) Fetch(ctx context.Context, max int, wait time.Duration) ([]Message, error) {
	fetched, err := s.client.FetchCIFrom(ctx, topology.CICopiesStream, topology.HostedCIDurable, max, wait)
	messages := make([]Message, len(fetched))
	for i, message := range fetched {
		messages[i] = Message{Subject: message.Subject, Data: message.Data, StreamSeq: message.StreamSeq, Published: message.Published, Ack: message.Ack, Nak: message.Nak}
	}
	return messages, err
}

func (s busSource) Consumer(ctx context.Context) (bus.CIConsumerState, error) {
	return s.client.CIConsumerInfoOn(ctx, topology.CICopiesStream, topology.HostedCIDurable)
}

func (s busSource) Stream(ctx context.Context) (bus.NotificationStreamState, error) {
	return s.client.CIStreamInfo(ctx, topology.CICopiesStream)
}

// StartIntake connects to NATS and runs the worker job until ctx ends; the returned stop joins it
// and closes the connection. With no grant that reads a repository it connects to nothing and runs
// no job.
func StartIntake(ctx context.Context, connect func(name string) (*bus.Client, error), db DB, holds duty.Holds, grants []Grant, met *metrics.Registry) (func(), error) {
	if len(Enrolled(grants)) == 0 {
		slog.Info("dispatch hosted ci intake: no grant reads a repository; the job does not run", "durable", topology.HostedCIDurable)
		return func() {}, nil
	}
	client, err := connect(intakeConnectionName)
	if err != nil {
		return nil, fmt.Errorf("connect the hosted CI intake: %w", err)
	}
	intake := NewIntake(IntakeOptions{Source: BusSource(client), DB: db, Holds: holds, Grants: grants, Metrics: met})
	var running sync.WaitGroup
	running.Go(func() { intake.Run(ctx) })
	return sync.OnceFunc(func() {
		running.Wait()
		client.Close()
	}), nil
}

// NewIntake is the worker job over options. A nil Logger, Clock or Metrics takes the default.
func NewIntake(options IntakeOptions) *Intake {
	met := options.Metrics
	if met == nil {
		met = metrics.New()
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	clk := options.Clock
	if clk == nil {
		clk = clock.Real()
	}
	return &Intake{
		source: options.Source, db: options.DB, holds: options.Holds, enrolled: Enrolled(options.Grants), served: map[string]bool{},
		log: logger, clock: clk, holder: uuid.New(), bindEvery: intakeBindEvery, fetchWait: intakeFetchWait,
		batch: intakeBatch, published: map[uint64]time.Time{},
		meters: intakeMeters{
			messages: met.NewCounter("envoy_dispatch_hosted_ci_intake_messages_total",
				"Messages the hosted CI intake committed, by outcome: applied, omitted (a hole for a left-out body), skipped (a repository no grant names) or undecodable"),
			bound: met.NewGauge("envoy_dispatch_hosted_ci_intake_bound", "1 while this process holds the hosted CI intake's duty"),
			unfiltered: met.NewGauge("envoy_dispatch_hosted_ci_unfiltered_repositories",
				"Repositories a grant reads that the durable's filter does not name, at the intake's last read of the durable: Dispatch refuses their facts"),
		},
	}
}

// Run takes IntakeDuty, serves the durable while it holds it, and takes it again after a loss,
// until ctx ends.
func (i *Intake) Run(ctx context.Context) {
	for {
		hold := i.bind(ctx)
		if hold == nil {
			return
		}
		i.meters.bound.Set(1)
		i.serve(ctx, hold)
		i.meters.bound.Set(0)
		release, cancel := context.WithTimeout(context.WithoutCancel(ctx), intakeHoldRenew)
		if err := hold.Release(release); err != nil {
			i.log.Error("dispatch hosted ci intake: release the hold", "error", err)
		}
		cancel()
		if ctx.Err() != nil {
			return
		}
	}
}

func (i *Intake) bind(ctx context.Context) *duty.Hold {
	ticks := time.NewTicker(i.bindEvery)
	defer ticks.Stop()
	for {
		bounded, cancel := context.WithTimeout(ctx, intakeHoldRenew)
		hold, err := duty.TryHold(bounded, i.holds, IntakeDuty, i.holder, duty.HoldOptions{
			TTL: intakeHoldTTL, Renew: intakeHoldRenew, Margin: intakeHoldMargin, Logger: i.log, Clock: i.clock,
		})
		cancel()
		if err != nil && ctx.Err() == nil {
			i.log.Error("dispatch hosted ci intake: take the hold", "error", err)
		}
		if hold != nil {
			i.log.Info("dispatch hosted ci intake: took the hold", "durable", topology.HostedCIDurable)
			return hold
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticks.C:
		}
	}
}

func (i *Intake) serve(ctx context.Context, hold *duty.Hold) {
	held, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-hold.Lost():
			cancel()
		case <-held.Done():
		}
	}()
	missing := false
	var backoff time.Duration
	for held.Err() == nil {
		err := i.step(held)
		pause := time.Duration(0)
		switch {
		case err == nil:
			missing, backoff = false, 0
		case errors.Is(err, ErrStreamMissing), errors.Is(err, ErrDurableMissing):
			if !missing {
				i.log.Warn("dispatch hosted ci intake: the hub lacks the durable; waiting for the topology provisioner to make it",
					"stream", topology.CICopiesStream, "durable", topology.HostedCIDurable, "error", err)
			}
			missing, pause = true, i.bindEvery
		case held.Err() == nil:
			backoff = nextRetry(backoff)
			i.log.Error("dispatch hosted ci intake: a batch failed", "error", err, "retry_in", backoff)
			pause = backoff
		}
		if pause > 0 && i.clock.Sleep(held, pause) != nil {
			return
		}
	}
}

func (i *Intake) bindDurable(ctx context.Context) error {
	if len(i.enrolled) == 0 {
		return ErrNoRepository
	}
	consumer, err := i.source.Consumer(ctx)
	if err != nil {
		return fmt.Errorf("hostedci: read the durable: %w", err)
	}
	switch {
	case consumer.StreamAbsent:
		return ErrStreamMissing
	case !consumer.Exists:
		return ErrDurableMissing
	case consumer.Config.DeliverSubject != "" || consumer.Config.AckPolicy != nats.AckExplicitPolicy:
		return ErrDurableForeign
	}
	filters := consumerFilters(consumer.Config)
	served := map[string]bool{}
	var unfiltered []string
	for _, repository := range slices.Sorted(maps.Keys(i.enrolled)) {
		if filtersRepository(filters, repository) {
			served[repository] = true
		} else {
			unfiltered = append(unfiltered, repository)
		}
	}
	i.meters.unfiltered.Set(int64(len(unfiltered)))
	if !maps.Equal(served, i.served) && len(unfiltered) > 0 {
		i.log.Error("dispatch hosted ci intake: grants read repositories the durable's filter does not name; their facts are refused until the topology provisioner's filter names them",
			"durable", topology.HostedCIDurable, "unfiltered", unfiltered)
	}
	i.served, i.bound = served, consumer
	return nil
}

// servesSubject reports whether subject is a copy of repository's workflow runs or jobs that a filter
// of the durable names (repositorySubjects), for a repository the durable serves.
func (i *Intake) servesSubject(subject, repository string) bool {
	return i.served[repository] && slices.ContainsFunc(repositorySubjects(repository), func(filter string) bool {
		return bus.SubjectContains(filter, subject)
	})
}

func consumerFilters(config nats.ConsumerConfig) []string {
	filters := slices.Clone(config.FilterSubjects)
	if config.FilterSubject != "" {
		filters = append(filters, config.FilterSubject)
	}
	return filters
}

// repositorySubjects are the filter subjects of repository's workflow run and job copies, as the
// topology provisioner sets them (topology.HostedCIFilterSubjects).
func repositorySubjects(repository string) []string {
	return topology.HostedCIFilterSubjects([]string{repository})
}

func filtersRepository(filters []string, repository string) bool {
	for _, subject := range repositorySubjects(repository) {
		if !slices.Contains(filters, subject) {
			return false
		}
	}
	return true
}

func (i *Intake) step(ctx context.Context) error {
	if err := i.bindDurable(ctx); err != nil {
		return err
	}
	messages, fetchErr := i.source.Fetch(ctx, i.batch, i.fetchWait)
	if len(messages) > 0 {
		outcomes, err := i.commit(ctx, messages)
		if err != nil {
			for _, message := range messages {
				if nakErr := message.Nak(); nakErr != nil {
					i.log.Warn("dispatch hosted ci intake: nak a message", "stream_seq", message.StreamSeq, "error", nakErr)
				}
			}
			return err
		}
		for _, message := range messages {
			i.published[message.StreamSeq] = message.Published
			if ackErr := message.Ack(); ackErr != nil {
				i.log.Warn("dispatch hosted ci intake: ack a message", "stream_seq", message.StreamSeq, "error", ackErr)
			}
		}
		for outcome, n := range outcomes {
			i.meters.messages.Add(int64(n), [2]string{"outcome", outcome})
		}
	}
	if fetchErr != nil && ctx.Err() == nil {
		return fmt.Errorf("hostedci: fetch from the durable: %w", fetchErr)
	}
	return i.cover(ctx)
}

func (i *Intake) checkHold(ctx context.Context, tx pgx.Tx, lock bool) error {
	if err := duty.CheckHolder(ctx, tx, IntakeDuty, i.holder, lock); err != nil {
		return fmt.Errorf("hostedci: check the intake's hold: %w", err)
	}
	return nil
}

func (i *Intake) commit(ctx context.Context, messages []Message) (map[string]int, error) {
	tx, err := i.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("hostedci: begin the batch: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := i.checkHold(ctx, tx, false); err != nil {
		return nil, err
	}
	now := i.clock.Now()
	outcomes := map[string]int{}
	named := map[string]bool{}
	for _, message := range messages {
		delivery, err := Decode(message.Data)
		switch {
		case err != nil:
			i.log.Warn("dispatch hosted ci intake: a message it cannot read counts as a loss of every repository", "stream_seq", message.StreamSeq, "error", err)
			err = addHoleTx(ctx, tx, "*", message.Published, "undecodable", message.StreamSeq, "")
			outcomes["undecodable"]++
		case !i.servesSubject(message.Subject, delivery.Repository):
			outcomes["skipped"]++
		case delivery.Omitted:
			err = addHoleTx(ctx, tx, delivery.Repository, message.Published, "body_omitted", message.StreamSeq, delivery.DeliveryID)
			outcomes["omitted"]++
			named[delivery.Repository] = true
		default:
			err = apply(ctx, tx, delivery, received{seq: message.StreamSeq, published: message.Published, at: now})
			outcomes["applied"]++
			named[delivery.Repository] = true
		}
		if err != nil {
			return nil, err
		}
	}
	if len(named) > 0 {
		if _, err := tx.Exec(ctx, `insert into hosted_ci_coverage (durable, consumer_created, covered_since, applied_seq, named, updated_at)
			values ($1, $2, $2, $3, $4, $5)
			on conflict (durable) do update set named = array(select distinct unnest(hosted_ci_coverage.named || excluded.named) order by 1)`,
			topology.HostedCIDurable, time.UnixMicro(i.bound.Created).UTC(), int64(i.bound.AckFloorStreamSeq), slices.Sorted(maps.Keys(named)), now); err != nil {
			return nil, fmt.Errorf("hostedci: record the named repositories: %w", err)
		}
	}
	if err := i.checkHold(ctx, tx, true); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("hostedci: commit the batch: %w", err)
	}
	return outcomes, nil
}

func addHoleTx(ctx context.Context, tx pgx.Tx, repo string, at time.Time, reason string, seq uint64, deliveryID string) error {
	if _, err := tx.Exec(ctx, `insert into hosted_ci_holes (repo, at, reason, stream_seq, delivery_id) values ($1, $2, $3, $4, $5) on conflict do nothing`,
		repo, at, reason, int64(seq), deliveryID); err != nil {
		return fmt.Errorf("hostedci: record a hole: %w", err)
	}
	return nil
}

func (i *Intake) cover(ctx context.Context) error {
	stream, err := i.source.Stream(ctx)
	if err != nil {
		return fmt.Errorf("hostedci: read the stream: %w", err)
	}
	consumer, err := i.source.Consumer(ctx)
	if err != nil {
		return fmt.Errorf("hostedci: read the durable: %w", err)
	}
	if !consumer.Exists {
		return ErrDurableMissing
	}
	created := time.UnixMicro(consumer.Created).UTC()
	floor := consumer.AckFloorStreamSeq
	seen := floor
	if consumer.NumPending == 0 && consumer.NumAckPending == 0 {
		seen = max(seen, stream.LastSeq)
	}
	now := i.clock.Now()
	var through *time.Time
	var applied []uint64
	for seq, published := range i.published {
		if seq > floor {
			continue
		}
		if through == nil || published.After(*through) {
			through = &published
		}
		applied = append(applied, seq)
	}
	tx, err := i.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("hostedci: begin the coverage: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := i.checkHold(ctx, tx, false); err != nil {
		return err
	}
	served := append([]string{}, slices.Sorted(maps.Keys(i.served))...)
	var storedCreated time.Time
	var storedServed []string
	var storedSeen int64
	err = tx.QueryRow(ctx, `select consumer_created, served, applied_seq from hosted_ci_coverage where durable = $1 for update`, topology.HostedCIDurable).
		Scan(&storedCreated, &storedServed, &storedSeen)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if _, err := tx.Exec(ctx, `insert into hosted_ci_coverage (durable, consumer_created, covered_since, updated_at) values ($1, $2, $2, $3)`,
			topology.HostedCIDurable, created, now); err != nil {
			return fmt.Errorf("hostedci: begin the coverage: %w", err)
		}
	case err != nil:
		return fmt.Errorf("hostedci: read the coverage: %w", err)
	case !storedCreated.Equal(created):
		i.log.Warn("dispatch hosted ci intake: the durable was made again; coverage starts again now", "durable", topology.HostedCIDurable)
		if err := addHoleTx(ctx, tx, "*", now, "stream_loss", stream.FirstSeq, ""); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update hosted_ci_coverage set consumer_created = $2, covered_since = $3 where durable = $1`,
			topology.HostedCIDurable, created, now); err != nil {
			return fmt.Errorf("hostedci: restart the coverage: %w", err)
		}
	case stream.FirstSeq > uint64(storedSeen)+1:
		i.log.Warn("dispatch hosted ci intake: the stream dropped messages the intake had not seen; coverage starts again now",
			"first_seq", stream.FirstSeq, "applied_seq", storedSeen)
		if err := addHoleTx(ctx, tx, "*", now, "stream_loss", stream.FirstSeq, ""); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update hosted_ci_coverage set covered_since = $2 where durable = $1`, topology.HostedCIDurable, now); err != nil {
			return fmt.Errorf("hostedci: restart the coverage: %w", err)
		}
		seen = max(seen, uint64(storedSeen), stream.FirstSeq-1)
	default:
		seen = max(seen, uint64(storedSeen))
	}
	for _, repository := range served {
		if slices.Contains(storedServed, repository) {
			continue
		}
		i.log.Info("dispatch hosted ci intake: serves a repository from now", "repository", repository, "durable", topology.HostedCIDurable)
		if err := addHoleTx(ctx, tx, repository, now, "enrolled", stream.LastSeq, ""); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `update hosted_ci_coverage set applied_through = greatest(applied_through, $2), applied_seq = $3, served = $5, updated_at = $4
		where durable = $1`, topology.HostedCIDurable, through, int64(seen), now, served); err != nil {
		return fmt.Errorf("hostedci: record the coverage: %w", err)
	}
	if err := i.checkHold(ctx, tx, true); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("hostedci: commit the coverage: %w", err)
	}
	for _, seq := range applied {
		delete(i.published, seq)
	}
	return nil
}
