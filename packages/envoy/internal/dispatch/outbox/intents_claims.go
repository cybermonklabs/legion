package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// The prefixes of the application_name each transaction of the claim renewal and of the adoption
// shows under the test hooks (Deps.TestHooksEnabled), on every wait of its hold and on the
// transaction itself, as the relay's own writers show theirs (api.RelayClaimApplicationName).
const (
	RenewalApplicationName  = "dispatch-relay-renewal"
	AdoptionApplicationName = "dispatch-relay-adoption"
)

// renewPendingIntentClaims renews claimed_at on every pending delivery_intent whose claim is due
// for renewal (older than intentClaimRenewEvery) and on its matching comment_deliveries or
// message_deliveries row, both to the same now() value, fenced by the publisher hold (Decision 1,
// plan v9 W4). Its caller marks it for the relay's own pool (keepIntentClaimsRenewed,
// store.OnRelayPool), where the relay writes, so it takes no connection of the outbox's two and
// waits behind no request.
//
// No transaction of it waits for another's lock. A row another transaction holds now - an
// attempt, its intent, a list's owner or its watermark row - is taken skip locked and renewed at a
// later tick, well inside the claim's lapse (model.DeliveryClaimLapse, six ticks). A comment
// attempt's write raises its list's watermark row at its commit (comment_list_mark), which every
// writer of the list holds through its commit, so the comment attempts are renewed by list: the
// lists nobody writes now in one transaction that takes each list's owner and watermark row
// without waiting (renewFreeCommentLists), and then each list another transaction held in a
// transaction of its own that holds the list's owner and watermark row from before it begins, as
// the relay's writers of the list do (renewHeldCommentList). Those waits end within
// heldListsWait, so a pass leaves no claim unrenewed past the lapse; a list still held then is
// renewed by the next pass. A message attempt's write fires no such trigger: they are renewed in
// one statement.
func (o *Outbox) renewPendingIntentClaims(ctx context.Context, holder uuid.UUID) error {
	ctx, name := o.testHookNamed(ctx, RenewalApplicationName)
	if _, err := o.deps.intentStore().Pool.Exec(ctx, renewMessageClaimsSQL,
		publisherHold, holder, intentClaimRenewEvery.Seconds()); err != nil {
		return fmt.Errorf("renew pending delivery intent claims of messages: %w", err)
	}
	held, err := o.renewFreeCommentLists(ctx, name, holder)
	if err != nil {
		return fmt.Errorf("renew pending delivery intent claims of comment lists: %w", err)
	}
	if len(held) == 0 {
		return nil
	}
	within, cancel := context.WithTimeout(ctx, heldListsWait)
	defer cancel()
	for _, list := range held {
		err := o.renewHeldCommentList(within, name, holder, list)
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return nil
		}
		if err != nil {
			return fmt.Errorf("renew pending delivery intent claims of comment list %s: %w", list.LockKey(), err)
		}
	}
	return nil
}

// heldListsWait bounds a pass's waits for the comment lists it found held: two ticks, after which
// a claim the pass did not renew is at most four ticks old at the next pass, inside the lapse's
// six.
const heldListsWait = 2 * intentClaimRenewEvery

// testHookNamed is ctx under which a transaction's waits show its test-hook name of prefix, and
// that name, "" without the test hooks (store.TestHookName).
func (o *Outbox) testHookNamed(ctx context.Context, prefix string) (context.Context, string) {
	if !o.deps.TestHooksEnabled {
		return ctx, ""
	}
	name := store.TestHookName(prefix, o.deps.TestBootID)
	return store.WithHoldApplicationName(ctx, name), name
}

// nameTransaction names tx name under the test hooks; name "" sends nothing.
func nameTransaction(ctx context.Context, tx pgx.Tx, name string) error {
	if name == "" {
		return nil
	}
	if _, err := tx.Exec(ctx, `select set_config('application_name', $1, true)`, name); err != nil {
		return fmt.Errorf("name the transaction %s: %w", name, err)
	}
	return nil
}

