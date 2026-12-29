package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var errGitHubAuthorityNotApplied = errors.New("the authority a GitHub event ends was not stored")

var gitHubAuthorityActor = model.Actor{Kind: "system", ID: "github-events"}

const owedReadFailed = "dispatch delivery: could not read whether a GitHub authority delivery was parked; applying it with no time of a park"

// owedReadMost is the most the read of a delivery's owed row may take (owedReadWithin).
const owedReadMost = 3 * time.Second

// owedReadWithin is how long the read of a delivery's owed row may take within a delivery's budget
// of messageTimeout: a tenth of it, and no more than owedReadMost. The read is one lookup by
// primary key that takes milliseconds, the wait for a pooled connection included, so the bound
// only cuts off a read that waits on a lock of the table or on a pool that has no connection to
// give. At the default budget of a minute it is 3 s, which leaves at least 27 s of the 30 s a
// delivery past the park age gives the authority transaction. A tenth keeps that split when a test
// shortens the budget.
func owedReadWithin(messageTimeout time.Duration) time.Duration {
	return min(messageTimeout/10, owedReadMost)
}

// applyGitHubAuthority runs the authority transaction within the delivery's budget
// (messageTimeout). On a delivery that parks the envelope when the transaction fails, one whose
// envelope's age has reached envelopeParkAge (pastParkAge, the rule githubAuthorityHandBack asks
// too), the transaction gets half of that budget, so the park still has the other half. Every
// delivery before it keeps the whole budget: Postgres's statement timeout bounds each statement,
// not the transaction, so a transaction that needs more than half the budget can still commit there.
//
// A delivery of an envelope a delivery before parked (its acknowledgement did not reach the
// server) applies it as the reconcile's replay does: first it reads the envelope's row in
// delivery_owed_envelopes, and with a row it carries the time of the park
// (withConnectionsWrittenBy), so a revocation leaves a connection linked after the park. The row
// stays; the reconcile's replay then finds the delivery applied before and deletes it.
//
// The read gets owedReadWithin of the budget. A read that fails, or does not answer within that
// bound, is logged at WARN, and the envelope is applied with no time of a park, with what is left
// of the budget, as one no row owes is: a revocation then ends every connection of its user, so
// access fails closed. The bound of its own keeps a read that waits on the owed table (a lock held
// on it, say) from spending the budget of the authority transaction, which does not use that
// table. So the time of a park spares a link the user completed after the park only when the read
// of the committed row succeeds: after a failed read, a delivery again of a parked revocation ends
// that link too, and to end it costs the user one more link. To hand the envelope back instead
// would keep a revoked user connected for as long as the owed table cannot be read, with their
// token and their reader proofs (each good for up to githubauthority.ProofLifetime), and at the
// cap the park fails on the same table. It would also hold back the repository and installation
// events, which carry no time of a park.
//
// What it misses: the read of the row and the authority transaction are not one transaction. When
// two deliveries of one message run at the same time, one of them (B) can read no row just before
// the other (A) parks the envelope. B then applies it with no time of the park, so a link the user
// completed between A's park and B's apply is ended.
func (in *Intake) applyGitHubAuthority(ctx context.Context, envelope *contracts.Envelope, repo string) error {
	if _, canPark, err := in.pastParkAge(ctx, envelope); err == nil && canPark {
		parkable, cancel := context.WithTimeout(ctx, in.tuning.messageTimeout/2)
		defer cancel()
		ctx = parkable
	}
	read, cancel := context.WithTimeout(ctx, owedReadWithin(in.tuning.messageTimeout))
	parked, owed, err := owedSince(read, in.pool, deliveryIDOf(ctx))
	cancel()
	if err != nil {
		in.tuning.log.Warn(owedReadFailed, "delivery_guid", deliveryIDOf(ctx), "error", err)
	}
	if owed {
		ctx = withConnectionsWrittenBy(ctx, parked)
	}
	return applyGitHubAuthority(ctx, in.pool, in.events, in.tuning.log, envelope, repo)
}

