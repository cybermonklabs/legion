package hostedci

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

const sessionsRepo = "example-org/example-sessions"

// hubRetention stands for the copy stream's 12-hour age on a test hub: long enough for the intake to
// read a message it was running for, short enough to wait out.
const hubRetention = 3 * time.Second

type recordingSource struct {
	Source
	mu      sync.Mutex
	fetched []uint64
}

func (r *recordingSource) Fetch(ctx context.Context, max int, wait time.Duration) ([]Message, error) {
	messages, err := r.Source.Fetch(ctx, max, wait)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, message := range messages {
		r.fetched = append(r.fetched, message.StreamSeq)
	}
	return messages, err
}

func (r *recordingSource) seqs() []uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.fetched)
}

type ciHub struct {
	client *bus.Client
	conn   *nats.Conn
}

func ciCopiesHub(t *testing.T) *ciHub {
	t.Helper()
	url := testnats.URL(t)
	return &ciHub{client: bustest.Client(t, url), conn: testnats.Connect(t, url)}
}

type changeKey struct{ stream, consumer, field string }

func changeKeys(changes []reconcile.Change) []changeKey {
	keys := make([]changeKey, len(changes))
	for i, change := range changes {
		keys[i] = changeKey{change.Stream, change.Consumer, change.Field}
	}
	return keys
}

func (h *ciHub) provision(t *testing.T, repositories ...string) []changeKey {
	t.Helper()
	return h.provisionAging(t, 0, repositories...)
}

// provisionAging applies the copy stream's row with one copy, a small byte limit and, where age is
// positive, that age in place of its 12 hours (and a duplicate window no longer), and of its
// consumers the hosted CI durable alone.
func (h *ciHub) provisionAging(t *testing.T, age time.Duration, repositories ...string) []changeKey {
	t.Helper()
	for _, store := range topology.DeclaredFor(repositories) {
		if store.Name() != topology.CICopiesStream {
			continue
		}
		stream := *store.Stream
		stream.Replicas, stream.MaxBytes = 1, 1<<20
		if age > 0 {
			stream.MaxAge, stream.Duplicates = age, min(stream.Duplicates, age)
		}
		store.Stream = &stream
		store.Consumers = slices.DeleteFunc(slices.Clone(store.Consumers), func(c topology.Consumer) bool {
			return c.Config.Durable != topology.HostedCIDurable
		})
		changes, err := reconcile.Apply(t.Context(), h.conn, []topology.Store{store})
		if err != nil {
			t.Fatalf("the topology provisioner's apply for %q: %v", repositories, err)
		}
		return changeKeys(changes)
	}
	t.Fatalf("DeclaredFor(%q) holds no row %s", repositories, topology.CICopiesStream)
	return nil
}

func (h *ciHub) intake(t *testing.T, db DB, read ...string) (*Intake, *recordingSource, *metrics.Registry) {
	t.Helper()
	grant := exampleGrant()
	repositories := make([]any, len(read))
	for i, repository := range read {
		repositories[i] = repository
	}
	grant["read"] = repositories
	grants, err := ParseGrants(grantsJSON(t, grant))
	if err != nil {
		t.Fatal(err)
	}
	source := &recordingSource{Source: BusSource(h.client)}
	registry := metrics.New()
	intake := NewIntake(IntakeOptions{Source: source, DB: db, Grants: grants, Logger: slog.New(slog.DiscardHandler), Metrics: registry})
	intake.fetchWait = 200 * time.Millisecond
	holdIntakeDuty(t, db, intake)
	return intake, source, registry
}

func (h *ciHub) publish(t *testing.T, data []byte) uint64 {
	t.Helper()
	var envelope contracts.Envelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatal(err)
	}
	ack, err := h.client.JS().Publish(envelope.Topic, data)
	if err != nil {
		t.Fatalf("publish on %s: %v", envelope.Topic, err)
	}
	return ack.Sequence
}