// renewMessageClaimsSQL renews the due claims of message and broadcast copy attempts, $1 the
// publisher hold's name, $2 its holder and $3 the renewal's age in seconds: each intent and its
// attempt row taken skip locked, both written to one now().
const renewMessageClaimsSQL = `
	with stamp as (select now() as at),
	due as (
		select i.id, i.post_id, i.attempt, i.claimed_at
		from delivery_intents i
		where exists (select 1 from duty_holds where name = $1 and holder = $2 and expires_at > now())
		  and i.state = 'pending'
		  and i.post_kind in ('message', 'broadcast')
		  and i.claimed_at is not null
		  and i.claimed_at < now() - make_interval(secs => $3)
		for no key update of i skip locked
	),
	attempts as (
		select d.message_id, d.attempt, due.id
		from message_deliveries d
		join due on d.message_id = due.post_id and d.attempt = due.attempt
		where d.state = 'pending' and d.claimed_at = due.claimed_at
		for no key update of d skip locked
	),
	renewed as (
		update message_deliveries d
		set claimed_at = (select at from stamp)
		from attempts
		where d.message_id = attempts.message_id and d.attempt = attempts.attempt
		returning attempts.id
	)
	update delivery_intents i
	set claimed_at = (select at from stamp)
	where i.id in (select id from renewed)`

// dueCommentListsSQL reads the comment lists that hold a mention attempt whose claim is due, $1
// the publisher hold's name, $2 its holder and $3 the renewal's age in seconds: each list's issue
// or document.
const dueCommentListsSQL = `
	select distinct c.issue_key, c.artifact_id::text
	from delivery_intents i
	join comments c on c.id = i.post_id
	where exists (select 1 from duty_holds where name = $1 and holder = $2 and expires_at > now())
	  and i.state = 'pending'
	  and i.post_kind = 'comment'
	  and i.claimed_at is not null
	  and i.claimed_at < now() - make_interval(secs => $3)`

// commentWatermarksTaken takes, skip locked, the watermark rows of the lists named, $1 by issue
// and $2 by document, and answers each row's list.
const commentWatermarksTaken = `
	select issue_key, artifact_id::text
	from comment_watermarks
	where issue_key = any($1::text[]) or artifact_id = any($2::uuid[])
	for update skip locked`

// renewCommentClaimsSQL renews the due claims of the mention attempts of the lists named, $4 by
// issue and $5 by document, with $1, $2 and $3 as renewMessageClaimsSQL's: each intent and its
// attempt row taken skip locked, both written to one now().
const renewCommentClaimsSQL = `
	with stamp as (select now() as at),
	due as (
		select i.id, i.post_id, i.target, i.attempt, i.claimed_at
		from delivery_intents i
		join comments c on c.id = i.post_id
		where exists (select 1 from duty_holds where name = $1 and holder = $2 and expires_at > now())
		  and i.state = 'pending'
		  and i.post_kind = 'comment'
		  and i.claimed_at is not null
		  and i.claimed_at < now() - make_interval(secs => $3)
		  and (c.issue_key = any($4::text[]) or c.artifact_id = any($5::uuid[]))
		for no key update of i skip locked
	),
	attempts as (
		select d.comment_id, d.target, d.attempt, due.id
		from comment_deliveries d
		join due on d.comment_id = due.post_id and d.target = due.target and d.attempt = due.attempt
		where d.state = 'pending' and d.claimed_at = due.claimed_at
		for no key update of d skip locked
	),
	renewed as (
		update comment_deliveries d
		set claimed_at = (select at from stamp)
		from attempts
		where d.comment_id = attempts.comment_id and d.target = attempts.target and d.attempt = attempts.attempt
		returning attempts.id
	)
	update delivery_intents i
	set claimed_at = (select at from stamp)
	where i.id in (select id from renewed)`

// listKeys is lists by issue and by document, as renewCommentClaimsSQL and
// commentWatermarksTaken name them.
func listKeys(lists []store.Owner) (issues, documents []string) {
	issues, documents = []string{}, []string{}
	for _, list := range lists {
		switch list.Kind {
		case store.OwnerIssue:
			issues = append(issues, list.Key)
		case store.OwnerArtifact:
			documents = append(documents, list.Key)
		}
	}
	return issues, documents
}

