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

// The names StartIntakes asks connect for, one per intake, so the NATS server's connection
// listings tell each intake's connection from Dispatch's publisher and from every listener: the
// two intakes' with the GitHub App key, and the CI record watch's alone without it.
const (
	intakeConnectionName        = "dispatch-intake"
	jobIntakeConnectionName     = "dispatch-job-intake"
	ciRecordWatchConnectionName = "dispatch-ci-record-watch"
)

// IntakeWriteDeadline is the write deadline of every NATS connection of an intake's client
// (bus.WithWriteDeadline): the GitHub intakes' and the Legion state intake's, which cmd/dispatch
// connects with it. A write to a socket that takes no byte holds nats.go's connection lock until
// its deadline (timeoutWriter, nats.go v1.55.0), and the client's Close and nats.go's ping timer
// wait for that lock, so at nats.go's default of a minute each write to a frozen link would hold the
// stop of the process, and the standby with it, for a minute. With 5 s, the close that StartIntakes'
// stop makes, and so the release of a pending hand-back's hold that waits for it (stopIntakes),
// waits for the write that holds the lock, then for each write queued on the lock ahead of the
// close, then for the close's own flush, under the lock and to the same socket, of what was queued
// behind them (close, nats.go:6277-6281). Each of those writes lasts up to 5 s while the socket takes
// no byte: every write to the socket gets a deadline of its own (timeoutWriter, nats.go:7026-7031),
// and a write the deadline ends with no byte sent leaves the socket open (natsWriter.flush closes it
// only after a write that sent part of its bytes, nats.go:2389-2395). The ping timer's PING is one
// of them, written under the lock as the timer fires (processPingTimer and sendPing,
// nats.go:6081-6101 and 6071-6076), every second on cmd/dispatch's clients
// (bus.WithSilentCutDetection). So no fixed time bounds that release: the number of writes queued
// ahead of the close decides it, until a write that sent part of its bytes, or the ping timer
// finding the connection stale (nats.go:6089-6096, processOpErr at 3664-3666), has nats.go close
// the socket, after which each write fails at once. A reconnect attempt through a frozen link holds
// the lock through its dial and its handshake, each bounded by the bus's connect timeout. A write
// the deadline ends has failed on its socket, which the bus resets rather than closes, as it resets
// one that carries a hand-back no flush has confirmed (bus.Client.MarkUnconfirmed), so what the
// kernel still holds of it is discarded rather than sent after the hold is released. nats.go's ping
// timer, which notices a silent cut, waits behind the same writes. The intakes' clients publish only
// acknowledgements and hand-backs, a few hundred bytes each, so a link that takes none of them for
// 5 s is not one that is merely slow.
// The stop's drain wait and hand-backs read a frozen link as down once this deadline fails the
// stalled write and nats.go reports the connection reconnecting (intakeDelivery.natsConnected).
const IntakeWriteDeadline = 5 * time.Second

type IntakeLeases struct {
	events DurableLeases
	jobs   DurableLeases
}

// ReserveIntakeLeases reserves the connections of the lease pool the intakes can be inside at the
// same moment, three per durable: the consumer lease a take-over of that durable runs under
// (consumerLease), the statements of its hold the intake's own goroutine runs (duty.TryHold,
// SetToken, Release, one at a time, the SetToken inside the take-over and so beside the
// connection its lease is held on), and the hold's renewal goroutine (duty.Hold's renew). The
// three are reservations, not pools: every caller takes its connections from the one lease pool,
// and the reservation is how the server counts the callers against the pool's size.
//
// The server reserves them while it wires itself, whether or not this configuration starts the
// intakes - without NATS or the GitHub App key they are idle - so that every configuration
// reserves the same callers and the count the server checks against the pool's size is the one
// the pool is sized for.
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