func (h *ciHub) durable(t *testing.T) bus.CIConsumerState {
	t.Helper()
	state, err := h.client.CIConsumerInfoOn(t.Context(), topology.CICopiesStream, topology.HostedCIDurable)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func (h *ciHub) stream(t *testing.T) bus.NotificationStreamState {
	t.Helper()
	state, err := h.client.CIStreamInfo(t.Context(), topology.CICopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func (h *ciHub) awaitAckFloor(t *testing.T, seq uint64) bus.CIConsumerState {
	t.Helper()
	return testwait.Until(t, "the durable's ack floor to reach the last fetched message", func() (bus.CIConsumerState, bool) {
		state := h.durable(t)
		return state, state.AckFloorStreamSeq >= seq
	})
}

// awaitAged waits for the stream to drop every message to seq by its age.
func (h *ciHub) awaitAged(t *testing.T, seq uint64) bus.NotificationStreamState {
	t.Helper()
	return testwait.Until(t, "the stream to drop message "+strconv.FormatUint(seq, 10)+" by its age", func() (bus.NotificationStreamState, bool) {
		state := h.stream(t)
		return state, state.FirstSeq > seq
	})
}

func stepUntilFetched(t *testing.T, intake *Intake, source *recordingSource, n int) {
	t.Helper()
	testwait.Until(t, "the intake to fetch "+strconv.Itoa(n)+" messages", func() ([]uint64, bool) {
		if err := intake.step(t.Context()); err != nil {
			t.Fatal(err)
		}
		return source.seqs(), len(source.seqs()) >= n
	})
}

func TestOnAHubTheIntakeServesTheProvisionedFiltersGrantedRepositoriesAlone(t *testing.T) {
	t.Parallel()
	hub := ciCopiesHub(t)
	db := openPool(t)
	if changes := hub.provision(t); !slices.Equal(changes, []changeKey{{stream: topology.CICopiesStream}}) {
		t.Fatalf("the provisioner naming no repository made %v, want the stream alone", changes)
	}
	intake, source, registry := hub.intake(t, db, exampleRepo, sessionsRepo)
	if err := intake.step(t.Context()); !errors.Is(err, ErrDurableMissing) {
		t.Fatalf("step before the provisioner made the durable = %v, want ErrDurableMissing", err)
	}
	before := hub.publish(t, runMessage(t, "d-before", exampleRepo, exampleRun(30000000, 1, "completed", "success")))

	made := hub.provision(t, exampleRepo)
	if want := []changeKey{{stream: topology.CICopiesStream, consumer: topology.HostedCIDurable}}; !slices.Equal(made, want) {
		t.Fatalf("the provisioner naming %s made %v, want %v", exampleRepo, made, want)
	}
	durable := hub.durable(t)
	want := []string{"envoy.ci.copies.example-org.example-repo.workflow_job.*", "envoy.ci.copies.example-org.example-repo.workflow_run.*"}
	if got := slices.Sorted(slices.Values(durable.Config.FilterSubjects)); !durable.Exists || !slices.Equal(got, want) || durable.Config.FilterSubject != "" {
		t.Fatalf("the hub's durable = %+v, want one over exactly %q", durable, want)
	}
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	if row := readCoverage(t, db); !row.since.Equal(time.UnixMicro(durable.Created)) {
		t.Errorf("coverage since %s, want the durable's creation %s, its DeliverNew boundary", row.since, time.UnixMicro(durable.Created).UTC())
	}
	if served := readServed(t, db); !slices.Equal(served, []string{exampleRepo}) {
		t.Errorf("served = %v, want %s alone: the filter does not name %s", served, exampleRepo, sessionsRepo)
	}
	if got := unfilteredGauge(t, registry); got != "1" {
		t.Errorf("envoy_dispatch_hosted_ci_unfiltered_repositories = %q, want 1", got)
	}

	served := hub.publish(t, runMessage(t, "d-served", exampleRepo, exampleRun(30000001, 1, "completed", "success")))
	cased := hub.publish(t, runMessage(t, "d-cased", "Example-Org/example-repo", exampleRun(30000002, 1, "completed", "success")))
	unfiltered := hub.publish(t, runMessage(t, "d-unfiltered", sessionsRepo, exampleRun(30000003, 1, "completed", "success")))
	ungranted := hub.publish(t, runMessage(t, "d-ungranted", "example-org/ungranted", exampleRun(30000009, 1, "completed", "success")))
	job := hub.publish(t, jobMessage(t, "d-job", exampleRepo, exampleJob(40000001, 30000001, 1, "completed", "success")))
	stepUntilFetched(t, intake, source, 2)
	if got := source.seqs(); !slices.Equal(got, []uint64{served, job}) {
		t.Errorf("the durable delivered %v, want the served repository's %d and %d alone (not %d before its creation, the cased %d, the unfiltered %d nor the ungranted %d)",
			got, served, job, before, cased, unfiltered, ungranted)
	}
	settled := hub.awaitAckFloor(t, job)
	if settled.NumPending != 0 || settled.NumAckPending != 0 {
		t.Errorf("the durable holds %d pending and %d unacknowledged, want none", settled.NumPending, settled.NumAckPending)
	}
	if n := countRows(t, db, "hosted_ci_runs"); n != 1 {
		t.Errorf("hosted_ci_runs holds %d rows, want the served run alone", n)
	}
}

func TestOnAHubARepositoryTheProvisionerAddsKeepsTheDurablesPositionAndIsCoveredFromThen(t *testing.T) {
	t.Parallel()
	hub := ciCopiesHub(t)
	db := openPool(t)
	hub.provision(t, exampleRepo)
	first, firstSource, registry := hub.intake(t, db, exampleRepo, sessionsRepo)
	if err := first.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	acked := hub.publish(t, runMessage(t, "d-acked", exampleRepo, exampleRun(30000001, 1, "completed", "success")))
	stepUntilFetched(t, first, firstSource, 1)
	before := hub.awaitAckFloor(t, acked)
	during := hub.publish(t, runMessage(t, "d-during", exampleRepo, exampleRun(30000002, 1, "completed", "success")))

	if changes, want := hub.provision(t, exampleRepo, sessionsRepo), []changeKey{{topology.CICopiesStream, topology.HostedCIDurable, "filter_subject"}}; !slices.Equal(changes, want) {
		t.Fatalf("the provisioner naming a second repository changed %v, want %v", changes, want)
	}
	updated := hub.durable(t)
	if updated.Created != before.Created || len(updated.Config.FilterSubjects) != 4 {
		t.Fatalf("after the provisioner's update the durable = %+v, want the same durable (created %d) over both repositories", updated, before.Created)
	}
	if updated.AckFloorStreamSeq < acked || updated.NumPending != 1 || updated.NumAckPending != 0 {
		t.Errorf("after the update the ack floor is %d with %d pending and %d unacknowledged, want %d kept and the message published before the update pending",
			updated.AckFloorStreamSeq, updated.NumPending, updated.NumAckPending, acked)
	}
	joined := time.Now()
	added := hub.publish(t, runMessage(t, "d-added", sessionsRepo, exampleRun(30000003, 1, "completed", "success")))
	stepUntilFetched(t, first, firstSource, 3)
	if got := firstSource.seqs(); !slices.Equal(got, []uint64{acked, during, added}) {
		t.Errorf("the durable delivered %v, want %d, %d and %d each once", got, acked, during, added)
	}
	hub.awaitAckFloor(t, added)
	if err := first.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	enrolled := enrolments(t, db)
	if len(enrolled) != 2 || enrolled[sessionsRepo].Before(joined.Add(-time.Second)) || !enrolled[exampleRepo].Before(enrolled[sessionsRepo]) {
		t.Errorf("enrolments %v, want %s from its first bind and %s from when a bind first saw it in the filter", enrolled, exampleRepo, sessionsRepo)
	}
	if served := readServed(t, db); !slices.Equal(served, []string{exampleRepo, sessionsRepo}) || unfilteredGauge(t, registry) != "0" {
		t.Errorf("served = %v with %s unfiltered, want both and none", served, unfilteredGauge(t, registry))
	}
	if n := countRows(t, db, "hosted_ci_runs"); n != 3 {
		t.Errorf("hosted_ci_runs holds %d rows, want 3", n)
	}

	restarted, restartedSource, _ := hub.intake(t, db, sessionsRepo, exampleRepo)
	if err := restarted.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	if again := hub.durable(t); again.Created != before.Created || len(restartedSource.seqs()) != 0 {
		t.Errorf("a restart fetched %v and left the durable %+v, want nothing delivered again", restartedSource.seqs(), again)
	}
	if again := enrolments(t, db); len(again) != 2 || !again[sessionsRepo].Equal(enrolled[sessionsRepo]) {
		t.Errorf("a restart enrolled again: %v, want %v", again, enrolled)
	}
}

// The copy stream drops a message only by its age (12 hours, and new messages refused when it is
// full). A durable that holds nothing counts no loss while the stream ages out another repository's
// messages.
func TestOnAHubAQuietDurableCountsNoLossWhileTheStreamAgesOutAnotherRepositorysMessages(t *testing.T) {
	t.Parallel()
	hub := ciCopiesHub(t)
	db := openPool(t)
	hub.provisionAging(t, hubRetention, exampleRepo)
	intake, source, _ := hub.intake(t, db, exampleRepo)
	applied := hub.publish(t, runMessage(t, "d-applied", exampleRepo, exampleRun(30000001, 1, "completed", "success")))
	stepUntilFetched(t, intake, source, 1)
	hub.awaitAckFloor(t, applied)
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	since := readCoverage(t, db).since
	const reads = 6
	var others []uint64
	for n := range reads {
		others = append(others, hub.publish(t, runMessage(t, "d-other-"+strconv.Itoa(n), sessionsRepo, exampleRun(30000100+int64(n), 1, "completed", "success"))))
		if err := intake.step(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	hub.awaitAged(t, others[len(others)-1])
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	stream, durable := hub.stream(t), hub.durable(t)
	if stream.FirstSeq <= durable.AckFloorStreamSeq+1 || durable.NumPending != 0 || durable.NumAckPending != 0 {
		t.Fatalf("control: the stream's first message is %d and the durable's ack floor %d, with %d pending and %d unacknowledged; want the stream past the floor of a durable that holds nothing",
			stream.FirstSeq, durable.AckFloorStreamSeq, durable.NumPending, durable.NumAckPending)
	}
	if n := countHoles(t, db, "stream_loss"); n != 0 {
		t.Errorf("the intake counted %d stream losses while the stream aged out only another repository's messages, want none", n)
	}
	if row := readCoverage(t, db); !row.since.Equal(since) {
		t.Errorf("coverage since %s after %d reads, want %s kept", row.since, reads, since)
	}
	if got := source.seqs(); !slices.Equal(got, []uint64{applied}) {
		t.Errorf("the durable delivered %v, want %d alone", got, applied)
	}
}

func hubFacts(t *testing.T, db DB, runID int64) Facts {
	t.Helper()
	request := runRequest()
	request.RunID = runID
	facts, err := ReadFacts(t.Context(), db, readerCaller(t), request, clock.Real())
	if err != nil {
		t.Fatalf("ReadFacts of run %d: %v", runID, err)
	}
	return facts
}

// ENVOY_CI_COPIES keeps a message 12 hours and then drops it. An intake that reads nothing for
// longer than that (here, longer than hubRetention) finds the drop as one loss of every repository
// when it next runs, starts its coverage again then, and stores none of the dropped deliveries. The
// facts route then answers unknown for each object the window held, and never pending or terminal:
// not_seen for a run none of whose deliveries the intake read, and outside_coverage for a run it read
// in progress whose completion the stream dropped. The route reads PostgreSQL alone and this package
// holds no GitHub client, so an unknown answer leaves each such object to the caller's own read of
// it, the one GitHub read per missed object of the 12-hour decision
// (dispatch://INFRA-3663/ask/b4cc56c7-e2ce-4ac4-ab23-bcf38799cb13). A run published after the loss
// reads terminal again.
func TestOnAHubAWindowOlderThanTheCopyStreamsRetentionIsOneLossAndEachObjectInItReadsUnknown(t *testing.T) {
	t.Parallel()
	const runningRun, unreadRun, laterRun = 30000020, 30000021, 30000022
	hub := ciCopiesHub(t)
	db := openPool(t)
	hub.provisionAging(t, hubRetention, exampleRepo)
	intake, source, _ := hub.intake(t, db, exampleRepo)
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	started := time.Now().UTC().Format(time.RFC3339Nano)
	running := exampleRun(runningRun, 1, "in_progress", "")
	running["run_started_at"] = started
	applied := hub.publish(t, runMessage(t, "d-running", exampleRepo, running))
	stepUntilFetched(t, intake, source, 1)
	hub.awaitAckFloor(t, applied)
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	created := time.UnixMicro(hub.durable(t).Created)
	if n := countHoles(t, db, "stream_loss"); n != 0 {
		t.Fatalf("control: %d stream losses before the intake stopped reading, want none", n)
	}
	if facts := hubFacts(t, db, runningRun); facts.State != StatePending {
		t.Fatalf("control: before the window run %d reads %+v, want pending", runningRun, facts)
	}

	completed := exampleRun(runningRun, 1, "completed", "success")
	completed["run_started_at"] = started
	dropped := []uint64{
		hub.publish(t, runMessage(t, "d-running-done", exampleRepo, completed)),
		hub.publish(t, runMessage(t, "d-unread", exampleRepo, exampleRun(unreadRun, 1, "completed", "success"))),
	}
	hub.awaitAged(t, dropped[len(dropped)-1])
	restarted := time.Now()
	for range 3 {
		if err := intake.step(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if n := countHoles(t, db, "stream_loss"); n != 1 {
		t.Errorf("the stream aged out %v before the intake read them, and the intake counted %d losses; want 1", dropped, n)
	}
	if row := readCoverage(t, db); !row.since.After(created) || row.since.Before(restarted.Add(-time.Second)) {
		t.Errorf("coverage since %s, want it again from when the intake found the loss, after %s", row.since, restarted)
	}
	if got := source.seqs(); !slices.Equal(got, []uint64{applied}) {
		t.Errorf("the durable delivered %v, want %d alone: the stream aged out %v", got, applied, dropped)
	}
	if n := countRows(t, db, "hosted_ci_runs"); n != 1 {
		t.Errorf("hosted_ci_runs holds %d rows, want the run read before the loss alone", n)
	}
	for _, want := range []struct {
		run    int64
		reason string
	}{{runningRun, ReasonOutsideCoverage}, {unreadRun, ReasonNotSeen}} {
		if facts := hubFacts(t, db, want.run); facts.State != StateUnknown || facts.Reason != want.reason {
			t.Errorf("after the window run %d reads %+v, want unknown/%s", want.run, facts, want.reason)
		}
	}

	later := hub.publish(t, runMessage(t, "d-later", exampleRepo, exampleRun(laterRun, 1, "completed", "success")))
	stepUntilFetched(t, intake, source, 2)
	hub.awaitAckFloor(t, later)
	if facts := hubFacts(t, db, laterRun); facts.State != StateTerminal {
		t.Errorf("control: run %d, published after the loss, reads %+v, want terminal", laterRun, facts)
	}
}
