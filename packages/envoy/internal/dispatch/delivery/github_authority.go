package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/githubauthorityevents"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

var errGrantNotMarked = errors.New("the architecture sources a GitHub grant reaches were not marked")
var errAuthorityNotSaved = errors.New("the GitHub access notification was not saved")

var gitHubAuthorityActor = model.Actor{Kind: "system", ID: "github-events"}

var authoritySubjects = []string{
	contracts.GithubFilter("*.*." + githubauthorityevents.KindRepository),
	contracts.GithubFilter("*.*." + githubauthorityevents.KindInstallation),
	contracts.GithubFilter("*.*." + githubauthorityevents.KindInstallationRepositories),
	contracts.GithubFilter("*.*." + githubauthorityevents.KindAuthorization),
}

const authorityScopeKey = "dispatch.authority-scope"

const authorityScopeNotDrained = "dispatch delivery: keep the previous GitHub authority scope until its consumer is drained"

func authorityScope(tuning *intakeTuning) string {
	if tuning.repository == "" {
		return "*"
	}
	return strings.ToLower(tuning.repository)
}

func authorityConsumerConfig(tuning *intakeTuning) natsgo.ConsumerConfig {
	config := deliveryConsumerConfig(tuning)
	config.Durable = bus.DispatchAuthorityDurable
	config.FilterSubjects = authoritySubjects
	config.Metadata[authorityScopeKey] = authorityScope(tuning)
	return config
}

func (d *heldDurable) narrowsAuthorityScope(previous string) bool {
	return d.name == bus.DispatchAuthorityDurable && d.tuning.repository != "" &&
		previous != "" && previous != authorityScope(d.tuning)
}

func (d *heldDurable) blocksAuthorityScopeChange(info *natsgo.ConsumerInfo) bool {
	if d.name != bus.DispatchAuthorityDurable || d.tuning.repository == "" {
		return false
	}
	previous := d.recorded.scope
	var deployed string
	if info != nil {
		deployed = info.Config.Metadata[authorityScopeKey]
	}
	if previous == "" && deployed == "" && d.recorded.subject != "" {
		previous = "*"
	}
	if !d.narrowsAuthorityScope(previous) && !d.narrowsAuthorityScope(deployed) {
		return false
	}
	return !d.authorityOnShared || info == nil || info.NumPending != 0 || info.NumAckPending != 0
}

func newAuthorityIntake(tuning *intakeTuning, client *bus.Client, deps IntakeDeps) *Intake {
	in := &Intake{
		pool: deps.Pool, events: deps.Broker, pushes: deps.Pushes, outcomes: deps.Outcomes,
		authoritySaved: make(chan struct{}, 1), authorityWake: deps.AuthorityRetryWake,
	}
	in.heldDurable = newHeldDurable(tuning, client, deps.Leases.events, authorityConsumerConfig,
		func(msg *natsgo.Msg) (string, *contracts.Envelope, bool) {
			if !tuning.admitsRepository(msg.Subject) {
				return "", nil, false
			}
			return intakeKey(msg, nil, nil)
		}, in.deliver)
	in.fencedHold = true
	in.authorityOnShared = deps.AuthorityOnShared
	in.startWhenMissing = in.authorityStart
	in.workUnderHold = in.runSavedAuthority
	return in
}

func (in *Intake) runAuthority(ctx context.Context) {
	in.run(ctx)
	in.authorityRetries.Wait()
}

func (in *Intake) authorityStart(ctx context.Context, stream bus.NotificationStreamState) (uint64, error) {
	if in.hadGeneration || in.recorded.subject != "" {
		return max(stream.FirstSeq, 1), nil
	}
	if in.recorded.start != 0 {
		return in.recorded.start, nil
	}
	shared := bus.DispatchDeliveryDurable
	token, _, err := duty.HoldToken(ctx, in.leases, intakeHoldName(shared))
	if err != nil {
		return 0, err
	}
	start := parseIntakeHoldToken(token).start
	info, err := readHeld(ctx, &in.heldDurable, func(call context.Context) (*natsgo.ConsumerInfo, error) {
		return in.nats.JS().ConsumerInfo(bus.Stream, shared, natsgo.Context(call))
	})
	switch {
	case err == nil:
		floor := takeOverStart(info, start, stream.LastSeq).start
		if start == 0 || floor < start {
			start = floor
		}
	case !errors.Is(err, natsgo.ErrConsumerNotFound):
		return 0, err
	}
	return start, nil
}