// applyGitHubAuthority ends the authority a GitHub authority event names, once per delivery
// (effectGitHubAuthority). The intake runs it for each such envelope, and the reconcile for one the
// intake parked in delivery_owed_envelopes (replayOwedDelivery). A revocation the intake delivers
// ends every connection of its user. One the reconcile replays, or the intake delivers again after
// it was parked, carries the time of the park (withConnectionsWrittenBy), so it leaves a connection
// linked after the park (store.GitHubAuthorityChange.ConnectionsWrittenBy).
func applyGitHubAuthority(ctx context.Context, pool *store.Pool, broker *events.Broker, log *slog.Logger, envelope *contracts.Envelope, repo string) error {
	event, ok, err := contracts.DecodeGitHubAuthorityEvent(*envelope)
	if err != nil {
		return fmt.Errorf("%w: %w", errMalformedPayload, err)
	}
	if !ok {
		return nil
	}
	if deliveryIDOf(ctx) == "" {
		return fmt.Errorf("%w: a %s event names no delivery", errMalformedPayload, event.Kind)
	}
	change := store.GitHubAuthorityChange{RepositoryIDs: event.RepositoryIDs, EveryRepository: event.EveryRepository}
	switch event.Kind {
	case contracts.GitHubAuthorityKindRepository:
		if repo != "" {
			change.Repositories = []string{strings.ToLower(repo)}
		}
	case contracts.GitHubAuthorityKindAuthorization:
		if event.Action == "revoked" {
			change.GitHubUserID = event.GitHubUserID
			change.ConnectionsWrittenBy = connectionsWrittenBy(ctx)
			if change.ConnectionsWrittenBy.IsZero() {
				change.ConnectionsWrittenBy = envelopeReceivedAt(envelope)
			}
		}
	}
	applied, ended, err := endGitHubAuthority(ctx, pool, broker, change)
	if err != nil {
		return fmt.Errorf("%w: delivery %s (%s %s): %w", errGitHubAuthorityNotApplied, event.Delivery, event.Kind, event.Action, err)
	}
	if !applied {
		log.Info("dispatch delivery: a GitHub authority event's delivery was applied before; it ends nothing again",
			"delivery_guid", event.Delivery, "kind", event.Kind, "action", event.Action)
		return nil
	}
	log.Info("dispatch delivery: applied a GitHub authority event",
		"delivery_guid", event.Delivery, "kind", event.Kind, "action", event.Action, "repository_ids", event.RepositoryIDs,
		"every_repository", event.EveryRepository, "installation_id", event.InstallationID, "github_user_id", event.GitHubUserID,
		"generations_moved", ended.Repositories, "connections_ended", ended.Connections)
	return nil
}

func endGitHubAuthority(ctx context.Context, pool *store.Pool, broker *events.Broker, change store.GitHubAuthorityChange) (bool, store.GitHubAuthorityEnded, error) {
	var ended store.GitHubAuthorityEnded
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{})
	if err != nil {
		return false, ended, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	claimed, err := claimEffect(ctx, tx, effectGitHubAuthority)
	if err != nil || !claimed {
		return false, ended, err
	}
	if ended, err = store.EndGitHubAuthority(ctx, tx, change); err != nil {
		return false, ended, err
	}
	var invalidated []model.Event
	if len(change.RepositoryIDs) > 0 || change.EveryRepository {
		payload := model.GitHubRepositoryInvalidatedEventPayload{RepositoryIDs: []string{}, EveryRepository: change.EveryRepository}
		if !change.EveryRepository {
			payload.RepositoryIDs = make([]string, 0, len(change.RepositoryIDs))
			for _, id := range change.RepositoryIDs {
				payload.RepositoryIDs = append(payload.RepositoryIDs, strconv.FormatInt(id, 10))
			}
		}
		event, err := broker.Append(ctx, tx, model.Event{Type: model.GitHubRepositoryInvalidatedEvent, Actor: gitHubAuthorityActor, Payload: payload})
		if err != nil {
			return false, ended, fmt.Errorf("append %s: %w", model.GitHubRepositoryInvalidatedEvent, err)
		}
		invalidated = append(invalidated, event)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, ended, err
	}
	broker.Committed(invalidated...)
	return true, ended, nil
}
