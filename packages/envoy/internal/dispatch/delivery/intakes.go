//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package delivery

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	leases, err := callers.ForAll(consumerLease(durable), intakeHoldName(durable), intakeHoldName(durable)+" renewal")
	if err != nil {
		return nil, err
	}
	return leases, nil
}

// naming is the process's ENVOY_CONSUMER_NAMES (IntakeNaming). In the fixed mode, the default, each
// intake delivers from its fixed durable on the client connect opens for it, as before the mode
// existed, writes nothing to intake_consumers, and reads its cutover row alone, before each
// take-over, refusing a store the cutover converted (guardFixedNames, IntakeNaming.Converted). In
// the fresh mode each intake's client only reads the stream, and each take-over connects its own
// generation's connection through connect (fresh_names.go), with its selection records in pool's
// intake_consumers. The Legion state intake's durable is named by the same rule
// (IntakeNaming.apply, HeldDurable.ApplyNaming).
func StartIntakes(ctx context.Context, connect func(name string) (*bus.Client, error), pool *store.Pool, leases IntakeLeases, github *githubapp.Client, broker *events.Broker, settingsWake <-chan struct{}, pushes PushImports, attributor *Attributor, windowRepos []string, windowCI CIRecords, cancels []cancel.Entry, naming IntakeNaming, options ...IntakeOption) (stop func(), err error) {
	return startIntakes(ctx, tunedBy(options), connect, pool, leases, github, broker, settingsWake, pushes, attributor, windowRepos, windowCI, cancels, naming)
}

func startIntakes(ctx context.Context, tuning *intakeTuning, connect func(name string) (*bus.Client, error), pool *store.Pool, leases IntakeLeases, github *githubapp.Client, broker *events.Broker, settingsWake <-chan struct{}, pushes PushImports, attributor *Attributor, windowRepos []string, windowCI CIRecords, cancels []cancel.Entry, naming IntakeNaming) (stop func(), err error) {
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
	durables := []*heldDurable{&intake.heldDurable, &job.heldDurable}
	if err := naming.apply(pool, connect, durables...); err != nil {
		intakeClient.Close()
		jobClient.Close()
		return nil, err
	}
	var running sync.WaitGroup
	running.Go(func() { settings.Run(ctx) })
	running.Go(func() { intake.Run(ctx) })
	running.Go(func() { job.Run(ctx) })
	return sync.OnceFunc(func() { stopIntakes(&running, durables...) }), nil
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
	closeDurables(durables...)
}

// closeDurables closes the NATS clients of durables whose Runs have returned, through each
// durable, then waits for any hand-back finalizer each Run left behind, then closes the stream's
// reader of each fresh-mode durable (freshNaming.reader). A closed client makes such a finalizer
// settle: its close reset each socket that carried an unconfirmed hand-back
// (bus.Client.MarkUnconfirmed), so the finalizer releases its hold through the still-open database
// pool before this returns, with none of that hand-back's bytes left to send (StartIntakes). A
// fresh-mode durable that never took its durable over holds no client of a generation (nats is nil
// until its first take-over), only its reader.
func closeDurables(durables ...*heldDurable) {
	for _, durable := range durables {
		if durable.nats != nil {
			durable.nats.Close()
		}
	}
	for _, durable := range durables {
		durable.waitFinalizers()
	}
	for _, durable := range durables {
		if durable.fresh != nil {
			durable.fresh.reader.Close()
		}
	}
}
