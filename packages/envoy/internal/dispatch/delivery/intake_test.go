package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

var tunings = struct {
	sync.Mutex
	byTest map[string]*intakeTuning
}{byTest: map[string]*intakeTuning{}}

func tuningFor(t testing.TB) *intakeTuning {
	tunings.Lock()
	defer tunings.Unlock()
	name := t.Name()
	if tuning, ok := tunings.byTest[name]; ok {
		return tuning
	}
	tuning := newIntakeTuning()
	tuning.callWait.Store(math.MaxInt64)
	tuning.mergedHeadClock = clocktest.TimeoutsAtGiveUp(t, clock.Real())
	for ancestor := name; strings.Contains(ancestor, "/"); {
		ancestor = ancestor[:strings.LastIndex(ancestor, "/")]
		if parent, ok := tunings.byTest[ancestor]; ok {
			tuning = copyTuning(parent)
			break
		}
	}
	tunings.byTest[name] = tuning
	t.Cleanup(func() {
		tunings.Lock()
		defer tunings.Unlock()
		delete(tunings.byTest, name)
	})
	return tuning
}

func copyTuning(from *intakeTuning) *intakeTuning {
	to := &intakeTuning{
		messageTimeout:          from.messageTimeout,
		maxAckPending:           from.maxAckPending,
		ackLanding:              from.ackLanding,
		stopBudget:              from.stopBudget,
		takeDeadline:            from.takeDeadline,
		clock:                   from.clock,
		callClock:               from.callClock,
		mergedHeadClock:         from.mergedHeadClock,
		headWriteMaxDeliveries:  from.headWriteMaxDeliveries,
		headWriteRedeliverAfter: from.headWriteRedeliverAfter,
		createDurable:           from.createDurable,
		fallbackRetry:           from.fallbackRetry,
		log:                     from.log,
	}
	to.callWait.Store(from.callWait.Load())
	to.drainWait.Store(from.drainWait.Load())
	to.stopArmed.Store(from.stopArmed.Load())
	to.beforeRelease.Store(from.beforeRelease.Load())
	to.attempted.Store(from.attempted.Load())
	to.retrying.Store(from.retrying.Load())
	to.checked.Store(from.checked.Load())
	to.awaitingSettings.Store(from.awaitingSettings.Load())
	to.settingsWaiting.Store(from.settingsWaiting.Load())
	return to
}

func deliveryTestPool(t *testing.T) (*store.Pool, context.Context) {
	t.Helper()
	return storetest.Open(t).Pool, t.Context()
}

const branchCommitsMigration = 20261107234701

func deliveryTestLeases(t *testing.T, pool *store.Pool) DurableLeases {
	t.Helper()
	return storetest.RawLeases(t, pool)
}

func deliveryTestIntakeLeases(t *testing.T, pool *store.Pool) IntakeLeases {
	t.Helper()
	callers, err := pool.Leases()
	if err != nil {
		t.Fatalf("open the leases pool: %v", err)
	}
	leases, err := ReserveIntakeLeases(callers)
	if err != nil {
		t.Fatalf("reserve the intakes' callers of the lease pool: %v", err)
	}
	return leases
}

func oneConnectionPool(t *testing.T, pool *store.Pool) (*store.Pool, uint32) {
	t.Helper()
	one := storetest.SingleConnection(t, &store.Store{Pool: pool}).Pool
	var pid uint32
	if err := one.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the backend of the pool of one connection: %v", err)
	}
	return one, pid
}

func holdsTransactionID(t *testing.T, pool *store.Pool, pid uint32) bool {
	t.Helper()
	var holds bool
	if err := pool.QueryRow(t.Context(), `
		select exists (
			select 1 from pg_locks
			where pid = $1 and locktype = 'transactionid' and mode = 'ExclusiveLock' and granted
		)`, pid).Scan(&holds); err != nil {
		t.Fatalf("read whether backend %d holds a transaction id: %v", pid, err)
	}
	return holds
}

var seededProduction = Production{JobNames: []string{"widgets-release / widgets-release"}}

