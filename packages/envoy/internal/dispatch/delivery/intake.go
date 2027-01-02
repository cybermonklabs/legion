// The GitHub intake applies the events that Envoy relays over NATS (githubIntakeSubjects), so that
// Dispatch follows GitHub between two passes of the reconcile. Its writes are the reconcile's own
// upserts, and a delivery that comes again repeats none of them (claimEffect).
//
// routeWithinHold returns each part of an event that failed, and settle hands the event back to
// NATS, keeps what the work needs in the database, or gives the part up (fateOf). A failure is only
// logged where other work makes the same thing again: issue.deployed and the production deploys
// (recordDeployed; the next pass of the reconcile), and the time of the last event (RecordEventAt;
// the next event). A push's hand-off to the architecture importer (ArchitectureImports) commits in
// the transaction that claims the push's delivery, so a push whose hand-off committed is not handed
// over again when it comes back or the reconcile replays it (eventApply.push).
//
// An access grant, as a push does, records the architecture sources it reaches with the claim of
// its delivery. Failed access writes are saved and retried outside the live intake's delivery slots.
package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/githubauthorityevents"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/distinct"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var ompSessionTrailer = regexp.MustCompile(`(?m)^Omp-Session:\s*(\S+)\s*$`)

// IntakeCaller is the caller kind of every call to GitHub the GitHub intake's handler
// (Intake.deliver) makes for a webhook event (githubrate.WithCaller), which the rate reading counts
// the process's own calls by.
const IntakeCaller = "webhook_intake"

type Intake struct {
	pool              *store.Pool
	github            *githubapp.Client
	events            *events.Broker
	windowRepos       []string
	windowCI          CIRecords
	cancels           []cancel.Entry
	pushes            ArchitectureImports
	settings          *SettingsCache
	attributor        *Attributor
	records           heldRecordWatch
	openHeads         openHeadMarks
	projections       *ProjectionTimer
	outcomes          *EventOutcomes
	sharedAuthority   bool
	authorityFrom     atomic.Uint64
	authoritySaved    chan struct{}
	authorityWake     <-chan struct{}
	authorityRetries  sync.WaitGroup
	authorityMu       sync.Mutex
	authorityApplying map[string]authorityAttempt
	heldDurable
}

func (in *Intake) readTime() time.Time {
	if in.clock == nil {
		return time.Now()
	}
	return in.clock.Now()
}

func newIntake(tuning *intakeTuning, natsClient *bus.Client, pool *store.Pool, leases DurableLeases, github *githubapp.Client, broker *events.Broker, settings *SettingsCache, attributor *Attributor) *Intake {
	in := &Intake{pool: pool, github: github, events: broker, settings: settings, attributor: attributor, authoritySaved: make(chan struct{}, 1)}
	in.heldDurable = newHeldDurable(tuning, natsClient, leases, deliveryConsumerConfig, func(msg *natsgo.Msg) (string, *contracts.Envelope, bool) {
		if !tuning.admitsRepository(msg.Subject) {
			return "", nil, false
		}
		return intakeKeyWithAuthority(msg, in.windowRepos, in.cancels, in.authorityFrom.Load())
	}, in.deliver)
	in.fencedHold = true
	in.records.watch = &recordWatch{nats: natsClient, pool: pool, tuning: tuning}
	in.heldDurable.fallback = deliveryFallbackConfig
	in.openHeads = openHeadMarks{pool: pool, log: tuning.log.With("name", bus.DispatchDeliveryDurable), intake: "dispatch delivery"}
	in.heldDurable.createdPast = in.recordCreatedPast
	in.heldDurable.missed = in.recordMissedGap
	return in
}

func newPullIntake(tuning *intakeTuning, client *bus.Client, deps IntakeDeps) *Intake {
	in := &Intake{pool: deps.Pool, events: deps.Broker, attributor: deps.Attributor,
		projections: deps.Projections, outcomes: deps.Outcomes}
	in.heldDurable = newHeldDurable(tuning, client, deps.Leases.events, pullConsumerConfig, func(msg *natsgo.Msg) (string, *contracts.Envelope, bool) {
		return intakeKey(msg, nil, nil)
	}, in.deliver)
	in.fencedHold = true
	in.startAtFirstRetained = true
	return in
}

func (in *Intake) recordCreatedPast(ctx context.Context, recorded uint64) error {
	if recorded == 0 {
		return in.recordTipCreateGap(ctx)
	}
	if len(in.windowRepos) == 0 {
		return nil
	}
	return recordWindowGap(ctx, in.pool, "", fmt.Sprintf("the delivery durable's saved start at stream sequence %d precedes the stream's retained messages", recorded))
}

