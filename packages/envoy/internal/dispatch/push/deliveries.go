package push

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/push/pushstore"
	"github.com/sjawhar/envoy/internal/dispatch/push/webpush"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

const freshSubscriptionGrace = 2 * time.Minute

func (s *Sender) reconcile(ctx context.Context) ([]WaitingPair, error) {
	var pairs []WaitingPair
	err := pgx.BeginTxFunc(ctx, s.cfg.DB, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := pushstore.LockWaits(ctx, tx); err != nil {
			return err
		}
		now := s.cfg.Clock.Now()
		logins, err := pushstore.Logins(ctx, tx)
		if err != nil {
			return err
		}
		pairs, err = s.cfg.WaitingPairs(ctx, tx, logins, now)
		if err != nil {
			return err
		}
		ids, waitingLogins := make([]string, len(pairs)), make([]string, len(pairs))
		for i := range pairs {
			ids[i], waitingLogins[i] = pairs[i].AskID, pairs[i].Login
		}
		_, err = tx.Exec(ctx, `
			with waiting as (
				select ask_id::uuid, login from unnest($1::text[], $2::text[]) as w(ask_id, login)
			), ended as (
				delete from push_waits p where not exists (
					select from waiting w where w.ask_id = p.ask_id and w.login = p.login
				)
			), new_waits as (
				insert into push_waits (ask_id, login, found_at)
				select w.ask_id, w.login, $3 from waiting w
				where not exists (select from push_waits p where p.ask_id = w.ask_id and p.login = w.login)
				returning ask_id, login, found_at
			)
			insert into push_deliveries (ask_id, login, endpoint, found_at, next_attempt_at)
			select w.ask_id, w.login, d.endpoint, w.found_at, w.found_at
			from new_waits w join push_subscriptions d on d.login = w.login
		`, ids, waitingLogins, now)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("compare push waits: %w", err)
	}
	return pairs, nil
}

type delivery struct {
	ask, login, endpoint string
	found                time.Time
}

type recipient struct {
	waiting    map[string]bool
	checked    bool
	membership error
	// until is when the confirmation that membership reports ends. A push starts only before it.
	until time.Time
}

const oneDelivery = `ask_id = $1 and login = $2 and endpoint = $3 and found_at = $4`

func (s *Sender) sendDue(ctx context.Context, pairs []WaitingPair) (time.Time, error) {
	now := s.cfg.Clock.Now()
	if _, err := s.cfg.DB.Exec(ctx, `delete from push_deliveries where sent_at is null and found_at < $1`, now.Add(-deliveryAge)); err != nil {
		return time.Time{}, fmt.Errorf("expire overdue push deliveries: %w", err)
	}
	rows, err := s.cfg.DB.Query(ctx, `
		select d.ask_id::text, d.login, d.endpoint, d.found_at
		from push_deliveries d join push_subscriptions s on s.endpoint = d.endpoint and s.login = d.login
		where d.sent_at is null and d.next_attempt_at <= $1 order by d.next_attempt_at, d.ask_id, d.login, d.endpoint`, now)
	if err != nil {
		return time.Time{}, fmt.Errorf("read due push deliveries: %w", err)
	}
	due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (delivery, error) {
		var d delivery
		err := row.Scan(&d.ask, &d.login, &d.endpoint, &d.found)
		return d, err
	})
	if err != nil {
		return time.Time{}, fmt.Errorf("read due push deliveries: %w", err)
	}
	if len(due) != 0 {
		people := make(map[string]*recipient)
		var logins []string
		for _, d := range due {
			if people[d.login] == nil {
				people[d.login] = &recipient{waiting: make(map[string]bool)}
				if pairs == nil {
					logins = append(logins, d.login)
				}
			}
		}
		if pairs == nil {
			pairs, err = s.cfg.WaitingPairs(ctx, s.cfg.DB, logins, now)
			if err != nil {
				return time.Time{}, fmt.Errorf("read waiting asks for due push deliveries: %w", err)
			}
		}
		for _, pair := range pairs {
			if p := people[pair.Login]; p != nil {
				p.waiting[pair.AskID] = true
			}
		}
		for _, d := range due {
			if err := ctx.Err(); err != nil {
				return time.Time{}, err
			}
			p := people[d.login]
			if p.waiting[d.ask] && !d.found.Before(s.cfg.Clock.Now().Add(-deliveryAge)) && s.cfg.ConfirmMembership != nil &&
				!p.checked {
				p.checked = true
				p.until, p.membership = s.confirm(ctx, d.login)
				if errors.Is(p.membership, ErrMembershipEnded) {
					if err := pushstore.DeleteOfEndedSessions(ctx, s.cfg.DB, d.login); err != nil {
						return time.Time{}, err
					}
				}
			}
			if err := s.sendOne(ctx, d, p); err != nil {
				return time.Time{}, err
			}
		}
	}
	var next *time.Time
	err = s.cfg.DB.QueryRow(ctx, `
		select min(least(d.next_attempt_at, d.found_at + interval '24 hours' + interval '1 microsecond'))
		from push_deliveries d join push_subscriptions s on s.endpoint = d.endpoint and s.login = d.login
		where d.sent_at is null`).Scan(&next)
	if err != nil {
		return time.Time{}, fmt.Errorf("read the next due push delivery: %w", err)
	}
	if next == nil {
		return time.Time{}, nil
	}
	return *next, nil
}