func seedDeliverySettings(t *testing.T, ctx context.Context, pool *store.Pool) DeliverySettings {
	t.Helper()
	settings, err := PutSettings(ctx, pool, DeliverySettings{
		DeployRepo:           "acme/widgets",
		DeployWorkflowPath:   ".github/workflows/deploy.yml",
		ProductionJobNames:   slices.Clone(seededProduction.JobNames),
		PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors:    []string{"octocat"},
		ExcludedRepos:        []string{"acme/playground"},
	}, model.Actor{Kind: "system", ID: "delivery-test"})
	if err != nil {
		t.Fatalf("seed delivery_settings: %v", err)
	}
	return settings
}

const (
	deliveryProject = "DLVY"
	deliveryRepo    = "acme/widgets"
)

const (
	headIssueBand        = 0
	attributionIssueBand = 1000
	deployedIssueBand    = 2000
)

func seedProjectRepository(t *testing.T, ctx context.Context, pool *store.Pool, key, name, repo string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, default_repo) values ($1, $2, 'alice', $3)
		on conflict (key) do update set default_repo = excluded.default_repo
	`, key, name, repo); err != nil {
		t.Fatalf("seed the project with its default repository: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into project_repository_ids (project, repo, repository_id) values ($1, lower($2), $3)
		on conflict (project, repo) do nothing`, key, repo, testRepositoryID(repo)); err != nil {
		t.Fatalf("record the GitHub id of %s for %s: %v", repo, key, err)
	}
}

// testRepositoryID is the GitHub repository id the fixtures give repo where a test names none.
// Production records a project's repository id from GitHub's repository read and a pull carries
// its own, so a seeded project and an envelope or pull read under the same name agree. The
// delivery repository is 31, the id the identity tests name for it.
func testRepositoryID(repo string) int64 {
	if strings.EqualFold(repo, deliveryRepo) {
		return 31
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(repo)))
	return 1_000_000 + int64(h.Sum32()%1_000_000)
}

func testPullRequestID(repo string, number int) int64 {
	return testRepositoryID(repo)*100_000 + int64(number)
}

// withTestIDs gives a pull request envelope's payload each of GitHub's ids it names none of, as
// the listener sends them; an id the payload names, even as 0, stays its own.
func withTestIDs(payload map[string]string, repo string, number int) map[string]string {
	if repo == "" {
		return payload
	}
	filled := maps.Clone(payload)
	if filled == nil {
		filled = map[string]string{}
	}
	if _, named := filled["pull_repository_id"]; !named {
		filled["pull_repository_id"] = strconv.FormatInt(testRepositoryID(repo), 10)
	}
	if _, named := filled["pull_request_id"]; !named {
		filled["pull_request_id"] = strconv.FormatInt(testPullRequestID(repo, number), 10)
	}
	return filled
}

// recordTestRepositoryIDs records the fixtures' GitHub id of each of repos (testRepositoryID) for
// every project that names it, as its default repository or as an issue's own, the way the
// production repository read records it (recordProjectRepositoryIDs). Call it after the projects
// and issues that name the repository are stored.
func recordTestRepositoryIDs(t *testing.T, ctx context.Context, pool *store.Pool, repos ...string) {
	t.Helper()
	for _, repo := range repos {
		if err := recordProjectRepositoryIDs(ctx, pool, repo, testRepositoryID(repo)); err != nil {
			t.Fatalf("record the GitHub id of %s: %v", repo, err)
		}
	}
}

// withTestHeadIDs gives head the fixtures' GitHub ids of its pull request where it names none
// (testRepositoryID, testPullRequestID): every production writer of a head row has them from
// GitHub's read or the listener's envelope. An id the head names stays its own.
func withTestHeadIDs(head PullRequestHead) PullRequestHead {
	if head.PullRepositoryID == 0 {
		head.PullRepositoryID = testRepositoryID(head.Repo)
	}
	if head.PullRequestID == 0 {
		head.PullRequestID = testPullRequestID(head.Repo, head.Number)
	}
	return head
}