func (in *Intake) recordTipCreateGap(ctx context.Context) error {
	if len(in.windowRepos) == 0 {
		return nil
	}
	_, err := in.pool.Exec(ctx, `
		insert into merge_window_event_gaps (repo, reason, recorded_at)
		select null, $1, clock_timestamp() where exists (select from merge_window_event_positions)`,
		"the delivery durable was created at the stream's next message with no start of its own")
	return err
}

const windowMissedGapWait = 10 * time.Second

func (in *Intake) recordMissedGap(missed, after, at uint64) {
	if len(in.windowRepos) == 0 {
		return
	}
	reason := fmt.Sprintf("the delivery durable lost %d messages its filters held between stream sequences %d and %d: a purge, an expiry or a loss", missed, after, at)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), windowMissedGapWait)
		defer cancel()
		err := recordWindowGap(ctx, in.pool, "", reason)
		in.windowLog().Error("dispatch delivery: the delivery durable lost messages before delivering them; each merge window repository owes a cold start",
			"missed", missed, "after", after, "at", at, "gap_recorded", err == nil, "error", err)
	}()
}

// ArchitectureImports is what the intake marks the architecture sources an event reaches through:
// the architecture importer. The delivery package declares it rather than importing the importer,
// so that it depends on no architecture package. Each mark commits with the claim of its event's
// delivery, so a delivery the intake receives again, after an acknowledgement NATS never got or on
// another worker, marks nothing, and a mark that committed is read by some process's claim even if
// this one stops.
//
// Pushed (architecture.Importer.Pushed) marks every enabled component source on repo at branch.
// repo is the push's payload's, `owner/name` in GitHub's case, and branch is the ref without
// `refs/heads/`. It runs on the push's key's goroutine (intakeKey) under the source hand-off's own
// deadline (pushSourceTimeout), and writes through nothing but tx, the transaction that claims the
// hand-off (effectPushHandOff). It answers start, which begins the reads of the marked sources; a
// nil start begins nothing. The intake runs start only once tx has committed, so no read starts for
// a hand-off that did not commit. The message holds one of the intake's in-flight slots
// (intakeMaxAckPending) until its handler returns, so start returns without waiting for the reads.
// A failure Pushed answers rolls tx back and is one of the push's (eventApply.push,
// errPushNotHandedOver).
//
// MarkGranted records a grant in the transaction that claims its delivery, without scheduling
// a read. An installation-wide grant passes nil repositories. A repository grant names only
// its added repositories.
type ArchitectureImports interface {
	Pushed(ctx context.Context, tx pgx.Tx, repo, branch string) (start func(), err error)
	MarkGranted(ctx context.Context, tx pgx.Tx, installationID int64, account string, repositories []string) error
}

var errPushNotHandedOver = errors.New("the push of a branch was not handed to the architecture importer")

// pushSourceTimeout is the deadline of a push's source hand-off, which starts under the intake's
// hold after the push's lost-close write, so the hand-off can commit when that write used up the
// message's deadline.
const pushSourceTimeout = 5 * time.Second

