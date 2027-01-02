package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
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
	intakeConnectionName          = "dispatch-intake"
	authorityIntakeConnectionName = "dispatch-authority-intake"
	pullIntakeConnectionName      = "dispatch-pull-intake"
	ciRecordWatchConnectionName   = "dispatch-ci-record-watch"
)

const IntakeWriteDeadline = 5 * time.Second

type IntakeLeases struct {
	events DurableLeases
}

func DurableLeaseCallers(durable string) []string {
	hold := intakeHoldName(durable)
	return []string{consumerLease(durable), hold, hold + " renewal"}
}

func IntakeLeaseCallers() []string {
	names := append(DurableLeaseCallers(bus.DispatchDeliveryDurable), DurableLeaseCallers(bus.DispatchAuthorityDurable)...)
	return append(names, ciRecordWatchHoldName, ciRecordWatchHoldName+" renewal")
}

func DurableDuties(durable string) []string {
	return []string{consumerLease(durable), intakeHoldName(durable)}
}

func IntakeDuties() []string {
	duties := append(DurableDuties(bus.DispatchDeliveryDurable), DurableDuties(bus.DispatchPullRequestDurable)...)
	duties = append(duties, DurableDuties(bus.DispatchAuthorityDurable)...)
	return append(duties, ciRecordWatchHoldName)
}

func ReserveIntakeLeases(callers *store.LeaseCallers) (IntakeLeases, error) {
	events, err := callers.ForAll(IntakeLeaseCallers()...)
	if err != nil {
		return IntakeLeases{}, err
	}
	return IntakeLeases{events: events}, nil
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
	Connect            func(name string) (*bus.Client, error)
	Pool               *store.Pool
	Leases             IntakeLeases
	GitHub             *githubapp.Client
	Broker             *events.Broker
	SettingsWake       <-chan struct{}
	Pushes             ArchitectureImports
	Attributor         *Attributor
	WindowRepos        []string
	WindowCI           CIRecords
	Cancels            []cancel.Entry
	Projections        *ProjectionTimer
	Outcomes           *EventOutcomes
	AuthorityRetryWake <-chan struct{}
	AuthorityOnShared  bool
}

func (deps IntakeDeps) missing() []string {
	var names []string
	need := func(name string, absent bool) {
		if absent {
			names = append(names, name)
		}
	}
	need("Connect", deps.Connect == nil)
	need("Pool", deps.Pool == nil)
	need("Leases (the delivery durable's)", deps.Leases.events == nil)
	need("Broker", deps.Broker == nil)
	need("Attributor", deps.Attributor == nil)
	return names
}

// ErrIntakeDependencyMissing is StartIntakes' refusal of an IntakeDeps without a field the intakes it
// would start need: the compiler holds a caller to no field of a struct.
var ErrIntakeDependencyMissing = errors.New("a dependency the delivery intake needs is missing")

func StartIntakes(ctx context.Context, deps IntakeDeps, options ...IntakeOption) (stop func(), err error) {
	return startIntakes(ctx, tunedBy(options), deps)
}

func startIntakes(ctx context.Context, tuning *intakeTuning, deps IntakeDeps) (stop func(), err error) {
	if deps.GitHub == nil {
		if deps.Connect == nil || deps.Pool == nil {
			tuning.log.Info("dispatch delivery: the pull request intake and CI record watch require an event bus and database")
			return func() {}, nil
		}
		if missing := deps.missing(); missing != nil {
			return nil, fmt.Errorf("%w: the CI record watch and pull request intake need %s", ErrIntakeDependencyMissing, strings.Join(missing, ", "))
		}
		return startPullIntakeAndRecordWatch(ctx, tuning, deps)
	}
	if missing := deps.missing(); missing != nil {
		return nil, fmt.Errorf("%w: the intakes need %s", ErrIntakeDependencyMissing, strings.Join(missing, ", "))
	}
	intakeClient, err := deps.Connect(intakeConnectionName)
	if err != nil {
		return nil, fmt.Errorf("connect the intake: %w", err)
	}
	authorityClient, err := deps.Connect(authorityIntakeConnectionName)
	if err != nil {
		intakeClient.Close()
		return nil, fmt.Errorf("connect the GitHub authority intake: %w", err)
	}
	settings := newSettingsCache(deps.Pool, deps.SettingsWake, tuning)
	intake := newIntake(tuning, intakeClient, deps.Pool, deps.Leases.events, deps.GitHub, deps.Broker, settings, deps.Attributor)
	intake.pushes = deps.Pushes
	intake.windowRepos = deps.WindowRepos
	intake.windowCI = deps.WindowCI
	intake.cancels = deps.Cancels
	intake.projections = deps.Projections
	intake.outcomes = deps.Outcomes
	intake.sharedAuthority = true
	if !deps.AuthorityOnShared {
		intake.refreshPeer = intake.checkAuthorityCoverage
	}
	authority := newAuthorityIntake(tuning, authorityClient, deps)
	attempted := make(chan struct{})
	authority.firstAttempt = attempted
	var running sync.WaitGroup
	running.Go(func() { settings.Run(ctx) })
	running.Go(func() { authority.runAuthority(ctx) })
	running.Go(func() {
		select {
		case <-attempted:
			intake.Run(ctx)
		case <-ctx.Done():
		}
	})
	return sync.OnceFunc(func() {
		stopIntakes(&running, &intake.heldDurable, &authority.heldDurable)
	}), nil
}

func startPullIntakeAndRecordWatch(ctx context.Context, tuning *intakeTuning, deps IntakeDeps) (stop func(), err error) {
	client, err := deps.Connect(ciRecordWatchConnectionName)
	if err != nil {
		return nil, fmt.Errorf("connect the CI record watch: %w", err)
	}
	pulls, err := deps.Connect(pullIntakeConnectionName)
	if err != nil {
		client.Close()
		return nil, fmt.Errorf("connect the pull request intake: %w", err)
	}
	intake := newPullIntake(tuning, pulls, deps)
	tuning.log.Info("dispatch delivery: starting the pull request intake and CI record watch without a GitHub reader. The shared delivery intake waits for a reader")
	watch := &watchOnlyRecords{
		watch:  &recordWatch{nats: client, pool: deps.Pool, markAll: true, tuning: tuning},
		leases: deps.Leases.events, holder: uuid.New(), throttle: &bindThrottle{},
	}
	var running sync.WaitGroup
	running.Go(func() { watch.run(ctx) })
	running.Go(func() { intake.run(ctx) })
	return sync.OnceFunc(func() {
		stopIntakes(&running, &intake.heldDurable)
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