// confirm asks ConfirmMembership how much longer login's membership stands, every time: a recent
// sign-in says nothing of the address's other confirmations, such as its passkey's, which
// ConfirmMembership also holds the membership to. It answers when that confirmation ends, dated
// from before the question; a pass asks again before a later push to login once that time has come.
func (s *Sender) confirm(ctx context.Context, login string) (time.Time, error) {
	// CONTROL: a fresh sign-in confirmation stands for the membership.
	var confirmed *time.Time
	if err := s.cfg.DB.QueryRow(ctx, `select confirmed_at from people where email = $1`, login).Scan(&confirmed); err != nil {
		return time.Time{}, err
	}
	if confirmed != nil && confirmed.After(s.cfg.Clock.Now().Add(-time.Hour)) {
		return s.cfg.Clock.Now().Add(24 * time.Hour), nil
	}
	asked := s.cfg.Clock.Now()
	bounded, cancel := s.cfg.Clock.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	stands, err := s.cfg.ConfirmMembership(bounded, login)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return time.Time{}, ErrMembershipUnavailable
	case err != nil:
		return time.Time{}, err
	case stands <= 0:
		return time.Time{}, ErrMembershipUnavailable
	}
	return asked.Add(stands), nil
}

func (s *Sender) sendOne(ctx context.Context, d delivery, person *recipient) error {
	c, err := s.claim(ctx, d, person)
	if err != nil || c == nil {
		return err
	}
	startedAt := s.cfg.Clock.Now()
	if !startedAt.Before(c.until.Add(requestTimeout - claimLapse)) {
		return nil
	}
	// CONTROL: no check that the confirmation still stands.
	bounded, cancel := s.cfg.Clock.WithTimeout(ctx, requestTimeout)
	status, _ := webpush.Send(bounded, s.cfg.Client, d.endpoint, c.body, c.authorization, c.topic)
	cancel()
	s.logDelivery(d, status)
	return s.record(ctx, d, c, startedAt, status)
}

type claimed struct {
	until                time.Time
	registration         registration
	created              time.Time
	lastSuccess          *time.Time
	body                 []byte
	authorization, topic string
}

type registration struct {
	generation int64
	keys       deviceKeys
}

type deviceKeys struct{ p256dh, auth string }

