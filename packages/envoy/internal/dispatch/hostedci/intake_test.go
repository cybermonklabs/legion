package hostedci

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/topology"
)

type fakeSource struct {
	mu       sync.Mutex
	batches  [][]Message
	consumer bus.CIConsumerState
	stream   bus.NotificationStreamState
	fetches  int
	asked    []fetchAsk
	acked    []uint64
	naked    []uint64
}

type fetchAsk struct {
	max  int
	wait time.Duration
}

func (f *fakeSource) Fetch(ctx context.Context, max int, wait time.Duration) ([]Message, error) {
	f.mu.Lock()
	f.fetches++
	f.asked = append(f.asked, fetchAsk{max, wait})
	if len(f.batches) > 0 {
		batch := f.batches[0]
		f.batches = f.batches[1:]
		f.mu.Unlock()
		return batch, nil
	}
	f.mu.Unlock()
	select {
	case <-ctx.Done():
	case <-time.After(10 * time.Millisecond):
	}
	return nil, nil
}

func (f *fakeSource) Consumer(context.Context) (bus.CIConsumerState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.consumer, nil
}

func (f *fakeSource) Stream(context.Context) (bus.NotificationStreamState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stream, nil
}

func (f *fakeSource) setConsumer(change func(*bus.CIConsumerState)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(&f.consumer)
}

func (f *fakeSource) fetchCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fetches
}

func (f *fakeSource) message(seq uint64, published time.Time, data []byte, onAck func()) Message {
	var envelope contracts.Envelope
	_ = json.Unmarshal(data, &envelope)
	return Message{
		Subject: envelope.Topic, Data: data, StreamSeq: seq, Published: published,
		Ack: func() error {
			if onAck != nil {
				onAck()
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			f.acked = append(f.acked, seq)
			return nil
		},
		Nak: func() error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.naked = append(f.naked, seq)
			return nil
		},
	}
}

func newFakeSource(created time.Time) *fakeSource {
	return &fakeSource{
		consumer: bus.CIConsumerState{Exists: true, Created: created.UnixMicro(), Config: provisioned(exampleRepo)},
		stream:   bus.NotificationStreamState{FirstSeq: 1},
	}
}

func provisioned(repositories ...string) nats.ConsumerConfig {
	config := nats.ConsumerConfig{
		Durable: topology.HostedCIDurable, AckPolicy: nats.AckExplicitPolicy, DeliverPolicy: nats.DeliverNewPolicy,
		ReplayPolicy: nats.ReplayInstantPolicy, MaxDeliver: -1, MaxAckPending: 1000, AckWait: time.Minute,
	}
	for _, repository := range repositories {
		config.FilterSubjects = append(config.FilterSubjects, repositorySubjects(repository)...)
	}
	return config
}

func intakeGrants(t *testing.T) []Grant {
	t.Helper()
	grants, err := ParseGrants(grantsJSON(t, exampleGrant()))
	if err != nil {
		t.Fatal(err)
	}
	return grants
}

func holdIntakeDuty(t *testing.T, db DB, intake *Intake) {
	t.Helper()
	if _, err := db.Exec(t.Context(), `insert into duty_holds (name, holder, expires_at) values ($1, $2, now() + interval '1 hour')
		on conflict (name) do update set holder = excluded.holder, expires_at = excluded.expires_at`, IntakeDuty, intake.holder); err != nil {
		t.Fatal(err)
	}
}

func newTestIntake(t *testing.T, source Source, db DB) *Intake {
	t.Helper()
	intake := NewIntake(IntakeOptions{Source: source, DB: db, Grants: intakeGrants(t), Logger: slog.New(slog.DiscardHandler), Clock: clock.Real()})
	holdIntakeDuty(t, db, intake)
	return intake
}