// Run delivers GitHub events from the durable consumer while this process holds the durable's
// hold, and stands by for the hold while another process holds it, until ctx is cancelled; then
// it stops delivering and releases the hold (heldDurable.stop) under intakeStopBudget from ctx's
// end before it returns. It binds the durable whether or not delivery settings are saved: a pull
// request's head row (recordPullRequestHead) and a push of a branch (eventApply.push) read no
// setting, and a deployment with none still compares its check results with pull request heads
// (NewestPullRequestHead). Only the delivery timeline's own work reads the
// settings (routeWithinHold). It binds nothing before the settings cache's first read has answered
// (SettingsCache.Read), whatever that read found: until then the cache holds nil, and a deployment
// with settings would route a merge, a workflow run and the event freshness by no settings and drop
// them. A Run whose ctx ends before that read returns at once, having bound and held nothing.
//
// The durable carries the filter subjects githubIntakeSubjects, which no setting changes, so no
// setting rebinds it. Each message is routed by the settings the cache holds when its handler
// runs, so a settings change -- saved settings, a different deploy repository or workflow path --
// takes effect as soon as the cache has read it, with no restart and no rebind. routeWithinHold
// does the rest of the filtering, from those settings.
//
// Several envoy-dispatch processes run at once during a rolling release, of this build and of the
// one before it, and exactly one of them delivers from the durable: the one holding its hold
// (heldDurable). The others stand by, trying for the hold every durableBindInterval for the life
// of the process, with no deadline, and take the durable over within seconds of the holder
// releasing its hold, or of the hold lapsing when the holder dies. A holder checks every
// intakeHoldRenew that the durable still delivers to it, and stops delivering the moment its hold
// is lost.
//
// The PR-checks workflow path is live-reachable only for a fork-originated pull request: Envoy's
// own webhook normalizer (contracts.GithubEnvelopes, untouched by this package) publishes a
// workflow_run whose pull_requests array is non-empty only on its named-only pr_workflow subject,
// which this intake neither names nor decodes. GitHub populates that array for a same-repo PR's
// run but reports it empty for a cross-fork one. For the common same-repo case those runs never
// arrive here at all; the five-minute reconcile is the only path that ever records them. Routed
// rather than ignored because it is the only live-update path for the fork case, which does reach
// it.
//
// While it holds the durable's hold it also runs the CI record watch (heldRecordWatch), which each
// take-over starts and which stops with the hold or with ctx, and the marking each take-over starts
// (openHeadMarks); Run returns once both have stopped, so the caller's stop closes neither the
// client nor the pool under them.
func (in *Intake) Run(ctx context.Context) {
	in.tuning.runBeforeSettingsWait()
	select {
	case <-in.settings.Read():
	case <-ctx.Done():
		return
	}
	in.bound = func() {
		if in.name != bus.DispatchAuthorityDurable {
			in.openHeads.start(ctx, in.hold)
			in.records.start(ctx, in.hold)
		}
		if !in.sharedAuthority {
			in.startAuthorityRetries(ctx)
		}
	}
	in.run(ctx)
	in.openHeads.running.Wait()
	in.records.running.Wait()
	in.authorityRetries.Wait()
}

// routeWithinHold routes envelope under ctx, which ends at the message's deadline. handling is the
// intake's hold without that deadline: a push's source hand-off starts its own deadline from it
// (eventApply.push), so a lost-close write that used up the message's deadline does not stop it.
func (in *Intake) routeWithinHold(ctx, handling context.Context, settings *DeliverySettings, envelope *contracts.Envelope) (handled bool, failures []partFailure) {
	receivedAt := envelopeReceivedAt(envelope)
	ctx = withReceivedAt(withDeliveryID(ctx, envelope.SourceEventID), receivedAt)
	failed := func(part eventPart, errs ...error) {
		for _, err := range errs {
			if err != nil {
				failures = append(failures, partFailure{part, err})
			}
		}
	}
	raw := envelope.Payload
	if raw == "" {
		if in.name == bus.DispatchAuthorityDurable {
			failed(partEnvelope, fmt.Errorf("%w: empty GitHub authority payload", errMalformedPayload))
			return false, failures
		}
		failed(partMergeWindow, in.applyWindow(ctx, envelope, nil, nil))
		return false, failures
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		failed(partEnvelope, fmt.Errorf("%w: %w", errMalformedPayload, err))
		return false, failures
	}
	var kind string
	if field, ok := fields["kind"]; ok {
		if err := json.Unmarshal(field, &kind); err != nil {
			failed(partEnvelope, fmt.Errorf("%w: kind: %w", errMalformedPayload, err))
			return false, failures
		}
	}
	if in.name == bus.DispatchPullRequestDurable && kind != "pr" {
		failed(partEnvelope, fmt.Errorf("%w: pull request subject carries kind %q", errMalformedPayload, kind))
		return false, failures
	}
	if in.name == bus.DispatchAuthorityDurable && !githubauthorityevents.IsKind(kind) {
		failed(partEnvelope, fmt.Errorf("%w: GitHub authority subject carries kind %q", errMalformedPayload, kind))
		return false, failures
	}
	ctx = withWebhookEvent(ctx, kind)
	payload := flatPayload(fields)
	wrote := false
	if work, kept := keptKinds[kind]; kept {
		handled = settings != nil && work.settings != settingsUnused
		apply := in.eventApply()
		apply.handOff = withWebhookEvent(withReceivedAt(withDeliveryID(handling, envelope.SourceEventID), receivedAt), kind)
		var errs []error
		wrote, errs = work.apply(apply, ctx, settings, payload)
		failed(work.part, errs...)
	} else {
		switch kind {
		case "review", "merge_group":
		case githubauthorityevents.KindRepository, githubauthorityevents.KindInstallation,
			githubauthorityevents.KindInstallationRepositories, githubauthorityevents.KindAuthorization:
			failed(partAuthority, in.applyGitHubAuthority(ctx, envelope, payload["repo"]))
			return false, failures
		default:
			failed(partMergeWindow, in.applyWindow(ctx, envelope, payload, fields))
			return false, failures
		}
	}
	if wrote {
		in.recordDeployed(ctx, *settings)
	}
	if fencedOut(ctx) {
		return handled, failures
	}
	failed(partMergeWindow, in.applyWindow(ctx, envelope, payload, fields))
	switch {
	case fencedOut(ctx):
	case kind == "merge_group" && len(in.cancels) != 0:
		failed(partMergeGroup, in.recordMergeGroupCancel(ctx, envelope, payload)...)
	case kind == "workflow" && len(in.cancels) != 0:
		failed(partMergeGroup, in.recordMergeGroupCancelRun(ctx, payload)...)
	}
	return handled, failures
}