// withTestFactIDs gives facts the fixtures' GitHub ids of the pull request where they name none,
// as GitHub's read and the listener's envelope give them (payloadFacts, envelopePullIdentity). The
// pull's own id needs its number (facts.pull); the repository's needs only facts.Repo.
func withTestFactIDs(facts attributionFacts) attributionFacts {
	if facts.Repo == "" {
		return facts
	}
	if facts.ids.repositoryID == 0 {
		facts.ids.repositoryID = testRepositoryID(facts.Repo)
	}
	if facts.ids.pullID == 0 && facts.pull.Number > 0 {
		facts.ids.pullID = testPullRequestID(cmp.Or(facts.pull.Repo, facts.Repo), facts.pull.Number)
	}
	return facts
}

// seedHeadRowIDs stores the head row production writes beside a merged delivery row, from the
// merge's envelope or GitHub's read: with GitHub's ids of the pull request (withTestHeadIDs) and
// its merge commit, without which a merged row keeps no ids (upsertHeadNewIdentity). A pass over
// stored rows holds a delivery row's issue by its head row's ids alone
// (attributionStoredIdentity), so a delivery row with no head row is credited to nobody. The row
// credits issue, the issue the delivery row was stored crediting ("" for nobody), and is read
// and complete under the current rule, so the reconcile offers it no refresh and the stored pass
// moves it with the delivery row (storedJudgement.wants).
func seedHeadRowIDs(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int, issue string) {
	t.Helper()
	read := time.Now()
	head := PullRequestHead{
		Repo: repo, Number: number, HeadSHA: fmt.Sprintf("%040x", 0xbeef0000+number), HeadRef: "topic", BaseRef: "main",
		State: "merged", AttributionSource: string(sourceNone), AttributionComplete: true,
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), CheckedAt: &read,
		MergeCommitSHA: fmt.Sprintf("%040x", number),
	}
	if issue != "" {
		head.IssueKey, head.AttributionSource = &issue, string(sourceTitleBody)
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, withTestHeadIDs(head)); err != nil {
		t.Fatalf("store the head row of %s#%d: %v", repo, number, err)
	}
}

func seedDeliveryProject(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	seedProjectRepository(t, ctx, pool, deliveryProject, "Delivery", deliveryRepo)
}

func publishPullRequestEnvelope(t *testing.T, natsClient *envoybustest.Client, owner, repo string, number int, fields map[string]string) uint64 {
	t.Helper()
	payload, err := json.Marshal(withTestIDs(fields, owner+"/"+repo, number))
	if err != nil {
		t.Fatalf("encode payload: %v", err)
	}
	id := testID(t)
	envelope := contracts.Envelope{
		EventID:       fmt.Sprintf("test-%s-%s-%d-%s", owner, repo, number, id),
		Source:        "github",
		SourceEventID: id,
		Topic:         contracts.GithubResourceSubject(owner, repo, "pr", fmt.Sprintf("%d", number)),
		Payload:       string(payload),
		TraceID:       "test-trace",
		IssuedAt:      time.Now().UnixMilli(),
	}
	stored, err := natsClient.PublishAckWithin(testwait.Context(t), envelope)
	if err != nil {
		t.Fatalf("publish envelope: %v", err)
	}
	return stored.Sequence
}

func publishGitHubEnvelope(t *testing.T, natsClient *envoybustest.Client, topic, payload string) (id string) {
	t.Helper()
	id = testID(t)
	if err := natsClient.Publish(contracts.Envelope{
		EventID: id, Source: "github", SourceEventID: id, Topic: topic, Payload: payload,
		TraceID: "test-trace", IssuedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatalf("publish %s: %v", topic, err)
	}
	return id
}

var testSerials atomic.Uint64

func testID(t testing.TB) string {
	return fmt.Sprintf("%s-%d", t.Name(), testSerials.Add(1))
}

func awaitAcknowledged(t *testing.T, natsClient *envoybustest.Client) {
	t.Helper()
	last := streamLastSeq(t, natsClient)
	var (
		info *natsgo.ConsumerInfo
		err  error
	)
	waitFor(t, func() bool {
		info, err = natsClient.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && info.AckFloor.Stream >= last && info.NumAckPending == 0
	}, func() string {
		return fmt.Sprintf("intake has not acknowledged through stream sequence %d: %+v, %v", last, info, err)
	})
}

func streamLastSeq(t *testing.T, client *envoybustest.Client) uint64 {
	t.Helper()
	stream, err := client.JS().StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	return stream.State.LastSeq
}

func captureIntakeLogs(t *testing.T) func() []map[string]any {
	t.Helper()
	var buffer lockedBuffer
	tuningFor(t).log = slog.New(slog.NewJSONHandler(&buffer, nil))
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the intake's log:\n%s", buffer.String())
		}
	})
	return func() []map[string]any { return loggedRecords(&buffer) }
}