// renewFreeCommentLists renews, in one transaction that waits for nothing, the due mention
// attempts of every list whose owner it takes at once (store.TryLockOwners) and whose watermark
// row it takes skip locked, so the commit's raise of each such row waits for no writer, and
// answers the lists it left: those another transaction holds now, and those with no watermark row
// yet, whose insert at the commit could wait for another writer's uncommitted one.
func (o *Outbox) renewFreeCommentLists(ctx context.Context, name string, holder uuid.UUID) ([]store.Owner, error) {
	var left []store.Owner
	err := pgx.BeginFunc(ctx, o.deps.intentStore().Pool, func(tx pgx.Tx) error {
		if err := nameTransaction(ctx, tx, name); err != nil {
			return err
		}
		lists, err := scanLists(tx.Query(ctx, dueCommentListsSQL, publisherHold, holder, intentClaimRenewEvery.Seconds()))
		if err != nil || len(lists) == 0 {
			return err
		}
		taken, err := store.TryLockOwners(ctx, tx, lists...)
		if err != nil {
			return err
		}
		issues, documents := listKeys(taken)
		marked, err := scanLists(tx.Query(ctx, commentWatermarksTaken, issues, documents))
		if err != nil {
			return err
		}
		free := make(map[store.Owner]bool, len(marked))
		for _, list := range marked {
			free[list] = true
		}
		var renewing []store.Owner
		for _, list := range lists {
			if free[list] {
				renewing = append(renewing, list)
			} else {
				left = append(left, list)
			}
		}
		if len(renewing) == 0 {
			return nil
		}
		issues, documents = listKeys(renewing)
		_, err = tx.Exec(ctx, renewCommentClaimsSQL, publisherHold, holder, intentClaimRenewEvery.Seconds(), issues, documents)
		return err
	})
	return left, err
}

// scanLists reads rows of a comment list's issue and document, each as the list's owner
// (store.OwnerOf); a row naming neither is no list.
func scanLists(rows pgx.Rows, err error) ([]store.Owner, error) {
	if err != nil {
		return nil, err
	}
	var lists []store.Owner
	var issue, document *string
	_, err = pgx.ForEachRow(rows, []any{&issue, &document}, func() error {
		if list := store.OwnerOf(issue, document); list != nil {
			lists = append(lists, *list)
		}
		return nil
	})
	return lists, err
}

// renewHeldCommentList renews list's due mention attempts in a transaction of its own that holds
// the list's owner from before it begins and takes its lock first inside it, with the list's
// watermark row taken NOWAIT in its first round trip, and made where it is missing and waited for
// outside the transaction where that take finds it missing or held
// (store.HoldStep.AwaitingCommentWatermarks, store.Pool.RunHolding), as the
// relay's writers of a list's attempts hold it (writeHoldingCommentOwners in
// internal/dispatch/api). Its attempt rows and their intents are taken skip locked.
func (o *Outbox) renewHeldCommentList(ctx context.Context, name string, holder uuid.UUID, list store.Owner) error {
	issues, documents := listKeys([]store.Owner{list})
	return o.deps.intentStore().Pool.RunHolding(ctx, pgx.TxOptions{},
		[]store.HoldStep{store.HoldOwners(list).AwaitingCommentWatermarks(list)}, func(tx pgx.Tx) error {
			if err := nameTransaction(ctx, tx, name); err != nil {
				return err
			}
			if err := store.LockOwners(ctx, tx, list); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, renewCommentClaimsSQL, publisherHold, holder, intentClaimRenewEvery.Seconds(), issues, documents)
			return err
		})
}

// keepIntentClaimsRenewed renews pending intent claims every intentClaimRenewEvery
// (model.DeliveryClaimLapse / 6) while this process holds the publisher hold, so a claim is
// never older than two of those ticks - a third of the lapse, as Decision 1 asks - whatever a
// slow send or a long batch is doing meanwhile. It renews on a ticker of its own, and the intent
// pass renews none: a pass waiting on a listener's window would let them lapse. Its statements
// run on the relay's own pool (store.OnRelayPool), where the relay writes, so a renewal waits
// for no request's connection.
func (o *Outbox) keepIntentClaimsRenewed(ctx context.Context, hold *duty.Hold) {
	if o.deps.Intents == nil {
		return
	}
	workerCtx := store.OnRelayPool(poolguard.ForConcurrentWorker(ctx))
	ticker := time.NewTicker(intentClaimRenewEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-hold.Lost():
			return
		case <-ticker.C:
			if o.pastDeadline(hold) {
				return
			}
			if err := o.renewPendingIntentClaims(workerCtx, o.instance); err != nil && ctx.Err() == nil {
				slog.Error("dispatch outbox: background renew delivery intent claims", "instance", o.instance, "error", err)
			}
		}
	}
}
