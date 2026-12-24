package storeaudit_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/internal/testwait"
)

type retryProgress struct {
	EventID  int64  `json:"event_id"`
	Initial  int    `json:"initial_attempts"`
	Final    int    `json:"final_attempts"`
	Failures int    `json:"missing_store_retries"`
	NamedAt  string `json:"naming_line_at"`
	Ordinals []int  `json:"retry_attempt_ordinals"`
}

func (p retryProgress) complete() bool {
	return p.EventID != 0 && p.Initial > 0 && p.Final >= p.Initial+2 && p.Failures >= 2
}

// retryWindow is how long after its naming attempt, attempt number initial, the driven event's
// next two retries are due at the latest: the outbox's delays after that attempt and after the next
// (retry.Delay), and retryMargin for its publisher's pass. A restart inherits the event's attempts,
// so a later start waits out the longer delays of later attempts.
func retryWindow(initial int) time.Duration {
	return retry.Delay(initial) + retry.Delay(initial+1) + retryMargin
}

const retryMargin = 10 * time.Second

// eventAttempt is one persisted attempt of the driven event: its number (attempt_count) and when
// it was written.
type eventAttempt struct {
	number int
	at     time.Time
}

// count sets p from the driven event's attempts and the times of the lines that name the missing
// store. The naming attempt (Initial) is the first attempt at or after the first naming line, and each
// later attempt with a naming line of its own, after the attempt before it and no later than it,
// retried the store (Failures). An attempt's persisted failure is not read: Dispatch persists the
// delivery's last error, such as the relay's, while its read of the store names it in a line of its
// own.
func (p *retryProgress) count(attempts []eventAttempt, named []time.Time) {
	p.Initial, p.Failures, p.Ordinals = 0, 0, nil
	if len(named) == 0 {
		return
	}
	var previous time.Time
	for _, attempt := range attempts {
		switch {
		case p.Initial == 0:
			if !attempt.at.Before(named[0]) {
				p.Initial = attempt.number
			}
		case slices.ContainsFunc(named, func(at time.Time) bool { return at.After(previous) && !at.After(attempt.at) }):
			p.Failures++
			p.Ordinals = append(p.Ordinals, attempt.number)
		}
		previous = attempt.at
	}
}

// retryObserver records each persisted attempt of the driven event in the run's database, so a
// hold after the naming line counts the event's retries that name store again, each in a line of
// output that names store with names, the store's own missing message (namesMissing).
type retryObserver struct {
	conn      *pgx.Conn
	store     string
	names     func(line string) bool
	eventID   int64
	startedAt time.Time
	namedAt   time.Time
}

func newRetryObserver(t *testing.T, database, store string, names func(line string) bool, events []string) *retryObserver {
	t.Helper()
	for _, event := range events {
		if event != "role-routed-outbox" {
			t.Fatalf("no persisted retry observer for event %s", event)
		}
	}
	conn, err := pgx.Connect(testwait.Context(t), database)
	if err != nil {
		t.Fatal(err)
	}
	observer := &retryObserver{conn: conn, store: store, names: names}
	if _, err := conn.Exec(testwait.Context(t), `
		create table storeaudit_event_attempts (
			event_id bigint not null, attempt integer not null,
			at timestamptz not null default clock_timestamp(), primary key (event_id, attempt)
		);
		create function storeaudit_event_attempt() returns trigger language plpgsql as $$
		begin
			insert into storeaudit_event_attempts (event_id, attempt) values (new.id, new.attempt_count);
			return new;
		end $$;
		create trigger storeaudit_event_attempt after update on events for each row
			when (new.attempt_count > old.attempt_count) execute function storeaudit_event_attempt();
	`); err != nil {
		observer.close()
		t.Fatal(err)
	}
	return observer
}

func (o *retryObserver) close() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = o.conn.Close(ctx)
}

func (o *retryObserver) beginStart(t *testing.T) {
	t.Helper()
	if err := o.conn.QueryRow(testwait.Context(t), `select clock_timestamp()`).Scan(&o.startedAt); err != nil {
		t.Fatal(err)
	}
}