func workflowPathIs(path, setting string) bool {
	return path == setting || (!strings.Contains(setting, "/") && path == ".github/workflows/"+setting)
}

func sameWorkflow(a, b string) bool {
	return workflowPathIs(a, b) || workflowPathIs(b, a)
}

var (
	errDeployNotInstalled = errors.New("the App is not installed on the deploy repository")
	errRunJobsNotAllEnded = errors.New("GitHub's list of the run's jobs is not whole, or names a job that has not ended")
)

func deployRepositoryError(err error, repoFull string, settings DeliverySettings) error {
	if errors.Is(err, githubapp.ErrNoInstallation) && strings.EqualFold(repoFull, settings.DeployRepo) {
		return fmt.Errorf("%w: %w", errDeployNotInstalled, err)
	}
	return err
}

var errMalformedPayload = errors.New("malformed envelope payload")

func flatPayload(fields map[string]json.RawMessage) map[string]string {
	payload := make(map[string]string, len(fields))
	for name, field := range fields {
		var value string
		if json.Unmarshal(field, &value) == nil {
			payload[name] = value
		}
	}
	return payload
}

var githubIntakeSubjects = append(contracts.GithubFiltersWithoutNamedOnly(contracts.GithubFilter("*.*")),
	contracts.GithubFilter("*.*.stream.*.merge_conflict"),
	contracts.GithubFilter("*.*."+contracts.GithubReadinessKind))

const intakeMessageTimeout = time.Minute

const intakeMaxAckPending = 4

func (t *intakeTuning) ackWait() time.Duration {
	return time.Duration(t.maxAckPending)*t.messageTimeout + t.ackLanding
}

const intakeAckLanding = time.Minute

func deliveryConsumerConfig(tuning *intakeTuning) natsgo.ConsumerConfig {
	return natsgo.ConsumerConfig{
		Durable:        bus.DispatchDeliveryDurable,
		DeliverSubject: natsgo.NewInbox(),
		FilterSubjects: githubIntakeSubjects,
		DeliverPolicy:  natsgo.DeliverNewPolicy,
		AckPolicy:      natsgo.AckExplicitPolicy,
		AckWait:        tuning.ackWait(),
		MaxAckPending:  tuning.maxAckPending,
		Metadata:       consumerGenerationMetadata(),
	}
}

func pullConsumerConfig(tuning *intakeTuning) natsgo.ConsumerConfig {
	config := deliveryConsumerConfig(tuning)
	config.Durable = bus.DispatchPullRequestDurable
	config.FilterSubjects = nil
	config.FilterSubject = contracts.GithubFilter("*.*.pr.*")
	return config
}

const deliveryFallbackGeneration = 2

func deliveryFallbackConfig(config natsgo.ConsumerConfig) natsgo.ConsumerConfig {
	config.FilterSubject = contracts.GithubFilter(">")
	config.FilterSubjects = nil
	config.Metadata = map[string]string{consumerGenerationKey: strconv.Itoa(deliveryFallbackGeneration)}
	return config
}

const consumerConfigGeneration = 5

const consumerGenerationKey = "dispatch.consumer-generation"

func consumerGenerationMetadata() map[string]string {
	return map[string]string{consumerGenerationKey: strconv.Itoa(consumerConfigGeneration)}
}

