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

func (p *retryProgress) observe(attempt int, failure string, at time.Time, names func(line string) bool, namedAt time.Time) {
	if !names(failure) {
		return
	}
	if p.Initial == 0 {
		p.Initial = attempt
		return
	}
	if attempt > p.Initial && at.After(namedAt) {
		p.Failures++
		p.Ordinals = append(p.Ordinals, attempt)
	}
}

// retryObserver records each persisted attempt of the driven event in the run's database, so a
// hold after the naming line counts the event's retries whose failure names store with names, the
// store's own missing message (namesMissing).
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
			event_id bigint not null, attempt integer not null, failure text not null,
			at timestamptz not null default clock_timestamp(), primary key (event_id, attempt)
		);
		create function storeaudit_event_attempt() returns trigger language plpgsql as $$
		begin
			insert into storeaudit_event_attempts (event_id, attempt, failure)
			values (new.id, new.attempt_count, coalesce(new.publish_error, ''));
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
	var err error
	o.namedAt, err = namingMoment(output, o.store, o.names)
	if err != nil {
		t.Fatal(err)
	}
	proof := retryProgress{EventID: o.eventID, NamedAt: o.namedAt.Format(time.RFC3339Nano)}
	return o.read(t, []retryProgress{proof})
}

func (o *retryObserver) read(t *testing.T, proof []retryProgress) []retryProgress {
	t.Helper()
	if len(proof) != 1 || o.eventID == 0 {
		return proof
	}
	p := &proof[0]
	if err := o.conn.QueryRow(testwait.Context(t), `select attempt_count from events where id = $1`, o.eventID).Scan(&p.Final); err != nil {
		t.Fatal(err)
	}
	rows, err := o.conn.Query(testwait.Context(t), `
		select attempt, failure, at from storeaudit_event_attempts
		where event_id = $1 and at >= $2 order by attempt
	`, o.eventID, o.startedAt)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	p.Initial = 0
	p.Failures = 0
	p.Ordinals = nil
	for rows.Next() {
		var attempt int
		var failure string
		var at time.Time
		if err := rows.Scan(&attempt, &failure, &at); err != nil {
			t.Fatal(err)
		}
		p.observe(attempt, failure, at, o.names, o.namedAt)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return proof
}

var eventRetries = map[string]bool{
	"role-routed-outbox":   true,
	"ci-verification-read": false,
	"ci-state-recreated":   false,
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
	return fmt.Sprintf("event:%s: two persisted retries of the same event after naming, with both failures naming the missing store", event)
}

// namingMoment is the time of the first line of output that names store with names.
func namingMoment(output, store string, names func(line string) bool) (time.Time, error) {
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
			return time.Time{}, fmt.Errorf("parse the missing-store naming line's time: %w: %s", err, line)
		}
		return at, nil
	}
	return time.Time{}, fmt.Errorf("no timestamped naming line for %s", store)
}