func TestTheIntakeCommitsEachBatchBeforeItAcksAnyMessage(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	source := newFakeSource(morning.Add(-time.Hour))
	visibleAtAck := map[string]bool{}
	var mu sync.Mutex
	observe := func(name string, query string, args ...any) func() {
		return func() {
			var n int
			if err := db.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
				t.Error(err)
			}
			mu.Lock()
			visibleAtAck[name] = n == 1
			mu.Unlock()
		}
	}
	source.batches = [][]Message{{
		source.message(1, morning, runMessage(t, "d-run", exampleRepo, exampleRun(30000001, 1, "completed", "success")),
			observe("run", `select count(*) from hosted_ci_runs where repo = $1 and run_id = 30000001`, exampleRepo)),
		source.message(2, morning, jobMessage(t, "d-job", exampleRepo, exampleJob(40000001, 30000001, 1, "completed", "success")),
			observe("job", `select count(*) from hosted_ci_jobs where repo = $1 and job_id = 40000001`, exampleRepo)),
		source.message(3, morning, runMessage(t, "d-other", "example-org/unenrolled", exampleRun(30000009, 1, "completed", "success")), nil),
	}}
	intake := newTestIntake(t, source, db)
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !visibleAtAck["run"] || !visibleAtAck["job"] {
		t.Errorf("rows visible to another connection when their messages were acked: %v, want both", visibleAtAck)
	}
	if len(source.acked) != 3 || len(source.naked) != 0 {
		t.Errorf("acked %v and naked %v, want all three acked", source.acked, source.naked)
	}
	if n := countRows(t, db, "hosted_ci_runs"); n != 1 {
		t.Errorf("hosted_ci_runs holds %d rows, want the enrolled repository's run alone", n)
	}
}

type failingCommit struct {
	DB
}

func (f failingCommit) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := f.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return refusedCommitTx{tx}, nil
}

type refusedCommitTx struct {
	pgx.Tx
}

var errCommitRefused = errors.New("the test refuses the commit")

func (tx refusedCommitTx) Commit(ctx context.Context) error {
	_ = tx.Tx.Rollback(ctx)
	return errCommitRefused
}

func TestTheIntakeNaksABatchWhoseCommitFails(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	source := newFakeSource(morning.Add(-time.Hour))
	source.batches = [][]Message{{
		source.message(1, morning, runMessage(t, "d-run", exampleRepo, exampleRun(30000001, 1, "completed", "success")), nil),
		source.message(2, morning, jobMessage(t, "d-job", exampleRepo, exampleJob(40000001, 30000001, 1, "completed", "success")), nil),
	}}
	intake := newTestIntake(t, source, failingCommit{db})
	if err := intake.step(t.Context()); !errors.Is(err, errCommitRefused) {
		t.Fatalf("step = %v, want the refused commit", err)
	}
	if len(source.acked) != 0 || len(source.naked) != 2 {
		t.Errorf("acked %v and naked %v, want both naked and none acked", source.acked, source.naked)
	}
	if n := countRows(t, db, "hosted_ci_runs") + countRows(t, db, "hosted_ci_jobs"); n != 0 {
		t.Errorf("a refused commit left %d rows", n)
	}
}