func (in *Intake) checkAuthorityCoverage(ctx context.Context) {
	ctx, cancel := in.withinHold(ctx, intakeHoldRenew)
	defer cancel()
	info, err := readHeld(ctx, &in.heldDurable, func(call context.Context) (*natsgo.ConsumerInfo, error) {
		return in.nats.JS().ConsumerInfo(bus.Stream, bus.DispatchAuthorityDurable, natsgo.Context(call))
	})
	var from uint64
	scope := authorityScope(in.tuning)
	if err == nil && info.Stream == bus.Stream && info.Name == bus.DispatchAuthorityDurable &&
		info.PushBound && info.Config.DeliverSubject != "" &&
		info.Config.DeliverPolicy == natsgo.DeliverByStartSequencePolicy && info.Config.AckPolicy == natsgo.AckExplicitPolicy &&
		info.Config.Metadata[authorityScopeKey] == scope &&
		info.Config.FilterSubject == "" && slices.Equal(info.Config.FilterSubjects, authoritySubjects) {
		token, left, holdErr := duty.HoldToken(ctx, in.leases, intakeHoldName(bus.DispatchAuthorityDurable))
		if holdErr != nil {
			in.tuning.log.Warn("dispatch delivery: read the GitHub authority consumer's hold", "error", holdErr)
		} else if held := parseIntakeHoldToken(token); left > 0 && held.subject == info.Config.DeliverSubject && held.scope == scope {
			from = info.Config.OptStartSeq
		}
	}
	in.authorityFrom.Store(from)
	if err != nil && !errors.Is(err, natsgo.ErrConsumerNotFound) && !errors.Is(err, bus.ErrPublishDenied) {
		in.tuning.log.Warn("dispatch delivery: read the GitHub authority consumer", "error", err)
	}
}

func (in *Intake) applyGitHubAuthority(ctx context.Context, envelope *listenerwire.Envelope, repo string) error {
	event, ok, err := githubauthorityevents.Decode(*envelope)
	if err != nil {
		return fmt.Errorf("%w: %w", errMalformedPayload, err)
	}
	if !ok {
		return nil
	}
	if deliveryIDOf(ctx) == "" {
		return fmt.Errorf("%w: a %s event names no delivery", errMalformedPayload, event.Kind)
	}
	grant := event.Grants()
	if grant {
		in.tuning.log.Info("dispatch delivery: a GitHub authority event grants access; it ends nothing",
			"delivery_guid", event.Delivery, "kind", event.Kind, "action", event.Action, "installation_id", event.InstallationID)
		if in.pushes == nil || event.Kind == githubauthorityevents.KindInstallationRepositories && len(event.AddedRepositories) == 0 {
			return nil
		}
	}
	if ctx.Value(authorityRetryKey{}) == nil && (in.sharedAuthority || grant && !in.canMarkInline()) {
		saved, err := in.saveAuthorityEnvelope(ctx, envelope, envelope.Topic, 0, 0, "", false)
		if err != nil {
			return fmt.Errorf("%w: %w", errAuthorityNotSaved, err)
		}
		if saved && !in.sharedAuthority {
			in.wakeAuthorityRetries()
		}
		return nil
	}
	if grant {
		if err := in.markGrant(ctx, event); err != nil {
			return fmt.Errorf("%w: delivery %s (%s %s): %w", errGrantNotMarked, event.Delivery, event.Kind, event.Action, err)
		}
		return nil
	}
	change := github.AuthorityChange{RepositoryIDs: event.RepositoryIDs, EveryRepository: event.EveryRepository}
	switch event.Kind {
	case githubauthorityevents.KindRepository:
		if repo != "" {
			change.Repositories = []string{strings.ToLower(repo)}
		}
	case githubauthorityevents.KindAuthorization:
		if event.Action == "revoked" {
			change.GitHubUserID = event.GitHubUserID
		}
	}
	applied, ended, err := in.endGitHubAuthority(ctx, change)
	if err != nil {
		return fmt.Errorf("end the authority that a GitHub event ends (%s %s): %w", event.Kind, event.Action, err)
	}
	if !applied {
		in.tuning.log.Info("dispatch delivery: a GitHub authority event was applied before or saved for retry",
			"delivery_guid", event.Delivery, "kind", event.Kind, "action", event.Action)
		return nil
	}
	in.tuning.log.Info("dispatch delivery: applied a GitHub authority event",
		"delivery_guid", event.Delivery, "kind", event.Kind, "action", event.Action, "repository_ids", event.RepositoryIDs,
		"every_repository", event.EveryRepository, "installation_id", event.InstallationID, "github_user_id", event.GitHubUserID,
		"generations_moved", ended.Repositories, "connections_ended", ended.Connections)
	return nil
}