func (in *Intake) deliver(d *intakeDelivery, message intakeMessage) {
	msg, handling := message.msg, d.handling
	handling = githubrate.WithCaller(in.withDeliveryMetadata(handling, msg), IntakeCaller)
	end := deliverAcknowledge
	defer func() {
		if handling.Err() != nil {
			in.tuning.log.Warn("dispatch delivery: the intake stopped before the event's handling finished; handing it back", "subject", msg.Subject)
			d.handBack(msg)
			return
		}
		switch end {
		case deliverHandBack:
			d.handBackOwn(msg, in.tuning.headWriteRedeliverAfter)
		case deliverGiveUp:
			d.acknowledge(msg, eventline.AckGiveUp)
		default:
			d.acknowledge(msg, eventline.AckAck)
		}
	}()
	ctx, cancel := in.clock.WithTimeout(handling, in.tuning.messageTimeout)
	defer cancel()

	envelope := message.envelope
	var handled bool
	var failures []partFailure
	if envelope == nil {
		decoded, err := decodeEnvelope(msg.Data)
		if err != nil {
			failures = []partFailure{{partEnvelope, fmt.Errorf("%w: %w", errMalformedPayload, err)}}
		}
		envelope = &decoded
	}
	if failures == nil && envelope.SourceEventID != "" && in.name == bus.DispatchAuthorityDurable {
		if started, alreadySaved := in.beginAuthorityAttempt(envelope.SourceEventID, false); !started {
			if !alreadySaved {
				end = deliverHandBack
			}
			return
		}
		defer in.endAuthorityAttempt(envelope.SourceEventID)
	}
	if failures == nil {
		var settings *DeliverySettings
		if in.settings != nil {
			settings = in.settings.Load()
		}
		handled, failures = in.routeWithinHold(ctx, handling, settings, envelope)
	}
	if fencedOut(handling) {
		return
	}
	if len(failures) != 0 {
		var arrived bool
		if end, arrived = in.settle(handling, msg, envelope, failures); !arrived {
			return
		}
	}
	if !handled || handling.Err() != nil {
		return
	}
	if err := RecordEventAt(ctx, in.pool); err != nil {
		in.tuning.log.Error("dispatch delivery: record event freshness", "error", err)
	}
}

// withDeliveryMetadata carries what a delivery's metadata gives the handlers: the message's stream
// sequence (withStreamSeq) and the webhook timing. A delivery whose metadata does not read carries
// neither.
func (in *Intake) withDeliveryMetadata(ctx context.Context, msg *natsgo.Msg) context.Context {
	meta, err := msg.Metadata()
	if err != nil {
		return ctx
	}
	return withWebhook(withStreamSeq(ctx, meta.Sequence.Stream), timedWebhook{timer: in.projections, stored: meta.Timestamp})
}

type deliverEnd int

const (
	deliverAcknowledge deliverEnd = iota
	deliverHandBack
	deliverGiveUp
)

const headWriteRedeliverAfter = 10 * time.Second

const headWriteMaxDeliveries uint64 = 30

func headWriteDeliveriesSpent(logger *slog.Logger, msg *natsgo.Msg, allowed uint64) (delivered uint64, spent bool) {
	meta, err := msg.Metadata()
	if err != nil {
		logger.Error("dispatch delivery: read how often the envelope whose write was not stored has been delivered",
			"subject", msg.Subject, "error", err)
		return 0, false
	}
	return meta.NumDelivered, meta.NumDelivered >= allowed
}

type pullRequestWriter struct {
	pool       *store.Pool
	github     *githubapp.Client
	events     *events.Broker
	attributor *Attributor
	clock      pageClock
	deadlines  deadlineClock
	log        *slog.Logger
}

// deadlineClock is the clock a writer's contexts end by, which bounds its commit read
// (pullRequestWriter.boundCommitRead).
type deadlineClock interface {
	Now() time.Time
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

func (in *Intake) pullRequestWriter() pullRequestWriter {
	return pullRequestWriter{
		pool: in.pool, github: in.github, events: in.events, attributor: in.attributor,
		clock: in.clock, deadlines: in.clock, log: in.tuning.log,
	}
}

// storeMergedDelivery reads current labels before deciding whether to store the merged pull
// request or delete an older row. Labels can change after a merge.
func (w pullRequestWriter) storeMergedDelivery(ctx context.Context, settings DeliverySettings, payload map[string]string, number int, messages []string) (bool, error) {
	repoFull, author := payload["repo"], payload["author"]

	if containsString(settings.ExcludedRepos, repoFull) {
		return false, nil
	}
	if !containsString(settings.PopulationAuthors, author) {
		return false, nil
	}

	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return false, fmt.Errorf("%w: %w", errMalformedPayload, err)
	}

	var readFrom time.Time
	if err := w.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&readFrom); err != nil {
		return false, fmt.Errorf("read the time before the read of merged PR %s#%d: %w", repoFull, number, err)
	}
	fetched, fetchErr := FetchPullRequest(ctx, w.clock, w.github, owner, repo, number)
	if fetchErr != nil {
		return false, fmt.Errorf("complete merged PR %s#%d: %w", repoFull, number, fetchErr)
	}
	if fetched.MergedAt == nil {
		return false, fmt.Errorf("merged-PR envelope for %s#%d, but GitHub reports it unmerged", repoFull, number)
	}

	raw := RawPullRequest{Repo: repoFull, Number: number, Title: fetched.Title, Author: fetched.Author, Labels: fetched.Labels, MergedAt: *fetched.MergedAt}
	isPopulation, err := IsPopulationPR(raw, settings)
	if err != nil {
		return false, fmt.Errorf("classify %s#%d: %w", repoFull, number, err)
	}
	if !isPopulation {
		return false, deleteMergedDelivery(ctx, w.pool, settings, repoFull, number, readFrom)
	}

	return w.attributor.completePullRequest(ctx, w.clock, w.pool, w.github, owner, repo, repoFull, number, fetched, messages, envelopeEventTime(payload["updated_at"], receivedAt(ctx)))
}