func captureTestLogs(t *testing.T) (logs func() []map[string]any, logger *slog.Logger) {
	t.Helper()
	logs = captureIntakeLogs(t)
	return logs, tuningFor(t).log
}

func loggedRecords(buffer *lockedBuffer) []map[string]any {
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buffer.String()), "\n") {
		var record map[string]any
		if line != "" && json.Unmarshal([]byte(line), &record) == nil {
			records = append(records, record)
		}
	}
	return records
}

type lockedBuffer = logtest.Buffer

func (d *heldDurable) subscribe(deliverSubject string) (*natsgo.Subscription, error) {
	handling, abandon := context.WithCancel(context.Background())
	return d.subscribeWith(handling, abandon, deliverSubject)
}

func pathBaseForTest(workflowPath string) string {
	if i := strings.LastIndex(workflowPath, "/"); i >= 0 {
		return workflowPath[i+1:]
	}
	return workflowPath
}

func capHeadWriteDeliveriesAt(t *testing.T, deliveries uint64) {
	t.Helper()
	tuningFor(t).headWriteMaxDeliveries = deliveries
}

const headWriteRedeliverAfterInTests = time.Millisecond

func redeliverHeadWritesSoon(t *testing.T) {
	t.Helper()
	tuningFor(t).headWriteRedeliverAfter = headWriteRedeliverAfterInTests
}

const messageTimeoutPastTheRun = 6 * time.Hour

func ackWaitPastTheRun(t *testing.T) {
	t.Helper()
	tuningFor(t).messageTimeout = messageTimeoutPastTheRun
}

func loadedSettingsCache(t *testing.T, ctx context.Context, pool *store.Pool) *SettingsCache {
	t.Helper()
	settings := newSettingsCache(pool, nil, tuningFor(t))
	if !settings.reload(ctx) {
		t.Fatal("read delivery_settings into the cache")
	}
	return settings
}

func publishWorkflowEnvelope(t *testing.T, natsClient *envoybustest.Client, owner, repo, workflowPath string, runID int64) bool {
	t.Helper()
	payload, err := json.Marshal(map[string]string{
		"kind": "workflow", "action": "in_progress", "repo": owner + "/" + repo,
		"path": workflowPath, "run_id": strconv.FormatInt(runID, 10),
	})
	if err != nil {
		t.Fatalf("encode workflow payload: %v", err)
	}
	deliveryID := fmt.Sprintf("%s-%d", t.Name(), runID)
	envelope := contracts.Envelope{
		EventID:       deliveryID,
		Source:        "github",
		SourceEventID: deliveryID,
		DedupeKey:     "github." + deliveryID,
		Topic:         contracts.GithubWorkflowSubject(owner, repo, pathBaseForTest(workflowPath), "in_progress"),
		Payload:       string(payload),
		TraceID:       deliveryID,
		IssuedAt:      time.Now().UnixMilli(),
	}
	if !contracts.DedupeKeyNamesTheUpstreamEvent(envelope) {
		t.Fatalf("the test envelope's dedupe key does not name its event, so it is not published the way production publishes")
	}
	duplicate, err := natsClient.PublishReportingDuplicate(envelope)
	if err != nil {
		t.Fatalf("publish workflow envelope: %v", err)
	}
	return duplicate
}

func startIntake(t *testing.T, intake *Intake) {
	t.Helper()
	runCtx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		intake.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the intake's Run to return once its context ended", done)
	})
}

