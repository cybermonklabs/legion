//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package delivery

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	intakeConnectionName        = "dispatch-intake"
	jobIntakeConnectionName     = "dispatch-job-intake"
	ciRecordWatchConnectionName = "dispatch-ci-record-watch"
)

const IntakeWriteDeadline = 5 * time.Second

type IntakeLeases struct {
	events DurableLeases
	jobs   DurableLeases
}

func DurableLeaseCallers(durable string) []string {
	hold := intakeHoldName(durable)
	return []string{consumerLease(durable), hold, hold + " renewal"}
}

func IntakeLeaseCallers() []string {
	return append(DurableLeaseCallers(bus.DispatchDeliveryDurable), DurableLeaseCallers(bus.DispatchJobDurable)...)
}

func DurableDuties(durable string) []string {
	return []string{consumerLease(durable), intakeHoldName(durable)}
}

func IntakeDuties() []string {
	return append(DurableDuties(bus.DispatchDeliveryDurable), DurableDuties(bus.DispatchJobDurable)...)
}

func ReserveIntakeLeases(callers *store.LeaseCallers) (IntakeLeases, error) {
	events, err := ReserveDurableLeases(callers, bus.DispatchDeliveryDurable)
	if err != nil {
		return IntakeLeases{}, err
	}
	jobs, err := ReserveDurableLeases(callers, bus.DispatchJobDurable)
	if err != nil {
		return IntakeLeases{}, err
	}
	return IntakeLeases{events: events, jobs: jobs}, nil
}

func ReserveDurableLeases(callers *store.LeaseCallers, durable string) (DurableLeases, error) {
	leases, err := callers.ForAll(DurableLeaseCallers(durable)...)
	if err != nil {
		return nil, err
	}
	return leases, nil
}

func StartIntakes(ctx context.Context, connect func(name string) (*bus.Client, error), pool *store.Pool, leases IntakeLeases, github *githubapp.Client, broker *events.Broker, settingsWake <-chan struct{}, pushes PushImports, attributor *Attributor, windowRepos []string, windowCI CIRecords, cancels []cancel.Entry, options ...IntakeOption) (stop func(), err error) {
	return startIntakes(ctx, tunedBy(options), connect, pool, leases, github, broker, settingsWake, pushes, attributor, windowRepos, windowCI, cancels)
}

func startIntakes(ctx context.Context, tuning *intakeTuning, connect func(name string) (*bus.Client, error), pool *store.Pool, leases IntakeLeases, github *githubapp.Client, broker *events.Broker, settingsWake <-chan struct{}, pushes PushImports, attributor *Attributor, windowRepos []string, windowCI CIRecords, cancels []cancel.Entry) (stop func(), err error) {
	if github == nil {
		if connect == nil || pool == nil {
			tuning.log.Info("dispatch delivery: no GitHub App key — the intakes are idle")
			return func() {}, nil
		}
		return startRecordWatchOnly(ctx, tuning, connect, pool, leases, attributor)
	}
	intakeClient, err := connect(intakeConnectionName)
	if err != nil {
		return nil, fmt.Errorf("connect the intake: %w", err)
	}
	jobClient, err := connect(jobIntakeConnectionName)
	if err != nil {
		intakeClient.Close()
		return nil, fmt.Errorf("connect the job intake: %w", err)
	}
	settings := newSettingsCache(pool, settingsWake, tuning)
	intake := newIntake(tuning, intakeClient, pool, leases.events, github, broker, settings, attributor)
	intake.pushes = pushes
	intake.windowRepos = windowRepos
	intake.windowCI = windowCI
	intake.cancels = cancels
	job := newJobIntake(tuning, jobClient, pool, leases.jobs, github, tuning.clock, settings)
	var running sync.WaitGroup
	running.Go(func() { settings.Run(ctx) })
	running.Go(func() { intake.Run(ctx) })
	running.Go(func() { job.Run(ctx) })
	return sync.OnceFunc(func() {
		stopIntakes(&running, &intake.heldDurable, &job.heldDurable)
	}), nil
}

func startRecordWatchOnly(ctx context.Context, tuning *intakeTuning, connect func(name string) (*bus.Client, error), pool *store.Pool, leases IntakeLeases, attributor *Attributor) (stop func(), err error) {
	client, err := connect(ciRecordWatchConnectionName)
	if err != nil {
		return nil, fmt.Errorf("connect the CI record watch: %w", err)
	}
	tuning.log.Info("dispatch delivery: no GitHub App key — the intakes are idle; the CI record watch runs alone")
	watch := &watchOnlyRecords{
		watch:  &recordWatch{nats: client, pool: pool, markAll: true, tuning: tuning},
		leases: leases.events, holder: uuid.New(), throttle: &bindThrottle{},
	}
	var running sync.WaitGroup
	running.Go(func() { watch.run(ctx) })
	return sync.OnceFunc(func() {
		running.Wait()
		client.Close()
	}), nil
}

func stopIntakes(running *sync.WaitGroup, durables ...*heldDurable) {
	running.Wait()
	for _, durable := range durables {
		durable.nats.Close()
	}
	for _, durable := range durables {
		durable.waitFinalizers()
	}
}