func envelopeHeadMove(payload map[string]string) (before string, reopened bool) {
	switch payload["action"] {
	case "synchronize":
		if given := payload["before"]; commitid.Valid(given) && !commitid.Zero(given) {
			return given, false
		}
	case "reopened":
		return "", true
	}
	return "", false
}

func (a *Attributor) completePullRequest(ctx context.Context, waits pageClock, pool *store.Pool, github *githubapp.Client, owner, repo, repoFull string, number int, fetched FetchedPullRequest, read []string, mergeEventAt *time.Time) (bool, error) {
	messages := read
	if messages == nil {
		paged, err := fetchCommitMessages(ctx, waits, github, owner, repo, number)
		if err != nil {
			if limited, ok := githubapp.AsRateLimit(err); ok {
				return false, limited
			}
			return false, fmt.Errorf("complete %s#%d: %w", repoFull, number, err)
		}
		messages = paged
	}
	inputs := attributionInputsFrom(attributionFacts{
		Repo: repoFull, URL: fetched.URL, Title: fetched.Title, Body: fetched.Body,
		HeadRef: fetched.HeadRef, CommitMessages: messages,
	})
	inputs.HeadRepo = &fetched.HeadRepo
	return a.storeCompletedPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: repoFull, Number: number, Title: fetched.Title, URL: fetched.URL, Author: fetched.Author,
		CreatedAt: &fetched.CreatedAt, MergedAt: fetched.MergedAt, FirstCommitAt: fetched.FirstCommitAt,
		MergeCommitSHA: fetched.MergeCommitSHA, Additions: fetched.Additions, Deletions: fetched.Deletions,
		Rework: IsRework(fetched.Title), Sessions: sessionTrailers(messages),
		Attribution: &inputs, Partial: false,
	}, mergeEventAt)
}

func storeWorkflowDelivery(ctx context.Context, clock pageClock, pool *store.Pool, github *githubapp.Client, settings DeliverySettings, kind DeliveryRunKind, payload map[string]string) (bool, error) {
	if payload["kind"] != "workflow" {
		return false, nil
	}
	repoFull := settings.DeployRepo
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return false, err
	}
	runID, err := strconv.ParseInt(payload["run_id"], 10, 64)
	if err != nil {
		return false, fmt.Errorf("%w: the run_id of a workflow run of %s: %w", errMalformedPayload, repoFull, err)
	}
	eventAttempt, _ := strconv.Atoi(payload["run_attempt"])
	handled, err := workflowDeliveryReceipt(ctx, pool, repoFull, runID, kind, eventAttempt)
	if err != nil {
		return false, fmt.Errorf("read whether the delivery of run %d was handled before: %w", runID, err)
	}
	if handled {
		return true, nil
	}

	fetched, err := FetchWorkflowRun(ctx, clock, github, owner, repo, runID)
	if err != nil {
		return false, fmt.Errorf("verify run %d against GitHub: %w", runID, err)
	}
	if kind == DeliveryRunKindDeploy && payload["action"] == "completed" {
		readAttempt := 0
		if fetched.RunAttempt != nil {
			readAttempt = *fetched.RunAttempt
		}
		if readAttempt < eventAttempt || (fetched.CompletedAt == nil && (eventAttempt == 0 || readAttempt == eventAttempt)) {
			return false, fmt.Errorf("deploy run %d attempt %d has not reported its completion", runID, eventAttempt)
		}
	}

	if err := UpsertRun(ctx, pool, StoredRun(repoFull, kind, fetched)); err != nil {
		return false, fmt.Errorf("upsert run %d: %w", runID, err)
	}

	if fetched.CompletedAt == nil {
		return true, nil
	}
	if superseded, err := runSuperseded(ctx, pool, repoFull, runID, fetched.RunAttempt); err != nil || superseded {
		return true, err
	}
	fetchedJobs, whole, err := ListWorkflowRunJobs(ctx, clock, github, owner, repo, runID)
	if err != nil {
		return true, fmt.Errorf("fetch jobs of run %d: %w", runID, err)
	}
	listing := listedAfterEnd(fetched.RunAttempt, whole).withJobAttempts(fetchedJobs)
	jobs := RunJobs(repoFull, runID, fetchedJobs, settings.Production())
	if err := UpsertRunJobs(ctx, pool, repoFull, runID, fetched.RunAttempt, jobs, listing); err != nil {
		return true, err
	}
	if kind == DeliveryRunKindDeploy && (!whole || slices.ContainsFunc(jobs, jobUnfinished)) {
		return true, fmt.Errorf("%w: run %d of %s", errRunJobsNotAllEnded, runID, repoFull)
	}
	return true, nil
}