// StartIntakes runs Intake and JobIntake until ctx is cancelled, each on a bus client of its own
// that connect opens under the name it is given (dispatch-intake, dispatch-job-intake). It connects
// both before it returns, and returns the error of a connect that fails with neither intake
// started. broker is the server's event broker, through which Intake appends issue.deployed
// (RecordDeployedEvents). pushes is what Intake hands a push of a branch to (PushImports): in the
// server, the architecture importer, which imports nothing without the App either. nil hands
// pushes nowhere.
//
// Without the GitHub App neither intake reads anything, so neither connects. The CI record's
// writes still change the check states, and with no intake no settlement of a pull request's
// checks marks them (handleChecksEnvelope), so where connect and pool are given it opens one
// connection (dispatch-ci-record-watch) and runs the CI record watch alone, marking every write
// that can change a state (recordWatch, markAll), under a hold of its own (ciRecordWatchHoldName)
// taken on the delivery intake's reservation of the lease pool, which no intake of this process
// uses then; so it adds no connection to the lease pool, makes no call to GitHub, and never keeps
// a process with the App key from the delivery durable's hold. With no connect or no pool it opens
// nothing, and its stop returns at once.
//
// leases is each intake's reservation of the lease pool (ReserveIntakeLeases), taken by the
// caller while it wires itself rather than here, so that a configuration these intakes are idle
// in reserves the same callers as one they run in.
//
// Both intakes route by one SettingsCache, which reads delivery_settings at start and again each
// time settingsWake is signalled -- in the server, the shared listener's wake on SettingsChannel --
// so no message and no timer reads the row. A nil settingsWake reads it once.
//
// attributor is the process's Attributor. Intake attributes each pull request and keys its head
// row with it, and reads each completed CI-results run with a reader of CI-results runs
// (NewCIResults) on pool and github, the intake's App client.
//
// The returned stop, called once ctx is cancelled, waits for both intakes' Runs and the cache's,
// closes both clients, then waits for a hand-back finalizer each Run left behind. A Run can return
// at its stop deadline with a hand-back still waiting for NATS, or written and not confirmed; close
// settles that hand-back, which reaches the server before the close or is dropped with the socket
// the close resets (bus.Client.MarkUnconfirmed), so none of its bytes is sent after the release, and
// its finalizer releases the hold through the still-open pool before stop returns. A message in its
// handler finishes and is acknowledged before the Run returns; messages behind it are handed back
// while the hold
// covers them, and the next process takes the durable over at once rather than at the
// hold's lapse. Each Run's stop has one deadline, intakeStopBudget after ctx ends (stopContext), which a take-over under way at that
// moment spends rather than extends: the handlers still running then are given up and their
// messages handed back too. Every handler of Intake's has returned by the time stop does, and each
// finalizer released its hold, so a caller that closes the pool after stop returns, as cmd/dispatch's
// shutdown does, closes it under neither's writes. A second call returns once the first has.
//
// The intakes cannot share a client: a bus.Client holds one JetStream subscription, and refuses the
// second intake's subscribe with bus.ErrSubscriptionHeld.
//
// Each intake delivers from its durable only while it holds that durable's hold
// (intakeHoldName), and changes the durable only under that durable's own consumer lease
// (consumerLease), both taken and the hold renewed on the pool's lease connections, so that of
// every envoy-dispatch process one delivers from each durable at a time -- and so that neither
// intake's take-over can block the other's, which one lease over both durables did (the
// measurement is on consumerLease).
//
// windowRepos is the merge window's repositories (DISPATCH_MERGE_WINDOW_REPOS), whose envelopes
// the event intake also records for the window (RecordWindowEnvelope); empty records none.
// windowCI is the process's reader of the listener's CI record bucket, which the window's journal
// reads a check run's completed_at from; nil only with windowRepos empty.
// cancels is the merge-group cancel's entries (DISPATCH_MERGE_GROUP_CANCELS), each a repository
// and a workflow file, whose repositories' merge group events the event intake records for the
// cancel before it acknowledges each (cancel.RecordEvent); empty records none. Either list alone
// has the intake take its repositories' merge group events.
//
// naming is the process's ENVOY_CONSUMER_NAMES (IntakeNaming). In the fixed mode, the default, each
// intake delivers from its fixed durable on the client connect opens for it, as before the mode
// existed, writes nothing to intake_consumers, and reads its cutover row alone, before each
// take-over, refusing a store the cutover converted (guardFixedNames, IntakeNaming.Converted). In
// the fresh mode each intake's client only reads the stream, and each take-over connects its own
// generation's connection through connect (fresh_names.go), with its selection records in pool's
// intake_consumers. The Legion state intake's durable is named by the same rule
// (IntakeNaming.apply, HeldDurable.ApplyNaming).
func StartIntakes(ctx context.Context, connect func(name string) (*bus.Client, error), pool *store.Pool, leases IntakeLeases, github *githubapp.Client, broker *events.Broker, settingsWake <-chan struct{}, pushes PushImports, attributor *Attributor, windowRepos []string, windowCI CIRecords, cancels []cancel.Entry, naming IntakeNaming) (stop func(), err error) {
	return startIntakes(ctx, newIntakeTuning(), connect, pool, leases, github, broker, settingsWake, pushes, attributor, windowRepos, windowCI, cancels, naming)
}

// startIntakes is StartIntakes with both intakes, and the settings cache they route by, timed by
// tuning, logging to its logger (intakeTuning.log), hooked where it hooks a step, and both
// intakes' own deadlines and the cache's retry on its clock (intakeTuning.clock, which
// newHeldDurable gives each intake as heldDurable.clock and newSettingsCache the cache as
// SettingsCache.clock): production's tuning (newIntakeTuning), on clock.Real, from StartIntakes, or
// a test's tuning, whose clock may be a clocktest.Fake, on which the intakes' stops, handlers, job
// reads and page retries, and the cache's retry of a read that failed, end only where the test
// moves it.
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

// startRecordWatchOnly is StartIntakes without the GitHub App key: it connects the CI record
// watch's client (ciRecordWatchConnectionName) and runs the watch alone, marking every write that
// can change a state (markAll), under its own hold on leases' delivery reservation
// (watchOnlyRecords), until ctx ends. Its stop waits for the watch to stop and release its hold
// through the still-open pool, then closes the client.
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

// stopIntakes waits for their Runs, then closes each durable's clients (closeDurables).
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