func (s *Sender) claim(ctx context.Context, d delivery, person *recipient) (*claimed, error) {
	var c *claimed
	err := pgx.BeginTxFunc(ctx, s.cfg.DB, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var registered registration
		var origin string
		var current int64
		var lastRequest, lastSuccess *time.Time
		var created time.Time
		var attempts int
		err := tx.QueryRow(ctx, `
			select s.p256dh, s.auth, s.origin, s.session_generation, s.created_at, s.last_success_at, p.last_request_at
			from push_subscriptions s join people p on p.email = s.login
			where s.endpoint = $1 and s.login = $2
			for no key update of s
		`, d.endpoint, d.login).Scan(&registered.keys.p256dh, &registered.keys.auth, &origin, &registered.generation, &created, &lastSuccess, &lastRequest)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read push delivery's subscription: %w", err)
		}
		err = tx.QueryRow(ctx, `
			select attempts from push_deliveries
			where `+oneDelivery+` and sent_at is null and next_attempt_at <= $5
			for no key update
		`, d.ask, d.login, d.endpoint, d.found, s.cfg.Clock.Now()).Scan(&attempts)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read push delivery: %w", err)
		}
		err = tx.QueryRow(ctx, `select generation from user_sessions where login = $1 for share`, d.login).Scan(&current)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read the push recipient's session generation: %w", err)
		}
		if registered.generation < current {
			_, err := pushstore.Delete(ctx, tx, d.login, d.endpoint)
			return err
		}
		now := s.cfg.Clock.Now()
		if d.found.Before(now.Add(-deliveryAge)) || s.cfg.ConfirmMembership == nil && (lastRequest == nil || lastRequest.Before(now.Add(-lastRequestAge))) {
			return deleteDelivery(ctx, tx, d)
		}
		if !person.waiting[d.ask] {
			return deferDelivery(ctx, tx, d, now)
		}
		if person.membership != nil {
			return scheduleRetry(ctx, tx, d, attempts, now)
		}
		waiting, err := s.cfg.WaitingPairs(ctx, tx, []string{d.login}, now)
		if err != nil {
			return fmt.Errorf("read what waits for the push's recipient: %w", err)
		}
		at := slices.IndexFunc(waiting, func(pair WaitingPair) bool { return pair.AskID == d.ask })
		if at < 0 {
			return deferDelivery(ctx, tx, d, s.cfg.Clock.Now())
		}
		prepared := s.prepare(d, waiting[at], waiting, origin, registered.keys)
		if prepared == nil {
			return s.failed(ctx, tx, d, attempts, false)
		}
		err = tx.QueryRow(ctx, `
			update push_deliveries set next_attempt_at = $5
			where `+oneDelivery+`
			returning next_attempt_at
		`, d.ask, d.login, d.endpoint, d.found, s.cfg.Clock.Now().Add(claimLapse)).Scan(&prepared.until)
		if err != nil {
			return fmt.Errorf("claim the push delivery: %w", err)
		}
		prepared.registration, prepared.created, prepared.lastSuccess = registered, created, lastSuccess
		c = prepared
		return nil
	})
	return c, err
}

func (s *Sender) prepare(d delivery, pair WaitingPair, waiting []WaitingPair, origin string, keys deviceKeys) *claimed {
	refused := func() *claimed {
		s.logDelivery(d, http.StatusBadRequest)
		return nil
	}
	if err := pushstore.AllowedEndpoint(d.endpoint, s.cfg.EndpointOrigins); err != nil {
		return refused()
	}
	key, keyErr := base64.RawURLEncoding.DecodeString(keys.p256dh)
	secret, authErr := base64.RawURLEncoding.DecodeString(keys.auth)
	id, idErr := uuid.Parse(d.ask)
	payload, payloadErr := s.payload(pair, waiting, origin, d.found)
	if keyErr != nil || authErr != nil || idErr != nil || payloadErr != nil {
		return refused()
	}
	body, err := webpush.Encrypt(payload, key, secret, rand.Reader)
	if err != nil {
		return refused()
	}
	authorization, err := webpush.Authorization(d.endpoint, s.cfg.Key, s.cfg.CanonicalOrigin, s.cfg.Clock.Now())
	if err != nil {
		return refused()
	}
	return &claimed{body: body, authorization: authorization, topic: base64.RawURLEncoding.EncodeToString(id[:])}
}