// workflowDeliveryReceipt reports whether a repeat of this workflow delivery can skip GitHub: the
// delivery holds its run receipt (effectRun), the stored run has the delivery's route, and its jobs
// are verified final for the attempt the delivery names. Main's repeat of such a delivery reads the
// run and its jobs and writes no run: the run receipt stands. The jobs it would write are the ones
// the store holds, final for that attempt.
func workflowDeliveryReceipt(ctx context.Context, pool *store.Pool, repo string, runID int64, kind DeliveryRunKind, eventAttempt int) (bool, error) {
	ran, err := effectClaimed(ctx, pool, effectRun)
	if err != nil || !ran {
		return false, err
	}
	stored, err := storedRunJobs(ctx, pool, repo, runID)
	if err != nil {
		return false, fmt.Errorf("read what the store holds of run %d: %w", runID, err)
	}
	return stored.kind == kind && stored.final && eventAttempt > 0 && stored.attempt == eventAttempt, nil
}

const maxCommitPages = 5

const commitPageLimit = 16 << 20

func fetchCommitMessages(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, number int) ([]string, error) {
	token := func() (string, error) { return client.RepositoryToken(ctx, owner, repo) }
	list, err := fetchCommitList(ctx, waits, client, token, owner, repo, number)
	return list.Messages, err
}

func fetchCommitList(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo string, number int) (githubapp.CommitList, error) {
	return client.PullRequestCommits(ctx, owner, repo, number, maxCommitPages, commitPageLimit, token, pageRetry(waits))
}

// commitHead is the head a commit read is filed under: its commit, its base branch, whether the
// pull request is merged, and where the base came from. A commit list names no base, so a head
// whose base came from neither GitHub's answer of the same read (baseRead) nor the event that
// carries it (baseEvent) files no keys at all.
type commitHead struct {
	sha, base string
	merged    bool
	baseRead  bool
	baseEvent bool
}

var errCommitsOfNoHead = errors.New("the commit list names no head to file it under")

// proves reports whether list, GitHub's list of a pull request's commits (PullRequestCommits), is
// the list of the commits at: a merged pull request's list is its final head's, since GitHub moves
// no merged head, and any other list is at's only when all its commits came from the first page
// and its last commit is at's commit. Nonempty later pages may join commits GitHub answered at
// different heads; empty continuation probes cannot. A list that names no last commit, one of
// no commits included, names no head: GitHub answers the commits of the head the pull request
// stands at when it reads them, which a head or base move can change under the read. Where the
// list proves nothing, the head's own commits are read through GitHub's comparison of the base
// and the head (readAt), which names both.
//
// The list names no base either. The reconcile's refresh and the results read-through take the
// base from GitHub's answer of the same read (baseRead, payloadCommitHead), so their pair is one
// read's and their keys are filed under it. An intake takes the base from its envelope
// (baseEvent): GitHub may have retargeted the pull request between the event and this read, so
// the list can be of another base. It decides that event's own issue, as every read before the
// stored keys did, and the write files no keys from it (readCommitKeys), so no later event is
// attributed from a pair no read named.
func (at commitHead) proves(list githubapp.CommitList) bool {
	return at.merged || at.sha != "" && (at.baseRead || at.baseEvent) &&
		list.FirstPageOnly && list.Last == at.sha
}