func (o *retryObserver) track(t *testing.T, issue string) {
	t.Helper()
	if err := o.conn.QueryRow(testwait.Context(t), `select id from events where issue_key = $1 and type = 'comment.created'`, issue).Scan(&o.eventID); err != nil {
		t.Fatalf("identify the driven role-routed comment's event on %s: %v", issue, err)
	}
}

func (o *retryObserver) baseline(t *testing.T, output string) []retryProgress {
	t.Helper()
	namedAt, err := namingMoment(output, o.store, o.names)
	if err != nil {
		t.Fatal(err)
	}
	proof := retryProgress{EventID: o.eventID, NamedAt: namedAt.Format(time.RFC3339Nano)}
	return o.read(t, []retryProgress{proof}, output)
}

// read counts the retries of the driven event in this start, whose output is output.
func (o *retryObserver) read(t *testing.T, proof []retryProgress, output string) []retryProgress {
	t.Helper()
	if len(proof) != 1 || o.eventID == 0 {
		return proof
	}
	p := &proof[0]
	named, err := namingMoments(output, o.names)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.conn.QueryRow(testwait.Context(t), `select attempt_count from events where id = $1`, o.eventID).Scan(&p.Final); err != nil {
		t.Fatal(err)
	}
	rows, err := o.conn.Query(testwait.Context(t), `
		select attempt, at from storeaudit_event_attempts
		where event_id = $1 and at >= $2 order by attempt
	`, o.eventID, o.startedAt)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var attempts []eventAttempt
	for rows.Next() {
		var attempt eventAttempt
		if err := rows.Scan(&attempt.number, &attempt.at); err != nil {
			t.Fatal(err)
		}
		attempts = append(attempts, attempt)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	p.count(attempts, named)
	return proof
}

// eventRetries says, of each event the rig drives, whether the open it drives comes again as an
// attempt the database records (the outbox's), two of which a run that lacks the store holds for
// (retryObserver). A copy reference the relay could not resolve comes again as the server's
// redelivery, which no database records.
var eventRetries = map[string]bool{
	"role-routed-outbox":   true,
	"ci-verification-read": false,
	"ci-state-recreated":   false,
	"ci-copy-reference":    false,
	"reconnect":            false,
}

func repeatedEventsReaching(list storesites.List, process string, settings storesites.Settings, store string) []string {
	var repeated []string
	for _, site := range list.Sites {
		if site.Store != store {
			continue
		}
		for _, reach := range reachesOf(site, process, settings) {
			event, isEvent := strings.CutPrefix(reach.By, storesites.ByEvent)
			if reach.Use == storesites.UseOpen && isEvent && eventRetries[event] && !slices.Contains(repeated, event) {
				repeated = append(repeated, event)
			}
		}
	}
	slices.Sort(repeated)
	return repeated
}

func retryDescription(event string) string {
	return fmt.Sprintf("event:%s: two persisted retries of the same event after naming, each after a line of its own that names the missing store", event)
}

// namingMoment is the time of the first line of output that names store with names.
func namingMoment(output, store string, names func(line string) bool) (time.Time, error) {
	named, err := namingMoments(output, names)
	if err != nil {
		return time.Time{}, err
	}
	if len(named) == 0 {
		return time.Time{}, fmt.Errorf("no timestamped naming line for %s", store)
	}
	return named[0], nil
}

// namingMoments is the time of each line of output that names a store with names, in order.
func namingMoments(output string, names func(line string) bool) ([]time.Time, error) {
	var named []time.Time
	for line := range strings.Lines(output) {
		if !names(line) {
			continue
		}
		var timestamp string
		if strings.HasPrefix(line, "time=") {
			timestamp, _, _ = strings.Cut(strings.TrimPrefix(line, "time="), " ")
		} else {
			var entry struct {
				Time string `json:"time"`
			}
			if err := json.Unmarshal([]byte(line), &entry); err == nil {
				timestamp = entry.Time
			}
		}
		at, err := time.Parse(time.RFC3339Nano, timestamp)
		if err != nil {
			return nil, fmt.Errorf("parse the missing-store naming line's time: %w: %s", err, line)
		}
		named = append(named, at)
	}
	return named, nil
}