func fakeIntakeClock() *clocktest.Fake {
	return clocktest.New(time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC))
}

func stopDeliveringJoined(t testing.TB, ctx context.Context, intake *Intake) {
	t.Helper()
	testwait.Returns(t, "the intake's stop to return once its handlers have", func() { intake.StopDelivering(ctx) })
}

var intakeStreamFixtures sync.Map

func intakeTestClient(t *testing.T, options ...envoybustest.ConnectOption) *envoybustest.Client {
	t.Helper()
	url := testnats.URL(t)
	fixture, _ := intakeStreamFixtures.LoadOrStore(t, new(sync.Once))
	fixture.(*sync.Once).Do(func() {
		t.Cleanup(func() { intakeStreamFixtures.Delete(t) })
		envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	})
	return reconnectTestClient(t, url, options...)
}

func awaitBoundDurable(t *testing.T, natsClient *envoybustest.Client) {
	t.Helper()
	var state string
	waitFor(t, func() bool {
		info, err := natsClient.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		if err != nil {
			state = err.Error()
			return false
		}
		state = fmt.Sprintf("push_bound=%t max_ack_pending=%d", info.PushBound, info.Config.MaxAckPending)
		return info.PushBound && info.Config.MaxAckPending == tuningFor(t).maxAckPending
	}, func() string {
		return fmt.Sprintf("intake never bound its durable with max_ack_pending=%d: %s", tuningFor(t).maxAckPending, state)
	})
}

func awaitRuns(t *testing.T, ctx context.Context, pool *store.Pool, natsClient *envoybustest.Client, want int) {
	t.Helper()
	stored := 0
	waitFor(t, func() bool {
		stored = countRuns(t, ctx, pool)
		return stored >= want
	}, func() string {
		return fmt.Sprintf("delivery_runs rows = %d, want %d\n%s", stored, want, intakeStateReport(t, natsClient))
	})
}

func waitFor(t *testing.T, done func() bool, failure func() string) {
	t.Helper()
	testwait.Until(t, "the condition whose failure the last reading names", func() (failureText, bool) {
		return failure, done()
	})
}

type failureText func() string

func (f failureText) String() string { return f() }

func intakeStateReport(t *testing.T, natsClient *envoybustest.Client) string {
	t.Helper()
	report := ""
	if stream, err := natsClient.JS().StreamInfo(testnatsstream.NotificationsStream, &natsgo.StreamInfoRequest{SubjectsFilter: ">"}); err != nil {
		report += fmt.Sprintf("stream: %v\n", err)
	} else {
		report += fmt.Sprintf("stream: %d messages, by subject %v\n", stream.State.Msgs, stream.State.Subjects)
	}
	if info, err := natsClient.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable); err != nil {
		report += fmt.Sprintf("consumer: %v", err)
	} else {
		report += fmt.Sprintf("consumer: delivered=%d ack_floor=%d ack_pending=%d pending=%d redelivered=%d filter_subjects=%q",
			info.Delivered.Consumer, info.AckFloor.Consumer, info.NumAckPending, info.NumPending, info.NumRedelivered, info.Config.FilterSubjects)
	}
	report += "\n" + singleFilterProbe(t, natsClient)
	return report
}

func singleFilterProbe(t *testing.T, natsClient *envoybustest.Client) string {
	t.Helper()
	subject := contracts.GithubWorkflowSubject("acme", "widgets", "deploy.yml", "in_progress")
	probe, err := natsClient.JS().AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{
		FilterSubject: subject,
		AckPolicy:     natsgo.AckExplicitPolicy,
	})
	if err != nil {
		return fmt.Sprintf("single-filter probe on %q: %v", subject, err)
	}
	defer deleteProbeConsumer(t, natsClient, probe.Name)
	return fmt.Sprintf("single-filter probe on %q: pending=%d", subject, probe.NumPending)
}

func deleteProbeConsumer(t *testing.T, natsClient *envoybustest.Client, name string) {
	t.Helper()
	if err := natsClient.JS().DeleteConsumer(testnatsstream.NotificationsStream, name); err != nil {
		t.Logf("delete probe consumer %s: %v", name, err)
	}
}