// CommitMessageReads is a memo of the commit-message reads attributions make (attributeHead):
// what each read of a pull request's commit list answered, its commits or its error, by the
// repository, lowercased, and the pull request's number. Two commits of one results read
// whose pull requests GitHub names as the same pull request attribute it twice, and the second
// attribution takes the first's answer, whether it read the list or failed, rather than paging
// the pull request's commits again: one read fetches each key from GitHub once. A results read
// attributes side by side in its speculative reads (checkkit's
// ComparisonReader.prefetchCommitPulls), so a caller of a key whose read is under way waits for
// that read's answer, and its merge-time refresh reads through the same memo (checkkit's
// Server.refreshMerge; Attributor.RefreshPullRequestHead, Attributor.ReadPullRequestHead). The reader
// makes one and drops it with its request, so no answer reaches another request (ReadCommitPulls).
// Nil holds nothing and reads every time, which every other caller of the attribution passes: the
// record-time read-through, the reconcile and the intakes. An intake reads no commit list for a
// head and base whose commits' keys a write stored (storedCommitKeys).
//
// Each attribution files the messages only under the head the list proves (commitHead.proves);
// where the list proves another head or none, readAt reads the head's own commits through GitHub's
// comparison of its base and its commit (CompareCommits), which the memo holds under that pair, so
// two pull requests of one read whose commits are of one head and base compare once.
//
// Its flights are no singleflight group, which forgets a call when it ends: a caller that comes after
// a read ended takes that read's answer, or its error.
type CommitMessageReads struct {
	reads    commitMessageMemo[pullRequestKey]
	compares commitMessageMemo[comparedCommits]
}

type comparedCommits struct {
	repo       string
	base, head string
}

type commitMessageMemo[K comparable] struct {
	mu    sync.Mutex
	reads map[K]*commitMessageRead
}

type commitMessageRead struct {
	done chan struct{}
	list githubapp.CommitList
	err  error
}

func (m *commitMessageMemo[K]) read(ctx context.Context, key K, fetch func() (githubapp.CommitList, error)) (githubapp.CommitList, error) {
	m.mu.Lock()
	held, found := m.reads[key]
	if !found {
		if m.reads == nil {
			m.reads = map[K]*commitMessageRead{}
		}
		held = &commitMessageRead{done: make(chan struct{})}
		m.reads[key] = held
	}
	m.mu.Unlock()
	if found {
		select {
		case <-held.done:
		case <-ctx.Done():
			return githubapp.CommitList{}, ctx.Err()
		}
	} else {
		held.list, held.err = fetch()
		close(held.done)
	}
	list := held.list
	list.Messages = slices.Clip(list.Messages)
	return list, held.err
}

func (m *CommitMessageReads) read(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo string, number int) (githubapp.CommitList, error) {
	fetch := func() (githubapp.CommitList, error) {
		return fetchCommitList(ctx, waits, client, token, owner, repo, number)
	}
	if m == nil {
		return fetch()
	}
	return m.reads.read(ctx, pullRequestKey{repo: strings.ToLower(owner + "/" + repo), number: number}, fetch)
}

func (m *CommitMessageReads) readAt(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo string, number int, at commitHead) ([]string, error) {
	list, err := m.read(ctx, waits, client, token, owner, repo, number)
	if err != nil {
		return nil, err
	}
	if at.proves(list) {
		return list.Messages, nil
	}
	if at.sha == "" || at.base == "" {
		return nil, errCommitsOfNoHead
	}
	compared, err := m.compare(ctx, waits, client, token, owner, repo, at.base, at.sha)
	if err != nil {
		return nil, err
	}
	return append([]string{}, compared.Messages...), nil
}

func (m *CommitMessageReads) compare(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo, base, head string) (githubapp.CommitList, error) {
	fetch := func() (githubapp.CommitList, error) {
		return client.CompareCommits(ctx, owner, repo, base, head, maxCommitPages, commitPageLimit, token, pageRetry(waits))
	}
	if m == nil {
		return fetch()
	}
	return m.compares.read(ctx, comparedCommits{repo: strings.ToLower(owner + "/" + repo), base: base, head: head}, fetch)
}

func sessionTrailers(messages []string) []string {
	sessions := distinct.New()
	for _, message := range messages {
		for _, match := range ompSessionTrailer.FindAllStringSubmatch(message, -1) {
			sessions.Add(match[1])
		}
	}
	return sessions.List()
}

func mapRunConclusion(raw string) *DeliveryRunConclusion {
	c := DeliveryRunConclusion(raw)
	if !slices.Contains(DeliveryRunConclusions, c) {
		return nil
	}
	return &c
}

func mapJobConclusion(raw *string) *DeliveryJobConclusion {
	if raw == nil {
		return nil
	}
	c := DeliveryJobConclusion(*raw)
	if !slices.Contains(DeliveryJobConclusions, c) {
		return nil
	}
	return &c
}

func containsString(values []string, s string) bool {
	for _, v := range values {
		if v == s {
			return true
		}
	}
	return false
}