func (s *Sender) record(ctx context.Context, d delivery, c *claimed, startedAt time.Time, status int) error {
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	return pgx.BeginTxFunc(ctx, s.cfg.DB, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var current registration
		var attempts int
		err := tx.QueryRow(ctx, `select session_generation, p256dh, auth from push_subscriptions where endpoint = $1 and login = $2 for no key update`, d.endpoint, d.login).
			Scan(&current.generation, &current.keys.p256dh, &current.keys.auth)
		if err == nil {
			err = tx.QueryRow(ctx, `
				select attempts from push_deliveries
				where `+oneDelivery+` and sent_at is null and next_attempt_at = $5
				for no key update
			`, d.ask, d.login, d.endpoint, d.found, c.until).Scan(&attempts)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the push delivery's claim: %w", err)
		}
		registeredAgain := current != c.registration
		if registeredAgain && (status != http.StatusCreated || current.keys != c.registration.keys) {
			return nil
		}
		switch status {
		case http.StatusCreated:
			stamp := s.cfg.Clock.Now()
			if _, err := tx.Exec(ctx, `update push_deliveries set sent_at = $5 where `+oneDelivery, d.ask, d.login, d.endpoint, d.found, stamp); err != nil || registeredAgain {
				return err
			}
			_, err := tx.Exec(ctx, `update push_subscriptions set last_success_at = $3 where endpoint = $1 and login = $2`, d.endpoint, d.login, stamp)
			return err
		case http.StatusNotFound, http.StatusGone:
			if c.lastSuccess == nil && startedAt.Before(c.created.Add(freshSubscriptionGrace)) {
				return s.failed(ctx, tx, d, attempts, true)
			}
			_, err := pushstore.Delete(ctx, tx, d.login, d.endpoint)
			return err
		default:
			return s.failed(ctx, tx, d, attempts, status == 0 || status == http.StatusTooManyRequests || status >= 500 && status < 600)
		}
	})
}

func (s *Sender) logDelivery(d delivery, status int) {
	host := ""
	if u, err := url.Parse(d.endpoint); err == nil {
		host = u.Hostname()
	}
	digest := sha256.Sum256([]byte(d.endpoint))
	subscription := base64.RawURLEncoding.EncodeToString(digest[:])
	s.cfg.Logger.Info("dispatch: push delivery", "subscription", subscription, "host", host, "status", status)
}

func (s *Sender) failed(ctx context.Context, tx pgx.Tx, d delivery, attempts int, again bool) error {
	now := s.cfg.Clock.Now()
	if _, err := tx.Exec(ctx, `update push_subscriptions set last_failure_at = $3 where endpoint = $1 and login = $2`, d.endpoint, d.login, now); err != nil {
		return err
	}
	if !again {
		return deleteDelivery(ctx, tx, d)
	}
	return scheduleRetry(ctx, tx, d, attempts, now)
}

func scheduleRetry(ctx context.Context, tx pgx.Tx, d delivery, attempts int, now time.Time) error {
	_, err := tx.Exec(ctx, `update push_deliveries set attempts = attempts + 1, next_attempt_at = $5 where `+oneDelivery, d.ask, d.login, d.endpoint, d.found, now.Add(retry.Delay(attempts+1)))
	return err
}

func deferDelivery(ctx context.Context, tx pgx.Tx, d delivery, now time.Time) error {
	_, err := tx.Exec(ctx, `update push_deliveries set next_attempt_at = $5 where `+oneDelivery, d.ask, d.login, d.endpoint, d.found, now.Add(compareGap))
	return err
}

func deleteDelivery(ctx context.Context, tx pgx.Tx, d delivery) error {
	_, err := tx.Exec(ctx, `delete from push_deliveries where `+oneDelivery, d.ask, d.login, d.endpoint, d.found)
	return err
}
