//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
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
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/distinct"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var ompSessionTrailer = regexp.MustCompile(`(?m)^Omp-Session:\s*(\S+)\s*$`)

var issueKeyCandidate = regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*\b`)

const IntakeCaller = "webhook_intake"

type Intake struct {
	pool              *store.Pool
	github            *githubapp.Client
	events            *events.Broker
	windowRepos       []string
	windowCI          CIRecords
	cancels           []cancel.Entry
	pushes            PushImports
	settings          *SettingsCache
	attributor        *Attributor
	headCommits       headCommitMessages
	ciResults         *CIResults
	records           heldRecordWatch
	mergedHeadRecords CIRecords
	heldDurable
}

func newIntake(tuning *intakeTuning, natsClient *bus.Client, pool *store.Pool, leases DurableLeases, github *githubapp.Client, broker *events.Broker, settings *SettingsCache, attributor *Attributor) *Intake {
	in := &Intake{pool: pool, github: github, events: broker, settings: settings, attributor: attributor, ciResults: NewCIResults(pool, github)}
	in.ciResults.clock = tuning.clock
	in.heldDurable = newHeldDurable(tuning, natsClient, leases, deliveryConsumerConfig, func(msg *natsgo.Msg) (string, *contracts.Envelope, bool) {
		return intakeKey(msg, in.windowRepos, in.cancels)
	}, in.deliver)
	in.records.watch = &recordWatch{nats: natsClient, pool: pool, tuning: tuning}
	in.mergedHeadRecords = newMergedHeadRecords(natsClient)
	in.heldDurable.beforeTakeOver = func(ctx context.Context) error { return markOpenHeadsOwed(ctx, pool) }
	in.heldDurable.fallback = deliveryFallbackConfig
	in.heldDurable.bound = func() { in.records.start(in.hold) }
	return in
}

type PushImports interface {
	Pushed(ctx context.Context, repo, branch string) error
}

var errPushNotHandedOver = errors.New("the push of a branch was not handed to the architecture importer")

func (in *Intake) Run(ctx context.Context) {
	if hook := in.tuning.awaitingSettings.Load(); hook != nil {
		(*hook)()
	}
	select {
	case <-in.settings.Read():
	case <-ctx.Done():
		return
	}
	in.records.ctx = ctx
	in.run(ctx)
	in.records.running.Wait()
}

func (in *Intake) route(ctx context.Context, settings *DeliverySettings, envelope *contracts.Envelope) (handled bool, err error) {
	ctx = withDeliveryID(ctx, envelope.SourceEventID)
	raw := envelope.Payload
	if raw == "" {
		return false, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		return false, fmt.Errorf("%w: %w", errMalformedPayload, err)
	}
	var kind string
	if field, ok := fields["kind"]; ok {
		if err := json.Unmarshal(field, &kind); err != nil {
			return false, fmt.Errorf("%w: kind: %w", errMalformedPayload, err)
		}
	}
	payload := flatPayload(fields)
	var handle func(context.Context, *DeliverySettings, map[string]string) (bool, error)
	switch kind {
	case "pr":
		handle = in.handlePullRequestEnvelope
	case "workflow":
		handle = in.routeWorkflowEnvelope
	case "push":
		err = in.handlePushEnvelope(ctx, payload)
	case "checks":
		err = in.handleChecksEnvelope(ctx, payload)
	case "review", "merge_group":
	case contracts.GitHubAuthorityKindRepository, contracts.GitHubAuthorityKindInstallation,
		contracts.GitHubAuthorityKindInstallationRepositories, contracts.GitHubAuthorityKindAuthorization:
		return false, in.applyGitHubAuthority(ctx, envelope, payload["repo"])
	default:
		return false, nil
	}
	if handle != nil {
		var wrote bool
		wrote, err = handle(ctx, settings, payload)
		if wrote {
			in.recordDeployed(ctx, *settings)
		}
		handled = settings != nil
	}
	if len(in.windowRepos) != 0 {
		formerBase, baseErr := windowFormerBase(ctx, in.pool, in.windowRepos, payload)
		if _, windowErr := recordWindowFields(ctx, in.pool, in.windowRepos, in.attributor.approvalCheck, payload, fields); windowErr != nil {
			if errors.Is(windowErr, errWindowBasePushNotRecorded) {
				err = errors.Join(err, windowErr)
			} else {
				in.tuning.log.Error("dispatch delivery: record the merge window's facts; the window's reconcile repairs them",
					"kind", kind, "error", windowErr)
			}
		}
		if journalErr := errors.Join(baseErr, RecordWindowEvents(ctx, in.pool, in.github, in.windowCI, in.windowRepos, payload, fields, formerBase)); journalErr != nil {
			in.tuning.log.Error("dispatch delivery: journal the merge window's GitHub events", "kind", kind, "error", journalErr)
		}
	}
	switch {
	case kind == "merge_group" && len(in.cancels) != 0:
		err = in.recordMergeGroupCancel(ctx, envelope, payload)
	case kind == "workflow" && len(in.cancels) != 0:
		in.recordMergeGroupCancelRun(ctx, payload)
	}
	return handled, err
}

func (in *Intake) handlePushEnvelope(ctx context.Context, payload map[string]string) error {
	branch, isBranch := strings.CutPrefix(payload["ref"], "refs/heads/")
	if !isBranch {
		return nil
	}
	left, err := in.attributor.LeaveClosedHeadsUnread(ctx, in.pool, payload["repo"], branch, payload["after"], payload["head_subject"])
	switch {
	case err != nil:
		in.tuning.log.Warn("dispatch delivery: a push's lost-close check wrote nothing", "repo", payload["repo"], "branch", branch, "error", err)
	case left > 0:
		in.tuning.log.Info("dispatch delivery: a push left open pull request heads unread: their close or merge may not have reached Dispatch",
			"repo", payload["repo"], "branch", branch, "heads", left)
	}
	if in.pushes == nil {
		return nil
	}
	if err := in.pushes.Pushed(ctx, payload["repo"], branch); err != nil {
		return fmt.Errorf("%w: %w", errPushNotHandedOver, err)
	}
	return nil
}

func (in *Intake) recordDeployed(ctx context.Context, settings DeliverySettings) {
	written, err := RecordDeployedEvents(ctx, in.pool, settings, in.events)
	if err != nil {
		in.tuning.log.Error("dispatch delivery: record issue.deployed after an envelope", "error", err)
	}
	if written > 0 {
		in.tuning.log.Info("dispatch delivery: recorded issue.deployed", "events", written, "by", "intake")
	}
	if _, err := RecordProductionDeploys(ctx, in.pool, in.events, settings); err != nil {
		in.tuning.log.Error("dispatch delivery: record production deploys after an envelope", "error", err)
	}
}

func (in *Intake) routeWorkflowEnvelope(ctx context.Context, settings *DeliverySettings, payload map[string]string) (bool, error) {
	if taken, err := in.readCIResultsRun(ctx, payload); taken {
		return false, err
	}
	if settings == nil || payload["repo"] != settings.DeployRepo {
		return false, nil
	}
	switch payload["path"] {
	case settings.DeployWorkflowPath:
		return in.handleWorkflowEnvelope(ctx, *settings, DeliveryRunKindDeploy, payload)
	case settings.PRChecksWorkflowPath:
		_, err := in.handleWorkflowEnvelope(ctx, *settings, DeliveryRunKindPRChecks, payload)
		return false, err
	default:
		return false, nil
	}
}

func (in *Intake) readCIResultsRun(ctx context.Context, payload map[string]string) (bool, error) {
	if payload["action"] != "completed" || !contracts.IsCIResultsPath(payload["path"]) {
		return false, nil
	}
	repository := payload["repo"]
	projects, err := specresults.DefaultRepositoryProjects(ctx, in.pool, repository)
	if err != nil {
		return true, fmt.Errorf("CI-results run %s of %s: %w", payload["run_id"], repository, err)
	}
	if len(projects) == 0 {
		return false, nil
	}
	runID, err := strconv.ParseInt(payload["run_id"], 10, 64)
	if err != nil {
		return true, fmt.Errorf("CI-results workflow envelope of %s: malformed run_id %q: %w", repository, payload["run_id"], err)
	}
	attempt, err := strconv.ParseInt(payload["run_attempt"], 10, 32)
	if err != nil {
		return true, fmt.Errorf("CI-results workflow envelope of %s run %d: malformed run_attempt %q: %w", repository, runID, payload["run_attempt"], err)
	}
	read, err := in.ciResults.Read(ctx, projects[0], specresults.RunKey{Repository: repository, RunID: runID, Attempt: attempt})
	switch {
	case err != nil:
		return true, err
	case read.Outcome == CIRunPending:
		return true, fmt.Errorf("CI-results run %d attempt %d of %s is not completed at GitHub, so its read is pending; the CI reconcile pass reads it once it is", runID, attempt, repository)
	case read.Outcome == specresults.ReadRecorded, read.Outcome == specresults.ReadRefused:
		in.tuning.log.Info("dispatch delivery: read a CI-results run", "repo", repository, "run_id", runID, "attempt", attempt,
			"project", projects[0], "outcome", read.Outcome, "results", read.Results, "code", read.Code)
	}
	return true, nil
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

var githubIntakeSubjects = contracts.GithubFiltersWithoutNamedOnly(contracts.GithubTopicPrefix + "*.*")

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

const deliveryFallbackGeneration = 2

func deliveryFallbackConfig(config natsgo.ConsumerConfig) natsgo.ConsumerConfig {
	config.FilterSubject = contracts.GithubTopicPrefix + ">"
	config.FilterSubjects = nil
	config.Metadata = map[string]string{consumerGenerationKey: strconv.Itoa(deliveryFallbackGeneration)}
	return config
}

const consumerConfigGeneration = 3

const consumerGenerationKey = "dispatch.consumer-generation"

func consumerGenerationMetadata() map[string]string {
	return map[string]string{consumerGenerationKey: strconv.Itoa(consumerConfigGeneration)}
}

func (in *Intake) deliver(d *intakeDelivery, message intakeMessage) {
	msg, handling := message.msg, d.handling
	notStored := false
	defer func() {
		if handling.Err() != nil {
			in.tuning.log.Warn("dispatch delivery: the intake stopped before the event's handling finished; handing it back", "subject", msg.Subject)
			d.handBack(msg)
			return
		}
		if notStored {
			d.handBackOwn(msg, in.tuning.headWriteRedeliverAfter)
			return
		}
		d.acknowledge(msg)
	}()
	ctx, cancel := in.clock.WithTimeout(githubrate.WithCaller(handling, IntakeCaller), in.tuning.messageTimeout)
	defer cancel()

	envelope := message.envelope
	if envelope == nil {
		decoded, err := decodeEnvelope(msg.Data)
		if err != nil {
			in.tuning.log.Error("dispatch delivery: decode envelope", "subject", msg.Subject, "error", err)
			return
		}
		envelope = &decoded
	}
	handled, err := in.route(ctx, in.settings.Load(), envelope)
	switch {
	case errors.Is(err, errMalformedPayload):
		in.tuning.log.Error("dispatch delivery: decode envelope payload", "subject", msg.Subject, "error", err)
		return
	case errors.Is(err, ErrHeadNotStored):
		notStored = in.notStoredHandBack(msg, err,
			"dispatch delivery: a pull request's head row could not be stored in the deliveries allowed; acknowledging the envelope, whose pull request now has no head row until a later `pull_request` event for it, or the read-through a recorded result makes, writes one",
			"dispatch delivery: a pull request's head row was not stored; handing the envelope back")
		return
	case errors.Is(err, errMergeGroupNotRecorded):
		notStored = in.notStoredHandBack(msg, err,
			"dispatch delivery: a merge group event could not be recorded for the merge-group cancel in the deliveries allowed; acknowledging the envelope, whose group the cancel does not act on",
			"dispatch delivery: a merge group event was not recorded for the merge-group cancel; handing the envelope back",
			"delivery_guid", envelope.SourceEventID)
		return
	case errors.Is(err, errGitHubAuthorityNotApplied):
		notStored = true
		in.logGitHubAuthorityHandBack(msg, err, envelope.SourceEventID)
		return
	case errors.Is(err, errWindowBasePushNotRecorded):
		notStored = in.notStoredHandBack(msg, err,
			"dispatch delivery: could not record the base branch move; the old file lists stay current until the head or base name changes or a later event invalidates them",
			"dispatch delivery: base branch move was not recorded; handing the envelope back",
			"delivery_guid", envelope.SourceEventID)
		return
	case errors.Is(err, errCheckStatesNotMarked):
		notStored = in.notStoredHandBack(msg, err,
			"dispatch delivery: a settlement of a pull request's checks could not mark its issues in the deliveries allowed; acknowledging the envelope, whose issues' check states wait for their next mark",
			"dispatch delivery: a settlement of a pull request's checks marked no issue; handing the envelope back")
		return
	case errors.Is(err, errPushNotHandedOver):
		notStored = in.notStoredHandBack(msg, err,
			"dispatch delivery: a push of a branch could not be handed to the architecture importer in the deliveries allowed; acknowledging the envelope, whose sources the importer's pass reads once an hour has passed since their last successful sync",
			"dispatch delivery: a push of a branch was not handed to the architecture importer; handing the envelope back")
		return
	case errors.Is(err, errMergedHeadCINotKept):
		notStored = in.notStoredHandBack(msg, err,
			"dispatch delivery: the CI runs of a merged pull request's final head could not be kept in the deliveries allowed; acknowledging the envelope, whose head's kept runs lack its record until a later settlement of the head folds it in, and whose merge's delivery row waits for the reconcile's merged-PR search",
			mergedHeadHandBackLine)
		return
	case err != nil:
		in.tuning.log.Warn("dispatch delivery: process event", "subject", msg.Subject, "error", err)
		return
	case !handled:
		return
	}
	if err := RecordEventAt(ctx, in.pool); err != nil {
		in.tuning.log.Error("dispatch delivery: record event freshness", "error", err)
	}
}

func (in *Intake) notStoredHandBack(msg *natsgo.Msg, err error, spent, handBack string, fields ...any) bool {
	delivered, done := headWriteDeliveriesSpent(in.tuning.log, msg, in.tuning.headWriteMaxDeliveries)
	attrs := append([]any{"subject", msg.Subject}, fields...)
	if done {
		in.tuning.log.Error(spent, append(attrs, "deliveries", delivered, "error", err)...)
		return false
	}
	in.tuning.log.Warn(handBack, append(attrs, "delivery", delivered, "deliveries_allowed", in.tuning.headWriteMaxDeliveries,
		"redeliver_after", in.tuning.headWriteRedeliverAfter, "error", err)...)
	return true
}

func (in *Intake) logGitHubAuthorityHandBack(msg *natsgo.Msg, err error, guid string) {
	delivered, _ := headWriteDeliveriesSpent(in.tuning.log, msg, in.tuning.headWriteMaxDeliveries)
	if delivered > in.tuning.headWriteMaxDeliveries {
		in.tuning.log.Error("dispatch delivery: a GitHub authority event was not applied past the head-write delivery cap; handing the envelope back, still holding an in-flight slot",
			"subject", msg.Subject, "delivery_guid", guid, "deliveries", delivered,
			"redeliver_after", in.tuning.headWriteRedeliverAfter, "error", err)
		return
	}
	in.tuning.log.Warn("dispatch delivery: a GitHub authority event was not applied; handing the envelope back",
		"subject", msg.Subject, "delivery_guid", guid, "delivery", delivered,
		"redeliver_after", in.tuning.headWriteRedeliverAfter, "error", err)
}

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

var errCheckStatesNotMarked = errors.New("the check states of the issues holding the settled pull request were not marked owed")

func (in *Intake) handleChecksEnvelope(ctx context.Context, payload map[string]string) error {
	number, err := strconv.Atoi(payload["number"])
	if err != nil {
		return fmt.Errorf("checks envelope: malformed number %q: %w", payload["number"], err)
	}
	repo := payload["repo"]
	if _, err := in.pool.Exec(ctx, settledPullRequestOwed, repo, number); err != nil {
		return fmt.Errorf("%w: %s#%d: %w", errCheckStatesNotMarked, repo, number, err)
	}
	return in.keepMergedHeadCI(ctx, repo, number, payload["sha"], mergedHeadSourceSettlement)
}

var settledPullRequestOwed = recordedPullRequestOwed("true")

func markOpenHeadsOwed(ctx context.Context, pool *store.Pool) error {
	if _, err := pool.Exec(ctx, `
		select check_states_owe(owed.issue_key)
		from (
		  select h.issue_key from pull_request_heads h
		  where h.state = 'open' and h.issue_key is not null
		  union
		  select l.issue_key
		  from (
		    select issue_key, regexp_match(url, '`+pullRequestURLPattern+`') as part
		    from issue_external_links
		  ) l
		  join pull_request_heads h
		    on lower(h.repo) = any(check_states_repo_spellings(lower(l.part[1] || '/' || l.part[2])))
		   and h.number = l.part[3]::integer and h.state = 'open'
		  where l.part is not null and l.part[2] not in ('.', '..')
		) owed
		order by owed.issue_key`); err != nil {
		return fmt.Errorf("mark the check states of every issue holding an open pull request owed: %w", err)
	}
	return nil
}

func (in *Intake) handlePullRequestEnvelope(ctx context.Context, settings *DeliverySettings, payload map[string]string) (wrote bool, err error) {
	if payload["kind"] != "pr" {
		return false, nil
	}
	repoFull := payload["repo"]
	number, err := strconv.Atoi(payload["number"])
	if err != nil {
		return false, fmt.Errorf("pull-request envelope: malformed number %q: %w", payload["number"], err)
	}
	if payload["action"] == "edited" && payload["merged"] == "true" {
		if err := ForgetAttributionInputs(ctx, in.pool, repoFull, number); err != nil {
			return false, markHeadNotStored(err)
		}
	}
	messages, headErr := in.recordPullRequestHead(ctx, payload, number)
	if headErr != nil {
		in.tuning.log.Warn("dispatch delivery: record a pull request's head",
			"repo", repoFull, "number", number, "error", headErr)
		if errors.Is(headErr, ErrHeadNotStored) {
			return false, headErr
		}
	}
	if payload["action"] == "closed" {
		if err := in.keepMergedHeadCI(ctx, repoFull, number, payload["head_sha"], mergedHeadSourceMerge); err != nil {
			return false, err
		}
	}
	if settings == nil || payload["action"] != "closed" || payload["merged"] != "true" {
		return false, nil
	}
	author := payload["author"]

	if containsString(settings.ExcludedRepos, repoFull) {
		return false, nil
	}
	if !containsString(settings.PopulationAuthors, author) {
		return false, nil
	}

	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return false, err
	}

	fetched, fetchErr := FetchPullRequest(ctx, in.clock, in.github, owner, repo, number)
	if fetchErr != nil {
		return false, fmt.Errorf("complete merged PR %s#%d: %w", repoFull, number, fetchErr)
	}
	if fetched.MergedAt == nil {
		return false, fmt.Errorf("merged-PR envelope for %s#%d, but GitHub reports it unmerged", repoFull, number)
	}

	raw := RawPullRequest{Repo: repoFull, Number: number, Title: fetched.Title, Author: fetched.Author, Labels: fetched.Labels, MergedAt: *fetched.MergedAt}
	isPopulation, err := IsPopulationPR(raw, *settings, liveIntakeWindow())
	if err != nil {
		return false, fmt.Errorf("classify %s#%d: %w", repoFull, number, err)
	}
	if !isPopulation {
		return false, DeletePullRequest(ctx, in.pool, repoFull, number)
	}

	if err := in.attributor.completePullRequest(ctx, in.clock, in.pool, in.github, owner, repo, repoFull, number, fetched, messages); err != nil {
		return false, err
	}
	return true, nil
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

func (a *Attributor) completePullRequest(ctx context.Context, waits pageClock, pool *store.Pool, github *githubapp.Client, owner, repo, repoFull string, number int, fetched FetchedPullRequest, read []string) error {
	messages := read
	if messages == nil {
		paged, err := fetchCommitMessages(ctx, waits, github, owner, repo, number)
		if err != nil {
			if limited, ok := githubapp.AsRateLimit(err); ok {
				return limited
			}
			return fmt.Errorf("complete %s#%d: %w", repoFull, number, err)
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
	})
}

func liveIntakeWindow() TimeWindow {
	return TimeWindow{Start: time.Unix(0, 0), End: time.Now().Add(time.Hour)}
}

func (in *Intake) handleWorkflowEnvelope(ctx context.Context, settings DeliverySettings, kind DeliveryRunKind, payload map[string]string) (wrote bool, err error) {
	if payload["kind"] != "workflow" {
		return false, nil
	}
	repoFull := payload["repo"]
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return false, err
	}
	runID, err := strconv.ParseInt(payload["run_id"], 10, 64)
	if err != nil {
		return false, fmt.Errorf("workflow envelope: malformed run_id %q: %w", payload["run_id"], err)
	}

	fetched, err := FetchWorkflowRun(ctx, in.clock, in.github, owner, repo, runID)
	if err != nil {
		return false, fmt.Errorf("verify run %d against GitHub: %w", runID, err)
	}

	if err := UpsertRun(ctx, in.pool, StoredRun(repoFull, kind, fetched)); err != nil {
		return false, fmt.Errorf("upsert run %d: %w", runID, err)
	}

	if fetched.CompletedAt == nil {
		return true, nil
	}
	fetchedJobs, err := ListWorkflowRunJobs(ctx, in.clock, in.github, owner, repo, runID)
	if err != nil {
		return true, fmt.Errorf("fetch jobs of run %d: %w", runID, err)
	}
	jobs := RunJobs(repoFull, runID, fetchedJobs, settings.Production())
	return true, UpsertRunJobs(ctx, in.pool, repoFull, runID, fetched.RunAttempt, jobs, JobsComplete(jobs))
}

const maxCommitPages = 5

const commitPageLimit = 16 << 20

func fetchCommitMessages(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, number int) ([]string, error) {
	token := func() (string, error) { return client.RepositoryToken(ctx, owner, repo) }
	messages, _, err := fetchCommitMessagesWithToken(ctx, waits, client, token, owner, repo, number)
	return messages, err
}

func fetchCommitMessagesWithToken(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo string, number int) ([]string, int, error) {
	return client.PullRequestCommitMessages(ctx, owner, repo, number, maxCommitPages, commitPageLimit, token, pageRetry(waits))
}

type CommitMessageReads struct {
	mu    sync.Mutex
	reads map[pullRequestKey]*commitMessageRead
}

type commitMessageRead struct {
	done     chan struct{}
	messages []string
	err      error
}

func (m *CommitMessageReads) read(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo string, number int) ([]string, error) {
	if m == nil {
		messages, _, err := fetchCommitMessagesWithToken(ctx, waits, client, token, owner, repo, number)
		return messages, err
	}
	key := pullRequestKey{repo: strings.ToLower(owner + "/" + repo), number: number}
	m.mu.Lock()
	held, found := m.reads[key]
	if !found {
		if m.reads == nil {
			m.reads = map[pullRequestKey]*commitMessageRead{}
		}
		held = &commitMessageRead{done: make(chan struct{})}
		m.reads[key] = held
	}
	m.mu.Unlock()
	if found {
		select {
		case <-held.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	} else {
		held.messages, _, held.err = fetchCommitMessagesWithToken(ctx, waits, client, token, owner, repo, number)
		close(held.done)
	}
	return slices.Clip(held.messages), held.err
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