func TestTheIntakeRecordsAHoleForWhatItCannotKeep(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	source := newFakeSource(morning.Add(-time.Hour))
	source.batches = [][]Message{{
		source.message(1, morning, omittedMessage(t, "workflow_run", "d-omitted", exampleRepo, exampleRun(30000001, 1, "completed", "success")), nil),
		source.message(2, morning.Add(time.Second), omittedMessage(t, "workflow_job", "d-omitted-other", "example-org/unenrolled", exampleJob(40000009, 30000009, 1, "completed", "success")), nil),
		source.message(3, morning.Add(2*time.Second), []byte("not an envelope"), nil),
	}}
	intake := newTestIntake(t, source, db)
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(t.Context(), `select repo, reason, stream_seq, at from hosted_ci_holes where reason <> 'enrolled' order by stream_seq`)
	if err != nil {
		t.Fatal(err)
	}
	type hole struct {
		repo, reason string
		seq          int64
		at           time.Time
	}
	holes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (hole, error) {
		var h hole
		return h, row.Scan(&h.repo, &h.reason, &h.seq, &h.at)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(holes) != 2 || holes[0].repo != exampleRepo || holes[0].reason != "body_omitted" || holes[0].seq != 1 || !holes[0].at.Equal(morning) ||
		holes[1].repo != "*" || holes[1].reason != "undecodable" || holes[1].seq != 3 {
		t.Errorf("holes = %+v, want the enrolled repository's omitted body and the unreadable message", holes)
	}
	if len(source.acked) != 3 {
		t.Errorf("acked %v, want every message", source.acked)
	}
}

type coverageRow struct {
	created, since time.Time
	through        *time.Time
	seq            int64
}

func readCoverage(t *testing.T, db DB) coverageRow {
	t.Helper()
	var row coverageRow
	if err := db.QueryRow(t.Context(), `select consumer_created, covered_since, applied_through, applied_seq from hosted_ci_coverage where durable = $1`,
		topology.HostedCIDurable).Scan(&row.created, &row.since, &row.through, &row.seq); err != nil {
		t.Fatal(err)
	}
	return row
}

func countHoles(t *testing.T, db DB, reason string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(t.Context(), `select count(*) from hosted_ci_holes where repo = '*' and reason = $1`, reason).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCoverageBeginsAtTheDurablesCreationAndFollowsTheAckFloor(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	created := morning.Add(-time.Hour).Truncate(time.Microsecond)
	source := newFakeSource(created)
	source.batches = [][]Message{{
		source.message(1, morning, runMessage(t, "d-1", exampleRepo, exampleRun(30000001, 1, "queued", "")), nil),
		source.message(2, morning.Add(time.Second), runMessage(t, "d-2", exampleRepo, exampleRun(30000001, 1, "in_progress", "")), nil),
	}}
	intake := newTestIntake(t, source, db)
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	row := readCoverage(t, db)
	if !row.created.Equal(created) || !row.since.Equal(created) {
		t.Fatalf("coverage = %+v, want it to begin at the durable's creation %s", row, created)
	}
	source.setConsumer(func(c *bus.CIConsumerState) { c.AckFloorStreamSeq = 2 })
	source.stream.LastSeq = 2
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	row = readCoverage(t, db)
	if row.seq != 2 || row.through == nil || !row.through.Equal(morning.Add(time.Second)) {
		t.Errorf("coverage = %+v, want applied through the publish time of sequence 2", row)
	}
	if !row.since.Equal(created) || countHoles(t, db, "stream_loss") != 0 {
		t.Errorf("coverage = %+v with %d losses, want no loss", row, countHoles(t, db, "stream_loss"))
	}
}

func TestCoverageRestartsWhenTheDurableIsMadeAgain(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	created := morning.Add(-time.Hour).Truncate(time.Microsecond)
	source := newFakeSource(created)
	intake := newTestIntake(t, source, db)
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	remade := time.Now().Truncate(time.Microsecond)
	source.setConsumer(func(c *bus.CIConsumerState) { c.Created = remade.UnixMicro() })
	before := time.Now()
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	row := readCoverage(t, db)
	if !row.created.Equal(remade) || row.since.Before(before.Add(-time.Second)) || countHoles(t, db, "stream_loss") != 1 {
		t.Errorf("coverage = %+v with %d losses, want a loss and coverage again from now", row, countHoles(t, db, "stream_loss"))
	}
}

func TestCoverageRestartsWhenTheStreamDroppedMessagesTheIntakeHadNotSeen(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	created := morning.Add(-time.Hour).Truncate(time.Microsecond)
	source := newFakeSource(created)
	source.setConsumer(func(c *bus.CIConsumerState) { c.AckFloorStreamSeq, c.NumPending = 2, 4 })
	source.stream = bus.NotificationStreamState{FirstSeq: 3, LastSeq: 9}
	intake := newTestIntake(t, source, db)
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	if row := readCoverage(t, db); countHoles(t, db, "stream_loss") != 0 || row.seq != 2 {
		t.Fatalf("control: coverage %+v with %d losses, want no loss and seen through the ack floor of a durable with messages pending", row, countHoles(t, db, "stream_loss"))
	}
	source.mu.Lock()
	source.stream = bus.NotificationStreamState{FirstSeq: 7, LastSeq: 9}
	source.mu.Unlock()
	before := time.Now()
	for range 3 {
		if err := intake.step(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	row := readCoverage(t, db)
	if countHoles(t, db, "stream_loss") != 1 || row.since.Before(before.Add(-time.Second)) || row.seq != 6 {
		t.Errorf("coverage = %+v with %d losses, want one loss, coverage again from now and seen through the message before the stream's first", row, countHoles(t, db, "stream_loss"))
	}
}

func TestAnIntakeThatLostItsHoldWritesNeitherABatchNorTheCoverage(t *testing.T) {
	t.Parallel()
	for name, lose := range map[string]func(t *testing.T, db DB){
		"another process took the hold": func(t *testing.T, db DB) { newTestIntake(t, newFakeSource(morning), db) },
		"the hold lapsed": func(t *testing.T, db DB) {
			if _, err := db.Exec(t.Context(), `update duty_holds set expires_at = now() - interval '1 second' where name = $1`, IntakeDuty); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openPool(t)
			source := newFakeSource(morning.Add(-time.Hour))
			source.batches = [][]Message{{
				source.message(1, morning, runMessage(t, "d-run", exampleRepo, exampleRun(30000001, 1, "completed", "success")), nil),
			}}
			stale := newTestIntake(t, source, db)
			lose(t, db)
			if err := stale.step(t.Context()); !errors.Is(err, duty.ErrHoldLost) {
				t.Fatalf("the batch of an intake that lost its hold = %v, want ErrHoldLost", err)
			}
			if n := countRows(t, db, "hosted_ci_runs"); len(source.acked) != 0 || len(source.naked) != 1 || n != 0 {
				t.Errorf("acked %v, naked %v and stored %d runs, want the message naked and no run stored", source.acked, source.naked, n)
			}
			if err := stale.cover(t.Context()); !errors.Is(err, duty.ErrHoldLost) {
				t.Fatalf("the coverage of an intake that lost its hold = %v, want ErrHoldLost", err)
			}
			if n := countRows(t, db, "hosted_ci_coverage") + countRows(t, db, "hosted_ci_holes"); n != 0 {
				t.Errorf("an intake that lost its hold wrote %d coverage and hole rows, want none", n)
			}
			holdIntakeDuty(t, db, stale)
			if err := stale.cover(t.Context()); err != nil {
				t.Fatalf("control: the coverage of the intake once it holds the duty again = %v", err)
			}
			if n := countRows(t, db, "hosted_ci_coverage"); n != 1 {
				t.Errorf("control: the intake that holds the duty wrote %d coverage rows, want 1", n)
			}
		})
	}
}

func TestARedeliveredMessageRecordsItsHoleOnce(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	source := newFakeSource(morning.Add(-time.Hour))
	delivery := func() []Message {
		return []Message{
			source.message(1, morning, omittedMessage(t, "workflow_run", "d-omitted", exampleRepo, exampleRun(30000001, 1, "completed", "success")), nil),
			source.message(2, morning.Add(time.Second), []byte("not an envelope"), nil),
		}
	}
	source.batches = [][]Message{delivery(), delivery()}
	intake := newTestIntake(t, source, db)
	for range 2 {
		if err := intake.step(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if len(source.acked) != 4 {
		t.Fatalf("control: acked %v, want both deliveries of both messages", source.acked)
	}
	var n int
	if err := db.QueryRow(t.Context(), `select count(*) from hosted_ci_holes where reason <> 'enrolled'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("two deliveries of an omitted body and of an unreadable message left %d holes, want 2", n)
	}
}

func TestTheIntakeFetchesNothingWhileTheHubLacksTheStream(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	source := newFakeSource(morning)
	source.consumer = bus.CIConsumerState{StreamAbsent: true}
	intake := newTestIntake(t, source, db)
	if err := intake.step(t.Context()); !errors.Is(err, ErrStreamMissing) {
		t.Fatalf("step = %v, want ErrStreamMissing", err)
	}
	if source.fetchCount() != 0 {
		t.Errorf("the intake fetched %d times on a stream the hub lacks", source.fetchCount())
	}
}

func TestTheIntakeWaitsForTheProvisionerToMakeItsDurable(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	source := newFakeSource(morning)
	source.consumer = bus.CIConsumerState{}
	intake := newTestIntake(t, source, db)
	if err := intake.step(t.Context()); !errors.Is(err, ErrDurableMissing) {
		t.Fatalf("step = %v, want ErrDurableMissing", err)
	}
	if source.fetchCount() != 0 {
		t.Errorf("the intake fetched %d times from a durable the hub lacks", source.fetchCount())
	}
}

func readServed(t *testing.T, db DB) []string {
	t.Helper()
	var served []string
	if err := db.QueryRow(t.Context(), `select served from hosted_ci_coverage where durable = $1`, topology.HostedCIDurable).Scan(&served); err != nil {
		t.Fatal(err)
	}
	return served
}

func enrolments(t *testing.T, db DB) map[string]time.Time {
	t.Helper()
	rows, err := db.Query(t.Context(), `select repo, at from hosted_ci_holes where reason = 'enrolled'`)
	if err != nil {
		t.Fatal(err)
	}
	type enrolment struct {
		repo string
		at   time.Time
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (enrolment, error) {
		var e enrolment
		return e, row.Scan(&e.repo, &e.at)
	})
	if err != nil {
		t.Fatal(err)
	}
	byRepo := map[string]time.Time{}
	for _, e := range found {
		if _, twice := byRepo[e.repo]; twice {
			t.Errorf("%s was enrolled twice", e.repo)
		}
		byRepo[e.repo] = e.at
	}
	return byRepo
}

func unfilteredGauge(t *testing.T, registry *metrics.Registry) string {
	t.Helper()
	const name = "envoy_dispatch_hosted_ci_unfiltered_repositories"
	for _, line := range strings.Split(string(registry.Text(name)), "\n") {
		if value, found := strings.CutPrefix(line, name+" "); found {
			return value
		}
	}
	return ""
}

func TestTheIntakeServesOnlyRepositoriesBothGrantedAndFiltered(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	const runbookRepo = "example-org/example-runbook"
	source := newFakeSource(morning.Add(-time.Hour))
	source.consumer.Config = provisioned(exampleRepo, runbookRepo)
	source.batches = [][]Message{{
		source.message(1, morning, runMessage(t, "d-served", exampleRepo, exampleRun(30000001, 1, "completed", "success")), nil),
		source.message(2, morning, runMessage(t, "d-ungranted", runbookRepo, exampleRun(30000002, 1, "completed", "success")), nil),
		source.message(3, morning, runMessage(t, "d-unfiltered", sessionsRepo, exampleRun(30000003, 1, "completed", "success")), nil),
	}}
	grant := exampleGrant()
	grant["read"] = []any{exampleRepo, sessionsRepo}
	grants, err := ParseGrants(grantsJSON(t, grant))
	if err != nil {
		t.Fatal(err)
	}
	registry := metrics.New()
	intake := NewIntake(IntakeOptions{Source: source, DB: db, Grants: grants, Logger: slog.New(slog.DiscardHandler), Metrics: registry})
	holdIntakeDuty(t, db, intake)
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(t.Context(), `select repo from hosted_ci_runs order by repo`)
	if err != nil {
		t.Fatal(err)
	}
	repos, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(repos, []string{exampleRepo}) {
		t.Errorf("hosted_ci_runs holds runs of %v, want the granted and filtered repository alone", repos)
	}
	if served := readServed(t, db); !slices.Equal(served, []string{exampleRepo}) {
		t.Errorf("served = %v, want %s alone: %s has no grant and %s is not in the filter", served, exampleRepo, runbookRepo, sessionsRepo)
	}
	if got := unfilteredGauge(t, registry); got != "1" {
		t.Errorf("envoy_dispatch_hosted_ci_unfiltered_repositories = %q, want 1, the granted repository the filter misses", got)
	}
	if len(source.acked) != 3 {
		t.Errorf("acked %v, want every message", source.acked)
	}
}

func readNamed(t *testing.T, db DB) []string {
	t.Helper()
	var named []string
	if err := db.QueryRow(t.Context(), `select named from hosted_ci_coverage where durable = $1`, topology.HostedCIDurable).Scan(&named); err != nil {
		t.Fatal(err)
	}
	return named
}

// A delivery whose payload names the served repository in another case, on its own subject or on
// the served one, is not copied, and until a delivery names the repository exactly its facts are
// refused: a repository GitHub names in another case publishes on subjects the lower-case filter
// never matches, so its runs must never read as unseen under coverage.
func TestAPayloadWhoseRepositoryDiffersInCaseFromTheFilterIsNotServed(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	source := newFakeSource(morning.Add(-time.Hour))
	cased := source.message(1, morning, runMessage(t, "d-cased", "Example-Org/example-repo", exampleRun(30000001, 1, "completed", "success")), nil)
	if cased.Subject != "envoy.ci.copies.Example-Org.example-repo.workflow_run.completed" {
		t.Fatalf("control: the listener's subject of the payload is %q, want its owner as sent", cased.Subject)
	}
	onTheServedSubject := source.message(2, morning, runMessage(t, "d-cased-served", "Example-Org/example-repo", exampleRun(30000001, 1, "completed", "success")), nil)
	onTheServedSubject.Subject = contracts.GitHubCICopyReferenceStreamSubject(contracts.GithubCICopySubject("example-org", "example-repo", contracts.GithubWorkflowRun, "completed"))
	source.batches = [][]Message{{cased, onTheServedSubject}}
	intake := newTestIntake(t, source, db)
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, db, "hosted_ci_runs"); n != 0 {
		t.Errorf("payloads naming %s were stored as %d runs of the served repository", "Example-Org/example-repo", n)
	}
	if _, err := ReadFacts(t.Context(), db, readerCaller(t), runRequest(), clock.Real()); !errors.Is(err, ErrNotServed) {
		t.Errorf("ReadFacts after deliveries naming the repository in another case = %v, want ErrNotServed", err)
	}
	source.mu.Lock()
	source.batches = [][]Message{{source.message(3, morning.Add(time.Second), runMessage(t, "d-exact", exampleRepo, exampleRun(30000002, 1, "completed", "success")), nil)}}
	source.mu.Unlock()
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	if named := readNamed(t, db); !slices.Equal(named, []string{exampleRepo}) {
		t.Errorf("named = %v, want %s once a delivery names it exactly", named, exampleRepo)
	}
	facts, err := ReadFacts(t.Context(), db, readerCaller(t), runRequest(), clock.Real())
	if err != nil || facts.State != StateUnknown || facts.Reason != ReasonNotSeen {
		t.Errorf("control: ReadFacts of the run only a cased payload named = %+v, %v; want unknown/not_seen", facts, err)
	}
}

func TestTheIntakeServesNothingWhereTheFilterNamesNoGrantedRepository(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	source := newFakeSource(morning.Add(-time.Hour))
	source.consumer.Config = provisioned("example-org/example-runbook")
	registry := metrics.New()
	intake := NewIntake(IntakeOptions{Source: source, DB: db, Grants: intakeGrants(t), Logger: slog.New(slog.DiscardHandler), Metrics: registry})
	holdIntakeDuty(t, db, intake)
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	if served := readServed(t, db); len(served) != 0 {
		t.Errorf("served = %v, want none", served)
	}
	if got := unfilteredGauge(t, registry); got != "1" {
		t.Errorf("envoy_dispatch_hosted_ci_unfiltered_repositories = %q, want 1", got)
	}
	if _, err := ReadFacts(t.Context(), db, readerCaller(t), runRequest(), clock.Real()); !errors.Is(err, ErrNotServed) {
		t.Errorf("ReadFacts of the granted repository the filter misses = %v, want ErrNotServed", err)
	}
}

func TestARepositoryThatJoinsTheFilterIsCoveredFromWhenTheIntakeFirstSeesIt(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	created := morning.Add(-time.Hour).Truncate(time.Microsecond)
	source := newFakeSource(created)
	grant := exampleGrant()
	grant["read"] = []any{exampleRepo, sessionsRepo}
	grants, err := ParseGrants(grantsJSON(t, grant))
	if err != nil {
		t.Fatal(err)
	}
	registry := metrics.New()
	start := func() *Intake {
		intake := NewIntake(IntakeOptions{Source: source, DB: db, Grants: grants, Logger: slog.New(slog.DiscardHandler), Metrics: registry})
		holdIntakeDuty(t, db, intake)
		return intake
	}
	intake := start()
	firstSeen := time.Now()
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	first := enrolments(t, db)
	if len(first) != 1 || first[exampleRepo].Before(firstSeen.Add(-time.Second)) || unfilteredGauge(t, registry) != "1" {
		t.Fatalf("after the first read: enrolments %v and %s unfiltered, want %s from now and one unfiltered", first, unfilteredGauge(t, registry), exampleRepo)
	}
	source.setConsumer(func(c *bus.CIConsumerState) { c.Config = provisioned(exampleRepo, sessionsRepo) })
	joined := time.Now()
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	second := enrolments(t, db)
	if len(second) != 2 || !second[exampleRepo].Equal(first[exampleRepo]) || second[sessionsRepo].Before(joined.Add(-time.Second)) {
		t.Errorf("after the filter gained %s: enrolments %v, want it from when the intake first saw it and %s unchanged", sessionsRepo, second, exampleRepo)
	}
	if served := readServed(t, db); !slices.Equal(served, []string{exampleRepo, sessionsRepo}) || unfilteredGauge(t, registry) != "0" {
		t.Errorf("served = %v with %s unfiltered, want both and none", served, unfilteredGauge(t, registry))
	}
	if row := readCoverage(t, db); !row.since.Equal(created) {
		t.Errorf("the durable's coverage since %s, want its creation %s kept", row.since, created)
	}
	intake = start()
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	if again := enrolments(t, db); len(again) != 2 || !again[sessionsRepo].Equal(second[sessionsRepo]) {
		t.Errorf("a restart enrolled again: %v, want the enrolments kept", again)
	}
	source.setConsumer(func(c *bus.CIConsumerState) { c.Config = provisioned(exampleRepo) })
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	source.mu.Lock()
	source.stream.LastSeq = 5
	source.mu.Unlock()
	source.setConsumer(func(c *bus.CIConsumerState) { c.Config = provisioned(exampleRepo, sessionsRepo) })
	rejoined := time.Now()
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	var latest time.Time
	if err := db.QueryRow(t.Context(), `select max(at) from hosted_ci_holes where reason = 'enrolled' and repo = $1`, sessionsRepo).Scan(&latest); err != nil {
		t.Fatal(err)
	}
	if latest.Before(rejoined.Add(-time.Second)) {
		t.Errorf("%s left the filter and joined it again, but its latest enrolment is %s, want from its return", sessionsRepo, latest)
	}
}

func TestTheIntakeAsksForABoundedBatchAndWait(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	source := newFakeSource(morning)
	intake := NewIntake(IntakeOptions{Source: source, DB: db, Grants: intakeGrants(t), Logger: slog.New(slog.DiscardHandler)})
	holdIntakeDuty(t, db, intake)
	if err := intake.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(source.asked) != 1 || source.asked[0] != (fetchAsk{intakeBatch, intakeFetchWait}) {
		t.Errorf("the intake asked %+v, want one fetch of at most %d messages within %s", source.asked, intakeBatch, intakeFetchWait)
	}
	if intakeBatch > 1000 || intakeFetchWait > 30*time.Second {
		t.Errorf("a batch of %d and a wait of %s, want at most the durable's 1000 pending and 30 s", intakeBatch, intakeFetchWait)
	}
}

func TestAFailedBatchWaitsLongerEachTimeUpToABound(t *testing.T) {
	t.Parallel()
	var got []time.Duration
	var pause time.Duration
	for range 8 {
		pause = nextRetry(pause)
		got = append(got, pause)
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second, 30 * time.Second}
	if !slices.Equal(got, want) {
		t.Errorf("the pauses after failed batches = %v, want %v", got, want)
	}
}

func TestTheIntakeDoesNotServeAPushDurable(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	source := newFakeSource(morning)
	source.setConsumer(func(c *bus.CIConsumerState) { c.Config.DeliverSubject = "example.deliveries" })
	intake := newTestIntake(t, source, db)
	if err := intake.step(t.Context()); !errors.Is(err, ErrDurableForeign) {
		t.Fatalf("step = %v, want ErrDurableForeign", err)
	}
	if source.fetchCount() != 0 {
		t.Errorf("the intake fetched %d times from a push durable", source.fetchCount())
	}
}

func TestOneIntakeAtATimeHoldsTheDuty(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	first, second := newFakeSource(morning), newFakeSource(morning)
	newHeld := func(source *fakeSource) *Intake {
		intake := NewIntake(IntakeOptions{Source: source, DB: database.Pool, Holds: storetest.RawLeases(t, database.Pool), Grants: intakeGrants(t),
			Logger: slog.New(slog.DiscardHandler), Clock: clock.Real()})
		intake.bindEvery = 50 * time.Millisecond
		return intake
	}
	ctx, cancel := context.WithCancel(t.Context())
	var running sync.WaitGroup
	for _, intake := range []*Intake{newHeld(first), newHeld(second)} {
		running.Go(func() { intake.Run(ctx) })
	}
	deadline := time.Now().Add(30 * time.Second)
	for first.fetchCount()+second.fetchCount() < 20 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	firstFetches, secondFetches := first.fetchCount(), second.fetchCount()
	cancel()
	running.Wait()
	if firstFetches+secondFetches < 20 {
		t.Fatalf("the intakes fetched %d and %d times, want one of them serving", firstFetches, secondFetches)
	}
	if firstFetches > 0 && secondFetches > 0 {
		t.Errorf("both intakes fetched (%d and %d times), want one holder", firstFetches, secondFetches)
	}
}