func (in *Intake) canMarkGrant() bool {
	if in.pushes == nil {
		return false
	}
	marker, reportsCapability := in.pushes.(interface{ CanMarkGrant() bool })
	return !reportsCapability || marker.CanMarkGrant()
}

func (in *Intake) canMarkInline() bool {
	return in.name == bus.DispatchAuthorityDurable && in.canMarkGrant()
}

// markGrant marks, in one transaction with the claim of the grant's delivery, each architecture
// source the grant reaches. A delivery the intake receives again claims nothing and marks nothing.
// The transaction is fenced by the intake's hold, as endGitHubAuthority's is: a process whose hold
// another process has since taken claims and marks nothing (duty.ErrFenced).
func (in *Intake) markGrant(ctx context.Context, event githubauthorityevents.Event) error {
	tx, err := duty.BeginFenced(ctx, in.pool, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	claimed, err := claimAuthorityEffect(ctx, tx)
	if err != nil || !claimed {
		return err
	}
	if err := in.pushes.MarkGranted(ctx, tx, event.InstallationID, event.Account, event.AddedRepositories); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (in *Intake) endGitHubAuthority(ctx context.Context, change github.AuthorityChange) (bool, github.AuthorityEnded, error) {
	var ended github.AuthorityEnded
	tx, err := duty.BeginFenced(ctx, in.pool, pgx.TxOptions{})
	if err != nil {
		return false, ended, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	claimed, err := claimAuthorityEffect(ctx, tx)
	if err != nil || !claimed {
		return false, ended, err
	}
	if ended, err = github.EndAuthority(ctx, tx, change); err != nil {
		return false, ended, err
	}
	var invalidated []model.Event
	if len(change.RepositoryIDs) > 0 || change.EveryRepository {
		payload := wireevents.GitHubRepositoryInvalidatedEventPayload{RepositoryIDs: []string{}, EveryRepository: change.EveryRepository}
		if !change.EveryRepository {
			payload.RepositoryIDs = make([]string, 0, len(change.RepositoryIDs))
			for _, id := range change.RepositoryIDs {
				payload.RepositoryIDs = append(payload.RepositoryIDs, strconv.FormatInt(id, 10))
			}
		}
		event, err := in.events.Append(ctx, tx, model.GitHubRepositoryInvalidated.New(model.Event{}, gitHubAuthorityActor, payload))
		if err != nil {
			return false, ended, fmt.Errorf("append %s: %w", wireevents.GitHubRepositoryInvalidatedEvent, err)
		}
		invalidated = append(invalidated, event)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, ended, err
	}
	in.events.Committed(invalidated...)
	return true, ended, nil
}
