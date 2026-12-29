//envoyboundary:allow import github.com/cybermonklabs/legion/packages/envoy/internal/bus dispatch://INFRA-7349
package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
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

// A caller names only the fields it sets, so a dependency one caller adds leaves every other caller,
// the tests among them, unedited.
type IntakeDeps struct {
	Connect      func(name string) (*bus.Client, error)
	Pool         *store.Pool
	Leases       IntakeLeases
	GitHub       *githubapp.Client
	Broker       *events.Broker
	SettingsWake <-chan struct{}
	Pushes       PushImports
	Attributor   *Attributor
	WindowRepos  []string
	WindowCI     CIRecords
	Cancels      []cancel.Entry
	Projections  *ProjectionTimer
}

func (deps IntakeDeps) missing(github bool) []string {
	var names []string
	need := func(name string, absent bool) {
		if absent {
			names = append(names, name)
		}
	}
	need("Connect", deps.Connect == nil)
	need("Pool", deps.Pool == nil)
	need("Leases (the delivery durable's)", deps.Leases.events == nil)
	if github {
		need("Leases (the job durable's)", deps.Leases.jobs == nil)
		need("Broker", deps.Broker == nil)
		need("Attributor", deps.Attributor == nil)
	}
	return names
}

// ErrIntakeDependencyMissing is StartIntakes' refusal of an IntakeDeps without a field the intakes it
// would start need: the compiler holds a caller to no field of a struct.
var ErrIntakeDependencyMissing = errors.New("a dependency the delivery intakes need is missing")

func StartIntakes(ctx context.Context, deps IntakeDeps, options ...IntakeOption) (stop func(), err error) {
	return startIntakes(ctx, tunedBy(options), deps)
}

func startIntakes(ctx context.Context, tuning *intakeTuning, deps IntakeDeps) (stop func(), err error) {
	if deps.GitHub == nil {
		if deps.Connect == nil || deps.Pool == nil {
			tuning.log.Info("dispatch delivery: no GitHub App key — the intakes are idle")
			return func() {}, nil
		}
		if missing := deps.missing(false); missing != nil {
			return nil, fmt.Errorf("%w: the CI record watch needs %s", ErrIntakeDependencyMissing, strings.Join(missing, ", "))
		}
		return startRecordWatchOnly(ctx, tuning, deps.Connect, deps.Pool, deps.Leases, deps.Attributor)
	}
	if missing := deps.missing(true); missing != nil {
		return nil, fmt.Errorf("%w: the intakes need %s", ErrIntakeDependencyMissing, strings.Join(missing, ", "))
	}
	intakeClient, err := deps.Connect(intakeConnectionName)
	if err != nil {
		return nil, fmt.Errorf("connect the intake: %w", err)
	}
	jobClient, err := deps.Connect(jobIntakeConnectionName)
	if err != nil {
		intakeClient.Close()
		return nil, fmt.Errorf("connect the job intake: %w", err)
	}
	settings := newSettingsCache(deps.Pool, deps.SettingsWake, tuning)
	intake := newIntake(tuning, intakeClient, deps.Pool, deps.Leases.events, deps.GitHub, deps.Broker, settings, deps.Attributor)
	intake.pushes = deps.Pushes
	intake.windowRepos = deps.WindowRepos
	intake.windowCI = deps.WindowCI
	intake.cancels = deps.Cancels
	intake.projections = deps.Projections
	job := newJobIntake(tuning, jobClient, deps.Pool, deps.Leases.jobs, deps.GitHub, tuning.clock, settings)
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
