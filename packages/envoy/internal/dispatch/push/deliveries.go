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
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/push/pushstore"
	"github.com/sjawhar/envoy/internal/dispatch/push/webpush"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

func (s *Sender) reconcile(ctx context.Context, now time.Time) ([]WaitingPair, error) {
	var pairs []WaitingPair
	err := pgx.BeginTxFunc(ctx, s.cfg.DB, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := pushstore.LockWaits(ctx, tx); err != nil {
			return err
		}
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
		people := make(map[string]*waitingForPerson)
		var logins []string
		for _, d := range due {
			if people[d.login] == nil {
				people[d.login] = &waitingForPerson{pairs: make(map[string]WaitingPair)}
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
		populateWaiting(people, pairs)
		for _, d := range due {
			if err := ctx.Err(); err != nil {
				return time.Time{}, err
			}
			p := people[d.login]
			_, waiting := p.pairs[d.ask]
			if waiting && !d.found.Before(s.cfg.Clock.Now().Add(-deliveryAge)) &&
				!p.checked && s.cfg.ConfirmMembership != nil {
				p.checked = true
				p.membership = s.confirm(ctx, d.login)
				if errors.Is(p.membership, ErrMembershipEnded) {
					if err := pushstore.DeleteForLogin(ctx, s.cfg.DB, d.login); err != nil {
						return time.Time{}, err
					}
				}
			}
			if !errors.Is(p.membership, ErrMembershipEnded) {
				if err := s.sendOne(ctx, d, p); err != nil {
					return time.Time{}, err
				}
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

func (s *Sender) confirm(ctx context.Context, login string) error {
	var confirmed *time.Time
	if err := s.cfg.DB.QueryRow(ctx, `select confirmed_at from people where email = $1`, login).Scan(&confirmed); err != nil {
		return err
	}
	if confirmed != nil && confirmed.After(s.cfg.Clock.Now().Add(-membershipAge)) {
		return nil
	}
	bounded, cancel := s.cfg.Clock.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := s.cfg.ConfirmMembership(bounded, login)
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrMembershipUnavailable
	}
	return err
}

var errWaitEnded = errors.New("the push delivery's ask no longer waits on its recipient")

func (s *Sender) sendOne(ctx context.Context, d delivery, person *waitingForPerson) error {
	return pgx.BeginTxFunc(ctx, s.cfg.DB, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var p256dh, auth, origin string
		var generation, current int64
		var lastRequest *time.Time
		var found time.Time
		var attempts int
		err := tx.QueryRow(ctx, `
			select s.p256dh, s.auth, s.origin, s.session_generation,
			       p.last_request_at, d.found_at, d.attempts
			from push_deliveries d join push_subscriptions s on s.endpoint = d.endpoint and s.login = d.login
			join people p on p.email = s.login
			where d.ask_id = $1 and d.login = $2 and d.endpoint = $3 and d.sent_at is null
			for no key update of s
		`, d.ask, d.login, d.endpoint).Scan(&p256dh, &auth, &origin, &generation, &lastRequest, &found, &attempts)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read push delivery's subscription: %w", err)
		}
		err = tx.QueryRow(ctx, `select generation from user_sessions where login = $1 for share`, d.login).Scan(&current)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read the push recipient's session generation: %w", err)
		}
		if generation < current {
			_, err := pushstore.Delete(ctx, tx, d.login, d.endpoint)
			return err
		}
		now := s.cfg.Clock.Now()
		_, ok := person.pairs[d.ask]
		if found.Before(now.Add(-deliveryAge)) || s.cfg.ConfirmMembership == nil && (lastRequest == nil || lastRequest.Before(now.Add(-lastRequestAge))) {
			return deleteDelivery(ctx, tx, d)
		}
		if !ok {
			return deferDelivery(ctx, tx, d, now)
		}
		if person.membership != nil {
			return scheduleRetry(ctx, tx, d, attempts, now)
		}
		status, err := s.post(ctx, tx, d, person, origin, p256dh, auth, found)
		if errors.Is(err, errWaitEnded) {
			return deferDelivery(ctx, tx, d, s.cfg.Clock.Now())
		}
		if err != nil {
			return err
		}
		switch status {
		case http.StatusCreated:
			stamp := s.cfg.Clock.Now()
			if _, err := tx.Exec(ctx, `update push_deliveries set sent_at = $4 where ask_id = $1 and login = $2 and endpoint = $3`, d.ask, d.login, d.endpoint, stamp); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `update push_subscriptions set last_success_at = $3 where endpoint = $1 and login = $2`, d.endpoint, d.login, stamp)
			return err
		case http.StatusNotFound, http.StatusGone:
			_, err := pushstore.Delete(ctx, tx, d.login, d.endpoint)
			return err
		default:
			return s.failed(ctx, tx, d, attempts, status == 0 || status == http.StatusTooManyRequests || status >= 500 && status < 600)
		}
	})
}

func (s *Sender) post(ctx context.Context, tx pgx.Tx, d delivery, person *waitingForPerson, origin, p256dh, auth string, found time.Time) (int, error) {
	loggedResult := func(status int) (int, error) {
		host := ""
		if u, err := url.Parse(d.endpoint); err == nil {
			host = u.Hostname()
		}
		digest := sha256.Sum256([]byte(d.endpoint))
		subscription := base64.RawURLEncoding.EncodeToString(digest[:])
		s.cfg.Logger.Info("dispatch: push delivery", "subscription", subscription, "host", host, "status", status)
		return status, nil
	}
	if err := pushstore.AllowedEndpoint(d.endpoint, s.cfg.EndpointOrigins); err != nil {
		return loggedResult(http.StatusBadRequest)
	}
	pairs, err := s.cfg.WaitingPairs(ctx, tx, []string{d.login}, s.cfg.Clock.Now())
	if err != nil {
		return 0, fmt.Errorf("refresh the push recipient's waiting asks: %w", err)
	}
	setPersonWaiting(person, d.login, pairs)
	pair, waiting := person.pairs[d.ask]
	if !waiting {
		return 0, errWaitEnded
	}
	key, keyErr := base64.RawURLEncoding.DecodeString(p256dh)
	secret, authErr := base64.RawURLEncoding.DecodeString(auth)
	id, idErr := uuid.Parse(d.ask)
	payload, payloadErr := s.payload(pair, person, origin, found)
	if keyErr != nil || authErr != nil || idErr != nil || payloadErr != nil {
		return loggedResult(http.StatusBadRequest)
	}
	body, err := webpush.Encrypt(payload, key, secret, rand.Reader)
	if err != nil {
		return loggedResult(http.StatusBadRequest)
	}
	authorization, err := webpush.Authorization(d.endpoint, s.cfg.Key, s.cfg.CanonicalOrigin, s.cfg.Clock.Now())
	if err != nil {
		return loggedResult(http.StatusBadRequest)
	}
	rechecked, err := s.cfg.WaitingPairs(ctx, tx, []string{d.login}, s.cfg.Clock.Now())
	if err != nil {
		return 0, fmt.Errorf("recheck the push recipient's waiting asks: %w", err)
	}
	if !sameWaitingSet(person.pairs, rechecked, d.login) {
		setPersonWaiting(person, d.login, rechecked)
		return 0, errWaitEnded
	}
	bounded, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	status, _ := webpush.Send(bounded, s.cfg.Client, d.endpoint, body, authorization, base64.RawURLEncoding.EncodeToString(id[:]))
	return loggedResult(status)
}

func setPersonWaiting(person *waitingForPerson, login string, pairs []WaitingPair) {
	clear(person.pairs)
	for _, pair := range pairs {
		if pair.Login == login {
			person.pairs[pair.AskID] = pair
		}
	}
	person.sortIDs()
}

func sameWaitingSet(expected map[string]WaitingPair, current []WaitingPair, login string) bool {
	seen := make(map[string]struct{}, len(expected))
	for _, pair := range current {
		if pair.Login != login {
			continue
		}
		want, ok := expected[pair.AskID]
		if !ok || !sameWaitingPair(want, pair) {
			return false
		}
		seen[pair.AskID] = struct{}{}
	}
	return len(seen) == len(expected)
}

func sameWaitingPair(a, b WaitingPair) bool {
	return a.AskID == b.AskID &&
		a.Login == b.Login &&
		a.ProjectKey == b.ProjectKey &&
		sameOptionalString(a.IssueKey, b.IssueKey) &&
		sameOptionalString(a.IssueTitle, b.IssueTitle) &&
		sameOptionalString(a.DocumentSlug, b.DocumentSlug) &&
		sameOptionalString(a.DocumentName, b.DocumentName) &&
		a.Question == b.Question
}

func sameOptionalString(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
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
	_, err := tx.Exec(ctx, `update push_deliveries set attempts = attempts + 1, next_attempt_at = $4 where ask_id = $1 and login = $2 and endpoint = $3`, d.ask, d.login, d.endpoint, now.Add(retry.Delay(attempts+1)))
	return err
}

func deferDelivery(ctx context.Context, tx pgx.Tx, d delivery, now time.Time) error {
	_, err := tx.Exec(ctx, `update push_deliveries set next_attempt_at = $4 where ask_id = $1 and login = $2 and endpoint = $3`, d.ask, d.login, d.endpoint, now.Add(compareGap))
	return err
}

func deleteDelivery(ctx context.Context, tx pgx.Tx, d delivery) error {
	_, err := tx.Exec(ctx, `delete from push_deliveries where ask_id = $1 and login = $2 and endpoint = $3`, d.ask, d.login, d.endpoint)
	return err
}
